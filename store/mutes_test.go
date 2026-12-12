package store

import (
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
	must(t, s.Mute([]int64{in[2].Thread}))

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

	// The rules' pass reads, quiets and archives the Inbox's new replies;
	// mine in Sent stays.
	notify, matched, err := s.ApplyRules([]Message{in[4], in[5], in[6], sent[7]}, nil)
	must(t, err)

	var told []uint32
	for _, m := range notify {
		told = append(told, m.UID)
	}

	if matched != 2 || !reflect.DeepEqual(told, []uint32{6, 7}) {
		t.Errorf("matched %d, notify %v", matched, told)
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

	must(t, s.Unmute([]int64{in[1].Thread}))

	if muted, err := s.Muted(all); err != nil || len(muted) > 0 {
		t.Errorf("still muted: %v %v", muted, err)
	}
}
