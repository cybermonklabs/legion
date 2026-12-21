package admit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// blockRun is the run id the state events of these tests carry.
const blockRun = "7d3e9a41-0c6b-4f28-b5e1-93a2c4d8f067"

// publishingAdmission is an admission of this cap (newAdmissionForProject) over a record store with
// the state events on (publishingStore), which is what makes the pass write the admission block,
// and which logs nowhere.
func publishingAdmission(t *testing.T, cap int) *Admission {
	t.Helper()
	admission := newAdmissionForProject(t, testProject, cap, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.store = publishingStore()
	return admission
}

// publishingStore is a record store with the state events on for blockRun
// (record.Postgres.PublishState), which wakes no lane.
func publishingStore() *record.Postgres {
	records := record.NewStore()
	records.PublishState(blockRun, nil)
	return records
}

// seedBootUnread stores the unread state a daemon's boot writes before its first pass judges
// anything (Reconcile's bootRankInput), at the test clock. A case that seeds its records and
// judges a first block with no boot then judges the block a booted daemon would: one whose wait
// is dated by that write, not the zero time of records no daemon booted over (blockers'
// admissionRank), which the first pass that asks for a read would move.
func seedBootUnread(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutRankState(context.Background(), tx, testProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonBoot, Since: fixedNow}}); err != nil {
			t.Fatalf("seed the boot's unread rank state: %v", err)
		}
	})
}

// admissionEvents is every state_admission row the outbox holds, in the order they were queued
// (outboxEvents).
func admissionEvents(t *testing.T, pool *pgxpool.Pool) []record.StateAdmission {
	t.Helper()
	return outboxEvents(t, pool, "admission event", func(event record.StateAdmission) (string, string) { return event.Project, event.Run })
}

// outboxEvents is every row of E's kind the outbox holds, in the order they were queued, each
// decoded as the outbox decodes it, so a row this package could not send fails here. It fails
// unless each row is queued under testProject, and unless owner reads testProject and blockRun as
// the project and the run of the row's event. what names one row in the failure text.
func outboxEvents[E record.OutboxPayload](t *testing.T, pool *pgxpool.Pool, what string, owner func(E) (project, run string)) []E {
	t.Helper()
	var kind E
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox where kind = $1 order by id`, string(kind.OutboxKind()))
	if err != nil {
		t.Fatalf("list the %ss: %v", what, err)
	}
	defer rows.Close()
	var events []E
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read one of the %ss: %v", what, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode %s %d: %v", what, row.ID, err)
		}
		event := payload.(E)
		if project, run := owner(event); row.Issue != testProject || project != testProject || run != blockRun {
			t.Fatalf("%s %d is queued under %q for project %q and run %q, want %q, %q and %q",
				what, row.ID, row.Issue, project, run, testProject, testProject, blockRun)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the %ss: %v", what, err)
	}
	return events
}

// servedBlock is the admission block GET /legion/v1/state serves of the store now, under the
// admission's cap and gate steps, decoded, but for its slots reading (api.Admission.Slots), which
// only the full state serves and no state event carries: the state route's own projection
// (projection.Project, in the repeatable-read snapshot the route reads in), its block encoded as
// the route encodes it.
func servedBlock(t *testing.T, pool *pgxpool.Pool, admission *Admission) map[string]any {
	t.Helper()
	ctx := context.Background()
	var encoded []byte
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		state, err := projection.Project(ctx, projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: testProject, Cap: admission.cap,
			Steps: admission.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			return err
		}
		if state.Admission.Slots == nil {
			t.Error("the state serves no admission.slots, so leaving them out proves nothing")
		}
		admission := state.Admission
		admission.Slots = nil
		encoded, err = json.Marshal(admission)
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	return decodedBlock(t, encoded)
}

// decodedBlock is an encoded block as plain JSON values, which compare equal whatever order the
// encoding wrote the keys in: a block stored as jsonb comes back in jsonb's own key order.
func decodedBlock(t *testing.T, encoded []byte) map[string]any {
	t.Helper()
	var block map[string]any
	if err := json.Unmarshal(encoded, &block); err != nil {
		t.Fatalf("decode the block %s: %v", encoded, err)
	}
	return block
}

// sameServedBlock checks every field, including the rank object a published block must carry.
func sameServedBlock(t *testing.T, got, want map[string]any) bool {
	t.Helper()
	if _, ok := got["rank"].(map[string]any); !ok {
		t.Fatal("the published admission block has no rank object")
	}
	return reflect.DeepEqual(got, want)
}

// assertEachBlockChanged fails where two consecutive events carry the same block, so a count of
// events is a count of changed blocks.
func assertEachBlockChanged(t *testing.T, events []record.StateAdmission) {
	t.Helper()
	for i := 1; i < len(events); i++ {
		if reflect.DeepEqual(decodedBlock(t, events[i].Admission), decodedBlock(t, events[i-1].Admission)) {
			t.Fatalf("admission events %d and %d both carry the block %s, want each event to carry a changed block", i, i+1, events[i].Admission)
		}
	}
}

// An admission pass ends with the project's admission block, judged afresh after every write of
// its fact, and writes the block's state event where the block moved and nowhere else.
// The event and the state route give the same block.
// A fact and each independently committed rank answer write a block only when it changes.
// The cases bound the complete sequence as well as checking every distinct payload.
func TestAnAdmissionPassQueuesTheBlockOnlyWhenItChanges(t *testing.T) {
	t.Parallel()
	// changed checks the events the change queued against the state its last transaction
	// committed, and answers the last block they carry.
	changed := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, events int, change func()) record.AdmissionBlock {
		t.Helper()
		before := admissionEvents(t, pool)
		if len(before) == 0 {
			t.Fatal("no admission event stands before the change; the case writes no first block")
		}
		change()
		after := admissionEvents(t, pool)
		if len(after) != len(before)+events {
			t.Fatalf("the change wrote %d admission events, want %d", len(after)-len(before), events)
		}
		assertEachBlockChanged(t, after)
		got, previous := decodedBlock(t, after[len(after)-1].Admission), decodedBlock(t, before[len(before)-1].Admission)
		if reflect.DeepEqual(got, previous) {
			t.Fatalf("the event carries the block %s it carried before the change", after[len(after)-1].Admission)
		}
		if want := servedBlock(t, pool, admission); !sameServedBlock(t, got, want) {
			t.Fatalf("the event carries the block %s, want the block the state serves, %v", after[len(after)-1].Admission, want)
		}
		var block record.AdmissionBlock
		if err := json.Unmarshal(after[len(after)-1].Admission, &block); err != nil {
			t.Fatalf("decode the block: %v", err)
		}
		return block
	}
	// The issues of the cases. A state event names an issue by its key (record.StateChange), so
	// every key is one Dispatch could have minted.
	const run, first, second, blocker = "LEGION-100", "LEGION-101", "LEGION-102", "LEGION-199"
	// running seeds a root at work holding the cap's one slot, so no pass promotes anything.
	running := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedSlotted(t, pool, run, "0")
		seedMirror(t, pool, run, "in_progress")
	}

	t.Run("a slot granted", func(t *testing.T) {
		pool := migratedPool(t)
		admission := publishingAdmission(t, 1)
		seedWaiting(t, pool, first, "A")
		seedMirror(t, pool, first, "todo")
		seedBootUnread(t, pool)
		applySweep(t, pool, admission, "sweep")

		// Two changed blocks. The pass that grants the slot leaves the rank decision stale, since
		// the decision names no holder, so that pass's end asks for the next read. That read's own
		// pass publishes the block with the rank current.
		block := changed(t, pool, admission, 2, func() { tick(t, pool, admission, "tick") })
		assertSlots(t, pool, []record.Slot{{Issue: first, Index: 0, AdmittedAt: fixedNow}})
		if !reflect.DeepEqual(block.Active, []string{first}) || len(block.Waiting) != 0 {
			t.Fatalf("the last block's active = %v and waiting = %v, want %s moved from the line to the slot", block.Active, block.Waiting, first)
		}
	})

	t.Run("a Dispatch rank moved", func(t *testing.T) {
		pool := migratedPool(t)
		admission := publishingAdmission(t, 1)
		running(t, pool)
		seedWaiting(t, pool, first, "A")
		seedWaiting(t, pool, second, "B")
		seedMirror(t, pool, first, "todo")
		seedMirror(t, pool, second, "todo")
		seedBootUnread(t, pool)
		applySweep(t, pool, admission, "sweep")
		assertWaiting(t, pool, []string{first, second})

		block := changed(t, pool, admission, 1, func() {
			applyMirrored(t, pool, admission, "rank", intake.DispatchIssue{Key: second, ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "todo", Title: second, Rank: "0", HandedOver: handed}, engineStub{})
		})
		assertWaiting(t, pool, []string{second, first})
		if want := []string{second, first}; !reflect.DeepEqual(block.Waiting, want) {
			t.Fatalf("the last block's waiting = %v, want the moved order %v", block.Waiting, want)
		}
	})

	t.Run("a blocker link added", func(t *testing.T) {
		pool := migratedPool(t)
		admission := publishingAdmission(t, 1)
		running(t, pool)
		seedWaiting(t, pool, first, "A")
		seedMirror(t, pool, first, "todo")
		seedMirror(t, pool, blocker, "in_progress")
		applySweep(t, pool, admission, "sweep")

		block := changed(t, pool, admission, 2, func() {
			applyMirrored(t, pool, admission, "link", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "todo", Title: first, Rank: "A", HandedOver: handed,
				Blockers: []string{blocker}}, engineStub{})
		})
		if want := []record.BlockedIssue{{Issue: first, BlockedBy: []string{blocker}}}; !reflect.DeepEqual(block.Blocked, want) {
			t.Fatalf("the block's blocked = %#v, want %#v", block.Blocked, want)
		}
	})

	t.Run("a pass that moves nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := publishingAdmission(t, 1)
		running(t, pool)
		seedWaiting(t, pool, first, "A")
		seedMirror(t, pool, first, "todo")
		// Boot publishes the line with no rank read yet, and the accepted decision publishes the
		// line it orders: the running root holds the slot and the other waits.
		reconcile(t, pool, admission, nil)
		events := admissionEvents(t, pool)
		if len(events) != 2 {
			t.Fatalf("boot and its read wrote %d admission events, want two", len(events))
		}
		for i := 1; i < len(events); i++ {
			if reflect.DeepEqual(decodedBlock(t, events[i].Admission), decodedBlock(t, events[i-1].Admission)) {
				t.Fatalf("admission event %d carries the block %s the event before it carried", i, events[i].Admission)
			}
		}
		var unread, accepted record.AdmissionBlock
		if err := json.Unmarshal(events[0].Admission, &unread); err != nil {
			t.Fatalf("decode the boot's block: %v", err)
		}
		if unread.Rank.Unread == nil {
			t.Fatalf("the boot's block = %+v, want it published before any rank read", unread)
		}
		last := events[len(events)-1].Admission
		if got, want := decodedBlock(t, last), servedBlock(t, pool, admission); !sameServedBlock(t, got, want) {
			t.Fatalf("the last event carries the block %s, want the block the state serves, %v", last, want)
		}
		if err := json.Unmarshal(last, &accepted); err != nil {
			t.Fatalf("decode the last block: %v", err)
		}
		if !reflect.DeepEqual(accepted.Active, []string{run}) || !reflect.DeepEqual(accepted.Waiting, []string{first}) ||
			accepted.Rank.Unread != nil || accepted.Rank.ReadAt == nil {
			t.Fatalf("the last block = %+v, want %s holding the slot, %s waiting and the accepted decision read", accepted, run, first)
		}

		tick(t, pool, admission, "tick")
		applySweep(t, pool, admission, "sweep")
		if got := admissionEvents(t, pool); len(got) != len(events) {
			t.Fatalf("two passes that moved nothing left %d admission events, want the original %d", len(got), len(events))
		}
	})
}

// A fact that writes no record judges no admission block, though the state events are on: a push
// to a branch no issue records runs no pass (the pass rule, Apply), and the block rule (Apply)
// judges no block for it either, so the push reads none of the project's live records and queues
// no state_admission row. A claim is no such record (record.RecordsWritten), though a judgement
// reads a claim's recorded role (record's judgedTables): the Envoy listener's report of a message
// published to a working claim's role topic marks that claim for the message in the fact's own
// transaction (workflow's listenerWake, claims.message_mark_at) and writes nothing else, so it
// reads none of the project's live records and queues no state_admission row either. A root waits
// in the line with a slot free and no pass has written the first block, so a judgement would read
// the project and queue that first block. The tick after both facts publishes the unread line, the
// promotion and the independently committed final-rank answer.
func TestAFactThatWritesNoRecordJudgesNoAdmissionBlock(t *testing.T) {
	t.Parallel()
	const root, unrecorded, worker = "LEGION-101", "LEGION-102", "LEGION-103"
	pool := migratedPool(t)
	admission, reads := passCounted(t, 1)
	reads.Store = publishingStore()
	seedWaiting(t, pool, root, "A")

	applyAsTheDaemon(t, pool, admission, "github", "push", intake.Push{Repo: "acme/widgets", Branch: "legion/" + unrecorded,
		Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"}, admission.engine)

	if reads.live != 0 {
		t.Errorf("the push read the project's live records %d times, want 0: a fact that writes no record judges no block", reads.live)
	}
	before := admissionEvents(t, pool)
	if len(before) != 0 {
		t.Errorf("the push queued %d admission events, want none: a fact that writes no record judges no block", len(before))
	}
	assertSlots(t, pool, nil)

	// The report is applied by an engine that holds the daemon's pod tables (workflow.Config.Pods,
	// the store's PodRecordsOf), as the daemon's engine does, built otherwise as passCounted builds
	// the admission's engine: an engine with no pod tables applies no listener report at all.
	token := putWorkerClaim(t, pool, worker, worker, claim.RoleImplementer, 1, supervise.StateWorking, "")
	pods, err := claimStore(t, pool).PodRecordsOf(testProject)
	if err != nil {
		t.Fatalf("the pod records of %s: %v", testProject, err)
	}
	listener := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, Pods: pods},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	applyAsTheDaemon(t, pool, admission, "wake", "role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(token), At: fixedNow, Report: "role-message"}, listener)

	var marked *time.Time
	if err := pool.QueryRow(context.Background(), `select message_mark_at from claims where token = $1`, string(token)).Scan(&marked); err != nil {
		t.Fatalf("read the message mark of %s: %v", token, err)
	}
	if marked == nil || !marked.Equal(fixedNow) {
		t.Fatalf("the claim %s holds the message mark %v after the listener's report, want %s: the report marks the claim it names", token, marked, fixedNow)
	}
	if reads.live != 0 {
		t.Errorf("the report read the project's live records %d times, want 0: a fact that writes only a claim judges no block", reads.live)
	}
	if after := admissionEvents(t, pool); len(after) != len(before) {
		t.Errorf("the report queued %d admission events, want none: a fact that writes only a claim judges no block", len(after)-len(before))
	}

	tick(t, pool, admission, "tick")
	// Three changed blocks: one with the rank unread, one granting the slot, and one with the rank
	// read for the slot's new holder. The pass that grants the slot leaves the rank decision stale,
	// since the decision names no holder, so that pass's end asks for the next read. That read's own
	// pass publishes the block with the rank current.
	after := admissionEvents(t, pool)
	if len(after) != len(before)+3 {
		t.Fatalf("the tick and its rank answers queued %d admission events, want three: one unread, one granting the slot and one with the rank read for the slot's new holder",
			len(after)-len(before))
	}
	var waiting, granted record.AdmissionBlock
	if err := json.Unmarshal(after[len(before)].Admission, &waiting); err != nil {
		t.Fatalf("decode the tick's first block: %v", err)
	}
	if len(waiting.Active) != 0 || !reflect.DeepEqual(waiting.Waiting, []string{root}) || waiting.Rank.Unread == nil {
		t.Fatalf("the tick's first block = %+v, want %s waiting with nothing active and no rank read yet", waiting, root)
	}
	if err := json.Unmarshal(after[len(after)-1].Admission, &granted); err != nil {
		t.Fatalf("decode the last block: %v", err)
	}
	if !reflect.DeepEqual(granted.Active, []string{root}) || len(granted.Waiting) != 0 {
		t.Fatalf("the last block's active = %v and waiting = %v, want %s granted the slot", granted.Active, granted.Waiting, root)
	}
	assertEachBlockChanged(t, after)
	if got, want := decodedBlock(t, after[len(after)-1].Admission), servedBlock(t, pool, admission); !sameServedBlock(t, got, want) {
		t.Fatalf("the last event carries the block %s, want the block the state serves, %v", after[len(after)-1].Admission, want)
	}
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
}

// A pass's block is judged once, after the pass's last write, and that one judgement is both the
// block the pass publishes and the block the state route serves of the same store after the pass.
// A pass that promotes writes a slot after the judgement it promoted from, and a pass that releases
// a slot writes before its line's last judgement: in both the published block is the served one,
// field for field, so it never lags the pass's own writes. Each pass here is a tick, which reads
// the same final judgement for the controller's lists.
func TestTheBlockAPassPublishesIsTheBlockTheStateServesAfterIt(t *testing.T) {
	t.Parallel()
	const run, first, blocker = "LEGION-100", "LEGION-101", "LEGION-199"
	// published applies the tick and its answers, checks that each event carries a block other
	// than the one before it (assertEachBlockChanged), and compares the final block with the state.
	published := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, active []string, writes int) {
		t.Helper()
		before := len(admissionEvents(t, pool))
		tick(t, pool, admission, "tick")
		events := admissionEvents(t, pool)
		if len(events) != before+writes {
			t.Fatalf("the tick and its answers wrote %d admission events, want %d", len(events)-before, writes)
		}
		assertEachBlockChanged(t, events)
		got := events[len(events)-1].Admission
		if want := servedBlock(t, pool, admission); !sameServedBlock(t, decodedBlock(t, got), want) {
			t.Fatalf("the pass published the block %s, want the block the state serves after it, %v", got, want)
		}
		var block record.AdmissionBlock
		if err := json.Unmarshal(got, &block); err != nil {
			t.Fatalf("decode the block: %v", err)
		}
		if !reflect.DeepEqual(block.Active, active) {
			t.Fatalf("the published block's active = %v, want %v", block.Active, active)
		}
	}

	t.Run("a pass that promotes", func(t *testing.T) {
		pool := migratedPool(t)
		admission := publishingAdmission(t, 1)
		seedWaiting(t, pool, first, "A")
		seedMirror(t, pool, first, "todo")
		seedBootUnread(t, pool)
		applySweep(t, pool, admission, "sweep")
		// Two changed blocks. The pass that promotes leaves the rank decision stale, since the
		// decision names no holder, so that pass's end asks for the next read. That read's own
		// pass publishes the block with the rank current.
		published(t, pool, admission, []string{first}, 2)
		assertSlots(t, pool, []record.Slot{{Issue: first, Index: 0, AdmittedAt: fixedNow}})
	})

	t.Run("a pass that releases a slot", func(t *testing.T) {
		pool := migratedPool(t)
		admission := publishingAdmission(t, 1)
		// A root at work in implementing, whose Dispatch blocker is not done: the pass gives its
		// slot back for the wait (releaseSlotsForWaits).
		seedSlottedInPhase(t, pool, testProject, run, "0", phase.Implementing, nil)
		seedMirror(t, pool, run, "in_progress", blocker)
		seedMirror(t, pool, blocker, "in_progress")
		applySweep(t, pool, admission, "sweep")
		if events := admissionEvents(t, pool); len(events) != 1 {
			t.Fatalf("the sweep wrote %d admission events, want the first block", len(events))
		}
		published(t, pool, admission, []string{}, 2)
		assertSlots(t, pool, nil)
	})
}
