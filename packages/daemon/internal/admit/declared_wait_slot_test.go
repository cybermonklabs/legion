package admit

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const ciWait = "CI on head-42"

func TestADeclaredWaitGivesTheSlotBackAndItsReturnNeedsNoSpareSlot(t *testing.T) {
	t.Parallel()
	const (
		filler = "LEGION-50"
		waiter = "LEGION-51"
		root   = "LEGION-60"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedStarted(t, pool, filler, phase.Implementing, nil)
	seedMirror(t, pool, filler, "in_progress")
	seedStarted(t, pool, waiter, phase.Implementing, nil)
	seedMirror(t, pool, waiter, "in_progress")
	pwPullRequest(t, pool, waiter, record.PullRequestOpen)
	implementer := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateIdle, "")
	session := pnSession(t, pool, implementer)
	seedWaiting(t, pool, root, "B")
	seedMirror(t, pool, root, "todo")

	tick(t, pool, admission, "before-the-wait")
	assertRowHolders(t, pool, filler, waiter)

	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, waiter, 1, implementer)
		if err != nil || !found || run.Mark != record.RunOpen {
			t.Fatalf("the run %s works = %+v (found %t, %v), want its open implementing run", implementer, run, found, err)
		}
	})
	pwApplied(t, pool, admission, "api", "wait-declared:ci", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: "ci-wait", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})

	assertRowHolders(t, pool, filler, root)
	if released := issue(t, pool, waiter); released.ReleasedForWaitAt == nil {
		t.Fatalf("%s holds no row and carries no release mark, want the mark of the row its declared wait gave back", waiter)
	}
	state := pnState(t, pool, admission)
	if by, listed := pnBlocked(state, waiter); listed {
		t.Fatalf("admission.blocked names %s blocked by %v, want no row: a declared wait is no issue", waiter, by)
	}
	entry := spEntry(spLine(t, pool), waiter)
	if entry == nil || entry.Kind != record.LineWaitingOnIssue || entry.WaitingOn != ciWait || len(entry.Waits) != 0 {
		t.Fatalf("the line holds %s as %+v, want a member that gave its slot back for its worker's declared wait %q and no issue", waiter, entry, ciWait)
	}
	pwApplied(t, pool, admission, "github", "settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head-42",
		Generation: 1, Snapshot: "settled-head-42", CheckRuns: []record.AttemptRun{{Name: "unit", ID: 70}}, Failing: []string{"unit"},
		Cancelled: []string{}})

	told := slices.ContainsFunc(pwPayloads[record.RoleMessage](t, pool, waiter), func(message record.RoleMessage) bool {
		return message.Role == string(implementer) && strings.Contains(message.Body, "unit")
	})
	if !told {
		t.Fatalf("the role messages of %s = %+v, want the settlement told to %s", waiter, pwPayloads[record.RoleMessage](t, pool, waiter), implementer)
	}
	assertRowHolders(t, pool, filler, root)

	pwApplied(t, pool, admission, "api", "wait-news:ci", intake.WaitNews{Issue: waiter, Claim: implementer, Session: session, ID: "ci-wait"})

	assertRowHolders(t, pool, filler, root, waiter)
	if back := issue(t, pool, waiter); back.ReleasedForWaitAt != nil || back.Phase != phase.Implementing {
		t.Fatalf("%s after its wait ended = phase %s, release mark %v; want implementing with the mark gone", waiter, back.Phase, back.ReleasedForWaitAt)
	}
}

func TestAPartialDeclaredWaitDoesNotBypassTheCapAfterABlockerEnds(t *testing.T) {
	t.Parallel()
	const (
		waiter  = "LEGION-51"
		filler  = "LEGION-60"
		blocker = "LEGION-90"
	)
	for _, tc := range []struct {
		name        string
		declaration time.Duration
	}{
		{name: "standing-only"},
		{name: "declared-before-release", declaration: time.Minute},
		{name: "declared-after-release", declaration: 3 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			now := fixedNow
			clock := func() time.Time { return now }
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Clock: clock}, nil, workflowtest.Core)
			admission := New(records, engine, 1, testProject, nil)
			admission.now = clock
			seedStarted(t, pool, waiter, phase.Implementing, nil)
			first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			active := record.PlanTask{State: record.TaskRunning, Place: first}
			seedTwoTasks(t, pool, waiter, waiter, 1, active, active)
			taskA, taskB := agentToken(t, waiter, "implementer"), agentToken(t, waiter, "implementer-2")
			inTx(t, pool, func(tx pgx.Tx) {
				startStepRun(t, tx, records, waiter, 1, "a", first, taskA, record.RunEntry{Entry: 1}, fixedNow)
				startStepRun(t, tx, records, waiter, 1, "b", first, taskB, record.RunEntry{Entry: 1}, fixedNow)
			})
			putWorkerClaimAs(t, pool, "legion", waiter, waiter, taskA, claim.RoleImplementer, 1, supervise.StateIdle, "")
			putWorkerClaimAs(t, pool, "legion", waiter, waiter, taskB, claim.RoleImplementer, 1, supervise.StateWorking, "")
			seedMirror(t, pool, waiter, "in_progress")
			seedMirror(t, pool, blocker, "in_progress")
			seedWaiting(t, pool, filler, "B")
			seedMirror(t, pool, filler, "todo")
			tick(t, pool, admission, "before-the-link-wait")
			assertRowHolders(t, pool, waiter)
			if got := issue(t, pool, waiter).Running; !slices.ContainsFunc(got, func(step record.RunningStep) bool { return step.Task == "b" && !step.Held }) {
				t.Fatalf("%s has no active step for task b: %+v", waiter, got)
			}

			const release = 2 * time.Minute
			if tc.declaration != 0 && tc.declaration < release {
				now = fixedNow.Add(tc.declaration)
				declareSlotTestWait(t, pool, admission, waiter, "a", now)
				assertRowHolders(t, pool, waiter)
			}

			now = fixedNow.Add(release)
			dispatchEvent(t, pool, admission, "wait-for-blocker", waiter, "in_progress", blocker)
			assertRowHolders(t, pool, filler)
			if released := issue(t, pool, waiter).ReleasedForWaitAt; released == nil || !released.Equal(now) {
				t.Fatalf("%s release time after waiting for %s = %v, want %s", waiter, blocker, released, now)
			}

			if tc.declaration > release {
				now = fixedNow.Add(tc.declaration)
				declareSlotTestWait(t, pool, admission, waiter, "a", now)
			}
			now = fixedNow.Add(4 * time.Minute)
			declareSlotTestWait(t, pool, admission, waiter, "b", now)
			assertRowHolders(t, pool, filler)

			if tc.declaration != 0 {
				now = fixedNow.Add(5 * time.Minute)
				result := pwApply(t, pool, admission, "api", "wait-news:a", intake.WaitNews{
					Issue: waiter, Claim: taskA, Session: pnSession(t, pool, taskA), ID: "wait-a",
				})
				if result.Refusal != nil || !result.WaitEnded {
					t.Fatalf("news did not end task a's wait: %+v", result)
				}
				assertRowHolders(t, pool, filler)
			}

			inTx(t, pool, func(tx pgx.Tx) {
				run, found, err := records.RunOfClaimWait(t.Context(), tx, waiter, taskB, "wait-b")
				if err != nil || !found || run.Wait == nil || run.Wait.EndedAt != nil {
					t.Fatalf("task b's wait is not standing before blocker clearance: %+v (found %t, error %v)", run, found, err)
				}
			})
			now = fixedNow.Add(6 * time.Minute)
			dispatchEvent(t, pool, admission, "blocker-done", blocker, "done")
			assertRowHolders(t, pool, filler)
			assertWaitsOnce(t, pool, waiter)

			now = fixedNow.Add(7 * time.Minute)
			dispatchEvent(t, pool, admission, "filler-done", filler, "done")
			assertRowHolders(t, pool, waiter)
		})
	}
}

func TestADeclaredWaitReturnsTheSlotWhenTheOtherTaskHasNoRetry(t *testing.T) {
	t.Parallel()
	const waiter, filler = "LEGION-51", "LEGION-60"
	for _, tc := range []struct {
		name       string
		lossLimit  int
		wantStarts int
		wantStops  int
		wantHolder string
		ruleResume bool
	}{
		{name: "exhausted", lossLimit: 1, wantStops: 1, wantHolder: filler},
		{name: "exhausted-with-rule-resume", lossLimit: 1, wantStops: 1, wantHolder: filler, ruleResume: true},
		{name: "queued-retry", lossLimit: 2, wantStarts: 1, wantHolder: waiter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			now := fixedNow
			clock := func() time.Time { return now }
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: clock, LaunchFailureLimit: tc.lossLimit}, nil, workflowtest.Core)
			admission := New(records, engine, 1, testProject, nil)
			admission.now = clock
			seedStarted(t, pool, waiter, phase.Implementing, nil)
			first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			active := record.PlanTask{State: record.TaskRunning, Place: first}
			seedTwoTasks(t, pool, waiter, waiter, 1, active, active)
			const role = claim.RoleImplementer
			taskA, taskB := agentToken(t, waiter, "implementer"), agentToken(t, waiter, "implementer-2")
			inTx(t, pool, func(tx pgx.Tx) {
				startStepRun(t, tx, records, waiter, 1, "a", first, taskA, record.RunEntry{Entry: 1}, now)
				startStepRun(t, tx, records, waiter, 1, "b", first, taskB, record.RunEntry{Entry: 1}, now)
			})
			putWorkerClaimAs(t, pool, "legion", waiter, waiter, taskA, role, 1, supervise.StateIdle, "")
			putWorkerClaimAs(t, pool, "legion", waiter, waiter, taskB, role, 1, supervise.StateFailed, "")
			seedMirror(t, pool, waiter, "in_progress")
			seedWaiting(t, pool, filler, "B")
			seedMirror(t, pool, filler, "todo")
			assertRowHolders(t, pool, waiter)

			now = fixedNow.Add(time.Minute)
			applyUnsettled(t, pool, "supervise", "worker-b-lost", intake.ClaimFailed{
				Issue: waiter, Role: role, Claim: taskB, Reason: "the launch budget ran out", StartRow: 19,
			}, engine)
			if got := gateNotices(t, pool, waiter, "worker-restarts-stopped"); len(got) != tc.wantStops {
				t.Fatalf("restart-stop notices after task b's worker loss = %+v, want %d", got, tc.wantStops)
			}

			before := issue(t, pool, waiter)
			if !slices.ContainsFunc(before.Running, func(step record.RunningStep) bool { return step.Task == "b" && !step.Held }) {
				t.Fatalf("task b has no open plan step after its worker loss: %+v", before.Running)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				run, found, err := records.RunOfClaim(ctx, tx, waiter, 1, taskB)
				if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Task().String() != "b" || run.Entry.Entry != 1 {
					t.Fatalf("task b's run after its worker loss = %+v (found %t, error %v), want its original open entry", run, found, err)
				}
				worker, err := records.RoleRun(ctx, tx, taskB, before, role)
				if err != nil || worker.Claim == nil || worker.Claim.State != supervise.StateFailed {
					t.Fatalf("task b's mapped claim after loss = %+v (error %v), want the failed claim", worker.Claim, err)
				}
				var starts []record.QueuedSupervise
				for _, queued := range worker.Queued {
					if queued.Request.Op == "start" {
						starts = append(starts, queued)
					}
				}
				if len(starts) != tc.wantStarts {
					t.Fatalf("queued starts for task b's failed claim = %+v, want %d", starts, tc.wantStarts)
				}
				if tc.wantStarts == 1 {
					start := starts[0]
					due, err := records.DueRows(ctx, tx, testProject, waiter, []record.OutboxKind{record.OutboxKindSupervise}, now)
					if err != nil || start.Request.PlanTask != "b" || start.Request.Entry != 1 ||
						!slices.ContainsFunc(due, func(row record.OutboxRow) bool { return row.ID == start.ID }) {
						t.Fatalf("queued retry = %+v, due rows = %+v (error %v), want a claimable retry of task b's open entry", start, due, err)
					}
				}
				if tc.ruleResume {
					request := record.SuperviseRequest{Op: "start", Tree: before.Tree, Role: role, Claim: taskB,
						Phase: phase.Implementing, Generation: before.Generation, PlanTask: "b", Entry: run.Entry.Entry,
						Task: "Resume the open entry", NeedsSlot: true, RuleResume: true}
					row, err := record.NewOutboxRow(waiter, request, now)
					if err != nil {
						t.Fatalf("construct rule resume: %v", err)
					}
					if err := records.EnqueueStart(ctx, tx, row); err != nil {
						t.Fatalf("queue rule resume: %v", err)
					}
					rows, err := records.RoleRun(ctx, tx, taskB, before, role)
					if err != nil || !slices.ContainsFunc(rows.Queued, func(q record.QueuedSupervise) bool { return q.Request.RuleResume }) {
						t.Fatalf("task b has no rule resume to discard: %+v, %v", rows.Queued, err)
					}
				}
			})

			now = fixedNow.Add(2 * time.Minute)
			declareSlotTestWait(t, pool, admission, waiter, "a", now)
			tick(t, pool, admission, "after-task-a-waits")
			assertRowHolders(t, pool, tc.wantHolder)
		})
	}
}

func declareSlotTestWait(t *testing.T, pool *pgxpool.Pool, admission *Admission, key, task string, at time.Time) {
	t.Helper()
	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		run, found, err = record.NewStore().LatestRun(t.Context(), tx, key, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1})
		if err != nil || !found || run.Mark != record.RunOpen {
			t.Fatalf("task %s has no open run: %+v (found %t, error %v)", task, run, found, err)
		}
	})
	result := pwApply(t, pool, admission, "api", "wait-declared:"+task, intake.WaitDeclared{
		Run: run.Ref, Claim: run.Claim, Session: pnSession(t, pool, run.Claim), ID: "wait-" + task, WaitingOn: ciWait,
		At: at, WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry,
	})
	if result.Refusal != nil || result.Wait == nil || result.Wait.Wait == nil || result.Wait.Wait.EndedAt != nil {
		t.Fatalf("task %s's declaration did not leave its wait standing: %+v", task, result)
	}
}
