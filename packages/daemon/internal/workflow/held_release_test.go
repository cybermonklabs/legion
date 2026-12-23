package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// INFRA-6532. This file is the same on cybermonklabs/legion#10082 (0d2156a2) and on main
// (6ad3bb3e). Its one helper that differs, heldReleaseDuePoints, lives in
// held_release_points_test.go: on #10082 it runs each workflow core point of the issue that is due,
// as the outbox's core-point lane does; main has no workflow core and no points, so there it runs
// nothing.
//
// The case (INFRA-6532's held-release trace): on an attesting plan, task a, `implementer:x`, waits
// for agent x on a held start, opened while h's step held x. h's step then leaves x with no fact of
// the issue (seeded, as TestAHeldStartIsReleasedOnlyByTheCoresSettle seeds it on #10082), so no step
// holds x. Task n, a tester's, stands at its one step waiting for attestation, with its tester's
// pass written on its row (seeded too: no fact the test drives puts it there). The next settle
// passes n (#10082: the core settle's settleAttestations, moveOn; main: the engine's
// settleAttestations, transition), and that pass starts each ready task (#10082: runReady,
// StartReady, inside the core settle's apply; main: startReady). One fact of the
// issue that writes its record and nothing else (DeleteHandover) runs that settle. Then the test
// runs every core point due within 4000 s after the fact (over the work, controller and outage
// points of each obligation open then), and nothing else.
//
// Task u, `implementer:x`, is what the pass starts. It holds the issue's own branch: every task
// waits when the fixture gives the branches, so the first given, u's, is the issue's
// (AssignTaskBranch), and n, a and h then start by hand (heldReleaseStart).
//   - With no needs, its first step waits for no join (joinsNeeds): the trace's case. u stands at
//     its first step running with no wait while the settle hands on x, then its start finds a an
//     earlier waiter on x and waits behind it.
//   - Needing n, its first step waits for the join of its needs (joinsNeeds), so u holds no agent
//     while the settle hands on x. After the settle the join's end, which the outbox's task_branch
//     row brings, starts u.
//
// In each, a must have started by the end: its step waits for nothing and a start of it is queued.
// Task z, needing the four and never started, is the plan's one task that no task needs, as intake
// requires (record.HoldPlanSinks).
func TestAHeldStartWhoseAgentAReadyTaskHeldIsStartedWhenTheAgentIsFree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// uNeeds is what u needs: none puts its first step past every join.
		uNeeds []string
		// pointSpent has a's start work point fire while h still holds x, before the fact (a held
		// longer ago than the start bound); otherwise the point is still due at the fact.
		pointSpent bool
		// joinEnds ends u's join after the settle, as the outbox's task_branch row would.
		joinEnds bool
	}{
		{name: "u starts with no join in the settle, a's work point spent", pointSpent: true},
		{name: "u waits for its join, a's work point spent", uNeeds: []string{"n"}, pointSpent: true, joinEnds: true},
		{name: "control: u starts with no join in the settle, a's work point still due"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "u", steps: []string{"implementer:x"}, agents: []claim.Agent{"x"}, needs: tc.uNeeds, state: record.TaskWaiting},
				planTask{id: "a", steps: []string{"implementer:x"}, agents: []claim.Agent{"x"}, state: record.TaskWaiting},
				planTask{id: "h", steps: []string{"implementer:x"}, agents: []claim.Agent{"x"}, state: record.TaskWaiting},
				planTask{id: "n", steps: []string{"tester"}, agents: []claim.Agent{"test-n"}, state: record.TaskWaiting},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"u", "a", "h", "n"},
					state: record.TaskWaiting})
			key := f.issue.Key
			if len(tc.uNeeds) == 0 {
				// U took the issue branch before it went back to waiting, so its next
				// start needs no join. The other case leaves its branch unassigned.
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), f.engine.store
					id := storedTaskID(t, tx, records, key, f.issue.Generation, "u")
					attempt, err := records.StartTask(ctx, tx, id, stepPlace(1), stepClock)
					if err != nil {
						return err
					}
					if attempt != 0 {
						return fmt.Errorf("u's first start waits for join attempt %d, want the issue branch with no join", attempt)
					}
					return records.MoveTask(ctx, tx, id, record.TaskPlace{}, record.TaskWaiting)
				})
			}
			logged := &bytes.Buffer{}
			f.engine.log = slog.New(slog.NewTextHandler(logged, nil))
			tick := stepClock
			f.engine.cfg.Clock = func() time.Time {
				tick = tick.Add(time.Second)
				return tick
			}

			heldReleaseStart(t, f, "n", claim.RoleTester)
			heldReleaseStart(t, f, "h", claim.RoleImplementer)
			heldReleaseStart(t, f, "a", claim.RoleImplementer)
			heldAt := tick
			tasks := tasksOf(t, f.pool, f.engine, key)
			t.Logf("after the starts of n, h and a: %s", heldReleaseRows(t, f, tasks))
			t.Logf("the starts' log:\n%s", logged.String())
			logged.Reset()
			assertWaits(t, tasks, "n", stepPlace(1), record.StepWaitNone)
			assertWaits(t, tasks, "h", stepPlace(1), record.StepWaitNone)
			assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
			if branch := tasks["u"].BranchOf(key); branch != claim.IssueBranch(key) {
				t.Fatalf("the scenario is not built: u holds %s, want the issue's own branch %s", branch, claim.IssueBranch(key))
			}
			t.Logf("a holds its start for x at %s; its open obligations: %s", heldAt.Format(time.RFC3339), heldReleaseObligations(t, f.pool, key, "a"))

			if tc.pointSpent {
				tick = tick.Add(901 * time.Second)
				t.Logf("points run %s after a's hold, h holding x: %v", tick.Sub(heldAt), heldReleaseDuePoints(t, f.pool, f.engine, key))
				assertWaits(t, tasksOf(t, f.pool, f.engine, key), "a", stepPlace(1), record.StepWaitAgent)
			}

			// h's step leaves x with no fact of the issue, and n's tester's pass stands on its row
			// while n waits for attestation.
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				stored, err := records.Plan(ctx, tx, key, f.issue.Generation)
				if err != nil {
					return err
				}
				h, _ := stored.TaskOf("h")
				if err := records.MoveTask(ctx, tx, h.ID, stepPlace(1), record.TaskDone); err != nil {
					return err
				}
				phases, err := records.Phases(ctx, tx, key)
				if err != nil {
					return err
				}
				row := record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "n", StepPlace: 1}
				if at := slices.IndexFunc(phases, func(p record.PhaseRow) bool {
					return p.Role == claim.RoleTester && p.StepTask == "n" && p.StepPlace == 1
				}); at >= 0 {
					row = phases[at]
				}
				row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = "head-n", "test-n-n", 1
				row.Verdict, row.Summary, row.CompletedAt = "pass", "tested", tick
				if err := records.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, f.issue.Generation, "n", "head-n"); err != nil {
					return err
				}
				since := tick
				return records.SetStepWait(ctx, tx, key, f.issue.Generation, "n", record.StepWaitAttestation, &since)
			})
			tasks = tasksOf(t, f.pool, f.engine, key)
			assertTask(t, tasks, "h", record.TaskDone, stepPlace(1))
			assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
			assertWaits(t, tasks, "n", stepPlace(1), record.StepWaitAttestation)
			assertTask(t, tasks, "u", record.TaskWaiting, record.TaskPlace{})
			t.Logf("before the fact: %s", heldReleaseRows(t, f, tasks))
			logged.Reset()

			// The one fact: it writes the issue's record and nothing else, and its settle passes n.
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.store.DeleteHandover(ctx, tx, key)
			})

			tasks = tasksOf(t, f.pool, f.engine, key)
			if n := tasks["n"]; n.State != record.TaskPassed && n.State != record.TaskDone {
				t.Fatalf("the scenario is not built: the fact's settle left n %s at %+v waiting for %q, want n passed: %s", n.State, n.Place, n.StepWait,
					heldReleaseRows(t, f, tasks))
			}
			if u := tasks["u"]; u.State != record.TaskRunning || u.Place != stepPlace(1) || len(tc.uNeeds) == 0 && u.StepWait == record.StepWaitJoin {
				t.Fatalf("the scenario is not built: the fact's settle left u %s at %+v waiting for %q, want it at its first step, past every join where it needs nothing: %s",
					u.State, u.Place, u.StepWait, heldReleaseRows(t, f, tasks))
			}
			t.Logf("after the fact's settle: %s", heldReleaseRows(t, f, tasks))
			t.Logf("the fact's log:\n%s", logged.String())
			logged.Reset()

			if tc.joinEnds {
				joinsEnd(t, f.pool, f.engine, key)
				t.Logf("after u's join ended: %s", heldReleaseRows(t, f, tasksOf(t, f.pool, f.engine, key)))
				t.Logf("the join's log:\n%s", logged.String())
				logged.Reset()
			}

			// Every point the workflow core scheduled for this issue due within 4000 s after the
			// fact: on #10082 a's work point when it is still due (900 s), its controller point
			// (1880 s) and outage point (3760 s), and u's points; on main none.
			tick = tick.Add(4000 * time.Second)
			t.Logf("points run %s after the fact (%s after a's hold): %v", 4000*time.Second, tick.Sub(heldAt), heldReleaseDuePoints(t, f.pool, f.engine, key))
			tasks = tasksOf(t, f.pool, f.engine, key)
			t.Logf("after the points: %s", heldReleaseRows(t, f, tasks))
			t.Logf("the points' log:\n%s", logged.String())

			a := tasks["a"]
			started := startsOfTask(t, f.pool, key, claim.RoleImplementer, "a")
			if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.StepWait != record.StepWaitNone || len(started) == 0 {
				t.Fatalf("a is %s at %+v waiting for %q with %d starts queued, want a started for x, which no step holds: %s", a.State, a.Place, a.StepWait,
					len(started), heldReleaseRows(t, f, tasks))
			}
			if u := tasks["u"]; u.StepWait != record.StepWaitAgent {
				t.Fatalf("u waits for %q, want it waiting for x behind a: %s", u.StepWait, heldReleaseRows(t, f, tasks))
			}
		})
	}
}

// heldReleaseStart has task of the fixture's issue come to its first step, running, in a fact whose
// start of that step, as role, reads its agent as busy or free as the engine's start does
// (coreWait's act, which exists on #10082 alone), with the issue written where its tasks then put
// it (putScope), as a move writes it: #10082's busy read takes the running steps at the issue's
// copy of its phase (record.RunningSteps), which stands at no step while every task waits.
func heldReleaseStart(t *testing.T, f *attestationFixture, task string, role claim.Role) {
	t.Helper()
	factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := f.engine.store.Issue(ctx, tx, f.issue.Key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store holds no %s", f.issue.Key)
		}
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		row, ok := stored.TaskOf(task)
		if !ok {
			return fmt.Errorf("the plan of %s holds no task %s", issue.Key, task)
		}
		attempt, err := f.engine.store.StartTask(ctx, tx, row.ID, stepPlace(1), f.engine.now())
		if err != nil {
			return err
		}
		if attempt > 0 {
			if err := recordtest.PutTasks(ctx, tx, f.engine.store, f.engine.now(), []record.PlanTask{{
				Issue: issue.Key, Generation: issue.Generation, Task: task, State: record.TaskRunning,
				Place: stepPlace(1), JoinedHead: "head-" + task,
			}}); err != nil {
				return err
			}
		}
		s, err := f.engine.scopeOf(ctx, tx, *issue, task)
		if err != nil {
			return err
		}
		if _, err := f.engine.putScope(ctx, tx, &s); err != nil {
			return err
		}
		return f.engine.start(ctx, tx, s, role, record.WaitedStart{}, taskPull{})
	})
}

// heldReleaseRows says where each task of tasks stands and how many starts of the implementer the
// outbox holds of a, u and h.
func heldReleaseRows(t *testing.T, f *attestationFixture, tasks map[string]record.PlanTask) string {
	t.Helper()
	var rows []string
	for _, id := range []string{"a", "u", "h", "n"} {
		task := tasks[id]
		rows = append(rows, fmt.Sprintf("%s %s at %s %d waiting for %q", id, task.State, task.Place.Kind, task.Place.Position, task.StepWait))
	}
	return fmt.Sprintf("%s; implementer starts queued: a %d, u %d, h %d", strings.Join(rows, "; "), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")),
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "u")), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "h")))
}
