package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The daemon must not overwrite a newer authorized Dispatch move with a queued status write.
const (
	ownerMoveRoot       = "LEGION-1"
	ownerMoveChild      = "LEGION-2"
	ownerMoveArchitect  = "ses-root-architect"
	ownerMoveController = "ses-controller"
	ownerMoveWorker     = "ses-child-implementer"
)

// setBackYieldedLine is the line the outbox logs when a set-back finishes without writing, because
// a status change came after the write it undoes.
const setBackYieldedLine = "outbox set-back finished without writing: the issue's status changed after the write it undoes"

// issueLogEntry is one event of the child's Dispatch event log: at seq, of type typ, by actor. status
// is the issue's status after the event, and changed the fields the write moved. changed is nil for
// a write that moved no field, a write of the status the issue already shows among them, since
// Dispatch then leaves the list out (its IssueEventPayload carries it with omitzero).
type issueLogEntry struct {
	seq     int64
	typ     string
	actor   dispatch.Actor
	status  string
	title   string
	changed []string
}

// issueLogDispatch is the child as Dispatch shows it, from one event log. IssueRow answers the
// status of the last event and its sequence. SetStatusAt writes only at the sequence of the read it
// is given, and refuses a write at any other sequence with ISSUE_CHANGED, as Dispatch does.
// EventsAfter serves the log after a sequence in Dispatch's own shape, and IssueEvent an event of it
// by its id. Each write the daemon makes is an event of its own session. onRead runs once, before
// the first IssueRow answers, and onWrite once, before the first SetStatusAt reads its sequence. A
// row sets one of them to add the controller's events while a set-back is in flight, its lease taken:
// before its read, or between its read and its write.
type issueLogDispatch struct {
	outboxDispatch
	log             []issueLogEntry
	onRead, onWrite func()
}

func (d *issueLogDispatch) last() issueLogEntry { return d.log[len(d.log)-1] }

// append adds the event of actor's write of status to the log, as Dispatch records it: a close of
// an open issue is issue.closed, every other write is issue.updated, and changed names the status,
// and closed_at across a close or a reopen, only when the status moved.
func (d *issueLogDispatch) append(actor dispatch.Actor, status string) issueLogEntry {
	before := d.last().status
	entry := issueLogEntry{seq: d.last().seq + 1, typ: "issue.updated", actor: actor, status: status}
	if status != before {
		entry.changed = []string{"status"}
		if status == record.DoneStatus || before == record.DoneStatus {
			entry.changed = append(entry.changed, "closed_at")
		}
	}
	if status == record.DoneStatus && before != record.DoneStatus {
		entry.typ = "issue.closed"
	}
	d.log = append(d.log, entry)
	return entry
}

// raw is entry as Dispatch's event log serves it, the shape its durable stream carries.
func (d *issueLogDispatch) raw(entry issueLogEntry) json.RawMessage {
	parent := ownerMoveRoot
	title := entry.title
	if title == "" {
		title = ownerMoveChild
	}
	event := map[string]any{
		"id": entry.seq, "issue_key": ownerMoveChild, "project": "LEGION", "seq": entry.seq, "type": entry.typ,
		"actor": map[string]string{"kind": entry.actor.Kind, "id": entry.actor.ID}, "notify": false,
		"created_at": time.Date(2026, 11, 20, 0, 0, int(entry.seq), 0, time.UTC),
		"payload": map[string]any{
			"key": ownerMoveChild, "status": entry.status, "title": title, "parent": parent, "rank": "B",
			"labels": []string{}, "resolved_repo": "acme/widgets", "blocked_by": []string{}, "claim": nil,
			"last_seq": entry.seq, "changed": entry.changed,
		},
	}
	if entry.changed == nil {
		delete(event["payload"].(map[string]any), "changed")
	} else if entry.actor.ID == ownerMoveController && slices.Contains(entry.changed, "status") {
		event["payload"].(map[string]any)["status_rights"] = true
	}
	raw, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	return raw
}

func (d *issueLogDispatch) IssueRow(context.Context, string) (dispatch.Issue, error) {
	if read := d.onRead; read != nil {
		d.onRead = nil
		read()
	}
	parent := ownerMoveRoot
	last := d.last()
	return dispatch.Issue{Key: ownerMoveChild, Status: last.status, Title: ownerMoveChild, Rank: "B", Parent: &parent,
		ResolvedRepo: "acme/widgets", LastSeq: last.seq}, nil
}

func (d *issueLogDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

func (d *issueLogDispatch) SetStatusAt(_ context.Context, read dispatch.Issue, status string) (dispatch.Issue, error) {
	if write := d.onWrite; write != nil {
		d.onWrite = nil
		write()
	}
	if read.LastSeq != d.last().seq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
	}
	d.append(dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}, status)
	return d.IssueRow(context.Background(), ownerMoveChild)
}

// SetStatusMarked is this stand-in's own SetStatusAt too: without it the embedded stand-in's own
// would take the write, and the log would show none.
func (d *issueLogDispatch) SetStatusMarked(ctx context.Context, read dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, read, status)
}

func (d *issueLogDispatch) EventsAfter(_ context.Context, _ string, after int64) ([]json.RawMessage, error) {
	var events []json.RawMessage
	for _, entry := range d.log {
		if entry.seq > after {
			events = append(events, d.raw(entry))
		}
	}
	return events, nil
}

func (d *issueLogDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	events := make([]json.RawMessage, 0, len(d.log))
	for _, entry := range d.log {
		events = append(events, d.raw(entry))
	}
	return storedEvent(events, key, id)
}

// ownerMoveRig is the tree the test runs, the daemon's two handlers that a Dispatch event goes
// through, and the outbox that runs the child's status rows against the fake Dispatch.
type ownerMoveRig struct {
	t         *testing.T
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	dispatch  *issueLogDispatch
	runner    *outbox
	logs      *testlog.Buffer
	// applied is the sequence of the last event of the log the handlers took.
	applied int64
}

// newOwnerMoveRig records the root and the child in implementing at in_progress, each holding its
// slot and the root's tree running, with the root's architect and the child's implementer claimed.
// Dispatch shows the child at in_progress, the daemon's own write at sequence 1, which the record
// took.
func newOwnerMoveRig(t *testing.T) *ownerMoveRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 10, "LEGION", quietLogger())
	parent := ownerMoveRoot
	for _, issue := range []record.Issue{
		{Key: ownerMoveRoot, Tree: ownerMoveRoot, HandedOver: true, Rank: "A"},
		{Key: ownerMoveChild, Tree: ownerMoveRoot, Parent: &parent, Rank: "B"},
	} {
		issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Project, issue.Title = "acme/widgets", "main", "acme/widgets", "LEGION", issue.Key
		issue.Phase, issue.Generation, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = phase.Implementing, 1, "in_progress", "in_progress", 1
		putOutboxIssue(t, pool, records, issue)
	}
	holdSlot(t, pool, ownerMoveRoot, ownerMoveChild)
	openTree(t, pool, "LEGION", ownerMoveRoot)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	for _, c := range []struct {
		issue   string
		role    claim.Role
		session string
	}{{ownerMoveRoot, claim.RoleArchitect, ownerMoveArchitect}, {ownerMoveChild, claim.RoleImplementer, ownerMoveWorker}} {
		token, err := claim.NewToken(project, c.issue, c.role)
		if err != nil {
			t.Fatalf("the %s claim token of %s: %v", c.role, c.issue, err)
		}
		if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $4, $5, 1, $6, '', 'working', 0, 0, 0, 0)`,
			string(token), project, ownerMoveRoot, c.issue, string(c.role), c.session); err != nil {
			t.Fatalf("record the %s claim of %s: %v", c.role, c.issue, err)
		}
	}
	fake := &issueLogDispatch{log: []issueLogEntry{{seq: 1, typ: "issue.updated",
		actor: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}, status: "in_progress", changed: []string{"status"}}}}
	logs := &testlog.Buffer{}
	return &ownerMoveRig{t: t, pool: pool, records: records, engine: engine, admission: admission, dispatch: fake, logs: logs, applied: 1,
		runner: &outbox{pool: pool, records: records, dispatch: fake, handlers: []intake.Handler{engine, admission},
			dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}}
}

func (r *ownerMoveRig) controller(status string) int64 {
	r.t.Helper()
	entry := r.dispatch.append(dispatch.Actor{Kind: "session", ID: ownerMoveController}, status)
	r.catchUp()
	return entry.seq
}

// Keep a queued child set-back in the fixture without requiring the new daemon to create one.
func (r *ownerMoveRig) legacySetBack() int64 {
	r.t.Helper()
	entry := r.dispatch.append(dispatch.Actor{Kind: "session", ID: ownerMoveWorker}, "backlog")
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set dispatch_status = $1, last_dispatch_seq = $2 where key = $3`,
			entry.status, entry.seq, ownerMoveChild); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(ownerMoveChild, record.ReassertStatusWrite("in_progress", entry.status, entry.seq), time.Now())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		r.t.Fatalf("seed the queued child set-back: %v", err)
	}
	r.applied = entry.seq
	return entry.seq
}

// catchUp applies each event of the log after the last one the handlers took, oldest first,
// decoded as the daemon's consumer decodes it, so the daemon's own writes come back with its actor.
func (r *ownerMoveRig) catchUp() {
	r.t.Helper()
	for _, entry := range r.dispatch.log {
		if entry.seq <= r.applied {
			continue
		}
		fact, _, err := intake.DecodeDispatchEvent("LEGION", ownerMoveChild, r.dispatch.raw(entry))
		if err != nil {
			r.t.Fatalf("decode event %d: %v", entry.seq, err)
		}
		result, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", fmt.Sprintf("%s-%d", ownerMoveChild, entry.seq), fact, r.engine, r.admission)
		if err != nil || result.Refusal != nil {
			r.t.Fatalf("apply event %d (%s of %s by %s) = %+v, %v", entry.seq, entry.typ, entry.status, entry.actor.Name(), result.Refusal, err)
		}
		settleOwedPasses(r.t, r.pool, r.engine, r.admission)
		r.applied = entry.seq
	}
}

// Place the controller's writes on either side of the first read to exercise both outbox fences.
func (r *ownerMoveRig) inFlight(beforeRead bool, first *int64, moves ...string) {
	r.t.Helper()
	move := func() {
		for i, status := range moves {
			seq := r.controller(status)
			if i == 0 {
				*first = seq
			}
		}
	}
	if beforeRead {
		r.dispatch.onRead = move
		return
	}
	r.dispatch.onWrite = move
}

// run drains the child's status lane as the outbox runs it, then lets the handlers take the events
// the daemon's writes added. A row that set an in-flight order must have met it, or the row ran in
// another order than the one it names.
func (r *ownerMoveRig) run() {
	r.t.Helper()
	if drained, _ := r.runner.drain(context.Background(), ownerMoveChild, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		r.t.Fatalf("the child's status lane did not drain: %s", r.logs.String())
	}
	if r.dispatch.onRead != nil || r.dispatch.onWrite != nil {
		r.t.Fatalf("no status row reached the read or write at which the controller moves the child")
	}
	r.catchUp()
}

// statusWritesLeft is each status write the outbox still holds for the child, due or not, leased or
// not.
func (r *ownerMoveRig) statusWritesLeft() []record.StatusWrite {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = $2 order by id`,
		ownerMoveChild, string(record.OutboxKindDispatchStatus))
	if err != nil {
		r.t.Fatalf("read the child's status rows: %v", err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		r.t.Fatalf("read the child's status rows: %v", err)
	}
	var writes []record.StatusWrite
	for _, payload := range payloads {
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindDispatchStatus, Issue: ownerMoveChild, Payload: payload})
		if err != nil {
			r.t.Fatalf("decode a status row of the child: %v", err)
		}
		writes = append(writes, decoded.(record.StatusWrite))
	}
	return writes
}

// daemonWritesAfter is each status the daemon wrote on the child after sequence seq.
func (r *ownerMoveRig) daemonWritesAfter(seq int64) []string {
	var writes []string
	for _, entry := range r.dispatch.log {
		if entry.seq > seq && entry.actor.ID == dispatch.DaemonSession(ownerMoveChild) {
			writes = append(writes, entry.status)
		}
	}
	return writes
}

// Read Dispatch before the record so a late outbox overwrite fails even if its echo has not applied.
func (r *ownerMoveRig) holds(status string, move int64) {
	r.t.Helper()
	r.holdsRecorded(status, status, move)
}

// The board's status and the daemon's phase can diverge when only a person may confirm no merge.
func (r *ownerMoveRig) holdsRecorded(status, recorded string, move int64) {
	r.t.Helper()
	if writes := r.daemonWritesAfter(move); len(writes) != 0 {
		r.t.Fatalf("the daemon wrote %v on the child after the controller's move, want nothing: Dispatch ends at %s, and the controller's moves end at %s",
			writes, r.dispatch.last().status, status)
	}
	if shown := r.dispatch.last().status; shown != status {
		r.t.Fatalf("Dispatch ends with the child at %s, want the controller's %s", shown, status)
	}
	child := storedIssueOf(r.t, context.Background(), r.pool, r.records, ownerMoveChild)
	if child.Phase != phase.Done || child.Status != recorded {
		r.t.Fatalf("the child's record = phase %s, status %s, want %s at phase done", child.Phase, child.Status, recorded)
	}
	for _, write := range r.statusWritesLeft() {
		if write.Status != status {
			r.t.Fatalf("the outbox still holds %+v for the child, a write over the controller's %s", write, status)
		}
	}
}

// The first later change must be the one that cancelled the write, even if the final status is unchanged.
func (r *ownerMoveRig) yielded(move int64) {
	r.t.Helper()
	lines := loggedMessages(r.t, r.logs.String(), setBackYieldedLine)
	if len(lines) != 1 || lines[0]["issue"] != ownerMoveChild || lines[0]["seq"] != float64(move) || lines[0]["actor"] != "session:"+ownerMoveController {
		r.t.Fatalf("the set-back logged %v, want one %q naming %s, the controller's move at %d and its session", lines, setBackYieldedLine, ownerMoveChild, move)
	}
}

// restored is the worker's status set back: Dispatch shows the record's in_progress again, the
// daemon wrote it once after seq, the record still runs the child, and the outbox holds no status
// row of it.
func (r *ownerMoveRig) restored(after int64) {
	r.t.Helper()
	if writes := r.daemonWritesAfter(after); !slices.Equal(writes, []string{"in_progress"}) {
		r.t.Fatalf("the daemon wrote %v on the child, want the record's in_progress once", writes)
	}
	if shown := r.dispatch.last().status; shown != "in_progress" {
		r.t.Fatalf("Dispatch ends with the child at %s, want the record's in_progress", shown)
	}
	child := storedIssueOf(r.t, context.Background(), r.pool, r.records, ownerMoveChild)
	if !workflow.InWorkflow(*child) || child.Phase != phase.Implementing || child.Status != "in_progress" {
		r.t.Fatalf("the child's record = phase %s, status %s, want it still implementing at in_progress", child.Phase, child.Status)
	}
	if left := r.statusWritesLeft(); len(left) != 0 {
		r.t.Fatalf("the outbox still holds %+v for the child, want nothing", left)
	}
}

// A queued set-back must yield to a later status change, even when a second change restores the
// board status it first read. An edit or no-op at that same status does not cancel the write.
func TestAnAuthorizedChildStatusStandsOverAStatusWriteTheDaemonQueuedOrHasInFlight(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(r *ownerMoveRig)
	}{
		{"queued phase status, then controller done", func(r *ownerMoveRig) {
			// The workflow moved the child to testing and queued the write, which no lane has taken.
			if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				child, err := r.records.Issue(ctx, tx, ownerMoveChild)
				if err != nil {
					return err
				}
				child.Status = "testing"
				if _, err := seedIssueAt(ctx, tx, r.records, *child, phase.Testing); err != nil {
					return err
				}
				queued, err := record.NewOutboxRow(ownerMoveChild, record.OrdinaryStatusWrite("testing", "in_progress", ""), time.Now())
				if err != nil {
					return err
				}
				return r.records.Enqueue(ctx, tx, queued)
			}); err != nil {
				r.t.Fatalf("queue the child's move to testing: %v", err)
			}
			move := r.controller(record.DoneStatus)
			r.run()
			r.holds(record.DoneStatus, move)
		}},
		{"queued set-back, then controller done", func(r *ownerMoveRig) {
			r.legacySetBack()
			move := r.controller(record.DoneStatus)
			r.run()
			r.holds(record.DoneStatus, move)
		}},
		{"set-back read, then controller done", func(r *ownerMoveRig) {
			r.legacySetBack()
			var move int64
			r.inFlight(false, &move, record.DoneStatus)
			r.run()
			r.holds(record.DoneStatus, move)
		}},
		{"set-back read, then controller icebox and backlog", func(r *ownerMoveRig) {
			r.legacySetBack()
			var move int64
			r.inFlight(false, &move, "icebox", "backlog")
			r.run()
			r.holds("backlog", move)
			r.yielded(move)
		}},
		{"set-back leased, then controller icebox and backlog before the first read", func(r *ownerMoveRig) {
			r.legacySetBack()
			var move int64
			r.inFlight(true, &move, "icebox", "backlog")
			r.run()
			r.holds("backlog", move)
			r.yielded(move)
		}},
		{"set-back read, then controller done and backlog", func(r *ownerMoveRig) {
			r.legacySetBack()
			var move int64
			r.inFlight(false, &move, record.DoneStatus, "backlog")
			r.run()
			// An authorized controller can change Dispatch's status but cannot confirm that work never merged.
			r.holdsRecorded("backlog", record.DoneStatus, move)
			r.yielded(move)
		}},
		{"queued set-back, then a title edit", func(r *ownerMoveRig) {
			first := r.legacySetBack()
			edit := r.dispatch.append(dispatch.Actor{Kind: "session", ID: ownerMoveController}, "backlog")
			edit.changed, edit.title = []string{"title"}, "Updated title"
			r.dispatch.log[len(r.dispatch.log)-1] = edit
			r.catchUp()
			r.run()
			r.restored(first)
		}},
		{"queued set-back, then a same-status event", func(r *ownerMoveRig) {
			first := r.legacySetBack()
			r.controller("backlog")
			r.run()
			r.restored(first)
		}},
		{"set-back read, then a same-status event, then controller done after the set-back", func(r *ownerMoveRig) {
			first := r.legacySetBack()
			var same int64
			r.inFlight(false, &same, "backlog")
			r.run()
			r.restored(first)
			move := r.controller(record.DoneStatus)
			r.run()
			r.holds(record.DoneStatus, move)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.run(newOwnerMoveRig(t))
		})
	}
}
