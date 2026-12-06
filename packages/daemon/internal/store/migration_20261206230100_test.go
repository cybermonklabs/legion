package store

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// waitDueVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const waitDueVersion = 20261206230100

// waitDueRelease and claimWaitsRelease name the rollbacks whose way back each migration's header
// carries, as a failure to read that block names it.
const (
	waitDueRelease    = "a rollback to the release before the outbox kind of a wait's time"
	claimWaitsRelease = "a rollback to the release before the waits phase workers declare"
)

// waitWayBackCause and waitWayBackEndedBy are what the way back of 20261206230100 ends each wait
// that stands with: no reader of claim_waits.end_cause holds the cause to a list.
const (
	waitWayBackCause   = "way back"
	waitWayBackEndedBy = "store/migrations:20261206230100"
)

// releaseBeforeWakeKinds are the wake kinds the release before dispatch://INFRA-2040 holds a
// start's wakeKind to (record's validWakeKind at main 1b5ea0a0e95e), which DecodeOutboxPayload's
// validation runs: neither pods.WakeWaitTime nor pods.WakeDesignGate is one of them.
var releaseBeforeWakeKinds = []string{pods.WakeDelivery, pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage,
	pods.WakeFollowedTopic, pods.WakeBackstop, pods.WakePause}

// A rollback to a release before dispatch://INFRA-2040 runs the way back of each of its three
// migrations, newest first: the gate's mark (20261206230200, its heredoc), the wait's time kind
// (20261206230100) and the waits (20261206230001). The wait's time kind's way back ends the wait
// that stands, which no time row would end any more, deletes each wait_due row, then the kind's row
// of outbox_kinds, and its own version row, so after it the outbox refuses a wait_due row (23503).
// A rollback further, past main's outbox kinds (20261203030347), runs that migration's way back
// next, which writes outbox_kind_check again from outbox_kinds's rows and drops the table and its
// own version row; the roll forward runs the outbox kinds again, which insert their forty-one kinds
// alone, and then the wait's time kind again, so the outbox takes a wait_due row once more. The
// ways back leave each supervise start in a shape the release before decodes: the waits' takes the
// waitId mark off every start, and rewrites the wake of a wait's time to a backstop wake with no
// detail; the gate's takes the gateMessage mark off, and rewrites the gate's own wake the same way.
// Each start keeps its task. The negative controls, each run once by taking the statement out of
// the header: without the delete of the wait_due rows, the delete of the kind's row fails on the
// foreign key (23503) and the way back with it; without the delete of the kind's row, outbox_kinds
// still holds wait_due after the way back and the outbox takes the row it must refuse; without the
// delete of the version row, the roll forward inserts the kind no more and the wait_due row queued
// after it is refused (23503).
func TestTheWaitWayBacksLetARollbackPastTheOutboxKindsRollForwardWithTheWaitsKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	records := record.NewStore()
	const token claim.Token = "legion-legion-legion-209-implementer"
	declared := record.ClaimWait{ID: "wait-1", Project: "legion", Token: token, Issue: "LEGION-209", Role: claim.RoleImplementer,
		Generation: 3, Phase: phase.Implementing, PhaseEntry: 4, TakenEntry: 4, Session: "ses_implementer",
		WaitingOn: "CI on the rebased head", WakeAt: at(40), DeclaredAt: at(10)}
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.DeclareWait(ctx, tx, declared)
		return err
	}); err != nil {
		t.Fatalf("declare the implementer's wait: %v", err)
	}
	var ids []int64
	queue := func(kind, issue, payload string) {
		t.Helper()
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3::jsonb, 0, now(), '') returning id`, kind, issue, payload).Scan(&id); err != nil {
			t.Fatalf("queue a %s row: %v", kind, err)
		}
		ids = append(ids, id)
	}
	const timeCame = "The time of your wait wait-1 came."
	queue("wait_due", "LEGION-209", `{"token": "legion-legion-legion-209-implementer", "waitId": "wait-1"}`)
	queue("supervise", "LEGION-209", `{"op": "start", "tree": "LEGION-208", "role": "implementer", "generation": 3,
		"task": "`+timeCame+`", "waitId": "wait-1"}`)
	queue("supervise", "LEGION-209", `{"op": "start", "tree": "LEGION-208", "role": "implementer", "generation": 3,
		"task": "`+timeCame+`", "wakeKind": "wait_time", "wakeDetail": "`+timeCame+`", "waitId": "wait-1"}`)
	queue("supervise", "LEGION-208", `{"op": "start", "tree": "LEGION-208", "role": "merger", "generation": 1,
		"task": "The design gate of LEGION-208 moved.", "wakeKind": "design_gate",
		"wakeDetail": "The design gate of LEGION-208 moved.", "gateMessage": true}`)

	conn := openWayBackConn(t, store)
	for _, wayBack := range []struct{ what, block string }{
		{"the gate's mark", headerWayBack(t, gateMessageVersion)},
		{waitDueRelease, wayBackOf(t, waitDueVersion, waitDueRelease)},
		{claimWaitsRelease, wayBackOf(t, claimWaitsVersion, claimWaitsRelease)},
	} {
		if _, err := conn.run(t, wayBack.block, ""); err != nil {
			t.Fatalf("run the way back of %s: %v", wayBack.what, err)
		}
	}

	if got := rowsAsText(t, store, `select count(*)::text from outbox where kind = 'wait_due'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Errorf("wait_due rows after the ways back = %v, want none", got)
	}
	if got := rowsAsText(t, store, `select kind from outbox_kinds where kind = 'wait_due'`); len(got) != 0 {
		t.Errorf("outbox_kinds after the ways back holds %q, want no wait_due", got)
	}
	if err := queueRowOfKind(store, "wait_due"); !refusedForItsKind(err) {
		t.Fatalf("queueing a wait_due row after the ways back = %v, want the foreign key to refuse it (23503)", err)
	}
	if got, want := rowsAsText(t, store, `select version::text from schema_version where version = any($1) order by version`,
		[]int{claimWaitsVersion, waitDueVersion, gateMessageVersion}), []string{"20261206230001"}; !slices.Equal(got, want) {
		t.Errorf("the versions of the three recorded after the ways back = %q, want %q: the waits' table stands, and the other two run again at the roll forward", got, want)
	}
	var ended record.ClaimWait
	if err := store.Pool().QueryRow(ctx, `select coalesce(end_cause, ''), coalesce(ended_by, ''), ended_at is not null
		from claim_waits where id = $1`, declared.ID).Scan(&ended.EndCause, &ended.EndedBy, new(bool)); err != nil {
		t.Fatalf("read the wait after the ways back: %v", err)
	}
	if ended.EndCause != waitWayBackCause || ended.EndedBy != waitWayBackEndedBy {
		t.Fatalf("the wait after the ways back ended with cause %q by %q, want %q by %q: its time row is gone, so nothing else would end it",
			ended.EndCause, ended.EndedBy, waitWayBackCause, waitWayBackEndedBy)
	}
	if got := rowsAsText(t, store, `select count(*)::text from claim_waits where ended_at is null`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("waits with no end after the ways back = %v, want none", got)
	}
	// Each start as the release before reads it: its own keys and no mark it does not know, and a
	// wake kind it validates. The current decoder, which is as strict and runs the same rules on
	// those keys, decodes each.
	want := []map[string]any{
		{"op": "start", "tree": "LEGION-208", "role": "implementer", "generation": float64(3), "task": timeCame},
		{"op": "start", "tree": "LEGION-208", "role": "implementer", "generation": float64(3), "task": timeCame, "wakeKind": pods.WakeBackstop},
		{"op": "start", "tree": "LEGION-208", "role": "merger", "generation": float64(1), "task": "The design gate of LEGION-208 moved.",
			"wakeKind": pods.WakeBackstop},
	}
	for i, id := range ids[1:] {
		var issue string
		var raw []byte
		if err := store.Pool().QueryRow(ctx, `select issue, payload from outbox where id = $1`, id).Scan(&issue, &raw); err != nil {
			t.Fatalf("read start %d after the ways back: %v", id, err)
		}
		t.Logf("start %d after the ways back: %s %s", id, issue, raw)
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode start %d: %v", id, err)
		}
		if !reflect.DeepEqual(payload, want[i]) {
			t.Errorf("start %d after the ways back = %v, want %v: the task kept, no waitId, gateMessage or wakeDetail, and a wake kind the release before knows", id, payload, want[i])
		}
		if kind, waking := payload["wakeKind"].(string); waking && !slices.Contains(releaseBeforeWakeKinds, kind) {
			t.Errorf("start %d names the wake kind %q, which the release before refuses: it validates %v", id, kind, releaseBeforeWakeKinds)
		}
		if _, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: issue, Payload: raw}); err != nil {
			t.Errorf("start %d after the ways back does not decode: %v", id, err)
		}
	}

	runTheOutboxKindsWayBack(t, conn)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the ways back: %v", err)
	}
	if err := queueRowOfKind(store, "wait_due"); err != nil {
		t.Fatalf("queue a wait_due row after the roll forward: %v: the wait's time kind must be inserted again", err)
	}
}

// A wait_due row brings a phase worker's wait to its time (record.WaitDue), queued by the
// declaration's own transaction. The outbox refuses a kind outbox_kinds does not hold, by the
// foreign key 20261203030347 adds (23503), so the row could not be queued before this migration,
// and every declaration would fail with it: the negative control is that refusal, read before the
// migration. 20261206230100 inserts the kind's one row into outbox_kinds and rewrites no list:
// after it the table holds every kind it held before and wait_due, read off the table itself, the
// outbox takes a wait_due row, and a kind that is none is still refused.
func TestTheOutboxTakesTheWaitDueKindWith20261206230100(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, waitDueVersion-1)
	if err := queueRowOfKind(store, "wait_due"); !refusedForItsKind(err) {
		t.Fatalf("queueing a wait_due row before the migration = %v, want the foreign key to refuse it (23503): it is the row the migration exists for", err)
	}
	const kindsHeld = `select kind from outbox_kinds order by kind`
	before := rowsAsText(t, store, kindsHeld)
	if slices.Contains(before, "wait_due") {
		t.Fatalf("outbox_kinds before the migration holds wait_due: %v", before)
	}
	migrateThrough(t, store, waitDueVersion)
	want := append(slices.Clone(before), "wait_due")
	slices.Sort(want)
	if got := rowsAsText(t, store, kindsHeld); !slices.Equal(got, want) {
		t.Fatalf("outbox_kinds after the migration = %v, want the kinds it held before and wait_due: %v", got, want)
	}
	if err := queueRowOfKind(store, "wait_due"); err != nil {
		t.Fatalf("queue a wait_due row after the migration: %v", err)
	}
	if err := queueRowOfKind(store, "wait_ends"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none = %v, want the foreign key to refuse it (23503)", err)
	}
}
