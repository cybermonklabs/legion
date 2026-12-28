package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A replay, or a second read of the same delivered snapshot, records the run's delivery once: at
// the first protected merge, never moved to a later pull request or a later time.
func TestTheRunDeliveryAtADispatchMergeIsRecordedOnce(t *testing.T) {
	t.Parallel()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-8"
	admitted := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: "LEGION", Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	// The method is reached through an interface, so this file still compiles against a product
	// without it; there the test fails at its first delivery instead of breaking the package.
	runDelivery, ok := any(engine).(interface {
		DeliverRunAtMerge(ctx context.Context, tx pgx.Tx, key string, pulls []record.PullRequest) error
	})
	deliver := func(pulls ...record.PullRequest) {
		t.Helper()
		if !ok {
			t.Fatalf("the engine records no run delivery at a Dispatch merge: workflow.Engine has no DeliverRunAtMerge")
		}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return runDelivery.DeliverRunAtMerge(ctx, tx, key, pulls)
		}); err != nil {
			t.Fatalf("record the delivery of %s: %v", key, err)
		}
	}
	read := func() (at *time.Time, repo *string, number *int) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `select delivered_at, delivery_pr_repo, delivery_pr_number from flow_runs
			where project = $1 and issue = $2 and ended_at is null`, admitted.Project, key).Scan(&at, &repo, &number); err != nil {
			t.Fatalf("read the open flow run of %s: %v", key, err)
		}
		return at, repo, number
	}
	// Control: an issue with no record and no run takes no delivery and fails nothing.
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 41})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, admitted); err != nil {
			return err
		}
		return records.OpenFlowRun(ctx, tx, admitted, time.Now().UTC().Add(-time.Hour), "admission", false)
	}); err != nil {
		t.Fatalf("admit %s and open its flow run: %v", key, err)
	}
	if at, _, _ := read(); at != nil {
		t.Fatalf("premise: the open run of %s is already delivered at %v", key, at)
	}
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 41})
	first, repo, number := read()
	if first == nil || repo == nil || *repo != "acme/widgets" || number == nil || *number != 41 {
		t.Fatalf("the run of %s delivered %v %v#%v, want acme/widgets#41", key, first, repo, number)
	}
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 41})
	deliver(record.PullRequest{Repo: "acme/widgets", Number: 42}, record.PullRequest{Repo: "acme/widgets", Number: 41})
	again, repo, number := read()
	if again == nil || !again.Equal(*first) || *repo != "acme/widgets" || *number != 41 {
		t.Fatalf("a replay moved the delivery of %s to %v %v#%v, want %v acme/widgets#41", key, again, repo, number, first)
	}
	var runs int
	if err := pool.QueryRow(context.Background(), `select count(*) from flow_runs where issue = $1 and delivered_at is not null`, key).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("%s has %d delivered runs, want one: %v", key, runs, err)
	}
}
