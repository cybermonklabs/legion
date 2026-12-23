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

func wakeRecordAt(t *testing.T, rig wakeRig, head string) {
	t.Helper()
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, Failing: []string{}})
}

func noWake(t *testing.T, rig wakeRig, what string) {
	t.Helper()
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("after %s the supervise start rows = %+v, want none", what, starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
		t.Fatalf("after %s the pod resumes = %v, want none", what, resumes)
	}
}

func TestWakeOnSettlementOfAnOldHeadWakesNobody(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	for _, tc := range []struct {
		name    string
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

func TestWakeOnSettlementOfAnEarlyHeadWakesNobody(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	const priorHead = "head-prior"
	for _, tc := range []struct {
		name    string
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

func TestASettlementThatOnlyAddsSkippedChecksWakesNobody(t *testing.T) {
	t.Parallel()
	titled := func(id int64) []record.AttemptRun {
		return []record.AttemptRun{{Name: "build", ID: 1}, wordedRun("pr-title", id, "success")}
	}
	rig := newWakeRig(t)
	head := settlement("head1")
	head.CheckRuns = titled(2)
	rig.apply("head", head)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")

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
