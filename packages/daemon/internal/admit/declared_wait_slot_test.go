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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

func TestAnEndedDeclaredWaitReturnsBeforeAnUnstartedRootWhenItsOwnHoldCatchesUp(t *testing.T) {
	t.Parallel()
	const (
		waiter   = "LEGION-51"
		starting = "LEGION-60"
		waitID   = "ci-wait"
	)
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedStarted(t, pool, waiter, phase.Implementing, func(issue *record.Issue) { issue.LastDispatchSeq = 1 })
	seedMirror(t, pool, waiter, "in_progress")
	pwPullRequest(t, pool, waiter, record.PullRequestOpen)
	implementer := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateIdle, "")
	session := pnSession(t, pool, implementer)
	tick(t, pool, admission, "before-wait")
	assertRowHolders(t, pool, waiter)

	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(t.Context(), tx, waiter, 1, implementer)
		if err != nil || !found {
			t.Fatalf("read the open run of %s: found %t, error %v", waiter, found, err)
		}
	})
	pwApplied(t, pool, admission, "api", "declare-wait", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: waitID, WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
	assertRowHolders(t, pool)
	if got := issue(t, pool, waiter); got.ReleasedForWaitAt == nil {
		t.Fatal("the waiter did not record that it gave back its slot")
	}

	seedWaiting(t, pool, starting, "A")
	seedMirror(t, pool, starting, "todo")
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: waiter, ResolvedRepo: "acme/widgets", Title: waiter, Status: "in_progress", Rank: "B", HandedOver: handed, LastSeq: 2},
		{Key: starting, ResolvedRepo: "acme/widgets", Title: starting, Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 100, 10, false)
	if !admission.HoldsIssue(waiter) || !admission.HoldsIssue(starting) {
		t.Fatal("reconcile must hold both roots behind their unapplied issue events")
	}

	pwApplied(t, pool, admission, "api", "news-ends-wait", intake.WaitNews{Issue: waiter, Claim: implementer, Session: session, ID: waitID})
	inTx(t, pool, func(tx pgx.Tx) {
		got, found, err := record.NewStore().RunOfClaim(t.Context(), tx, waiter, 1, implementer)
		if err != nil || !found || got.Wait == nil || got.Wait.EndedAt == nil {
			t.Fatalf("run of %s after the wait ended = %+v, found %t, error %v", waiter, got, found, err)
		}
	})
	assertRowHolders(t, pool)
	pwApplied(t, pool, admission, "dispatch", "starting-at-2", intake.DispatchIssue{
		Key: starting, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", Title: starting, HandedOver: true,
	})
	pwApplied(t, pool, admission, "dispatch", "waiter-at-2", intake.DispatchIssue{
		Key: waiter, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Rank: "B", Title: waiter, HandedOver: true,
	})
	assertRowHolders(t, pool)
	proof := caughtUpProof(t, pool, admission)
	if proof.Keys[waiter].AppliedSeq != 2 || proof.Keys[starting].AppliedSeq != 2 {
		t.Fatalf("hold proof = %+v, want both roots caught up to 2", proof)
	}
	pwApplied(t, pool, admission, "dispatch", "release-below-target", intake.DispatchConsumerPosition{AckFloorStream: 50, HoldProof: &proof})

	assertRowHolders(t, pool, waiter)
	if got := issue(t, pool, waiter); got.ReleasedForWaitAt != nil || got.Generation != 1 || got.Phase != phase.Implementing {
		t.Fatalf("returned issue = %+v, want generation 1 implementing with no wait release mark", got)
	}
	if got := issue(t, pool, starting); got.Status != "todo" || admission.HoldsIssue(starting) {
		t.Fatalf("starting issue = %+v (held %t), want todo without a hold after the waiter takes the only slot", got, admission.HoldsIssue(starting))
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
			seedTwoActiveWaitTasks(t, pool, waiter, first)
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
