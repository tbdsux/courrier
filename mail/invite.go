package mail

import (
	"cmp"
	"fmt"
	netmail "net/mail"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // invites' TZIDs on systems without a zone database, as Windows
	"unicode/utf8"
)

// Invite is the event of a calendar invite (iCalendar, RFC 5545).
type Invite struct {
	Method     string // REQUEST, CANCEL, REPLY, PUBLISH, …; "" when unsaid
	Summary    string
	Location   string
	Organizer  string // the organizer's name, else address
	Start, End time.Time
	AllDay     bool

	// What a reply repeats.
	UID           string   `json:",omitempty"` // as written
	Sequence      int      `json:",omitempty"`
	RecurrenceID  string   `json:",omitempty"` // the occurrence answered, as a reply writes its line
	Times         []string `json:",omitempty"` // DTSTART and DTEND, as a reply writes them
	OrganizerAddr string   `json:",omitempty"`
	Attendees     []string `json:",omitempty"` // addresses, as written
}

// parseInvite reads the event of an iCalendar file, nil when it has none:
// the first, or a recurring one's series before an occurrence it lists.
func parseInvite(data []byte) *Invite {
	// A lone CR ends a line too, and a value holds no other control
	// character: a reply repeats what the invite says.
	s := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(data))
	s = strings.NewReplacer("\n ", "", "\n\t", "").Replace(s) // unfold
	s = strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, s)

	var evs []Invite
	method, depth := "", 0 // depth: inside an event, and its alarms
	for _, line := range strings.Split(s, "\n") {
		name, params, value := icsLine(line)
		switch {
		case name == "BEGIN" && strings.EqualFold(value, "VEVENT") && depth == 0:
			evs, depth = append(evs, Invite{}), 1
			continue
		case depth > 0 && name == "BEGIN":
			depth++
			continue
		case depth > 0 && name == "END":
			depth--
			continue
		}

		if name == "METHOD" && depth == 0 {
			method = strings.ToUpper(value)
		}

		if depth != 1 {
			continue
		}

		inv := &evs[len(evs)-1]
		switch name {
		case "SUMMARY":
			inv.Summary = icsText(value)
		case "LOCATION":
			inv.Location = icsText(value)
		case "ORGANIZER":
			inv.OrganizerAddr = mailto(value)
			inv.Organizer = cmp.Or(strings.Trim(params["CN"], `"`), inv.OrganizerAddr)
			if inv.Organizer == "" {
				inv.Organizer = strings.TrimPrefix(strings.TrimPrefix(value, "mailto:"), "MAILTO:")
			}
		case "ATTENDEE":
			if ad := mailto(value); ad != "" {
				inv.Attendees = append(inv.Attendees, ad)
			}
		case "UID":
			inv.UID = value
		case "SEQUENCE":
			inv.Sequence, _ = strconv.Atoi(value)
		case "RECURRENCE-ID":
			inv.RecurrenceID = replyTime(name, params, value)
		case "DTSTART":
			inv.Start, inv.AllDay = icsTime(value, params)
			inv.Times = append(inv.Times, replyTime(name, params, value))
		case "DTEND":
			inv.End, _ = icsTime(value, params)
			inv.Times = append(inv.Times, replyTime(name, params, value))
		}
	}

	if len(evs) == 0 {
		return nil
	}

	inv := evs[max(0, slices.IndexFunc(evs, func(e Invite) bool { return e.RecurrenceID == "" }))]
	inv.Method = method

	return &inv
}

// icsLine splits a content line into its name, parameters and value.
func icsLine(line string) (name string, params map[string]string, value string) {
	var parts []string // the name, then the parameters: what ; and : end outside quotes
	quoted, start, colon := false, 0, -1
	for i, r := range line {
		if r == '"' {
			quoted = !quoted
		} else if !quoted && (r == ';' || r == ':') {
			parts, start = append(parts, line[start:i]), i+1
			if r == ':' {
				colon = i
				break
			}
		}
	}

	if colon < 0 {
		return "", nil, ""
	}

	params = map[string]string{}
	for _, p := range parts[1:] {
		if k, v, ok := strings.Cut(p, "="); ok {
			params[strings.ToUpper(k)] = v
		}
	}

	return strings.ToUpper(parts[0]), params, strings.TrimSpace(line[colon+1:])
}

var icsUnescape = strings.NewReplacer(`\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";", `\\`, `\`)

func icsText(v string) string { return icsUnescape.Replace(v) }

// icsTime reads a DATE or DATE-TIME value: UTC, in its TZID, or floating
// (local). A TZID the system doesn't know, as Windows' names, reads as local.
func icsTime(v string, params map[string]string) (time.Time, bool) {
	if len(v) == 8 || params["VALUE"] == "DATE" {
		t, _ := time.ParseInLocation("20060102", v, time.Local)
		return t, true
	}

	if strings.HasSuffix(v, "Z") {
		t, _ := time.Parse("20060102T150405Z", v)
		return t, false
	}

	loc := time.Local
	if l, err := time.LoadLocation(strings.Trim(params["TZID"], `"`)); err == nil && params["TZID"] != "" {
		loc = l
	}

	t, _ := time.ParseInLocation("20060102T150405", v, loc)

	return t, false
}

// mailto is the one address of a mailto: URI, "" for another kind or
// another count: a reply goes to it.
func mailto(v string) string {
	if len(v) < 7 || !strings.EqualFold(v[:7], "mailto:") {
		return ""
	}

	v, _, _ = strings.Cut(v[7:], "?")
	ad, err := netmail.ParseAddress(v)
	if err != nil {
		return ""
	}

	return ad.Address
}

// replyTime writes a DTSTART, DTEND or RECURRENCE-ID line for a reply,
// which carries no VTIMEZONE: in UTC when the zone is known.
func replyTime(name string, params map[string]string, v string) string {
	tz := strings.Trim(params["TZID"], `"`)
	switch {
	case len(v) == 8 || params["VALUE"] == "DATE":
		return name + ";VALUE=DATE:" + v
	case tz == "": // UTC, or floating
		return name + ":" + v
	}

	if loc, err := time.LoadLocation(tz); err == nil {
		if t, err := time.ParseInLocation("20060102T150405", v, loc); err == nil {
			return name + ":" + t.UTC().Format("20060102T150405Z")
		}
	}

	// shortcut: a zone the system doesn't know, as Windows' names, keeps its
	// TZID without the VTIMEZONE; the organizer's own client knows it.
	return name + ";TZID=" + params["TZID"] + ":" + v
}

// Attendee is the address of mine (my addresses) that inv invites, as inv
// writes it: "" when inv isn't a request to answer (METHOD:REQUEST), its
// organizer is me or takes no replies, or it doesn't invite me.
func (inv *Invite) Attendee(mine []string) string {
	isMine := func(addr string) bool {
		return slices.ContainsFunc(mine, func(m string) bool { return strings.EqualFold(m, addr) })
	}

	if inv.Method != "REQUEST" || inv.UID == "" || inv.OrganizerAddr == "" || IsNoReply(inv.OrganizerAddr) || isMine(inv.OrganizerAddr) {
		return ""
	}

	for _, at := range inv.Attendees {
		if isMine(at) {
			return at
		}
	}

	return ""
}

// OutdatedBy says whether o, of a message of inv's conversation that comes
// after inv's when later is set, makes inv no longer one to answer: o is a
// newer request of the same event, or a cancel of it or its whole series.
func (inv *Invite) OutdatedBy(o *Invite, later bool) bool {
	if o.UID != inv.UID || o.Method != "REQUEST" && o.Method != "CANCEL" {
		return false
	}

	if o.RecurrenceID != inv.RecurrenceID && (o.Method != "CANCEL" || o.RecurrenceID != "") {
		return false
	}

	return o.Sequence > inv.Sequence || later && o.Sequence == inv.Sequence
}

// InviteReply is my answer to inv (an iTIP REPLY, RFC 5546), from me, its
// attendee (as Attendee gives it): partstat ACCEPTED, TENTATIVE or DECLINED.
func InviteReply(inv Invite, me *netmail.Address, attendee, partstat string, now time.Time) Draft {
	words := map[string][2]string{ // the subject's, and the text's
		"ACCEPTED":  {"Accepted", "accepted"},
		"TENTATIVE": {"Tentative", "tentatively accepted"},
		"DECLINED":  {"Declined", "declined"},
	}[partstat]

	lines := []string{"BEGIN:VCALENDAR", "PRODID:-//courrier//EN", "VERSION:2.0", "METHOD:REPLY", "BEGIN:VEVENT",
		"UID:" + inv.UID, "SEQUENCE:" + strconv.Itoa(inv.Sequence)}
	if inv.RecurrenceID != "" {
		lines = append(lines, inv.RecurrenceID)
	}

	lines = append(lines, inv.Times...)
	lines = append(lines, "DTSTAMP:"+now.UTC().Format("20060102T150405Z"),
		"ORGANIZER"+icsCN(inv.Organizer, inv.OrganizerAddr)+":mailto:"+inv.OrganizerAddr,
		"ATTENDEE;PARTSTAT="+partstat+icsCN(me.Name, attendee)+":mailto:"+attendee)

	if inv.Summary != "" {
		lines = append(lines, "SUMMARY:"+icsEscape.Replace(inv.Summary))
	}

	lines = append(lines, "END:VEVENT", "END:VCALENDAR")

	var cal strings.Builder
	for _, l := range lines {
		cal.WriteString(icsFold(l))
	}

	to := &netmail.Address{Address: inv.OrganizerAddr}
	if inv.Organizer != inv.OrganizerAddr {
		to.Name = inv.Organizer
	}

	return Draft{From: FormatAddr(me), To: FormatAddr(to), Subject: words[0] + ": " + strings.Join(strings.Fields(inv.Summary), " "),
		Text: fmt.Sprintf("%s has %s: %s\n", cmp.Or(me.Name, me.Address), words[1], inv.Summary), Calendar: cal.String()}
}

var icsEscape = strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\r\n", `\n`, "\n", `\n`, "\r", `\n`)

// icsCN is the CN parameter of name, "" when it is none or only addr.
// A parameter value can't hold a quote or a control character.
func icsCN(name, addr string) string {
	name = strings.Map(func(r rune) rune {
		if r == '"' || r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, name)

	if name == "" || name == addr {
		return ""
	}

	return `;CN="` + name + `"`
}

// icsFold writes a content line folded at 75 octets, between characters,
// as RFC 5545 asks.
func icsFold(line string) string {
	var sb strings.Builder
	for n := 75; len(line) > n; n = 74 { // a continuation starts with a space
		i := n
		for i > n-3 && !utf8.RuneStart(line[i]) { // a character is 4 octets at most; invalid UTF-8 cuts anywhere
			i--
		}

		sb.WriteString(line[:i] + "\r\n ")
		line = line[i:]
	}

	sb.WriteString(line + "\r\n")

	return sb.String()
}
