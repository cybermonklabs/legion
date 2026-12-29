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

const (
	missedReopenFirstResult  = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	missedReopenSecondResult = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
	missedReopenHead         = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
)

func missedReopenAt(seq int64) time.Time {
	return time.Date(2026, 10, 23, 17, 0, int(seq), 0, time.UTC)
}

func missedReopenClose(seq int64) json.RawMessage {
	return issueEvent(writeChild, seq, "issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)},
		map[string]any{"key": writeChild, "title": writeChild, "parent": writeRoot, "status": record.DoneStatus, "rank": "B",
			"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "closed_at": missedReopenAt(seq),
			"close": map[string]string{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}})
}

func missedReopenFailure(seq int64, result string) json.RawMessage {
	return issueEvent(writeChild, seq, "result.recorded", listedProofPerson, map[string]any{
		"issue": writeChild, "check_issue": writeChild, "result_id": result,
		"check_block_id": "verify-doc", "verdict": "fail", "commit_sha": missedReopenHead})
}

func missedReopenTodo(seq int64) json.RawMessage {
	return nativeStatusMove(writeChild, seq, listedProofPerson, "todo", map[string]any{"parent": writeRoot, "rank": "B",
		"changed": []string{"status", "closed_at"}, "closed_at": nil})
}

type missedReopenRig struct {
	t      *testing.T
	w      *workflowRuntime
	queue  *taskIssueQueue
	board  *racingRecoveryBoard
	served *dispatch.WorkflowSnapshot
}

func newMissedReopenRig(t *testing.T, todo int64, later ...json.RawMessage) missedReopenRig {
	t.Helper()
	history := append([]json.RawMessage{
		nativeStatusMove(writeChild, 1, listedProofPerson, "backlog", map[string]any{"parent": writeRoot, "rank": "B"}),
		missedReopenClose(2),
		missedReopenFailure(3, missedReopenFirstResult),
		missedReopenTodo(4),
		listedProofNotice(5, 9),
	}, later...)
	revision := int64(len(history))
	w, _, _ := writeBoard(t, "todo", revision, history, nil)
	parent, closedAt := writeRoot, missedReopenAt(2)
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
		Rank: "B", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	served := &dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Revision: revision, Open: true, Labeled: true, Status: "todo",
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"},
		People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: revision,
			Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + todo, Sequence: todo, At: missedReopenAt(todo), Actor: listedProofPerson}}}}
	events := make(map[int64]json.RawMessage, len(history))
	for i, raw := range history {
		events[1001+int64(i)] = raw
	}
	board := &racingRecoveryBoard{nativeRecoveryBoard: &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: events},
		log: map[string][]json.RawMessage{writeChild: history}, snapshot: served}}
	w.dispatch = board
	queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: served},
		func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready = life, make(chan struct{})
	queue.lifecycleHandlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return missedReopenRig{t: t, w: w, queue: queue, board: board, served: served}
}

func (r missedReopenRig) defects() []record.Defect {
	r.t.Helper()
	rows, err := store.ReadOnly(r.t.Context(), r.w.pool, "read the retained failures of "+writeChild, func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return r.w.records.Defects(ctx, tx, writeChild)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r missedReopenRig) receipt() int64 {
	r.t.Helper()
	seen, err := store.ReadOnly(r.t.Context(), r.w.pool, "read the receipts of "+writeChild, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
		return record.NewStore().StopsSeen(ctx, tx, writeChild)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return seen[listedProofSource].BySeq
}

func (r missedReopenRig) processed(seq int64) bool {
	r.t.Helper()
	id := intake.DispatchEventID(1000 + seq)
	taken, err := intake.Applied(r.t.Context(), r.w.pool, "dispatch", []string{id})
	if err != nil {
		r.t.Fatal(err)
	}
	return taken[id]
}

func (r missedReopenRig) state() string {
	r.t.Helper()
	var state string
	if err := r.w.pool.QueryRow(r.t.Context(), `select jsonb_build_object(
		'issue', (select to_jsonb(i) from issues i where key = $1),
		'defects', (select jsonb_agg(to_jsonb(d) order by id) from defects d where issue = $1),
		'receipts', (select jsonb_agg(to_jsonb(s) order by by_key) from issue_stops_seen s where issue = $1),
		'outbox', (select jsonb_agg(to_jsonb(o) order by id) from outbox o where issue in ($1, $2))
	)::text`, writeChild, writeRoot).Scan(&state); err != nil {
		r.t.Fatal(err)
	}
	return state
}

type missedReopenDefect struct {
	result         string
	seq            int64
	found, carried uint64
}

func (r missedReopenRig) requireFailures(want ...missedReopenDefect) {
	r.t.Helper()
	kept := r.defects()
	if len(kept) != len(want) {
		r.t.Fatalf("the retained failures of %s = %+v, want %+v", writeChild, kept, want)
	}
	for i, defect := range kept {
		if defect.Kind != record.DefectKindCheck || defect.Result != want[i].result || defect.Check != "verify-doc" ||
			defect.Head != missedReopenHead || !defect.ReportedAt.Equal(missedReopenAt(want[i].seq)) || !defect.Open() ||
			defect.Generation != want[i].found || defect.CarriedBy != want[i].carried {
			r.t.Fatalf("retained failure %d of %s = %+v, want %+v at head %s", i, writeChild, defect, want[i], missedReopenHead)
		}
	}
}

func (r missedReopenRig) requireHeld() {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, writeChild)
	if got.Generation != 3 || got.ReadmittedGeneration != 3 || got.ReadmittedSeq != 4 || got.StoppedBy != listedProofSource ||
		got.StopSeq != 5 || r.receipt() != 9 || !r.processed(4) || !r.processed(5) {
		r.t.Fatalf("%s = generation %d, re-admitted in %d at %d, stopped by %q at %d, receipt %d, todo processed %t, stop processed %t; "+
			"want generation 3 opened by its todo at 4 and held by %s at 5, receipt 9, both events processed",
			writeChild, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, r.receipt(),
			r.processed(4), r.processed(5), listedProofSource)
	}
}

func TestAMissedReopenKeepsItsClosedPeriodBeforeTheStopThatFollowsIt(t *testing.T) {
	t.Parallel()
	title := intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1006, Revision: 6}
	notice := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5}
	bound := &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}
	rebinds := func(r missedReopenRig) {
		r.board.during = func() {
			r.served.Parent = &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/rebound"}
		}
	}
	first := []missedReopenDefect{{result: missedReopenFirstResult, seq: 3, found: 2, carried: 3}}
	for _, tc := range []struct {
		name     string
		read     intake.IssueHint
		block    func(missedReopenRig)
		unblock  func(missedReopenRig)
		want     error
		failures []missedReopenDefect
	}{
		{name: "a later edit finds the todo and the stop", read: title, failures: first},
		{name: "the stop's own notice finds the todo", read: notice, failures: first},
		{name: "the parent task changes while a later edit reads the closed period", read: title, want: errTaskChildBindingChanged,
			block: rebinds, unblock: func(r missedReopenRig) { r.served.Parent = bound }, failures: first},
		{name: "the parent task changes while a later edit reads a closed period with no failure", read: title, want: errTaskChildBindingChanged,
			block: func(r missedReopenRig) {
				edit := nativeStatusMove(writeChild, 3, listedProofPerson, record.DoneStatus,
					map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"title"}})
				r.board.log[writeChild][2], r.board.events[1003] = edit, edit
				rebinds(r)
			},
			unblock: func(r missedReopenRig) { r.served.Parent = bound }},
		{name: "Dispatch shows the child under another parent", read: title, want: errTaskChildBindingChanged,
			block: func(r missedReopenRig) {
				r.served.Parent = &dispatch.WorkflowTaskReference{Issue: "CAPTURE-872", TaskKey: "default/child"}
			},
			unblock: func(r missedReopenRig) { r.served.Parent = bound }, failures: first},
		{name: "the todo is processed but left the child closed", read: title, failures: first,
			block: func(r missedReopenRig) {
				if _, err := r.w.pool.Exec(r.t.Context(), `insert into processed_events (source, event_id) values ('dispatch', $1)`,
					intake.DispatchEventID(1004)); err != nil {
					r.t.Fatal(err)
				}
			},
			unblock: func(r missedReopenRig) {
				if _, err := r.w.pool.Exec(r.t.Context(), `delete from processed_events where source = 'dispatch' and event_id = $1`,
					intake.DispatchEventID(1004)); err != nil {
					r.t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMissedReopenRig(t, 4, nativeStatusMove(writeChild, 6, listedProofPerson, "todo",
				map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"title"}}))
			read := tc.read
			if tc.block != nil {
				tc.block(r)
				before, marked := r.state(), r.processed(4)
				if err := r.queue.reconcile(t.Context(), read); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
					t.Fatalf("the read of a todo that cannot settle returned %v, want an error to retry (%v)", err, tc.want)
				}
				if r.state() != before || r.processed(4) != marked || r.processed(5) {
					t.Fatalf("the unsettled todo at 4 changed %s: %t, its processed mark went from %t to %t and the stop after it is processed: %t; want nothing taken",
						writeChild, r.state() != before, marked, r.processed(4), r.processed(5))
				}
				tc.unblock(r)
				read = intake.IssueHint{Issue: writeChild, Revision: read.Revision, Reload: true}
			}
			if err := r.queue.reconcile(t.Context(), read); err != nil {
				t.Fatalf("the read of %+v: %v", read, err)
			}
			r.requireHeld()
			r.requireFailures(tc.failures...)
			var starts int
			if err := r.w.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
				writeChild).Scan(&starts); err != nil {
				t.Fatal(err)
			}
			if starts != 0 {
				t.Fatalf("%s, held before any start, owes %d starts; want none", writeChild, starts)
			}
			settled := r.state()
			for _, again := range []intake.IssueHint{nativeLifecycleHint(writeChild, 4), notice, title} {
				if err := r.queue.reconcile(t.Context(), again); err != nil {
					t.Fatalf("the repeated read of %+v: %v", again, err)
				}
				if after := r.state(); after != settled {
					t.Fatalf("the repeated read of %+v changed the settled child:\n%s\nwant\n%s", again, after, settled)
				}
			}
		})
	}
}

func TestAMissedReopenAfterAStopKeepsEachClosedPeriod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read intake.IssueHint
	}{
		{name: "a later edit finds both todos and the stop", read: intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1009, Revision: 9}},
		{name: "the stop's own notice arrives after the second todo",
			read: intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMissedReopenRig(t, 8, missedReopenClose(6), missedReopenFailure(7, missedReopenSecondResult), missedReopenTodo(8),
				nativeStatusMove(writeChild, 9, listedProofPerson, "todo", map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"title"}}))
			if err := r.queue.reconcile(t.Context(), tc.read); err != nil {
				t.Fatalf("the read of %+v: %v", tc.read, err)
			}
			got := readIssue(t, r.w.pool, writeChild)
			if got.Generation != 4 || got.ReadmittedSeq != 8 || got.StoppedBy != "" || r.receipt() != 9 ||
				!r.processed(4) || !r.processed(5) || !r.processed(8) {
				t.Fatalf("%s = generation %d, re-admitted at %d, stopped by %q, receipt %d, processed 4 %t, 5 %t, 8 %t; "+
					"want the run its todo at 4 opened stopped at 5, and generation 4 opened by its todo at 8",
					writeChild, got.Generation, got.ReadmittedSeq, got.StoppedBy, r.receipt(), r.processed(4), r.processed(5), r.processed(8))
			}
			r.requireFailures(missedReopenDefect{result: missedReopenFirstResult, seq: 3, found: 2, carried: 3},
				missedReopenDefect{result: missedReopenSecondResult, seq: 7, found: 3, carried: 4})
		})
	}
}

func TestAMissedReopenKeepsNoFailureThatDispatchRetractedAfterIt(t *testing.T) {
	t.Parallel()
	r := newMissedReopenRig(t, 4,
		issueEvent(writeChild, 6, "result.retracted", listedProofPerson, map[string]any{"issue": writeChild, "check_issue": writeChild,
			"result_id": missedReopenFirstResult, "check_block_id": "verify-doc", "commit_sha": missedReopenHead}),
		nativeStatusMove(writeChild, 7, listedProofPerson, "todo", map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"title"}}))
	if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1007, Revision: 7}); err != nil {
		t.Fatalf("the read of the title edit at 7: %v", err)
	}
	r.requireHeld()
	r.requireFailures()
}

func TestAMissedTodoReopensAClosedChildOnlyForTheStopAfterIt(t *testing.T) {
	t.Parallel()
	session := dispatch.Actor{Kind: "session", ID: "ses-other"}
	title := func(seq int64, status string) json.RawMessage {
		return listedProofMove(seq, listedProofPerson, status, false, "title")
	}
	todo := listedProofMove(5, listedProofPerson, "todo", false)
	for _, tc := range []struct {
		name     string
		later    []json.RawMessage
		read     int64
		shown    string
		held     bool
		reopened bool
	}{
		{name: "the stop follows the edit that is read", read: 6, shown: "todo", reopened: true,
			later: []json.RawMessage{title(4, record.DoneStatus), todo, title(6, "todo"), listedProofNotice(7, 9)}},
		{name: "a park follows the stop", read: 8, shown: "backlog", reopened: true,
			later: []json.RawMessage{title(4, record.DoneStatus), todo, listedProofNotice(6, 9),
				listedProofMove(7, listedProofPerson, "backlog", false), title(8, "backlog")}},
		{name: "control: the only stop is before the todo", read: 7, shown: "todo",
			later: []json.RawMessage{listedProofNotice(4, 9), todo, title(6, "todo"), title(7, "todo")}},
		{name: "control: a session's todo", read: 7, shown: "todo",
			later: []json.RawMessage{title(4, record.DoneStatus), listedProofMove(5, session, "todo", false), listedProofNotice(6, 9), title(7, "todo")}},
		{name: "control: a stop already holds the closed child", read: 7, shown: "todo", held: true,
			later: []json.RawMessage{title(4, record.DoneStatus), todo, listedProofNotice(6, 9), title(7, "todo")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			log := append([]json.RawMessage{listedProofMove(3, listedProofPerson, record.DoneStatus, false)}, tc.later...)
			r := newListedProofRig(t, log, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent,
				Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			r.w.dispatch = listedProofHistory{r.w.dispatch.(*eventLogDispatch)}
			wantBy, wantGeneration, wantReadmitted := "", uint64(2), int64(0)
			if tc.reopened {
				wantBy, wantGeneration, wantReadmitted = listedProofSource, 3, 5
			}
			if tc.held {
				wantBy = writeChild
				if _, err := r.w.pool.Exec(t.Context(), `update issues set stopped_by = $1, stop_actor = 'user:a-person', stop_seq = 3 where key = $1`,
					writeChild); err != nil {
					t.Fatalf("seed the stop that holds %s: %v", writeChild, err)
				}
			}
			r.snaps.at(int64(len(log))+2, false)
			r.snaps.snapshot.Status = tc.shown
			if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1000 + tc.read, Revision: tc.read}); err != nil {
				t.Fatalf("the read of the title edit at %d: %v", tc.read, err)
			}
			got := r.child()
			if got.StoppedBy != wantBy || got.Generation != wantGeneration || got.ReadmittedSeq != wantReadmitted || r.starts() != 0 {
				t.Fatalf("%s = stopped by %q, generation %d, re-admitted at %d, %d starts; want stopped by %q, generation %d, re-admitted at %d, no start",
					writeChild, got.StoppedBy, got.Generation, got.ReadmittedSeq, r.starts(), wantBy, wantGeneration, wantReadmitted)
			}
		})
	}
}
