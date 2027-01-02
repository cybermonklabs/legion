package daemon

import (
	"context"
	"encoding/json"
	"fmt"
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

func endSessionRows(t *testing.T, w *workflowRuntime, key string) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'`, key).Scan(&n); err != nil {
		t.Fatalf("count the end_session rows of %s: %v", key, err)
	}
	return n
}

func TestAnUnprovenTodoChildIsReadAgainAndEntersOnTheMoveItsLogProves(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	childLog := []json.RawMessage{liveChildStatusEvent(2, "person", "todo", "status"), liveChildStatusEvent(3, "person", "done", "status"),
		liveChildStatusEvent(5, "person", "todo", "status"), liveChildStatusEvent(7, "person", "todo", "title")}
	until := time.Now().Add(time.Hour)
	lingeringRoot := record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Done, Generation: 1,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "A", HandedOver: true, LastDispatchSeq: 1, LingerUntil: &until,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	storedAtTwo := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", TodoMoveSeq: 2, LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	for _, tc := range []struct {
		name     string
		root     *record.Issue
		child    record.Issue
		log      []json.RawMessage
		event    intake.DispatchIssue
		listed   bool
		boot     bool
		reread   bool
		readmits bool
		move     int64
	}{
		{name: "a title edit at 7 shows todo on a closed child of a live tree, its todo at 5 withheld",
			child: record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
			event:  intake.DispatchIssue{Key: writeChild, Seq: 7, Type: "issue.updated", Status: "todo", Title: writeChild, Parent: writeRoot, Rank: "B", ResolvedRepo: "acme/widgets"},
			reread: true, readmits: true},
		{name: "the label at 7 hands over a todo child of a lingering tree whose row proves no move", root: &lingeringRoot,
			child: record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 6,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
			event: intake.DispatchIssue{Key: writeChild, Seq: 7, Type: "issue.updated", Status: "todo", Title: writeChild, Parent: writeRoot, Rank: "B",
				ResolvedRepo: "acme/widgets", HandedOver: true},
			listed: true, reread: true, readmits: true},
		{name: "a listing hands over a todo child of a live tree whose row proves no move",
			child: record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Planning,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 6,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
			listed: true},
		{name: "the issue reconcile lists at 7 a todo child of a lingering tree newly handed over, its row holding the move at 2 of an earlier todo period, its done at 3 and todo at 5 withheld",
			root: &lingeringRoot, child: storedAtTwo, listed: true, readmits: true},
		{name: "the boot lists at 7 a todo child of a lingering tree newly handed over, its row holding the move at 2 of an earlier todo period, its done at 3 and todo at 5 withheld",
			root: &lingeringRoot, child: storedAtTwo, listed: true, boot: true, readmits: true},
		{name: "the issue reconcile lists at 7 a todo child of a lingering tree newly handed over, its todo since its move at 2 uninterrupted",
			root: &lingeringRoot, child: storedAtTwo, listed: true, readmits: true, move: 2,
			log: []json.RawMessage{liveChildStatusEvent(2, "person", "todo", "status"), liveChildStatusEvent(7, "person", "todo", "title")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			log := tc.log
			if log == nil {
				log = childLog
			}
			w, client, logs := writeBoard(t, "todo", 7, log, nil)
			engine := workflow.New(w.records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				RereadIssue: w.wakeIssueReconcile}, slog.New(slog.NewJSONHandler(logs, nil)), workflowtest.Core)
			w.engine, w.admission = engine, admit.New(w.records, engine, 2, "CAPTURE", slog.New(slog.NewJSONHandler(logs, nil)))
			w.handlers = []intake.Handler{engine, w.admission}
			w.issueReconcileWake = make(chan struct{}, 1)
			if tc.root != nil {
				putOutboxIssue(t, w.pool, w.records, *tc.root)
			}
			putOutboxIssue(t, w.pool, w.records, tc.child)
			row := dispatch.Issue{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B", Parent: &parent,
				HandedOver: tc.listed, LastSeq: 7}
			client.issues = map[string]dispatch.Issue{writeChild: row}

			if tc.event.Key != "" {
				prepared, err := w.prepareIssueOn(ctx, tc.event, readIssue(t, w.pool, writeChild), true)
				if err != nil {
					t.Fatalf("prepare the event at 7 of %s: %v", writeChild, err)
				}
				if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(7), prepared, w.handlers...); err != nil {
					t.Fatalf("apply the event at 7 of %s: %v", writeChild, err)
				}
				got := readIssue(t, w.pool, writeChild)
				if got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 || got.Generation != tc.child.Generation {
					t.Fatalf("%s after its event at 7, which proves no move = generation %d, re-admitted at generation %d, sequence %d; want it at generation %d, re-admitted at no sequence",
						writeChild, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, tc.child.Generation)
				}
			}
			w.issueReconcileMu.Lock()
			asked := w.issueReconcileOwed.issues[writeChild]
			w.issueReconcileMu.Unlock()
			if asked != tc.reread {
				t.Fatalf("the issue reconcile owes %s = %v, want %v", writeChild, asked, tc.reread)
			}

			if err := w.reconcileTaskAdmission(ctx, []dispatch.IssueSummary{summaryOf(row)}, tc.boot); err != nil {
				t.Fatalf("the issue reconcile's read of %s: %v", writeChild, err)
			}
			if _, err := w.applyOwedAdmissionPass(ctx, "unproven-todo-"+tc.name, intake.OwedPass{Since: time.Now()}); err != nil {
				t.Fatalf("the admission pass after the listing of %s: %v", writeChild, err)
			}
			got := readIssue(t, w.pool, writeChild)
			if !tc.readmits {
				if got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 || got.Generation != tc.child.Generation {
					t.Fatalf("%s after a listing that hands it over in a live tree = generation %d, re-admitted at generation %d, sequence %d; want no re-admission as an orphan",
						writeChild, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq)
				}
				return
			}
			want := tc.move
			if want == 0 {
				want = 5
				if client.logReads[writeChild] == 0 {
					t.Fatalf("the listing at 7 of %s read no event log of it; want the read that proves which move opened its todo", writeChild)
				}
			}
			if got.Generation <= tc.child.Generation || got.ReadmittedGeneration != got.Generation || got.ReadmittedSeq != want || got.TodoMoveSeq != want {
				t.Fatalf("%s after the read again = generation %d, re-admitted at generation %d, sequence %d, move %d; want a new generation re-admitted at the move to todo at %d its log proves",
					writeChild, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq, want)
			}
			if want != 5 {
				return
			}
			ends := endSessionRows(t, w, writeChild)
			for _, stop := range []struct {
				seq, bySeq int64
				holds      bool
			}{{seq: 4, bySeq: 3}, {seq: 6, bySeq: 4, holds: true}} {
				if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", fmt.Sprintf("the-stop-at-%d", stop.seq), intake.StopReached{Issue: writeChild, By: "OTHER-1",
					Cause: record.StopBacklog, BySeq: stop.bySeq, Seq: stop.seq}, w.handlers...); err != nil {
					t.Fatalf("apply the stop at %d of %s: %v", stop.seq, writeChild, err)
				}
				got := readIssue(t, w.pool, writeChild)
				if held := got.StoppedBy == "OTHER-1"; held != stop.holds || !stop.holds && endSessionRows(t, w, writeChild) != ends {
					t.Fatalf("%s after a stop at %d, its run opened by the move at 5 = stopped by %q, %d end_session rows (%d before); want held %t, and no release by a stop sent before the move",
						writeChild, stop.seq, got.StoppedBy, endSessionRows(t, w, writeChild), ends, stop.holds)
				}
			}
		})
	}
}
