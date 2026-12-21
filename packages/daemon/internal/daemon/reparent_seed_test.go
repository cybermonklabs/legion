package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func TestAQueuedReparentNoticeSurvivesWithoutReadingApproval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	putOutboxIssue(t, pool, records, record.Issue{Key: reparentedRoot, Tree: reparentedRoot, Project: "LEGION", Title: "a tree of its own",
		Phase: phase.Done, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "Z", HandedOver: true, TakenBack: true,
		ToldParent: reparentParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	wrongParent := mustOutboxRow(t, reparentedRoot, record.ReparentSeed{Parent: "LEGION-701", Tree: "LEGION-701", Ran: reparentRan}, time.Now())
	wrongParent.ID = 51
	if err := runner.execute(ctx, wrongParent); err != nil {
		t.Fatal(err)
	}
	const query = `select payload->>'body' from outbox where kind = 'dispatch_message' and issue = $1 order by id`
	if got := reparentOutbox(t, pool, query, reparentedRoot); len(got) != 0 {
		t.Fatalf("the superseded seed told %q", got)
	}
	seed := mustOutboxRow(t, reparentedRoot, record.ReparentSeed{Parent: reparentParent, Tree: reparentParent, Ran: reparentRan}, time.Now())
	seed.ID = 52
	for range 2 {
		if err := runner.execute(ctx, seed); err != nil {
			t.Fatalf("deliver the older queued reparent notice: %v", err)
		}
	}
	messages := reparentOutbox(t, pool, query, reparentedRoot)
	if len(messages) != 1 || !strings.Contains(messages[0], "it stays a tree of its own in Legion") {
		t.Fatalf("moved root messages = %q, want one stating that it stays a tree of its own", messages)
	}
	notices := childStatusNotices(t, pool, reparentParent)
	if len(notices) != 1 || notices[0] != messages[0] {
		t.Fatalf("the new parent's architect got %q, want the same notice once", notices)
	}
}

func reparentOutbox(t *testing.T, pool *store.Pool, query, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, issue)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", issue, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", issue, err)
	}
	return texts
}
