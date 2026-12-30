package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	unbound bool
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
	orders := &missedOrderBoard{racingRecoveryBoard: board, parent: writeRoot,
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
	queue.lifecycleHandlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return missedReopenRig{t: t, w: w, queue: queue, board: board, orders: orders, served: served, ready: ready, history: history}
}

type missedOrderBoard struct {
	*racingRecoveryBoard
	dispatch.TaskIssueClient
	root       *dispatch.WorkflowSnapshot
	parent     string
	interrupts bool
}

func (b *missedOrderBoard) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if key == writeRoot {
		return *b.root, nil
	}
	return *b.snapshot, nil
}

func (b *missedOrderBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key == writeRoot {
		return dispatch.Issue{Key: key, Project: b.root.Project, Title: key, Status: b.root.Status, Rank: "A", ResolvedRepo: "acme/widgets",
			HandedOver: true, LastSeq: b.root.Revision}, nil
	}
	row, err := b.racingRecoveryBoard.IssueRow(ctx, key)
	row.Rank, row.ResolvedRepo, row.Parent = "B", "acme/widgets", record.ParentOf(b.parent)
	return row, err
}

func (b *missedOrderBoard) IssueEvent(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	return b.racingRecoveryBoard.IssueEvent(ctx, issue, id)
}

func (b *missedOrderBoard) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return b.racingRecoveryBoard.EventsPage(ctx, issue, after)
}

func (b *missedOrderBoard) EventsAfter(_ context.Context, issue string, after int64) ([]json.RawMessage, error) {
	log := b.log[issue]
	return log[min(after, int64(len(log))):], nil
}

func (b *missedOrderBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if parent != writeRoot || b.parent != writeRoot {
		return nil, nil
	}
	under := parent
	return []dispatch.IssueSummary{{Key: writeChild, Title: writeChild, Status: b.snapshot.Status, Parent: &under, HandedOver: b.snapshot.Labeled,
		LastSeq: b.snapshot.Revision}}, nil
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
			r.orders.parent = event.Payload.Parent
			if r.served.Parent = nil; !r.unbound && event.Payload.Parent != "" {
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
	err := r.take(seq)
	for again := 0; err != nil && r.orders.interrupts && again < 8*len(r.history); again++ {
		err = r.take(seq)
	}
	if err != nil {
		r.t.Fatalf("deliver %s at %d: %v", r.event(seq).Type, seq, err)
	}
}

func (r missedReopenRig) take(seq int64) error {
	r.t.Helper()
	event := r.event(seq)
	moved := event.Type == "issue.updated" && slices.Contains(event.Payload.Changed, "status")
	hint := intake.IssueHint{Issue: writeChild, Kind: event.Type, Event: 1000 + seq, Revision: seq, ParentChanged: slices.Contains(event.Payload.Changed, "parent"),
		Lifecycle: event.Payload.Removed == "removed" || moved && (event.Payload.Status == "todo" || dispatch.Parked(event.Payload.Status))}
	return r.queue.reconcile(r.t.Context(), hint)
}

func (r missedReopenRig) list() {
	r.t.Helper()
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: r.served.Status, Rank: "B",
		LastSeq: r.served.Revision, HandedOver: r.served.Labeled}
	if r.orders.parent != "" {
		summary.Parent = &r.orders.parent
	}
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

func (r missedReopenRig) interrupt(at string, read func()) {
	r.t.Helper()
	exec := func(statement string) {
		if _, err := r.w.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("interrupt the commits of %s: %v", writeChild, err)
		}
	}
	exec(`create sequence interrupted_commits;
		create function interrupt_commit() returns trigger language plpgsql as $$ begin
			if exists (select from processed_events where source = new.source and event_id = new.event_id) then return new; end if;
			if nextval('interrupted_commits') ` + at + ` then raise exception 'interrupted before a commit'; end if;
			return new;
		end $$;
		create trigger interrupt_commit before insert on processed_events for each row execute function interrupt_commit()`)
	r.orders.interrupts = true
	read()
	r.orders.interrupts = false
	exec(`drop trigger interrupt_commit on processed_events; drop function interrupt_commit; drop sequence interrupted_commits`)
}

func (r missedReopenRig) mirror() {
	r.t.Helper()
	if _, err := r.w.pool.Exec(r.t.Context(), `insert into dispatch_issues (key, project, status, status_seq, blockers, dispatch_seq, parent)
		values ($1, 'CAPTURE', $2, $3, '{}', $3, nullif($4, ''))
		on conflict (key) do update set status = excluded.status, status_seq = excluded.status_seq, dispatch_seq = excluded.dispatch_seq, parent = excluded.parent`,
		writeChild, r.served.Status, r.served.Revision, r.orders.parent); err != nil {
		r.t.Fatalf("show the mirror the newest status of %s: %v", writeChild, err)
	}
}

func (r missedReopenRig) resume(by dispatch.Actor) missedReopenRig {
	r.t.Helper()
	moves := []json.RawMessage{}
	labels := []string{}
	if r.served.Labeled {
		labels = append(labels, dispatch.LegionLabel)
	}
	move := func(actor dispatch.Actor, status string) {
		moves = append(moves, nativeStatusMove(writeChild, int64(len(r.history)+len(moves))+1, actor, status,
			map[string]any{"parent": record.ParentOf(r.orders.parent), "rank": "B", "labels": labels}))
	}
	if r.served.Status == "todo" {
		move(listedProofPerson, "in_progress")
	}
	move(by, "todo")
	r.history = append(slices.Clip(r.history), moves...)
	for i := range moves {
		seq := int64(len(r.history) - len(moves) + i + 1)
		r.board.events[1000+seq] = moves[i]
		r.show(seq)
		r.deliver(seq)
	}
	return r
}

func (r missedReopenRig) standing() string {
	r.t.Helper()
	r.finishWork()
	issue := readIssue(r.t, r.w.pool, writeChild)
	var failures []string
	for _, defect := range r.defects() {
		if defect.Open() {
			failures = append(failures, defect.Result)
		}
	}
	return fmt.Sprintf("%s at %s, held %t, %d starts, open failures %v", issue.Status, issue.Phase, issue.StoppedBy != "", r.childStarts(), failures)
}

func (r missedReopenRig) childStarts() (starts int) {
	r.t.Helper()
	if err := r.w.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		writeChild).Scan(&starts); err != nil {
		r.t.Fatal(err)
	}
	return starts
}

func (r missedReopenRig) free() bool {
	r.t.Helper()
	child := readIssue(r.t, r.w.pool, writeChild)
	return child.StoppedBy == "" && child.Status != record.DoneStatus
}

func (r missedReopenRig) requireNoWork(freeInOrder bool) {
	r.t.Helper()
	if starts, free := r.childStarts(), r.free(); starts != 0 || free && !freeInOrder {
		r.t.Errorf("a history beyond what the late read can settle left the child free %t with %d starts; want no start, and it free only where delivery in order frees it, which is %t",
			free, starts, freeInOrder)
	}
}

func (r missedReopenRig) resumers() map[string]dispatch.Actor {
	r.t.Helper()
	resumers := map[string]dispatch.Actor{missedOrderPersonsTodo: listedProofPerson, "another session's todo": {Kind: "session", ID: "ses-other"}}
	for seq := range int64(len(r.history)) {
		event := r.event(seq + 1)
		if event.Type == "issue.updated" && event.Actor.Kind == "session" && event.Payload.Status == "backlog" && slices.Contains(event.Payload.Changed, "status") {
			resumers["a todo by "+event.Actor.ID+", which parked the child"] = event.Actor
		}
	}
	return resumers
}

func (r missedReopenRig) markNotices(from int64) {
	r.t.Helper()
	for seq := from; seq <= int64(len(r.history)); seq++ {
		if r.event(seq).Type != intake.StopReachedEventType {
			continue
		}
		if _, err := r.w.pool.Exec(r.t.Context(), `insert into processed_events (source, event_id) values ('dispatch', $1)`,
			intake.DispatchEventID(1000+seq)); err != nil {
			r.t.Fatalf("mark the stop notice at %d: %v", seq, err)
		}
	}
}

func (r missedReopenRig) forgetNotice(seq int64) {
	r.t.Helper()
	if _, err := r.w.pool.Exec(r.t.Context(), `with untaken as (delete from processed_events where source = 'dispatch' and event_id = $1)
		update issues set stop_seq = 0 where key = $2`, intake.DispatchEventID(1000+seq), writeChild); err != nil {
		r.t.Fatalf("leave the hold of the stop at %d as a walk of it leaves it: %v", seq, err)
	}
}

func (r missedReopenRig) takeNoticeAlone(seq int64) {
	r.t.Helper()
	hint := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.queue.applyStopReached(r.t.Context(), hint); err != nil {
		r.t.Fatalf("take the stop notice at %d before the events it follows: %v", seq, err)
	}
	if !r.processed(seq) {
		r.t.Fatalf("premise: the notice at %d, taken alone, is not processed", seq)
	}
}

func (r missedReopenRig) requireListingFree() {
	r.t.Helper()
	child := readIssue(r.t, r.w.pool, writeChild)
	if waits, err := r.w.listingWaitsForMissedStop(r.t.Context(), *child, r.served.Revision, 0); err != nil || waits {
		r.t.Errorf("a listing at %d of the settled child, whose record stands at %d, waits for a read: %t, %v", r.served.Revision, child.LastDispatchSeq, waits, err)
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
	missedOrderPersonsTodo = "a person's todo"

	missedOrderActor   = "stop actor "
	missedOrderOutbox  = "outbox "
	missedOrderFailure = "failure "
	missedOrderTaken   = "events taken besides results "
)

var (
	missedOrderHolder   = regexp.MustCompile(`stopped by "[^"]+"`)
	missedOrderReceipts = regexp.MustCompile(`, receipts [^\n]*`)
)

func missedOrderWithout(custody string, prefixes ...string) string {
	return strings.Join(slices.DeleteFunc(strings.Split(custody, "\n"), func(line string) bool {
		return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(line, prefix) })
	}), "\n")
}

func missedOrderWithFailuresOf(custody, other string) string {
	failures := slices.DeleteFunc(strings.Split(other, "\n"), func(line string) bool { return !strings.HasPrefix(line, missedOrderFailure) })
	return strings.Replace(missedOrderWithout(custody, missedOrderFailure), missedOrderTaken, strings.Join(append(failures, missedOrderTaken), "\n"), 1)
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
		if defect.Open() {
			lines = append(lines, missedOrderFailure+fmt.Sprintf("%s found in %d, carried by %d", defect.Result, defect.Generation, defect.CarriedBy))
		}
	}
	var taken []int64
	for seq := int64(1); seq <= int64(len(r.history)); seq++ {
		if r.event(seq).Type != "result.recorded" && r.processed(seq) {
			taken = append(taken, seq)
		}
	}
	return strings.Join(append(lines, missedOrderTaken+fmt.Sprintf("%v", taken), fmt.Sprintf("cursor %d", issue.LastDispatchSeq)), "\n")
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
	kept := slices.DeleteFunc(r.defects(), func(defect record.Defect) bool { return !defect.Open() })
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
					map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"resolved_priority"}})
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
		missedOrderWithdrawal(6),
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
	priority := listedProofMove(4, listedProofPerson, record.DoneStatus, false, "resolved_priority")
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
			later: []json.RawMessage{priority, todo, title(6, "todo"), listedProofNotice(7, 9)}},
		{name: "a park follows the stop", read: 8, shown: "backlog", reopened: true,
			later: []json.RawMessage{priority, todo, listedProofNotice(6, 9),
				listedProofMove(7, listedProofPerson, "backlog", false), title(8, "backlog")}},
		{name: "control: the only stop is before the todo", read: 7, shown: "todo",
			later: []json.RawMessage{listedProofNotice(4, 9), todo, title(6, "todo"), title(7, "todo")}},
		{name: "a session's todo of a child that a parent task binds", read: 7, shown: "todo", reopened: true,
			later: []json.RawMessage{priority, listedProofMove(5, session, "todo", false), listedProofNotice(6, 9), title(7, "todo")}},
		{name: "an older stop holds the closed child", read: 7, shown: "todo", held: true, reopened: true,
			later: []json.RawMessage{priority, todo, listedProofNotice(6, 9), title(7, "todo")}},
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
	name      string
	open      bool
	unbound   bool
	rooted    bool
	held      bool
	walked    bool
	waits     bool
	brief     bool
	resumes   bool
	grows     bool
	owed      bool
	generated bool
	limits    []missedLimit
	taken     int
	lastStop  int64
	kept      []string
	leaves    []string
	whole     []json.RawMessage
	later     []json.RawMessage
	read      int64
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

func missedOrderDaemonTodo(seq int64) json.RawMessage {
	return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, "todo",
		map[string]any{"parent": writeRoot, "rank": "B"})
}

func missedOrderCancelled(seq int64, close map[string]any) json.RawMessage {
	close["disposition"] = "cancelled"
	return issueEvent(writeChild, seq, "issue.closed", nativeManager, map[string]any{"key": writeChild, "title": writeChild, "parent": writeRoot,
		"status": record.DoneStatus, "rank": "B", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets",
		"closed_at": missedReopenAt(seq), "close": close})
}

func missedOrderReasoned(seq int64) json.RawMessage {
	return missedOrderCancelled(seq, map[string]any{"reason": "Nothing is left to do.", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"})
}

func missedOrderOtherNotice(seq int64) json.RawMessage {
	return issueEvent(writeChild, seq, intake.StopReachedEventType, listedProofPerson, map[string]any{"by": "CAPTURE-861", "by_seq": 5, "cause": "backlog"})
}

func missedOrderWithdrawal(seq int64) json.RawMessage {
	return issueEvent(writeChild, seq, "result.retracted", listedProofPerson, map[string]any{"issue": writeChild, "check_issue": writeChild,
		"result_id": missedReopenFirstResult, "check_block_id": "verify-doc", "commit_sha": missedReopenHead})
}

func missedOrderDaemonMove(seq int64, status string) json.RawMessage {
	return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}, status,
		map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"status", "closed_at"}, "closed_at": nil})
}

func missedOrderByManager(seq int64, status string) json.RawMessage {
	return nativeStatusMove(writeChild, seq, nativeManager, status, map[string]any{"parent": writeRoot, "rank": "B"})
}

func missedOrderUnverified(seq int64) json.RawMessage {
	return bytes.Replace(missedOrderCancelled(seq, map[string]any{}), []byte(`{"disposition":"cancelled"}`), []byte("null"), 1)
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

func missedOrderParentRemoved(seq int64, status string) json.RawMessage {
	return missedOrderMove(seq, status, map[string]any{"changed": []string{"parent"}, "parent": nil})
}

func missedOrderIsNotice(raw json.RawMessage) bool {
	return bytes.Contains(raw, []byte(`"type":"`+intake.StopReachedEventType+`"`))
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
			later: []json.RawMessage{missedOrderReasoned(5),
				missedReopenTodo(6), listedProofNotice(7, 9)}},
		{name: "the stop after a close that nothing verified", brief: true, read: 7,
			later: []json.RawMessage{missedOrderUnverified(5), missedReopenTodo(6), listedProofNotice(7, 9)}},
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
		{name: "the stop after a park, a second closed period and its todo", read: 7,
			whole: []json.RawMessage{missedOrderBegin(), missedReopenClose(2), missedOrderOutOfClose(3, "backlog"), missedReopenClose(4),
				missedReopenFailure(5, missedReopenSecondResult), missedReopenTodo(6), listedProofNotice(7, 9)}},
		{name: "the stops of two sources after one todo", read: 5,
			whole: []json.RawMessage{missedOrderBegin(), missedReopenClose(2), missedReopenTodo(3), listedProofNotice(4, 9),
				missedOrderOtherNotice(5)}},
		{name: "a failure withdrawn after the stop", grows: true, lastStop: 5, read: 6,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, "ses-other"), listedProofNotice(5, 9),
				missedOrderWithdrawal(6))},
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
				missedOrderOtherNotice(4)}},
		{name: "the stop after one todo of a child that an older stop holds", held: true, read: 5, later: []json.RawMessage{listedProofNotice(5, 9)}},
		{name: "the stop after a move of the closed child to in_progress", read: 5,
			whole: append(missedOrderClosed(), missedOrderOutOfClose(4, "in_progress"), listedProofNotice(5, 9))},
		{name: "the child's own park out of a closed period", read: 4, whole: append(missedOrderClosed(), missedOrderOutOfClose(4, "backlog"))},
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
		{name: "the stop after the daemon's own todo of a working child that no task binds", open: true, unbound: true, read: 3,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderDaemonTodo(2), listedProofNotice(3, 9)}},
		{name: "the park after the daemon's own todo of a working child that no task binds", open: true, unbound: true, read: 3,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderDaemonTodo(2), missedOrderMove(3, "backlog", nil)}},
		{name: "the stop after a session's todo of a child that no task binds", brief: true, unbound: true, read: 5,
			whole: append(missedOrderClosed(), missedOrderTodoBy(4, "ses-other"), listedProofNotice(5, 9))},
		{name: "the stop after a session's todo of a closed child that a person's park holds", brief: true, open: true, taken: 4, read: 6,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderMove(2, "backlog", nil), missedReopenClose(3), missedReopenFailure(4, missedReopenFirstResult),
				missedOrderTodoBy(5, "ses-other"), listedProofNotice(6, 9)}},
		{name: "a park before the daemon's own todo of a child that stands at todo", open: true, taken: 2, lastStop: 3, read: 4,
			whole: []json.RawMessage{missedOrderBegin(), missedReopenTodo(2), missedOrderMove(3, "backlog", nil), missedOrderDaemonTodo(4)}},
		{name: "a stop after a todo that follows a close nothing verified", open: true, read: 5,
			whole: []json.RawMessage{missedOrderBegin(), missedReopenTodo(2), missedOrderUnverified(3), missedReopenTodo(4), listedProofNotice(5, 9)}},
		{name: "the stop after a move under another parent", brief: true, read: 6, later: []json.RawMessage{missedOrderMoved(5, "todo"), listedProofNotice(6, 9)}},
		{name: "the stop after a missed close and a move under another parent", brief: true, open: true, read: 6,
			later: []json.RawMessage{missedOrderMoved(5, "todo"), listedProofNotice(6, 9)}},
		{name: "the stop after a closed period under another parent", open: true, read: 6,
			kept: []string{"issue_suspend 1, CAPTURE-871 notice", "issue_suspend 2, CAPTURE-871 notice child-closed 1, CAPTURE-871 notice",
				"end_session 6", "end_session 6, CAPTURE-871 supervise issue_close 6",
				"events taken besides results [5 6]", "failure " + missedReopenFirstResult + " found in 2, carried by 3\nevents taken besides results [3 5 6]"},
			whole: []json.RawMessage{missedOrderBegin(), missedOrderMoved(2, "in_progress"), missedOrderUnderOther(missedReopenClose(3)), missedReopenFailure(4, missedReopenFirstResult),
				missedOrderUnderOther(missedReopenTodo(5)), listedProofNotice(6, 9)}},
		{name: "the stop after a cancelled close under another parent", brief: true, open: true, read: 5,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderMoved(2, "in_progress"),
				missedOrderUnderOther(missedOrderReasoned(3)),
				missedOrderUnderOther(missedReopenTodo(4)), listedProofNotice(5, 9)}},
		{name: "a failure and a park before the removal of the parent", lastStop: 4,
			whole: append(missedOrderClosed(), missedOrderOutOfClose(4, "backlog"), missedOrderParentRemoved(5, "backlog"))},
		{name: "a failure, the todo that reopens its child and a stop before the removal of the parent", lastStop: 5,
			later: []json.RawMessage{listedProofNotice(5, 9), missedOrderParentRemoved(6, "todo")}},
		{name: "a close that nothing verified and a park before the removal of the parent", open: true, lastStop: 3,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderUnverified(2), missedOrderOutOfClose(3, "backlog"), missedOrderParentRemoved(4, "backlog")}},
		{name: "a fold and a park before the removal of the parent", open: true, lastStop: 3,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderFold(2), missedOrderOutOfClose(3, "backlog"), missedOrderParentRemoved(4, "backlog")}},
		{name: "a close that nothing verified and a park before the removal of a parent that no task binds", open: true, unbound: true, lastStop: 3,
			limits: []missedLimit{{name: "a missed close before the removal of a parent that no task binds"}},
			whole:  []json.RawMessage{missedOrderBegin(), missedOrderUnverified(2), missedOrderOutOfClose(3, "backlog"), missedOrderParentRemoved(4, "backlog")}},
		{name: "a failure and a park before the removal of the parent of a child that no task binds", brief: true, unbound: true, lastStop: 4,
			kept:  []string{"\nevents taken besides results", "\nfailure " + missedReopenFirstResult + " found in 2, carried by 0\nevents taken besides results"},
			whole: append(missedOrderClosed(), missedOrderOutOfClose(4, "backlog"), missedOrderParentRemoved(5, "backlog"))},
	})
}

func TestAMissedTodoBetweenStopsSettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	requireEachOrderSettlesAlike(t, []missedOrderCase{
		{name: "a todo between two stops of one source", resumes: true, open: true,
			whole: []json.RawMessage{missedOrderBegin(), listedProofNotice(2, 9), missedOrderMove(3, "todo", nil), listedProofNotice(4, 10)}},
		{name: "a todo after two stops of one source and the todo between them", open: true, lastStop: 4,
			whole: []json.RawMessage{missedOrderBegin(), listedProofNotice(2, 9), missedOrderMove(3, "todo", nil), listedProofNotice(4, 10),
				missedOrderMove(5, "in_progress", nil), missedOrderMove(6, "todo", nil)}},
		{name: "a todo between the park of a child that a walk holds and another source's stop", resumes: true, open: true, walked: true, taken: 1,
			whole: []json.RawMessage{missedOrderBegin(), listedProofNotice(2, 9), missedOrderMove(3, "backlog", nil), missedOrderMove(4, "todo", nil), missedOrderOtherNotice(5)}},
		{name: "a session's todo between its own park and a stop", resumes: true, open: true,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderByManager(2, "backlog"), missedOrderByManager(3, "todo"), listedProofNotice(4, 9)}},
		{name: "a session's todo between a person's park and a stop", open: true,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderMove(2, "backlog", nil), missedOrderByManager(3, "todo"), listedProofNotice(4, 9)}},
	})
}

func TestAMissedWithdrawalOrUnverifiedCloseSettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	requireEachOrderSettlesAlike(t, []missedOrderCase{
		{name: "a failure withdrawn after the todo that reopened its child", open: true, taken: 4, whole: append(missedOrderClosed(), missedReopenTodo(4), missedOrderWithdrawal(5), listedProofNotice(6, 9))},
		{name: "a failure withdrawn after the daemon moved its child to in progress", open: true, taken: 2,
			whole: append(missedOrderClosed(), missedOrderDaemonMove(4, "in_progress"), missedOrderWithdrawal(5), listedProofNotice(6, 9))},
		{name: "the park after a close that nothing verified of a child that no task binds", open: true, unbound: true,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderUnverified(2), missedOrderOutOfClose(3, "backlog")}},
		{name: "the park after a cancelled close of a child that no task binds", open: true, unbound: true,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderReasoned(2), missedOrderOutOfClose(3, "backlog")}},
		{name: "the park after a fold of a child that no task binds", open: true, unbound: true,
			whole: []json.RawMessage{missedOrderBegin(), missedOrderFold(2), missedOrderOutOfClose(3, "backlog")}},
	})
}

func TestAMissedStopOfAClosedRootUnderAParentSettlesAsItsEventsDoInOrder(t *testing.T) {
	t.Parallel()
	unlabelled := func(history []json.RawMessage) []json.RawMessage {
		for i := range history {
			history[i] = bytes.ReplaceAll(history[i], []byte(`"labels":["`+dispatch.LegionLabel+`"]`), []byte(`"labels":[]`))
		}
		return history
	}
	closed := func(later ...json.RawMessage) []json.RawMessage {
		return append([]json.RawMessage{missedOrderBegin(), missedReopenClose(2)}, later...)
	}
	title := missedOrderMove(5, "todo", map[string]any{"changed": []string{"title"}})
	requireEachOrderSettlesAlike(t, []missedOrderCase{
		{name: "the stop after one todo", rooted: true, whole: closed(missedReopenTodo(3), listedProofNotice(4, 9))},
		{name: "the stop after one todo without the label", rooted: true, whole: unlabelled(closed(missedReopenTodo(3), listedProofNotice(4, 9)))},
		{name: "a later edit finds the stop after one todo without the label", rooted: true, lastStop: 4,
			whole: unlabelled(closed(missedReopenTodo(3), listedProofNotice(4, 9), title))},
		{name: "the root's own park after one todo", rooted: true, whole: closed(missedReopenTodo(3), missedOrderMove(4, "backlog", nil))},
		{name: "the stop after a failure and one todo", rooted: true, later: []json.RawMessage{listedProofNotice(5, 9)}},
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
			lastStop := cmp.Or(tc.lastStop, last)
			stopsOnNotice := missedOrderIsNotice(history[lastStop-1])
			rig := func(t *testing.T) missedReopenRig {
				r := newMissedOrderRig(t, tc.open, history)
				root := writeRoot
				putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: missedReopenOtherParent, Tree: writeRoot, Project: "CAPTURE", Title: missedReopenOtherParent,
					Parent: &root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1,
					HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				if tc.unbound {
					r.unbound, r.served.Parent = true, nil
				}
				if tc.rooted {
					if _, err := r.w.pool.Exec(t.Context(), `update issues set tree = key, handed_over = $2 where key = $1`,
						writeChild, bytes.Contains(history[0], []byte(`"labels":["`+dispatch.LegionLabel))); err != nil {
						t.Fatalf("make %s the root of its own tree: %v", writeChild, err)
					}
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
				taken := int64(tc.taken)
				if tc.walked {
					taken++
				}
				for seq := int64(2); seq <= taken; seq++ {
					r.show(seq)
					r.deliver(seq)
				}
				if tc.walked {
					r.forgetNotice(taken)
				}
				return r
			}
			start := int64(tc.taken) + 1
			var want, mirrored, wantAtStop, mirroredAtStop string
			var reached, free, freeInOrder bool
			for _, inOrder := range []struct {
				name  string
				skip  bool
				after func(missedReopenRig)
				left  *string
				stop  *string
			}{
				{name: "each event delivered in order", after: func(missedReopenRig) {}, left: &want, stop: &wantAtStop},
				{name: "each event delivered in order beside the mirror", skip: tc.brief, after: missedReopenRig.mirror, left: &mirrored, stop: &mirroredAtStop},
			} {
				if inOrder.skip {
					continue
				}
				if !t.Run(inOrder.name, func(t *testing.T) {
					r := rig(t)
					if tc.taken == 0 {
						start = readIssue(t, r.w.pool, writeChild).LastDispatchSeq + 1
					}
					child := readIssue(t, r.w.pool, writeChild)
					free = child.StoppedBy == ""
					reached = child.Status != record.DoneStatus || !free
					for seq := start; seq <= last; seq++ {
						r.show(seq)
						inOrder.after(r)
						r.deliver(seq)
						if seq == tc.lastStop {
							*inOrder.stop = r.custody()
						}
					}
					*inOrder.left, freeInOrder = r.custody(), r.free()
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
			read := cmp.Or(tc.read, last)
			notices := slices.ContainsFunc(history[start-1:], missedOrderIsNotice)
			grown := func(commit int) func(missedReopenRig) {
				return func(r missedReopenRig) {
					r.show(last - 1)
					r.interrupt(fmt.Sprintf("= %d", commit), func() {
						if err := r.take(last - 1); err != nil && !strings.Contains(err.Error(), "interrupted before a commit") {
							r.t.Fatalf("the read that dies before commit %d: %v", commit, err)
						}
					})
					r.show(last)
					r.deliver(last - 1)
				}
			}
			for _, order := range []struct {
				name   string
				skip   bool
				walks  bool
				lists  bool
				want   string
				atStop string
				leaves []string
				run    func(missedReopenRig)
			}{
				{name: "one late read", run: func(r missedReopenRig) { r.deliver(read) }},
				{name: "a late read of the first event it missed", skip: tc.brief, run: func(r missedReopenRig) { r.deliver(start) }},
				{name: "a listing", skip: tc.brief, lists: true, run: func(r missedReopenRig) {
					before := r.custody()
					if r.list(); r.custody() == before {
						r.deliver(read)
					}
				}},
				{name: "a late read while the mirror is ahead", skip: tc.brief, want: kept.Replace(mirrored), atStop: mirroredAtStop,
					run: func(r missedReopenRig) { r.mirror(); r.deliver(read) }},
				{name: "a late read that fails before each commit", skip: tc.brief,
					run: func(r missedReopenRig) { r.interrupt("% 2 = 1", func() { r.deliver(read) }) }},
				{name: "a late read of notices marked with no effect", skip: tc.brief || !notices || reached,
					run: func(r missedReopenRig) { r.markNotices(start); r.deliver(read) }},
				{name: "a late read of notices marked with no effect that fails before each commit", skip: tc.brief || !notices || reached,
					run: func(r missedReopenRig) { r.markNotices(start); r.interrupt("% 2 = 1", func() { r.deliver(read) }) }},
				{name: "a late read after the last notice was taken alone", skip: tc.brief || !stopsOnNotice || !reached, walks: true, leaves: []string{missedOrderActor, missedOrderOutbox},
					run: func(r missedReopenRig) { r.takeNoticeAlone(lastStop); r.deliver(read) }},
				{name: "a late read after a walk of the last stop", skip: tc.brief || !stopsOnNotice || !reached || !free, walks: true, leaves: []string{missedOrderActor, missedOrderOutbox},
					run: func(r missedReopenRig) { r.takeNoticeAlone(lastStop); r.forgetNotice(lastStop); r.deliver(read) }},
				{name: "a log that grows after a read died before its first commit", skip: !tc.grows, run: grown(1)},
				{name: "a log that grows after a read died before its second commit", skip: !tc.grows, run: grown(2)},
				{name: "a log that grows after a read died before its third commit", skip: !tc.grows, run: grown(3)},
			} {
				if order.skip {
					continue
				}
				t.Run(order.name, func(t *testing.T) {
					t.Parallel()
					limits := slices.DeleteFunc(slices.Clone(tc.limits), func(limit missedLimit) bool {
						return limit.takenFirst && !order.walks || limit.listed && !order.lists
					})
					limited := len(limits) > 0
					mayBeFree := freeInOrder || slices.ContainsFunc(limits, func(limit missedLimit) bool { return limit.unheld })
					var resumers map[string]dispatch.Actor
					t.Run("late", func(t *testing.T) {
						r := rig(t)
						r.show(last)
						leaves := slices.Concat(tc.leaves, order.leaves)
						if tc.walked {
							leaves = append(leaves, missedOrderActor, missedOrderOutbox)
						}
						compared := func(custody string) string {
							if order.walks || tc.walked {
								custody = missedOrderReceipts.ReplaceAllString(missedOrderHolder.ReplaceAllString(custody, "stopped by a stop"), "")
							}
							return missedOrderWithout(custody, leaves...)
						}
						custody := func() string { return compared(r.custody()) }
						want := compared(cmp.Or(order.want, late))
						atStop := compared(cmp.Or(order.atStop, wantAtStop))
						if !tc.owed {
							atStop = missedOrderWithFailuresOf(atStop, want)
						}
						order.run(r)
						whole := r.custody()
						if limited {
							r.requireNoWork(mayBeFree)
						} else if got := compared(whole); got != want && !(tc.grows && got == atStop) {
							t.Errorf("%s left\n%s\nwant:\n%s", order.name, got, want)
						}
						if tc.resumes || missedOrderWithout(whole, missedOrderOutbox) != missedOrderWithout(cmp.Or(order.want, late), missedOrderOutbox) {
							resumers = r.resumers()
						}
						if limited {
							resumers = map[string]dispatch.Actor{missedOrderPersonsTodo: listedProofPerson}
						}
						for seq := start; seq <= last; seq++ {
							r.deliver(seq)
						}
						if limited {
							r.requireNoWork(mayBeFree)
						} else if got := custody(); got != want {
							t.Errorf("the later delivery of each event left\n%s\nwant what each event leaves in order:\n%s", got, want)
						}
						r.requireListingFree()
					})
					for name, by := range resumers {
						var got, want string
						if !t.Run("late, then "+name, func(t *testing.T) {
							r := rig(t)
							r.show(last)
							order.run(r)
							for seq := lastStop + 1; seq <= last; seq++ {
								r.deliver(seq)
							}
							got = r.resume(by).standing()
						}) || !t.Run("in order, then "+name, func(t *testing.T) {
							r := rig(t)
							for seq := start; seq <= last; seq++ {
								r.show(seq)
								r.deliver(seq)
							}
							want = r.resume(by).standing()
						}) {
							continue
						}
						if got != want {
							t.Errorf("%s, then %s, left\n%s\nwant what each event leaves in order:\n%s", order.name, name, got, want)
						}
					}
				})
			}
			if !tc.brief && missedOrderIsNotice(history[last-1]) {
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
					if got := r.custody(); missedOrderWithout(got, tc.leaves...) != missedOrderWithout(want, tc.leaves...) {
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
