package main

import (
	"strings"
	"testing"
	"time"

	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/ui/richtext"
)

func TestSignature(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	var windows []*compose
	a.openWindow = func(cm *compose) { windows = append(windows, cm) }
	jane := a.accounts[0]
	jane.Signature = "**Jane Doe**\nAcme"
	work := store.Account{DisplayName: "Jane", Email: "jane@work.example", InUsername: "jane", SMTPUsername: "jane", Signature: "Jane at Work"}
	srv := store.Server{Name: "y", Protocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", Hidden: true}
	for _, err := range []error{st.SaveAccount(&jane, nil, "pw", "pw"), st.SaveAccount(&work, &srv, "pw", "pw")} {
		if err != nil {
			t.Fatal(err)
		}
	}

	a.reload()

	if a.accounts[0].Signature != "**Jane Doe**\nAcme" {
		t.Fatalf("not saved: %+v", a.accounts[0])
	}

	a.newMessage()
	cm := windows[0]
	if cm.d.Text != "\n\n-- \nJane Doe\nAcme" {
		t.Fatalf("new message %q", cm.d.Text)
	}

	cm.from = a.fromOf(work.ID)
	cm.syncFields()

	if cm.d.Text != "\n\n-- \nJane at Work" {
		t.Fatalf("not swapped: %q", cm.d.Text)
	}

	cm.doc.SetText(mdText("Hi\n\n-- \nJane at Work, edited"))
	cm.from = a.fromOf(acc)
	cm.syncFields()

	if cm.d.Text != "Hi\n\n-- \nJane at Work, edited" {
		t.Fatalf("edited signature swapped: %q", cm.d.Text)
	}

	// The plain-text part keeps the "-- " line.
	raw, _, err := courrier.Build(courrier.Draft{From: "jane@example.com", To: "bob@example.com", Subject: "x", Text: "Hi\n\n-- \nJane"}, time.Now())
	if _, b, _ := courrier.Parse(raw); err != nil || !strings.Contains(b.Text, "\r\n-- \r\nJane") {
		t.Errorf("plain text %q %v", b.Text, err)
	}

	// Replies: above the quote.
	click(t, tt, 0, "Launch plan")
	a.respond("reply")

	if r := a.reply.d.Text; !strings.HasPrefix(r, "\n\n-- \nJane Doe\nAcme\n\nOn ") {
		t.Errorf("reply %q", r)
	}
}

func TestMailtoLink(t *testing.T) {
	a, _, _, _ := actionsApp(t)
	var windows []*compose
	a.openWindow = func(cm *compose) { windows = append(windows, cm) }
	a.openMailto("mailto:bob@example.com?cc=ann@example.com&subject=Launch%20plan&body=Hi")

	if len(windows) != 1 {
		t.Fatalf("windows %d", len(windows))
	}

	cm := windows[0]
	if strings.Join(cm.to, ",") != "bob@example.com" || strings.Join(cm.cc, ",") != "ann@example.com" || cm.d.Subject != "Launch plan" || cm.d.Text != "Hi" {
		t.Errorf("draft %v %v %+v", cm.to, cm.cc, cm.d)
	}

	a.openMailto("http://example.com")
	shown := false
	a.showWindow = func() { shown = true }
	a.secondInstance([]string{"mailto:bob@example.com"})

	if len(windows) != 1 || shown {
		t.Errorf("bad link or mailto: second launch: windows %d shown %v", len(windows), shown)
	}

	a.secondInstance(nil)

	if !shown {
		t.Error("second launch didn't show the window")
	}
}

func TestIdentities(t *testing.T) {
	a, _, st, acc := actionsApp(t)
	var windows []*compose
	a.openWindow = func(cm *compose) { windows = append(windows, cm) }

	if err := st.SetIdentities(acc, []store.Identity{{Name: "Help", Email: "help@example.com", Signature: "The help desk"}, {Name: "Jane", Email: "jane@list.example"}}); err != nil {
		t.Fatal(err)
	}

	a.reload()

	// Compose lists them; picking one takes its signature, and the draft keeps it.
	a.newMessage()
	cm := windows[0]
	cm.from = "Help <help@example.com>"
	cm.syncFields()

	if cm.d.AccountID != acc || cm.d.Text != "\n\n-- \nThe help desk" {
		t.Fatalf("identity picked: %+v", cm.d)
	}

	// One without a signature drops it, and switching back restores it.
	for _, tc := range []struct{ from, want string }{{"Jane <jane@list.example>", ""}, {"Help <help@example.com>", "\n\n-- \nThe help desk"}} {
		cm.from = tc.from
		cm.syncFields()

		if cm.d.Text != tc.want {
			t.Fatalf("%s: %q", tc.from, cm.d.Text)
		}
	}

	cm.saveLocal()
	ds, _ := st.OpenDrafts()
	if len(ds) != 1 || ds[0].From != "Help <help@example.com>" {
		t.Fatalf("draft From %+v", ds)
	}

	ids := a.identsOf(a.accounts[0])
	for _, tc := range []struct {
		to, cc    string
		delivered []string
		want      string
	}{
		{"Bob <bob@x.com>, help@EXAMPLE.com", "jane@list.example", nil, "help@example.com"},
		{"bob@x.com", "Jane <jane@list.example>", nil, "jane@list.example"},
		{"list@x.com", "", []string{"<jane@list.example>"}, "jane@list.example"},
		{"list@x.com", "", nil, "jane@example.com"},
	} {
		if got := replyIdent(ids, tc.to, tc.cc, tc.delivered); got.Email != tc.want {
			t.Errorf("%q %q %v: %s, want %s", tc.to, tc.cc, tc.delivered, got.Email, tc.want)
		}
	}

	if got := deliveredTo([]byte("Delivered-To: jane@list.example\r\nSubject: x\r\n\r\n")); len(got) != 1 || got[0] != "jane@list.example" {
		t.Errorf("Delivered-To %v", got)
	}

	if !strings.Contains(strings.Join(a.myAddrs(), ","), "help@example.com") {
		t.Error("Reply all keeps my other addresses")
	}
}

// A message without an address to answer says so instead of opening a reply.
func TestReplyNoAddress(t *testing.T) {
	a, tt, _, _ := actionsApp(t)
	click(t, tt, 0, "Launch plan")
	a.cur.m.FromAddr = ""
	a.respond("reply")

	if a.reply != nil || !strings.HasPrefix(a.toast, "Can't reply") {
		t.Fatalf("reply %v toast %q", a.reply, a.toast)
	}

	a.toast = ""
	a.respond("forward")

	if a.reply == nil || a.toast != "" {
		t.Fatalf("forward: reply %v toast %q", a.reply, a.toast)
	}
}

// A reply opens under its message; opening another message discards it
// unedited and keeps it as a draft once written in.
func TestReplyUnder(t *testing.T) {
	a, tt, st, _ := actionsApp(t)
	var windows []*compose
	a.openWindow = func(cm *compose) { windows = append(windows, cm) }

	click(t, tt, 0, "Launch plan")
	a.respond("reply")
	tt.Frame()

	if a.reply == nil || len(windows) != 0 || !tt.HasText("Re: Launch plan") {
		t.Fatalf("reply %v windows %d", a.reply, len(windows))
	}

	click(t, tt, 0, "Newest")

	if a.reply != nil {
		t.Fatal("reply still shown")
	}

	if ds, _ := st.OpenDrafts(); len(ds) != 0 {
		t.Fatalf("unedited reply kept: %+v", ds)
	}

	a.respond("all")
	tt.Frame()
	a.reply.doc.Edit(func(e *richtext.Edit) { e.ReplaceString(0, 0, "Sounds good.", richtext.Attributes{}) })
	tt.Frame()
	click(t, tt, 0, "Oldest")

	if a.reply != nil {
		t.Fatal("reply still shown")
	}

	if ds, _ := st.OpenDrafts(); len(ds) != 1 || !strings.HasPrefix(ds[0].Text, "Sounds good.") {
		t.Fatalf("edited reply not kept: %+v", ds)
	}

	// Pop out moves it to a window, which reopens next launch; under its
	// message, saved or not, it doesn't.
	a.respond("forward")
	tt.Frame()
	cm := a.reply
	cm.saveLocal()

	if ds, _ := st.OpenDrafts(); len(ds) != 1 {
		t.Fatalf("reply under its message to reopen: %+v", ds)
	}

	a.popOut()

	if a.reply != nil || len(windows) != 1 || windows[0] != cm {
		t.Fatalf("pop out: reply %v windows %d", a.reply, len(windows))
	}

	if ds, _ := st.OpenDrafts(); len(ds) != 2 {
		t.Fatalf("popped out not to reopen: %+v", ds)
	}
}

// Each list view shows the messages.
func TestListViews(t *testing.T) {
	a, tt, _, _ := actionsApp(t)
	for _, v := range views {
		a.set.View = v
		tt.Frame()

		if !tt.HasText("Launch plan") {
			t.Errorf("%s: %v", v, tt.Texts())
		}
	}
}

func TestMentionsFile(t *testing.T) {
	fwd := courrier.Forward(courrier.Original{Header: courrier.Header{Subject: "Plan"}, Body: courrier.Body{Text: "The plan is attached."}}, nil)
	for _, c := range []struct {
		name string
		text richtext.Text
		want bool
	}{
		{"english", richtext.NewText("I've ATTACHED the plan."), true},
		{"french", richtext.NewText("Voici la pièce jointe."), true},
		{"japanese", richtext.NewText("資料を添付します。"), true},
		{"none", richtext.NewText("See you at noon."), false},
		{"quoted", richtext.ParseHTML("<p>Thanks!</p><blockquote><p>See the attached plan.</p></blockquote>"), false},
		{"forwarded", draftText(store.Draft{Draft: fwd}), false},
		{"above a forward", draftText(store.Draft{Draft: courrier.Draft{HTML: "<p>Attached, as promised.</p>" + fwd.HTML}}), true},
	} {
		if got := mentionsFile(c.text); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSendAsksForFile(t *testing.T) {
	a, _, _, _ := actionsApp(t)
	var windows []*compose
	a.openWindow = func(cm *compose) { windows = append(windows, cm) }
	a.newMessage()
	cm := windows[0]
	cm.to = []string{"pal@example.com"}
	cm.doc.SetText(richtext.NewText("The plan is attached."))
	cm.sendAt(time.Time{})

	if !cm.askSubject || cm.askFile || len(a.outbox) != 0 {
		t.Fatalf("no subject: ask subject %v, file %v, outbox %d", cm.askSubject, cm.askFile, len(a.outbox))
	}

	cm.askSubject = false
	cm.send(true, false) // Send without a subject: the attachment is asked next

	if !cm.askFile || len(a.outbox) != 0 {
		t.Fatalf("no file: ask %v, outbox %d", cm.askFile, len(a.outbox))
	}

	cm.askFile = false
	cm.d.Attached = []store.DraftFile{{File: courrier.File{Name: "plan.txt", MIMEType: "text/plain", Data: []byte("plan")}}}
	cm.send(true, false)

	if cm.askFile || len(cm.errs) > 0 || len(a.outbox) != 1 {
		t.Fatalf("with a file: ask %v, errs %v, outbox %d", cm.askFile, cm.errs, len(a.outbox))
	}
}

func TestUndoSendSetting(t *testing.T) {
	a, tt, st, _ := actionsApp(t)
	a.sel = "general"
	tt.SetSize(1100, 1600) // the field is below the fold
	tt.Frame()
	click(t, tt, 0, "5 seconds")
	click(t, tt, 0, "20 seconds")

	if a.set.UndoSend != 20 || !strings.Contains(st.Pref("ui.settings"), `"UndoSend":20`) {
		t.Fatalf("not saved: %d, %s", a.set.UndoSend, st.Pref("ui.settings"))
	}

	var windows []*compose
	a.openWindow = func(cm *compose) { windows = append(windows, cm) }
	a.newMessage()
	cm := windows[0]
	cm.to, cm.d.Subject = []string{"pal@example.com"}, "Hi"
	cm.doc.SetText(richtext.NewText("Hello"))
	start := time.Now()
	cm.sendAt(time.Time{})

	if len(a.outbox) != 1 || a.undoID == 0 {
		t.Fatalf("outbox %+v, undo %d", a.outbox, a.undoID)
	}

	if wait := a.outbox[0].SendAfter.Sub(start); wait < 19*time.Second || wait > 21*time.Second {
		t.Errorf("waits %v, want 20s", wait)
	}

	// The outbox shows it as sending, not as scheduled for later.
	a.sel = "u:outbox"
	tt.Frame()

	if tt.HasText("Send now") {
		t.Errorf("shown as scheduled")
	}
}
