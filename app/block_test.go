package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	courrier "courrier/mail"
	"courrier/store"
)

func TestBlockSender(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	day := time.Date(2026, 10, 21, 10, 0, 0, 0, time.Local)
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{
		{UID: 4, FromName: "Bob Lee", FromAddr: "BOB@example.com", Subject: "Follow-up", Date: day},
		{UID: 5, FromName: "Jo", FromAddr: "jo.bob@example.com", Subject: "Lookalike", Date: day.Add(time.Hour)},
		{UID: 6, FromName: "Jane", FromAddr: "jane@example.com", Subject: "Note to self", Date: day.Add(2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()

	// Not for the user's own address.
	if err := tt.RightClick("Note to self"); err != nil {
		t.Fatal(err)
	}

	if menu := tt.Menu(); slices.Contains(menu, "Block jane@example.com") || !slices.Contains(menu, "Mark as junk") {
		t.Fatalf("own mail's menu %v", menu)
	}

	tt.CloseMenu()
	click(t, tt, 0, "Launch plan")
	click(t, tt, 0, "Block bob@example.com")

	// It names the account, whose mail alone the rule blocks.
	if !tt.HasText("Block bob@example.com?") || !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "Its mail to jane@example.com in your Inbox") }) {
		t.Fatalf("no alert naming the address and account: %v", tt.Texts())
	}

	click(t, tt, 0, "Block")

	rs, _ := st.Rules()
	if len(rs) != 1 || rs[0].Name != "Block bob@example.com" || rs[0].Query != "from:<bob@example.com>" || !rs[0].Enabled {
		t.Fatalf("rules %+v", rs)
	}

	// Bob's two messages, not the lookalike's.
	if got := subjectsShown(a); got != "Note to self,Lookalike,Newest,Oldest" {
		t.Errorf("left in the Inbox: %s", got)
	}

	var junked []uint32
	for _, x := range actionsOf(st, acc) {
		if x.Op == "move" && x.Dest == "Junk" {
			junked = append(junked, x.UIDs...)
		}
	}

	if slices.Sort(junked); !slices.Equal(junked, []uint32{2, 4}) {
		t.Errorf("moved to Junk: %v", junked)
	}

	// Mail the rule missed: its menu offers Unblock, which deletes the rule.
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 7, FromAddr: "bob@example.com", Subject: "Still here", Date: day.Add(3 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()

	if err := tt.RightClick("Still here"); err != nil {
		t.Fatal(err)
	}

	if err := tt.ChooseMenuItem("Unblock bob@example.com"); err != nil {
		t.Fatal(err)
	}

	tt.Frame()

	if rs, _ := st.Rules(); len(rs) != 0 || !tt.HasText("Unblocked bob@example.com") {
		t.Errorf("after unblock: %+v", rs)
	}

	if got := subjectsShown(a); got != "Still here,Note to self,Lookalike,Newest,Oldest" {
		t.Errorf("unblocking moved mail: %s", got)
	}
}

func TestBlockInPalette(t *testing.T) {
	a, tt, _, _ := actionsApp(t)
	click(t, tt, 0, "Newest")

	var names []string
	for _, c := range a.commands() {
		names = append(names, c.name)
	}

	if !slices.Contains(names, "Block cy@example.com") {
		t.Errorf("palette %v", names)
	}
}

func TestBlockOddSender(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 4, FromAddr: "a @com", Subject: "Odd", Date: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	a.reloadMail()
	tt.Frame()

	// Its rule would match others' mail: not offered.
	if err := tt.RightClick("Odd"); err != nil {
		t.Fatal(err)
	}

	if menu := tt.Menu(); slices.ContainsFunc(menu, func(s string) bool { return strings.HasPrefix(s, "Block") }) {
		t.Errorf("menu %v", menu)
	}
}

func TestUnblockEveryRule(t *testing.T) {
	a, tt, st, acc := actionsApp(t)

	// An old block, off, one moved to every account, on, and one the user
	// renamed and had mark read too.
	junk := []store.RuleAction{{Op: "junk"}}
	off := store.Rule{AccountID: acc, Name: "Block bob@example.com", Query: "from:<bob@example.com>", Actions: junk}
	all := store.Rule{Name: "Block bob@example.com", Query: "from:<bob@example.com>", Actions: junk, Enabled: true}
	noise := store.Rule{AccountID: acc, Name: "Bob noise", Query: "from:<bob@example.com>", Actions: []store.RuleAction{{Op: "quiet"}, {Op: "junk"}, {Op: "read"}}, Enabled: true}
	flag := store.Rule{AccountID: acc, Name: "Block bob@example.com", Query: "from:<bob@example.com>", Actions: []store.RuleAction{{Op: "junk"}, {Op: "flag"}}, Enabled: true}
	for _, r := range []*store.Rule{&off, &all, &noise, &flag} {
		if err := st.SaveRule(r); err != nil {
			t.Fatal(err)
		}
	}

	a.reloadRules()
	tt.Frame()

	if err := tt.RightClick("Launch plan"); err != nil {
		t.Fatal(err)
	}

	if err := tt.ChooseMenuItem("Unblock bob@example.com"); err != nil {
		t.Fatalf("%v in %v", err, tt.Menu())
	}

	tt.Frame()

	// The user's rules lose the block's actions alone, and its name, which
	// no longer says what they do.
	rs, _ := st.Rules()
	if len(rs) != 2 || rs[0].ID != noise.ID || !reflect.DeepEqual(rs[0].Actions, []store.RuleAction{{Op: "read"}}) || !rs[0].Enabled {
		t.Errorf("left %+v", rs)
	}

	if len(rs) == 2 && (rs[1].Name != "from:<bob@example.com>" || !reflect.DeepEqual(rs[1].Actions, []store.RuleAction{{Op: "flag"}})) {
		t.Errorf("kept %+v", rs[1])
	}
}

func TestUndoBlock(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	off := store.Rule{AccountID: acc, Name: "Block cy@example.com", Query: "from:<cy@example.com>", Actions: []store.RuleAction{{Op: "junk"}}}
	if err := st.SaveRule(&off); err != nil {
		t.Fatal(err)
	}

	a.reloadRules()
	tt.Frame()

	// Undo deletes the rule a block made, and turns off again one it
	// turned on, as well as moving the mail back.
	for _, c := range []struct{ row, addr string }{{"Launch plan", "bob@example.com"}, {"Newest", "cy@example.com"}} {
		click(t, tt, 0, c.row)
		click(t, tt, 0, "Block "+c.addr)
		click(t, tt, 0, "Block")
		tt.Frame()

		if err := tt.Click("Undo"); err != nil {
			t.Fatal(err)
		}

		tt.Frame()
	}

	if rs, _ := st.Rules(); len(rs) != 1 || rs[0].ID != off.ID || rs[0].Enabled {
		t.Errorf("rules %+v", rs)
	}

	if got := subjectsShown(a); got != "Newest,Launch plan,Oldest" {
		t.Errorf("after undo: %s", got)
	}
}

// Blocked from mail in Trash, the sender's mail in the Inbox goes to Junk,
// as the alert says, and that in Trash stays.
func TestBlockFromTrash(t *testing.T) {
	a, _, st, acc := actionsApp(t)
	if err := st.AddHeaders(acc, "Trash", []courrier.Header{{UID: 2, FromAddr: "bob@example.com", Subject: "Binned", Flags: courrier.Flags{Seen: true}}}); err != nil {
		t.Fatal(err)
	}

	m, _, _ := st.MessageByUID(acc, "Trash", 2)
	a.block(m)

	var moved []string
	for _, x := range actionsOf(st, acc) {
		if x.Op == "move" {
			moved = append(moved, x.Path+"→"+x.Dest)
		}
	}

	if !slices.Equal(moved, []string{"INBOX→Junk"}) {
		t.Errorf("moved %v", moved)
	}
}

// The message gone while the alert is open: the sender is blocked all the
// same, and the toast says so.
func TestBlockGoneMessage(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	click(t, tt, 0, "Launch plan")
	click(t, tt, 0, "Block bob@example.com")

	m, _, _ := st.MessageByUID(acc, "INBOX", 2)
	if err := st.Expunge([]int64{m.ID}); err != nil {
		t.Fatal(err)
	}

	click(t, tt, 0, "Block")

	if len(a.rules) != 1 || !tt.HasText("Blocked bob@example.com") {
		t.Errorf("rules %+v, texts %v", a.rules, tt.Texts())
	}
}

// A blocked sender's mail read elsewhere first goes to Junk too; read mail
// still isn't notified.
func TestBlockedMailReadElsewhere(t *testing.T) {
	a, _, st, acc := actionsApp(t)
	shown := notified(a)

	if _, err := st.Block(acc, "eve@example.com", "Block eve@example.com"); err != nil {
		t.Fatal(err)
	}

	a.reloadRules()

	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{
		{UID: 4, FromAddr: "eve@example.com", Subject: "Read on the phone", Flags: courrier.Flags{Seen: true}},
		{UID: 5, FromAddr: "ann@example.com", Subject: "Read too", Flags: courrier.Flags{Seen: true}},
	}); err != nil {
		t.Fatal(err)
	}

	a.notifyNew(acc, a.sortNew(a.newMail(acc, []courrier.NewMail{{Path: "INBOX", UIDs: []uint32{4, 5}}})))

	if len(*shown) != 0 {
		t.Errorf("notified %+v", *shown)
	}

	if _, ok, _ := st.MessageByUID(acc, "INBOX", 4); ok {
		t.Error("the blocked sender's mail stays in the Inbox")
	}

	// Other rules leave read mail: it may be mail moved back to the Inbox.
	if _, ok, _ := st.MessageByUID(acc, "INBOX", 5); !ok {
		t.Error("read mail matched by no block left the Inbox")
	}
}

// A read message moved back to the Inbox, which syncs as new, stays there
// though a rule other than a block files such mail, even to Junk.
func TestMovedBackStays(t *testing.T) {
	a, _, st, acc := actionsApp(t)
	for _, op := range []string{"junk", "archive"} {
		if err := st.SaveRule(&store.Rule{AccountID: acc, Name: "Ann", Query: "from:ann@example.com", Actions: []store.RuleAction{{Op: op}}, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}

	a.reloadRules()

	if err := st.AddHeaders(acc, "INBOX", []courrier.Header{{UID: 4, FromAddr: "ann@example.com", Subject: "Keep this", Flags: courrier.Flags{Seen: true}}}); err != nil {
		t.Fatal(err)
	}

	a.sortNew(a.newMail(acc, []courrier.NewMail{{Path: "INBOX", UIDs: []uint32{4}}}))

	if _, ok, _ := st.MessageByUID(acc, "INBOX", 4); !ok {
		t.Error("filed again by the rule")
	}
}

// "Not junk" on a blocked sender's mail unblocks it, or the block would send
// the mail, which syncs as new, back to Junk. Its Undo blocks again.
func TestNotJunkUnblocks(t *testing.T) {
	a, tt, st, acc := actionsApp(t)
	if err := st.UpdateFolder(acc, courrier.Folder{Path: "Spam", Special: "junk", UIDValidity: 1}); err != nil {
		t.Fatal(err)
	}

	if err := st.AddHeaders(acc, "Spam", []courrier.Header{{UID: 1, FromAddr: "eve@example.com", Subject: "Real mail", Date: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Block(acc, "eve@example.com", "Block eve@example.com"); err != nil {
		t.Fatal(err)
	}

	a.reloadRules()

	spam, err := st.MessagesByUID(acc, "Spam", []uint32{1})
	if err != nil || len(spam) != 1 {
		t.Fatal(spam, err)
	}

	a.junk(spam)
	tt.Frame()

	if len(a.blockers(spam[0])) > 0 || !tt.HasText("Moved to Inbox and unblocked the sender") {
		t.Fatalf("still blocked: %+v %v", a.rules, tt.Texts())
	}

	if err := tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}

	tt.Frame()

	if len(a.blockers(spam[0])) == 0 {
		t.Error("Undo left the sender unblocked")
	}
}
