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
	"github.com/sjawhar/legion/daemon/internal/store"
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
		name         string
		declaration  time.Duration
		blockerFirst bool
	}{
		{name: "standing-only"},
		{name: "declared-before-release", declaration: time.Minute},
		{name: "declared-after-release", declaration: 3 * time.Minute},
		{name: "blocker-clears-before-news", declaration: time.Minute, blockerFirst: true},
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

			endAWait := func() {
				t.Helper()
				result := pwApply(t, pool, admission, "api", "wait-news:a", intake.WaitNews{
					Issue: waiter, Claim: taskA, Session: pnSession(t, pool, taskA), ID: "wait-a",
				})
				if result.Refusal != nil || !result.WaitEnded {
					t.Fatalf("news did not end task a's wait: %+v", result)
				}
			}
			if tc.declaration != 0 && !tc.blockerFirst {
				now = fixedNow.Add(5 * time.Minute)
				endAWait()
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
			if tc.blockerFirst {
				now = fixedNow.Add(6*time.Minute + 30*time.Second)
				result := pwApply(t, pool, admission, "api", "wait-news:b", intake.WaitNews{
					Issue: waiter, Claim: taskB, Session: pnSession(t, pool, taskB), ID: "wait-b",
				})
				if result.Refusal != nil || !result.WaitEnded {
					t.Fatalf("news did not end task b's wait: %+v", result)
				}
				assertRowHolders(t, pool, filler)
				now = fixedNow.Add(7 * time.Minute)
				applyOwnersCall(t, pool, admission, "stop-task-b", intake.TaskStopped{
					Issue: waiter, Task: "b", By: architectClaim(t, waiter), Generation: 1,
				})
				assertRowHolders(t, pool, filler)
				entry := spEntry(spLine(t, pool), waiter)
				if entry == nil || entry.WaitingOn != ciWait || len(entry.Waits) != 0 {
					t.Fatalf("the issue after task b stops waits as %+v, want only the declared wait", entry)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					runs, err := records.WaitingRuns(t.Context(), tx, testProject)
					if err != nil || len(runs) != 1 || runs[0].Claim != taskA || runs[0].Wait == nil || runs[0].Wait.ID != "wait-a" {
						t.Fatalf("standing waits after task b stops = %+v (error %v), want task a's original wait only", runs, err)
					}
				})

				now = fixedNow.Add(8 * time.Minute)
				endAWait()
				assertRowHolders(t, pool, filler)
				assertWaitsOnce(t, pool, waiter)
			}

			now = fixedNow.Add(9 * time.Minute)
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

func TestADeclaredWaitReturnsTheSlotWhenTheOtherTaskIsSuspendedWithPendingWork(t *testing.T) {
	t.Parallel()
	for _, by := range []supervise.SuspendSource{supervise.SuspendedByOperator, supervise.SuspendedByController} {
		t.Run(string(by), func(t *testing.T) {
			t.Parallel()
			const waiter, filler = "LEGION-51", "LEGION-60"
			const role, generation, entry = claim.RoleImplementer, 1, 1
			ctx := t.Context()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			records := record.NewStore()
			seedStarted(t, pool, waiter, phase.Implementing, nil)
			first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			active := record.PlanTask{State: record.TaskRunning, Place: first}
			seedTwoTasks(t, pool, waiter, waiter, generation, active, active)
			taskA, taskB := agentToken(t, waiter, "implementer"), agentToken(t, waiter, "implementer-2")
			var runB record.Run
			inTx(t, pool, func(tx pgx.Tx) {
				startStepRun(t, tx, records, waiter, generation, "a", first, taskA, record.RunEntry{Entry: entry}, fixedNow)
				startStepRun(t, tx, records, waiter, generation, "b", first, taskB, record.RunEntry{Entry: entry}, fixedNow)
				var found bool
				var err error
				runB, found, err = records.RunOfClaim(ctx, tx, waiter, generation, taskB)
				if err != nil || !found || runB.Mark != record.RunOpen || runB.Ref.Task().String() != "b" {
					t.Fatalf("task b's run = %+v (found %t, error %v), want its open run", runB, found, err)
				}
			})
			putWorkerClaimAs(t, pool, "legion", waiter, waiter, taskA, role, generation, supervise.StateIdle, "")
			claims, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer claims.Close()
			held := supervise.Claim{Token: taskB, Project: "legion", Tree: waiter, Issue: waiter, Role: role,
				Generation: generation, ServingGeneration: generation, TreeEpoch: 1, Session: "ses_worker_b",
				State: supervise.StateSuspended, SuspendedBy: by}
			pending := supervise.Delivery{ID: "outbox:11", Task: "Build the gadget.", Role: role, Phase: phase.Implementing,
				Generation: generation, Entry: entry, PlanTask: "b", Branch: runB.Branch, QueuedAt: fixedNow}
			if err := claims.PutClaimAndDelivery(ctx, held, pending); err != nil {
				t.Fatalf("store task b's held claim and delivery: %v", err)
			}
			seedMirror(t, pool, waiter, "in_progress")
			seedWaiting(t, pool, filler, "B")
			seedMirror(t, pool, filler, "todo")
			assertRowHolders(t, pool, waiter)

			before := issue(t, pool, waiter)
			if !slices.ContainsFunc(before.Running, func(step record.RunningStep) bool { return step.Task == "b" && !step.Held }) {
				t.Fatalf("task b has no open plan step: %+v", before.Running)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				worker, err := records.RoleRun(ctx, tx, taskB, before, role)
				if err != nil || worker.Claim == nil || worker.Claim.State != supervise.StateSuspended || worker.Claim.SuspendedBy != by {
					t.Fatalf("task b's mapped claim = %+v (error %v), want a claim suspended by %s", worker.Claim, err, by)
				}
				saved := worker.Claim.Pending
				if saved == nil || !saved.ConfirmedAt.IsZero() || !worker.Claim.PendingHasText || saved.ID != pending.ID ||
					saved.Generation != pending.Generation || saved.Role != pending.Role || saved.Phase != pending.Phase ||
					saved.Entry != pending.Entry || saved.PlanTask != pending.PlanTask || saved.Branch != pending.Branch {
					t.Fatalf("task b's pending delivery = %+v, want its unconfirmed delivery for the open run", saved)
				}
			})

			declareSlotTestWait(t, pool, admission, waiter, "a", fixedNow)
			tick(t, pool, admission, "after-task-a-waits")
			assertRowHolders(t, pool, filler)
		})
	}
}

func TestADeclaredWaitReturnsTheSlotWhenTheTaskOwnerIsSuspended(t *testing.T) {
	t.Parallel()
	for _, by := range []supervise.SuspendSource{supervise.SuspendedByOperator, supervise.SuspendedByController} {
		t.Run(string(by), func(t *testing.T) {
			t.Parallel()
			const waiter, filler = "LEGION-51", "LEGION-60"
			const generation = 1
			ctx := t.Context()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			records := record.NewStore()
			owner, worker, ownerRun := seedOwnerAcceptanceSlotTest(t, pool, waiter, generation)
			claims, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the claim store: %v", err)
			}
			defer claims.Close()
			architect := supervise.Claim{Token: owner, Project: "legion", Tree: waiter, Issue: waiter, Role: claim.RoleArchitect,
				Generation: generation, ServingGeneration: generation, TreeEpoch: 1, Session: "ses_owner", State: supervise.StateWorking}
			ownerStep := supervise.OwnerStepRun(ownerRun.Notice())
			delivery := supervise.Delivery{ID: "outbox:11", Task: "Accept task b.", Phase: phase.Accepting,
				Generation: generation, OwnerStep: &ownerStep, QueuedAt: fixedNow, ConfirmedAt: fixedNow}
			if err := claims.PutClaimAndDelivery(ctx, architect, delivery); err != nil {
				t.Fatalf("store the working owner and the acceptance delivery it took: %v", err)
			}
			if known, err := claims.PutClaimStep(ctx, owner, supervise.StepRecord{At: fixedNow, TurnStartedAt: fixedNow}); err != nil || !known {
				t.Fatalf("record the owner's turn (claim found %t): %v", known, err)
			}
			seedMirror(t, pool, waiter, "in_progress")
			seedWaiting(t, pool, filler, "B")
			seedMirror(t, pool, filler, "todo")
			assertRowHolders(t, pool, waiter)

			assertFixture := func(state supervise.ClaimState, source supervise.SuspendSource, confirmedAt time.Time) {
				t.Helper()
				assertWaitingWorkerBesideOwnerAcceptance(t, pool, waiter, worker, owner, ownerRun)
				inTx(t, pool, func(tx pgx.Tx) {
					held, err := records.RoleClaims(ctx, tx, []claim.Token{owner})
					got := held[owner]
					if err != nil || got == nil || got.State != state || got.SuspendedBy != source || !got.Step.TurnStartedAt.Equal(fixedNow) {
						t.Fatalf("stored owner claim = %+v (error %v), want %s by %q after starting its turn at %s", got, err, state, source, fixedNow)
					}
					pending := got.Pending
					if pending == nil || pending.OwnerStep == nil || *pending.OwnerStep != ownerStep || !pending.ConfirmedAt.Equal(confirmedAt) {
						t.Fatalf("owner delivery while %s = %+v, want task b's acceptance with confirmation time %s", state, pending, confirmedAt)
					}
				})
			}

			declareSlotTestWait(t, pool, admission, waiter, "a", fixedNow)
			tick(t, pool, admission, "owner-still-working")
			assertFixture(supervise.StateWorking, "", fixedNow)
			assertRowHolders(t, pool, waiter)

			architect.State, architect.SuspendedBy = supervise.StateSuspended, by
			delivery.ConfirmedAt = time.Time{}
			if err := claims.PutClaimAndDelivery(ctx, architect, delivery); err != nil {
				t.Fatalf("store the owner suspended by %s and its retained acceptance delivery: %v", by, err)
			}
			tick(t, pool, admission, "owner-suspended")
			assertFixture(supervise.StateSuspended, by, time.Time{})
			assertRowHolders(t, pool, filler)
		})
	}
}

func TestADeclaredWaitReturnsTheSlotWhenTheTaskOwnerHasNoRetry(t *testing.T) {
	t.Parallel()
	const waiter, filler = "LEGION-51", "LEGION-60"
	const generation, currentOwnerEntry = 1, 2
	for _, tc := range []struct {
		name       string
		queueStart bool
		ruleResume bool
		entry      int64
		wantHolder string
	}{
		{name: "no-retry", wantHolder: filler},
		{name: "queued-retry", queueStart: true, wantHolder: waiter},
		{name: "rule-resume", queueStart: true, ruleResume: true, wantHolder: filler},
		{name: "older-owner-entry", queueStart: true, entry: 1, wantHolder: filler},
		{name: "current-owner-entry", queueStart: true, entry: 2, wantHolder: waiter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			records := record.NewStore()
			owner, worker, ownerRun := seedOwnerAcceptanceSlotTest(t, pool, waiter, generation)
			claims, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the claim store: %v", err)
			}
			defer claims.Close()
			if err := claims.PutClaim(ctx, supervise.Claim{Token: owner, Project: "legion", Tree: waiter, Issue: waiter,
				Role: claim.RoleArchitect, Generation: generation, ServingGeneration: generation, TreeEpoch: 1,
				Session: "ses_owner", State: supervise.StateFailed}); err != nil {
				t.Fatalf("store the failed owner: %v", err)
			}
			seedMirror(t, pool, waiter, "in_progress")
			seedWaiting(t, pool, filler, "B")
			seedMirror(t, pool, filler, "todo")
			assertRowHolders(t, pool, waiter)

			failed := pwApply(t, pool, admission, "supervise", "task-owner-failed", intake.ClaimFailed{
				Issue: waiter, Role: claim.RoleArchitect, Claim: owner, Reason: "the owner's process ended during acceptance",
			})
			if failed.Refusal != nil {
				t.Fatalf("record the owner's failure: %+v", failed.Refusal)
			}
			if notices := gateNotices(t, pool, waiter, "worker-died"); len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
				t.Fatalf("owner failure notices = %+v, want one for the architect", notices)
			}

			var wantStarts []int64
			if tc.queueStart {
				if tc.entry > 0 {
					putArchitectRow(t, pool, waiter, currentOwnerEntry, fixedNow)
				}
				member := issue(t, pool, waiter)
				inTx(t, pool, func(tx pgx.Tx) {
					start := record.SuperviseRequest{Op: "start", Tree: member.Tree, Role: claim.RoleArchitect,
						Generation: member.GenerationOf("start", claim.RoleArchitect), Readmission: member.Readmitted(), RuleResume: tc.ruleResume}
					if tc.entry > 0 {
						step := ownerRun.Notice()
						start.Phase, start.PlanTask, start.Entry = phase.Accepting, "b", tc.entry
						start.Task, start.OwnerStep = "Accept task b.", &step
					}
					row, err := workflow.StartRow(ctx, tx, records, waiter, start, fixedNow)
					if err != nil {
						t.Fatalf("build the current architect start: %v", err)
					}
					id, err := records.EnqueueID(ctx, tx, row)
					if err != nil {
						t.Fatalf("queue the current architect start: %v", err)
					}
					wantStarts = []int64{id}
				})
			}

			declareSlotTestWait(t, pool, admission, waiter, "a", fixedNow)
			tick(t, pool, admission, "after-task-owner-failed")
			member := assertWaitingWorkerBesideOwnerAcceptance(t, pool, waiter, worker, owner, ownerRun)
			inTx(t, pool, func(tx pgx.Tx) {
				held, err := records.RoleRun(ctx, tx, owner, member, claim.RoleArchitect)
				if err != nil || held.Claim == nil || held.Claim.State != supervise.StateFailed || held.Claim.Pending != nil {
					t.Fatalf("stored owner claim after failure = %+v (error %v), want a failed claim without a pending delivery", held.Claim, err)
				}
				var queuedStarts []int64
				for _, queued := range held.Queued {
					if queued.Request.Op == "start" {
						queuedStarts = append(queuedStarts, queued.ID)
					}
				}
				if !slices.Equal(queuedStarts, wantStarts) {
					t.Fatalf("starts for the failed owner in RoleRun = %v, want %v", queuedStarts, wantStarts)
				}
				var outboxStarts, ruleResumes int
				if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where payload->>'ruleResume' = 'true')
					from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'`,
					waiter).Scan(&outboxStarts, &ruleResumes); err != nil {
					t.Fatalf("count every architect start and rule resume for %s in the outbox: %v", waiter, err)
				}
				wantRuleResumes := 0
				if tc.ruleResume {
					wantRuleResumes = 1
				}
				if outboxStarts != len(wantStarts) || ruleResumes != wantRuleResumes {
					t.Fatalf("architect starts for %s in the outbox = %d, with %d rule resumes, want %d starts and %d rule resumes",
						waiter, outboxStarts, ruleResumes, len(wantStarts), wantRuleResumes)
				}
				if tc.entry > 0 {
					phases, err := records.Phases(ctx, tx, waiter)
					current := record.ArchitectRow(phases)
					if err != nil || current.Claim != owner || current.Entry != currentOwnerEntry {
						t.Fatalf("stored architect entry = %+v (error %v), want owner %s at entry %d", current, err, owner, currentOwnerEntry)
					}
				}
				rows, err := records.DueRows(ctx, tx, testProject, waiter, []record.OutboxKind{record.OutboxKindSupervise}, fixedNow)
				if err != nil {
					t.Fatalf("list due supervision rows for %s: %v", waiter, err)
				}
				var dueStarts []int64
				for _, row := range rows {
					payload, err := record.DecodeOutboxPayload(row)
					if err != nil {
						t.Fatalf("decode due supervision row %d: %v", row.ID, err)
					}
					if start, ok := payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Role == claim.RoleArchitect {
						dueStarts = append(dueStarts, row.ID)
						if tc.entry > 0 {
							target, err := start.ClaimOf("legion", row.Issue)
							if err != nil || target != owner || start.Tree != waiter || start.Generation != member.GenerationOf("start", claim.RoleArchitect) ||
								start.Phase != phase.Accepting || start.PlanTask != "b" || start.Entry != tc.entry ||
								start.OwnerStep == nil || *start.OwnerStep != ownerRun.Notice() {
								t.Fatalf("due architect start %d = %+v (claim %s, error %v), want task b's open acceptance at entry %d", row.ID, start, target, err, tc.entry)
							}
							stands, err := records.StepStands(ctx, tx, waiter, start.Generation, target, start.Phase, start.PlanTask)
							if err != nil || !stands {
								t.Fatalf("task b's owner acceptance stands for queued start %d = %t (error %v), want it still open", row.ID, stands, err)
							}
						}
					}
				}
				if !slices.Equal(dueStarts, wantStarts) {
					t.Fatalf("due starts for the failed owner = %v, want %v", dueStarts, wantStarts)
				}
			})
			assertRowHolders(t, pool, tc.wantHolder)
		})
	}
}

func seedOwnerAcceptanceSlotTest(t *testing.T, pool *pgxpool.Pool, waiter string, generation uint64) (claim.Token, claim.Token, record.StepRef) {
	t.Helper()
	ctx := t.Context()
	records := record.NewStore()
	seedStarted(t, pool, waiter, phase.Implementing, nil)
	owner, err := record.OwnerClaim(issue(t, pool, waiter))
	if err != nil {
		t.Fatalf("resolve the claim of %s's owner: %v", waiter, err)
	}
	worker := agentToken(t, waiter, "implementer")
	first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	acceptance := record.TaskPlace{Kind: record.PlaceStep, Position: 3}
	version, tasks, steps := ownersPlanRows(t, waiter, waiter, generation, record.PlanTask{State: record.TaskRunning, Place: first})
	tasks = append(tasks, record.PlanTask{Issue: waiter, Generation: generation, Task: "b", PlanVersion: version.Version,
		BlockText: "Build the gadget.", State: record.TaskRunning, Place: acceptance})
	for _, step := range steps[:2] {
		step.Task = "b"
		steps = append(steps, step)
	}
	steps = append(steps, record.PlanStep{Issue: waiter, Generation: generation, Task: "b", Position: 3,
		Role: "acceptance", AgentKey: "owner", Type: "review"})
	var ownerRun record.StepRef
	inTx(t, pool, func(tx pgx.Tx) {
		if err := replaceSeededPlan(ctx, tx, records, waiter, version, tasks, steps, phase.Implementing); err != nil {
			t.Fatalf("seed task a at implementation and task b at owner acceptance: %v", err)
		}
		startStepRun(t, tx, records, waiter, generation, "a", first, worker, record.RunEntry{Entry: 1}, fixedNow)
		startStepRun(t, tx, records, waiter, generation, "b", acceptance, owner, record.RunEntry{}, fixedNow)
		run, found, err := records.LatestRun(ctx, tx, waiter, acceptance.StepPlace("b"))
		if err != nil || !found || run.Mark != record.RunOpen || run.Claim != owner || run.Role != claim.RoleArchitect {
			t.Fatalf("task b's acceptance run = %+v (found %t, error %v), want the open run of %s", run, found, err, owner)
		}
		ownerRun = run.Ref
	})
	putWorkerClaimAs(t, pool, "legion", waiter, waiter, worker, claim.RoleImplementer, generation, supervise.StateWorking, "")
	return owner, worker, ownerRun
}

func assertWaitingWorkerBesideOwnerAcceptance(t *testing.T, pool *pgxpool.Pool, waiter string, worker, owner claim.Token, ownerRun record.StepRef) record.Issue {
	t.Helper()
	member := issue(t, pool, waiter)
	implementing, accepting := member.RunningAt(phase.Implementing), member.RunningAt(phase.Accepting)
	if member.Phase != phase.Implementing ||
		len(implementing) != 1 || implementing[0].Task != "a" || implementing[0].Held || implementing[0].Role != claim.RoleImplementer ||
		len(accepting) != 1 || accepting[0].Task != "b" || accepting[0].Held || accepting[0].Role != claim.RoleArchitect {
		t.Fatalf("%s projects %s with running steps %+v, want a at implementation and b at owner acceptance", waiter, member.Phase, member.Running)
	}
	ctx, records := t.Context(), record.NewStore()
	inTx(t, pool, func(tx pgx.Tx) {
		run, found, err := records.Run(ctx, tx, ownerRun)
		if err != nil || !found || run.Mark != record.RunOpen || run.Claim != owner {
			t.Fatalf("task b's acceptance run = %+v (found %t, error %v), want its original open run", run, found, err)
		}
		wait, found, err := records.RunOfClaimWait(ctx, tx, waiter, worker, "wait-a")
		if err != nil || !found || wait.Mark != record.RunOpen || wait.Wait == nil || wait.Wait.EndedAt != nil {
			t.Fatalf("task a's wait = %+v (found %t, error %v), want its original standing wait", wait, found, err)
		}
	})
	return member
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
