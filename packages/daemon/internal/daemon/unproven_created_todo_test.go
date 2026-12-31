package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAListingHandsOverAChildCreatedAtTodoOnItsCreation(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	created := func(status string) json.RawMessage {
		return issueEvent(writeChild, 1, "issue.created", person, map[string]any{"key": writeChild, "title": writeChild, "status": status,
			"parent": writeRoot, "rank": "B", "resolved_repo": "acme/widgets", "external_links": []any{}})
	}
	for _, tc := range []struct {
		name     string
		log      []json.RawMessage
		stranded bool
		want     int64
	}{
		{name: "a child of a lingering tree created at todo at 1, labelled at 7", want: 1,
			log: []json.RawMessage{created("todo"), liveChildStatusEvent(7, "person", "todo", "labels")}},
		{name: "control: a child of a lingering tree created in the backlog at 1, moved to todo at 3, labelled at 7", want: 3,
			log: []json.RawMessage{created("backlog"), liveChildStatusEvent(3, "person", "todo", "status"), liveChildStatusEvent(7, "person", "todo", "labels")}},
		{name: "a done child of a live tree already handed over, todo since its creation at 1, retitled at 7", stranded: true,
			log: []json.RawMessage{created("todo"), liveChildStatusEvent(7, "person", "todo", "title")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, client, logs := writeBoard(t, "todo", 7, tc.log, nil)
			engine := workflow.New(w.records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				RereadIssue: w.wakeIssueReconcile}, slog.New(slog.NewJSONHandler(logs, nil)), workflowtest.Core)
			w.engine, w.admission = engine, admit.New(w.records, engine, 2, "CAPTURE", slog.New(slog.NewJSONHandler(logs, nil)))
			w.handlers = []intake.Handler{engine, w.admission}
			w.issueReconcileWake = make(chan struct{}, 1)
			if !tc.stranded {
				until := time.Now().Add(time.Hour)
				putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Done,
					Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "A", HandedOver: true, LastDispatchSeq: 1, LingerUntil: &until,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			}
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: tc.stranded, LastDispatchSeq: 6,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			putOutboxIssue(t, w.pool, w.records, child)
			row := dispatch.Issue{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B", Parent: &parent,
				HandedOver: true, LastSeq: 7}
			client.issues = map[string]dispatch.Issue{writeChild: row}

			if err := w.reconcileTaskAdmission(ctx, []dispatch.IssueSummary{summaryOf(row)}, false); err != nil {
				t.Fatalf("the issue reconcile's read of %s: %v", writeChild, err)
			}
			if _, err := w.applyOwedAdmissionPass(ctx, "created-todo-"+tc.name, intake.OwedPass{Since: time.Now()}); err != nil {
				t.Fatalf("the admission pass after the listing of %s: %v", writeChild, err)
			}
			got := readIssue(t, w.pool, writeChild)
			if client.logReads[writeChild] == 0 {
				t.Fatalf("the listing at 7 of %s read no event log of it; want the read that proves which event opened its todo", writeChild)
			}
			if tc.stranded {
				if got.Generation != child.Generation || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 || got.TodoMoveSeq != 0 {
					t.Fatalf("%s after a listing at 7 of a done child of a live tree, todo since its creation at 1, its record proving no move = generation %d, re-admitted at generation %d, sequence %d, move %d; "+
						"want it left at generation %d with no move: its creation opened the todo period its finished generation ran in",
						writeChild, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq, child.Generation)
				}
				return
			}
			if got.Generation != child.Generation+1 || got.ReadmittedGeneration != got.Generation || got.ReadmittedSeq != tc.want || got.TodoMoveSeq != tc.want {
				t.Fatalf("%s after a listing at 7 that hands it over, its record proving no move = generation %d, re-admitted at generation %d, sequence %d, move %d; "+
					"want generation %d, re-admitted at the event at %d that opened its todo",
					writeChild, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq, child.Generation+1, tc.want)
			}
		})
	}
}
