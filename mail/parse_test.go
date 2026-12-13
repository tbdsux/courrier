package mail

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func parseFile(t *testing.T, name string) ([]byte, Header, Body) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}

	h, b, err := Parse(raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	return raw, h, b
}

func TestParseInlineBomb(t *testing.T) {
	img := base64.StdEncoding.EncodeToString(make([]byte, 100<<10))
	related := func(refs int) []byte {
		return []byte("From: a@b.c\r\nContent-Type: multipart/related; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n" + strings.Repeat("cid:a ", refs) +
			"\r\n--x\r\nContent-Type: image/png\r\nContent-Id: <a>\r\nContent-Transfer-Encoding: base64\r\n\r\n" + img + "\r\n--x--\r\n")
	}

	if _, b, _ := Parse(related(4000)); len(b.HTML) > 1<<20 {
		t.Errorf("a small message grew to %d MB of HTML", len(b.HTML)>>20)
	}

	if _, b, _ := Parse(related(2)); strings.Contains(b.HTML, "cid:a") {
		t.Errorf("an ordinary inline image wasn't put in: %.40q", b.HTML)
	}
}

// Images go in by their whole Content-ID, whatever order; one no link
// names is an attachment.
func TestParseInlineImages(t *testing.T) {
	part := func(cid, data string) string {
		return "\r\n--x\r\nContent-Type: image/png\r\nContent-Id: <" + cid + ">\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(data))
	}
	raw := "From: a@b.c\r\nContent-Type: multipart/related; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n" +
		`<img src="cid:img"><img src="CID:img2">` + part("img", "one") + part("img2", "two") + part("logo", "three") + "\r\n--x--\r\n"

	for range 20 { // map order differs run to run
		h, b, _ := Parse([]byte(raw))
		one, two := base64.StdEncoding.EncodeToString([]byte("one")), base64.StdEncoding.EncodeToString([]byte("two"))
		if b.HTML != `<img src="data:image/png;base64,`+one+`"><img src="data:image/png;base64,`+two+`">` {
			t.Fatalf("HTML %q", b.HTML)
		}

		if len(b.Attachments) != 3 || b.Attachments[0].ContentID != "img" || b.Attachments[2].ContentID != "" || !h.HasAttach {
			t.Fatalf("attachments %+v, has %v", b.Attachments, h.HasAttach)
		}
	}
}

func TestHTMLTextUnclosedHead(t *testing.T) {
	if got := HTMLText("<html><head><title>T</title><body><p>Hello</p>"); got != "Hello" {
		t.Errorf("got %q", got)
	}
}

func TestParseDeepNesting(t *testing.T) {
	nested := func(depth int) []byte {
		var sb strings.Builder
		sb.WriteString("From: a@b.c\r\n")
		for i := range depth {
			fmt.Fprintf(&sb, "Content-Type: multipart/mixed; boundary=b%d\r\n\r\n--b%d\r\n", i, i)
		}

		sb.WriteString("Content-Type: text/plain\r\n\r\nend\r\n")

		return []byte(sb.String())
	}

	start := time.Now()
	if _, b, _ := Parse(nested(32000)); b.Text != "" {
		t.Errorf("read a part %q below the depth limit", b.Text)
	}

	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}

	if _, b, _ := Parse(nested(5)); strings.TrimSpace(b.Text) != "end" {
		t.Errorf("ordinary nesting: %q", b.Text)
	}
}

func TestParseAlternative(t *testing.T) {
	_, h, b := parseFile(t, "alternative.eml")
	if h.Subject != "Re: launch plan ✨" || h.FromName != "Jérôme" || h.FromAddr != "jerome@example.com" {
		t.Errorf("RFC 2047 header: %+v", h)
	}

	if h.To != "Jane Doe <jane@example.com>, bob@example.com" || h.MessageID != "alt-1@example.com" || h.Date.Unix() != 1792485720 {
		t.Errorf("header: %+v", h)
	}

	if strings.TrimSpace(b.Text) != "Let's ship on Monday. Café after?" {
		t.Errorf("quoted-printable text %q", b.Text)
	}

	if !strings.Contains(b.HTML, "<b>Monday</b>") || h.HasAttach || len(b.Attachments) != 0 {
		t.Errorf("html %q attachments %v", b.HTML, b.Attachments)
	}

	if HTMLText(b.HTML) != "Let's ship on Monday." {
		t.Errorf("HTMLText %q", HTMLText(b.HTML))
	}
}

func TestFields(t *testing.T) {
	raw, _, _ := parseFile(t, "alternative.eml")
	fs, err := Fields(raw)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, f := range fs {
		got[f.Key] = f.Value
	}

	if len(fs) != 7 || fs[0].Key != "From" || got["Subject"] != "Re: launch plan ✨" || got["Message-Id"]+got["Message-ID"] != "<alt-1@example.com>" {
		t.Errorf("fields %+v", fs)
	}
}

func TestParseMixed(t *testing.T) {
	raw, h, b := parseFile(t, "mixed.eml")
	if h.Subject != "Résumé attached" || !h.HasAttach {
		t.Errorf("header %+v", h)
	}

	if strings.TrimSpace(b.Text) != "See the report." || h.Snippet != "See the report." {
		t.Errorf("text %q snippet %q", b.Text, h.Snippet)
	}

	if strings.Contains(b.HTML, "cid:") || !strings.Contains(b.HTML, `src="data:image/png;base64,`) {
		t.Errorf("cid image not inlined: %q", b.HTML)
	}

	if len(b.Attachments) != 2 {
		t.Fatalf("attachments %+v", b.Attachments)
	}

	logo, pdf := b.Attachments[0], b.Attachments[1]
	if logo.Part != "1.2.2" || logo.ContentID != "logo@x" || pdf.Part != "2" || pdf.Filename != "report.pdf" || pdf.MIMEType != "application/pdf" || pdf.Size != 20 {
		t.Errorf("parts %+v %+v", logo, pdf)
	}

	data, err := Part(raw, "2")
	if err != nil || string(data) != "%PDF-1.4 fake report" {
		t.Errorf("Part: %q %v", data, err)
	}

	if _, err := Part(raw, "9"); err == nil {
		t.Error("missing part found")
	}
}

func TestParseCharsets(t *testing.T) {
	_, _, b := parseFile(t, "latin1.eml")
	if strings.TrimSpace(b.Text) != "Un café crème, s'il vous plaît." {
		t.Errorf("ISO-8859-1: %q", b.Text)
	}

	_, h, b := parseFile(t, "sjis.eml")
	if strings.TrimSpace(b.Text) != "こんにちは、世界" || h.Subject != "こんにちは" || h.FromName != "山田" {
		t.Errorf("Shift_JIS: %q %q %q", b.Text, h.Subject, h.FromName)
	}
}

func TestSpecialOf(t *testing.T) {
	for _, tc := range []struct {
		path  string
		attrs []imap.MailboxAttr
		want  string
	}{
		{"INBOX", nil, "inbox"},
		{"[Gmail]/Sent Mail", []imap.MailboxAttr{"\\HasNoChildren", "\\sent"}, "sent"},
		{"Papierkorb", []imap.MailboxAttr{imap.MailboxAttrTrash}, "trash"},
		{"[Gmail]/All Mail", []imap.MailboxAttr{imap.MailboxAttrAll}, "archive"},
		{"Sent Items", nil, "sent"},
		{"INBOX.Junk", nil, "junk"}, // "." delimiter
		{"Deleted Items", nil, "trash"},
		{"Projects", nil, ""},
	} {
		delim := '/'
		if strings.Contains(tc.path, ".") {
			delim = '.'
		}

		if got := specialOf(tc.path, delim, tc.attrs); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestRefsAndTopic(t *testing.T) {
	h, _, _ := Parse([]byte("Message-ID: <c@x>\r\nReferences: <a@x> <b@x>\r\nIn-Reply-To: <b@x>\r\nSubject: x\r\n\r\nhi"))
	if strings.Join(h.Refs, " ") != "a@x b@x" {
		t.Errorf("refs %q", h.Refs)
	}

	for in, want := range map[string]string{"Re: Fwd: RE[2]: Launch Plan ": "launch plan", "Aw: hello": "hello", "": ""} {
		if got := Topic(in); got != want {
			t.Errorf("Topic(%q) = %q", in, got)
		}
	}
}

func TestParseAuto(t *testing.T) {
	for head, auto := range map[string]bool{
		"":                                 false,
		"Auto-Submitted: no\r\n":           false,
		"Auto-Submitted: auto-replied\r\n": true,
		"X-Autoreply: yes\r\n":             true,
		"Content-Type: multipart/report; report-type=delivery-status; boundary=b\r\n": true,
	} {
		h, _, err := Parse([]byte("From: bob@example.com\r\nSubject: Re: Plan\r\n" + head + "\r\nhi\r\n"))
		if err != nil || h.Auto != auto {
			t.Errorf("%q: auto %v, %v", head, h.Auto, err)
		}
	}
}
