package workflow

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A settlement of the wake rig's head (LEGION-208 implementing, its pull request #42 at head1),
// weighed against the one standing before it, in every row of three things
// (dispatch://INFRA-6293 R6):
//
//   - the word the settlement standing before gives unit: success, failure, cancelled, skipped, or
//     none, unit being a name new to the head;
//   - the change to unit: the same run; a newer run with the same word; a newer run with another
//     word, the next one of success, failure, cancelled, skipped, success; and, for a name new to
//     the head, a run of each of the four words;
//   - the skipped run of approval beside it: none; a run of approval, a skipped name new to the
//     head; or a newer run of approval, which the settlement standing before named skipped.
//
// Beside them stands build, the same run concluded success in both settlements. Each row says, as
// R6 gives it and not as the code under test computes it, whether the roles are told (tellChecks
// queues a CI-settled role message), and no row starts a role. A settlement whose only change is
// skipped runs, each new to the head or a newer run of its name, beside newer runs that stay
// success, tells nobody. A newer run of a check told failed or cancelled is a change whatever
// skipped runs stand beside it. A change of unit's word, or a name new to the head that is not
// skipped, is told. A newer run of unit that GitHub skipped changes no word of a unit told failed
// or cancelled: a skipped run says nothing of its check, so unit stays as told (classify's
// ranNothing). A row marked "line unchanged" keeps every word and adds no name, so its line is the
// one told already and tellChecks queues nothing.
//
// Negative controls: with a rule that takes a newer run of a told check as no change whatever its
// word, the two rows in which unit stays failure or cancelled under a newer run beside a skipped
// name new to the head fail, told by nobody; and without the rule's turning away of a run of a
// check new to the head that is not skipped, the two rows of a new run concluded success beside a
// skipped run of approval fail, told by nobody (a new run concluded failure or cancelled is still
// turned away, its word being no success).
func TestEachChangeOfACheckBesideSkippedRunsTellsAsR6Says(t *testing.T) {
	t.Parallel()
	// The change to unit: its run as told, a newer run of it, or a run of it where the settlement
	// standing before named no unit.
	const (
		sameRun  = "the same run"
		newerRun = "a newer run"
		newRun   = "a run new to the head"
	)
	// The skipped run of approval beside unit's: none; one where the settlement standing before
	// named no approval; or a newer run of approval, which that settlement named skipped.
	const (
		alone       = "with no skipped run beside"
		besideNew   = "beside a skipped name new to the head"
		besideNewer = "beside a newer run of a told skipped name"
	)
	// ran adds to fact a run of name of id with GitHub's word for it, as intake's decoder reads it,
	// and names it in the settlement's failed or cancelled group where the word is failure or
	// cancelled.
	ran := func(fact *intake.PullRequestChecks, name string, id int64, word string) {
		switch word {
		case "skipped":
			fact.CheckRuns = append(fact.CheckRuns, skippedRun(name, id))
			return
		case "failure":
			fact.Failing = append(fact.Failing, name)
		case "cancelled":
			fact.Cancelled = append(fact.Cancelled, name)
		}
		fact.CheckRuns = append(fact.CheckRuns, wordedRun(name, id, word))
	}
	for _, row := range []struct {
		// before is the word the settlement standing before gives unit, "" where it names none.
		before string
		change string
		// after is the word the row's settlement gives unit.
		after  string
		beside string
		// told is whether a role is told the row's settlement.
		told bool
	}{
		{"success", sameRun, "success", alone, false},      // line unchanged; no run changed
		{"success", newerRun, "success", alone, false},     // line unchanged
		{"success", newerRun, "failure", alone, true},      // unit's word changed
		{"failure", sameRun, "failure", alone, false},      // line unchanged; no run changed
		{"failure", newerRun, "failure", alone, false},     // line unchanged; a newer failed run
		{"failure", newerRun, "cancelled", alone, true},    // unit's word changed
		{"cancelled", sameRun, "cancelled", alone, false},  // line unchanged; no run changed
		{"cancelled", newerRun, "cancelled", alone, false}, // line unchanged; a newer cancelled run
		{"cancelled", newerRun, "skipped", alone, false},   // line unchanged: unit stays cancelled under its skipped run
		{"skipped", sameRun, "skipped", alone, false},      // line unchanged; no run changed
		{"skipped", newerRun, "skipped", alone, false},     // line unchanged; its only change is a skipped run
		{"skipped", newerRun, "success", alone, true},
		{"", newRun, "success", alone, true},
		{"", newRun, "failure", alone, true},
		{"", newRun, "cancelled", alone, true},
		{"", newRun, "skipped", alone, false},

		{"success", sameRun, "success", besideNew, false},
		{"success", newerRun, "success", besideNew, false},
		{"success", newerRun, "failure", besideNew, true},
		{"failure", sameRun, "failure", besideNew, false},
		{"failure", newerRun, "failure", besideNew, true},
		{"failure", newerRun, "cancelled", besideNew, true},
		{"cancelled", sameRun, "cancelled", besideNew, false},
		{"cancelled", newerRun, "cancelled", besideNew, true},
		{"cancelled", newerRun, "skipped", besideNew, true},
		{"skipped", sameRun, "skipped", besideNew, false},
		{"skipped", newerRun, "skipped", besideNew, false},
		{"skipped", newerRun, "success", besideNew, true},
		{"", newRun, "success", besideNew, true},
		{"", newRun, "failure", besideNew, true},
		{"", newRun, "cancelled", besideNew, true},
		{"", newRun, "skipped", besideNew, false},

		{"success", sameRun, "success", besideNewer, false},      // line unchanged; its only change is a skipped run
		{"success", newerRun, "success", besideNewer, false},     // line unchanged; skipped beside a newer run that stays success
		{"success", newerRun, "failure", besideNewer, true},      // unit's word changed
		{"failure", sameRun, "failure", besideNewer, false},      // line unchanged; its only change is a skipped run
		{"failure", newerRun, "failure", besideNewer, false},     // line unchanged
		{"failure", newerRun, "cancelled", besideNewer, true},    // unit's word changed
		{"cancelled", sameRun, "cancelled", besideNewer, false},  // line unchanged; its only change is a skipped run
		{"cancelled", newerRun, "cancelled", besideNewer, false}, // line unchanged
		{"cancelled", newerRun, "skipped", besideNewer, false},   // line unchanged: unit stays cancelled under its skipped run
		{"skipped", sameRun, "skipped", besideNewer, false},      // line unchanged; its only change is a skipped run
		{"skipped", newerRun, "skipped", besideNewer, false},     // line unchanged; its only changes are skipped runs
		{"skipped", newerRun, "success", besideNewer, true},
		{"", newRun, "success", besideNewer, true},
		{"", newRun, "failure", besideNewer, true},
		{"", newRun, "cancelled", besideNewer, true},
		{"", newRun, "skipped", besideNewer, false},
	} {
		before := "told " + row.before
		if row.before == "" {
			before = "no unit told"
		}
		t.Run(fmt.Sprintf("%s, %s concluded %s, %s", before, row.change, row.after, row.beside), func(t *testing.T) {
			t.Parallel()
			standing := settlement("head1")
			standing.CheckRuns = []record.AttemptRun{wordedRun("build", 1, "success")}
			if row.before != "" {
				ran(&standing, "unit", 2, row.before)
			}
			if row.beside == besideNewer {
				ran(&standing, "approval", 3, "skipped")
			}
			next := laterSettlement("head1", 2)
			next.CheckRuns = []record.AttemptRun{wordedRun("build", 1, "success")}
			if row.change == sameRun {
				ran(&next, "unit", 2, row.after)
			} else {
				ran(&next, "unit", 20, row.after)
			}
			if row.beside != alone {
				ran(&next, "approval", 30, "skipped")
			}

			rig := newWakeRig(t)
			rig.apply("standing", standing)
			outboxRan(t, rig.pool)
			queued := roleMessageCount(t, rig.pool)

			rig.apply("next", next)
			if pr := probePullRequest(t, rig.pool); pr.Generation != 2 {
				t.Fatalf("the pull request keeps generation %d, want 2: the settlement is recorded", pr.Generation)
			}
			if told := roleMessageCount(t, rig.pool) - queued; (told > 0) != row.told {
				t.Fatalf("the settlement queued %d role messages, want a role told %t", told, row.told)
			}
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("the settlement left supervise start rows %+v, want none", starts)
			}
		})
	}
}
