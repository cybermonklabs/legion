package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// wakeRecordAt records the wake rig's pull request at head, as newWakeRig records it at head1:
// open, with no settlement and no head run.
func wakeRecordAt(t *testing.T, rig wakeRig, head string) {
	t.Helper()
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, Failing: []string{}})
}

// noWake fails the test unless the outbox holds no start row and LEGION-208 no resume, after what.
func noWake(t *testing.T, rig wakeRig, what string) {
	t.Helper()
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("after %s the supervise start rows = %+v, want none", what, starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
		t.Fatalf("after %s the pod resumes = %v, want none", what, resumes)
	}
}

// A settlement wakes a released worker only where it is the settlement checks applies for the
// record's head (dispatch://INFRA-4135 R4), on the wake rig (LEGION-208 implementing, its pull
// request #42 at head1, its implementer released), in each way the record comes to stand at head1:
// as the rig records it, from head0 by its push and its synchronize, and from head0 by a
// synchronize whose push has not arrived, which opens a head run and already makes head1 the
// record's head, so a settlement of head1 stands on arrival:
//
//   - a settlement of head0, an old head, queues no start row and records no resume;
//   - a settlement of head1 then wakes the implementer once;
//   - with the pod back and released again after that wake (its start run, a new release, the
//     claim released once more), the same settlement delivered again wakes nobody, since it
//     applies nothing;
//   - and a settlement of head1 at a later generation then wakes the implementer a second time,
//     so the release did let a wake through and the redelivery was turned away by the rule alone.
//
// Negative control: at ac57d598 the wake reads no head, so the settlement of head0 wakes the
// implementer with a task naming head0 the head, and the redelivery after the second release
// wakes it a second time.
func TestWakeOnSettlementOfAnOldHeadWakesNobody(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	for _, tc := range []struct {
		name string
		// from is the head the record is put at before the facts of before, "" for the rig's own
		// head1.
		from    string
		before  []intake.Fact
		runOpen bool
	}{
		{name: "head1 as the rig records it"},
		{name: "head1 reached from head0 by its push and its synchronize", from: "head0",
			before: []intake.Fact{sentPush("head0", "head1", dev), namedSync("head0", "head1", dev, wakeAt.Add(-time.Hour))}},
		{name: "head1 reached from head0 by a synchronize whose push has not arrived", from: "head0", runOpen: true,
			before: []intake.Fact{namedSync("head0", "head1", dev, wakeAt.Add(-time.Hour))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			if tc.from != "" {
				wakeRecordAt(t, rig, tc.from)
			}
			for i, fact := range tc.before {
				rig.apply(fmt.Sprintf("before-%d", i), fact)
			}
			if pr := probePullRequest(t, rig.pool); pr.HeadSHA != "head1" || (pr.Run != nil) != tc.runOpen {
				t.Fatalf("before the settlements the pull request is at %s with a head run open %t, want head1 and %t", pr.HeadSHA, pr.Run != nil, tc.runOpen)
			}
			noWake(t, rig, "the facts before the settlements")

			rig.apply("old-head", settlement("head0", "build"))
			noWake(t, rig, "a settlement of head0, which the record at head1 does not hold")

			rig.apply("head", settlement("head1", "build"))
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1", "build")

			// The pod comes back and is released again. The first wake's start is what brings it
			// back, and the outbox deletes that start once it has run it (outboxRan), so the pod is
			// back only after its start ran. The test runs it here because a wake of a role whose
			// start is still queued takes nothing (wakeReleased, Pods.StartQueued), a gate this
			// pull request added, which main's wake did not read. Left queued, that start would
			// turn the later settlement away, and it would turn the redelivery away whatever the
			// rule says. ran is that start, which the assertions below count with the ones the
			// outbox still holds. Then a release that suspends the implementer, recorded after
			// the wake's resume, which the next wake's take closes as the resume of a pod gone
			// away (wakeReleased), and the claim released once more.
			ran := wakeStarts(t, rig.pool)
			outboxRan(t, rig.pool)
			seedRelease(t, rig.pool, "implementer", wakeAt.Add(time.Minute))
			claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
			rig.apply("head-again", settlement("head1", "build"))
			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("supervise start rows after the settlement of head1 delivered again = %+v, want none: a redelivery applies nothing", starts)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 1 || resumes[0] != [2]string{string(claim.RoleImplementer), pods.WakeChecks} {
				t.Fatalf("pod resumes after the settlement of head1 delivered again = %v, want the first wake's alone", resumes)
			}

			rig.apply("head-later", laterSettlement("head1", 2))
			if starts := append(ran, wakeStarts(t, rig.pool)...); len(starts) != 2 || starts[1].Role != claim.RoleImplementer || !strings.Contains(starts[1].Task, "head1") {
				t.Fatalf("supervise start rows after a later settlement of head1 = %+v, want the first wake's and a second of the implementer naming head1", starts)
			}
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 2 || resumes[1] != [2]string{string(claim.RoleImplementer), pods.WakeChecks} {
				t.Fatalf("pod resumes after a later settlement of head1 = %v, want the first wake's and a second %s wake of the implementer", resumes, pods.WakeChecks)
			}
		})
	}
}

// A settlement of a head the record has not reached yet, one that arrives before that head's
// synchronize, stands for no head the record holds, so it wakes nobody (dispatch://INFRA-4135 R4),
// on the wake rig with the implementer released and the record at head0, in each way it stands
// there: with no head run open, and reached by a synchronize whose push has not arrived, so a head
// run is open. The settlement of head1 queues no start row, records no resume and tells no role,
// and checks' drop line names it as a settlement that stands for no head the record holds, with
// the recorded head head0 and whether a head run is open (R6). Applying it once its head arrives
// is dispatch://INFRA-4665's R3, not this rule's.
//
// The control is a settlement of head0, the head the record holds, which then wakes the
// implementer once.
//
// Negative control: at ac57d598 the wake reads no head, so the settlement of head1 wakes the
// implementer, and checks writes no drop line.
func TestWakeOnSettlementOfAnEarlyHeadWakesNobody(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	// priorHead is the head the record held before head0's synchronize arrived.
	const priorHead = "head-prior"
	for _, tc := range []struct {
		name string
		// from is the head the record is put at before the facts of before.
		from    string
		before  []intake.Fact
		runOpen bool
	}{
		{name: "the record at head0 with no head run open", from: "head0"},
		{name: "the record at head0 reached by a synchronize whose push has not arrived", from: priorHead, runOpen: true,
			before: []intake.Fact{namedSync(priorHead, "head0", dev, wakeAt.Add(-time.Hour))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			wakeRecordAt(t, rig, tc.from)
			for i, fact := range tc.before {
				rig.apply(fmt.Sprintf("before-%d", i), fact)
			}
			if pr := probePullRequest(t, rig.pool); pr.HeadSHA != "head0" || (pr.Run != nil) != tc.runOpen {
				t.Fatalf("before the settlement the pull request is at %s with a head run open %t, want head0 and %t", pr.HeadSHA, pr.Run != nil, tc.runOpen)
			}
			noWake(t, rig, "the facts before the settlement")
			if lines := droppedSettlementLines(rig.logged.String()); len(lines) != 0 {
				t.Fatalf("the facts before the settlement logged %q, want no drop", lines)
			}
			told := roleMessageCount(t, rig.pool)

			rig.apply("early-head", settlement("head1", "build"))

			noWake(t, rig, "a settlement of head1, whose synchronize has not arrived")
			if got := roleMessageCount(t, rig.pool); got != told {
				t.Fatalf("the settlement of head1 queued %d role messages, want none", got-told)
			}
			lines := droppedSettlementLines(rig.logged.String())
			if len(lines) != 1 {
				t.Fatalf("logged %d drop lines %q, want one", len(lines), lines)
			}
			if !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[0], `msg="`+standsForNoHeadLine+`"`) {
				t.Fatalf("the drop line is %q, want %q at INFO", lines[0], standsForNoHeadLine)
			}
			for _, name := range []string{" number=42", " head=head1", " generation=1", " snapshot=head1-snapshot", " recorded_head=head0",
				fmt.Sprintf(" head_run_open=%t", tc.runOpen), " issue=LEGION-208"} {
				if !strings.Contains(lines[0], name) {
					t.Fatalf("the drop line %q does not name %q", lines[0], name)
				}
			}

			rig.apply("head", settlement("head0", "build"))
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head0", "build")
		})
	}
}

// Every review starts a Large PR lanes run whose three jobs skip on all but a trusted approval of a
// large pull request: at a head's first review each is a check name new to the head, and at each
// later review, and each reply to a review thread, a newer run of the same name. Every title or
// body edit runs pr-title again and skips the Large PR label job: at the first edit of a labelled
// pull request, a newer pr-title run that stays success beside the label job's skipped run, a
// name new to the head. A settlement whose only change is such skipped runs, beside newer runs of
// checks that keep the word success, wakes nobody, as it tells nobody (dispatch://INFRA-6293 R6),
// on the wake rig (LEGION-208 implementing, its pull request #42 at head1, its implementer
// released):
//
//   - a settlement of head1 that names build and a pr-title run concluded success wakes the
//     implementer once;
//   - with the pod back and released again after that wake, (a) a later settlement of head1 that
//     adds only approval and the hold's and lead's runs under their name texts (lanesSkipped),
//     each skipped, queues no start row, records no resume and queues no role message;
//   - (g) nor does a settlement after it that names the same three under newer run ids;
//   - (h) nor does one after that which adds the label job's skipped run under its name text
//     (laneLabel), a name new to the head, beside a newer pr-title run that stays success;
//   - a settlement of head1 after those in which build failed wakes the implementer a second
//     time, with a task naming head1 and build, so the release did let a wake through and the
//     skipped runs were turned away by the rule alone;
//   - with the pod back and released again after that wake, (i) a settlement whose only change
//     is a newer pr-title run that stays success, with no skipped run among its changes, wakes
//     the implementer a third time, with a task naming head1 and build, and queues no role
//     message, its line being the one told already;
//   - and with the pod back and released again after that wake, (j) a settlement in which build,
//     told failed, has a newer run that failed again, beside newer runs of the four checks told
//     skipped, as `gh run rerun --failed` leaves where the re-run fails again and the jobs that
//     depend on it skip again under new run ids, wakes the implementer a fourth time, with a task
//     naming head1 and build, and queues no role message, its line being the one told already.
//
// Negative control: without the rule in wakeOnSettlement, the settlement of (a) wakes the
// implementer a second time; with the rule weighing new names alone, the settlement of (g) does;
// with a rule that turns away a settlement with any changed run of a check not named skipped, the
// settlement of (h) does; with a rule that also turns away a settlement whose only change is
// newer runs that keep their word, the settlement of (i) wakes nobody; and with a rule that takes
// a newer run of a told check as no change whatever its word, the settlement of (j) wakes nobody.
func TestASettlementThatOnlyAddsSkippedChecksWakesNobody(t *testing.T) {
	t.Parallel()
	// titled is build's run and a pr-title run of id concluded success, as each title or body edit
	// runs it again: a newer run that keeps its word.
	titled := func(id int64) []record.AttemptRun {
		return []record.AttemptRun{{Name: "build", ID: 1}, wordedRun("pr-title", id, "success")}
	}
	rig := newWakeRig(t)
	head := settlement("head1")
	head.CheckRuns = titled(2)
	rig.apply("head", head)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")

	// The pod comes back and is released again, as in TestWakeOnSettlementOfAnOldHeadWakesNobody,
	// which says why: the wake's start runs, a release suspends the implementer after the wake's
	// resume, and the claim is released once more. ran is that start.
	ran := wakeStarts(t, rig.pool)
	outboxRan(t, rig.pool)
	seedRelease(t, rig.pool, "implementer", wakeAt.Add(time.Minute))
	claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
	told := roleMessageCount(t, rig.pool)

	for _, step := range []struct {
		name       string
		generation int64
		runs       []record.AttemptRun
	}{
		{"(a) a settlement that adds the three skipped runs", 2, append(titled(2), lanesSkipped(3)...)},
		{"(g) a settlement that names the same three under newer run ids", 3, append(titled(2), lanesSkipped(6)...)},
		{"(h) a settlement that adds the label job's skipped run beside a newer pr-title run that stays success", 4,
			append(append(titled(9), lanesSkipped(6)...), skippedRun(laneLabel, 10))},
	} {
		lanes := laterSettlement("head1", step.generation)
		lanes.CheckRuns = step.runs
		rig.apply(fmt.Sprintf("lanes-%d", step.generation), lanes)
		if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
			t.Fatalf("supervise start rows after %s = %+v, want none", step.name, starts)
		}
		if resumes := wakeResumes(t, rig.pool); len(resumes) != 1 {
			t.Fatalf("pod resumes after %s = %v, want the first wake's alone", step.name, resumes)
		}
		if got := roleMessageCount(t, rig.pool); got != told {
			t.Fatalf("%s queued %d role messages, want none", step.name, got-told)
		}
		if pr := probePullRequest(t, rig.pool); pr.Generation != step.generation {
			t.Fatalf("after %s the pull request keeps generation %d, want %d: the settlement is recorded", step.name, pr.Generation, step.generation)
		}
	}

	// edited is the runs (h) left, with build's of id build and pr-title's of id title.
	edited := func(build, title int64) []record.AttemptRun {
		return append([]record.AttemptRun{{Name: "build", ID: build}, wordedRun("pr-title", title, "success"), skippedRun(laneLabel, 10)},
			lanesSkipped(6)...)
	}
	failed := laterSettlement("head1", 5, "build")
	failed.CheckRuns = edited(11, 9)
	rig.apply("failed", failed)
	if starts := append(ran, wakeStarts(t, rig.pool)...); len(starts) != 2 || starts[1].Role != claim.RoleImplementer ||
		!strings.Contains(starts[1].Task, "head1") || !strings.Contains(starts[1].Task, "build") {
		t.Fatalf("supervise start rows after build failed = %+v, want the first wake's and a second of the implementer naming head1 and build", starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 2 || resumes[1] != [2]string{string(claim.RoleImplementer), pods.WakeChecks} {
		t.Fatalf("pod resumes after build failed = %v, want the first wake's and a second %s wake of the implementer", resumes, pods.WakeChecks)
	}

	// The pod comes back and is released again after the second wake, as after the first, so (i)
	// meets a released implementer. ran is the two wakes' starts.
	ran = append(ran, wakeStarts(t, rig.pool)...)
	outboxRan(t, rig.pool)
	seedRelease(t, rig.pool, "implementer", wakeAt.Add(2*time.Minute))
	claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
	told = roleMessageCount(t, rig.pool)

	retitled := laterSettlement("head1", 6, "build")
	retitled.CheckRuns = edited(11, 12)
	rig.apply("retitled", retitled)
	if starts := append(ran, wakeStarts(t, rig.pool)...); len(starts) != 3 || starts[2].Role != claim.RoleImplementer ||
		!strings.Contains(starts[2].Task, "head1") || !strings.Contains(starts[2].Task, "build") {
		t.Fatalf("supervise start rows after (i) a newer pr-title run alone = %+v, want the two wakes' and a third of the implementer naming head1 and build", starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 3 || resumes[2] != [2]string{string(claim.RoleImplementer), pods.WakeChecks} {
		t.Fatalf("pod resumes after (i) a newer pr-title run alone = %v, want the two wakes' and a third %s wake of the implementer", resumes, pods.WakeChecks)
	}
	if got := roleMessageCount(t, rig.pool); got != told {
		t.Fatalf("(i) a newer pr-title run alone queued %d role messages, want none", got-told)
	}

	// The pod comes back and is released again after the third wake, as after the first, so (j)
	// meets a released implementer. ran is the three wakes' starts.
	ran = append(ran, wakeStarts(t, rig.pool)...)
	outboxRan(t, rig.pool)
	seedRelease(t, rig.pool, "implementer", wakeAt.Add(3*time.Minute))
	claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
	told = roleMessageCount(t, rig.pool)

	rerun := laterSettlement("head1", 7, "build")
	rerun.CheckRuns = append([]record.AttemptRun{{Name: "build", ID: 13}, wordedRun("pr-title", 12, "success"), skippedRun(laneLabel, 17)},
		lanesSkipped(14)...)
	rig.apply("rerun", rerun)
	if starts := append(ran, wakeStarts(t, rig.pool)...); len(starts) != 4 || starts[3].Role != claim.RoleImplementer ||
		!strings.Contains(starts[3].Task, "head1") || !strings.Contains(starts[3].Task, "build") {
		t.Fatalf("supervise start rows after (j) build failed again beside newer skipped runs = %+v, want the three wakes' and a fourth of the implementer naming head1 and build", starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 4 || resumes[3] != [2]string{string(claim.RoleImplementer), pods.WakeChecks} {
		t.Fatalf("pod resumes after (j) build failed again beside newer skipped runs = %v, want the three wakes' and a fourth %s wake of the implementer", resumes, pods.WakeChecks)
	}
	if got := roleMessageCount(t, rig.pool); got != told {
		t.Fatalf("(j) build failed again beside newer skipped runs queued %d role messages, want none: its line is the one told already", got-told)
	}
}
