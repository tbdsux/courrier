package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"courrier/app/locales"
	"courrier/store"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Remind me if no reply: a message I sent comes back, flagged and with a
// notification, when no one has answered it by the time picked.

// sentByMe tells whether m is a message I sent, which a reminder can take.
func (a *app) sentByMe(m store.Message) bool {
	if m.MessageID == "" || m.Special == "drafts" {
		return false
	}

	return m.Special == "sent" || slices.ContainsFunc(a.myAddrs(), func(x string) bool { return strings.EqualFold(x, m.FromAddr) })
}

// reminder is when m's pending reminder is due.
func (a *app) reminder(m store.Message) (time.Time, bool) {
	for _, r := range a.reminders {
		if r.AccountID == m.AccountID && r.MessageID == m.MessageID {
			return r.Due, true
		}
	}

	return time.Time{}, false
}

// loadReminders reads the pending reminders from the cache.
func (a *app) loadReminders() {
	rs, err := a.st.Reminders()
	if err != nil {
		a.toast = locales.ToastReadRemindersFailed(err.Error())
		return
	}

	a.reminders = rs
}

// remindMenu offers the times to be reminded of m at, and to cancel the
// reminder it has.
func (a *app) remindMenu(menu *ui.Menu, m store.Message) {
	if _, ok := a.reminder(m); ok {
		if menu.Item(locales.RemindCancel()).Chosen() {
			a.cancelReminder(m)
		}

		menu.Separator()
	}

	laterMenu(menu, &a.later, locales.RemindBy(), func(at time.Time) { a.remind(m, at) })
}

// askRemind asks when to be reminded of m.
func (a *app) askRemind(m store.Message) {
	a.later.ask(locales.RemindBy(), func(at time.Time) { a.remind(m, at) })
}

func (a *app) remind(m store.Message, at time.Time) {
	if err := a.st.Remind(m, at); err != nil {
		a.toast = locales.ToastRemindFailed(err.Error())
		return
	}

	a.loadReminders()
	a.toast = locales.NoteRemind(laterLabel(at, time.Now()))
}

func (a *app) cancelReminder(m store.Message) {
	if err := a.st.CancelReminder(m.AccountID, m.MessageID); err != nil {
		a.toast = locales.ToastRemindFailed(err.Error())
		return
	}

	a.loadReminders()
	a.toast = locales.ToastReminderCancelled()
}

// followUps ends the reminders due, each once its account has synced since
// it came due and isn't failing to, so a reply that came while courrier was
// closed, asleep or offline counts. A message no one answered is flagged,
// and a notification says so.
func (a *app) followUps() {
	a.loadReminders()
	now, ended, flagged := time.Now(), false, false
	for _, r := range a.reminders {
		if sy := a.syncers[r.AccountID]; r.Due.After(now) || sy == nil || sy.status.Err != nil || !sy.status.Updated.After(r.Due) {
			continue
		}

		m, nudge, err := a.st.FollowUp(r)
		if err != nil {
			a.toast = locales.ToastReadRemindersFailed(err.Error())
			continue
		}

		ended = true

		if nudge {
			flagged = true
			a.flush([]store.Message{m})
			a.notifyNoReply(m)
		}
	}

	if ended {
		a.loadReminders()
	}

	if flagged {
		a.reloadMail()
	}
}

// notifyNoReply says no one has answered m, unless its account's
// notifications are off; its click opens m.
func (a *app) notifyNoReply(m store.Message) {
	if a.notify == nil || !*a.notifyOn(m.AccountID) {
		return
	}

	a.notify(mygo.NotificationOptions{ID: fmt.Sprintf("msg:%d:%d", m.AccountID, m.ID), Group: a.accountOf(store.Folder{AccountID: m.AccountID}),
		Silent: !a.set.Sound, Title: locales.NotifyNoReply(subject(m.Subject)), Body: m.To})
}
