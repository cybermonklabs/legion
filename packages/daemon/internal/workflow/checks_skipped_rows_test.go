package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEachChangeOfACheckBesideSkippedRunsTellsAndWakesAsR6Says(t *testing.T) {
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
		before      string
		change      string
		after       string
		beside      string
		told, woken bool
	}{
		{"success", sameRun, "success", alone, false, true},
		{"success", newerRun, "success", alone, false, true},
		{"success", newerRun, "failure", alone, true, true},
		{"failure", sameRun, "failure", alone, false, true},
		{"failure", newerRun, "failure", alone, false, true},
		{"failure", newerRun, "cancelled", alone, true, true},
		{"cancelled", sameRun, "cancelled", alone, false, true},
		{"cancelled", newerRun, "cancelled", alone, false, true},
		{"cancelled", newerRun, "skipped", alone, false, true},
		{"skipped", sameRun, "skipped", alone, false, true},
		{"skipped", newerRun, "skipped", alone, false, false},
		{"skipped", newerRun, "success", alone, true, true},
		{"", newRun, "success", alone, true, true},
		{"", newRun, "failure", alone, true, true},
		{"", newRun, "cancelled", alone, true, true},
		{"", newRun, "skipped", alone, false, false},

		{"success", sameRun, "success", besideNew, false, false},
		{"success", newerRun, "success", besideNew, false, false},
		{"success", newerRun, "failure", besideNew, true, true},
		{"failure", sameRun, "failure", besideNew, false, false},
		{"failure", newerRun, "failure", besideNew, true, true},
		{"failure", newerRun, "cancelled", besideNew, true, true},
		{"cancelled", sameRun, "cancelled", besideNew, false, false},
		{"cancelled", newerRun, "cancelled", besideNew, true, true},
		{"cancelled", newerRun, "skipped", besideNew, true, true},
		{"skipped", sameRun, "skipped", besideNew, false, false},
		{"skipped", newerRun, "skipped", besideNew, false, false},
		{"skipped", newerRun, "success", besideNew, true, true},
		{"", newRun, "success", besideNew, true, true},
		{"", newRun, "failure", besideNew, true, true},
		{"", newRun, "cancelled", besideNew, true, true},
		{"", newRun, "skipped", besideNew, false, false},

		{"success", sameRun, "success", besideNewer, false, false},
		{"success", newerRun, "success", besideNewer, false, false},
		{"success", newerRun, "failure", besideNewer, true, true},
		{"failure", sameRun, "failure", besideNewer, false, false},
		{"failure", newerRun, "failure", besideNewer, false, true},
		{"failure", newerRun, "cancelled", besideNewer, true, true},
		{"cancelled", sameRun, "cancelled", besideNewer, false, false},
		{"cancelled", newerRun, "cancelled", besideNewer, false, true},
		{"cancelled", newerRun, "skipped", besideNewer, false, true},
		{"skipped", sameRun, "skipped", besideNewer, false, false},
		{"skipped", newerRun, "skipped", besideNewer, false, false},
		{"skipped", newerRun, "success", besideNewer, true, true},
		{"", newRun, "success", besideNewer, true, true},
		{"", newRun, "failure", besideNewer, true, true},
		{"", newRun, "cancelled", besideNewer, true, true},
		{"", newRun, "skipped", besideNewer, false, false},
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
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")
			outboxRan(t, rig.pool)
			seedRelease(t, rig.pool, "implementer", wakeAt.Add(time.Minute))
			claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
			queued := roleMessageCount(t, rig.pool)

			rig.apply("next", next)
			if pr := probePullRequest(t, rig.pool); pr.Generation != 2 {
				t.Fatalf("the pull request keeps generation %d, want 2: the settlement is recorded", pr.Generation)
			}
			if told := roleMessageCount(t, rig.pool) - queued; (told > 0) != row.told {
				t.Fatalf("the settlement queued %d role messages, want a role told %t", told, row.told)
			}
			starts, resumes := wakeStarts(t, rig.pool), wakeResumes(t, rig.pool)
			if !row.woken {
				if len(starts) != 0 || len(resumes) != 1 {
					t.Fatalf("the settlement left supervise start rows %+v and pod resumes %v, want none and the first wake's alone", starts, resumes)
				}
				return
			}
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || !strings.Contains(starts[0].Task, "head1") {
				t.Fatalf("the settlement left supervise start rows %+v, want one of the implementer naming head1", starts)
			}
			if len(resumes) != 2 || resumes[1] != [2]string{string(claim.RoleImplementer), pods.WakeChecks} {
				t.Fatalf("the settlement left pod resumes %v, want the first wake's and a %s wake of the implementer", resumes, pods.WakeChecks)
			}
		})
	}
}
