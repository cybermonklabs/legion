package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const outboxRetryFloorVersion = 20261209093533

// A populated upgrade preserves old named-column reads and writes separately from send safety:
// a floor-unaware sender is unsafe while a future floor stands, so the actual way-back refuses it.
func TestTheOutboxRetryFloorMigrationPreservesPendingLogicalSends(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, outboxRetryFloorVersion-1)
	outboxRetryFloorUpgrade(t, st, 0)
}

// A database of main's release holds every embedded migration but the floor, those with later
// versions among them, since migrations apply by the recorded set and not by the newest version
// (Store.migrate). Its upgrade applies the floor alone, over the same pending rows, with the same
// floors, way-back refusal, safe way back and re-upgrade.
func TestTheOutboxRetryFloorMigrationAppliesAloneOverMainsReleaseSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	release := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool { return m.Version == outboxRetryFloorVersion })
	if len(release) != len(all)-1 {
		t.Fatalf("the embedded migrations hold %d versions %d, want one", len(all)-len(release), outboxRetryFloorVersion)
	}
	if !slices.ContainsFunc(release, func(m migrations.Migration) bool { return m.Version > outboxRetryFloorVersion }) {
		t.Fatalf("no embedded migration is later than %d, so this case holds nothing a fresh order does not", outboxRetryFloorVersion)
	}
	if _, err := st.migrate(ctx, release); err != nil {
		t.Fatalf("migrate main's release set: %v", err)
	}
	outboxRetryFloorUpgrade(t, st, 1)
}

// outboxRetryFloorUpgrade seeds st, migrated through every version but the floor, with the
// pending rows of both legacy populations, upgrades it and holds the result: wantApplied is the
// count the upgrade must apply, 0 for any.
func outboxRetryFloorUpgrade(t *testing.T, st *Store, wantApplied int) {
	t.Helper()
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	early, late := now.Add(20*time.Minute), now.Add(2*time.Hour)
	old := now.Add(-3 * time.Hour)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 2, 'todo', 'A', 1)`)
	insert := func(kind, payload string, attempts int, due time.Time, lease string) int64 {
		t.Helper()
		var leaseUntil *time.Time
		if lease != "" {
			leaseUntil = &late
		}
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox
			(kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
			values ($1, 'LEGION-208', $2, $3, $4, 'the previous outcome', $5, $6, $7) returning id`,
			kind, payload, attempts, due, old, lease, leaseUntil).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Both legacy populations: attempted pending rows may carry a real server wait in next_at;
	// unattempted, ordinary due and unrelated publication rows carry no such compatibility wait.
	source := insert("notice", `{"kind":"task-stopped","role":"architect"}`, 1, early, "")
	copyID := insert("notice", fmt.Sprintf(`{"kind":"task-stopped","role":"architect","resend_of":%d,"resends":1}`, source), 2, late, "in-flight")
	unattemptedCopy := insert("notice", fmt.Sprintf(`{"kind":"task-stopped","role":"architect","resend_of":%d,"resends":2}`, source), 0, early, "")
	var pending []int64
	for _, kind := range []string{"role_message", "phase_ended", "hook_prompt", "cap_prompt", "update_ask", "controller_notice", "merge_queue_removal", "merge_forward"} {
		pending = append(pending, insert(kind, `{}`, 3, early, ""))
	}
	sentinel := insert("notice", `{"kind":"catch-up","role":"architect","paced_turns":3}`, 0, record.CatchUpHeldAt, "")
	fresh := insert("role_message", `{}`, 0, early, "")
	past := insert("role_message", `{}`, 1, old, "")
	unrelated := insert("supervise", `{}`, 4, late, "")
	exec(`insert into processed_events (source, event_id) values ('outbox-notice-ended', 'legion-outbox:999')`)
	const identity = `select concat_ws('|', id, kind, issue, payload, attempts, last_error, created_at, lease_token, lease_until) from outbox order by id`
	before := rowsAsText(t, st, identity)
	// This is the previous consumer's actual named-column SQL shape, not a column-list assertion.
	var readKind, readIssue string
	if err := st.Pool().QueryRow(ctx, `select kind, issue from outbox where id = $1`, source).Scan(&readKind, &readIssue); err != nil {
		t.Fatal(err)
	}
	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("forward upgrade: %v", err)
	}
	if wantApplied != 0 && applied != wantApplied {
		t.Fatalf("forward upgrade applied %d migrations, want %d: the floor alone", applied, wantApplied)
	}
	if after := rowsAsText(t, st, identity); !reflect.DeepEqual(after, before) {
		t.Fatalf("upgrade changed pending identities, payloads, attempts, leases or pacing:\n%v\nwant\n%v", after, before)
	}
	// The previous release can still read and update named columns. It cannot enforce the new gate.
	exec(`update outbox set last_error = last_error where id = $1`, source)
	if err := st.Pool().QueryRow(ctx, `select kind, issue from outbox where id = $1`, source).Scan(&readKind, &readIssue); err != nil || readKind != "notice" || readIssue != "LEGION-208" {
		t.Fatalf("previous named-column read after upgrade = %s %s, %v", readKind, readIssue, err)
	}
	floor := func(id int64, want *time.Time, immediate bool) {
		t.Helper()
		var got *time.Time
		var due time.Time
		if err := st.Pool().QueryRow(ctx, `select retry_after_at, next_at from outbox where id = $1`, id).Scan(&got, &due); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == nil) || (got != nil && !got.Equal(*want)) {
			t.Fatalf("row %d floor = %v, want %v", id, got, want)
		}
		if immediate && due.After(time.Now()) {
			t.Fatalf("row %d waits until %s for local expiry/terminal evaluation", id, due)
		}
	}
	for _, id := range []int64{source, copyID, unattemptedCopy} {
		floor(id, &late, id != copyID)
	}
	for _, id := range pending {
		floor(id, &early, true)
	}
	for _, id := range []int64{sentinel, fresh, past, unrelated} {
		floor(id, nil, false)
	}
	var leasedDue time.Time
	if err := st.Pool().QueryRow(ctx, `select next_at from outbox where id = $1`, copyID).Scan(&leasedDue); err != nil || !leasedDue.Equal(late) {
		t.Fatalf("leased continuation's due time = %s, %v, want unchanged %s", leasedDue, err, late)
	}
	// The floor-aware consumer reads real populated rows, including a continuation copied before
	// the migration, without losing the effective logical floor.
	var due []record.OutboxRow
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		due, err = record.NewStore().DueRows(ctx, tx, "LEGION", "LEGION-208", []record.OutboxKind{record.OutboxKindNotice}, time.Now())
		return err
	}); err != nil || len(due) != 2 {
		t.Fatalf("new consumer's local evaluations = %v, %v, want source and unattempted copy only", due, err)
	}
	block, err := migrations.WayBack(outboxRetryFloorVersion)
	if err != nil {
		t.Fatal(err)
	}
	// Simple protocol executes the documented block as one transaction, as the operator does.
	if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err == nil || !strings.Contains(err.Error(), "outstanding send floors prohibit a floor-unaware downgrade") {
		t.Fatalf("unsafe way-back = %v, want the outstanding-floor refusal", err)
	}
	floor(source, &late, true)
	if got := timesRecorded(t, st, outboxRetryFloorVersion); got != 1 {
		t.Fatalf("refused way-back removed migration version: %d", got)
	}
	if after := rowsAsText(t, st, identity); !reflect.DeepEqual(after, before) {
		t.Fatal("refused way-back changed pending messages")
	}
	exec(`update outbox set retry_after_at = now() - interval '1 second' where retry_after_at is not null`)
	if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("safe way-back: %v", err)
	}
	if got := timesRecorded(t, st, outboxRetryFloorVersion); got != 0 {
		t.Fatalf("safe way-back kept version %d", got)
	}
	if after := rowsAsText(t, st, identity); !reflect.DeepEqual(after, before) {
		t.Fatal("safe way-back changed pending messages")
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("safe re-upgrade applied %d, %v, want this migration only", applied, err)
	}
	var ended bool
	if err := st.Pool().QueryRow(ctx, `select exists(select 1 from processed_events where source = 'outbox-notice-ended' and event_id = 'legion-outbox:999')`).Scan(&ended); err != nil || !ended {
		t.Fatalf("way-back/re-upgrade lost the logical terminal marker: %t, %v", ended, err)
	}
}
