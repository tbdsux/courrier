package main

import (
	"reflect"
	"testing"

	"courrier/store"
)

// A rule that moves mail to Junk keeps its action through the editor, and
// the summary names an action of a newer version rather than dropping it.
func TestJunkRule(t *testing.T) {
	a, _, _, acc := actionsApp(t)
	r := store.Rule{ID: 1, AccountID: acc, Name: "Spam", Query: "from:spam", Actions: []store.RuleAction{{Op: "junk"}}, Enabled: true}
	a.editRule(r)

	if got := a.rule(&a.ruleEd); !reflect.DeepEqual(got, r) {
		t.Errorf("edited %+v", got)
	}

	r.Actions = append(r.Actions, store.RuleAction{Op: "teleport"})
	if got := a.ruleSummary(r); got != "jane@example.com · from:spam → move to Junk, teleport" {
		t.Errorf("summary %q", got)
	}
}
