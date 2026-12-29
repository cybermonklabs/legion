package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAChildReopenProofCannotCrossItsParentTaskBinding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const resultID = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	const commit = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	history := []json.RawMessage{
		nativeStatusMove(writeChild, 1, person, "backlog", map[string]any{"parent": writeRoot, "rank": "B"}),
		issueEvent(writeChild, 2, "issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)},
			map[string]any{"key": writeChild, "title": writeChild, "parent": writeRoot, "status": "done", "rank": "B",
				"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "closed_at": closedAt,
				"close": map[string]string{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}}),
		issueEvent(writeChild, 3, "result.recorded", person, map[string]any{
			"issue": writeChild, "check_issue": writeChild, "result_id": resultID,
			"check_block_id": "verify-doc", "verdict": "fail", "commit_sha": commit}),
		nativeStatusMove(writeChild, 4, person, "todo", map[string]any{"parent": writeRoot, "rank": "B",
			"changed": []string{"status", "closed_at"}, "closed_at": nil}),
	}
	w, _, _ := writeBoard(t, "todo", 4, history, nil)
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
		Rank: "B", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	actor := record.StopActorOf(person.Kind, person.ID, false)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStoppedBy(ctx, tx, []string{writeChild}, writeChild, actor); err != nil {
			return err
		}
		_, err := records.HoldStopSeq(ctx, tx, writeChild, writeChild, 1)
		return err
	})
	captured := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Revision: 4, Open: true, Labeled: true, Status: "todo",
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"},
		People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: 4,
			Changed: &dispatch.WorkflowPeopleSource{EventID: 1004, Sequence: 4, At: closedAt.Add(2 * time.Second), Actor: person}}}}
	served := captured
	board := &racingRecoveryBoard{nativeRecoveryBoard: &nativeRecoveryBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1004: history[3]}},
		log:             map[string][]json.RawMessage{writeChild: history}, snapshot: &served}}
	w.dispatch = board
	queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &served},
		func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	queue.life, queue.ready = life, make(chan struct{})
	queue.lifecycleHandlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life

	local := readIssue(t, w.pool, writeChild)
	if local == nil {
		t.Fatal("the bound child is not recorded")
	}
	proof, err := intake.ReadTaskChildReopen(ctx, board.IssueEvent, board.EventsPage, captured, *local)
	if err != nil || proof == nil {
		t.Fatalf("the current binding has no readable reopen proof: proof=%+v error=%v", proof, err)
	}
	if proof.Hint.Event != 1004 || proof.Hint.Revision != 4 || !proof.Change.Reopened || proof.Issue.Parent != writeRoot ||
		len(proof.Failures) != 1 || len(proof.Retractions) != 0 || !proof.Matches(*local) {
		t.Fatalf("the current binding's reopen proof = %+v, want todo 4 with one failure and the unchanged local identity", proof)
	}
	failure := proof.Failures[0].Result()
	if failure.Key != writeChild || failure.Seq != 3 || failure.ResultID != resultID || failure.Check != "verify-doc" ||
		failure.Commit != commit || failure.Verdict != "fail" || !failure.RecordedAt.Equal(closedAt.Add(time.Second)) ||
		!proof.Failures[0].Matches(*local, failure) {
		t.Fatalf("the verified closed period's failure = %+v, want the exact own-check result at revision 3", failure)
	}
	for _, field := range []string{"issue", "parent", "parentless", "tree", "generation", "project"} {
		changed := *local
		switch field {
		case "issue":
			changed.Key = "CAPTURE-872"
		case "parent":
			other := "CAPTURE-872"
			changed.Parent = &other
		case "parentless":
			changed.Parent = nil
		case "tree":
			changed.Tree = "CAPTURE-872"
		case "generation":
			changed.Generation = 3
		case "project":
			changed.Project = "OTHER"
		}
		if proof.Matches(changed) || proof.Failures[0].Matches(changed, failure) {
			t.Errorf("the reopen or result proof accepts a changed local %s: %+v", field, changed)
		}
	}
	spent := *local
	spent.LastDispatchSeq = 4
	if proof.Matches(spent) {
		t.Error("the reopen proof accepts a child whose cursor already consumed todo 4")
	}

	defects := func() []record.Defect {
		t.Helper()
		rows, err := store.ReadOnly(ctx, w.pool, "read retained child failures", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
			return w.records.Defects(ctx, tx, writeChild)
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	effects := func() (starts, notices int) {
		t.Helper()
		if err := w.pool.QueryRow(ctx, `select
			count(*) filter (where kind = 'supervise' and payload->>'op' = 'start'),
			count(*) filter (where kind in ('notice', 'controller_notice'))
			from outbox where issue in ($1, $2)`, writeChild, writeRoot).Scan(&starts, &notices); err != nil {
			t.Fatal(err)
		}
		return starts, notices
	}
	held := func(when string) {
		t.Helper()
		got := readIssue(t, w.pool, writeChild)
		var stoppedActor string
		if err := w.pool.QueryRow(ctx, `select stop_actor from issues where key = $1`, writeChild).Scan(&stoppedActor); err != nil {
			t.Fatal(err)
		}
		if got == nil || got.Tree != writeRoot || got.Parent == nil || *got.Parent != writeRoot || got.Project != "CAPTURE" ||
			got.Generation != 2 || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 || got.TodoMoveSeq != 0 ||
			got.LastDispatchSeq != 2 || got.StoppedBy != writeChild || got.StopSeq != 1 || stoppedActor != actor ||
			got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != record.DoneStatus ||
			got.ClosedOnChecksAt == nil || !got.ClosedOnChecksAt.Equal(closedAt) {
			t.Fatalf("%s changed the held child's identity, custody or applied boundary: issue=%+v actor=%q", when, got, stoppedActor)
		}
		if kept := defects(); len(kept) != 0 {
			t.Fatalf("%s retained the old binding's failure: %+v", when, kept)
		}
		if starts, notices := effects(); starts != 0 || notices != 0 {
			t.Fatalf("%s queued %d durable start requests and %d notices, want neither", when, starts, notices)
		}
		ids := []string{intake.DispatchEventID(1002), intake.DispatchEventID(1003), intake.DispatchEventID(1004)}
		marks, err := intake.Applied(ctx, w.pool, "dispatch", ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			if marks[id] {
				t.Fatalf("%s consumed closed-period event %s before the current binding authorized recovery", when, id)
			}
		}
	}
	held("before the binding changes")
	board.during = func() {
		served.Parent = &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/rebound"}
	}
	hint := intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1004, Revision: 4, Lifecycle: true}
	if err := queue.reconcile(ctx, hint); !errors.Is(err, errTaskChildBindingChanged) {
		t.Fatalf("the parent-task binding change returned %v, want the stale-binding retry", err)
	}
	if board.during != nil || captured.Parent.TaskKey != "default/child" || served.Parent.Issue != writeRoot || served.Parent.TaskKey != "default/rebound" {
		t.Fatal("the history read did not replace only the served parent-task reference")
	}
	held("after the history read changes Parent.TaskKey")
	served.Parent = &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}
	board.during = func() {
		served.Parent = &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/rebound"}
	}
	if err := queue.reconcile(ctx, hint); !errors.Is(err, errTaskChildBindingChanged) {
		t.Fatalf("retrying the changed binding returned %v, want the stale-binding retry", err)
	}
	held("after retrying the changed binding")

	served.Parent = &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}
	if err := queue.reconcile(ctx, hint); err != nil {
		t.Fatalf("the restored current binding did not recover the same authorized todo: %v", err)
	}
	readmitted := func() {
		t.Helper()
		got := readIssue(t, w.pool, writeChild)
		var stoppedActor string
		if err := w.pool.QueryRow(ctx, `select stop_actor from issues where key = $1`, writeChild).Scan(&stoppedActor); err != nil {
			t.Fatal(err)
		}
		if got == nil || got.Parent == nil || *got.Parent != writeRoot || got.Tree != writeRoot || got.Project != "CAPTURE" ||
			got.Generation != 3 || got.ReadmittedGeneration != 3 || got.ReadmittedSeq != 4 || got.LastDispatchSeq != 4 ||
			got.StoppedBy != "" || got.StopSeq != 0 || stoppedActor != "" || !record.InWorkflow(*got) {
			t.Fatalf("the current binding did not re-enter once on todo 4 with custody cleared: issue=%+v actor=%q", got, stoppedActor)
		}
		kept := defects()
		if len(kept) != 1 || kept[0].Kind != record.DefectKindCheck || kept[0].Result != resultID || kept[0].Check != "verify-doc" ||
			kept[0].Head != commit || !kept[0].ReportedAt.Equal(closedAt.Add(time.Second)) || !kept[0].Open() ||
			kept[0].Generation != 2 || kept[0].CarriedBy != 3 {
			t.Fatalf("the current binding did not carry only its exact closed-period failure into generation 3: %+v", kept)
		}
		if notices := noticesIn(t, w.pool, "outbox", writeChild, "child-status"); len(notices) != 1 {
			t.Fatalf("the current binding queued %d re-entry notices, want one: %+v", len(notices), notices)
		}
		id := intake.DispatchEventID(1004)
		marks, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
		if err != nil || !marks[id] {
			t.Fatalf("the current binding's todo 4 processed mark = %t, error %v; want the original event consumed", marks[id], err)
		}
	}
	readmitted()
	starts, notices := effects()
	if err := queue.reconcile(ctx, hint); err != nil {
		t.Fatalf("retrying the applied current binding: %v", err)
	}
	readmitted()
	if gotStarts, gotNotices := effects(); gotStarts != starts || gotNotices != notices {
		t.Fatalf("retrying the current binding changed durable start requests from %d to %d or notices from %d to %d",
			starts, gotStarts, notices, gotNotices)
	}
}
