package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func TestOwedStartFailureIsVisibleDuringItsRealRetry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := testpg.OpenStore(ctx, testpg.Clone(t, "legion_start_failure"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pool := st.Pool()
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", issue.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.RecordStartFailure = func(ctx context.Context, token claim.Token, identity supervise.StartObligation, launch uint64, text string) (bool, error) {
		var written bool
		err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			written, err = records.RecordLiveStartFailure(ctx, tx, token, identity, launch, text)
			return err
		})
		return written, err
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	ref := &record.ObligationRef{Kind: "step", Subject: "LEGION-208/a/1/implementer/1", Episode: 107}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,state) values ('workflow','LEGION','{}'::jsonb)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode) values ('workflow','LEGION',$1,1,$2,$3,$4)`, issue.Key, ref.Kind, ref.Subject, ref.Episode)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := errors.New("actual launcher refusal")
	rt.ScriptSpawn(fake.SpawnResult{Err: first})
	entered, release := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	rt.OnSpawn = func(ctx context.Context) error {
		if attempts.Add(1) == 2 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	now := time.Now().UTC()
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Task: "Do the work", OwedEffect: 107, Obligation: ref, ObligationGeneration: 1}, now)
	var leased record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		var ok bool
		leased, ok, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("could not lease start")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	done := make(chan error, 1)
	go func() { done <- runner.execute(pg.Worker(ctx, pg.ClassSupervise), leased) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the second start did not reach its held retry")
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		text, found, err := records.StartFailure(ctx, tx, "LEGION", issue.Key, 1, 107)
		if err != nil {
			return err
		}
		if !found || text != first.Error() {
			return errors.New("actual failure was not visible under the exact obligation")
		}
		if _, found, err := records.StartFailure(ctx, tx, "LEGION", issue.Key, 1, 108); err != nil || found {
			return errors.New("another obligation read this failure")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := testwait.Receive(t, "the start after its held retry", done); err != nil {
		t.Fatalf("start after its held retry: %v", err)
	}
}

func TestOwedStartRetryDoesNotAttributeWaitOrLaterFailure(t *testing.T) {
	t.Parallel()
	for name, cause := range map[string]error{"wait": wait.New("waiting"), "later catch-up failure": errors.New("catch-up failed after delivery")} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			now := time.Now().UTC()
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Task: "Do the work", OwedEffect: 107}, now)
			var leased record.OutboxRow
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				id, err := records.EnqueueID(ctx, tx, row)
				if err != nil {
					return err
				}
				var ok bool
				leased, ok, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
				if err != nil {
					return err
				}
				if !ok {
					return errors.New("could not lease start")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.retryAt(ctx, leased, now, cause); err != nil {
				t.Fatal(err)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, found, err := records.StartFailure(ctx, tx, "LEGION", issue.Key, 1, 107)
				if err != nil {
					return err
				}
				if found {
					return errors.New("wait or later failure was attributed to the start")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
