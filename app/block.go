package main

import (
	"slices"
	"strings"

	"courrier/app/locales"
	"courrier/store"

	"github.com/egoist/mygo/ui"
)

// blockable reports whether m's sender can be blocked: an address that
// isn't one of the user's own.
func (a *app) blockable(m store.Message) bool {
	return store.Blockable(m.FromAddr) && !slices.ContainsFunc(a.myAddrs(), func(s string) bool { return strings.EqualFold(s, m.FromAddr) })
}

// blockers are the rules that block m's sender, when one of them is on.
func (a *app) blockers(m store.Message) []store.Rule {
	if rs := store.Blockers(a.rules, m.AccountID, m.FromAddr); len(rs) > 0 && rs[0].Enabled {
		return rs
	}

	return nil
}

// blockLabel names toggleBlock for m: Unblock when its sender is blocked.
func (a *app) blockLabel(m store.Message) string {
	if len(a.blockers(m)) > 0 {
		return locales.ActionUnblock(m.FromAddr)
	}

	return locales.ActionBlock(m.FromAddr)
}

// blockIcon draws toggleBlock for m.
func (a *app) blockIcon(m store.Message) *ui.SVG {
	if len(a.blockers(m)) > 0 {
		return userIcon
	}

	return userXIcon
}

// toggleBlock unblocks m's sender, or asks before blocking it.
func (a *app) toggleBlock(m store.Message) {
	if rs := a.blockers(m); len(rs) > 0 {
		a.unblock(rs, m.FromAddr)
		return
	}

	a.blocking, a.askBlock = m, true
}

// block sends the mail of m's sender to Junk from now on, with a rule, and
// moves the sender's mail in its account's Inbox there now.
func (a *app) block(m store.Message) {
	was := store.Blockers(a.rules, m.AccountID, m.FromAddr) // for Undo
	r, err := a.st.Block(m.AccountID, m.FromAddr, locales.ActionBlock(m.FromAddr))
	if err != nil {
		a.toast = locales.CommonSaveFailed(err.Error())
		return
	}

	a.reloadRules()

	ms, err := a.st.InboxFrom(m.AccountID, m.FromAddr)
	if err != nil {
		a.toast = locales.ToastMoveFailed(err.Error())
		return
	}

	done := locales.ToastBlocked(m.FromAddr)
	a.undo = nil
	if a.move(ms, 0, "junk", done) != nil { // as junk does
		return
	}

	if a.undo == nil { // nothing left the Inbox
		a.toast = done
		return
	}

	// Its Undo unblocks too: it deletes the rule, or turns it off again.
	// shortcut: one turned off again stays first of the rules, restore the order if that matters.
	a.undo.also = func() error {
		defer a.reloadRules()

		if len(was) == 0 {
			return a.st.DeleteRule(r.ID)
		}

		return a.st.SaveRule(&was[0])
	}
}

// unblock stops rs, every rule that blocks addr, blocking it.
func (a *app) unblock(rs []store.Rule, addr string) {
	if err := a.dropBlocks(rs, addr); err != nil {
		a.toast = locales.ToastChangeFailed(err.Error())
		return
	}

	a.toast = locales.ToastUnblocked(addr)
}

// dropBlocks takes the junk and quiet actions out of rs, the rules that
// block addr, and deletes each left with no other. One that keeps others
// loses the name a block gave it, in any language, for the dialog's.
func (a *app) dropBlocks(rs []store.Rule, addr string) error {
	defer a.reloadRules()

	for _, r := range rs {
		r.Actions = slices.DeleteFunc(slices.Clone(r.Actions), func(x store.RuleAction) bool { return x.Op == "junk" || x.Op == "quiet" })
		if len(r.Actions) == 0 {
			if err := a.st.DeleteRule(r.ID); err != nil {
				return err
			}

			continue
		}

		if slices.ContainsFunc(locales.Catalog.Languages(), func(l string) bool { return strings.EqualFold(r.Name, locales.In(l).ActionBlock(addr)) }) {
			r.Name = r.Query
		}

		if err := a.st.SaveRule(&r); err != nil {
			return err
		}
	}

	return nil
}

// blockDialog asks before blocking a sender.
func (a *app) blockDialog(c *ui.Context) {
	if !a.askBlock {
		return
	}

	body := locales.BlockBody(a.accountOf(store.Folder{AccountID: a.blocking.AccountID})) // the rule is that account's alone
	if ui.AlertDialog(c, &a.askBlock, locales.BlockTitle(a.blocking.FromAddr), body, locales.CommonCancel(), locales.BlockConfirm()) == 1 {
		a.block(a.blocking)
	}
}
