package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// heldChildHarness is the daemon's own handler chain (the mirror, the engine, admission) behind
// the routes, as statusHarness builds it, over the tree this proof needs: the root LEGION-208
// stands in retro, its own reviewed head accepted, and its child LEGION-209 is the labelled issue a
// person moved to todo there, which the daemon records at admitted.
func heldChildHarness(t *testing.T) (*harness, []intake.Handler, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	handlers := []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admit.New(records, engine, 2, testDispatchProject, log)}
	statuses := &statusRecorder{}
	h.serveWith(Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: handlers, Dispatch: statuses, Log: log,
	})
	root := statusRoot
	h.recordIssue(record.Issue{Key: statusRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot,
		Project: testDispatchProject, Title: statusRoot, Phase: phase.Retro, Generation: 1, Status: "retro", DispatchStatus: "retro",
		Rank: "A", HandedOver: true, TakenBack: true, LastDispatchSeq: 3})
	h.recordIssue(record.Issue{Key: statusChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &root,
		Project: testDispatchProject, Title: "the held child", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
		Rank: "B", HandedOver: true, LastDispatchSeq: 4})
	approved := 1
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(context.Background(), tx, record.DesignGate{Issue: statusRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the accepted tree: %v", err)
	}
	h.openTree(t, testDispatchProject, statusRoot)
	statuses.issues = map[string]dispatch.Issue{
		statusRoot:  {Key: statusRoot, ResolvedRepo: "acme/widgets", Title: statusRoot, Status: "retro", Rank: "A", Labels: []string{"legion"}, HandedOver: true, LastSeq: 3},
		statusChild: {Key: statusChild, ResolvedRepo: "acme/widgets", Title: "the held child", Status: "todo", Parent: &root, Rank: "B", Labels: []string{"legion"}, HandedOver: true, LastSeq: 4},
	}
	return h, handlers, statuses
}

// A root that closes while it is accepted, and whose tree's close then runs, leaves nothing on the
// child it was holding at admitted that outlives that run: once a person reopens the root, a
// restart of that child (a person's backlog, then the operator's todo) runs it in the new run, and
// no write puts Dispatch back to backlog.
func TestARestartUnderAReopenedRootRunsTheChild(t *testing.T) {
	h, handlers, statuses := heldChildHarness(t)
	ctx := context.Background()
	apply := func(source, id string, fact intake.Fact) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, h.store.Pool(), source, id, fact, handlers...); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		settleOwedPasses(t, h.store.Pool(), handlers...)
	}

	// A person closes the accepted root by hand: its tree leaves the workflow, and the close of
	// the tree is queued due at once, which the outbox runs.
	apply("dispatch", "root-closed", intake.DispatchIssue{Key: statusRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.closed",
		Status: "done", Title: statusRoot, Rank: "A", HandedOver: true})
	if root := recordedChild(t, h, statusRoot); root == nil || !root.Left() {
		t.Fatalf("the hand-closed root = %#v, want its tree out of the workflow", root)
	}
	if got := closeTreeRows(t, h, statusRoot, 1); got != 1 {
		t.Fatalf("close_tree rows of %s at generation 1 = %d, want the one its done queued", statusRoot, got)
	}
	apply("outbox", workflow.CloseTreeEventID(statusRoot, 1), intake.CloseTree{Issue: statusRoot, Generation: 1})

	// The root closed with no merge in its record: a person's confirmation that its work never
	// merged (D17 of the done-by-checks plan) is what lets the todo below take today's re-admission.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ConfirmNeverMerged(ctx, tx, statusRoot)
	}); err != nil {
		t.Fatalf("confirm that the work of %s never merged: %v", statusRoot, err)
	}
	// A person reopens the root: the tree is Legion's again, at a new generation.
	apply("dispatch", "root-reopened", intake.DispatchIssue{Key: statusRoot, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "todo", Title: statusRoot, Rank: "A", HandedOver: true})
	root := recordedChild(t, h, statusRoot)
	if root == nil || root.Left() || root.Generation != 2 || root.Phase != phase.Admitted {
		t.Fatalf("the reopened root = %#v, want it re-admitted at generation 2, back in the workflow", root)
	}

	// In the new run a person moves the child to backlog and the operator starts it over with todo.
	personsBacklog(t, h, handlers, statuses, statusChild)
	grant := controllerGrant(t, h)
	request := IssueStatusRequest{GrantID: grant.GrantID, Issue: statusChild, Status: "todo", ExpectedSequence: statuses.issues[statusChild].LastSeq}
	if recorder := h.request(http.MethodPost, "/legion/v1/issues/status", request, nil); recorder.Code != http.StatusOK {
		t.Fatalf("set_status = %d %s, want 200", recorder.Code, recorder.Body)
	}

	child := recordedChild(t, h, statusChild)
	if child == nil || child.Status != "todo" || child.Phase != phase.Admitted || child.Tree != statusRoot {
		t.Errorf("the restarted child = %#v, want it todo at admitted in %s's tree", child, statusRoot)
	}
	if got := backlogWrites(t, h, statusChild); got != 0 {
		t.Errorf("backlog writes queued for %s = %d, want none: the closed run left nothing that moves it back", statusChild, got)
	}
}

// closeTreeRows is how many closes of root's tree at generation are queued.
func closeTreeRows(t *testing.T, h *harness, root string, generation uint64) int {
	t.Helper()
	var rows int
	if err := h.store.Pool().QueryRow(context.Background(),
		`select count(*) from outbox where issue = $1 and kind = 'close_tree' and (payload->>'generation')::bigint = $2`, root, int64(generation)).Scan(&rows); err != nil {
		t.Fatalf("count the tree closes of %s: %v", root, err)
	}
	return rows
}

// backlogWrites is how many Dispatch writes putting issue back to backlog are queued.
func backlogWrites(t *testing.T, h *harness, issue string) int {
	t.Helper()
	var rows int
	if err := h.store.Pool().QueryRow(context.Background(),
		`select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'status' = 'backlog'`, issue).Scan(&rows); err != nil {
		t.Fatalf("count the backlog writes of %s: %v", issue, err)
	}
	return rows
}
