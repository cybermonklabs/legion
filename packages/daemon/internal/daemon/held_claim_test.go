package daemon

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldClaim reads a claim whose machine the supervisor evicted, an over claim (queued on an issue
// that left the workflow for good), from the store, outside a transaction and inside one: the view
// the machine gave before it left, but for the pods its agents registered in, which only memory
// holds. The read builds no machine, a read that fails is the caller's error, and a held message to
// the claim ends undelivered (deliverHeld, claimNotComing).
func TestHeldClaimReadsAnEvictedOverClaim(t *testing.T) {
	t.Parallel()
	db := newObservedRig(t)
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, db.claims, false)
	ctx := context.Background()
	token, err := claim.NewToken(r.project, "LEGION-882", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	putOutboxIssue(t, db.claims.Pool(), record.NewStore(), runningRoot("LEGION-882", phase.Implementing))
	putOverClaim(t, db.claims, db.claims.Pool(), supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-882", Issue: "LEGION-882",
		Role: claim.RoleTester, Session: "kept-session", SessionFile: "/sessions/kept.jsonl", Failure: "kept-failure",
		FailureCause: supervise.CauseDied})
	machine, release, found, err := r.sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("load the over claim: found=%t err=%v", found, err)
	}
	want := machine.View()
	release()
	if r.sup.count() != 0 {
		t.Fatal("the over claim's machine was not evicted")
	}
	runner := &outbox{supervisor: r.sup, project: r.project, log: quietLogger(), pool: db.claims.Pool(), records: record.NewStore()}
	got, err := runner.heldClaim(ctx, nil, token)
	if err != nil {
		t.Fatal(err)
	}
	// The machine's registered-pod set is in memory, not in the stored claim.
	if !want.RegisteredPods.Unknown || got.RegisteredPods.Unknown {
		t.Fatalf("registered pods: machine=%+v stored=%+v", want.RegisteredPods, got.RegisteredPods)
	}
	want.RegisteredPods = supervise.RegisteredPods{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("held claim after eviction = %+v, want %+v", got, want)
	}
	if r.sup.count() != 0 {
		t.Fatal("reading a stored view retained its machine")
	}
	err = store.Transact(ctx, db.claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		inTx, err := runner.heldClaim(ctx, tx, token)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(inTx, want) {
			t.Errorf("held claim in transaction = %+v, want %+v", inTx, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := runner.heldClaim(cancelled, nil, token); err == nil {
		t.Error("a failed stored-claim read was hidden")
	}
	ended := false
	err = runner.deliverHeld(ctx, record.OutboxRow{}, heldMessage{
		token: token, role: claim.RoleTester, claimEnded: "the claim is over",
		end: func(_ context.Context, delivered bool, _ uint64) error {
			ended = !delivered
			return nil
		},
	})
	if err != nil || !ended {
		t.Errorf("held message at the over claim: ended undelivered=%t err=%v", ended, err)
	}
}
