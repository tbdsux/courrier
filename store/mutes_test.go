package store

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"courrier/mail"
)

// unread is msg, not read yet.
func unread(uid uint32, id, subject string, refs ...string) mail.Header {
	h := msg(uid, id, subject, refs...)
	h.Flags.Seen = false

	return h
}

// mute mutes conversations, and returns their Message-IDs.
func mute(t *testing.T, s *Store, threads ...int64) []string {
	t.Helper()
	refs, err := s.Mute(threads)
	must(t, err)

	return refs
}

// byUID returns the messages of a folder by UID.
func byUID(t *testing.T, s *Store, path string) map[uint32]Message {
	t.Helper()
	ms, err := s.Messages(folderNamed(t, s, path).ID, 100)
	must(t, err)
	out := map[uint32]Message{}
	for _, m := range ms {
		out[m.UID] = m
	}

	return out
}

func TestMute(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Sent", Special: "sent", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(1, "a@x", "Plan"), msg(2, "b@x", "Re: Plan", "a@x"), msg(3, "z@x", "Other")}))

	in := byUID(t, s, "INBOX")
	mute(t, s, in[2].Thread)

	// New mail: replies naming the conversation, mine among them, and another.
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{
		unread(4, "c@x", "Re: Plan", "a@x", "b@x"),
		unread(5, "d@x", "Re: Re: Plan", "b@x"), // names only the reply muted
		unread(6, "e@x", "Re: Other", "z@x"),
	}))
	must(t, s.AddHeaders(acc, "Sent", []mail.Header{msg(7, "f@x", "Re: Plan", "a@x")}))

	in, sent := byUID(t, s, "INBOX"), byUID(t, s, "Sent")
	var all []int64
	for _, m := range in {
		all = append(all, m.ID)
	}

	all = append(all, sent[7].ID)
	muted, err := s.Muted(all)
	must(t, err)

	want := map[int64]bool{in[1].ID: true, in[2].ID: true, in[4].ID: true, in[5].ID: true, sent[7].ID: true}
	if !reflect.DeepEqual(muted, want) {
		t.Errorf("muted %v, want %v", muted, want)
	}

	// The rules, run on the folder, leave muted mail.
	if _, matched, err := s.ApplyRules([]Message{in[1], in[2], in[4], in[5]}, nil); err != nil || matched != 0 || len(actions(t, s, acc)) > 0 {
		t.Fatalf("the rules matched %d, queued %v: %v", matched, actions(t, s, acc), err)
	}

	// New mail: the Inbox's replies are read and archived; mine in Sent stays.
	rest, n, err := s.SortMuted([]Message{in[4], in[5], in[6], sent[7]})
	must(t, err)

	var told []uint32
	for _, m := range rest {
		told = append(told, m.UID)
	}

	if n != 2 || !reflect.DeepEqual(told, []uint32{6, 7}) {
		t.Errorf("muted %d, left %v", n, told)
	}

	var left []uint32
	for uid := range byUID(t, s, "INBOX") {
		left = append(left, uid)
	}

	if slices.Sort(left); !reflect.DeepEqual(left, []uint32{1, 2, 3, 6}) {
		t.Errorf("left in the Inbox: %v", left)
	}

	var ops []string
	for _, a := range actions(t, s, acc) {
		ops = append(ops, a.Op+" "+a.Path+" "+a.Dest)

		if slices.Sort(a.UIDs); !reflect.DeepEqual(a.UIDs, []uint32{4, 5}) {
			t.Errorf("%s took %v", a.Op, a.UIDs)
		}
	}

	if !reflect.DeepEqual(ops, []string{"seen INBOX ", "move INBOX Archive"}) {
		t.Errorf("queued %v", ops)
	}

	must(t, s.Unmute([]int64{in[1].Thread}, nil))

	if muted, err := s.Muted(all); err != nil || len(muted) > 0 {
		t.Errorf("still muted: %v %v", muted, err)
	}
}

// A conversation that reaches two accounts is muted, and unmuted, in both.
func TestMuteAcrossAccounts(t *testing.T) {
	s, _ := open(t)
	a1, a2 := account(t, s), account(t, s)
	for _, acc := range []int64{a1, a2} {
		must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
		must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(1, "a@x", "Plan")}))
	}

	first, _, err := s.MessageByUID(a1, "INBOX", 1)
	must(t, err)
	mute(t, s, first.Thread)
	must(t, s.AddHeaders(a2, "INBOX", []mail.Header{unread(2, "b@x", "Re: Plan", "a@x")}))

	reply, _, err := s.MessageByUID(a2, "INBOX", 2)
	must(t, err)

	if _, n, err := s.SortMuted([]Message{reply}); err != nil || n != 1 {
		t.Fatalf("muted %d of the other account's reply: %v", n, err)
	}

	// The same reply comes to the first: new there too.
	must(t, s.AddHeaders(a1, "INBOX", []mail.Header{unread(2, "b@x", "Re: Plan", "a@x")}))
	again, _, err := s.MessageByUID(a1, "INBOX", 2)
	must(t, err)

	if _, n, err := s.SortMuted([]Message{again}); err != nil || n != 1 {
		t.Fatalf("muted %d of the reply's copy: %v", n, err)
	}

	must(t, s.Unmute([]int64{reply.Thread}, nil))

	if muted, err := s.Muted([]int64{first.ID}); err != nil || len(muted) > 0 {
		t.Errorf("still muted: %v %v", muted, err)
	}
}

// Mail of the subject of a muted conversation that names none of it, so
// joins it by its topic, isn't a reply: it stays.
func TestMuteNotByTopic(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(1, "a@x", "Lunch?")}))

	first, _, err := s.MessageByUID(acc, "INBOX", 1)
	must(t, err)
	mute(t, s, first.Thread)
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{unread(2, "b@x", "Lunch?")}))

	other, _, err := s.MessageByUID(acc, "INBOX", 2)
	must(t, err)

	if other.Thread != first.Thread {
		t.Fatal("not in the conversation")
	}

	if _, n, err := s.SortMuted([]Message{other}); err != nil || n != 0 {
		t.Errorf("muted %d: %v", n, err)
	}
}

// Mail of a muted conversation that comes back to the Inbox unread (moved
// there, not junk, a snooze ending) isn't new: it stays.
func TestMuteComeBack(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(1, "a@x", "Plan"), msg(2, "b@x", "Re: Plan", "a@x")}))

	in := byUID(t, s, "INBOX")
	mute(t, s, in[1].Thread)
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{unread(3, "c@x", "Re: Plan", "b@x")}))

	if _, n, err := s.SortMuted([]Message{byUID(t, s, "INBOX")[3]}); err != nil || n != 1 {
		t.Fatalf("muted %d of a new reply: %v", n, err)
	}

	// Back: b@x, muted with the conversation, and c@x, muted since.
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{unread(4, "b@x", "Re: Plan", "a@x"), unread(5, "c@x", "Re: Plan", "b@x")}))
	in = byUID(t, s, "INBOX")

	if _, n, err := s.SortMuted([]Message{in[4], in[5]}); err != nil || n != 0 {
		t.Errorf("muted %d back in the Inbox: %v", n, err)
	}
}

// A message of a muted conversation that reaches another account only
// later is new there, not back: it is muted too.
func TestMuteLateCopy(t *testing.T) {
	s, _ := open(t)
	a1, a2 := account(t, s), account(t, s)
	for _, acc := range []int64{a1, a2} {
		must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	}

	must(t, s.AddHeaders(a1, "INBOX", []mail.Header{msg(1, "a@x", "Plan"), msg(2, "b@x", "Re: Plan", "a@x")}))
	first, _, err := s.MessageByUID(a1, "INBOX", 1)
	must(t, err)
	mute(t, s, first.Thread)
	must(t, s.AddHeaders(a2, "INBOX", []mail.Header{unread(1, "b@x", "Re: Plan", "a@x")}))
	late, _, err := s.MessageByUID(a2, "INBOX", 1)
	must(t, err)

	if _, n, err := s.SortMuted([]Message{late}); err != nil || n != 1 {
		t.Errorf("muted %d of the late copy: %v", n, err)
	}
}

// Mail without a Message-ID can't be muted: no reply could name it.
func TestMuteNoMessageID(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(1, "", "Plan"), msg(2, "a@x", "Other")}))

	in := byUID(t, s, "INBOX")
	if _, err := s.Mute([]int64{in[1].Thread, in[2].Thread}); !errors.Is(err, ErrNoMessageID) {
		t.Fatalf("muted: %v", err)
	}

	if muted, err := s.Muted([]int64{in[2].ID}); err != nil || len(muted) > 0 {
		t.Errorf("muted the other: %v %v", muted, err)
	}
}

// A conversation merged into another since it was muted unmutes by the
// Message-IDs Mute kept.
func TestUnmuteMerged(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(1, "a@x", "Alpha"), msg(2, "b@x", "Beta")}))

	beta := byUID(t, s, "INBOX")[2]
	refs := mute(t, s, beta.Thread)
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{msg(3, "c@x", "Re: both", "a@x", "b@x")}))

	if byUID(t, s, "INBOX")[2].Thread == beta.Thread {
		t.Fatal("not merged")
	}

	must(t, s.Unmute(nil, refs))

	if muted, err := s.Muted([]int64{beta.ID}); err != nil || len(muted) > 0 {
		t.Errorf("still muted: %v %v", muted, err)
	}
}
