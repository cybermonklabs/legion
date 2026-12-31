package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func createdAtTodoLog(key, parent string, seq int64) []json.RawMessage {
	return []json.RawMessage{issueEvent(key, seq, "issue.created", dispatch.Actor{Kind: "user", ID: "a-person"},
		map[string]any{"key": key, "title": key, "status": "todo", "parent": parent, "rank": "B"})}
}

// TestAHandOverReadmitsAChildCreatedAtTodoOnItsCreation: X was created at todo, so no event moved it
// to todo and its record proves no move (TodoMoveSeq 0). Its tree's root lingers and hands X over.
// The hand-over proves from X's own event log the event that opened its todo, its creation or a move
// before the record, and re-admits X there, whether Dispatch already shows X handed over or the
// hand-over writes the label. A stop notice in the log after the record and up to the read leaves X
// as it stands, and the issue reconcile reads it again.
func TestAHandOverReadmitsAChildCreatedAtTodoOnItsCreation(t *testing.T) {
	t.Parallel()
	const root, child, source = "LEGION-217", "LEGION-218", "OTHER-3"
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	for _, tc := range []struct {
		name     string
		log      []json.RawMessage
		handed   bool
		recorded int64
		want     int64
	}{
		{name: "created at todo, Dispatch shows it handed over", log: createdAtTodoLog(child, root, 1), handed: true, recorded: 4, want: 1},
		{name: "created at todo, the hand-over writes its label", log: createdAtTodoLog(child, root, 1), recorded: 4, want: 1},
		{name: "moved back to todo before the record", recorded: 4, handed: true, want: 2, log: []json.RawMessage{
			issueEvent(child, 1, "issue.created", person, map[string]any{"key": child, "title": child, "status": "backlog", "parent": root, "rank": "B"}),
			nativeStatusMove(child, 2, person, "todo", map[string]any{"parent": root, "rank": "B"})}},
		{name: "control: a stop notice after the record and before the read", recorded: 2, handed: true, log: append(createdAtTodoLog(child, root, 1),
			issueEvent(child, 3, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": 20, "cause": "backlog"}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			until := time.Now().Add(-time.Hour)
			parent := root
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}, phase.Done); err != nil {
					return err
				}
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress",
					DispatchStatus: "todo", Rank: "B", LastDispatchSeq: tc.recorded}, phase.Planning); err != nil {
					return err
				}
				return records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1})
			}); err != nil {
				t.Fatalf("seed the hand-over: %v", err)
			}
			var reread []string
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				RereadIssue: func(key string) { reread = append(reread, key) }}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			client := &outboxDispatch{issue: dispatch.Issue{Key: child, Project: "LEGION", Title: child, Status: "todo", HandedOver: tc.handed, Parent: &parent,
				Rank: "B", LastSeq: 4}, events: tc.log}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", projectID: "legion", log: quietLogger(), now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
			runner := &outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(),
				prepareHandover: w.prepareHandover, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run the hand-over: %v", err)
			}
			if wrote := len(client.handOvers) == 1; wrote == tc.handed {
				t.Fatalf("premise: the outbox wrote hand-overs %v to a child Dispatch shows handed over: %t", client.handOvers, tc.handed)
			}
			got := readIssue(t, pool, child)
			if tc.want == 0 {
				if got.Tree != root || got.Generation != 1 || got.ReadmittedSeq != 0 || !slices.Equal(reread, []string{child}) {
					t.Fatalf("%s with a stop notice at 3 after its record at 2 = tree %s, generation %d, re-admitted at %d, re-reads asked %v; "+
						"want it in its old tree at generation 1 and one re-read", child, got.Tree, got.Generation, got.ReadmittedSeq, reread)
				}
				return
			}
			if got.Tree != child || got.Generation != 2 || got.ReadmittedSeq != tc.want {
				t.Fatalf("%s after its hand-over = tree %s, generation %d, re-admitted at %d; want its own tree at generation 2, re-admitted at %d, the event that opened its todo",
					child, got.Tree, got.Generation, got.ReadmittedSeq, tc.want)
			}
		})
	}
}

// TestATodoMoveIsTheCreationOfAnIssueCreatedAtTodo: an issue created at todo records its creation as
// the move that opened its todo, so its record proves a move without an event that changes its status.
func TestATodoMoveIsTheCreationOfAnIssueCreatedAtTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		want   int64
	}{
		{name: "created at todo", status: "todo", want: 5},
		{name: "control: created in the backlog", status: "backlog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := issueEvent("LEGION-219", 5, "issue.created", dispatch.Actor{Kind: "user", ID: "a-person"},
				map[string]any{"key": "LEGION-219", "title": "LEGION-219", "status": tc.status, "rank": "B"})
			fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-219", raw)
			if err != nil {
				t.Fatal(err)
			}
			issue, ok := fact.(intake.DispatchIssue)
			if !ok {
				t.Fatalf("decoded %T, want an issue event", fact)
			}
			if got := issue.TodoMove(); got != tc.want {
				t.Fatalf("the todo move of LEGION-219 created at %s at 5 = %d, want %d", tc.status, got, tc.want)
			}
			issue.Listed = true
			if got := issue.TodoMove(); got != 0 {
				t.Fatalf("the todo move of a listing of LEGION-219 = %d, want 0: a listing proves no move", got)
			}
		})
	}
}
