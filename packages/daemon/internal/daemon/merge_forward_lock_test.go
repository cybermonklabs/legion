package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// rowEndBound is how long the end of a row that reads its role's claim under the fact lock, a
// merge-forward ask's or a conflict notice's, may take while a Create waits on that lock
// (v-merge-forward-lock). The end's transaction carries it as its idle bound, as the daemon's
// carries the store's thirty seconds, so a wait between the end's statements ends there rather
// than holding the test.
const rowEndBound = 5 * time.Second

// admitBehindTheFactLock is the rig's claim store with the daemon's own admission
// (store.Store.AdmitClaim), which binds the claim to its tree's lifecycle under the fact lock, as a
// daemon's supervisor admits a claim. It closes admitting as Create, holding the supervisor's
// lock, calls it, before the admission takes the fact lock, and keeps the admitted claim in the
// rig's store too, as the rig's own admission does (outboxClaimStore.AdmitClaim).
type admitBehindTheFactLock struct {
	supervise.Store
	daemon    *store.Store
	admitting chan struct{}
}

func (s *admitBehindTheFactLock) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	close(s.admitting)
	admitted, err := s.daemon.AdmitClaim(ctx, c)
	if err != nil {
		return supervise.Claim{}, err
	}
	return admitted, s.Store.PutClaim(ctx, admitted)
}

// endEntered is a record.Store that runs entered once, inside the transaction that ends the outbox
// row whose id is row under its lease, as that end finishes the row (FinishLeasedOutbox): after the
// end took the fact lock, and before it reads its role's claim under it.
type endEntered struct {
	record.Store
	row     int64
	entered func(ctx context.Context, tx pgx.Tx)
}

func (s *endEntered) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if entered := s.entered; entered != nil && id == s.row {
		s.entered = nil
		entered(ctx, tx)
	}
	return s.Store.FinishLeasedOutbox(ctx, tx, id, leaseToken)
}

// createDuringEnd drains runner's outbox with its clock ahead (drainAt), and inside the
// transaction that ends row, the outbox row that holds what, once that end holds the fact lock
// (endEntered), bounds the transaction's idle time at rowEndBound and starts c's
// supervisor.Create with the daemon's own admission (admitBehindTheFactLock). It waits until that
// admission waits on the fact lock the end holds. It fails the test unless the end committed
// within rowEndBound and left no outbox row of row's own issue and kind, so with no SQLSTATE
// 25P03, and unless the Create then admitted c, bound to the open epoch of its tree, in the
// daemon's store too. An end that read the claim through the supervisor's lock would wait on the
// Create, which holds that lock while Store.AdmitClaim waits on the fact lock, until PostgreSQL
// ended the end's idle transaction.
func createDuringEnd(t *testing.T, runner *outbox, pool *store.Pool, row int64, c supervise.Claim, ahead time.Duration, what string) {
	t.Helper()
	ctx := context.Background()
	var issue, kind string
	if err := pool.QueryRow(ctx, "select issue, kind from outbox where id = $1", row).Scan(&issue, &kind); err != nil {
		t.Fatalf("read the issue and kind of the row of %s: %v", what, err)
	}
	daemonStore, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the daemon's store, whose admission takes the fact lock", runner.trees)
	}
	sup := runner.supervisor
	admitting := make(chan struct{})
	sup.deps.Store = &admitBehindTheFactLock{Store: sup.deps.Store, daemon: daemonStore, admitting: admitting}
	type created struct {
		machine *supervise.Machine
		created bool
		err     error
		at      time.Time
	}
	creates := make(chan created, 1)
	var began time.Time
	ended := &endEntered{Store: runner.records, row: row}
	runner.records = ended
	ended.entered = func(ctx context.Context, tx pgx.Tx) {
		began = time.Now()
		if _, err := tx.Exec(ctx, fmt.Sprintf("set local idle_in_transaction_session_timeout = %d", rowEndBound.Milliseconds())); err != nil {
			t.Errorf("bound the end of %s at %s: %v", what, rowEndBound, err)
			return
		}
		go func() {
			m, made, err := sup.Create(context.Background(), c, "")
			creates <- created{machine: m, created: made, err: err, at: time.Now()}
		}()
		bound := testwait.Bounded(t, rowEndBound, time.Second)
		if !testwait.Holds(bound, 10*time.Millisecond, func() bool {
			select {
			case <-admitting:
				return factLockWaitedOn(pool)
			default:
				return false
			}
		}) {
			t.Errorf("within %s of the %s's Create, its Store.AdmitClaim was not waiting on the fact lock the end of %s holds", bound, c.Role, what)
		}
	}
	drainAt(t, runner, ahead, "the attempt that delivers "+what+" and ends its row")
	took := time.Since(began)
	if ended.entered != nil {
		t.Fatalf("the row of %s ran no end that finished it under its lease: the %s's Create came during nothing", what, c.Role)
	}

	var admitted created
	select {
	case admitted = <-creates:
	case <-time.After(testwait.Bounded(t, rowEndBound, time.Second)):
		t.Fatalf("the %s's Create had not returned %s after the row of %s ran", c.Role, rowEndBound, what)
	}
	left := outboxRowsOfKind(t, pool, issue, record.OutboxKind(kind))
	failed := ""
	if left != 0 {
		if err := pool.QueryRow(ctx, "select last_error from outbox where id = $1", row).Scan(&failed); err != nil {
			t.Fatalf("read the error of the row of %s: %v", what, err)
		}
	}
	if took > rowEndBound || left != 0 {
		t.Errorf("the end of %s took %s and left %d %s rows of %s, its attempt failing with %q; the %s's Create returned %s after the end began. "+
			"Want the row ended once within %s with no SQLSTATE 25P03: an end that reads the claim through the supervisor's lock while it holds the fact lock "+
			"waits on the Create, which holds that lock while Store.AdmitClaim waits on the fact lock, until PostgreSQL ends the end's idle transaction",
			what, took, left, kind, issue, failed, c.Role, admitted.at.Sub(began), rowEndBound)
	}
	if admitted.err != nil || !admitted.created || admitted.machine == nil {
		t.Errorf("the %s's Create = (created %t, %v), want it to admit the %s's claim", c.Role, admitted.created, admitted.err, c.Role)
	} else if epoch := admitted.machine.Claim().TreeEpoch; epoch == 0 {
		t.Errorf("the %s's claim is bound to tree epoch 0, want the open epoch of %s's tree that Store.AdmitClaim binds", c.Role, c.Tree)
	}
	if _, found, err := daemonStore.ReadClaim(ctx, c.Token); err != nil || !found {
		t.Errorf("the daemon's store holds the %s's claim: %t, %v; want the claim Store.AdmitClaim wrote", c.Role, found, err)
	}
}

// The implementer's woken launch has registered its session, and the ask's row reaches it. While
// the row's end holds the fact lock, the workflow's start of the tester comes: supervisor.Create
// takes the supervisor's lock and waits in Store.AdmitClaim for the fact lock. The end reads the
// implementer's claim under the fact lock without the supervisor's lock, so it commits within
// rowEndBound with no SQLSTATE 25P03, the Create then admits the tester's claim, and the
// implementer is told the ask once (createDuringEnd). An end that read the claim through the
// supervisor's lock would leave the row queued to tell the implementer the ask a second time.
func TestAnAsksEndDoesNotWaitOnACreateWaitingForItsFactLock(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := wokenByTheAsk(t)
	comesUp(t, machine, false)
	publisher.setAbsent()
	var row int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where issue = $1 and kind = $2", "LEGION-208",
		string(record.OutboxKindMergeForward)).Scan(&row); err != nil {
		t.Fatalf("read the ask's row: %v", err)
	}
	tester := supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester), Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleTester, State: supervise.StateQueued}
	createDuringEnd(t, runner, pool, row, tester, 10*time.Minute, "the merge-forward ask")
	askToldOnce(t, pool, publisher, owedAsk, machine.Claim().Generation)
}
