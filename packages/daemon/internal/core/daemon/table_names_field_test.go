package daemon_test

import (
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The table's comparison names the field or the effect where Go and its copy first differ, as
// v-live-compare's negative control asks of each comparison ("names the field or effect"; R10: the
// test "names the first event at which the two differ"): a Go table whose new entries are created
// 1 ms late differs from the copy first in that entry's Created, and one that tells the owner under
// another name first in that owner notice's To. TestWorkflowStepAgreesWithLean names both
// (State.Table.Entries[i].Created, effects[i].Table.To); TestStepAgreesWithLean prints the whole two
// answers instead.
func TestTableComparisonNamesTheField(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	createdLate := func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		next, effects := daemon.StepTable(l, tab, e)
		if len(next.Entries) > len(tab.Entries) {
			entries := slices.Clone(next.Entries)
			entries[len(entries)-1].Created++
			next.Entries = entries
		}
		return next, effects
	}
	ownerRenamed := func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		next, effects := daemon.StepTable(l, tab, e)
		effects = slices.Clone(effects)
		for i := range effects {
			if effects[i].Kind == daemon.OwnerNotice {
				effects[i].To += "/"
			}
		}
		return next, effects
	}
	for _, c := range []struct {
		name  string
		step  stepFunc
		names *regexp.Regexp
	}{
		{"state field", createdLate, regexp.MustCompile(`Entries\[\d+\]\.Created`)},
		{"effect field", ownerRenamed, regexp.MustCompile(`effects\[\d+\]\.(Table\.)?To`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			start, seed, want := firstChange(t, c.step)
			l, evs := sequence(seed, start)
			got, diff := firstDifference(t, l, start, evs, c.step)
			if got != want {
				t.Fatalf("seed %d: the comparison failed at event %d, want event %d, the first the fault changes", seed, got, want)
			}
			if !c.names.MatchString(diff) {
				t.Fatalf("seed %d: the comparison failed at event %d without naming the field %s:\n%.600s", seed, got, c.names, diff)
			}
		})
	}
}
