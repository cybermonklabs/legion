package daemon

import (
	"context"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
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
	reparentDoc    = "artifact-208"
	reparentRan    = "it ran as a tree of its own"
)

func TestTheReparentSeedTellsTheRootItStaysItsOwnTreeWithNoDispatchRead(t *testing.T) {
	t.Parallel()
	for _, maker := range whoMakers() {
		t.Run(maker.name, func(t *testing.T) {
			t.Parallel()
			assertReparentSeedLeavesItsOwnTree(t, maker, reparentParent)
		})
	}
}

func TestTheReparentSeedTellsTheNewParentTreeRootOnce(t *testing.T) {
	t.Parallel()
	assertReparentSeedLeavesItsOwnTree(t, whoMakers()[0], "LEGION-207")
}

func assertReparentSeedLeavesItsOwnTree(t *testing.T, maker whoMaker, tree string) {
	t.Helper()
	want := fmt.Sprintf("%s is now a child of %s in Dispatch, and it is a tree of its own in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can release it.",
		reparentedRoot, reparentParent, reparentRan, tree) +
		fmt.Sprintf(" It runs under its own architect, and its work reaches the tree of %s only through that tree's own issues.", tree)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	board := newArchivedFixtureBoard()
	board.add("GET /api/v2/issues/"+reparentParent, map[string]any{
		"key": reparentParent, "status": "in_progress", "labels": []string{"legion"}, "primary_artifact_id": reparentDoc,
	})
	approval := maker.shown("approved", 7, 7)
	approval["seq"], approval["at"] = 9, basisAt(9).Format(time.RFC3339Nano)
	board.add("GET /api/v2/artifacts/"+reparentDoc, map[string]any{"id": reparentDoc, "issue_key": reparentParent, "primary": true, "approval": approval})
	requirement := dispatch.DocumentBlock{ID: "r1", Type: dispatch.RequirementBlockType, Attributes: map[string]string{}, Text: "**R1.** The first requirement."}
	board.add("GET /api/v2/artifacts/"+reparentDoc+"/versions/7", fixtureVersionBlocks(7, []dispatch.DocumentBlock{requirement}))
	server := httptest.NewServer(board)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	wantApproval := maker.approval(7, 7)
	wantApproval.IssueKey = reparentParent
	if got, err := client.Approval(t.Context(), reparentDoc); err != nil || got.IssueKey != wantApproval.IssueKey ||
		got.State != wantApproval.State || got.LatestVersion != wantApproval.LatestVersion || got.By != wantApproval.By ||
		!reflect.DeepEqual(got.Version, wantApproval.Version) || !reflect.DeepEqual(got.Kind, wantApproval.Kind) ||
		!reflect.DeepEqual(got.CarriesVersion, wantApproval.CarriesVersion) {
		t.Fatalf("read the archived parent approval from the fixture: %+v, %v; want %+v", got, err, wantApproval)
	}
	if blocks, err := client.VersionBlocks(t.Context(), reparentDoc, 7); err != nil || !reflect.DeepEqual(blocks, []dispatch.DocumentBlock{requirement}) {
		t.Fatalf("read the archived v7 requirement from the fixture: %+v, %v; want %+v", blocks, err, requirement)
	}
	before := board.callCount()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: client,
		handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	parent := record.Issue{Key: reparentParent, Tree: tree, Project: "LEGION", Title: "parent", Phase: phase.Planning,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "T", HandedOver: true, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if tree != reparentParent {
		root := parent
		root.Key, root.Title = tree, "parent's tree root"
		putOutboxIssue(t, pool, records, root)
		parent.Parent = new(tree)
	}
	putOutboxIssue(t, pool, records, parent)
	openTree(t, pool, "LEGION", tree)
	putOutboxIssue(t, pool, records, record.Issue{Key: reparentedRoot, Tree: reparentedRoot, Project: "LEGION", Title: "a tree of its own",
		Phase: phase.Done, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "Z", HandedOver: true, TakenBack: true,
		ToldParent: reparentParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})

	seed := record.ReparentSeed{Parent: reparentParent, Tree: tree, Ran: reparentRan}
	row := mustOutboxRow(t, reparentedRoot, seed, time.Now())
	for _, delivery := range []string{"first delivery", "replay"} {
		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("execute the re-parent seed on %s: %v", delivery, err)
		}
		if calls := board.callsSince(before); len(calls) != 0 {
			t.Fatalf("the re-parent seed called Dispatch: %v", calls)
		}
		messages := reparentOutbox(t, pool, `select payload->>'body' from outbox where kind = 'dispatch_message' and issue = $1 order by id`, reparentedRoot)
		if !slices.Equal(messages, []string{want}) {
			t.Fatalf("the comments on %s after %s = %q, want one reading %q", reparentedRoot, delivery, messages, want)
		}
		notices := childStatusNotices(t, pool, tree)
		if !slices.Equal(notices, []string{want}) {
			t.Fatalf("the child-status notices to the tree of %s after %s = %q, want one reading %q", tree, delivery, notices, want)
		}
		if tree != reparentParent {
			if direct := childStatusNotices(t, pool, reparentParent); len(direct) != 0 {
				t.Fatalf("the immediate parent %s got child-status notices %q, want the notice to its tree root alone", reparentParent, direct)
			}
		}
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
