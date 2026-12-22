package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C tests A and waits for A at no step yet, as a task whose needs are not done waits (TaskWaiting).
// A's implementer completes and A passes, so C's needs are done, and the issue settles. C's first
// start is a start: C stands at its first step, waiting for the join of its needs, with no pass
// counted, not moved back, and its start does not carry a rejoin's reason ("read the corrected
// joined inputs"). Main's engine and the workflow core start it this way: each takes every waiting
// task whose needs are done (the core's readyTasks, NeedsDone), and the settle's rejoin takes only a
// passed attester or one running with no wait. Here the core selects C in the step of A's pass
// (selectAfter), and its carrier writes C's start (corerun/workflowcore's Core.startReady, through
// Engine.WriteReadyStart).
//
// The fault it catches is the workflow core's settle rejoining an attester before its first step
// (core/workflow/attest.go:967-971): the core reads a waiting task as running at place 0 with no
// wait, so its first rejoin clause takes it and rejoinAttester counts a return and asks the join
// with the rejoin's reason, before the core's ready selection can start it. Its control is that
// clause taking only a task at a step (t.At != 0), under which the ready selection starts C as main
// does.
func TestAnAttestersFirstStartIsAStartNotARejoin(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskWaiting})
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin || c.Counts.Pass != 0 ||
		c.WaitedStart.StartMovedBack || strings.Contains(c.WaitedStart.StartReason, "corrected joined inputs") {
		t.Fatalf("C after A passed = %+v; want it at its first step waiting for its join, no pass counted, not moved back, "+
			"and no rejoin's reason", c)
	}
	for _, start := range startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c") {
		if strings.Contains(start.Task, "corrected joined inputs") {
			t.Fatalf("C's first start is a rejoin's: %+v", start)
		}
	}
}

// Two testers of the same kind wait at no act on m, which merges by itself: t names m as its
// attestation target (attests) and n only needs it. M's implementer completes and m passes its last
// step, toward its merge's gate, with its own pull request open, so its work is not on main. The
// loader reads t's named target from its plan row (Task.AttestationTargets from
// record.PlanTask.Attests), so the core's ready selection starts t, which attests m once m passed
// its last step (needLets), at its first step waiting for its join; and leaves n, which names no
// target, waiting at no act for m's own work on main (needOnMain), with no start of n's tester.
//
// The faults it catches: a loader that names no target, under which t waits too and m's gate
// waits for an attester that never starts; and a loader that reads a task's needs as its targets,
// under which n starts on work that is not on main (the unnamed wait the attests rule forbids).
func TestANamedAttesterStartsAtItsSelfMergingNeedsPassAndANeedsOnlyTesterWaitsForMain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "m", merges: true, steps: []string{"implementer"}, agents: []claim.Agent{"impl-m"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "n", steps: []string{"tester"}, agents: []claim.Agent{"test-n"}, needs: []string{"m"}, state: record.TaskWaiting},
		planTask{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"m"}, attests: []string{"m"}, state: record.TaskWaiting})
	mustTake(t, "M's implementation", f.complete("m", claim.RoleImplementer, "impl-m", "", "m-report"))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if m := tasks["m"]; m.State != record.TaskRunning && m.State != record.TaskPassed {
		t.Fatalf("premise: M after its implementation = %+v, want it past its last step toward its merge's gate, not merged", m)
	}
	if pr := f.pulls["m"]; pr.State != record.PullRequestOpen {
		t.Fatalf("premise: M's own pull request = %+v, want it open, so its work is not on main", pr)
	}
	if named := tasks["t"]; named.State != record.TaskRunning || named.Place != stepPlace(1) || named.StepWait != record.StepWaitJoin {
		t.Errorf("T, which names M as its target, after M passed = %+v; want it started at its first step, waiting for its join", named)
	}
	if needsOnly := tasks["n"]; needsOnly.State != record.TaskWaiting || needsOnly.Place.Started() {
		t.Errorf("N, which only needs M, after M passed = %+v; want it waiting at no act for M's work on main", needsOnly)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "n"); len(starts) != 0 {
		t.Errorf("N's tester has the starts %+v, want none while M's work is not on main", starts)
	}
}
