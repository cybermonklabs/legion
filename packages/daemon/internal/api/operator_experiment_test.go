package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The operator's spawn opens no lifecycle on an issue the workflow records. Such an issue is the
// workflow's to start, and the promotion that starts it opens its lifecycle, so a root the
// workflow recorded and has not started, and a recorded issue of that root's tree, are each
// refused, since a claim of either binds the lifecycle the workflow opens. A tree the operator
// opens for work Dispatch never filed is opened under the operator's authority and not refused,
// and no issue record is invented for it.
func TestTheOperatorsSpawnOpensNoLifecycleOnAnIssueTheWorkflowRecords(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	records := record.NewStore()
	recorded := spawnBody()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutIssue(ctx, tx, record.Issue{
			Key: recorded.Tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: recorded.Tree, Project: testDispatchProject, Title: recorded.Tree, Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true,
		})
	}); err != nil {
		t.Fatalf("seed the root's record: %v", err)
	}

	if code := h.operator(http.MethodPost, "/legion/v1/operator/claims", recorded).Code; code != http.StatusConflict {
		t.Fatalf("spawn of a recorded root the workflow has not started = %d, want 409", code)
	}
	if authority := h.issueAuthority(recorded.Tree); authority != "" {
		t.Fatalf("the spawn of a recorded root opened its lifecycle under %s, want none", authority)
	}

	// A worker on a recorded issue of that tree opens nothing either.
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		parent := recorded.Tree
		return records.PutIssue(ctx, tx, record.Issue{
			Key: worker.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: recorded.Tree, Parent: &parent, Project: testDispatchProject, Title: worker.Issue, Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "B", HandedOver: true,
		})
	}); err != nil {
		t.Fatalf("seed the worker's issue: %v", err)
	}
	if code := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker).Code; code != http.StatusConflict {
		t.Fatalf("spawn of a worker on a recorded issue the workflow has not started = %d, want 409", code)
	}
	if authority := h.issueAuthority(worker.Issue); authority != "" {
		t.Fatalf("the spawn of a worker on a recorded issue opened its lifecycle under %s, want none", authority)
	}

	// A tree the daemon has no record of: the spawn opens it under the operator's authority and
	// answers as it does for any other tree.
	unrecorded := SpawnRequest{Tree: "LEGION-404", Issue: "LEGION-404", Role: claim.RoleArchitect, Prompt: "Reply ready and wait."}
	if code := h.operator(http.MethodPost, "/legion/v1/operator/claims", unrecorded).Code; code != http.StatusCreated {
		t.Fatalf("spawn of a tree with no record = %d, want 201", code)
	}
	if stored := readIssue(t, h, unrecorded.Tree); stored != nil {
		t.Fatalf("the spawn of an unrecorded tree wrote the record %+v, want none invented", *stored)
	}
	if started, _ := h.treeCleanup(unrecorded.Tree); started {
		t.Fatalf("the lifecycle of %s reads a reserved cleanup, want the tree opened", unrecorded.Tree)
	}
	if authority := h.issueAuthority(unrecorded.Issue); authority != string(treelifecycle.AuthorityOperator) {
		t.Fatalf("the lifecycle of %s stands under %q, want the operator's", unrecorded.Issue, authority)
	}
}

// readIssue is the record of key as the store holds it now, nil when the daemon has none.
func readIssue(t *testing.T, h *harness, key string) *record.Issue {
	t.Helper()
	var stored *record.Issue
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the record of %s: %v", key, err)
	}
	return stored
}
