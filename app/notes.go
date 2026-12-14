package main

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"net"
	netmail "net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/ui"
)

// note is a line above a message's text: a warning, or something the
// message offers.
type note struct {
	warn  bool
	trust bool // what the sender checks found: never drawn among a message's HTML
	rsvp  bool // the invite's, which may take my answer
	text  string
}

// notes are the notes of message m, whose body is b.
func notes(m store.Message, b courrier.Body) []note {
	var out []note
	if b.Auth.Failed() {
		who := locales.NoteWhoItSays()
		if _, domain, ok := strings.Cut(m.FromAddr, "@"); ok {
			who = domain
		}

		out = append(out, note{warn: true, trust: true, text: locales.NoteAuthFailed(who)})
	}

	if n, ok := signatureNote(b.Security); ok {
		n.trust = true
		out = append(out, n)
	}

	if inv := b.Invite; inv != nil {
		out = append(out, note{warn: inv.Method == "CANCEL", rsvp: true, text: inviteText(*inv)})
	}

	if b.NoReply {
		out = append(out, note{text: locales.NoteNoReply()})
	}

	if b.Trackers > 0 {
		out = append(out, note{text: locales.NoteTrackers(b.Trackers)})
	}

	return out
}

// signatureNote says how a message was signed or encrypted.
func signatureNote(s courrier.Security) (note, bool) {
	switch {
	case s.Encrypted:
		return note{warn: true, text: locales.NoteEncrypted(s.Kind)}, true
	case s.Signed && s.Kind == "PGP":
		return note{text: locales.NotePGPSigned()}, true
	case s.Signed && s.Problem != "":
		return note{warn: true, text: locales.NoteSMIMEBad(s.Problem)}, true
	case s.Signed:
		return note{text: locales.NoteSMIMEGood(s.Signer)}, true
	}

	return note{}, false
}

// canReply tells whether replying to m, whose body is b (all: and to its
// other recipients), reaches anyone but me (mine).
func canReply(m store.Message, b courrier.Body, all bool, mine []string) bool {
	if !b.NoReply {
		return true
	}

	if !all {
		return false
	}

	for _, ad := range courrier.Addrs(m.To + ", " + m.Cc) {
		if !courrier.IsNoReply(ad.Address) && !slices.ContainsFunc(mine, func(x string) bool { return strings.EqualFold(x, ad.Address) }) {
			return true
		}
	}

	return false
}

// inviteText says what an invite is, when and where, on one line.
func inviteText(inv courrier.Invite) string {
	kind := map[string]string{"REQUEST": locales.InviteRequest(), "CANCEL": locales.InviteCancel(), "REPLY": locales.InviteReply()}[inv.Method]
	parts := []string{locales.InviteTitle(cmp.Or(kind, locales.InviteEvent()), cmp.Or(inv.Summary, locales.InviteNoTitle()))}
	switch s, e := inv.Start.Local(), inv.End.Local(); {
	case inv.Start.IsZero():
	case inv.AllDay:
		parts = append(parts, locales.InviteAllDay(localDate(s, "MMMEd")))
	case inv.End.IsZero():
		parts = append(parts, longDate(s))
	case s.YearDay() == e.YearDay() && s.Year() == e.Year():
		parts = append(parts, longDate(s)+"–"+localDate(e, "Hm"))
	default:
		parts = append(parts, longDate(s)+" – "+longDate(e))
	}

	if inv.Location != "" {
		parts = append(parts, inv.Location)
	}

	if inv.Organizer != "" {
		parts = append(parts, locales.InviteFrom(inv.Organizer))
	}

	return strings.Join(parts, " · ")
}

// trustNotes draws the sender checks of r's messages above the web view,
// where a message's HTML can neither hide nor imitate them.
func (a *app) trustNotes(c *ui.Context, r *reader) {
	var lines []note
	for _, m := range r.thread {
		b, ok := r.bodies[m.ID]
		if !ok {
			continue
		}

		for _, n := range notes(m, b) {
			if len(r.thread) > 1 {
				n.text = cmp.Or(m.FromAddr, author(m)) + ": " + n.text
			}

			if n.trust && !slices.ContainsFunc(lines, func(l note) bool { return l.text == n.text }) {
				lines = append(lines, n)
			}
		}
	}

	if len(lines) == 0 {
		return
	}

	t := c.Theme()
	ui.Scroll(c).MaxHeight(96).Children(func() {
		ui.Column(c).Children(func() {
			for i, n := range lines {
				color := t.Accent
				if n.warn {
					color = t.Warning
				}

				ui.Row(c.Key(i)).Gap(10).AlignItems(ui.Center).Padding(8, 24).Background(color.Alpha(0.12)).Children(func() {
					ui.Text(c, n.text).Wrap().Grow(1).Shrink(1)
				})
			}
		})
	})
}

// reminderNote says when my message in r's conversation comes back if no
// one replies, or, once due, that it waits for mail to sync to tell, and
// offers to cancel that. Its slot stays when there's no note, so what
// follows, as the reply being written, keeps its place and state (focus,
// caret) when the note comes and goes on the minute tick.
func (a *app) reminderNote(c *ui.Context, r *reader) {
	ui.Column(c).Children(func() {
		for _, m := range slices.Backward(r.thread) {
			due, ok := a.reminder(m)
			if !ok {
				continue
			}

			now := time.Now()
			text := locales.NoteRemind(laterLabel(due, now))
			if !due.After(now) {
				text = locales.NoteRemindWaiting()
			}

			t := c.Theme()
			ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(8, 24).Background(t.Accent.Alpha(0.12)).Children(func() {
				ui.Text(c, text).Wrap().Grow(1).Shrink(1)

				if ui.Button(c, locales.RemindCancel()).Clicked() {
					a.cancelReminder(m)
				}
			})

			return
		}
	})
}

// pageNotes writes m's notes for the conversation's page, but for the
// sender checks, which trustNotes draws, and the answers to its invite.
func (r *reader) pageNotes(sb *strings.Builder, m store.Message, b courrier.Body) {
	for _, n := range notes(m, b) {
		if n.trust {
			continue
		}

		class := "note"
		if n.warn {
			class += " warn"
		}

		fmt.Fprintf(sb, `<div class="%s"><span>%s</span>`, class, html.EscapeString(n.text))

		if at := r.attendee(m, b.Invite); n.rsvp && at != "" {
			sent := r.answers[rsvpPref(*b.Invite, at)]
			if sent != "" {
				fmt.Fprintf(sb, `<span class="rsvp">%s</span>`, html.EscapeString(locales.InviteAnswered(sent)))
			}

			for _, p := range rsvps {
				on := ""
				if p == sent {
					on = ` class="on"`
				}

				fmt.Fprintf(sb, `<a%s href="courrier://rsvp/%d?answer=%s">%s</a>`, on, m.ID, p, html.EscapeString(rsvpLabel(p)))
			}
		}

		sb.WriteString("</div>")
	}
}

// cardNotes draws m's notes on its native card.
func (a *app) cardNotes(c *ui.Context, r *reader, m store.Message, b courrier.Body) {
	t := c.Theme()
	for i, n := range notes(m, b) {
		color := t.Accent
		if n.warn {
			color = t.Warning
		}

		ui.Row(c.Key(i)).Gap(10).AlignItems(ui.Center).Padding(6, 12).Radius(8).Background(color.Alpha(0.12)).Children(func() {
			ui.Text(c, n.text).Wrap().Grow(1).Shrink(1)

			if at := r.attendee(m, b.Invite); n.rsvp && at != "" {
				a.rsvpButtons(c, r, m, r.answers[rsvpPref(*b.Invite, at)])
			}
		})
	}
}

// rsvps are the answers to an invite, as iTIP writes them.
var rsvps = []string{"ACCEPTED", "TENTATIVE", "DECLINED"}

func rsvpLabel(partstat string) string {
	switch partstat {
	case "ACCEPTED":
		return locales.InviteAccept()
	case "TENTATIVE":
		return locales.InviteMaybe()
	}

	return locales.InviteDecline()
}

// rsvpPref is the preference keeping my answer to inv, as attendee: to
// this version (SEQUENCE) of the event, or of the occurrence it is.
func rsvpPref(inv courrier.Invite, attendee string) string {
	return "rsvp:" + inv.UID + " " + strconv.Itoa(inv.Sequence) + " " + inv.RecurrenceID + " " + strings.ToLower(attendee)
}

// attendee is the address of mine that m's invite, inv, invites: of m's
// account first, which answers it. It is "" when the conversation has a
// newer request or a cancel of the event, as the organizer ignores answers
// to an old version, or while a later message, which may be one, is still
// being fetched.
func (r *reader) attendee(m store.Message, inv *courrier.Invite) string {
	if inv == nil {
		return ""
	}

	later := false
	for _, x := range r.thread {
		b, has := r.bodies[x.ID]
		if later && !has && r.pending > 0 {
			return ""
		}

		// A later copy of the same version counts from its organizer alone:
		// a forward of the invite doesn't take its answers.
		if o := b.Invite; o != nil && inv.OutdatedBy(o, later && (o.Method != "REQUEST" || strings.EqualFold(x.FromAddr, o.OrganizerAddr))) {
			return ""
		}

		later = later || x.ID == m.ID
	}

	return cmp.Or(inv.Attendee(r.mineIn[m.AccountID]), inv.Attendee(r.mine))
}

// myAddrsIn are my addresses, by account.
func (a *app) myAddrsIn() map[int64][]string {
	out := map[int64][]string{}
	for _, acc := range a.accounts {
		for _, id := range a.identsOf(acc) {
			out[acc.ID] = append(out[acc.ID], id.Email)
		}
	}

	return out
}

// rsvpButtons answers m's invite, the answer sent shown chosen.
func (a *app) rsvpButtons(c *ui.Context, r *reader, m store.Message, sent string) {
	if sent != "" {
		ui.Text(c, locales.InviteAnswered(sent)).FontSize(12).TextColor(c.Theme().TextMuted).SingleLine()
	}

	for _, p := range rsvps {
		var btn ui.Element
		if p == sent {
			restore := softAccent(c)
			btn = ui.PrimaryButton(c.Key(p), rsvpLabel(p))
			restore()
		} else {
			btn = ui.Button(c.Key(p), rsvpLabel(p))
		}

		if btn.Clicked() {
			a.answerInvite(r, m, p)
		}
	}
}

// answerInvite sends my answer to m's invite, partstat ACCEPTED, TENTATIVE
// or DECLINED, from the address it invites, through the outbox as any
// mail, and keeps it to show. The answer shown may be sent again, as when
// it was taken back out of the outbox.
func (a *app) answerInvite(r *reader, m store.Message, partstat string) {
	inv := r.bodies[m.ID].Invite
	me := r.attendee(m, inv)
	if me == "" {
		return
	}

	var from store.Identity // of m's account, else another's
	for _, acc := range a.accounts {
		for _, id := range a.identsOf(acc) {
			if strings.EqualFold(id.Email, me) && (from.Email == "" || id.AccountID == m.AccountID) {
				from = id
			}
		}
	}

	if from.Email == "" {
		return
	}

	now := time.Now()
	d := courrier.InviteReply(*inv, &netmail.Address{Name: from.Name, Address: from.Email}, me, partstat, now)
	raw, rcpts, err := courrier.Build(d, now)
	if err == nil { // the organizer isn't made a contact: the invite may be spam
		_, err = a.st.Enqueue(from.AccountID, 0, courrier.Outgoing{Raw: raw, Rcpts: rcpts, SendAfter: now}, "")
	}

	if err != nil {
		a.toast = locales.InviteAnswerFailed(err.Error())
		return
	}

	// The answer is queued: failing to keep it only shows no button chosen
	// once the conversation opens again.
	a.st.SetPref(rsvpPref(*inv, me), partstat)
	r.answers[rsvpPref(*inv, me)] = partstat

	if s := a.syncer(from.AccountID); s != nil {
		s.SendNow()
	}

	a.reloadMail()
}

// linkAsk is a link whose text showed another site, waiting for the
// user's word to open it.
type linkAsk struct {
	open bool
	url  string
	mis  courrier.Mislink
}

// openLink opens a link of the message shown in the browser, after asking
// when its text showed another site than it goes to.
func (a *app) openLink(raw, host string) {
	if r := a.cur; r != nil {
		for _, b := range r.bodies {
			for _, mis := range b.Mislinks {
				if strings.EqualFold(mis.Target, host) {
					a.link = linkAsk{open: true, url: raw, mis: mis}
					return
				}
			}
		}
	}

	if net.ParseIP(host) != nil { // browsers write any numeric form of an address this way
		a.link = linkAsk{open: true, url: raw, mis: courrier.Mislink{Target: host}}
		return
	}

	a.openURL(raw)
}

func (a *app) linkDialog(c *ui.Context) {
	if !a.link.open {
		return
	}

	l := a.link
	msg := locales.LinkMismatch(l.mis.Shown, l.mis.Target)
	if l.mis.Shown == "" {
		msg = locales.LinkBare(l.mis.Target)
	}

	if ui.AlertDialog(c, &a.link.open, locales.LinkOpenTitle(l.mis.Target), msg, locales.CommonCancel(), locales.LinkOpen()) == 1 {
		a.openURL(l.url)
	}
}

// listMessage is the newest message of r's conversation that a mailing
// list sent, the one to leave the list with.
func (r *reader) listMessage() (store.Message, bool) {
	for _, m := range slices.Backward(r.thread) {
		if len(r.bodies[m.ID].Unsubscribe) > 0 {
			return m, true
		}
	}

	return store.Message{}, false
}

// guessedUnsubscribe is the unsubscribe link found in the text of the
// newest message that has one, not counting mine, which may quote one.
// A build can come many times a second, so each message is read once.
func (r *reader) guessedUnsubscribe() string {
	for _, m := range slices.Backward(r.thread) {
		b, ok := r.bodies[m.ID]
		if !ok || m.Special == "sent" || m.Special == "drafts" {
			continue
		}

		link, read := r.guessed[m.ID]
		if !read {
			link = courrier.UnsubscribeLink(b.HTML)
			if r.guessed == nil {
				r.guessed = map[int64]string{}
			}

			r.guessed[m.ID] = link
		}

		if link != "" {
			return link
		}
	}

	return ""
}

// unsubscribeBanner offers to leave the mailing list of the conversation
// shown, above its messages: as its header says, else, if Settings allows
// that guess, by a link found in its text.
func (a *app) unsubscribeBanner(c *ui.Context, r *reader) {
	if !a.set.UnsubscribeBanner || r.unsubscribed {
		return
	}

	m, ok := r.listMessage()
	text, link := locales.UnsubMailingList(author(m)), ""
	if !ok {
		if a.set.UnsubscribeGuess {
			link = r.guessedUnsubscribe()
		}

		if link == "" {
			return
		}

		text = locales.UnsubGuessed(linkHost(link))
	}

	ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(8, 24).Background(a.pal.sidebar).Children(func() {
		ui.Text(c, text).Wrap().Grow(1).Shrink(1)

		btn := ui.Button(c, locales.UnsubButton())
		if link != "" {
			btn = btn.Tooltip(link)
		}

		if btn.Clicked() {
			switch {
			case link == "":
				a.unsubscribe(r, m, r.bodies[m.ID])
			case a.openURL != nil:
				a.openLink(link, linkHost(link))
			}
		}
	})
	ui.Divider(c)
}

// muteBanner says the conversation shown is muted, above its messages,
// with a way to unmute it.
func (a *app) muteBanner(c *ui.Context, r *reader) {
	if !r.muted {
		return
	}

	ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(8, 24).Background(a.pal.sidebar).Children(func() {
		ui.Text(c, locales.NoteMuted()).Wrap().Grow(1).Shrink(1)

		if ui.Button(c, locales.ActionUnmute()).Clicked() {
			a.unmute(r.thread)
		}
	})
	ui.Divider(c)
}

// linkHost is the host of a link UnsubscribeLink found.
func linkHost(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return link
	}

	return u.Hostname()
}

// unsubscribe follows m's List-Unsubscribe: one POST when the sender
// allows it, else a message to write, else the sender's page.
func (a *app) unsubscribe(r *reader, m store.Message, b courrier.Body) {
	switch {
	case b.OneClick:
		u, update, who := b.UnsubscribeURL(), a.update, author(m)
		a.toast = locales.ToastUnsubscribing()
		r.unsubscribed = true // no second POST; a failure offers it again
		go func() {
			err := courrier.Unsubscribe(context.Background(), u)
			update(func() {
				if err != nil {
					r.unsubscribed = false
					a.toast = locales.ToastUnsubscribeFailed(err.Error())
				} else {
					a.toast = locales.ToastUnsubscribed(who)
				}
			})
		}()

	case b.UnsubscribeMailto() != "":
		a.openMailto(b.UnsubscribeMailto())

	case a.openURL != nil: // asked first, as any link to a bare address
		a.openLink(b.UnsubscribeURL(), linkHost(b.UnsubscribeURL()))
	}
}
