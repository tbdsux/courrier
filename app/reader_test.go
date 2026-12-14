package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"
)

func TestAttachmentName(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":                            "report.pdf",
		"../../Library/LaunchAgents/evil.plist": "evil.plist",
		`C:\Windows\System32\evil.dll`:          "evil.dll",
		"":                                      "attachment",
		"..":                                    "attachment",
		"dir/":                                  "attachment",
		"setup.exe. . ":                         "setup.exe",
		"invoice\u202Efdp.exe":                  "invoicefdp.exe",
		"a\x00b\x7f\u0085c\u200b.pdf":           "a_bc.pdf",
		`re: what?.pdf`:                         "re_ what_.pdf",
		"invoice\u2067fdp.exe\u2069":            "invoicefdp.exe",
		"\ufeffa\u2060b.pdf":                    "ab.pdf",
		"می\u200cخواهم.pdf":                     "می\u200cخواهم.pdf", // Persian keeps its ZWNJ
		"👨\u200d👩\u200d👧.png":                   "👨\u200d👩\u200d👧.png",
		"con.pdf":                               "_con.pdf",
		"AUX .txt":                              "_AUX .txt",
		"nul.tar.gz":                            "_nul.tar.gz",
		"Lpt1":                                  "_Lpt1",
		"com\u00b9.txt":                         "_com\u00b9.txt",
		"console.pdf":                           "console.pdf",
	} {
		if got := attachmentName(in); got != want {
			t.Errorf("attachmentName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Open takes only what's known to be a document: what runs code, opens in
// a browser or has no known type is only saved.
func TestCanOpen(t *testing.T) {
	for name, want := range map[string]bool{
		"report.PDF":           true,
		"photo.jpeg":           true,
		"budget.xlsx":          true,
		"call.m4a":             true,
		"setup.exe":            false,
		"invoice.pdf.exe":      false,
		"run.sh":               false,
		"Installer.dmg":        false,
		"link.inetloc":         false,
		"x.fileloc":            false,
		"disk.sparseimage":     false,
		"profile.mobileconfig": false,
		"meeting.rdp":          false,
		"app.appref-ms":        false,
		"x.settingcontent-ms":  false,
		"page.html":            false,
		"logo.svg":             false,
		"saved.mhtml":          false,
		"feed.xml":             false,
		"macros.docm":          false,
		"old.xls":              false,
		"budget.ods":           false,
		"letter.odt":           false,
		"attachment":           false,
		"invoice.dat":          false,
	} {
		if got := canOpen(name); got != want {
			t.Errorf("canOpen(%q) = %v", name, got)
		}
	}

	if canOpen(attachmentName("evil.exe.")) {
		t.Error("a trailing dot hides .exe")
	}
}

func TestWriteAttachmentStaysInItsFolder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"", ".", "..", "../evil", "a/b"} {
		if _, err := writeAttachment(dir, name, []byte("x")); err == nil {
			t.Errorf("wrote %q", name)
		}
	}

	path, err := writeAttachment(dir, "a.pdf", []byte("pdf"))
	if err != nil {
		t.Fatal(err)
	}

	if filepath.Dir(filepath.Dir(path)) != dir || filepath.Base(path) != "a.pdf" {
		t.Errorf("path %q, not in %q", path, dir)
	}

	if b, _ := os.ReadFile(path); string(b) != "pdf" {
		t.Errorf("wrote %q", b)
	}

	if fi, _ := os.Stat(path); fi.Mode().Perm()&0o222 != 0 { // an app saving its edits here would lose them to the sweep
		t.Errorf("writable: %v", fi.Mode())
	}

	if leftover, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".open-*")); len(leftover) > 0 {
		t.Errorf("left %v", leftover)
	}
}

// Opening a part again opens the file written, which a viewer may hold,
// rather than writing over it.
func TestWriteAttachmentReusesTheFile(t *testing.T) {
	dir := t.TempDir()
	path, err := writeAttachment(dir, "a.pdf", []byte("pdf"))
	if err != nil {
		t.Fatal(err)
	}

	then := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(path, then, then)
	again, err := writeAttachment(dir, "a.pdf", []byte("pdf"))
	if err != nil || again != path {
		t.Fatalf("again: %q, %v", again, err)
	}

	if fi, _ := os.Stat(path); !fi.ModTime().Equal(then) {
		t.Error("written again")
	}

	// Another part of the same name, as a reused message ID could bring.
	if other, _ := writeAttachment(dir, "a.pdf", []byte("other")); other == path {
		t.Error("other bytes got the same file")
	}
}

func TestSweepAttachments(t *testing.T) {
	dir := t.TempDir()
	old, _ := writeAttachment(dir, "old.pdf", []byte("old"))
	recent, _ := writeAttachment(dir, "new.pdf", []byte("new"))
	edited, _ := writeAttachment(dir, "edited.pdf", []byte("edited"))
	then := time.Now().Add(-25 * time.Hour)
	for _, path := range []string{old, filepath.Dir(old), filepath.Dir(edited)} {
		os.Chtimes(path, then, then)
	}

	sweepAttachments(dir, time.Now())

	if _, err := os.Stat(filepath.Dir(old)); !os.IsNotExist(err) {
		t.Errorf("kept a day-old attachment: %v", err)
	}

	if _, err := os.Stat(recent); err != nil {
		t.Errorf("swept a new attachment: %v", err)
	}

	// An app's edit changes the file, not its folder.
	if _, err := os.Stat(edited); err != nil {
		t.Errorf("swept an attachment edited just now: %v", err)
	}
}

// An attachment opened while the sweep runs is there for the app that
// opens it, as a day-old copy of it is swept.
func TestSweepSparesAttachmentBeingOpened(t *testing.T) {
	dir := t.TempDir()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				sweepAttachments(dir, time.Now())
			}
		}
	}()

	defer func() { close(stop); <-done }()
	then := time.Now().Add(-25 * time.Hour)
	for range 200 {
		path, err := writeAttachment(dir, "a.pdf", []byte("pdf"))
		if err != nil {
			t.Fatal(err)
		}

		if _, err := os.Stat(path); err != nil {
			t.Fatalf("swept as it opened: %v", err)
		}

		os.Chtimes(path, then, then)
		os.Chtimes(filepath.Dir(path), then, then)
	}
}

// A name the system refuses says so in the language shown.
func TestWriteAttachmentUnsafeName(t *testing.T) {
	if _, err := writeAttachment(t.TempDir(), "../a.pdf", []byte("pdf")); err == nil || err.Error() != locales.ErrFileName() {
		t.Errorf("got %v", err)
	}
}

// Open goes on only once the file is marked as downloaded, where the
// system has such a mark.
func TestQuarantineReportsFailure(t *testing.T) {
	err := quarantine(filepath.Join(t.TempDir(), "missing", "a.pdf"))
	if marks := runtime.GOOS == "darwin" || runtime.GOOS == "windows"; (err != nil) != marks {
		t.Errorf("marking a file that isn't there: %v", err)
	}
}

// A program is only ever saved, even from a link the message's own HTML
// could hold.
func TestOpenRiskyAttachmentSaves(t *testing.T) {
	asked := make(chan string, 1)
	a := &app{
		openPath: func(path string) error { t.Errorf("opened %s", path); return nil },
		saveFile: func(_, name string) (string, error) { asked <- name; return "", nil },
	}
	a.openAttachment(store.Message{}, courrier.Attachment{Filename: "invoice.pdf.exe"})

	if got := <-asked; got != "invoice.pdf.exe" {
		t.Errorf("save dialog got %q", got)
	}
}

// openFixture is an app with a POP3 message, kept whole, and its PDF.
func openFixture(t *testing.T) (*app, store.Message, courrier.Attachment) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), memSecrets{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { st.Close() })
	acc := store.Account{DisplayName: "Jane", Email: "jane@example.com", InUsername: "jane", SMTPUsername: "jane"}
	srv := store.Server{Name: "x", Protocol: "pop3", InHost: "h", InPort: 995, InSecurity: "tls", SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", Hidden: true}
	if err := st.SaveAccount(&acc, &srv, "pw", "pw"); err != nil {
		t.Fatal(err)
	}

	if err := st.SetFolders(acc.ID, []courrier.Folder{{Path: "INBOX", Special: "inbox"}}); err != nil {
		t.Fatal(err)
	}

	raw := []byte(strings.ReplaceAll("From: ann@example.com\nSubject: File\nMIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nsee attached\n--b\nContent-Type: application/pdf\nContent-Disposition: attachment; filename=\"../a.pdf\"\nContent-Transfer-Encoding: base64\n\nJVBERi0=\n--b--\n", "\n", "\r\n"))
	h, b, _ := courrier.Parse(raw)
	if err := st.AddPOP3(acc.ID, "a", h, b, raw); err != nil {
		t.Fatal(err)
	}

	a := newApp(st, func(fn func()) { fn() })
	ms, err := st.Messages(a.folders[0].ID, 1)
	if err != nil || len(ms) != 1 {
		t.Fatalf("%d messages: %v", len(ms), err)
	}

	_, body, _ := st.Message(ms[0].ID)
	a.attDir = t.TempDir()

	return a, ms[0], body.Attachments[0]
}

func TestOpenAttachment(t *testing.T) {
	a, m, at := openFixture(t)
	opened := make(chan string, 1)
	a.openPath = func(path string) error { opened <- path; return nil }
	a.openAttachment(m, at)

	path := <-opened
	if filepath.Dir(filepath.Dir(path)) != a.attDir || filepath.Base(path) != "a.pdf" {
		t.Errorf("opened %s, not in %s", path, a.attDir)
	}

	if got, _ := os.ReadFile(path); string(got) != "%PDF-" {
		t.Errorf("wrote %q", got)
	}
}

// A second click while the part is fetched opens nothing more.
func TestOpenAttachmentOnceAtATime(t *testing.T) {
	a, m, at := openFixture(t)
	opened, release := make(chan string, 2), make(chan struct{})
	a.openPath = func(path string) error { opened <- path; <-release; return nil }
	a.openAttachment(m, at)
	<-opened
	a.openAttachment(m, at)
	close(release)

	select {
	case path := <-opened:
		t.Errorf("opened again: %s", path)
	case <-time.After(200 * time.Millisecond):
	}
}
