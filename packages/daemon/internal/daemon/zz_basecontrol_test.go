package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	missedReopenFirstResult  = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	missedReopenSecondResult = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
	missedReopenHead         = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	missedReopenOtherParent  = "CAPTURE-872"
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
	t       *testing.T
	w       *workflowRuntime
	queue   *taskIssueQueue
	board   *racingRecoveryBoard
	orders  *missedOrderBoard
	served  *dispatch.WorkflowSnapshot
	history []json.RawMessage
}

func newMissedReopenRig(t *testing.T, later ...json.RawMessage) missedReopenRig {
	t.Helper()
	r := newMissedOrderRig(t, false, append([]json.RawMessage{
		nativeStatusMove(writeChild, 1, listedProofPerson, "in_progress", map[string]any{"parent": writeRoot, "rank": "B"}),
		missedReopenClose(2),
		missedReopenFailure(3, missedReopenFirstResult),
		missedReopenTodo(4),
		listedProofNotice(5, 9),
	}, later...))
	r.show(int64(len(r.history)))
	return r
}

func newMissedOrderRig(t *testing.T, open bool, history []json.RawMessage) missedReopenRig {
	t.Helper()
	revision := int64(len(history))
	w, _, _ := writeBoard(t, "todo", revision, history, nil)
	parent, closedAt := writeRoot, missedReopenAt(2)
	child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
		Rank: "B", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if open {
		child.Phase, child.Status, child.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		child.LastDispatchSeq, child.ClosedOnChecksAt = 1, nil
	}
	putOutboxIssue(t, w.pool, w.records, child)
	served := &dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Labeled: true,
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}
	events := make(map[int64]json.RawMessage, len(history))
	for i, raw := range history {
		events[1001+int64(i)] = raw
	}
	board := &racingRecoveryBoard{nativeRecoveryBoard: &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: events},
		log: map[string][]json.RawMessage{writeChild: history}, snapshot: served}}
	orders := &missedOrderBoard{racingRecoveryBoard: board,
		root: &dispatch.WorkflowSnapshot{Issue: writeRoot, Project: "CAPTURE", Open: true, Labeled: true, Status: "in_progress", Revision: 1}}
	board.log[writeRoot] = []json.RawMessage{nativeStatusMove(writeRoot, 1, listedProofPerson, "in_progress", nil)}
	w.dispatch = orders
	queue, err := newTaskIssueQueue(w, orders,
		func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready = life, make(chan struct{})
	queue.lifecycleHandlers = append([]intake.Handler{orders}, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)...)
	w.taskIssues, w.life = queue, life
	return missedReopenRig{t: t, w: w, queue: queue, board: board, orders: orders, served: served, history: history}
}

type missedOrderBoard struct {
	*racingRecoveryBoard
	dispatch.TaskIssueClient
	root       *dispatch.WorkflowSnapshot
	interrupts bool
	committed  bool
}

func (b *missedOrderBoard) interrupted() error {
	if !b.committed {
		return nil
	}
	b.committed = false
	return errors.New("interrupted after a commit")
}

func (b *missedOrderBoard) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	if b.interrupts {
		pg.OnCommit(ctx, func() { b.committed = true })
	}
	return intake.Result{}, b.interrupted()
}

func (b *missedOrderBoard) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if key == writeRoot {
		return *b.root, b.interrupted()
	}
	return *b.snapshot, b.interrupted()
}

func (b *missedOrderBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key == writeRoot {
		return dispatch.Issue{Key: key, Project: b.root.Project, Title: key, Status: b.root.Status, HandedOver: true, LastSeq: b.root.Revision}, b.interrupted()
	}
	row, err := b.racingRecoveryBoard.IssueRow(ctx, key)
	return row, errors.Join(err, b.interrupted())
}

func (b *missedOrderBoard) IssueEvent(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	if err := b.interrupted(); err != nil {
		return nil, false, err
	}
	return b.racingRecoveryBoard.IssueEvent(ctx, issue, id)
}

func (b *missedOrderBoard) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if err := b.interrupted(); err != nil {
		return dispatch.EventPage{}, err
	}
	return b.racingRecoveryBoard.EventsPage(ctx, issue, after)
}

func (b *missedOrderBoard) EventsAfter(_ context.Context, issue string, after int64) ([]json.RawMessage, error) {
	log := b.log[issue]
	return log[min(after, int64(len(log))):], b.interrupted()
}

func (b *missedOrderBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if parent != writeRoot || b.snapshot.Parent != nil && b.snapshot.Parent.Issue != writeRoot {
		return nil, b.interrupted()
	}
	under := parent
	return []dispatch.IssueSummary{{Key: writeChild, Title: writeChild, Status: b.snapshot.Status, Parent: &under, HandedOver: b.snapshot.Labeled,
		LastSeq: b.snapshot.Revision}}, b.interrupted()
}

type missedReopenEvent struct {
	Seq     int64          `json:"seq"`
	Type    string         `json:"type"`
	Actor   dispatch.Actor `json:"actor"`
	Payload struct {
		Status  string   `json:"status"`
		Parent  string   `json:"parent"`
		Changed []string `json:"changed"`
		Labels  []string `json:"labels"`
		Removed string   `json:"legion_label_change"`
	} `json:"payload"`
}

func (r missedReopenRig) event(seq int64) missedReopenEvent {
	r.t.Helper()
	var event missedReopenEvent
	if err := json.Unmarshal(r.history[seq-1], &event); err != nil || event.Seq != seq {
		r.t.Fatalf("event %d of the history = %+v: %v", seq, event, err)
	}
	return event
}

func (r missedReopenRig) show(revision int64) {
	r.t.Helper()
	status := dispatch.WorkflowStatus{IssueRevision: revision}
	for seq := range revision {
		event := r.event(seq + 1)
		if event.Payload.Labels != nil {
			r.served.Labeled = dispatch.CarriesLegionLabel(event.Payload.Labels)
			if r.served.Parent != nil {
				r.served.Parent = &dispatch.WorkflowTaskReference{Issue: event.Payload.Parent, TaskKey: "default/child"}
			}
		}
		if event.Type == "issue.closed" || event.Type == "issue.updated" && slices.Contains(event.Payload.Changed, "status") {
			status.Value = event.Payload.Status
			status.Changed = &dispatch.WorkflowPeopleSource{EventID: 1000 + event.Seq, Sequence: event.Seq, At: missedReopenAt(event.Seq), Actor: event.Actor}
		}
	}
	r.served.Revision, r.served.Status, r.served.Open = revision, status.Value, status.Value != record.DoneStatus
	r.served.People = &dispatch.WorkflowPeople{Status: status}
	r.board.log[writeChild] = r.history[:revision:revision]
}

func (r missedReopenRig) deliver(seq int64) {
	r.t.Helper()
	event := r.event(seq)
	moved := event.Type == "issue.updated" && slices.Contains(event.Payload.Changed, "status")
	hint := intake.IssueHint{Issue: writeChild, Kind: event.Type, Event: 1000 + seq, Revision: seq,
		Lifecycle: event.Payload.Removed == "removed" || moved && (event.Payload.Status == "todo" || dispatch.Parked(event.Payload.Status))}
	err := r.queue.reconcile(r.t.Context(), hint)
	for again := 0; err != nil && r.orders.interrupts && again < 4*len(r.history); again++ {
		err = r.queue.reconcile(r.t.Context(), hint)
	}
	if err != nil {
		r.t.Fatalf("deliver %s at %d: %v", event.Type, seq, err)
	}
}

func (r missedReopenRig) list() {
	r.t.Helper()
	parent := writeRoot
	if r.served.Parent != nil {
		parent = r.served.Parent.Issue
	}
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: r.served.Status, Rank: "B",
		Parent: &parent, LastSeq: r.served.Revision, HandedOver: r.served.Labeled}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", writeChild, r.served.Revision, err)
	}
	ready := make(chan struct{})
	close(ready)
	r.queue.ready = ready
	r.queue.retry(r.t.Context())
	testwait.Eventually(r.t, "the issue worker runs what the listing handed it", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r missedReopenRig) interrupt(read func()) {
	r.orders.interrupts = true
	read()
	r.orders.interrupts, r.orders.committed = false, false
}

func (r missedReopenRig) mirror() {
	r.t.Helper()
	if _, err := r.w.pool.Exec(r.t.Context(), `insert into dispatch_issues (key, project, status, status_seq, blockers, dispatch_seq, parent)
		values ($1, 'CAPTURE', $2, $3, '{}', $3, $4)
		on conflict (key) do update set status = excluded.status, status_seq = excluded.status_seq, dispatch_seq = excluded.dispatch_seq`,
		writeChild, r.served.Status, r.served.Revision, writeRoot); err != nil {
		r.t.Fatalf("show the mirror the newest status of %s: %v", writeChild, err)
	}
}

func (r missedReopenRig) markNotices() {
	r.t.Helper()
	for seq := int64(1); seq <= int64(len(r.history)); seq++ {
		if r.event(seq).Type != intake.StopReachedEventType {
			continue
		}
		if _, err := r.w.pool.Exec(r.t.Context(), `insert into processed_events (source, event_id) values ('dispatch', $1)`,
			intake.DispatchEventID(1000+seq)); err != nil {
			r.t.Fatalf("mark the stop notice at %d: %v", seq, err)
		}
	}
}

func (r missedReopenRig) park() {
	r.t.Helper()
	const event = 2002
	raw := bytes.Replace(nativeStatusMove(writeRoot, 2, listedProofPerson, "backlog", nil), []byte(`"id":1002`), []byte(`"id":2002`), 1)
	r.board.events[event] = raw
	r.board.log[writeRoot] = append(r.board.log[writeRoot][:1:1], raw)
	r.orders.root.Status, r.orders.root.Revision = "backlog", 2
	if err := r.queue.reconcile(r.t.Context(), intake.IssueHint{Issue: writeRoot, Kind: "issue.updated", Event: event, Revision: 2, Lifecycle: true}); err != nil {
		r.t.Fatalf("park %s: %v", writeRoot, err)
	}
	if got := readIssue(r.t, r.w.pool, writeRoot); got.StoppedBy != writeRoot {
		r.t.Fatalf("premise: %s is stopped by %q after its own park", writeRoot, got.StoppedBy)
	}
}

func (r missedReopenRig) custody() string {
	r.t.Helper()
	issue := readIssue(r.t, r.w.pool, writeChild)
	parent := "none"
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	var actor, receipts string
	if err := r.w.pool.QueryRow(r.t.Context(), `select stop_actor, coalesce((select string_agg(by_key || ' at ' || by_seq, ', ' order by by_key)
		from issue_stops_seen where issue = key), 'none') from issues where key = $1`, writeChild).Scan(&actor, &receipts); err != nil {
		r.t.Fatal(err)
	}
	lines := []string{
		fmt.Sprintf("tree %s, parent %s", issue.Tree, parent),
		fmt.Sprintf("generation %d, re-admitted in %d at %d", issue.Generation, issue.ReadmittedGeneration, issue.ReadmittedSeq),
		fmt.Sprintf("stopped by %q (%q) at %d, receipts %s", issue.StoppedBy, actor, issue.StopSeq, receipts),
		fmt.Sprintf("%s at %s, Dispatch shows %s, closed on checks at %v", issue.Status, issue.Phase, issue.DispatchStatus, issue.ClosedOnChecksAt),
	}
	var owed string
	if err := r.w.pool.QueryRow(r.t.Context(), `select coalesce(string_agg(line, ', ' order by line), 'none') from (
		select issue || ' ' || kind || coalesce(' ' || (payload->>'op'), '') || coalesce(' ' || (payload->>'kind'), '') || ' ' || count(*) as line
		from outbox where issue in ($1, $2) group by issue, kind, payload->>'op', payload->>'kind') owed`, writeChild, writeRoot).Scan(&owed); err != nil {
		r.t.Fatal(err)
	}
	lines = append(lines, "outbox "+owed)
	for _, defect := range r.defects() {
		lines = append(lines, fmt.Sprintf("failure %s found in %d, carried by %d, open %t", defect.Result, defect.Generation, defect.CarriedBy, defect.Open()))
	}
	var taken []int64
	for seq := int64(1); seq <= int64(len(r.history)); seq++ {
		if r.event(seq).Type != "result.recorded" && r.processed(seq) {
			taken = append(taken, seq)
		}
	}
	return strings.Join(append(lines, fmt.Sprintf("events taken besides results %v, cursor %d", taken, issue.LastDispatchSeq)), "\n")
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

func TestExperimentControl(t *testing.T) {
	t.Parallel()
	session := dispatch.Actor{Kind: "session", ID: "ses-other"}
	title := func(seq int64, status string) json.RawMessage {
		return listedProofMove(seq, listedProofPerson, status, false, "title")
	}
	todo := listedProofMove(5, listedProofPerson, "todo", false)
	for _, tc := range []struct {
		name  string
		held  bool
		later []json.RawMessage
	}{
		{name: "held", held: true, later: []json.RawMessage{title(4, record.DoneStatus), todo, listedProofNotice(6, 9), title(7, "todo")}},
		{name: "session-todo", later: []json.RawMessage{title(4, record.DoneStatus), listedProofMove(5, session, "todo", false), listedProofNotice(6, 9), title(7, "todo")}},
		{name: "stop-before-todo", later: []json.RawMessage{listedProofNotice(4, 9), todo, title(6, "todo"), title(7, "todo")}},
	} {
		history := append([]json.RawMessage{
			nativeStatusMove(writeChild, 1, listedProofPerson, "in_progress", map[string]any{"parent": writeRoot, "rank": "B"}), missedReopenClose(2),
			listedProofMove(3, listedProofPerson, record.DoneStatus, false)}, tc.later...)
		for _, bound := range []bool{true, false} {
			for _, order := range []string{"in-order", "late-read-7"} {
				t.Run(tc.name+"/"+order, func(t *testing.T) {
					r := newMissedOrderRig(t, false, history)
					if !bound {
						r.served.Parent = nil
					}
					seed := `update issues set last_dispatch_seq = 3, closed_on_checks_at = null, handed_over = false where key = $1`
					if tc.held {
						seed = `update issues set last_dispatch_seq = 3, closed_on_checks_at = null, handed_over = false, stopped_by = $1, stop_actor = 'user:a-person', stop_seq = 3 where key = $1`
					}
					if _, err := r.w.pool.Exec(t.Context(), seed, writeChild); err != nil {
						t.Fatal(err)
					}
					if order == "in-order" {
						for seq := int64(4); seq <= 7; seq++ {
							r.show(seq)
							r.deliver(seq)
							t.Logf("CONTROL %s bound=%t in-order after %d | %s", tc.name, bound, seq, strings.ReplaceAll(r.custody(), "\n", " | "))
						}
					} else {
						r.show(7)
						r.deliver(7)
						t.Logf("CONTROL %s bound=%t late | %s", tc.name, bound, strings.ReplaceAll(r.custody(), "\n", " | "))
					}
				})
			}
		}
	}
}
