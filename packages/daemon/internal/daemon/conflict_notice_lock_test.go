package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tester's session holds its role when the conflict of its pull request is confirmed, and the
// conflict notice's row reaches it. While the row's end holds the fact lock, the start of the
// implementer comes: supervisor.Create takes the supervisor's lock and waits in Store.AdmitClaim
// for the fact lock. The end reads the tester's claim under the fact lock without the
// supervisor's lock (supervisedClaim), so it commits within askEndBound with no SQLSTATE 25P03,
// the Create then admits the implementer's claim, and the tester is told the conflict once. An
// end that read the claim through the supervisor's lock would wait on the Create until PostgreSQL
// ended the end's idle transaction, and leave the row queued to tell the tester a second time.
func TestAConflictNoticesEndDoesNotWaitOnACreateWaitingForItsFactLock(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	ctx := context.Background()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	daemonStore, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the daemon's store, whose admission takes the fact lock", runner.trees)
	}
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	tester := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(tester)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	notices := roleMessageRows(t, pool, key)
	if len(notices) != 1 {
		t.Fatalf("the role messages of %s once its conflict was confirmed = %+v, want the conflict notice alone", key, notices)
	}
	row := notices[0].ID

	admitting := make(chan struct{})
	sup.deps.Store = &admitBehindTheFactLock{Store: sup.deps.Store, daemon: daemonStore, admitting: admitting}
	implementer := mustClaimToken(t, key, claim.RoleImplementer)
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
			t.Errorf("bound the conflict notice's end at %s: %v", askEndBound, err)
			return
		}
		go func() {
			m, made, err := sup.Create(context.Background(), supervise.Claim{Token: implementer, Project: "legion", Tree: key,
				Issue: key, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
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
			t.Errorf("within %s of the implementer's Create, its Store.AdmitClaim was not waiting on the fact lock the conflict notice's end holds", bound)
		}
	}
	drainAt(t, runner, 4*time.Minute, "the attempt that delivers the conflict notice and ends its row")
	took := time.Since(began)
	if ended.entered != nil {
		t.Fatalf("the conflict notice's row ran no end that finished it under its lease: the implementer's Create came during nothing")
	}

	var admitted created
	select {
	case admitted = <-creates:
	case <-time.After(testwait.Bounded(t, askEndBound, time.Second)):
		t.Fatalf("the implementer's Create had not returned %s after the conflict notice's row ran", askEndBound)
	}
	left := outboxRowsOfKind(t, pool, key, record.OutboxKindRoleMessage)
	failed := ""
	if left != 0 {
		if err := pool.QueryRow(ctx, "select last_error from outbox where id = $1", row).Scan(&failed); err != nil {
			t.Fatalf("read the error of the conflict notice's row: %v", err)
		}
	}
	if took > askEndBound || left != 0 {
		t.Errorf("the conflict notice's end took %s and left %d role messages of %s, its attempt failing with %q; the implementer's Create returned %s after the end began. "+
			"Want the row ended once within %s with no SQLSTATE 25P03: an end that reads the claim through the supervisor's lock while it holds the fact lock "+
			"waits on the Create, which holds that lock while Store.AdmitClaim waits on the fact lock, until PostgreSQL ends the end's idle transaction",
			took, left, key, failed, admitted.at.Sub(began), askEndBound)
	}
	if admitted.err != nil || !admitted.created || admitted.machine == nil {
		t.Errorf("the implementer's Create = (created %t, %v), want it to admit the implementer's claim", admitted.created, admitted.err)
	} else if epoch := admitted.machine.Claim().TreeEpoch; epoch == 0 {
		t.Errorf("the implementer's claim is bound to tree epoch 0, want the open epoch of %s's tree that Store.AdmitClaim binds", key)
	}
	if _, found, err := daemonStore.ReadClaim(ctx, implementer); err != nil || !found {
		t.Errorf("the daemon's store holds the implementer's claim: %t, %v; want the claim Store.AdmitClaim wrote", found, err)
	}
	want := record.ConflictNotice(&record.PullRequest{Repo: read.Repo, Number: read.Number, HeadSHA: read.HeadSHA, Base: read.Base})
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != notify.RoleTopicPrefix+string(tester) ||
		delivered[0].message != want {
		t.Errorf("delivered %+v, want the conflict notice once, to the tester", delivered)
	}
}
