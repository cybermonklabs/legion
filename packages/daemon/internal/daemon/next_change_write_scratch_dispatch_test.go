// The whole-daemon tests of the event of a next change's own todo write (record.NextChangeStatusRow)
// on the done-by-checks rig (done_by_checks_rig_test.go), booted with the seams of
// next_change_write_rig_test.go, against the Dispatch binary this checkout builds, which serves the
// marked status write (POST /api/v2/issues/{key}/status-writes): the daemon's consumer, workflow,
// admission and outbox, and a real Dispatch between them. Each test walks the root ACME-1 to its
// merge, files a child under it as a person files one, walks the child to its merge, and records a
// fail of the child's check after the merge, which starts the child's next change. The rig's gate
// (statusRowGate) holds the outbox's todo of that change before it reads Dispatch until admission has
// promoted the change into planning, so the write's event comes back after the record moved on from
// todo. Each test then puts the write, the proxy's answer to it (doneByChecksProxy) and the event in
// the order its case names. Where Dispatch marks the write with its UUID, the event moves nothing: no
// generation, change, phase, status, gate or hold of the child, and no re-entry notice. Where the
// proxy answers the router's 404, as a Dispatch that does not serve the route does, the row writes on
// PATCH at its read sequence with no UUID and waits for nothing, and the event takes the path of a
// todo with no write id, which keeps the child's running change (the workflow's keepNextChange).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// The child each test files under ACME-1 once the root waits in verifying: its title, and its
	// pull request's number, head and merge.
	nextChangeWriteChildTitle = "Gears mesh with the new axle"
	nextChangeWriteChildPull  = 81
	nextChangeWriteChildHead  = "8e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f81"
	nextChangeWriteChildMerge = "3e46e00000000000000000000000000000000081"
	// nextChangeWriteCheck is the one check of the child's Verification document, which runs after
	// the merge. Its id is its own: Dispatch refuses a result that names an id two documents of the
	// tree hold (CHECK_AMBIGUOUS), and the root's holds doneByChecksCheck.
	nextChangeWriteCheck = "c-axle-after-merge"
)

// nextChangeWriteVerification is the child's Verification document: one check, nextChangeWriteCheck,
// that runs after the merge, with the run every result the rig records names (recordCheck).
const nextChangeWriteVerification = "# Verification\n\n:::check{#" + nextChangeWriteCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` + "\nThe axles report their merge once it reaches main.\n:::\n"

// The daemon's log lines these tests read, each with the outbox row it names (logged).
// TestANextChangesTodoSettlesEachAnswerOfItsMarkedWrite counts outboxAlreadyAtLine and
// outboxRouterNotFoundLine too (nextChangeRig.wantLogged).
const (
	outboxRowFailedLine      = "outbox row failed"
	outboxFinishFailedLine   = "outbox row finish not recorded; it runs again when its lease expires"
	outboxAlreadyAtLine      = "outbox status write found Dispatch already at its status and wrote nothing"
	outboxRouterNotFoundLine = "outbox next change's todo met a Dispatch that does not serve the marked status write; the row writes on PATCH, with no UUID, for the rest of this run"
)

// nextChangeWriteRig is the rig of this file's tests: the done-by-checks rig booted with its seams
// and its proxy (newNextChangeWriteRig), the root ACME-1 merged and waiting in verifying, and the
// child under it whose next change each test drives.
type nextChangeWriteRig struct {
	*doneByChecksRig
	root, child string
	// proxy is the proxy the daemon's Dispatch client calls the scratch Dispatch through.
	proxy *doneByChecksProxy
	// rows holds the outbox's status rows a test names before they run
	// (overrides.beforeOutboxStatusWrite), events holds an event the consumers deliver inside the
	// transaction that applies it (overrides.dropConsumedEvent), and finishes fails the outbox's
	// finish of a row a test names, once (overrides.failOutboxFinish).
	rows     *statusRowGate
	events   *consumedEventHold
	finishes *finishFailure
	// change is the gate's hold of the child's next-change todo rows, and row that row as its
	// first run reached the gate (startChange).
	change *heldStatusRow
	row    record.OutboxRow
	// promoted is what the child stood at once admission promoted its change, before the change's
	// todo read Dispatch, and promotedPhases its phase rows then.
	promoted       nextChangeStanding
	promotedPhases []record.PhaseRow
}

// nextChangeStanding is what the child on its next change holds that the event of the change's own
// todo write must not move: its generation, its change and its count of changes, its phase, its
// status, its hold and its gates.
type nextChangeStanding struct {
	generation, nextChange uint64
	changes                int
	phase                  phase.Phase
	status                 string
	hold                   *record.Hold
	gates                  map[record.DesignStep]record.DesignGate
}

// newNextChangeWriteRig boots the rig with its gate, its hold and its finish failure at the daemon's
// seams and its proxy in front of the scratch Dispatch, tune changing the daemon's overrides beyond
// theirs, walks ACME-1 to its merge, files the child under it, and walks the child to its merge,
// whose merger completes, so the child waits in verifying for its check after the merge. Each seam
// holds nothing until a test arms it, and lets through what it holds once the test's own steps are
// over, before the daemon stops, which waits for the goroutines the seams keep. No controller tick
// runs: a tick's status repair retires the identity of a write whose row has finished and whose
// event the record has applied (record.Store.SweepStatusWrites), and each test reads that identity
// back after the event.
func newNextChangeWriteRig(t *testing.T, tune func(*overrides)) *nextChangeWriteRig {
	t.Helper()
	r := &nextChangeWriteRig{rows: newStatusRowGate(), events: newConsumedEventHold(), finishes: &finishFailure{}}
	r.doneByChecksRig = newDoneByChecksRigWith(t, doneByChecksOptions{tune: func(o *overrides) {
		o.beforeOutboxStatusWrite, o.dropConsumedEvent, o.failOutboxFinish = r.rows.before, r.events.drops, r.finishes.fails
		o.controllerTicks = make(chan time.Time)
		if tune != nil {
			tune(o)
		}
	}, dispatchURL: func(scratch string) string {
		r.proxy = newDoneByChecksProxy(t, scratch)
		return r.proxy.url
	}, issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	r.root = r.key
	// Registered after the boot's, so they run before the daemon stops (t.Cleanup's order).
	t.Cleanup(r.rows.open)
	t.Cleanup(r.events.open)
	t.Cleanup(r.proxy.open)
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged := r.mergeOf(r.root, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(r.root, "the root's merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(r.root, "the root's merge", inVerifying)
	r.child = r.childFiled(doneByChecksIssueSpec{title: nextChangeWriteChildTitle, verification: nextChangeWriteVerification,
		number: nextChangeWriteChildPull, head: nextChangeWriteChildHead})
	r.stepOf(r.child, claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.stepOf(r.child, claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: nextChangeWriteChildHead}, phase.Testing)
	r.stepOf(r.child, claim.RoleTester, "test", testCompletion(nextChangeWriteChildHead), r.testedInto(r.child))
	r.reviewOf(r.child, nextChangeWriteChildPull, nextChangeWriteChildHead, phase.Accepting)
	r.signOff(r.child)
	r.stepOf(r.child, claim.RoleImplementer, "", r.retroAt(nextChangeWriteChildHead), phase.Merging)
	// The merger is met while the walk is on the root, so its claimant names the tree the child
	// runs in, as each of the child's roles before it does (workerOf).
	r.workerOf(r.child, claim.RoleMerger)
	r.on(r.child)
	merged, status, body := r.mergeAndComplete(nextChangeWriteChildPull, nextChangeWriteChildMerge)
	if status != http.StatusOK {
		t.Fatalf("the merger's completion of %s = %d %s, want 200", r.child, status, body)
	}
	r.awaitCloseRead(r.child, "the child's merge", merged, namesMerge(nextChangeWriteCheck, nextChangeWriteChildMerge))
	r.awaitIssue(r.child, "the child's merge", inVerifying)
	return r
}

// startChange records a fail of the child's check after its merge at a later commit of main, which
// starts the child's next change: the outbox's todo of the change waits at the gate before it reads
// Dispatch, and admission promotes the change into planning. It keeps the row and what the child
// stands at then.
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

// standing is what the child stands at now (nextChangeStanding).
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

// read runs read in a read-only transaction of the daemon's store, and fails the test on its error.
func (r *nextChangeWriteRig) read(read func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, read); err != nil {
		r.t.Fatalf("read the daemon's store: %v", err)
	}
}

// identity is the identity the change's row keeps (record.Store.StatusWriteOfRow), nil for none.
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

// awaitIdentity waits for the change's row to keep the identity of its write, which it commits
// before its first marked request goes, and answers it.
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

// awaitOwnEventApplied waits for the daemon to apply the event of the change's write, what: the
// event of the child's Dispatch log that carries the identity's UUID, and its processed_events row,
// which the intake writes only in the transaction that applies the event. It answers the identity
// as that transaction left it. Whether the consumer matched the event is the caller's to assert
// (ownEvent), after what the event moved (movedNothing), so a consumer that does not match it fails
// at the move it made.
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

// childEvents is every event of the child's Dispatch log, oldest first.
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

// eventIssue is the members of an issue event's payload these tests read: the status the event
// leaves, the fields its write moved, and the UUID of the marked write that made it.
type eventIssue struct {
	Status  string   `json:"status"`
	Changed []string `json:"changed"`
	WriteID string   `json:"write_id"`
}

// issueOf is event's issue payload.
func (r *nextChangeWriteRig) issueOf(event doneByChecksEvent) eventIssue {
	r.t.Helper()
	var issue eventIssue
	if err := json.Unmarshal(event.Payload, &issue); err != nil {
		r.t.Fatalf("decode the payload of %s event %d of %s: %v", event.Type, event.Seq, r.child, err)
	}
	return issue
}

// ownEvent fails the test unless exactly one event of the child's log carries id's UUID: the
// write's own issue.updated, a move to todo above the sequence the write was fenced on, at the
// sequence the consumer matched.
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

// movedNothing fails the test unless the child stands as it stood once its change was promoted,
// after what, and no architect was told of its re-entry.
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

// reentryTold is every notice of the child's re-entry into its tree (workflow.ChildReenteredNotice)
// the daemon published to the architect of the root or of the child, or holds in its outbox.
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

// rowFinished says whether the change's row is gone from the outbox.
func (r *nextChangeWriteRig) rowFinished() bool {
	r.t.Helper()
	var held bool
	if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from outbox where id = $1)", r.row.ID).Scan(&held); err != nil {
		r.t.Fatalf("read the outbox row %d: %v", r.row.ID, err)
	}
	return !held
}

// awaitRowFinished waits for the change's row to finish, what.
func (r *nextChangeWriteRig) awaitRowFinished(what string) {
	t := r.t
	t.Helper()
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, r.rowFinished) {
		t.Fatalf("the outbox row %d of %s's change's todo is still there %s after %s", r.row.ID, r.child, stepRecordsWait, what)
	}
	t.Logf("the outbox row %d of %s's change's todo finished: %s", r.row.ID, r.child, what)
}

// logged is how many lines of the daemon's log say msg of the change's row.
func (r *nextChangeWriteRig) logged(msg string) int {
	r.t.Helper()
	return len(slices.DeleteFunc(loggedMessages(r.t, r.logs.String(), msg), func(entry map[string]any) bool {
		row, _ := entry["row"].(float64)
		return int64(row) != r.row.ID
	}))
}

// todoWrites is every status write of todo on the child the proxy was sent, marked or on PATCH.
func (r *nextChangeWriteRig) todoWrites() []proxiedWrite {
	var todo []proxiedWrite
	for _, write := range r.proxy.writesOf() {
		if write.status == "todo" {
			todo = append(todo, write)
		}
	}
	return todo
}

// oneMarkedWrite fails the test unless the one todo the proxy was sent for the child is the marked
// write of id, at the sequence id holds, which the proxy did as did.
func (r *nextChangeWriteRig) oneMarkedWrite(id record.StatusWriteID, did string) {
	t := r.t
	t.Helper()
	writes := r.todoWrites()
	if len(writes) != 1 || writes[0].method != http.MethodPost || writes[0].writeID != id.WriteID || writes[0].expectedSequence != id.ReadSeq ||
		writes[0].did != did {
		t.Fatalf("the todo writes of %s the proxy was sent are %v, want one marked write %s at %d, %s", r.child, writes, id.WriteID, id.ReadSeq, did)
	}
}

// requestKeys is how many keys of the write writeID's requests the scratch Dispatch keeps
// (request_keys), and with sweep set it first deletes them, as Dispatch's own sweep deletes a key
// past IdempotencyKeyTTL, and answers how many it deleted.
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

// awaitPatchedTodo waits for Dispatch's log of the child to hold the move to todo after the
// sequence the row read, and answers that event: Dispatch showing the change's todo.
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

// keptRunningChange fails the test unless the child kept its running change through event, the
// event of the todo the row wrote on PATCH, which carries no UUID, after the change's promotion.
// The daemon applies that event, which takes the path of a todo with no write id: a todo on a
// child whose next change runs asks for the work that change does already (the workflow's
// keepNextChange). The child stands as it stood once promoted, with the phase rows it had then,
// and no architect was told of a re-entry (movedNothing). The identity of the change's todo is kept
// and never matched: no event carries it.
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

// On the real surface: admission's promotion of a child's next change comes before the event of the
// change's own todo write. The gate holds the outbox's todo until the child stands promoted into
// planning; the write then goes out on the marked route, and its event comes back carrying its UUID,
// the only event that does. The consumer matches it, and the child keeps its generation, its change,
// its phase and its status, and no architect is told of a re-entry. A passing read of its checks then
// ends the change, which no read could end once main's re-entry had replaced the run.
func TestANextChangesTodoHeldUntilPromotionLeavesItsChangeAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newNextChangeWriteRig(t, nil)
	r.proxy.watch(r.child, markedForwarded)
	r.startChange()

	r.change.free()

	id := r.awaitOwnEventApplied("the change's todo let through once admission promoted the change")
	r.movedNothing("the event of its change's own todo")
	r.ownEvent(id)
	r.awaitRowFinished("the marked write landed")
	r.oneMarkedWrite(id, proxyForwarded)
	if writes := r.todoWrites(); writes[0].answered != http.StatusOK {
		t.Fatalf("Dispatch answered the marked write %d, want 200", writes[0].answered)
	}
	passed := r.awaitResultFact(r.recordCheck(nextChangeWriteCheck, "pass", r.standIn.commitOnMain(doneByChecksPassCommit)))
	r.awaitCloseReadApplied(r.child, "the pass", passed, eachPasses(nextChangeWriteCheck))
	r.awaitIssue(r.child, "the pass: its change's end", func(issue api.Issue) error {
		if issue.Generation != 2 || issue.Phase != phase.Verifying && issue.Phase != phase.Done {
			return fmt.Errorf("it stands at generation %d in %s, want its change 2 ended, in verifying or closed on its checks", issue.Generation, issue.Phase)
		}
		return nil
	})
	if row := r.issueRow(r.child); row.Generation != 2 || row.NextChange != 0 {
		t.Fatalf("%s after the pass stands at generation %d with change %d open, want its change 2 ended", r.child, row.Generation, row.NextChange)
	}
	if told := r.reentryTold(); len(told) != 0 {
		t.Fatalf("the daemon told %v, want no re-entry of %s", told, r.child)
	}
}

// handover is the child's hand-over fence, nil for none.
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

// awaitHandover waits for the close of the root's tree to hand the child over: its fence, naming the
// root's tree, and its hand-over row queued. It answers the fence.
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

// rowsOf is how many status rows of kind the outbox holds for the child.
func (r *nextChangeWriteRig) rowsOf(kind record.StatusRowKind) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3",
		r.child, string(record.OutboxKindDispatchStatus), string(kind)).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s status rows: %v", r.child, kind, err)
	}
	return count
}
