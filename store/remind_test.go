package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"courrier/mail"
)

func TestFollowUp(t *testing.T) {
	from := func(uid uint32, id, addr string, date int64, refs ...string) mail.Header {
		return mail.Header{UID: uid, MessageID: id, FromAddr: addr, Subject: "Plan", Refs: refs, Date: time.Unix(date, 0), Flags: mail.Flags{Seen: true}}
	}

	for _, tc := range []struct {
		name  string
		later []mail.Header // in the Inbox, besides the message mine answers
		nudge bool
	}{
		{"no reply", nil, true},
		{"a reply", []mail.Header{from(2, "r@x", "Bob@Example.com", 2000, "b@x", "s@x")}, false},
		{"only mine since", []mail.Header{from(2, "r@x", "A@example.com", 2000, "s@x"), from(3, "q@x", "me@alias.example", 3000, "s@x")}, true},
		{"same subject, not an answer", []mail.Header{from(2, "v@x", "billing@vendor.example", 2000)}, true},
		{"a bounce", []mail.Header{from(2, "d@x", "MAILER-DAEMON@example.com", 2000, "s@x")}, true},
		{"an out-of-office", []mail.Header{func() mail.Header { h := from(2, "o@x", "bob@example.com", 2000, "s@x"); h.Auto = true; return h }()}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t)
			acc := account(t, s)
			must(t, s.SetIdentities(acc, []Identity{{Name: "Me", Email: "me@alias.example"}}))
			must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Sent", Special: "sent", UIDValidity: 1}}))
			must(t, s.AddHeaders(acc, "INBOX", append([]mail.Header{from(1, "b@x", "bob@example.com", 500)}, tc.later...)))
			must(t, s.AddHeaders(acc, "Sent", []mail.Header{from(1, "s@x", "a@example.com", 1000, "b@x")}))
			sent, err := s.Messages(folderNamed(t, s, "Sent").ID, 10)
			must(t, err)
			must(t, s.Remind(sent[0], time.Now().Add(-time.Minute)))

			rs, err := s.Reminders()
			must(t, err)

			if len(rs) != 1 || rs[0].MessageID != "s@x" {
				t.Fatalf("reminders %+v", rs)
			}

			m, nudge, err := s.FollowUp(rs[0])
			must(t, err)

			if nudge != tc.nudge || nudge && (m.ID != sent[0].ID || !m.Flagged) {
				t.Errorf("nudge %v, message %+v", nudge, m)
			}

			if as := actions(t, s, acc); tc.nudge != (len(as) == 1 && as[0].Op == "flag" && as[0].Path == "Sent") {
				t.Errorf("queued %+v", as)
			}

			if rs, _ := s.Reminders(); len(rs) != 0 {
				t.Errorf("still pending %+v", rs)
			}
		})
	}
}

// A reply to another of my accounts answers too.
func TestFollowUpAnyAccount(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	srv := vps
	srv.Hidden = true
	work := Account{DisplayName: "W", Email: "me@work.example", InUsername: "w", SMTPUsername: "w"}
	must(t, s.SaveAccount(&work, &srv, "x", "x"))
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "Sent", Special: "sent", UIDValidity: 1}}))
	must(t, s.SetFolders(work.ID, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "Sent", []mail.Header{{UID: 1, MessageID: "s@x", FromAddr: "a@example.com", Subject: "Plan", Date: time.Unix(1000, 0)}}))
	must(t, s.AddHeaders(work.ID, "INBOX", []mail.Header{{UID: 1, MessageID: "r@x", FromAddr: "bob@example.com", Subject: "Re: Plan", Date: time.Unix(2000, 0), Refs: []string{"s@x"}}}))
	r := Reminder{AccountID: acc, MessageID: "s@x", Due: time.Now().Add(-time.Minute)}
	must(t, s.Remind(Message{AccountID: acc, Header: mail.Header{MessageID: r.MessageID}}, r.Due))

	if _, nudge, err := s.FollowUp(r); err != nil || nudge {
		t.Errorf("nudged %v, %v", nudge, err)
	}
}

// A message no longer cached (filed elsewhere, or long due) still gets
// its nudge, without the flag; its reply still counts.
func TestFollowUpWithoutTheMessage(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}}))
	sent := Message{AccountID: acc, Header: mail.Header{MessageID: "gone@x", Subject: "Plan"}}
	must(t, s.Remind(sent, time.Now().Add(-lostAfter-time.Hour)))
	rs, err := s.Reminders()
	must(t, err)

	r := rs[0]
	m, nudge, err := s.FollowUp(r)
	must(t, err)

	if rs, _ := s.Reminders(); !nudge || m.Subject != "Plan" || m.AccountID != acc || len(rs) != 0 || len(actions(t, s, acc)) != 0 {
		t.Errorf("nudge %v, message %+v, pending %+v", nudge, m, rs)
	}

	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{{UID: 1, MessageID: "r@x", FromAddr: "bob@example.com", Subject: "Re: Plan", Date: time.Unix(2000, 0), Refs: []string{"gone@x"}}}))
	must(t, s.Remind(sent, r.Due))

	if _, nudge, err := s.FollowUp(r); err != nil || nudge {
		t.Errorf("answered, nudged %v, %v", nudge, err)
	}
}

// A reply that arrives while the reminder waits still counts once it is
// archived out of the cache, and after the reminder is moved; mine,
// and an out-of-office, don't.
func TestFollowUpReplyArchived(t *testing.T) {
	s, _ := open(t)
	acc := account(t, s)
	must(t, s.SetFolders(acc, []mail.Folder{{Path: "INBOX", Special: "inbox", UIDValidity: 1}, {Path: "Sent", Special: "sent", UIDValidity: 1}}))
	must(t, s.AddHeaders(acc, "Sent", []mail.Header{{UID: 1, MessageID: "s@x", FromAddr: "a@example.com", Subject: "Plan", Date: time.Unix(1000, 0)}}))
	sent, err := s.Messages(folderNamed(t, s, "Sent").ID, 10)
	must(t, err)

	due := time.Now().Add(-time.Minute)
	must(t, s.Remind(sent[0], due))
	ooo := mail.Header{UID: 1, MessageID: "o@x", FromAddr: "bob@example.com", Subject: "Re: Plan", Date: time.Unix(1500, 0), Refs: []string{"s@x"}, Auto: true}
	mine := mail.Header{UID: 2, MessageID: "m@x", FromAddr: "A@example.com", Subject: "Re: Plan", Date: time.Unix(1600, 0), Refs: []string{"s@x"}}
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{ooo, mine}))

	if rs, _ := s.Reminders(); len(rs) != 1 {
		t.Fatalf("reminders %+v", rs)
	} else if _, nudge, err := s.FollowUp(rs[0]); err != nil || !nudge {
		t.Fatalf("not answered, nudged %v, %v", nudge, err)
	}

	must(t, s.Remind(sent[0], due))
	must(t, s.AddHeaders(acc, "INBOX", []mail.Header{{UID: 3, MessageID: "r@x", FromAddr: "bob@example.com", Subject: "Re: Plan", Date: time.Unix(2000, 0), Refs: []string{"s@x"}}}))
	inbox, err := s.Messages(folderNamed(t, s, "INBOX").ID, 10)
	must(t, err)

	var ids []int64
	for _, m := range inbox {
		ids = append(ids, m.ID)
	}

	_, err = s.Move(ids, 0, "archive")
	must(t, err)
	must(t, s.Remind(sent[0], due))
	rs, err := s.Reminders()
	must(t, err)

	if _, nudge, err := s.FollowUp(rs[0]); err != nil || nudge {
		t.Errorf("answered, then archived: nudged %v, %v", nudge, err)
	}
}

// My nudge sent from an alias courrier doesn't know isn't an answer: it
// sits in Sent, with a copy elsewhere (Gmail's All Mail), or in Drafts;
// whether it was cached before the reminder was set or arrives after.
func TestFollowUpMineFromAlias(t *testing.T) {
	for _, after := range []bool{false, true} {
		s, _ := open(t)
		acc := account(t, s)
		must(t, s.SetFolders(acc, []mail.Folder{{Path: "Sent", Special: "sent", UIDValidity: 1}, {Path: "Drafts", Special: "drafts", UIDValidity: 1},
			{Path: "All Mail", Special: "all", UIDValidity: 1}}))
		must(t, s.AddHeaders(acc, "Sent", []mail.Header{{UID: 1, MessageID: "s@x", FromAddr: "a@example.com", Subject: "Plan", Date: time.Unix(1000, 0)}}))
		sent, err := s.Messages(folderNamed(t, s, "Sent").ID, 10)
		must(t, err)

		r := Reminder{AccountID: acc, MessageID: "s@x", Due: time.Now().Add(-time.Minute)}
		if after {
			must(t, s.Remind(sent[0], r.Due))
		}

		// The copy in All Mail can sync before the one in Sent.
		nudge := mail.Header{UID: 1, MessageID: "n@x", FromAddr: "a+work@example.com", Subject: "Re: Plan", Date: time.Unix(2000, 0), Refs: []string{"s@x"}}
		must(t, s.AddHeaders(acc, "All Mail", []mail.Header{nudge}))
		nudge.UID = 2
		must(t, s.AddHeaders(acc, "Sent", []mail.Header{nudge}))
		must(t, s.AddHeaders(acc, "Drafts", []mail.Header{{UID: 1, MessageID: "d@x", FromAddr: "a+work@example.com", Subject: "Re: Plan", Date: time.Unix(3000, 0), Refs: []string{"s@x"}}}))

		if !after {
			must(t, s.Remind(sent[0], r.Due))
		}

		if _, nudged, err := s.FollowUp(r); err != nil || !nudged {
			t.Errorf("reminder set after %v: nudged %v, %v", after, nudged, err)
		}
	}
}

// A message is found by its Message-ID without reading every message, as
// reminders and snoozes coming due do.
func TestMessageIDIndexed(t *testing.T) {
	s, _ := open(t)
	rows, err := s.db.Query(ctx, "EXPLAIN QUERY PLAN SELECT m.id FROM messages m JOIN folders f ON f.id = m.folder_id WHERE f.account_id = ? AND m.message_id = ?", 1, "s@x")
	must(t, err)

	if plan := fmt.Sprint(rows.Values); !strings.Contains(plan, "messages_by_message_id") {
		t.Errorf("plan %s", plan)
	}
}
