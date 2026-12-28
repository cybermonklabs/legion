package workflow

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestEachChangeOfACheckBesideSkippedRunsTellsAsR6Says(t *testing.T) {
	t.Parallel()
	const (
		sameRun  = "the same run"
		newerRun = "a newer run"
		newRun   = "a run new to the head"
	)
	const (
		alone       = "with no skipped run beside"
		besideNew   = "beside a skipped name new to the head"
		besideNewer = "beside a newer run of a told skipped name"
	)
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
		before string
		change string
		after  string
		beside string
		told   bool
	}{
		{"success", sameRun, "success", alone, false},
		{"success", newerRun, "success", alone, false},
		{"success", newerRun, "failure", alone, true},
		{"failure", sameRun, "failure", alone, false},
		{"failure", newerRun, "failure", alone, false},
		{"failure", newerRun, "cancelled", alone, true},
		{"cancelled", sameRun, "cancelled", alone, false},
		{"cancelled", newerRun, "cancelled", alone, false},
		{"cancelled", newerRun, "skipped", alone, false},
		{"skipped", sameRun, "skipped", alone, false},
		{"skipped", newerRun, "skipped", alone, false},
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

		{"success", sameRun, "success", besideNewer, false},
		{"success", newerRun, "success", besideNewer, false},
		{"success", newerRun, "failure", besideNewer, true},
		{"failure", sameRun, "failure", besideNewer, false},
		{"failure", newerRun, "failure", besideNewer, false},
		{"failure", newerRun, "cancelled", besideNewer, true},
		{"cancelled", sameRun, "cancelled", besideNewer, false},
		{"cancelled", newerRun, "cancelled", besideNewer, false},
		{"cancelled", newerRun, "skipped", besideNewer, false},
		{"skipped", sameRun, "skipped", besideNewer, false},
		{"skipped", newerRun, "skipped", besideNewer, false},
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
