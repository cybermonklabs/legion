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

// The outbox reads a failed claim the store holds as its machine shows it (heldClaim), outside a
// transaction and in one, and a held message to that claim, which cannot take it, goes on its
// issue with no publish (deliverHeld; the notice core's NotStartable). #10680 retires no claim
// and evicts no machine (supervise.ClaimOver), so this is #11652's retired-and-evicted case on the
// one ended state #10680 keeps.
func TestHeldClaimReadsAFailedClaimAndItsHeldMessageGoesToItsIssue(t *testing.T) {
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
	c := supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-882", Issue: "LEGION-882", Role: claim.RoleTester, State: supervise.StateFailed, Session: "kept-session", SessionFile: "/sessions/kept.jsonl", Failure: "kept-failure", FailureCause: supervise.CauseDied}
	if err := claims.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	machine, release, found, err := r.sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("load failed claim: found=%t err=%v", found, err)
	}
	want := machine.View()
	release()
	runner := &outbox{supervisor: r.sup, project: r.project, log: quietLogger()}
	got, err := runner.heldClaim(ctx, nil, token)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("held claim = %+v, want %+v", got, want)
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
	const body = "A message to the failed tester."
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, c.Issue, record.RoleMessage{Role: string(token), Body: body}, clock))
	ended := false
	err = runner.deliverHeld(ctx, row, heldMessage{
		token: token, role: claim.RoleTester, message: body, what: "the failed tester's message",
		end: func(_ context.Context, delivered bool, _ uint64) error {
			ended = !delivered
			return nil
		},
	})
	if err != nil || !ended {
		t.Fatalf("held message at failed claim: ended undelivered=%t err=%v", ended, err)
	}
	outputs.requireCount(t, c.Issue, 1)
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("published %d times to the failed claim, want none", attempts)
	}
	if err := runner.finish(ctx, row); err != nil {
		t.Fatalf("finish the notice after fallback: %v", err)
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("after fallback: %d outbox rows, want none", left)
	}
}
