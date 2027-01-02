package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	reparentedRoot = "LEGION-500"
	reparentParent = "LEGION-208"
	reparentRan    = "it ran as a tree of its own"
)

func TestTheReparentSeedTellsTheRootItStaysItsOwnTreeWithNoDispatchRead(t *testing.T) {
	t.Parallel()
	want := fmt.Sprintf("%s is now a child of %s in Dispatch, and it is a tree of its own in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can release it.",
		reparentedRoot, reparentParent, reparentRan, reparentParent) +
		fmt.Sprintf(" It runs under its own architect, and its work reaches the tree of %s only through that tree's own issues.", reparentParent)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("the re-parent seed called Dispatch: %s %s", req.Method, req.URL.Path)
		http.NotFound(w, req)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: client,
		handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	putOutboxIssue(t, pool, records, record.Issue{Key: reparentParent, Tree: reparentParent, Project: "LEGION", Title: "parent", Phase: phase.Planning,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "T", HandedOver: true, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	openTree(t, pool, "LEGION", reparentParent)
	putOutboxIssue(t, pool, records, record.Issue{Key: reparentedRoot, Tree: reparentedRoot, Project: "LEGION", Title: "a tree of its own",
		Phase: phase.Done, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "Z", HandedOver: true, TakenBack: true,
		ToldParent: reparentParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})

	seed := record.ReparentSeed{Parent: reparentParent, Tree: reparentParent, Ran: reparentRan}
	if err := runner.execute(context.Background(), mustOutboxRow(t, reparentedRoot, seed, time.Now())); err != nil {
		t.Fatalf("execute the re-parent seed: %v", err)
	}

	messages := reparentOutbox(t, pool, `select payload->>'body' from outbox where kind = 'dispatch_message' and issue = $1 order by id`, reparentedRoot)
	if len(messages) != 1 || messages[0] != want {
		t.Fatalf("the comments on %s = %q, want one reading %q", reparentedRoot, messages, want)
	}
	notices := childStatusNotices(t, pool, reparentParent)
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("the child-status notices to the tree of %s = %q, want one reading %q", reparentParent, notices, want)
	}

	if err := runner.execute(context.Background(), mustOutboxRow(t, reparentedRoot, seed, time.Now())); err != nil {
		t.Fatalf("execute the re-parent seed again: %v", err)
	}
	if again := reparentOutbox(t, pool, `select payload->>'body' from outbox where kind = 'dispatch_message' and issue = $1`, reparentedRoot); len(again) != 1 {
		t.Fatalf("the comments on %s after the same row again = %q, want the first alone", reparentedRoot, again)
	}
}

func reparentOutbox(t *testing.T, pool *store.Pool, query, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), query, issue)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", issue, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", issue, err)
	}
	return texts
}
