package mail

import (
	netmail "net/mail"
	"slices"
	"strings"
	"testing"
	"time"
)

const inviteICS = "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VTIMEZONE\r\nTZID:Europe/Paris\r\nEND:VTIMEZONE\r\nBEGIN:VEVENT\r\n" +
	"UID:abc-123@example.com\r\nSEQUENCE:2\r\nRECURRENCE-ID;TZID=Europe/Paris:20261103T150000\r\n" +
	"SUMMARY:Launch review\\, Q4\r\nLOCATION:Room 4\\; 2nd floor\r\nORGANIZER;CN=\"Ann: PM\":mailto:ann@example.com\r\n" +
	"ATTENDEE;CN=Ann;PARTSTAT=ACCEPTED:mailto:ann@example.com\r\nATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:MAILTO:Me@Example.com\r\n" +
	"DTSTART;TZID=Europe/Paris:20261103T150000\r\nDTEND;TZID=Europe/Paris:20261103T16\r\n 0000\r\n" +
	"BEGIN:VALARM\r\nSUMMARY:not this\r\nEND:VALARM\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

func TestParseInvite(t *testing.T) {
	inv := parseInvite([]byte(inviteICS))
	if inv == nil {
		t.Fatal("no invite")
	}

	paris, _ := time.LoadLocation("Europe/Paris")
	if inv.Method != "REQUEST" || inv.Summary != "Launch review, Q4" || inv.Location != "Room 4; 2nd floor" || inv.Organizer != "Ann: PM" {
		t.Errorf("invite %+v", inv)
	}

	if inv.UID != "abc-123@example.com" || inv.Sequence != 2 || inv.OrganizerAddr != "ann@example.com" ||
		!slices.Equal(inv.Attendees, []string{"ann@example.com", "Me@Example.com"}) {
		t.Errorf("reply fields %+v", inv)
	}

	if inv.RecurrenceID != "RECURRENCE-ID:20261103T140000Z" || !slices.Equal(inv.Times, []string{"DTSTART:20261103T140000Z", "DTEND:20261103T150000Z"}) {
		t.Errorf("reply times %q %q", inv.RecurrenceID, inv.Times)
	}

	if !inv.Start.Equal(time.Date(2026, 11, 3, 15, 0, 0, 0, paris)) || !inv.End.Equal(time.Date(2026, 11, 3, 16, 0, 0, 0, paris)) || inv.AllDay {
		t.Errorf("times %v %v", inv.Start, inv.End)
	}

	day := parseInvite([]byte("BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261224\nORGANIZER:mailto:bob@example.com\nEND:VEVENT\n"))
	if day == nil || !day.AllDay || day.Start.Day() != 24 || day.Organizer != "bob@example.com" || !slices.Equal(day.Times, []string{"DTSTART;VALUE=DATE:20261224"}) {
		t.Errorf("all-day %+v", day)
	}

	if parseInvite([]byte("BEGIN:VCALENDAR\nEND:VCALENDAR\n")) != nil {
		t.Error("an invite without an event")
	}
}

func TestParseInviteInMessage(t *testing.T) {
	raw := "From: ann@example.com\r\nList-Unsubscribe: <https://example.com/u>\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nJoin us\r\n--b\r\nContent-Type: text/calendar; method=REQUEST\r\n\r\n" + inviteICS + "--b--\r\n"
	_, b, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}

	if b.Invite == nil || b.Invite.Summary != "Launch review, Q4" || b.UnsubscribeURL() == "" {
		t.Fatalf("meta %+v", b.Meta)
	}

	if len(b.Attachments) != 1 || b.Attachments[0].Filename != "invite.ics" || !strings.Contains(b.Text, "Join us") {
		t.Errorf("body %+v", b)
	}
}

func TestInviteAttendee(t *testing.T) {
	mine := []string{"other@example.com", "me@example.com"}
	inv := parseInvite([]byte(inviteICS))
	if got := inv.Attendee(mine); got != "Me@Example.com" {
		t.Errorf("attendee %q, want the invite's spelling", got)
	}

	for name, change := range map[string]func(*Invite){
		"not invited": func(i *Invite) { i.Attendees = []string{"ann@example.com"} },
		"cancel":      func(i *Invite) { i.Method = "CANCEL" },
		"reply":       func(i *Invite) { i.Method = "REPLY" },
		"no-reply":    func(i *Invite) { i.OrganizerAddr = "calendar-noreply@example.com" },
		"my own":      func(i *Invite) { i.OrganizerAddr = "ME@example.com" },
		"no uid":      func(i *Invite) { i.UID = "" },
	} {
		i := *inv
		change(&i)
		if got := i.Attendee(mine); got != "" {
			t.Errorf("%s: attendee %q", name, got)
		}
	}
}

func TestInviteReply(t *testing.T) {
	inv := parseInvite([]byte(inviteICS))
	inv.Summary = "Revue de lancement, été 2027; salle « Mont-Blanc », étage 2, puis apéritif\nsur la terrasse\\nouest"
	me := &netmail.Address{Name: `Me "Myself"`, Address: "me@example.com"}
	now := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	d := InviteReply(*inv, me, "Me@Example.com", "TENTATIVE", now)

	if d.To != `"Ann: PM" <ann@example.com>` || !strings.HasPrefix(d.Subject, "Tentative: Revue") || !strings.Contains(d.Subject, "apéritif sur") || d.Text != `Me "Myself" has tentatively accepted: `+inv.Summary+"\n" {
		t.Errorf("draft %+v", d)
	}

	for _, l := range strings.Split(strings.TrimSuffix(d.Calendar, "\r\n"), "\r\n") {
		if len(l) > 75 {
			t.Errorf("line of %d octets: %q", len(l), l)
		}
	}

	unfolded := strings.ReplaceAll(d.Calendar, "\r\n ", "")
	for _, want := range []string{"METHOD:REPLY\r\n", "UID:abc-123@example.com\r\n", "SEQUENCE:2\r\n", "RECURRENCE-ID:20261103T140000Z\r\n",
		"DTSTART:20261103T140000Z\r\n", "DTEND:20261103T150000Z\r\n", "DTSTAMP:20261213T093000Z\r\n",
		"ORGANIZER;CN=\"Ann: PM\":mailto:ann@example.com\r\n", "ATTENDEE;PARTSTAT=TENTATIVE;CN=\"Me Myself\":mailto:Me@Example.com\r\n",
		`SUMMARY:Revue de lancement\, été 2027\; salle`, `apéritif\nsur la terrasse\\nouest`} {
		if !strings.Contains(unfolded, want) {
			t.Errorf("calendar lacks %q:\n%s", want, d.Calendar)
		}
	}

	if n := strings.Count(unfolded, "ATTENDEE"); n != 1 {
		t.Errorf("%d attendees", n)
	}

	raw, rcpts, err := Build(d, now)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rcpts, []string{"ann@example.com"}) || !strings.Contains(string(raw), "Content-Type: text/calendar; method=REPLY; charset=utf-8") {
		t.Errorf("rcpts %v, message:\n%s", rcpts, raw)
	}

	_, b, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}

	if got := b.Invite; got == nil || got.Method != "REPLY" || got.UID != inv.UID || got.Summary != inv.Summary || !slices.Equal(got.Attendees, []string{"Me@Example.com"}) {
		t.Errorf("read back %+v", got)
	}

	if !strings.Contains(b.Text, "tentatively accepted") || b.HTML != "" {
		t.Errorf("text %q, html %q", b.Text, b.HTML)
	}
}

// A lone CR or other control character in what an invite says can't start
// a line of the reply.
func TestInviteReplyControls(t *testing.T) {
	inv := parseInvite([]byte("BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:u1\rATTENDEE:mailto:x@corp.com\r\n" +
		"SUMMARY:Sync\rATTENDEE;PARTSTAT=DECLINED:mailto:colleague@corp.com\r\nORGANIZER:mailto:ann@example.com\r\n" +
		"ATTENDEE:mailto:me@example.com\r\nDTSTART:20261103T150000Z\rATTENDEE:mailto:z@corp.com\r\n" +
		"DTEND;TZID=No\x0bwhere:20261103T160000\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"))
	now := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	raw, _, err := Build(InviteReply(*inv, &netmail.Address{Address: "me@example.com"}, "me@example.com", "ACCEPTED", now), now)
	if err != nil {
		t.Fatal(err)
	}

	_, b, _ := Parse(raw)
	cal, _ := Part(raw, b.Attachments[0].Part)
	if strings.Count(string(cal), "ATTENDEE") != 1 || strings.Count(string(cal), "\r") != strings.Count(string(cal), "\r\n") || strings.ContainsRune(string(cal), '\x0b') {
		t.Errorf("calendar:\n%q", cal)
	}

	inv.Summary = "a\rb"
	if d := InviteReply(*inv, &netmail.Address{Address: "me@example.com"}, "me@example.com", "ACCEPTED", now); !strings.Contains(d.Calendar, `SUMMARY:a\nb`+"\r\n") {
		t.Errorf("calendar:\n%q", d.Calendar)
	}
}

func TestMailto(t *testing.T) {
	for v, want := range map[string]string{
		"mailto:a@x.com": "a@x.com", "MAILTO:A@X.com": "A@X.com", "mailto:a@x.com?subject=hi": "a@x.com",
		"mailto:a@x.com, b@y.com, c@z.com": "", "mailto:": "", "https://x.com": "", "mailto:no address": "",
	} {
		if got := mailto(v); got != want {
			t.Errorf("mailto(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestParseInviteQuotedParams(t *testing.T) {
	inv := parseInvite([]byte("BEGIN:VEVENT\r\nORGANIZER;CN=\"Doe; John\":mailto:j@x.com\r\nDTSTART;TZID=\"Foo; Bar\":20261103T150000\r\nEND:VEVENT\r\n"))
	if inv.Organizer != "Doe; John" || !slices.Equal(inv.Times, []string{`DTSTART;TZID="Foo; Bar":20261103T150000`}) {
		t.Errorf("invite %+v", inv)
	}
}

// A recurring invite answers its series, though an occurrence's override
// comes first.
func TestParseInviteMaster(t *testing.T) {
	inv := parseInvite([]byte("BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:u1\r\nRECURRENCE-ID:20261110T140000Z\r\n" +
		"SUMMARY:Moved\r\nDTSTART:20261110T160000Z\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:u1\r\nSUMMARY:Weekly\r\n" +
		"RRULE:FREQ=WEEKLY\r\nDTSTART:20261103T140000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"))
	if inv == nil || inv.Method != "REQUEST" || inv.RecurrenceID != "" || inv.Summary != "Weekly" || !slices.Equal(inv.Times, []string{"DTSTART:20261103T140000Z"}) {
		t.Errorf("invite %+v", inv)
	}
}

// An answer taken back out of the outbox is still one.
func TestDraftFromInviteReply(t *testing.T) {
	now := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	inv := parseInvite([]byte(inviteICS))
	inv.Organizer = "Ann" // DraftFrom reads "Ann: PM" back unquoted
	d := InviteReply(*inv, &netmail.Address{Address: "me@example.com"}, "Me@Example.com", "ACCEPTED", now)
	raw, _, err := Build(d, now)
	if err != nil {
		t.Fatal(err)
	}

	back, err := DraftFrom(raw)
	if err != nil {
		t.Fatal(err)
	}

	if back.Calendar != d.Calendar || len(back.Files) != 0 {
		t.Fatalf("read back %+v", back)
	}

	if raw, _, err = Build(back, now); err != nil || !strings.Contains(string(raw), "Content-Type: text/calendar; method=REPLY") || strings.Contains(string(raw), "multipart/mixed") {
		t.Errorf("rebuilt (%v):\n%s", err, raw)
	}
}

// An invite is outdated by a newer request or a cancel of its event, not
// by a reply or by another occurrence's request.
func TestInviteOutdatedBy(t *testing.T) {
	inv := &Invite{Method: "REQUEST", UID: "u1", Sequence: 1}
	for _, c := range []struct {
		o     Invite
		later bool
		want  bool
	}{
		{Invite{Method: "REQUEST", UID: "u1", Sequence: 2}, false, true},
		{Invite{Method: "REQUEST", UID: "u1", Sequence: 1}, true, true},
		{Invite{Method: "REQUEST", UID: "u1", Sequence: 1}, false, false},
		{Invite{Method: "REQUEST", UID: "u1", Sequence: 0}, true, false},
		{Invite{Method: "CANCEL", UID: "u1", Sequence: 1}, true, true},
		{Invite{Method: "REPLY", UID: "u1", Sequence: 1}, true, false},
		{Invite{Method: "REQUEST", UID: "u2", Sequence: 2}, true, false},
		{Invite{Method: "REQUEST", UID: "u1", Sequence: 2, RecurrenceID: "RECURRENCE-ID:20261110T140000Z"}, true, false},
		{Invite{Method: "CANCEL", UID: "u1", Sequence: 2, RecurrenceID: "RECURRENCE-ID:20261110T140000Z"}, true, false},
	} {
		if got := inv.OutdatedBy(&c.o, c.later); got != c.want {
			t.Errorf("outdated by %+v (later %v): %v", c.o, c.later, got)
		}
	}

	occurrence := &Invite{Method: "REQUEST", UID: "u1", RecurrenceID: "RECURRENCE-ID:20261110T140000Z"}
	if !occurrence.OutdatedBy(&Invite{Method: "CANCEL", UID: "u1"}, true) || occurrence.OutdatedBy(&Invite{Method: "REQUEST", UID: "u1", Sequence: 3}, true) {
		t.Error("an occurrence outdated by its series' request, or not by its cancel")
	}
}

// Invalid UTF-8 has no character to fold between, and still folds.
func TestICSFoldInvalidUTF8(t *testing.T) {
	line := "SUMMARY:" + strings.Repeat("\x80", 100)
	done := make(chan string, 1)
	go func() { done <- icsFold(line) }()

	select {
	case got := <-done:
		if strings.ReplaceAll(got, "\r\n ", "") != line+"\r\n" {
			t.Errorf("folded %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("icsFold never returned")
	}
}
