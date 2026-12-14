package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/ui"
)

func TestStack(t *testing.T) {
	shape := func(n int, open ...int) string {
		cards := stack(n, func(i int) bool {
			for _, o := range open {
				if o == i {
					return true
				}
			}
			return false
		}, false)

		var out []string
		for _, c := range cards {
			if c.more > 0 {
				out = append(out, fmt.Sprint("+", c.more))
			} else {
				out = append(out, fmt.Sprint(c.i))
			}
		}

		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		got, want string
	}{
		{shape(3, 2), "0 1 2"},
		{shape(4, 3), "0 1 2 3"},
		{shape(6, 5), "0 +3 4 5"},          // a long run folds, but its last
		{shape(8, 3, 7), "0 1 2 3 +2 6 7"}, // an unread one in the middle stays
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestSplitQuote(t *testing.T) {
	body, quote := splitQuote("Sounds good.\n\nOn Mon, Oct 20, 2026 at 10:00 Bob <b@x> wrote:\n> Monday?\n>\n> Bob\n")
	if body != "Sounds good." || !strings.HasPrefix(quote, "On Mon") {
		t.Errorf("%q / %q", body, quote)
	}

	if b, q := splitQuote("> what?\nThis.\n> and?\nThat."); q != "" || b == "" {
		t.Errorf("interleaved split: %q", q)
	}

	if _, q := splitQuote("> only a quote"); q != "" {
		t.Errorf("all quote split: %q", q)
	}

	if b, q := splitQuote("Yes.\n-----Original Message-----\nFrom: Bob\nMonday?"); b != "Yes." || q == "" {
		t.Errorf("outlook %q / %q", b, q)
	}
}

func TestConversationPage(t *testing.T) {
	m := func(id int64, from, special string, seen bool) store.Message {
		return store.Message{ID: id, Special: special, Header: courrier.Header{FromName: from, Snippet: "snip" + from, Flags: courrier.Flags{Seen: seen}}}
	}
	r := &reader{thread: []store.Message{m(1, "Bob", "inbox", true), m(2, "", "sent", true), m(3, "Bob", "inbox", false)},
		bodies: map[int64]courrier.Body{
			1: {Text: "Monday?"},
			2: {Text: "Yes.\n\nOn Mon Bob wrote:\n> Monday?"},
			3: {HTML: `<html><head><style>p { color: red }</style><script>x()</script></head><body style="margin:0"><p>Great</p><div class="gmail_quote">old</div></body></html>`,
				Meta: courrier.Meta{Unsubscribe: []string{"https://example.com/u"}}},
		},
		open: map[int64]bool{}, wasSeen: map[int64]bool{1: true, 2: true}, view: 1}
	r.m = r.thread[2]
	dark, _ := styled(ui.DarkTheme(), "System", 13)
	page := r.conversationPage(pageTheme(dark, palette{}, false))
	for _, want := range []string{
		`<details class="msg">`, // read, closed
		`<details class="msg unread" open>`,
		`<span class="name">me</span>`,
		`@scope (#m3) {p { color: red }}`,
		`<div id="m3" class="html" style="margin:0"><p>Great</p>`,
		`<label class="ql" for="q3"`,
		`<details class="q"><summary title="Show quoted text">•••</summary>`,
		`courrier://reply/3`,
		`color-scheme: dark; --bg: rgba(17,17,19,1.000)`,
		`.html { background: #fff;`, // HTML mail on white in the dark
	} {
		if !strings.Contains(page, want) {
			t.Errorf("no %s in\n%s", want, page)
		}
	}

	if strings.Contains(page, "x()") {
		t.Error("the script stayed")
	}
}

// Dark HTML mail inverts mail in a dark theme only, and leaves a mail
// with its own dark styles to them.
func TestPageThemeInvert(t *testing.T) {
	dark, _ := styled(ui.DarkTheme(), "Dark", 13)
	light, _ := styled(ui.LightTheme(), "Light", 13)
	for _, c := range []struct {
		th         *ui.Theme
		invert     bool
		white, inv bool
	}{
		{dark, false, true, false},
		{dark, true, false, true},
		{light, true, false, false},
	} {
		css := pageTheme(c.th, palette{}, c.invert)
		if strings.Contains(css, ".html { background: #fff;") != c.white || strings.Contains(css, "filter: invert(1)") != c.inv {
			t.Errorf("dark %v, invert %v: %s", c.th.Dark, c.invert, css)
		}
	}

	if h := scopedHTML(`<style>@media (prefers-color-scheme: dark) { p { color: #eee } }</style><p>hi</p>`, "m1"); !strings.Contains(h, `class="html own-dark"`) {
		t.Errorf("own dark styles not marked: %q", h)
	}
}

func TestAppearances(t *testing.T) {
	for _, n := range appearances[1:] {
		l, ok := looks[n]
		if !ok {
			t.Fatalf("no look for %q", n)
		}

		if th, _ := styled(ui.LightTheme(), n, 13); th.Dark != l.dark {
			t.Errorf("%s: Dark = %v", n, th.Dark)
		}
	}

	if th, _ := styled(ui.DarkTheme(), "System", 13); !th.Dark || th.Background != ui.Hex(looks["Dark"].bg) {
		t.Error("System on a dark system isn't Dark")
	}
}

// The page shows Figtree, embedded, as the app does.
func TestPageFont(t *testing.T) {
	th, _ := styled(ui.LightTheme(), "Light", 13)
	page := (&reader{}).conversationPage(pageTheme(th, palette{}, false))
	for _, want := range []string{`@font-face { font-family: "Figtree"; font-weight: 400; src: url(data:font/ttf;base64,`, `--font: "Figtree", -apple-system`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// A document's chip opens it, with Save beside it; a program, or anything
// when there's nowhere to open files from, gets only Save.
func TestPageAttachmentLinks(t *testing.T) {
	b := courrier.Body{Text: "hi", Attachments: []courrier.Attachment{{Filename: "report.pdf", Part: "2"}, {Filename: "setup.exe", Part: "3"}}}
	r := &reader{thread: []store.Message{{ID: 7}}, bodies: map[int64]courrier.Body{7: b}, open: map[int64]bool{}, wasSeen: map[int64]bool{}, openFiles: true}
	page := r.conversationPage("")
	for link, want := range map[string]bool{
		"courrier://open/7?part=2": true,
		"courrier://save/7?part=2": true,
		"courrier://open/7?part=3": false,
		"courrier://save/7?part=3": true,
	} {
		if strings.Contains(page, link) != want {
			t.Errorf("%s shown: %v", link, !want)
		}
	}

	r.openFiles = false
	if page := r.conversationPage(""); strings.Contains(page, "courrier://open/") || !strings.Contains(page, "courrier://save/7?part=2") {
		t.Errorf("nowhere to open files from:\n%s", page)
	}
}

// The card's attachments, like the page's.
func TestCardAttachmentButtons(t *testing.T) {
	a := &app{}
	b := courrier.Body{Attachments: []courrier.Attachment{{Filename: "report.pdf", Part: "2"}, {Filename: "setup.exe", Part: "3"}}}
	tt := ui.NewTester(func(c *ui.Context) { a.cardAttachments(c, store.Message{}, b) }, 800, 200)
	for _, opens := range []bool{false, true} {
		if opens {
			a.openPath = func(string) error { return nil }
		}

		tt.Frame()

		for name, want := range map[string]bool{"report.pdf": opens, "setup.exe": false} {
			if _, ok := tt.Find(locales.ConvOpenNamed(name)); ok != want {
				t.Errorf("open path %v: Open %s shown: %v", opens, name, ok)
			}

			if _, ok := tt.Find(locales.ConvSaveNamed(name)); !ok {
				t.Errorf("open path %v: no Save %s", opens, name)
			}
		}
	}
}

// The page's open/ and save/ links act on the part they name.
func TestPageLinkAttachments(t *testing.T) {
	a, m, at := openFixture(t)
	opened, asked := make(chan string, 1), make(chan string, 1)
	a.openPath = func(path string) error { opened <- path; return nil }
	a.saveFile = func(_, name string) (string, error) { asked <- name; return "", nil }
	a.cur = &reader{thread: []store.Message{m}, bodies: map[int64]courrier.Body{m.ID: {Attachments: []courrier.Attachment{at}}}}
	link := func(act, part string) *url.URL {
		u, _ := url.Parse(fmt.Sprintf("courrier://%s/%d?part=%s", act, m.ID, url.QueryEscape(part)))
		return u
	}

	a.pageLink(link("open", at.Part))
	if path := <-opened; filepath.Base(path) != "a.pdf" {
		t.Errorf("opened %s", path)
	}

	a.pageLink(link("save", at.Part))
	if name := <-asked; name != "a.pdf" {
		t.Errorf("save dialog got %q", name)
	}

	a.pageLink(link("open", "9"))
	a.pageLink(link("save", "9"))
	select {
	case path := <-opened:
		t.Errorf("a part it hasn't opened %s", path)
	case name := <-asked:
		t.Errorf("a part it hasn't asked to save %s", name)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestScopedHTMLDropsTrackers(t *testing.T) {
	h := scopedHTML(`<p>hi</p><img src="https://t.example.com/o.gif" width="1" height="1"><img src="https://cdn.example.com/logo.png" width="80">`, "m1")
	if strings.Contains(h, "t.example.com") || !strings.Contains(h, "cdn.example.com/logo.png") {
		t.Errorf("trackers not dropped, or images with them: %q", h)
	}

	// Without its img, a picture loads none of its sources.
	h = scopedHTML(`<picture><source srcset="https://t.example.com/p.gif"><img src="data:image/gif;base64,R0lG" width="1" height="1"></picture>`, "m1")
	if strings.Contains(h, "<img") {
		t.Errorf("a picture's tracker kept: %q", h)
	}

	h = scopedHTML(`<svg><image xlink:href="https://t.example.com/p.gif" width="1" height="1"/></svg><video poster="https://t.example.com/v.gif" width="1"></video>`, "m1")
	if strings.Contains(h, "t.example.com") {
		t.Errorf("an SVG or video tracker kept: %q", h)
	}

	dark := `<style>@media (prefers-color-scheme: dark) { .dk { display: block !important } }</style><img class="dk" src="https://cdn.example.com/logo-white.png" style="display:none">`
	if h := scopedHTML(dark, "m1"); !strings.Contains(h, "logo-white.png") {
		t.Errorf("the dark mode logo dropped: %q", h)
	}
}

// A page's answer link answers its message's invite, only with an answer
// an invite takes.
func TestPageLinkRSVP(t *testing.T) {
	a, _, st, _ := actionsApp(t)
	m := a.msgs[0]
	inv := &courrier.Invite{Method: "REQUEST", UID: "u1", OrganizerAddr: "ann@example.com", Attendees: []string{"jane@example.com"}}
	r := &reader{thread: []store.Message{m}, bodies: map[int64]courrier.Body{m.ID: {Meta: courrier.Meta{Invite: inv}}}, mine: a.myAddrs(), answers: map[string]string{},
		mineIn: a.myAddrsIn()}
	a.cur = r

	for _, link := range []string{"courrier://rsvp/%d?answer=MAYBE", "courrier://rsvp/%d?answer=accepted", "courrier://rsvp/9%d?answer=ACCEPTED", "courrier://rsvp/%d?answer=ACCEPTED"} {
		u, _ := url.Parse(fmt.Sprintf(link, m.ID))
		a.pageLink(u)
	}

	if out, _ := st.AllOutbox(); len(out) != 1 || r.answers[rsvpPref(*inv, "jane@example.com")] != "ACCEPTED" {
		t.Errorf("%d answers sent, kept %v", len(out), r.answers)
	}
}
