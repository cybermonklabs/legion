package daemon

import (
	"bytes"
	"cmp"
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
	ready   chan struct{}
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
	ready := make(chan struct{})
	queue.life, queue.ready = life, ready
	queue.lifecycleHandlers = append([]intake.Handler{orders}, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)...)
	w.taskIssues, w.life = queue, life
	return missedReopenRig{t: t, w: w, queue: queue, board: board, orders: orders, served: served, ready: ready, history: history}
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
		return dispatch.Issue{Key: key, Project: b.root.Project, Title: key, Status: b.root.Status, Rank: "A", ResolvedRepo: "acme/widgets",
			HandedOver: true, LastSeq: b.root.Revision}, b.interrupted()
	}
	row, err := b.racingRecoveryBoard.IssueRow(ctx, key)
	row.Rank, row.ResolvedRepo = "B", "acme/widgets"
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
	hint := intake.IssueHint{Issue: writeChild, Kind: event.Type, Event: 1000 + seq, Revision: seq, Parent: slices.Contains(event.Payload.Changed, "parent"),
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
	if !r.working() {
		close(r.ready)
	}
	r.queue.retry(r.t.Context())
}

func (r missedReopenRig) working() bool {
	select {
	case <-r.ready:
		return true
	default:
		return false
	}
}

func (r missedReopenRig) finishWork() {
	r.t.Helper()
	if !r.working() {
		return
	}
	testwait.Eventually(r.t, "the issue worker finishes the work it was given", func() bool {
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
	parent := writeRoot
	if r.served.Parent != nil {
		parent = r.served.Parent.Issue
	}
	if _, err := r.w.pool.Exec(r.t.Context(), `insert into dispatch_issues (key, project, status, status_seq, blockers, dispatch_seq, parent)
		values ($1, 'CAPTURE', $2, $3, '{}', $3, $4)
		on conflict (key) do update set status = excluded.status, status_seq = excluded.status_seq, dispatch_seq = excluded.dispatch_seq, parent = excluded.parent`,
		writeChild, r.served.Status, r.served.Revision, parent); err != nil {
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

func (r missedReopenRig) waitOnChildren() {
	r.t.Helper()
	waited := missedReopenAt(1)
	putOutboxIssue(r.t, r.w.pool, r.w.records, record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot,
		Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", ChildrenWaitedAt: &waited,
		ChildrenWait: &record.ChildrenWait{Start: phase.Testing, Task: "Continue " + writeRoot + ".", Reason: "a child is open", Since: waited, Children: []string{writeChild}}})
}

const (
	missedOrderActor  = "stop actor "
	missedOrderOutbox = "outbox "
)

func missedOrderWithout(custody string, prefixes ...string) string {
	return strings.Join(slices.DeleteFunc(strings.Split(custody, "\n"), func(line string) bool {
		return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(line, prefix) })
	}), "\n")
}

func (r missedReopenRig) custody() string {
	r.t.Helper()
	r.finishWork()
	issue, root := readIssue(r.t, r.w.pool, writeChild), readIssue(r.t, r.w.pool, writeRoot)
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
		fmt.Sprintf("stopped by %q at %d, receipts %s", issue.StoppedBy, issue.StopSeq, receipts),
		missedOrderActor + fmt.Sprintf("%q", actor),
		fmt.Sprintf("%s at %s, Dispatch shows %s, closed on checks at %v", issue.Status, issue.Phase, issue.DispatchStatus, issue.ClosedOnChecksAt),
		fmt.Sprintf("%s at %s, waiting on its children %t", writeRoot, root.Phase, root.WaitsOnChildren()),
	}
	var owed string
	if err := r.w.pool.QueryRow(r.t.Context(), `select coalesce(string_agg(line, ', ' order by line), 'none') from (
		select issue || ' ' || kind || coalesce(' ' || (payload->>'op'), '') || coalesce(' ' || (payload->>'kind'), '')
			|| coalesce(' "' || (payload->>'body') || '"', '') || ' ' || count(*) as line
		from outbox where issue in ($1, $2) group by issue, kind, payload->>'op', payload->>'kind', payload->>'body') owed`, writeChild, writeRoot).Scan(&owed); err != nil {
		r.t.Fatal(err)
	}
	lines = append(lines, missedOrderOutbox+owed)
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
			r := newMissedReopenRig(t, nativeStatusMove(writeChild, 6, listedProofPerson, "todo",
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
			r := newMissedReopenRig(t, missedReopenClose(6), missedReopenFailure(7, missedReopenSecondResult), missedReopenTodo(8),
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
	r := newMissedReopenRig(t,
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
		{name: "a session's todo of a child that a parent task binds", read: 7, shown: "todo", reopened: true,
			later: []json.RawMessage{title(4, record.DoneStatus), listedProofMove(5, session, "todo", false), listedProofNotice(6, 9), title(7, "todo")}},
		{name: "an older stop holds the closed child", read: 7, shown: "todo", held: true, reopened: true,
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

type missedOrderCase struct {
	name    string
	open    bool
	unbound bool
	held    bool
	waits   bool
	brief   bool
	idle    bool
	kept    []string
	whole   []json.RawMessage
	later   []json.RawMessage
	read    int64
}

func missedOrderMove(seq int64, status string, fields map[string]any) json.RawMessage {
	payload := map[string]any{"parent": writeRoot, "rank": "B"}
	for name, value := range fields {
		payload[name] = value
	}
	return nativeStatusMove(writeChild, seq, listedProofPerson, status, payload)
}

func missedOrderOutOfClose(seq int64, status string) json.RawMessage {
	return missedOrderMove(seq, status, map[string]any{"changed": []string{"status", "closed_at"}, "closed_at": nil})
}

func missedOrderTodoBy(seq int64, session string) json.RawMessage {
	return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "session", ID: session}, "todo",
		map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"status", "closed_at"}, "closed_at": nil})
}

func missedOrderCancelled(seq int64, close map[string]any) json.RawMessage {
	close["disposition"] = "cancelled"
	return issueEvent(writeChild, seq, "issue.closed", nativeManager, map[string]any{"key": writeChild, "title": writeChild, "parent": writeRoot,
		"status": record.DoneStatus, "rank": "B", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets",
		"closed_at": missedReopenAt(seq), "close": close})
}

func missedOrderFold(seq int64) json.RawMessage {
	return missedOrderCancelled(seq, map[string]any{"folded_into": writeRoot, "reason": "The parent carries the remaining work.",
		"actor": map[string]any{"kind": nativeManager.Kind, "id": nativeManager.ID, "proven": true}, "request_id": nil})
}

func missedOrderUnderOther(raw json.RawMessage) json.RawMessage {
	return bytes.ReplaceAll(raw, []byte(`"parent":"`+writeRoot+`"`), []byte(`"parent":"`+missedReopenOtherParent+`"`))
}

func missedOrderMoved(seq int64, status string) json.RawMessage {
	return missedOrderUnderOther(missedOrderMove(seq, status, map[string]any{"changed": []string{"parent"}}))
}

func missedOrderBegin() json.RawMessage { return missedOrderMove(1, "in_progress", nil) }

func missedOrderClosed() []json.RawMessage {
	return []json.RawMessage{missedOrderBegin(), missedReopenClose(2), missedReopenFailure(3, missedReopenFirstResult)}
}

func TestAMissedClosedPeriodSettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	requireEachOrderSettlesAlike(t, []missedOrderCase{
		{name: "the stop after one todo", read: 5, later: []json.RawMessage{listedProofNotice(5, 9)}},
		{name: "the stop after a second todo", brief: true, read: 7,
			later: []json.RawMessage{missedOrderMove(5, "in_progress", nil), missedOrderMove(6, "todo", nil), listedProofNotice(7, 9)}},
		{name: "a later edit finds the stop after a second todo", brief: true, read: 8,
			later: []json.RawMessage{missedOrderMove(5, "in_progress", nil), missedOrderMove(6, "todo", nil), listedProofNotice(7, 9),
				missedOrderMove(8, "todo", map[string]any{"changed": []string{"title"}})}},
		{name: "the stop after a second closed period", read: 8,
			later: []json.RawMessage{missedReopenClose(5), missedReopenFailure(6, missedReopenSecondResult), missedReopenTodo(7), listedProofNotice(8, 9)}},
		{name: "the stop after a second closed period with no failure", brief: true, read: 7,
			later: []json.RawMessage{missedReopenClose(5), missedReopenTodo(6), listedProofNotice(7, 9)}},
		{name: "the stop after a first close that is itself missed", brief: true, open: true, read: 5, later: []json.RawMessage{listedProofNotice(5, 9)}},
		{name: "the stop after two closes that are both missed", open: true, read: 8,
			later: []json.RawMessage{missedReopenClose(5), missedReopenFailure(6, missedReopenSecondResult), missedReopenTodo(7), listedProofNotice(8, 9)}},
		{name: "the stop after a fold", brief: true, read: 7, later: []json.RawMessage{missedOrderFold(5), missedReopenTodo(6), listedProofNotice(7, 9)}},
		{name: "the stop after a cancelled close that ends its parent's wait", waits: true, read: 7,
			later: []json.RawMessage{missedOrderCancelled(5, map[string]any{"reason": "Nothing is left to do.", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}),
				missedReopenTodo(6), listedProofNotice(7, 9)}},
		{name: "the stop after a close that nothing verified", brief: true, read: 7,
			later: []json.RawMessage{missedOrderCancelled(5, map[string]any{"request_id": nil}), missedReopenTodo(6), listedProofNotice(7, 9)}},
	})
}

func TestAMissedClosedPeriodBetweenStopsSettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	requireEachOrderSettlesAlike(t, []missedOrderCase{
		{name: "the child's own park after one todo", read: 5, later: []json.RawMessage{missedOrderMove(5, "backlog", nil)}},
		{name: "a later edit finds the child's own park after one todo", brief: true, read: 6,
			later: []json.RawMessage{missedOrderMove(5, "backlog", nil), missedOrderMove(6, "backlog", map[string]any{"changed": []string{"title"}})}},
		{name: "the child's own park after a second closed period", brief: true, read: 8,
			later: []json.RawMessage{missedReopenClose(5), missedReopenFailure(6, missedReopenSecondResult), missedReopenTodo(7), missedOrderMove(8, "backlog", nil)}},
		{name: "the removal of the label after one todo", read: 5,
			later: []json.RawMessage{missedOrderMove(5, "todo", map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"})}},
		{name: "a closed period with no failure between two stops", brief: true, read: 8,
			later: []json.RawMessage{listedProofNotice(5, 9), missedReopenClose(6), missedReopenTodo(7), listedProofNotice(8, 10)}},
		{name: "a closed period with a failure between two stops", read: 9,
			later: []json.RawMessage{listedProofNotice(5, 9), missedReopenClose(6), missedReopenFailure(7, missedReopenSecondResult), missedReopenTodo(8), listedProofNotice(9, 10)}},
		{name: "a closed period after a stop and its todo", brief: true, read: 10,
			later: []json.RawMessage{listedProofNotice(5, 9), missedOrderMove(6, "todo", nil), missedReopenClose(7), missedReopenFailure(8, missedReopenSecondResult),
				missedReopenTodo(9), listedProofNotice(10, 10)}},
		{name: "the child's own park after a stop and a closed period", read: 9,
			later: []json.RawMessage{listedProofNotice(5, 9), missedReopenClose(6), missedReopenFailure(7, missedReopenSecondResult), missedReopenTodo(8), missedOrderMove(9, "backlog", nil)}},
		{name: "the child's own park after a close that is itself missed", brief: true, open: true, read: 5, later: []json.RawMessage{missedOrderMove(5, "backlog", nil)}},
		{name: "a todo between the stops of two sources", open: true, read: 4,
			whole: []json.RawMessage{missedOrderBegin(), listedProofNotice(2, 9), missedOrderMove(3, "todo", nil),
				issueEvent(writeChild, 4, intake.StopReachedEventType, listedProofPerson, map[string]any{"by": "CAPTURE-861", "by_seq": 5, "cause": "backlog"})}},
		{name: "the stop after one todo of a child that an older stop holds", held: true, read: 5, later: []json.RawMessage{listedProofNotice(5, 9)}},
		{name: "the stop after a move of the closed child to in_progress", idle: true, read: 5,
			whole: append(missedOrderClosed(), missedOrderOutOfClose(4, "in_progress"), listedProofNotice(5, 9))},
		{name: "the child's own park out of a closed period", idle: true, read: 4, whole: append(missedOrderClosed(), missedOrderOutOfClose(4, "backlog"))},
	})
}

func TestAMissedClosedPeriodUnderEachBindingSettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	requireEachOrderSettlesAlike(t, []missedOrderCase{
		{name: "the stop after one todo of a child that no task binds", unbound: true, read: 5, later: []json.RawMessage{listedProofNotice(5, 9)}},
		{name: "the stop after a session's todo", read: 5,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, "ses-other"), listedProofNotice(5, 9))},
		{name: "the stop after a session's todo and a close that is itself missed", brief: true, open: true, read: 5,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, "ses-other"), listedProofNotice(5, 9))},
		{name: "the stop after the daemon's own todo", brief: true, read: 5,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, dispatch.DaemonSession(writeChild)), listedProofNotice(5, 9))},
		{name: "the stop after a closed child moved under another parent and its todo", read: 6,
			whole: append(missedOrderClosed(), missedOrderMoved(4, record.DoneStatus), missedOrderUnderOther(missedReopenTodo(5)), listedProofNotice(6, 9))},
		{name: "the stop after a session's todo of a child that no task binds", brief: true, unbound: true, read: 5,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, "ses-other"), listedProofNotice(5, 9))},
		{name: "the stop after a session's todo of a child that a person's stop holds", brief: true, held: true, read: 5,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, "ses-other"), listedProofNotice(5, 9))},
		{name: "the stop after a move under another parent", brief: true, read: 6, later: []json.RawMessage{missedOrderMoved(5, "todo"), listedProofNotice(6, 9)}},
		{name: "the stop after a missed close and a move under another parent", brief: true, open: true, read: 6,
			later: []json.RawMessage{missedOrderMoved(5, "todo"), listedProofNotice(6, 9)}},
		{name: "the stop after a closed period under another parent", open: true, read: 6,
			kept: []string{"issue_suspend 1, CAPTURE-871 notice", "issue_suspend 2, CAPTURE-871 notice child-closed 1, CAPTURE-871 notice",
				"end_session 6", "end_session 6, CAPTURE-871 supervise issue_close 6",
				"events taken besides results [5 6]", "failure " + missedReopenFirstResult + " found in 2, carried by 3, open true\nevents taken besides results [3 5 6]"},
			whole: []json.RawMessage{missedOrderBegin(), missedOrderMoved(2, "in_progress"), missedOrderUnderOther(missedReopenClose(3)), missedReopenFailure(4, missedReopenFirstResult),
				missedOrderUnderOther(missedReopenTodo(5)), listedProofNotice(6, 9)}},
		{name: "the stop after a cancelled close under another parent", brief: true, open: true, read: 5,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderMoved(2, "in_progress"),
				missedOrderUnderOther(missedOrderCancelled(3, map[string]any{"reason": "Nothing is left to do.", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"})),
				missedOrderUnderOther(missedReopenTodo(4)), listedProofNotice(5, 9)}},
	})
}

func requireEachOrderSettlesAlike(t *testing.T, cases []missedOrderCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			history := tc.whole
			if history == nil {
				history = slices.Concat(missedOrderClosed(), []json.RawMessage{missedReopenTodo(4)}, tc.later)
			}
			last := int64(len(history))
			rig := func(t *testing.T) missedReopenRig {
				r := newMissedOrderRig(t, tc.open, history)
				root := writeRoot
				putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: missedReopenOtherParent, Tree: writeRoot, Project: "CAPTURE", Title: missedReopenOtherParent,
					Parent: &root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1,
					HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				if tc.unbound {
					r.served.Parent = nil
				}
				if tc.waits {
					r.waitOnChildren()
				}
				if tc.held {
					if _, err := r.w.pool.Exec(t.Context(), `update issues set stopped_by = $1, stop_actor = 'user:a-person', stop_seq = 2 where key = $1`,
						writeChild); err != nil {
						t.Fatalf("seed the stop that holds %s: %v", writeChild, err)
					}
				}
				return r
			}
			var start int64
			var want, mirrored string
			for _, inOrder := range []struct {
				name  string
				skip  bool
				after func(missedReopenRig)
				left  *string
			}{
				{name: "each event delivered in order", after: func(missedReopenRig) {}, left: &want},
				{name: "each event delivered in order beside the mirror", skip: tc.brief, after: missedReopenRig.mirror, left: &mirrored},
			} {
				if inOrder.skip {
					continue
				}
				if !t.Run(inOrder.name, func(t *testing.T) {
					r := rig(t)
					start = readIssue(t, r.w.pool, writeChild).LastDispatchSeq + 1
					for seq := start; seq <= last; seq++ {
						r.show(seq)
						inOrder.after(r)
						r.deliver(seq)
					}
					*inOrder.left = r.custody()
				}) {
					return
				}
			}
			if ended := fmt.Sprintf("%s at %s, waiting on its children false", writeRoot, phase.Testing); tc.waits && !strings.Contains(want, ended) {
				t.Fatalf("premise: the cancelled close, delivered in order, did not end its parent's wait:\n%s", want)
			}
			kept := strings.NewReplacer(tc.kept...)
			late := kept.Replace(want)
			if tc.kept != nil && late == want {
				t.Fatalf("premise: delivery in order already keeps what only the late read keeps:\n%s", want)
			}
			for _, order := range []struct {
				name string
				skip bool
				idle bool
				want string
				run  func(missedReopenRig)
			}{
				{name: "one late read", run: func(r missedReopenRig) { r.deliver(tc.read) }},
				{name: "a late read of the first event it missed", skip: tc.brief, run: func(r missedReopenRig) { r.deliver(start) }},
				{name: "a listing", skip: tc.brief, idle: tc.idle, run: missedReopenRig.list},
				{name: "a late read while the mirror is ahead", skip: tc.brief, want: kept.Replace(mirrored),
					run: func(r missedReopenRig) { r.mirror(); r.deliver(tc.read) }},
				{name: "a late read that fails after each commit", skip: tc.brief, run: func(r missedReopenRig) { r.interrupt(func() { r.deliver(tc.read) }) }},
				{name: "a late read of notices marked with no hold", skip: tc.brief || tc.held,
					run: func(r missedReopenRig) { r.markNotices(); r.deliver(tc.read) }},
			} {
				if order.skip {
					continue
				}
				t.Run(order.name, func(t *testing.T) {
					t.Parallel()
					r := rig(t)
					r.show(last)
					want := cmp.Or(order.want, late)
					left := want
					if order.idle {
						left = r.custody()
					}
					order.run(r)
					if got := r.custody(); got != left {
						t.Errorf("%s left\n%s\nwant:\n%s", order.name, got, left)
					}
					for seq := start; seq <= last; seq++ {
						r.deliver(seq)
					}
					if got := r.custody(); got != want {
						t.Errorf("the later delivery of each event left\n%s\nwant what each event leaves in order:\n%s", got, want)
					}
				})
			}
			if !tc.brief && bytes.Contains(history[last-1], []byte(`"type":"`+intake.StopReachedEventType+`"`)) {
				t.Run("a reload that missed only the last event", func(t *testing.T) {
					t.Parallel()
					r := rig(t)
					for seq := start; seq < last; seq++ {
						r.show(seq)
						r.deliver(seq)
					}
					r.show(last)
					if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Revision: last, Reload: true}); err != nil {
						t.Fatalf("the reload at %d: %v", last, err)
					}
					if got := r.custody(); got != want {
						t.Errorf("the reload at %d left\n%s\nwant what each event leaves in order:\n%s", last, got, want)
					}
				})
			}
		})
	}
}

func TestAChildSettlesItsMissedEventsInEachOrderAroundItsParentsPark(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("the first close is missed %t", open), func(t *testing.T) {
			t.Parallel()
			history := []json.RawMessage{
				nativeStatusMove(writeChild, 1, listedProofPerson, "in_progress", map[string]any{"parent": writeRoot, "rank": "B"}),
				missedReopenClose(2), missedReopenFailure(3, missedReopenFirstResult), missedReopenTodo(4),
				missedReopenClose(5), missedReopenFailure(6, missedReopenSecondResult), missedReopenTodo(7),
				issueEvent(writeChild, 8, intake.StopReachedEventType, listedProofPerson, map[string]any{"by": writeRoot, "by_seq": 2, "cause": "backlog"}),
			}
			last := int64(len(history))
			var start int64
			var want string
			if !t.Run("each event in order around the park", func(t *testing.T) {
				r := newMissedOrderRig(t, open, history)
				start = readIssue(t, r.w.pool, writeChild).LastDispatchSeq + 1
				for seq := start; seq < last; seq++ {
					r.show(seq)
					r.deliver(seq)
				}
				r.park()
				r.show(last)
				r.deliver(last)
				want = r.custody()
			}) {
				return
			}
			walked := []string{missedOrderActor, missedOrderOutbox}
			for _, order := range []struct {
				name   string
				leaves []string
				run    func(missedReopenRig)
			}{
				{name: "one late read, then the park", run: func(r missedReopenRig) { r.deliver(last); r.park() }},
				{name: "the park, then one late read", leaves: walked, run: func(r missedReopenRig) { r.park(); r.deliver(last) }},
				{name: "the park, then a listing", leaves: walked, run: func(r missedReopenRig) { r.park(); r.list() }},
				{name: "the park, then each event", leaves: walked, run: func(r missedReopenRig) {
					r.park()
					for seq := start; seq <= last; seq++ {
						r.deliver(seq)
					}
				}},
			} {
				t.Run(order.name, func(t *testing.T) {
					t.Parallel()
					r := newMissedOrderRig(t, open, history)
					r.show(last)
					order.run(r)
					want := missedOrderWithout(want, order.leaves...)
					if got := missedOrderWithout(r.custody(), order.leaves...); got != want {
						t.Errorf("%s left\n%s\nwant what each event leaves in order:\n%s", order.name, got, want)
					}
				})
			}
		})
	}
}
