package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	courrier "courrier/mail"

	"github.com/egoist/mygo/ui"
)

func TestRemindIfNoReply(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	shown := notified(a)
	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.SetFolders(acc, []courrier.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Sent", Special: "sent", UIDValidity: 1}}))
	must(st.AddHeaders(acc, "Sent", []courrier.Header{{UID: 1, MessageID: "p@x", FromName: "Jane", FromAddr: "jane@example.com", To: "ann@example.com",
		Subject: "Proposal", Date: time.Now().Add(-time.Hour), Flags: courrier.Flags{Seen: true}}}))
	noted := func() bool { return tt.HasText("Cancel reminder") } // the note's button

	// How often the menu and the reader offer a reminder.
	offered := func() int {
		n := 0
		for _, s := range tt.Texts() {
			if s == "Remind me if no reply" {
				n++
			}
		}

		return n
	}

	// Offered on mine only.
	must(tt.RightClick("Oldest"))
	tt.Frame()

	if offered() != 0 {
		t.Error("offered on Ann's message")
	}

	key(tt, 0, ui.KeyEscape)
	fs, err := st.Folders()
	must(err)

	for _, f := range fs {
		if f.Special == "sent" {
			a.sel = fmt.Sprint("f:", f.ID)
		}
	}

	tt.Frame()
	must(tt.RightClick("Proposal"))
	tt.Frame()

	withMenu := offered()
	key(tt, 0, ui.KeyEscape)

	if withMenu <= offered() || offered() == 0 {
		t.Fatalf("not offered on mine: %d in the menu, %d in the reader", withMenu-offered(), offered())
	}

	a.choose(0)
	a.askRemind(a.targets()[0])
	tt.Frame()
	click(t, tt, 0, "Tomorrow morning")
	sent := a.targets()[0]

	said := slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "If no one replies by") })
	if due, ok := a.reminder(sent); !ok || !due.After(time.Now()) || !noted() || !said {
		t.Fatalf("pending %v %v, noted %v %v", due, ok, noted(), said)
	}

	var palette []string
	for _, c := range a.commands() {
		palette = append(palette, c.name)
	}

	if !slices.Contains(palette, "Remind me if no reply") || !slices.Contains(palette, "Cancel reminder") {
		t.Errorf("palette %v", palette)
	}

	click(t, tt, 0, "Cancel reminder")

	if _, ok := a.reminder(sent); ok || noted() {
		t.Fatal("still pending after cancel")
	}

	// Due, and no one has answered: only once the account has synced since,
	// and while it can; till then the note says it waits for that.
	due := time.Now().Add(-time.Minute)
	must(st.Remind(sent, due))

	for _, s := range []*accountSync{nil, {status: courrier.Status{Updated: due.Add(-time.Hour)}}, {status: courrier.Status{Updated: time.Now(), Err: errors.New("offline")}}} {
		a.syncers[acc] = s
		a.followUps()
		tt.Frame()

		if _, ok := a.reminder(sent); !ok || len(*shown) != 0 || !tt.HasText("Reminder due: waiting for mail to sync to check for a reply.") {
			t.Fatalf("ended on %+v: %+v, texts %q", s, *shown, tt.Texts())
		}
	}

	a.syncers[acc] = &accountSync{status: courrier.Status{Updated: time.Now()}}
	a.followUps()
	m, _, err := st.Message(sent.ID)
	must(err)

	if _, ok := a.reminder(sent); ok || !m.Flagged || len(*shown) != 1 || (*shown)[0].Title != "No reply yet: Proposal" ||
		(*shown)[0].ID != fmt.Sprintf("msg:%d:%d", acc, sent.ID) || (*shown)[0].Group != "jane@example.com" {
		t.Errorf("flagged %v, notified %+v", m.Flagged, *shown)
	}

	// Notifications off for the account: it still ends, without one.
	*a.notifyOn(acc) = false
	must(st.Remind(sent, due))
	a.followUps()

	if _, ok := a.reminder(sent); ok || len(*shown) != 1 {
		t.Errorf("notifications off: pending %v, notified %+v", ok, *shown)
	}
}

// The reminder note coming and going, as on the minute tick, leaves the
// reply under the message as it was: focused, with what's typed.
func TestReminderNoteKeepsReply(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.SetFolders(acc, []courrier.Folder{{Path: "Sent", Special: "sent", UIDValidity: 1}}))
	must(st.AddHeaders(acc, "Sent", []courrier.Header{{UID: 1, MessageID: "p@x", FromAddr: "jane@example.com", To: "ann@example.com",
		Subject: "Proposal", Date: time.Now().Add(-time.Hour), Flags: courrier.Flags{Seen: true}}}))
	fs, err := st.Folders()
	must(err)

	for _, f := range fs {
		if f.Special == "sent" {
			a.sel = fmt.Sprint("f:", f.ID)
		}
	}

	a.load()
	tt.Frame()
	click(t, tt, 0, "Proposal")
	sent := a.targets()[0]
	a.respond("all")
	tt.Frame()
	must(tt.Click("Message"))
	tt.Type("X")
	tt.Frame()

	for _, due := range []time.Time{time.Now().Add(time.Hour), {}} {
		if due.IsZero() {
			must(st.CancelReminder(sent.AccountID, sent.MessageID))
		} else {
			must(st.Remind(sent, due))
		}

		a.loadReminders()
		tt.Frame()
		tt.Type("Y")
		tt.Frame()

		if s := a.reply.doc.Text().String(); !strings.Contains(s, "XY") || !tt.Focused("Message") {
			t.Fatalf("reminder %v: text %q, focused %v", due, s, tt.Focused("Message"))
		}

		tt.Type("X")
		tt.Frame()
	}
}
