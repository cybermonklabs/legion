package admit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Force start bypasses the ceiling and the signals only, so a new run whose worker's declared
// wait still stands is refused, as the pass passes it over (record.PassedDeclaredWait).
func TestForceStartRefusesARunWhoseWorkerDeclaredAWait(t *testing.T) {
	t.Parallel()
	const (
		filler = "LEGION-50"
		waiter = "LEGION-51"
		root   = "LEGION-60"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	admission.UseForceStart(true)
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
			t.Fatalf("the run of %s = %+v (found %t, %v)", implementer, run, found, err)
		}
	})
	pwApplied(t, pool, admission, "api", "wait-declared:ci", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: "ci-wait", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
	assertRowHolders(t, pool, filler, root)
	// The run no longer continues on a permit of its generation, so Force start may judge it as a
	// new run; its worker's declared wait still stands.
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ClearRunPermit(t.Context(), tx, waiter, 1); err != nil {
			t.Fatal(err)
		}
	})
	target := issue(t, pool, waiter)
	entry := spEntry(spLine(t, pool), waiter)
	if entry == nil || entry.WaitingOn != ciWait || record.Continues(target) || holdsSlot(t, pool, waiter) {
		t.Fatalf("precondition: line entry %+v, continues %t, slot %t; want a new run waiting on %q with no row",
			entry, record.Continues(target), holdsSlot(t, pool, waiter), ciWait)
	}
	seq := max(target.LastDispatchSeq, 1)
	d := &forceDispatch{request: dispatch.ForceStartRequest{RequestID: uuid.NewString(), Project: testProject, Issue: waiter, LastSeq: seq,
		Labels: []string{"legion"}, Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test", Proven: true}, CredentialKind: "cookie",
		Scopes: []string{"force-start"}, CreatedAt: fixedNow.Add(-time.Second), Deadline: fixedNow.Add(time.Minute)}}
	fact, err := intake.PrepareForceStart(t.Context(), pool, admission.store, d, testProject,
		intake.ForceStart{Issue: waiter, RequestID: d.request.RequestID, RequestSeq: seq})
	if err != nil {
		t.Fatalf("prepare Force start: %v", err)
	}
	result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "force-test", "declared-wait", fact,
		Handlers(admission.store, testProject, admission.engine, admission)...)
	if err != nil {
		t.Fatalf("apply Force start: %v", err)
	}
	got := issue(t, pool, waiter)
	if result.Refusal == nil || result.Refusal.Code != "FORCE_START_NOT_ELIGIBLE" || !strings.Contains(result.Refusal.Message, "declared wait") {
		t.Fatalf("Force start of a new run whose worker's declared wait stands = %+v, want FORCE_START_NOT_ELIGIBLE naming the declared wait", result.Refusal)
	}
	if got.RunPermit != nil || holdsSlot(t, pool, waiter) {
		t.Fatalf("the refusal left permit %+v, slot %t", got.RunPermit, holdsSlot(t, pool, waiter))
	}
	if saved := forceDecision(t, pool, d.request.RequestID); saved == nil || saved.Result.State != "refused" || saved.Result.Code != "FORCE_START_NOT_ELIGIBLE" {
		t.Fatalf("stored decision = %+v", saved)
	}
}
