package main

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/egoist/mygo/ui"
)

// actionsApp is an offline app with an IMAP account: an Inbox of three
// unread messages, the newest first, and a Trash of one.
func actionsApp(t *testing.T) (*app, *ui.Tester, *store.Store, int64) {
	return actionsAppAt(t, filepath.Join(t.TempDir(), "t.db"))
}

// actionsAppAt is actionsApp on the database at path.
func actionsAppAt(t *testing.T, path string) (*app, *ui.Tester, *store.Store, int64) {
	st, err := store.Open(path, memSecrets{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { st.Close() })
	acc := store.Account{DisplayName: "Jane", Email: "jane@example.com", InUsername: "jane", SMTPUsername: "jane"}
	srv := store.Server{Name: "x", Protocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", Hidden: true}

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.SaveAccount(&acc, &srv, "pw", "pw"))

	must(st.SetFolders(acc.ID, []courrier.Folder{
		{Path: "INBOX", Special: "inbox", UIDValidity: 1, Unread: 3, Total: 3},
		{Path: "Trash", Special: "trash", UIDValidity: 1, Total: 1},
		{Path: "Projects", Delim: "/", UIDValidity: 1},
	}))

	day := time.Date(2026, 10, 20, 10, 0, 0, 0, time.Local)
	must(st.AddHeaders(acc.ID, "INBOX", []courrier.Header{
		{UID: 1, FromName: "Ann", FromAddr: "ann@example.com", Subject: "Oldest", Date: day},
		{UID: 2, FromName: "Bob Lee", FromAddr: "bob@example.com", Subject: "Launch plan", Snippet: "ship the launch on Monday", Date: day.Add(time.Hour)},
		{UID: 3, FromName: "Cy", FromAddr: "cy@example.com", Subject: "Newest", Date: day.Add(2 * time.Hour)},
	}))

	must(st.AddHeaders(acc.ID, "Trash", []courrier.Header{{UID: 1, FromName: "Dee", Subject: "Old junk", Date: day, Flags: courrier.Flags{Seen: true}}}))
	a := newApp(st, func(fn func()) { fn() })
	a.sel = "u:inbox"
	tt := ui.NewTester(a.view, 1100, 900)
	tt.Frame()

	return a, tt, st, acc.ID
}

func click(t *testing.T, tt *ui.Tester, mods ui.Modifiers, s string) {
	t.Helper()

	if err := tt.ClickWith(mods, s); err != nil {
		t.Fatal(err)
	}

	tt.Frame()
}

func key(tt *ui.Tester, mods ui.Modifiers, k ui.Key) {
	tt.Key(mods, k)
	tt.Frame()
}

func actionsOf(st *store.Store, acc int64) []courrier.Action {
	as, _ := st.Actions(acc)
	return as
}

func subjectsShown(a *app) string {
	var out []string
	for _, m := range a.msgs {
		out = append(out, m.Subject)
	}

	return strings.Join(out, ",")
}

func TestJunkAndNotJunk(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	click(t, tt, 0, "Launch plan")
	key(tt, ui.Shift, ui.Key1)

	if got := subjectsShown(a); got != "Newest,Oldest" || !tt.HasText("Moved to Junk") {
		t.Fatalf("after junk: %s", got)
	}

	// The account has no Junk folder: it goes to one named Junk, made on the server.
	if as := actionsOf(st, acc); len(as) != 3 || as[1].Op != "move" || as[1].Dest != "Junk" {
		t.Fatalf("queued %+v", as)
	}

	if err := st.UpdateFolder(acc, courrier.Folder{Path: "Spam", Special: "junk", UIDValidity: 1}); err != nil {
		t.Fatal(err)
	}

	if err := st.AddHeaders(acc, "Spam", []courrier.Header{{UID: 1, FromName: "Eve", Subject: "Real mail", Date: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	fs, _ := st.Folders()
	var spam []store.Message
	for _, f := range fs {
		if f.Path == "Spam" {
			spam, _ = st.Messages(f.ID, 10)
		}
	}

	if len(spam) != 1 || junkLabel(spam) != "Not junk" {
		t.Fatalf("spam %+v", spam)
	}

	a.junk(spam)

	if as := actionsOf(st, acc); len(as) != 4 || as[3].Path != "Spam" || as[3].Dest != "INBOX" {
		t.Errorf("not junk queued %+v", as)
	}
}

func TestArchiveShowsNext(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	click(t, tt, 0, "Launch plan")
	key(tt, 0, ui.KeyE)

	if got := subjectsShown(a); got != "Newest,Oldest" {
		t.Fatalf("after archiving: %s", got)
	}

	if a.cur == nil || a.cur.m.Subject != "Oldest" || !a.chosen.Has(a.cur.m.ID) {
		t.Fatalf("next message not shown: %+v", a.cur)
	}

	if !tt.HasText("Archived") {
		t.Error("no toast")
	}

	// Offline, the move waits for the server, after the read-marking.
	as, _ := st.Actions(acc)
	if len(as) != 3 || as[1].Op != "move" || as[1].Dest != "Archive" {
		t.Errorf("queued %+v", as)
	}

	key(tt, 0, ui.KeyE)
	key(tt, 0, ui.KeyE)

	if len(a.msgs) != 0 || a.cur != nil {
		t.Errorf("e e e left %s, showing %v", subjectsShown(a), a.cur)
	}
}

func TestReadFlagAndKeys(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	click(t, tt, 0, "Newest")

	if !a.msgs[0].Seen {
		t.Fatal("opening didn't mark it read")
	}

	key(tt, 0, ui.KeyU)

	if a.msgs[0].Seen || !tt.HasText("Unread") {
		t.Error("u didn't mark it unread")
	}

	key(tt, 0, ui.KeyU)
	key(tt, 0, ui.KeyS)

	if !a.msgs[0].Seen || !a.msgs[0].Flagged {
		t.Errorf("u, s: %+v", a.msgs[0].Flags)
	}

	if f, _ := a.folder(a.msgs[0].FolderID); f.Unread != 2 {
		t.Errorf("inbox unread %d", f.Unread)
	}

	key(tt, 0, ui.KeyJ)

	if a.cur == nil || a.cur.m.Subject != "Launch plan" {
		t.Errorf("j: %+v", a.cur)
	}

	key(tt, 0, ui.KeyK)

	if a.cur == nil || a.cur.m.Subject != "Newest" {
		t.Errorf("k: %+v", a.cur)
	}

	if as, _ := st.Actions(acc); len(as) != 5 { // seen, unseen, seen, flag, seen (Launch plan)
		t.Errorf("queued %+v", as)
	}
}

func TestMultiSelectDeleteUndo(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	click(t, tt, 0, "Newest")
	click(t, tt, ui.Cmd, "Oldest")

	if a.chosen.Len() != 2 || !tt.HasText("2 messages selected") {
		t.Fatalf("chosen %d: %v", a.chosen.Len(), tt.Texts())
	}

	key(tt, 0, ui.KeyDelete)

	if got := subjectsShown(a); got != "Launch plan" {
		t.Fatalf("after delete: %s", got)
	}

	if err := tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}

	tt.Frame()

	if got := subjectsShown(a); got != "Newest,Launch plan,Oldest" {
		t.Errorf("after undo: %s", got)
	}

	for _, x := range actionsOf(st, acc) { // what remains: marking read the messages shown
		if x.Op != "seen" {
			t.Errorf("undo left %+v", x)
		}
	}

	// Shift-click chooses a run; Esc chooses none.
	click(t, tt, 0, "Newest")
	click(t, tt, ui.Shift, "Oldest")

	if a.chosen.Len() != 3 {
		t.Errorf("shift-click chose %d", a.chosen.Len())
	}

	key(tt, 0, ui.KeyEscape)

	if a.chosen.Len() != 0 || a.cur != nil {
		t.Errorf("esc left %d chosen", a.chosen.Len())
	}
}

func TestDeleteInTrashAsks(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	click(t, tt, 0, "Trash")
	click(t, tt, 0, "Old junk")
	key(tt, ui.Shift, ui.Key3)

	if !a.askExpunge || !tt.HasText("Delete this message for good?") {
		t.Fatalf("no question: %v", tt.Texts())
	}

	key(tt, 0, ui.KeyEnter) // the alert's Delete

	if len(a.msgs) != 0 {
		t.Errorf("still listed: %s", subjectsShown(a))
	}

	if as, _ := st.Actions(acc); len(as) != 1 || as[0].Op != "expunge" {
		t.Errorf("queued %+v", as)
	}
}

func TestContextMenuAndMoveDialog(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	if err := tt.RightClick("Oldest"); err != nil {
		t.Fatal(err)
	}

	chooseItem(tt, "Flag")

	if !a.msgs[2].Flagged {
		t.Error("menu didn't flag it")
	}

	click(t, tt, 0, "Launch plan")
	key(tt, 0, ui.KeyV)

	if !a.movePick {
		t.Fatal("v didn't open the picker")
	}

	tt.Type("proj")
	tt.Frame()
	key(tt, 0, ui.KeyEnter)

	if a.movePick || subjectsShown(a) != "Newest,Oldest" {
		t.Errorf("move: open %v, %s", a.movePick, subjectsShown(a))
	}

	if as, _ := st.Actions(acc); as[len(as)-1].Dest != "Projects" {
		t.Errorf("queued %+v", as)
	}
}

func TestSearchFilters(t *testing.T) {
	a, tt, _, _ := actionsApp(t)
	key(tt, ui.Cmd, ui.KeyF)
	tt.Type("laun")
	tt.Frame()

	if got := subjectsShown(a); got != "Launch plan" {
		t.Fatalf("search: %s", got)
	}

	if !tt.HasText("Launch") || !tt.HasText("All mail") {
		t.Errorf("results: %v", tt.Texts())
	}

	a.searchAll = 1
	a.searchChanged()
	tt.Frame()
	tt.Type(" ju")
	tt.Frame()

	if got := subjectsShown(a); got != "" {
		t.Errorf("both words: %s", got)
	}

	key(tt, 0, ui.KeyEscape)

	if a.query != "" || subjectsShown(a) != "Newest,Launch plan,Oldest" {
		t.Errorf("esc: %q %s", a.query, subjectsShown(a))
	}
}

func TestShortcutsListed(t *testing.T) {
	a, tt, _, _ := actionsApp(t)
	a.sel = "general"
	tt.Frame()

	for _, s := range []string{"Keyboard shortcuts", "#", "⌫", "Move to…", "⌘F"} {
		if !tt.HasText(s) {
			t.Errorf("no %q in %v", s, tt.Texts())
		}
	}
}

func TestShortcutsRebound(t *testing.T) {
	a, tt, _, _ := actionsApp(t)
	a.sel = "general"
	tt.SetSize(1100, 2600) // the whole shortcut list, with room for longer fonts
	tt.Frame()

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(tt.Click("E"))
	tt.Frame()
	key(tt, ui.Alt, ui.KeyX)

	if m, k := bound("E"); m != ui.Alt || k != ui.KeyX || !tt.HasText("⌥X") {
		t.Fatalf("not rebound: %v %v %v", m, k, tt.Texts())
	}

	must(tt.Click("J")) // taken by Reply all
	tt.Frame()
	key(tt, 0, ui.KeyA)

	if m, k := bound("J"); m != 0 || k != ui.KeyJ {
		t.Errorf("took a key in use: %v %v", m, k)
	}

	must(tt.Click("⌘N")) // works everywhere, so not a bare key
	tt.Frame()
	key(tt, 0, ui.KeyX)

	if _, k := bound("⌘N"); k != ui.KeyN {
		t.Errorf("window shortcut took a bare key")
	}

	a.loadShortcuts() // as at the next launch

	if m, k := bound("E"); m != ui.Alt || k != ui.KeyX {
		t.Errorf("not saved: %v %v", m, k)
	}

	tt.Scroll(700, 1000, 0, 5000) // to the page's end, wherever fonts put it
	tt.Frame()
	must(tt.Click("Reset shortcuts"))
	tt.Frame()
	a.loadShortcuts()

	if m, k := bound("E"); m != 0 || k != ui.KeyE {
		t.Errorf("not reset: %v %v", m, k)
	}
}

func TestConversation(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	day := time.Date(2026, 10, 20, 10, 0, 0, 0, time.Local)
	// No references: it joins Launch plan by its subject.
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 4, FromName: "Eve", Subject: "Re: Launch plan", Snippet: "Monday it is", Date: day.Add(3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}

	if m, _, _ := st.MessageByUID(acc, "INBOX", 2); st.SetFlag([]int64{m.ID}, "seen", true) != nil {
		t.Fatal("seen")
	}

	a.reloadMail()
	tt.Frame()

	if len(a.msgs) != 3 || !tt.HasText("Bob Lee, Eve (2) · Inbox") {
		t.Fatalf("rows %q", subjectsShown(a))
	}

	click(t, tt, 0, "Bob Lee, Eve (2) · Inbox")

	if a.cur == nil || a.cur.m.UID != 4 || len(a.cur.thread) != 2 || !tt.HasText("ship the launch on Monday") {
		t.Fatalf("not stacked at the newest unread: %+v", a.cur)
	}

	if m, _, _ := st.MessageByUID(acc, "INBOX", 4); !m.Seen {
		t.Error("the conversation stays unread")
	}

	click(t, tt, 0, "ship the launch on Monday") // the read one, closed, opens

	if a.cur.m.UID != 2 || !a.cur.open[a.cur.m.ID] {
		t.Errorf("opened %d", a.cur.m.UID)
	}

	click(t, tt, 0, "Archive")
	moved := false
	for _, x := range actionsOf(st, acc) {
		moved = moved || x.Op == "move" && len(x.UIDs) == 2
	}

	if !moved {
		t.Errorf("archived %+v", actionsOf(st, acc))
	}

	if subjectsShown(a) != "Newest,Oldest" {
		t.Errorf("left %q", subjectsShown(a))
	}

	// Turned off: a row a message.
	a.set.Threads = false
	a.reloadMail()

	if len(a.msgs) != 2 {
		t.Errorf("ungrouped %q", subjectsShown(a))
	}
}

func TestMuteConversation(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	shown := notified(a)
	day := time.Date(2026, 10, 20, 10, 0, 0, 0, time.Local)
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 4, FromName: "Eve", MessageID: "trip@x", Subject: "Trip", Date: day.Add(3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()

	// Without a Message-ID, no reply could name it: it isn't muted.
	click(t, tt, 0, "Newest")
	key(tt, 0, ui.KeyM)

	if got := subjectsShown(a); got != "Trip,Newest,Launch plan,Oldest" || !tt.HasText("This conversation can't be muted: its mail has no Message-ID.") {
		t.Fatalf("muted without a Message-ID: %s %v", got, tt.Texts())
	}

	click(t, tt, 0, "Trip")
	key(tt, 0, ui.KeyM)

	if got := subjectsShown(a); got != "Newest,Launch plan,Oldest" || !tt.HasText("Muted") {
		t.Fatalf("after muting: %s", got)
	}

	// Undo brings it back, unmuted.
	click(t, tt, 0, "Undo")
	trip, _, _ := st.MessageByUID(acc, "INBOX", 4)
	if muted, _ := st.Muted([]int64{trip.ID}); subjectsShown(a) != "Trip,Newest,Launch plan,Oldest" || len(muted) > 0 {
		t.Fatalf("after undo: %s, muted %v", subjectsShown(a), muted)
	}

	// Undo unmutes it even once the server moved it beyond undoing.
	click(t, tt, 0, "Trip")
	key(tt, 0, ui.KeyM)
	as, _ := st.Actions(acc)
	for _, x := range as {
		if err := st.ActionDone(x.ID, nil); err != nil {
			t.Fatal(err)
		}
	}

	click(t, tt, 0, "Undo")
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 6, FromName: "Eve", MessageID: "trip@x", Subject: "Trip", Date: day.Add(3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()
	trip, _, _ = st.MessageByUID(acc, "INBOX", 6)
	if muted, _ := st.Muted([]int64{trip.ID}); len(muted) > 0 || !tt.HasText("Couldn't undo") {
		t.Fatalf("after a failed undo: muted %v, %v", muted, tt.Texts())
	}

	// Muted, it says so when open, and unmutes from there.
	if _, err := st.Mute([]int64{trip.Thread}); err != nil {
		t.Fatal(err)
	}

	click(t, tt, 0, "Trip")

	if !tt.HasText("You muted this conversation") {
		t.Fatalf("no note: %v", tt.Texts())
	}

	click(t, tt, 0, "Unmute")

	if muted, _ := st.Muted([]int64{trip.ID}); tt.HasText("You muted this conversation") || len(muted) > 0 {
		t.Errorf("still muted: %v", muted)
	}

	// Muted again, a reply skips the Inbox, read and unannounced.
	click(t, tt, 0, "Trip")
	key(tt, 0, ui.KeyM)

	if subjectsShown(a) != "Newest,Launch plan,Oldest" {
		t.Fatalf("not archived: %s", subjectsShown(a))
	}

	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 5, FromName: "Eve", MessageID: "re-trip@x", Refs: []string{"trip@x"}, Subject: "Re: Trip", Date: day.Add(4 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}

	a.notifyNew(acc, a.sortNew(a.newMail(acc, []courrier.NewMail{{Path: "INBOX", UIDs: []uint32{5}}})))

	if len(*shown) != 0 {
		t.Errorf("notified %+v", *shown)
	}

	if _, ok, _ := st.MessageByUID(acc, "INBOX", 5); ok {
		t.Error("the muted reply stays in the Inbox")
	}
}

// Unmuting the conversation open, which takes its banner away, leaves the
// reply under it as it was: focused, with what's typed.
func TestUnmuteKeepsReply(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	must(st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 4, FromName: "Eve", FromAddr: "eve@example.com", MessageID: "trip@x", Subject: "Trip", Date: time.Now()}}))
	trip, _, err := st.MessageByUID(acc, "INBOX", 4)
	must(err)
	_, err = st.Mute([]int64{trip.Thread})
	must(err)
	a.reloadMail()
	tt.Frame()
	click(t, tt, 0, "Trip")
	a.respond("reply")
	tt.Frame()
	must(tt.Click("Message"))
	tt.Type("X")
	tt.Frame()

	if !tt.HasText("You muted this conversation") {
		t.Fatalf("no banner: %v", tt.Texts())
	}

	a.unmute(a.cur.thread)
	tt.Frame()
	tt.Type("Y")
	tt.Frame()

	if s := a.reply.doc.Text().String(); tt.HasText("You muted this conversation") || !strings.Contains(s, "XY") || !tt.Focused("Message") {
		t.Fatalf("after unmuting: text %q, focused %v", s, tt.Focused("Message"))
	}
}

// Muting a message archives its whole conversation's Inbox mail, the list
// showing messages, not conversations.
func TestMuteArchivesConversation(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	a.set.Threads = false
	day := time.Date(2026, 10, 20, 10, 0, 0, 0, time.Local)
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{
		{UID: 4, FromName: "Eve", MessageID: "trip@x", Subject: "Trip", Date: day.Add(3 * time.Hour)},
		{UID: 5, FromName: "Ann", MessageID: "re-trip@x", Refs: []string{"trip@x"}, Subject: "Re: Trip", Date: day.Add(4 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()
	click(t, tt, 0, "Re: Trip")
	key(tt, 0, ui.KeyM)

	if got := subjectsShown(a); got != "Newest,Launch plan,Oldest" {
		t.Errorf("left in the Inbox: %s", got)
	}
}

// When the archive fails, muting says so, not "Muted".
func TestMuteArchiveFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	a, tt, st, acc := actionsAppAt(t, path)
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 4, FromName: "Eve", MessageID: "trip@x", Subject: "Trip"}}); err != nil {
		t.Fatal(err)
	}

	db, err := sqlite.Open(context.Background(), path, sqlite.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	if _, err := db.Execute(context.Background(), "CREATE TRIGGER full BEFORE INSERT ON actions WHEN NEW.op = 'move' BEGIN SELECT RAISE(ABORT, 'disk full'); END"); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()
	click(t, tt, 0, "Trip")
	key(tt, 0, ui.KeyM)

	if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "Couldn't move:") }) || tt.HasText("Muted") {
		t.Errorf("toasts %v", tt.Texts())
	}
}

// When it can't tell whether a conversation is muted, it says so rather
// than showing it as not muted.
func TestMutedUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	_, tt, _, _ := actionsAppAt(t, path)
	db, err := sqlite.Open(context.Background(), path, sqlite.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	if _, err := db.Execute(context.Background(), "DROP TABLE muted"); err != nil {
		t.Fatal(err)
	}

	click(t, tt, 0, "Launch plan")

	if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "Couldn't read the mail cache:") }) {
		t.Errorf("toasts %v", tt.Texts())
	}
}

// Rows of muted conversations say Unmute, open or not, and unmute.
func TestMuteLabel(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{
		{UID: 4, FromName: "Eve", MessageID: "trip@x", Subject: "Trip"},
		{UID: 5, FromName: "Eve", MessageID: "talk@x", Subject: "Talk"},
	}); err != nil {
		t.Fatal(err)
	}

	trip, _, _ := st.MessageByUID(acc, "INBOX", 4)
	talk, _, _ := st.MessageByUID(acc, "INBOX", 5)
	if _, err := st.Mute([]int64{trip.Thread, talk.Thread}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()
	click(t, tt, 0, "Trip")
	click(t, tt, ui.Cmd, "Talk")

	if !tt.HasText("Unmute") || tt.HasText("Mute") {
		t.Fatalf("buttons: %v", tt.Texts())
	}

	key(tt, 0, ui.KeyM)

	if muted, _ := st.Muted([]int64{trip.ID, talk.ID}); len(muted) > 0 {
		t.Errorf("still muted: %v", muted)
	}
}

// A saved shortcut keeps its key when a new one comes with it as default:
// the new one is left without, and the user told, once.
func TestShortcutsNewDefaultTaken(t *testing.T) {
	a, tt, st, _ := actionsApp(t)
	if err := st.SetPref("ui.shortcuts", `{"V":[0,`+strconv.Itoa(int(ui.KeyM))+`]}`); err != nil { // Move to… on M, from before M muted
		t.Fatal(err)
	}

	a.loadShortcuts()
	tt.Frame()

	if !tt.HasText("M is already Move to…, so Mute or unmute has no shortcut: set one in Settings.") {
		t.Errorf("not told: %v", tt.Texts())
	}

	click(t, tt, 0, "Oldest")
	key(tt, 0, ui.KeyM)

	if _, k := bound("M"); !a.movePick || k != ui.KeyUnknown {
		t.Fatalf("M moves %v, mute on %v", a.movePick, k)
	}

	a.loadShortcuts() // as at the next launch
	if _, k := bound("M"); a.toast != "" || k != ui.KeyUnknown {
		t.Errorf("again: %q, mute on %v", a.toast, k)
	}

	a.sel = "general"
	tt.SetSize(1100, 2600) // the whole shortcut list
	tt.Frame()

	if !tt.HasText("—") {
		t.Errorf("no key to set in Settings: %v", tt.Texts())
	}
}
