package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// waitDueVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const waitDueVersion = 20261129050100

// waitDueRelease and claimWaitsRelease name the rollbacks whose way back each migration's header
// carries, as a failure to read that block names it.
const (
	waitDueRelease    = "a rollback to a release before the run retros, past the wait's time kind list"
	claimWaitsRelease = "a rollback to the release before the waits phase workers declare"
)

// waitWayBackCause and waitWayBackEndedBy are what the way back of 20261129050100 ends each wait
// that stands with: no reader of claim_waits.end_cause holds the cause to a list.
const (
	waitWayBackCause   = "way back"
	waitWayBackEndedBy = "store/migrations:20261129050100"
)

// releaseBeforeWakeKinds are the wake kinds the release before dispatch://INFRA-2040 holds a
// start's wakeKind to (record's validWakeKind at main 4495a98e0a96), which DecodeOutboxPayload's
// validation runs: neither pods.WakeWaitTime nor pods.WakeDesignGate is one of them.
var releaseBeforeWakeKinds = []string{pods.WakeDelivery, pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage,
	pods.WakeBackstop, pods.WakePause}

// A rollback to a release before main's run retros (20261126164240) runs the way back of every
// migration above that release, newest first: the gate's mark (20261129050200, its heredoc), the
// wait's time kind list (20261129050100), the waits (20261129050000), the claim left
// (20261127193428) and the run retros. The run retros' way back deletes its own version row, so
// the roll-forward runs it again, and its kind list, which has no wait_due, validates the rows the
// outbox holds and becomes the check. The wait's way back deletes each wait_due row, which that
// list would refuse, ends the wait that stands with no time left to end it, and deletes its own
// version row, so the roll-forward runs the wait's list again after the run retros' and the outbox
// takes a wait_due row again. The way backs leave each supervise start in a shape the release
// before decodes: the waits' takes the waitId mark off every start, and rewrites the wake of a
// wait's time to a backstop wake with no detail; the gate's takes the gateMessage mark off, and
// rewrites the gate's own wake the same way. Each start keeps its task. The negative controls,
// each run once by taking the statement out of the header: without the delete of the wait_due
// rows the roll-forward's Migrate fails on them (SQLSTATE 23514); without the delete of the
// version row the wait_due row queued after the roll-forward is refused.
func TestTheWaitWayBacksLetARollbackPastTheRunRetrosRollForwardWithTheWaitsKind(t *testing.T) {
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
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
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

	exec(headerWayBack(t, gateMessageVersion))
	exec(wayBackOf(t, waitDueVersion, waitDueRelease))
	exec(wayBackOf(t, claimWaitsVersion, claimWaitsRelease))
	exec(wayBackOf(t, claimLeftVersion, claimLeftRelease))
	exec(wayBackOf(t, runRetrosVersion, runRetrosRelease))

	if got := rowsAsText(t, store, `select count(*)::text from outbox where kind = 'wait_due'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Errorf("wait_due rows after the way backs = %v, want none: the run retros' list refuses each at the roll-forward", got)
	}
	var ended record.ClaimWait
	if err := store.Pool().QueryRow(ctx, `select coalesce(end_cause, ''), coalesce(ended_by, ''), ended_at is not null
		from claim_waits where id = $1`, declared.ID).Scan(&ended.EndCause, &ended.EndedBy, new(bool)); err != nil {
		t.Fatalf("read the wait after the way backs: %v", err)
	}
	if ended.EndCause != waitWayBackCause || ended.EndedBy != waitWayBackEndedBy {
		t.Fatalf("the wait after the way backs ended with cause %q by %q, want %q by %q: its time row is gone, so nothing else would end it",
			ended.EndCause, ended.EndedBy, waitWayBackCause, waitWayBackEndedBy)
	}
	if got := rowsAsText(t, store, `select count(*)::text from claim_waits where ended_at is null`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("waits with no end after the way backs = %v, want none", got)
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
			t.Fatalf("read start %d after the way backs: %v", id, err)
		}
		t.Logf("start %d after the way backs: %s %s", id, issue, raw)
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode start %d: %v", id, err)
		}
		if !reflect.DeepEqual(payload, want[i]) {
			t.Errorf("start %d after the way backs = %v, want %v: the task kept, no waitId, gateMessage or wakeDetail, and a wake kind the release before knows", id, payload, want[i])
		}
		if kind, waking := payload["wakeKind"].(string); waking && !slices.Contains(releaseBeforeWakeKinds, kind) {
			t.Errorf("start %d names the wake kind %q, which the release before refuses: it validates %v", id, kind, releaseBeforeWakeKinds)
		}
		if _, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: issue, Payload: raw}); err != nil {
			t.Errorf("start %d after the way backs does not decode: %v", id, err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way backs: %v", err)
	}
	if err := queueRowOfKind(store, "wait_due"); err != nil {
		t.Fatalf("queue a wait_due row after the roll-forward: %v: the wait's list must be the last word again", err)
	}
}

// A wait_due row brings a phase worker's wait to its time (record.WaitDue), queued by the
// declaration's own transaction. The outbox refuses a kind its constraint does not name, so the
// row could not be queued before this migration, and every declaration would fail with it: the
// negative control is that refusal, read before the migration, on a database that already carries
// the run retros' kind list (20261126164240), main's newest list, which this version stands above.
// After it the row is queued, and so is every kind the constraint already named, since the
// migration rewrites the list whole and a kind left out would stop its own effect: every kind of
// main's newest list, read off the constraint the database stands on before the migration —
// retro_bound, the three state kinds, the merge holds' message, the two basis seeds and the design
// changes reconcile among them — is queued after it as every older kind is. A kind that is none is
// still refused, with the check's own SQLSTATE, and so is a merge-lane kind, which went with the
// merge the daemon no longer submits. The rows the release before it left pending — the merge
// forward, the conflict's second read, the plan record, the step record, the role-holders
// publication, the merge-queue kinds and the design changes, basis seeds, merge holds' message and
// retro bound the lists after them added among them, each on an issue and with a payload of its
// own — come through the migration whole: the same id, kind, issue, payload, attempts, due time
// and error.
func TestTheOutboxTakesTheWaitDueKindWith20261129050100(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, waitDueVersion-1)
	// A state row carries the bare project key as its issue; every other kind an issue key.
	queue := func(kind string) error {
		issue := "LEGION-208"
		if strings.HasPrefix(kind, "state_") {
			issue = "LEGION"
		}
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, '{}', 0, now(), '')`, kind, issue)
		return err
	}
	refusedByTheCheck := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName == "outbox_kind_check"
	}
	if err := queue("wait_due"); !refusedByTheCheck(err) {
		t.Fatalf("queueing a wait_due row before the migration = %v, want the kind constraint to refuse it (23514): it is the row the migration exists for", err)
	}
	// main's newest kind list, as the constraint the database stands on before the migration names
	// it (20261126164240_run_retros).
	var check string
	if err := store.Pool().QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'outbox'::regclass and conname = 'outbox_kind_check'`).Scan(&check); err != nil {
		t.Fatalf("read the kind check before the migration: %v", err)
	}
	var mainsNewest []string
	for _, kind := range regexp.MustCompile(`'([a-z_]+)'::`).FindAllStringSubmatch(check, -1) {
		mainsNewest = append(mainsNewest, kind[1])
	}
	if len(mainsNewest) != 37 || !slices.Contains(mainsNewest, "retro_bound") {
		t.Fatalf("the kind check before the migration names %v, want the 37 kinds of main's run retros' list, retro_bound among them", mainsNewest)
	}
	// The pending rows, whole: each field the release before wrote, as text.
	const pendingRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`
	pending := []string{"merge_forward", "conflict_confirm", "plan_record", "step_record", "role_holders_publish", "merge_queue_removal",
		"merge_queue_read", "update_ask", "supervise", "dispatch_status", "design_changes", "pending_basis_seed", "reparent_seed",
		"merge_holds_changed", "retro_bound"}
	for i, kind := range pending {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, jsonb_build_object('pending', $1::text), $3, now() + make_interval(mins => $3), $4)`,
			kind, fmt.Sprintf("LEGION-%d", 300+i), i, fmt.Sprintf("attempt %d failed", i)); err != nil {
			t.Fatalf("queue a pending %s row under the release before: %v", kind, err)
		}
	}
	before := rowsAsText(t, store, pendingRows)
	if len(before) != len(pending) {
		t.Fatalf("the outbox holds %d rows before the migration, want the %d pending rows of the release before", len(before), len(pending))
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the wait_due kind: %v", err)
	}
	if after := rowsAsText(t, store, pendingRows); !reflect.DeepEqual(after, before) {
		t.Fatalf("the pending rows after the migration = %+v, want the release before's rows whole: %+v", after, before)
	}
	kinds := []string{
		"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
		"linger_close", "workspace_remove", "issue_branch", "issue_suspend", "check_wake",
		"check_look", "check_bound", "role_message", "phase_ended", "issue_bundle", "issue_release",
		"gated_steps_publish", "claim_release", "hook_prompt", "design_gates_publish", "update_ask",
		"merge_queue_read", "merge_queue_removal", "role_holders_publish", "step_record", "plan_record",
		"conflict_confirm", "merge_forward", "design_changes", "pending_basis_seed", "reparent_seed",
		"merge_holds_changed", "state_change", "state_admission", "state_boot", "retro_bound", "wait_due",
	}
	if len(kinds) != 38 {
		t.Fatalf("the list names %d kinds, want the 38 the constraint names", len(kinds))
	}
	for _, kind := range mainsNewest {
		if !slices.Contains(kinds, kind) {
			t.Fatalf("the list leaves out %s, a kind of main's newest list", kind)
		}
	}
	for _, kind := range kinds {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row after the migration: %v", kind, err)
		}
	}
	t.Logf("after the migration the outbox takes every kind, wait_due, retro_bound and the three state kinds among them")
	if err := queue("wait_ends"); !refusedByTheCheck(err) {
		t.Fatalf("queueing a row of a kind that is none = %v, want the constraint to refuse it (23514)", err)
	}
	if err := queue("ready_merge"); !refusedByTheCheck(err) {
		t.Fatalf("queueing a ready_merge row = %v, want the constraint to refuse it: the merge lane's kinds went with the merge the daemon no longer submits", err)
	}
}
