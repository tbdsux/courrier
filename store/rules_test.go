package store

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"courrier/mail"
)

func TestRulesStorage(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	a := Rule{Name: "Receipts", Query: "subject:receipt", Actions: []RuleAction{{Op: "move", Folder: "Receipts"}, {Op: "read"}}, Enabled: true}
	b := Rule{AccountID: acc, Name: "Boss", Query: "from:boss", Actions: []RuleAction{{Op: "flag"}}}
	must(t, s.SaveRule(&a))
	must(t, s.SaveRule(&b))
	rs, err := s.Rules()
	must(t, err)

	if len(rs) != 2 || rs[0].Name != "Receipts" || rs[1].AccountID != acc || rs[1].Enabled || !reflect.DeepEqual(rs[0].Actions, a.Actions) {
		t.Fatalf("rules %+v", rs)
	}

	must(t, s.SetRuleOrder([]int64{b.ID, a.ID}))
	b.Enabled = true
	must(t, s.SaveRule(&b))
	must(t, s.DeleteRule(a.ID))

	if rs, _ = s.Rules(); len(rs) != 1 || rs[0].ID != b.ID || !rs[0].Enabled {
		t.Fatalf("after reorder and delete: %+v", rs)
	}
}

func TestApplyRules(t *testing.T) {
	s, _ := open(t)
	acc, _ := imapInbox(t, s, 0)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Receipts", UIDValidity: 1}}))

	hs := []mail.Header{
		{UID: 1, FromAddr: "shop@x.com", Subject: "Your receipt", Date: time.Unix(1001, 0)},
		{UID: 2, FromAddr: "boss@x.com", Subject: "Your receipt too", Date: time.Unix(1002, 0)},
		{UID: 3, FromAddr: "news@x.com", Subject: "Weekly news", Date: time.Unix(1003, 0)},
		{UID: 4, FromAddr: "pal@x.com", Subject: "Lunch?", Date: time.Unix(1004, 0)},
	}
	must(t, s.AddHeaders(acc, "INBOX", hs))
	ms, err := s.Messages(folderNamed(t, s, "INBOX").ID, 10)
	must(t, err)

	rules := []Rule{
		{Query: "from:boss", Actions: []RuleAction{{Op: "flag"}}, Enabled: true},
		{Query: "subject:receipt", Actions: []RuleAction{{Op: "read"}, {Op: "move", Folder: "Receipts"}}, Enabled: true},
		{Query: "subject:receipt", Actions: []RuleAction{{Op: "delete"}}, Enabled: true}, // after a move: never
		{Query: "from:news", Actions: []RuleAction{{Op: "quiet"}, {Op: "archive"}}, Enabled: true},
		{Query: "from:pal", Actions: []RuleAction{{Op: "delete"}}},                                    // disabled
		{AccountID: acc + 1, Query: "from:pal", Actions: []RuleAction{{Op: "delete"}}, Enabled: true}, // another account's
	}
	notify, matched, err := s.ApplyRules(ms, rules)
	must(t, err)

	if matched != 3 {
		t.Errorf("matched %d", matched)
	}

	var subjects []string
	for _, m := range notify {
		subjects = append(subjects, m.Subject)

		if m.Subject != "Lunch?" && !m.Seen {
			t.Errorf("%s not read after the rules", m.Subject)
		}
	}

	if !reflect.DeepEqual(subjects, []string{"Lunch?", "Your receipt too", "Your receipt"}) {
		t.Errorf("notify %v", subjects)
	}

	if left, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10); len(left) != 1 || left[0].Subject != "Lunch?" {
		t.Errorf("left in the Inbox: %+v", left)
	}

	type act struct {
		op, path, dest string
		uids           []uint32
	}

	var got []act
	for _, a := range actions(t, s, acc) {
		got = append(got, act{a.Op, a.Path, a.Dest, a.UIDs})
	}

	want := []act{{"seen", "INBOX", "", []uint32{2, 1}}, {"flag", "INBOX", "", []uint32{2}},
		{"move", "INBOX", "Archive", []uint32{3}}, {"move", "INBOX", "Receipts", []uint32{2, 1}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("queued %+v\nwant %+v", got, want)
	}
}

func TestBlock(t *testing.T) {
	s, _ := open(t)
	acc, _ := imapInbox(t, s, 0)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Spam", Special: "junk", UIDValidity: 1}}))
	r, err := s.Block(acc, "Spam@X.com", "Block spam@x.com")
	must(t, err)

	rs, _ := s.Rules()
	if got := Blockers(rs, acc, "spam@x.com"); len(got) != 1 || got[0].ID != r.ID || !got[0].Enabled || got[0].Name != "Block spam@x.com" {
		t.Fatalf("blockers %+v in %+v", got, rs)
	}

	if got := Blockers(rs, acc+1, "spam@x.com"); len(got) != 0 {
		t.Error("blocks the address for another account")
	}

	// Blocked again once the rule is off: the same rule, on again.
	r.Enabled = false
	must(t, s.SaveRule(&r))
	again, err := s.Block(acc, "spam@x.com", "Block again")
	must(t, err)

	if rs, _ = s.Rules(); len(rs) != 1 || again.ID != r.ID || !rs[0].Enabled || rs[0].Name != "Block spam@x.com" {
		t.Fatalf("blocked again: %+v", rs)
	}

	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{
		{UID: 1, FromAddr: "spam@x.com", Subject: "Buy now", Date: time.Unix(1001, 0)},
		{UID: 2, FromAddr: "joe.spam@x.com", Subject: "Hi", Date: time.Unix(1002, 0)},
		{UID: 3, FromAddr: "spam@x.com.au", Subject: "G'day", Date: time.Unix(1003, 0)},
		{UID: 4, FromName: "spam@x.com", FromAddr: "pal@y.com", Subject: "Named so", Date: time.Unix(1004, 0)},
	}))
	must(t, s.AddHeaders(acc, "Spam", []mail.Header{{UID: 1, FromAddr: "spam@x.com", Subject: "Junked", Date: time.Unix(1000, 0)}}))

	// What a block moves now: the sender's mail in the Inbox alone.
	if got, err := s.InboxFrom(acc, "SPAM@x.com"); err != nil || len(got) != 1 || got[0].Subject != "Buy now" {
		t.Errorf("in the Inbox from it: %+v %v", got, err)
	}

	ms, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10)

	// A rule of a newer version, whose op this one doesn't know, does nothing.
	if _, _, err := s.ApplyRules(ms, []Rule{{Query: "from:pal", Actions: []RuleAction{{Op: "teleport"}}, Enabled: true}}); err != nil || len(actions(t, s, acc)) != 0 {
		t.Fatalf("unknown op: %v %+v", err, actions(t, s, acc))
	}

	notify, matched, err := s.ApplyRules(ms, rs)
	must(t, err)

	if as := actions(t, s, acc); matched != 1 || len(as) != 1 || as[0].Dest != "Spam" || !reflect.DeepEqual(as[0].UIDs, []uint32{1}) {
		t.Errorf("matched %d, queued %+v", matched, as)
	}

	if len(notify) != 3 || slices.ContainsFunc(notify, func(m Message) bool { return m.UID == 1 }) {
		t.Errorf("notifies of %+v", notify)
	}

	must(t, s.DeleteRule(r.ID))

	if rs, _ = s.Rules(); len(rs) != 0 {
		t.Errorf("unblocked: %+v", rs)
	}
}

func TestBlockFirst(t *testing.T) {
	s, _ := open(t)
	acc, _ := imapInbox(t, s, 0)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Spam", Special: "junk", UIDValidity: 1}}))
	deals := Rule{Name: "Deals", Query: "from:x.com", Actions: []RuleAction{{Op: "archive"}}, Enabled: true}
	must(t, s.SaveRule(&deals))
	r, err := s.Block(acc, "spam@x.com", "Block spam@x.com")
	must(t, err)

	// Turned on again, it goes first again, before a rule made since.
	r.Enabled = false
	must(t, s.SaveRule(&r))
	later := Rule{Name: "Later", Query: "from:spam", Actions: []RuleAction{{Op: "delete"}}, Enabled: true}
	must(t, s.SaveRule(&later))
	_, err = s.Block(acc, "spam@x.com", "Block spam@x.com")
	must(t, err)

	rs, _ := s.Rules()
	if len(rs) != 3 || rs[0].ID != r.ID || rs[1].ID != deals.ID || rs[2].ID != later.ID {
		t.Fatalf("rules %+v", rs)
	}

	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{{UID: 1, FromAddr: "spam@x.com", Subject: "Buy now", Date: time.Unix(1001, 0)}}))
	ms, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10)
	_, _, err = s.ApplyRules(ms, rs)
	must(t, err)

	if as := actions(t, s, acc); len(as) != 1 || as[0].Dest != "Spam" {
		t.Errorf("queued %+v", as)
	}
}

func TestBlockOddAddress(t *testing.T) {
	s, _ := open(t)
	acc, _ := imapInbox(t, s, 0)

	// A space would split the rule's query into words that match others'
	// mail; without an @ it isn't the exact form.
	for _, addr := range []string{"a @com", `"a b"@x.com`, `a"b@x.com`, "mailer-daemon"} {
		if Blockable(addr) {
			t.Errorf("%q blockable", addr)
		}

		if _, err := s.Block(acc, addr, "Block"); err == nil {
			t.Errorf("blocked %q", addr)
		}
	}

	if rs, _ := s.Rules(); len(rs) != 0 || !Blockable("Bob.Lee+x@Shop.example") {
		t.Errorf("rules %+v", rs)
	}
}

func TestSnooze(t *testing.T) {
	s, _ := open(t)
	acc, _ := imapInbox(t, s, 0)
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{{UID: 1, MessageID: "<a@x>", Subject: "Hi", Date: time.Unix(5000, 0)}}))
	ms, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10)
	m := ms[0]
	wake := time.Now().Add(-time.Minute)
	must(t, s.Snooze([]int64{m.ID}, wake))

	if as := actions(t, s, acc); len(as) != 1 || as[0].Op != "move" || as[0].Dest != "Snoozed" {
		t.Fatalf("queued %+v", as)
	}

	due, err := s.DueSnoozes(time.Now())
	must(t, err)

	if len(due) != 1 || due[0].FromPath != "INBOX" || due[0].MessageID != "<a@x>" {
		t.Fatalf("due %+v", due)
	}

	// Not synced into Snoozed yet: it waits.
	if found, err := s.Wake(due[0]); err != nil || found {
		t.Fatalf("woke before cached: %v %v", found, err)
	}

	must(t, s.ActionDone(actions(t, s, acc)[0].ID, nil))
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Snoozed", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "Snoozed", []mail.Header{{UID: 7, MessageID: "<a@x>", Subject: m.Subject, Date: m.Date, Flags: mail.Flags{Seen: true}}}))

	if sn, _ := s.Messages(UnifiedSnoozed, 10); len(sn) != 1 {
		t.Fatalf("Snoozed view %+v", sn)
	}

	// Relaunched past its time: still due, and it comes back unread.
	found, err := s.Wake(due[0])
	must(t, err)

	if !found {
		t.Fatal("not found in Snoozed")
	}

	var got []string
	for _, a := range actions(t, s, acc) {
		got = append(got, a.Op+" "+a.Path+" "+a.Dest)
	}

	if !reflect.DeepEqual(got, []string{"unseen Snoozed ", "move Snoozed INBOX"}) {
		t.Errorf("queued %v", got)
	}

	if due, _ := s.DueSnoozes(time.Now()); len(due) != 0 {
		t.Errorf("still due: %+v", due)
	}
}

func TestSnoozeLocal(t *testing.T) {
	s, _ := open(t)
	acc := accountOn(t, s, "pop3")
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox"}}))
	must(t, s.AddPOP3(acc, "u1", mail.Header{MessageID: "<p@x>", Subject: "Hi", Date: time.Unix(5000, 0), Flags: mail.Flags{Seen: true}}, mail.Body{Text: "hi"}, []byte("raw")))
	ms, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10)
	must(t, s.Snooze([]int64{ms[0].ID}, time.Now().Add(time.Hour)))

	if f := folderNamed(t, s, "Snoozed"); !f.Local {
		t.Fatalf("Snoozed %+v", f)
	}

	// Snoozed again from there: a new time, the same way back.
	sn, _ := s.Messages(UnifiedSnoozed, 10)
	must(t, s.Snooze([]int64{sn[0].ID}, time.Now().Add(-time.Second)))
	due, _ := s.DueSnoozes(time.Now())
	if len(due) != 1 || due[0].FromPath != "INBOX" {
		t.Fatalf("due %+v", due)
	}

	if found, err := s.Wake(due[0]); err != nil || !found {
		t.Fatalf("wake: %v %v", found, err)
	}

	if back, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10); len(back) != 1 || back[0].Seen {
		t.Errorf("back %+v", back)
	}
}

func TestTemplatesAndReschedule(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	d := Draft{AccountID: acc, Template: true, Attached: []DraftFile{{File: mail.File{Name: "a.txt", MIMEType: "text/plain", Data: []byte("a")}}}}
	d.Subject = "Weekly report"
	must(t, s.SaveDraft(&d))
	open := Draft{AccountID: acc, Open: true}
	must(t, s.SaveDraft(&open))
	ts, err := s.Templates()
	must(t, err)

	if len(ts) != 1 || ts[0].Subject != "Weekly report" || len(ts[0].Attached) != 1 {
		t.Fatalf("templates %+v", ts)
	}

	if ds, _ := s.OpenDrafts(); len(ds) != 1 || ds[0].ID != open.ID {
		t.Fatalf("open drafts %+v", ds)
	}

	id, err := s.Enqueue(acc, 0, mail.Outgoing{Raw: []byte("r"), Rcpts: []string{"b@x.com"}, SendAfter: time.Now().Add(time.Hour)}, "")
	must(t, err)

	if out, _ := s.Outbox(acc); len(out) != 1 {
		t.Fatal("not queued")
	}

	at := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	must(t, s.Reschedule(id, at))

	if out, _ := s.Outbox(acc); !out[0].SendAfter.Equal(at) {
		t.Errorf("send after %v, want %v", out[0].SendAfter, at)
	}

	// Rescheduled after it was listed as due: not claimed to send now.
	if ok, err := s.Claim(id, time.Now().Add(time.Minute)); err != nil || ok {
		t.Errorf("claimed a message due later: %v %v", ok, err)
	}

	must(t, s.RetryOutgoing(id))
	if ok, err := s.Claim(id, time.Now().Add(time.Minute)); err != nil || !ok {
		t.Fatalf("not claimed when due: %v %v", ok, err)
	}

	// Being sent: a new time would be a lie.
	must(t, s.Reschedule(id, at))
	if out, _ := s.Outbox(acc); out[0].SendAfter.Equal(at) {
		t.Error("rescheduled while sending")
	}
}

// Gmail keeps a copy in All Mail: until Snoozed syncs, that copy is no
// sign the user moved the message out.
func TestWakeWithAllMailCopy(t *testing.T) {
	s, _ := open(t)
	acc, _ := imapInbox(t, s, 0)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "[Gmail]/All Mail", Special: "all", UIDValidity: 1}}))
	h := mail.Header{UID: 1, MessageID: "<a@x>", Subject: "Hi", Date: time.Unix(5000, 0)}
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{h}))
	must(t, s.AddHeaders(acc, "[Gmail]/All Mail", []mail.Header{h}))
	ms, _ := s.Messages(folderNamed(t, s, "INBOX").ID, 10)
	must(t, s.Snooze([]int64{ms[0].ID}, time.Now().Add(-time.Minute)))
	due, _ := s.DueSnoozes(time.Now())

	if found, err := s.Wake(due[0]); err != nil || found {
		t.Fatalf("woke from the All Mail copy: %v %v", found, err)
	}

	if due, _ := s.DueSnoozes(time.Now()); len(due) != 1 {
		t.Fatal("snooze dropped")
	}

	// Back in the Inbox by the user's hand: it stays, the snooze goes.
	h.UID = 2
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{h}))
	if found, err := s.Wake(due[0]); err != nil || !found {
		t.Fatalf("moved back: %v %v", found, err)
	}

	if due, _ := s.DueSnoozes(time.Now()); len(due) != 0 {
		t.Error("still due")
	}
}
