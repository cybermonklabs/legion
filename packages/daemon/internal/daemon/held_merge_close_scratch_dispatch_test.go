package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A concurrent Dispatch comment must not stop the status write after a real merge.
func TestAChildsMergeWritesTestingAfterACommentOvertakesItsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baseURL, token := startScratchDispatch(t)
	child := createScratchDispatchIssue(t, baseURL, dispatch.LegionLabel)
	setDispatchStatus(t, baseURL, child, "retro")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const root, repo, number = "LEGION-9000", "acme/widgets", 43
	seedMergingChildRecord(t, pool, records, root, child, repo, number)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, ProductionCheckBound: 48 * time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "github", "merged-43", intake.PullRequestMerged{Repo: repo, Number: number,
		MergeSHA: "5555555555555555555555555555555555555555", HeadSHA: "head-43", MergedAt: time.Now()}, engine); err != nil {
		t.Fatalf("apply the merge: %v", err)
	}
	if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying {
		t.Fatalf("after the merge %s stands in %s, want verifying", child, got.Phase)
	}

	// A comment lands on the child while the first status row is between its read and its request.
	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+child+"/messages", map[string]any{"body": "close-wait.md, version 1"}, nil)
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	// The child's status rows and close-wait.md uploads run as the outbox's lanes run them: oldest
	// first among those due (record's outboxInOrder holds a status row behind an older unfinished
	// one and behind an older unfinished upload), each finished before the next is read; a row that
	// answers an error is due again, as its backoff makes it.
	ran := 0
	for range 8 {
		var due []record.OutboxRow
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			due, err = records.DueRows(ctx, tx, "LEGION", child,
				[]record.OutboxKind{record.OutboxKindDispatchStatus, record.OutboxKindCloseWaitPublish}, time.Now())
			return err
		}); err != nil {
			t.Fatalf("read the due rows of %s: %v", child, err)
		}
		if len(due) == 0 {
			break
		}
		row := due[0]
		if row.Kind == record.OutboxKindDispatchStatus {
			ran++
		}
		t.Logf("%s row %d: %s", row.Kind, row.ID, row.Payload)
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		if err := runner.execute(ctx, row); err != nil {
			t.Logf("%s row %d answered %v", row.Kind, row.ID, err)
			if _, err := pool.Exec(ctx, "update outbox set lease_token = null, lease_until = null where id = $1", row.ID); err != nil {
				t.Fatalf("release row %d: %v", row.ID, err)
			}
			continue
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			t.Fatalf("finish row %d: %v", row.ID, err)
		}
	}
	if ran == 0 {
		t.Fatalf("the merge queued no status write of %s", child)
	}
	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, baseURL, token, child); got != "testing" {
		t.Fatalf("Dispatch shows %s at %q after the daemon's status writes ran, want testing: the record holds it in verifying", child, got)
	}
}

func seedMergingChildRecord(t *testing.T, pool *store.Pool, records record.Store, root, child, repo string, number int) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION",
			Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing); err != nil {
			return err
		}
		issue := record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION",
			Title: child, Parent: record.ParentOf(root), Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "V"}
		issue, err := seedIssueAt(ctx, tx, records, issue, phase.Merging)
		if err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{child})
		if err != nil {
			return err
		}
		run, found := recordtest.RunOfRole(runs, child, claim.RoleMerger)
		if !found || run.Ref.Kind() != record.PlaceMerge {
			return fmt.Errorf("%s has no current merge run", child)
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleMerger, Claim: run.Claim,
			HandoffCommit: "head-43", StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: repo, Number: number,
			Branch: run.Branch, Base: "main", HeadSHA: "head-43", Failing: []string{}, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatalf("seed the merging child: %v", err)
	}
}
