package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	nextChangeWriteChildTitle = "Gears mesh with the new axle"
	nextChangeWriteChildPull  = 81
	nextChangeWriteChildHead  = "8e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f81"
	nextChangeWriteChildMerge = "3e46e00000000000000000000000000000000081"
	nextChangeWriteCheck      = "c-axle-after-merge"
)

const nextChangeWriteVerification = "# Verification\n\n:::check{#" + nextChangeWriteCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` + "\nThe axles report their merge once it reaches main.\n:::\n"

const (
	outboxRowFailedLine      = "outbox row failed"
	outboxFinishFailedLine   = "outbox row finish not recorded; it runs again when its lease expires"
	outboxAlreadyAtLine      = "outbox status write found Dispatch already at its status and wrote nothing"
	outboxRouterNotFoundLine = "outbox next change's todo met a Dispatch that does not serve the marked status write; the row writes on PATCH, with no UUID, for the rest of this run"
)

type nextChangeWriteRig struct {
	*doneByChecksRig
	root, child    string
	proxy          *doneByChecksProxy
	rows           *statusRowGate
	events         *consumedEventHold
	finishes       *finishFailure
	change         *heldStatusRow
	row            record.OutboxRow
	promoted       nextChangeStanding
	promotedPhases []record.PhaseRow
}

type nextChangeStanding struct {
	generation, nextChange uint64
	changes                int
	phase                  phase.Phase
	status                 string
	hold                   *record.Hold
	gates                  map[record.DesignStep]record.DesignGate
}

func (r *nextChangeWriteRig) startChange() {
	t := r.t
	t.Helper()
	r.change = r.rows.hold(r.child, record.NextChangeStatusRow)
	failed := r.awaitResultFact(r.recordCheck(nextChangeWriteCheck, "fail", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(r.child, "the fail", failed, func(read doneByChecksRead) error {
		if block, held := read.check(nextChangeWriteCheck); !held || block.PassStands.Reason != dispatch.PassStandsReasonFail {
			return fmt.Errorf("%s answers %+v, want no for reason fail", nextChangeWriteCheck, block.PassStands)
		}
		return nil
	})
	r.row = r.change.reached(t, "the next change's start")
	r.awaitIssue(r.child, "admission's promotion of its next change", func(issue api.Issue) error {
		if issue.Generation != 2 || issue.Phase != phase.Planning || issue.Status != "in_progress" {
			return fmt.Errorf("it stands at generation %d in %s with %s, want generation 2 promoted into planning with in_progress",
				issue.Generation, issue.Phase, issue.Status)
		}
		return nil
	})
	r.promoted = r.standing()
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		r.promotedPhases, err = r.records.Phases(ctx, tx, r.child)
		return err
	})
	if r.promoted.nextChange != 2 || r.promoted.changes != 1 {
		t.Fatalf("%s once its change is promoted = %+v, want change 2 open, its first", r.child, r.promoted)
	}
	if write, ok := statusWriteOf(r.row); !ok || write.Status != "todo" {
		t.Fatalf("the held row %d of %s is %+v, want its next change's todo", r.row.ID, r.child, write)
	}
	t.Logf("%s stands at %+v, and its change's todo (outbox row %d) has not read Dispatch", r.child, r.promoted, r.row.ID)
}

func (r *nextChangeWriteRig) standing() nextChangeStanding {
	r.t.Helper()
	row := r.issueRow(r.child)
	var gates map[record.DesignStep]record.DesignGate
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		gates, err = r.records.GatesOf(ctx, tx, r.child)
		return err
	})
	return nextChangeStanding{generation: row.Generation, nextChange: row.NextChange, changes: row.NextChanges, phase: row.Phase,
		status: row.Status, hold: row.Hold, gates: gates}
}

func (r *nextChangeWriteRig) read(read func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, read); err != nil {
		r.t.Fatalf("read the daemon's store: %v", err)
	}
}

func (r *nextChangeWriteRig) identity() *record.StatusWriteID {
	r.t.Helper()
	var id *record.StatusWriteID
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.StatusWriteOfRow(ctx, tx, r.row.ID)
		return err
	})
	return id
}

func (r *nextChangeWriteRig) awaitIdentity() record.StatusWriteID {
	t := r.t
	t.Helper()
	var id *record.StatusWriteID
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		id = r.identity()
		return id != nil
	}) {
		t.Fatalf("the outbox row %d of %s's change's todo kept no identity of its write within %s", r.row.ID, r.child, stepRecordsWait)
	}
	return *id
}

func (r *nextChangeWriteRig) awaitOwnEventApplied(what string) record.StatusWriteID {
	t := r.t
	t.Helper()
	writeID := r.awaitIdentity().WriteID
	r.awaitApplied(what, r.child, func(event doneByChecksEvent) bool {
		return (event.Type == "issue.updated" || event.Type == "issue.closed") && r.issueOf(event).WriteID == writeID
	})
	id := r.awaitIdentity()
	t.Logf("the daemon applied the event of the write %s of %s's change's todo, read at sequence %d; the identity is matched at %d: %s",
		id.WriteID, r.child, id.ReadSeq, id.MatchedSeq, what)
	return id
}

func (r *nextChangeWriteRig) childEvents() []doneByChecksEvent {
	t := r.t
	t.Helper()
	const page = 200
	var all []doneByChecksEvent
	var after int64
	for {
		var events []doneByChecksEvent
		if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=%d", r.child, after, page), &events); err != nil {
			t.Fatalf("read the Dispatch events of %s: %v", r.child, err)
		}
		all = append(all, events...)
		if len(events) < page {
			return all
		}
		after = events[len(events)-1].Seq
	}
}

type eventIssue struct {
	Status  string   `json:"status"`
	Changed []string `json:"changed"`
	WriteID string   `json:"write_id"`
}

func (r *nextChangeWriteRig) issueOf(event doneByChecksEvent) eventIssue {
	r.t.Helper()
	var issue eventIssue
	if err := json.Unmarshal(event.Payload, &issue); err != nil {
		r.t.Fatalf("decode the payload of %s event %d of %s: %v", event.Type, event.Seq, r.child, err)
	}
	return issue
}

func (r *nextChangeWriteRig) ownEvent(id record.StatusWriteID) {
	t := r.t
	t.Helper()
	var carrying []doneByChecksEvent
	for _, event := range r.childEvents() {
		if (event.Type == "issue.updated" || event.Type == "issue.closed") && r.issueOf(event).WriteID == id.WriteID {
			carrying = append(carrying, event)
		}
	}
	if len(carrying) != 1 {
		t.Fatalf("%d events of %s carry the write %s, want exactly one: %+v", len(carrying), r.child, id.WriteID, carrying)
	}
	event, issue := carrying[0], r.issueOf(carrying[0])
	if event.Type != "issue.updated" || issue.Status != "todo" || !slices.Contains(issue.Changed, "status") || event.Seq <= id.ReadSeq ||
		event.Seq != id.MatchedSeq {
		t.Fatalf("the event of the write %s is %s at sequence %d leaving %s (changed %v), want the issue.updated of todo above %d, matched at %d",
			id.WriteID, event.Type, event.Seq, issue.Status, issue.Changed, id.ReadSeq, id.MatchedSeq)
	}
	t.Logf("Dispatch stored the write %s on its own event alone: issue.updated %d of %s, status todo", id.WriteID, event.Seq, r.child)
}

func (r *nextChangeWriteRig) movedNothing(what string) {
	t := r.t
	t.Helper()
	if got := r.standing(); !reflect.DeepEqual(got, r.promoted) {
		t.Fatalf("%s after %s = %+v, want it as it stood once its change was promoted, %+v", r.child, what, got, r.promoted)
	}
	if told := r.reentryTold(); len(told) != 0 {
		t.Fatalf("after %s the daemon told %v, want no re-entry of %s", what, told, r.child)
	}
	t.Logf("%s after %s still stands at generation %d in %s with %s and change %d open, and no architect was told of a re-entry",
		r.child, what, r.promoted.generation, r.promoted.phase, r.promoted.status, r.promoted.nextChange)
}

func (r *nextChangeWriteRig) reentryTold() []string {
	t := r.t
	t.Helper()
	reason := workflow.ChildReenteredNotice(r.child, r.root).Reason
	var told []string
	for _, key := range []string{r.root, r.child} {
		for _, published := range r.architectNotices(key, "child-status") {
			if published.Payload == reason {
				told = append(told, "published to "+key+"'s architect: "+reason)
			}
		}
	}
	rows, err := r.st.Pool().Query(context.Background(), "select payload from outbox where issue = $1 and kind = $2", r.child, string(record.OutboxKindNotice))
	if err != nil {
		t.Fatalf("read the notices the outbox holds for %s: %v", r.child, err)
	}
	defer rows.Close()
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a notice the outbox holds for %s: %v", r.child, err)
		}
		var notice struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(payload, &notice) == nil && notice.Reason == reason {
			told = append(told, "queued: "+reason)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notices the outbox holds for %s: %v", r.child, err)
	}
	return told
}

func (r *nextChangeWriteRig) rowFinished() bool {
	r.t.Helper()
	var held bool
	if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from outbox where id = $1)", r.row.ID).Scan(&held); err != nil {
		r.t.Fatalf("read the outbox row %d: %v", r.row.ID, err)
	}
	return !held
}

func (r *nextChangeWriteRig) awaitRowFinished(what string) {
	t := r.t
	t.Helper()
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, r.rowFinished) {
		t.Fatalf("the outbox row %d of %s's change's todo is still there %s after %s", r.row.ID, r.child, stepRecordsWait, what)
	}
	t.Logf("the outbox row %d of %s's change's todo finished: %s", r.row.ID, r.child, what)
}

func (r *nextChangeWriteRig) logged(msg string) int {
	r.t.Helper()
	return len(slices.DeleteFunc(loggedMessages(r.t, r.logs.String(), msg), func(entry map[string]any) bool {
		row, _ := entry["row"].(float64)
		return int64(row) != r.row.ID
	}))
}

func (r *nextChangeWriteRig) todoWrites() []proxiedWrite {
	var todo []proxiedWrite
	for _, write := range r.proxy.writesOf() {
		if write.status == "todo" {
			todo = append(todo, write)
		}
	}
	return todo
}

func (r *nextChangeWriteRig) oneMarkedWrite(id record.StatusWriteID, did string) {
	t := r.t
	t.Helper()
	writes := r.todoWrites()
	if len(writes) != 1 || writes[0].method != http.MethodPost || writes[0].writeID != id.WriteID || writes[0].expectedSequence != id.ReadSeq ||
		writes[0].did != did {
		t.Fatalf("the todo writes of %s the proxy was sent are %v, want one marked write %s at %d, %s", r.child, writes, id.WriteID, id.ReadSeq, did)
	}
}

func (r *nextChangeWriteRig) requestKeys(writeID string, sweep bool) int64 {
	t := r.t
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch's database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	keys := "legion:status-write:" + writeID + ":%"
	if sweep {
		deleted, err := conn.Exec(ctx, "delete from request_keys where idempotency_key like $1", keys)
		if err != nil {
			t.Fatalf("delete the request keys of the write %s from the scratch Dispatch: %v", writeID, err)
		}
		return deleted.RowsAffected()
	}
	var count int64
	if err := conn.QueryRow(ctx, "select count(*) from request_keys where idempotency_key like $1", keys).Scan(&count); err != nil {
		t.Fatalf("count the request keys of the write %s in the scratch Dispatch: %v", writeID, err)
	}
	return count
}

func (r *nextChangeWriteRig) awaitPatchedTodo(after int64) doneByChecksEvent {
	t := r.t
	t.Helper()
	var found doneByChecksEvent
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		for _, event := range r.childEvents() {
			if issue := r.issueOf(event); event.Seq > after && event.Type == "issue.updated" && issue.Status == "todo" && slices.Contains(issue.Changed, "status") {
				found = event
				return true
			}
		}
		return false
	}) {
		t.Fatalf("Dispatch shows no todo of %s's change after sequence %d within %s: its log holds no move to todo; the todo writes the proxy was sent are %v",
			r.child, after, stepRecordsWait, r.todoWrites())
	}
	t.Logf("Dispatch shows the todo of %s's change: issue.updated %d, payload %s", r.child, found.Seq, found.Payload)
	return found
}

func (r *nextChangeWriteRig) keptRunningChange(event doneByChecksEvent) {
	t := r.t
	t.Helper()
	r.awaitApplied("the event of the todo written on PATCH", r.child, func(applied doneByChecksEvent) bool { return applied.ID == event.ID })
	r.movedNothing("the event of the todo written on PATCH")
	var phases []record.PhaseRow
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		phases, err = r.records.Phases(ctx, tx, r.child)
		return err
	})
	if !reflect.DeepEqual(phases, r.promotedPhases) {
		t.Fatalf("the phase rows of %s after the event of the todo written on PATCH = %+v, want them as they stood once its change was promoted, %+v",
			r.child, phases, r.promotedPhases)
	}
	if id := r.identity(); id == nil || id.MatchedSeq != 0 {
		t.Fatalf("the identity of %s's change's todo is %+v after the event of the todo written on PATCH, want it kept and never matched: no event carries it", r.child, id)
	}
	t.Logf("%s kept its running change through the event of the todo written on PATCH: generation %d in %s with change %d open, and no architect was told of a re-entry",
		r.child, r.promoted.generation, r.promoted.phase, r.promoted.nextChange)
}

func (r *nextChangeWriteRig) handover() *record.Handover {
	r.t.Helper()
	var fence *record.Handover
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fence, err = r.records.Handover(ctx, tx, r.child)
		return err
	})
	return fence
}

func (r *nextChangeWriteRig) awaitHandover() *record.Handover {
	t := r.t
	t.Helper()
	var fence *record.Handover
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the close of "+r.root+"'s tree handing "+r.child+" over", func() bool {
		fence = r.handover()
		return fence != nil && fence.Tree == r.root && !fence.Cancelled && r.rowsOf(record.HandOverStatusRow) == 1
	})
	if r.rowFinished() {
		t.Fatalf("the outbox row %d of %s's change's todo is gone at its hand-over, want it unfinished", r.row.ID, r.child)
	}
	t.Logf("the close of %s's tree handed %s over: fence %+v, queued behind its change's todo", r.root, r.child, *fence)
	return fence
}

func (r *nextChangeWriteRig) rowsOf(kind record.StatusRowKind) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3",
		r.child, string(record.OutboxKindDispatchStatus), string(kind)).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s status rows: %v", r.child, kind, err)
	}
	return count
}
