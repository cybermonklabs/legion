package daemon

// The end of a merge-forward ask's row (endMergeForwardAsk) holds the fact lock
// (intake.SerializeFacts) and reads the asked role's claim under it. supervisor.Create holds the
// supervisor's lock across Store.AdmitClaim, which waits on the fact lock. An end that took the
// supervisor's lock under the fact lock would wait on a Create that waits on it: a wait PostgreSQL
// cannot see, which lasts until the idle bound of the end's transaction ends that transaction
// (SQLSTATE 25P03; the store's idleBound, thirty seconds in the daemon). The row's end is then
// lost, and the ask runs again.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// askEndBound is how long the end of an ask's row may take while a Create waits on its fact lock
// (v-merge-forward-lock). The end's transaction carries it as its idle bound, as the daemon's
// carries the store's thirty seconds, so a wait between the end's statements ends there rather
// than holding the test.
const askEndBound = 5 * time.Second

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
// end took the fact lock, and before it reads the asked role's claim under it.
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

// The implementer's woken launch has registered its session, and the ask's row reaches it. While
// the row's end holds the fact lock, the workflow's start of the tester comes: supervisor.Create
// takes the supervisor's lock and waits in Store.AdmitClaim for the fact lock. The end reads the
// implementer's claim under the fact lock without the supervisor's lock, so it commits within
// askEndBound with no SQLSTATE 25P03, the Create then admits the tester's claim, and the
// implementer is told the ask once. An end that read the claim through the supervisor's lock
// would wait on the Create until PostgreSQL ended the end's idle transaction, and leave the row
// queued to tell the implementer the ask a second time.
func TestAnAsksEndDoesNotWaitOnACreateWaitingForItsFactLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, pool, publisher, machine := wokenByTheAsk(t)
	comesUp(t, machine, false)
	publisher.setAbsent()
	daemonStore, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the daemon's store, whose admission takes the fact lock", runner.trees)
	}
	var row int64
	if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = $2", "LEGION-208",
		string(record.OutboxKindMergeForward)).Scan(&row); err != nil {
		t.Fatalf("read the ask's row: %v", err)
	}

	sup := runner.supervisor
	admitting := make(chan struct{})
	sup.deps.Store = &admitBehindTheFactLock{Store: sup.deps.Store, daemon: daemonStore, admitting: admitting}
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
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
		if _, err := tx.Exec(ctx, fmt.Sprintf("set local idle_in_transaction_session_timeout = %d", askEndBound.Milliseconds())); err != nil {
			t.Errorf("bound the ask's end at %s: %v", askEndBound, err)
			return
		}
		go func() {
			m, made, err := sup.Create(context.Background(), supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-208", Role: claim.RoleTester, State: supervise.StateQueued}, "")
			creates <- created{machine: m, created: made, err: err, at: time.Now()}
		}()
		bound := testwait.Bounded(t, askEndBound, time.Second)
		if !testwait.Holds(bound, 10*time.Millisecond, func() bool {
			select {
			case <-admitting:
				return factLockWaitedOn(pool)
			default:
				return false
			}
		}) {
			t.Errorf("within %s of the tester's Create, its Store.AdmitClaim was not waiting on the fact lock the ask's end holds", bound)
		}
	}
	drainAt(t, runner, 10*time.Minute, "the attempt that delivers the ask and ends its row")
	took := time.Since(began)
	if ended.entered != nil {
		t.Fatalf("the ask's row ran no end that finished it under its lease: the tester's Create came during nothing")
	}

	var admitted created
	select {
	case admitted = <-creates:
	case <-time.After(testwait.Bounded(t, askEndBound, time.Second)):
		t.Fatalf("the tester's Create had not returned %s after the ask's row ran", askEndBound)
	}
	left := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward)
	failed := ""
	if left != 0 {
		if err := pool.QueryRow(ctx, "select last_error from outbox where id = $1", row).Scan(&failed); err != nil {
			t.Fatalf("read the error of the ask's row: %v", err)
		}
	}
	if took > askEndBound || left != 0 || strings.Contains(failed, "25P03") {
		t.Errorf("the ask's end took %s and left %d merge-forward rows of LEGION-208, its attempt failing with %q; the tester's Create returned %s after the end began. "+
			"Want the row ended once within %s with no SQLSTATE 25P03: an end that reads the claim through the supervisor's lock while it holds the fact lock "+
			"waits on the Create, which holds that lock while Store.AdmitClaim waits on the fact lock, until PostgreSQL ends the end's idle transaction",
			took, left, failed, admitted.at.Sub(began), askEndBound)
	}
	if admitted.err != nil || !admitted.created || admitted.machine == nil {
		t.Errorf("the tester's Create = (created %t, %v), want it to admit the tester's claim", admitted.created, admitted.err)
	} else if epoch := admitted.machine.Claim().TreeEpoch; epoch == 0 {
		t.Errorf("the tester's claim is bound to tree epoch 0, want the open epoch of LEGION-208's tree that Store.AdmitClaim binds")
	}
	if _, found, err := daemonStore.ReadClaim(ctx, tester); err != nil || !found {
		t.Errorf("the daemon's store holds the tester's claim: %t, %v; want the claim Store.AdmitClaim wrote", found, err)
	}
	askToldOnce(t, pool, publisher, owedAsk, machine.Claim().Generation)
}
