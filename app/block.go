package main

import (
	"slices"
	"strings"

	"courrier/app/locales"
	courrier "courrier/mail"
	"courrier/store"

	"github.com/egoist/mygo/ui"
)

// blockable reports whether m's sender can be blocked: an address that
// isn't one of the user's own.
func (a *app) blockable(m store.Message) bool {
	return store.Blockable(m.FromAddr) && !slices.ContainsFunc(a.myAddrs(), func(s string) bool { return strings.EqualFold(s, m.FromAddr) })
}

// blocker is the rule, on, that blocks m's sender.
func (a *app) blocker(m store.Message) (store.Rule, bool) {
	r, ok := store.Blocker(a.rules, m.AccountID, m.FromAddr)
	return r, ok && r.Enabled
}

// blockLabel names toggleBlock for m: Unblock when its sender is blocked.
func (a *app) blockLabel(m store.Message) string {
	if _, ok := a.blocker(m); ok {
		return locales.ActionUnblock(m.FromAddr)
	}

	return locales.ActionBlock(m.FromAddr)
}

// blockIcon draws toggleBlock for m.
func (a *app) blockIcon(m store.Message) *ui.SVG {
	if _, ok := a.blocker(m); ok {
		return userIcon
	}

	return userXIcon
}

// toggleBlock unblocks m's sender, or asks before blocking it.
func (a *app) toggleBlock(m store.Message) {
	if r, ok := a.blocker(m); ok {
		a.unblock(r, m.FromAddr)
		return
	}

	a.blocking, a.askBlock = m, true
}

// block sends the mail of m's sender to Junk from now on, with a rule, and
// moves m and the sender's mail in its account's Inbox there now.
func (a *app) block(m store.Message) {
	r, err := a.st.Block(m.AccountID, m.FromAddr, locales.ActionBlock(m.FromAddr))
	if err != nil {
		a.toast = locales.CommonSaveFailed(err.Error())
		return
	}

	a.reloadRules()

	m.IDs = nil // the sender's message, not the others of its conversation
	ms := []store.Message{m}
	q := courrier.ParseQuery(r.Query)
	for _, f := range a.folders {
		if f.AccountID != m.AccountID || f.Special != "inbox" {
			continue
		}

		in, err := a.st.Messages(f.ID, 10000)
		if err != nil {
			a.toast = locales.ToastMoveFailed(err.Error())
			return
		}

		for _, x := range in {
			if x.ID != m.ID && q.Matches(x.Header) {
				ms = append(ms, x)
			}
		}
	}

	ms = slices.DeleteFunc(ms, func(x store.Message) bool { return x.Special == "junk" })
	if len(ms) == 0 {
		a.toast = locales.ToastBlocked(m.FromAddr)
		return
	}

	a.move(ms, 0, "junk", locales.ToastBlocked(m.FromAddr)) // as junk does
}

func (a *app) unblock(r store.Rule, addr string) {
	if err := a.st.DeleteRule(r.ID); err != nil {
		a.toast = locales.CommonDeleteFailed(err.Error())
		return
	}

	a.reloadRules()
	a.toast = locales.ToastUnblocked(addr)
}

// blockDialog asks before blocking a sender.
func (a *app) blockDialog(c *ui.Context) {
	if a.askBlock && ui.AlertDialog(c, &a.askBlock, locales.BlockTitle(a.blocking.FromAddr), locales.BlockBody(), locales.CommonCancel(), locales.BlockConfirm()) == 1 {
		a.block(a.blocking)
	}
}
