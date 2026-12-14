package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/egoist/mygo/ui"
)

func TestInviteText(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 3, h, m, 0, 0, time.Local) }
	for want, inv := range map[string]courrier.Invite{
		"Invitation: Launch · Tue, Nov 3, 15:00–16:30 · Room 4 · from Ann": {Method: "REQUEST", Summary: "Launch", Start: at(15, 0), End: at(16, 30), Location: "Room 4", Organizer: "Ann"},
		"Cancelled: Launch · Tue, Nov 3 (all day)":                         {Method: "CANCEL", Summary: "Launch", Start: at(0, 0), AllDay: true},
		"Event: (no title)": {},
		"Event: Trip · Tue, Nov 3, 15:00 – Thu, Nov 5, 09:00": {Summary: "Trip", Start: at(15, 0), End: at(15, 0).AddDate(0, 0, 2).Add(-6 * time.Hour)},
	} {
		if got := inviteText(inv); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestOpenLinkAsksOnMislink(t *testing.T) {
	var opened []string
	a := &app{openURL: func(u string) { opened = append(opened, u) }}
	a.cur = &reader{bodies: map[int64]courrier.Body{1: {Meta: courrier.Meta{Mislinks: []courrier.Mislink{{Shown: "paypal.com", Target: "evil.example"}}}}}}

	a.openLink("https://ok.example/", "ok.example")
	a.openLink("https://EVIL.example/login", "EVIL.example")

	if len(opened) != 1 || opened[0] != "https://ok.example/" || !a.link.open || a.link.url != "https://EVIL.example/login" {
		t.Errorf("opened %v, asking %+v", opened, a.link)
	}

	a.link = linkAsk{}
	a.openLink("http://127.0.0.1/", "127.0.0.1")

	if len(opened) != 1 || !a.link.open || a.link.mis.Target != "127.0.0.1" {
		t.Errorf("bare address: opened %v, asking %+v", opened, a.link)
	}
}

func TestSenderChecksStayOffThePage(t *testing.T) {
	m := store.Message{ID: 1, Header: courrier.Header{FromAddr: "ceo@bank.example"}}
	b := courrier.Body{Meta: courrier.Meta{Auth: courrier.Auth{DMARC: "fail"}, Security: courrier.Security{Kind: "S/MIME", Signed: true, Signer: "a@b.c"}, NoReply: true}}

	ns := notes(m, b)
	if len(ns) != 3 || !ns[0].trust || !ns[1].trust || ns[2].trust {
		t.Fatalf("notes %+v", ns)
	}

	var sb strings.Builder
	(&reader{}).pageNotes(&sb, m, b)

	if s := sb.String(); strings.Contains(s, "sender checks") || strings.Contains(s, "S/MIME") || !strings.Contains(s, "take replies") {
		t.Errorf("page notes %q", s)
	}
}

func TestTrustNotesDrawn(t *testing.T) {
	failed := courrier.Body{Meta: courrier.Meta{Auth: courrier.Auth{DMARC: "fail"}}}
	m := store.Message{ID: 1, Header: courrier.Header{FromAddr: "ceo@bank.example"}}
	r := &reader{thread: []store.Message{m}, bodies: map[int64]courrier.Body{1: failed}}
	a := &app{}
	tt := ui.NewTester(func(c *ui.Context) { a.trustNotes(c, r) }, 800, 300)
	tt.Frame()

	const warning = "This message failed its sender checks: it may not be from bank.example. Be careful with its links and attachments."
	if !tt.HasText(warning) {
		t.Errorf("no warning: %v", tt.Texts())
	}

	// In a conversation it says whose message, once a sender.
	m2 := store.Message{ID: 2, Header: m.Header}
	r.thread, r.bodies[2] = []store.Message{m, m2}, failed
	tt.Frame()

	if !tt.HasText("ceo@bank.example: "+warning) || len(tt.Texts()) != 1 {
		t.Errorf("conversation: %v", tt.Texts())
	}

	r.bodies = map[int64]courrier.Body{1: {Text: "fine"}}
	tt.Frame()

	if len(tt.Texts()) != 0 {
		t.Errorf("notes without a finding: %v", tt.Texts())
	}
}

func TestSaveAttachmentNameIsNoPath(t *testing.T) {
	asked := make(chan string, 1)
	a := &app{saveFile: func(_, name string) (string, error) {
		asked <- name
		return "", nil
	}}
	a.saveAttachment(store.Message{}, courrier.Attachment{Filename: "../../Library/LaunchAgents/evil.plist"})

	if got := <-asked; got != "evil.plist" {
		t.Errorf("save dialog got %q", got)
	}
}

func TestQuarantine(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the mark is macOS's; Windows' needs NTFS")
	}

	path := filepath.Join(t.TempDir(), "x.bin")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	quarantine(path)

	if out, err := exec.Command("/usr/bin/xattr", "-p", "com.apple.quarantine", path).Output(); err != nil || !strings.Contains(string(out), "Courrier") {
		t.Errorf("mark %q: %v", out, err)
	}
}

func TestRemoteImagesNeedAPassedCheck(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), memSecrets{})
	if err != nil {
		t.Fatal(err)
	}

	st.SetPref("images:news@example.com", "1")
	a := &app{st: st}
	m := store.Message{Header: courrier.Header{FromAddr: "news@example.com"}}

	if !a.imagesTrusted(m, courrier.Body{}) {
		t.Error("allowed sender refused")
	}

	if a.imagesTrusted(m, courrier.Body{Meta: courrier.Meta{Auth: courrier.Auth{DMARC: "fail"}}}) {
		t.Error("forged sender allowed")
	}
}

func TestAuthNote(t *testing.T) {
	m := store.Message{ID: 1, Header: courrier.Header{FromAddr: "ceo@bank.example"}}
	ns := notes(m, courrier.Body{Meta: courrier.Meta{Auth: courrier.Auth{DMARC: "fail"}}})
	if len(ns) != 1 || !ns[0].warn || !strings.Contains(ns[0].text, "may not be from bank.example") {
		t.Errorf("notes %+v", ns)
	}
}

func TestTrackersNote(t *testing.T) {
	ns := notes(store.Message{ID: 1}, courrier.Body{Meta: courrier.Meta{Trackers: 2}})
	if len(ns) != 1 || ns[0].warn || ns[0].trust || ns[0].text != "Blocked 2 trackers that tell the sender when you open this." {
		t.Errorf("notes %+v", ns)
	}
}

func TestSignatureNote(t *testing.T) {
	for _, c := range []struct {
		s    courrier.Security
		warn bool
		text string
	}{
		{courrier.Security{Kind: "S/MIME", Signed: true, Signer: "ann@example.com"}, false, "Signed by ann@example.com (S/MIME). The signature checks out."},
		{courrier.Security{Kind: "S/MIME", Signed: true, Problem: "the message doesn't match its signature"}, true, "Don't trust this message's S/MIME signature: the message doesn't match its signature."},
		{courrier.Security{Kind: "PGP", Encrypted: true}, true, "This message is encrypted with PGP. Courrier can't decrypt it yet: open it in an app that has your key."},
		{courrier.Security{Kind: "PGP", Signed: true}, false, "Signed with PGP. Courrier can't check PGP signatures yet."},
	} {
		if n, ok := signatureNote(c.s); !ok || n.warn != c.warn || n.text != c.text {
			t.Errorf("%+v: %+v", c.s, n)
		}
	}

	if _, ok := signatureNote(courrier.Security{}); ok {
		t.Error("a note for a plain message")
	}
}

func TestCanReply(t *testing.T) {
	mine := []string{"me@example.com"}
	nr := courrier.Body{Meta: courrier.Meta{NoReply: true}}
	m := store.Message{ID: 7, Header: courrier.Header{FromAddr: "noreply@shop.example", To: "me@example.com"}}
	if canReply(m, nr, false, mine) || canReply(m, nr, true, mine) || !canReply(m, courrier.Body{}, false, mine) {
		t.Error("to me alone")
	}

	m.Cc = "Bob <bob@example.com>"
	if canReply(m, nr, false, mine) || !canReply(m, nr, true, mine) {
		t.Error("with Bob in Cc, reply all reaches him")
	}

	m.Cc = ""
	page := (&reader{thread: []store.Message{m}, bodies: map[int64]courrier.Body{7: nr}, open: map[int64]bool{}, wasSeen: map[int64]bool{}, mine: mine}).conversationPage("")
	if strings.Contains(page, "courrier://reply/7") || strings.Contains(page, "courrier://all/7") || !strings.Contains(page, "courrier://forward/7") ||
		!strings.Contains(page, "doesn&#39;t take replies") {
		t.Errorf("page offers a reply, or no note:\n%s", page)
	}
}

// Images load unasked only for a conversation all downloaded, whose
// images all come from trusted senders; mail without a sender has none.
func TestRemoteImagesStayBlocked(t *testing.T) {
	a, _, _ := listMail(t, courrier.Body{HTML: "<p>no images</p>"})
	r := a.cur
	if r == nil || r.remote {
		t.Fatalf("images allowed without any to allow: %+v", r)
	}

	if err := a.st.AddHeaders(a.accounts[0].ID, "Lists", []courrier.Header{{UID: 2, Subject: "Later", Date: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	// A trusted sender's images wait for the message not downloaded, as
	// when offline: it could have images of its own.
	acc := a.accounts[0].ID
	if err := a.st.AddHeaders(acc, "Lists", []courrier.Header{{UID: 3, FromAddr: "News@Example.com", Subject: "Pics", Date: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	if err := a.st.SetBody(acc, "Lists", 3, courrier.Body{HTML: `<img src="https://t.example/p.gif">`}); err != nil {
		t.Fatal(err)
	}

	a.st.SetPref("images:news@example.com", "1")
	all, _ := a.st.Messages(r.m.FolderID, 10)
	r.thread = all
	a.loadBodies(r)

	if r.remote {
		t.Error("images allowed with a message not downloaded")
	}

	r.thread = slices.DeleteFunc(slices.Clone(all), func(m store.Message) bool { return m.UID == 2 })
	a.loadBodies(r)

	if !r.remote {
		t.Error("a trusted sender's images blocked")
	}

	a.st.SetPref("images:", "1")
	if a.imagesTrusted(r.m, courrier.Body{}) {
		t.Error("mail without a sender trusted")
	}
}

// listMail opens in a new app one message with body b.
func listMail(t *testing.T, b courrier.Body) (*app, *ui.Tester, chan func()) {
	t.Helper()

	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"), memSecrets{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { st.Close() })

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	acc := store.Account{DisplayName: "Jane", Email: "jane@example.com", InUsername: "jane", SMTPUsername: "jane"}
	server := store.Server{Name: "x", Protocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", Hidden: true}
	must(st.SaveAccount(&acc, &server, "pw", "pw"))
	must(st.SetFolders(acc.ID, []courrier.Folder{{Path: "INBOX", Special: "inbox"}, {Path: "Lists", Delim: "/"}}))
	must(st.AddHeaders(acc.ID, "Lists", []courrier.Header{{UID: 1, FromName: "News", Subject: "Weekly", Date: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)}}))
	must(st.SetBody(acc.ID, "Lists", 1, b))

	updates := make(chan func(), 64)
	a := newApp(st, func(fn func()) { updates <- fn })
	tt := ui.NewTester(a.view, 1100, 800)
	for _, name := range []string{"Lists", "Weekly"} {
		tt.Frame()
		must(tt.Click(name))
		tt.Frame()
	}

	return a, tt, updates
}

func TestUnsubscribeBanner(t *testing.T) {
	var status atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()

	// Only https: URLs on public addresses unsubscribe: use the test server's.
	client := courrier.UnsubscribeClient
	courrier.UnsubscribeClient = srv.Client()
	defer func() { courrier.UnsubscribeClient = client }()

	a, tt, updates := listMail(t, courrier.Body{Text: "hi", Meta: courrier.Meta{Unsubscribe: []string{srv.URL}, OneClick: true}})
	if !tt.HasText("Mailing list from News") {
		t.Fatalf("no banner: %v", tt.Texts())
	}

	// A failed POST offers it again, a good one takes the banner away.
	for _, c := range []struct {
		status int32
		shown  bool
	}{{http.StatusBadGateway, true}, {http.StatusOK, false}} {
		status.Store(c.status)
		if err := tt.Click("Unsubscribe"); err != nil {
			t.Fatal(err)
		}

		// The toast leaves a.toast once shown: wait for the POST's own.
		for !strings.HasPrefix(a.toast, "Couldn't") && !strings.HasPrefix(a.toast, "Unsubscribed") {
			(<-updates)()
		}

		tt.Frame()

		if tt.HasText("Mailing list from News") != c.shown {
			t.Errorf("status %d: %q, banner shown %v", c.status, a.toast, !c.shown)
		}
	}
}

func TestUnsubscribeBannerOff(t *testing.T) {
	a, tt, _ := listMail(t, courrier.Body{Text: "hi", Meta: courrier.Meta{Unsubscribe: []string{"https://example.com/u"}}})
	a.set.UnsubscribeBanner = false
	tt.Frame()

	if tt.HasText("Mailing list from News") {
		t.Error("banner shown while off")
	}
}

func TestUnsubscribeGuess(t *testing.T) {
	const guess = "Found an unsubscribe link to list.example in this message. It might be wrong: check the page it opens."
	a, tt, _ := listMail(t, courrier.Body{HTML: `<a href="https://list.example/bye">Opt out</a>`})
	var opened []string
	a.openURL = func(u string) { opened = append(opened, u) }
	tt.Frame()

	if tt.HasText(guess) {
		t.Error("guessed while off, the default")
	}

	a.set.UnsubscribeGuess = true
	tt.Frame()

	if !tt.HasText(guess) {
		t.Fatalf("no guess: %v", tt.Texts())
	}

	if err := tt.Click("Unsubscribe"); err != nil {
		t.Fatal(err)
	}

	tt.Frame()

	if len(opened) != 1 || opened[0] != "https://list.example/bye" {
		t.Errorf("opened %v", opened)
	}

	a.set.UnsubscribeBanner = false
	tt.Frame()

	if tt.HasText(guess) {
		t.Error("guessed with the banner off")
	}
}

// Mine may quote a list's mail, and its link isn't mine to follow.
func TestGuessSkipsMine(t *testing.T) {
	link := `<a href="https://list.example/bye">Unsubscribe</a>`
	r := &reader{thread: []store.Message{{ID: 1, Special: "sent"}}, bodies: map[int64]courrier.Body{1: {HTML: link}}}
	if got := r.guessedUnsubscribe(); got != "" {
		t.Errorf("guessed %q from my own mail", got)
	}

	r.thread = append(r.thread, store.Message{ID: 2, Special: "inbox"})
	r.bodies[2] = courrier.Body{HTML: link}
	if got := r.guessedUnsubscribe(); got != "https://list.example/bye" {
		t.Errorf("guessed %q", got)
	}
}

// Settings saved before these existed keep the banner on, the guess off.
func TestUnsubscribeSettingsDefaults(t *testing.T) {
	a, _, _ := listMail(t, courrier.Body{Text: "hi"})
	if err := a.st.SetPref("ui.settings", `{"FontSize":14}`); err != nil {
		t.Fatal(err)
	}

	a.loadSettings()

	if !a.set.UnsubscribeBanner || a.set.UnsubscribeGuess {
		t.Errorf("settings %+v", a.set)
	}
}

func TestAnswerInvite(t *testing.T) {
	a, _, st, acc := actionsApp(t)
	m := a.msgs[0]
	inv := &courrier.Invite{Method: "REQUEST", Summary: "Launch review", UID: "u1", Organizer: "Ann", OrganizerAddr: "ann@example.com",
		Attendees: []string{"ann@example.com", "Jane@Example.com"}, Times: []string{"DTSTART:20261103T140000Z"}}
	b := courrier.Body{Meta: courrier.Meta{Invite: inv}}
	r := &reader{thread: []store.Message{m}, bodies: map[int64]courrier.Body{m.ID: b}, mine: a.myAddrs(), answers: map[string]string{}, mineIn: a.myAddrsIn()}
	tt := ui.NewTester(func(c *ui.Context) { a.cardNotes(c, r, m, b) }, 900, 200)
	tt.Frame()

	if err := tt.Click(locales.InviteMaybe()); err != nil {
		t.Fatal(err)
	}

	tt.Frame()

	out, _ := st.AllOutbox()
	if len(out) != 1 || out[0].AccountID != acc || !slices.Equal(out[0].Rcpts, []string{"ann@example.com"}) {
		t.Fatalf("outbox %+v", out)
	}

	_, sent, _ := courrier.Parse(out[0].Raw)
	if len(sent.Attachments) != 1 || sent.Invite == nil || sent.Invite.Method != "REPLY" {
		t.Fatalf("sent %+v", sent)
	}

	if cal, _ := courrier.Part(out[0].Raw, sent.Attachments[0].Part); !strings.Contains(string(cal), "ATTENDEE;PARTSTAT=TENTATIVE;CN=\"Jane\":mailto:Jane@Example.com\r\n") {
		t.Errorf("calendar %s", cal)
	}

	if st.Pref(rsvpPref(*inv, "Jane@Example.com")) != "TENTATIVE" || !slices.Contains(tt.Texts(), locales.InviteAnswered("TENTATIVE")) {
		t.Errorf("answer not kept: %q", st.Pref(rsvpPref(*inv, "Jane@Example.com")))
	}

	a.answerInvite(r, m, "DECLINED")
	a.answerInvite(r, m, "DECLINED") // again, as when the first was taken out of the outbox

	var sb strings.Builder
	r.pageNotes(&sb, m, b)

	if out, _ = st.AllOutbox(); len(out) != 3 || !strings.Contains(sb.String(), `<a class="on" href="courrier://rsvp/`) ||
		!strings.Contains(sb.String(), locales.InviteAnswered("DECLINED")) {
		t.Errorf("%d sent, page %q", len(out), sb.String())
	}

	for _, change := range []func(*courrier.Invite){
		func(i *courrier.Invite) { i.Method = "CANCEL" },
		func(i *courrier.Invite) { i.OrganizerAddr = "noreply@example.com" },
		func(i *courrier.Invite) { i.Attendees = []string{"bob@example.com"} },
	} {
		i := *inv
		change(&i)
		sb.Reset()
		r.pageNotes(&sb, m, courrier.Body{Meta: courrier.Meta{Invite: &i}})

		if strings.Contains(sb.String(), "courrier://rsvp/") {
			t.Errorf("answers offered for %+v", i)
		}
	}
}

// An invite is answered from the account it came to, as the address of
// mine it invites there, though another account has it as an alias.
func TestAnswerInviteAccount(t *testing.T) {
	a, _, st, accA := actionsApp(t)
	accB := store.Account{DisplayName: "Jane", Email: "jane@work.example", InUsername: "jw", SMTPUsername: "jw"}
	srv := store.Server{Name: "y", Protocol: "imap", InHost: "w", InPort: 993, InSecurity: "tls", SMTPHost: "w", SMTPPort: 465, SMTPSecurity: "tls", Hidden: true}
	if err := st.SaveAccount(&accB, &srv, "pw", "pw"); err != nil {
		t.Fatal(err)
	}

	// The work address is a send-as alias of the first account too.
	if err := st.SetIdentities(accA, []store.Identity{{AccountID: accA, Name: "Jane", Email: "jane@work.example"}}); err != nil {
		t.Fatal(err)
	}

	a.reload()
	inA, inB := a.msgs[0], a.msgs[0]
	inB.ID, inB.AccountID = inA.ID+100, accB.ID
	work := courrier.Body{Meta: courrier.Meta{Invite: &courrier.Invite{Method: "REQUEST", Summary: "Planning", UID: "u2", OrganizerAddr: "ann@example.com",
		Attendees: []string{"jane@work.example"}}}}
	both := courrier.Body{Meta: courrier.Meta{Invite: &courrier.Invite{Method: "REQUEST", Summary: "All hands", UID: "u3", OrganizerAddr: "ann@example.com",
		Attendees: []string{"jane@example.com", "jane@work.example"}}}}
	r := &reader{bodies: map[int64]courrier.Body{inA.ID: both, inB.ID: work}, mine: a.myAddrs(), answers: map[string]string{}, mineIn: a.myAddrsIn()}

	a.answerInvite(r, inB, "ACCEPTED")
	r.bodies[inB.ID] = both
	a.answerInvite(r, inB, "TENTATIVE")
	a.answerInvite(r, inA, "DECLINED")

	out, _ := st.AllOutbox()
	if len(out) != 3 {
		t.Fatalf("outbox %+v", out)
	}

	for i, want := range []struct {
		acc  int64
		addr string
	}{{accB.ID, "jane@work.example"}, {accB.ID, "jane@work.example"}, {accA, "jane@example.com"}} {
		d, _ := courrier.DraftFrom(out[i].Raw)
		if out[i].AccountID != want.acc || !strings.Contains(d.From, want.addr) || !strings.Contains(d.Calendar, ":mailto:"+want.addr+"\r\n") {
			t.Errorf("answer %d from account %d, %s:\n%s", i, out[i].AccountID, d.From, d.Calendar)
		}
	}

	for i, m := range []store.Message{inA, inB} {
		var sb strings.Builder
		r.pageNotes(&sb, m, both)

		if want := []string{"DECLINED", "TENTATIVE"}[i]; !strings.Contains(sb.String(), locales.InviteAnswered(want)) {
			t.Errorf("account %d shows %s", m.AccountID, sb.String())
		}
	}
}

// Once queued, an answer is sent, though keeping it fails, and the
// organizer, maybe a spammer, isn't made a contact.
func TestAnswerInviteQueued(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	a, _, st, _ := actionsAppAt(t, path)
	db, err := sqlite.Open(context.Background(), path, sqlite.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	if _, err := db.Execute(context.Background(), "CREATE TRIGGER busy BEFORE INSERT ON prefs WHEN NEW.key LIKE 'rsvp:%' BEGIN SELECT RAISE(ABORT, 'database is locked'); END"); err != nil {
		t.Fatal(err)
	}

	m := a.msgs[0]
	inv := &courrier.Invite{Method: "REQUEST", Summary: "You won", UID: "u9", Organizer: "Support", OrganizerAddr: "x@evil.example", Attendees: []string{"jane@example.com"}}
	r := &reader{thread: []store.Message{m}, bodies: map[int64]courrier.Body{m.ID: {Meta: courrier.Meta{Invite: inv}}}, mine: a.myAddrs(), answers: map[string]string{}, mineIn: a.myAddrsIn()}
	a.answerInvite(r, m, "DECLINED")

	out, _ := st.AllOutbox()
	if len(out) != 1 || a.toast != "" || r.answers[rsvpPref(*inv, "jane@example.com")] != "DECLINED" {
		t.Errorf("%d queued, toast %q, answers %v", len(out), a.toast, r.answers)
	}

	if contacts, _ := st.Contacts(100); slices.ContainsFunc(contacts, func(c string) bool { return strings.Contains(c, "evil") }) {
		t.Errorf("contacts %v", contacts)
	}
}

// Only the newest request of an event in the conversation takes an answer,
// and none once it is cancelled. My own answer outdates nothing.
func TestInviteOutdated(t *testing.T) {
	inv := func(method string, seq int) courrier.Body {
		return courrier.Body{Meta: courrier.Meta{Invite: &courrier.Invite{Method: method, UID: "u1", Sequence: seq, OrganizerAddr: "ann@example.com",
			Attendees: []string{"jane@example.com"}}}}
	}

	r := &reader{thread: []store.Message{{ID: 1}, {ID: 2}, {ID: 3}}, bodies: map[int64]courrier.Body{1: inv("REQUEST", 0), 2: inv("REQUEST", 1), 3: inv("REPLY", 1)},
		mine: []string{"jane@example.com"}, answers: map[string]string{}}
	answerable := func() []int64 {
		var ids []int64
		for _, m := range r.thread {
			var sb strings.Builder
			r.pageNotes(&sb, m, r.bodies[m.ID])

			if strings.Contains(sb.String(), "courrier://rsvp/") {
				ids = append(ids, m.ID)
			}
		}

		return ids
	}

	if got := answerable(); !slices.Equal(got, []int64{2}) {
		t.Errorf("answers offered on %v, want the newest request's", got)
	}

	// A forward of it, the same version from another sender, doesn't take
	// its answers; the organizer sending it again does.
	r.thread = append(r.thread, store.Message{ID: 6, FromAddr: "bob@example.com"})
	r.bodies[6] = inv("REQUEST", 1)

	if got := answerable(); !slices.Equal(got, []int64{2, 6}) {
		t.Errorf("answers offered on %v after a forward", got)
	}

	r.thread[len(r.thread)-1].FromAddr = "Ann@example.com"

	if got := answerable(); !slices.Equal(got, []int64{6}) {
		t.Errorf("answers offered on %v after the organizer's copy", got)
	}

	r.thread = r.thread[:len(r.thread)-1]

	// A later message still being fetched may be a newer request.
	r.thread = append(r.thread, store.Message{ID: 5})
	r.pending = 1

	if got := answerable(); len(got) != 0 {
		t.Errorf("answers offered on %v while a later message is fetched", got)
	}

	r.pending = 0 // it failed to come

	if got := answerable(); !slices.Equal(got, []int64{2}) {
		t.Errorf("answers offered on %v once the fetch ended, want the newest request's", got)
	}

	r.thread = append(r.thread, store.Message{ID: 4})
	r.bodies[4] = inv("CANCEL", 1)

	if got := answerable(); len(got) != 0 {
		t.Errorf("answers offered on %v once cancelled", got)
	}
}
