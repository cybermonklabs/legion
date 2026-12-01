package admit

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Every rule the repository keeps besides the daemon's own (record.SlotRules) reaches the readers
// of the choices it makes: each row of TestEveryReaderOfTheSlotRuleTakesTheRule whose own rule
// makes only choices the kept rule makes the same way, in the circumstances the row reads
// (keptRuleMakes), runs through the daemon's own chain of handlers under the kept rule and must
// give the outcome of its own rule (slotRuleReader.changed). A rule fails by name if a reader
// reads it wrongly, if another of its choices undoes the expected outcome, or if no row reads
// one of the choices it moves off record.MainRule.
func TestEveryKeptRuleTakesTheReadersRows(t *testing.T) {
	rows := slotRuleReaders()
	for _, rule := range record.SlotRules()[1:] {
		t.Run(rule.Name, func(t *testing.T) {
			read := make(map[string]bool)
			for _, row := range rows {
				if !keptRuleMakes(rule, row) {
					continue
				}
				for _, choice := range row.changes {
					read[choice] = true
				}
				t.Run(row.reader, func(t *testing.T) {
					if got := row.outcome(t, rule); got != row.changed {
						t.Errorf("under the rule %q: %s\nwant %s, as under %q\n(%s)", rule.Name, got, row.changed, row.rule.Name, row.why)
					}
				})
			}
			for _, choice := range choicesMoved(rule) {
				if !read[choice] {
					t.Errorf("the rule %q moves record.SlotRule.%s off the daemon's own, and no row of "+
						"TestEveryReaderOfTheSlotRuleTakesTheRule reads that choice made its way", rule.Name, choice)
				}
			}
		})
	}
}

// keptRuleMakes says whether rule makes each choice row changes the way row's own rule makes it:
// the same value of the field, and for KeepsSlotIn, the same answers with and without a binding
// in each phase where the list moves an answer. A rule that leaves out a phase altogether does
// not read a row about keeping a slot there by phase alone. The row about giving a bound slot
// back for a link wait also needs a rule that gives slots back for link waits.
func keptRuleMakes(rule record.SlotRule, row slotRuleReader) bool {
	if at := row.keepsUnboundIn; at != "" && !rule.KeepsSlotAt(record.Issue{Phase: at}, at) {
		return false
	}
	if row.requiresLinkRelease && !rule.LinkWaitGivesBack {
		return false
	}
	for _, choice := range row.changes {
		if choice == "KeepsSlotIn" {
			without := withMainChoice(row.rule, choice)
			for _, stands := range phase.All {
				bound := slotPhaseIssue("ACME-10", stands)
				unbound := bound
				unbound.SlotBinding = nil
				answers := func(r record.SlotRule) [2]bool {
					return [2]bool{r.KeepsSlotAt(bound, stands), r.KeepsSlotAt(unbound, stands)}
				}
				if want := answers(row.rule); want != answers(without) && want != answers(rule) {
					return false
				}
			}
			continue
		}
		made, wanted := reflect.ValueOf(rule).FieldByName(choice).Interface(), reflect.ValueOf(row.rule).FieldByName(choice).Interface()
		if !reflect.DeepEqual(made, wanted) {
			return false
		}
	}
	return true
}
