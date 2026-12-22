package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestHeldClaimReadsAnEvictedRetiredClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	claims, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the claim store: %v", err)
	}
	t.Cleanup(claims.Close)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = claims, claims
	token, err := claim.NewToken(r.project, "LEGION-882", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-882", Issue: "LEGION-882", Role: claim.RoleTester, State: supervise.StateRetired, Session: "kept-session", SessionFile: "/sessions/kept.jsonl", Failure: "kept-failure", FailureCause: supervise.CauseDied}
	if err := claims.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	machine, release, found, err := r.sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	want := machine.View()
	release()
	if r.sup.count() != 0 {
		t.Fatal("the retired claim was not evicted")
	}
	runner := &outbox{supervisor: r.sup, project: r.project, log: quietLogger()}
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
	err = store.Transact(ctx, claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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
	records := record.NewStore()
	clock := time.Now().UTC()
	now := func() time.Time { return clock }
	publisher := &holderPublisher{keeps: true}
	runner.pool, runner.records, runner.notices = pool, records, publisher
	runner.dispatchProject, runner.now, runner.coreNow = "LEGION", now, now
	runner.owedDelivered, runner.corePoint = tellCoreNothing, refuseCorePoint
	outputs := captureNoticeOutputs(t, runner)
	putOutboxIssue(t, pool, records, record.Issue{Key: c.Issue, Tree: c.Tree, Project: "LEGION",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
	const body = "A message to the retired tester."
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, c.Issue, record.RoleMessage{Role: string(token), Body: body}, clock))
	ended := false
	err = runner.deliverHeld(ctx, row, heldMessage{
		token: token, role: claim.RoleTester, message: body, what: "the retired tester's message",
		end: func(_ context.Context, delivered bool, _ uint64) error {
			ended = !delivered
			return nil
		},
	})
	if err != nil || !ended {
		t.Fatalf("held message at retired claim: ended undelivered=%t err=%v", ended, err)
	}
	outputs.requireCount(t, c.Issue, 1)
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("published %d times to the retired claim, want none", attempts)
	}
	if err := runner.finish(ctx, row); err != nil {
		t.Fatalf("finish the notice after fallback: %v", err)
	}
	if sup := r.sup.count(); sup != 0 || outboxRows(t, pool) != 0 {
		t.Fatalf("after fallback: %d machines and %d outbox rows, want none", sup, outboxRows(t, pool))
	}
}
