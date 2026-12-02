package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestDeliveryRankReaderRetriesTheBootAsk starts the loop with no wake, as if the
// boot's wake had already passed. The next attempt waits out the real reader's backoff.
func TestDeliveryRankReaderRetriesTheBootAsk(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const project, key = "RANK", "RANK-1"
	log := quietLogger()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, log)
	a := admit.New(records, engine, 1, project, log)
	ctx := store.ForConcurrentWorker(t.Context())
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Tree: key, Project: project, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Title: key, Status: "todo", Phase: phase.Admitted, Generation: 1, HandedOver: true}); err != nil {
			return err
		}
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first, second, release := make(chan time.Time, 1), make(chan time.Time, 1), make(chan struct{})
	calls := 0
	client := rankReaderDispatch{read: func(ctx context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
		calls++
		if calls <= 2 && (len(returned) != 0 || !slices.Equal(starting, []string{key})) {
			t.Errorf("call %d asks for returned %v and starting %v, want only %s starting", calls, returned, starting, key)
		}
		switch calls {
		case 1:
			first <- time.Now()
			return dispatch.DeliveryRankAnswer{}, dispatch.ErrNoDeliveryRankRoute
		case 2:
			second <- time.Now()
			select {
			case <-release:
			case <-ctx.Done():
				return dispatch.DeliveryRankAnswer{}, ctx.Err()
			}
		}
		return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, nil)}, nil
	}}
	w := workflowRuntime{pool: pool, admission: a, dispatch: client, handlers: []intake.Handler{engine, a}, dispatchProject: project, bootID: "test", log: log}
	loop, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		w.readDeliveryRank(store.ForConcurrentWorker(loop))
	}()
	t.Cleanup(func() { cancel(); testwait.Receive(t, "rank reader to stop", stopped) })
	began := testwait.Receive(t, "first rank request", first)
	again := testwait.Receive(t, "rank retry", second)
	if delay := again.Sub(began); delay < rankRetryBase/2 {
		t.Fatalf("wait before retry = %v, want at least %v", delay, rankRetryBase/2)
	}
	state, err := store.ReadOnly(ctx, pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return records.RankState(ctx, tx, project)
	})
	if err != nil || state.Unread == nil || state.Unread.Reason != "Dispatch has no delivery-rank route: it runs a release before the reader release" {
		t.Fatalf("state while Dispatch holds retry = %+v, %v", state.Unread, err)
	}
	if got := slotHolders(t, pool); len(got) != 0 {
		t.Fatalf("the unread answer gave %s a slot: %v", key, got)
	}
	close(release)
	testwait.Eventually(t, "the accepted decision to give RANK-1 a slot", func() bool { return slices.Contains(slotHolders(t, pool), key) })
}

type rankReaderDispatch struct {
	dispatch.Client
	read func(context.Context, string, []string, []string) (dispatch.DeliveryRankAnswer, error)
}

func (d rankReaderDispatch) DeliveryRank(ctx context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	return d.read(ctx, project, returned, starting)
}
