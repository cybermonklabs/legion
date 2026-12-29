package store

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const refusalKeysVersion = 20261227120818

// The way back of 20261227120818_refusal_keys (migrations.WayBack) goes up, back and up again: on a
// database migrated to just below it, holding a queued controller notice with no count that kept
// its first publish, the migration, its way back and the migration again leave the schema, the
// versions recorded, the triggers and every row as they stood before the first application and
// after it, so a way back that drops the first publish of every row fails it.
//
// The release before this one sends a row's kept first publish (outbox.first_publish) under the key
// it names, and a row with a count kept its first publish under a key with that count: a controller
// notice's kept payload names that key too. So the way back drops the first publish of each row
// with a count, whatever its kind and count, and that release composes the row again under its key
// with no count; a row with no count keeps its first publish. The controls are ways back that
// clear no row, every row, only a count of 1 or only controller notices.
func TestTheRefusalKeysMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	t.Run("installed after the conversation migration", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := emptyStore(t)
		all, err := migrations.All()
		if err != nil {
			t.Fatal(err)
		}
		var previous []migrations.Migration
		for _, migration := range all {
			if migration.Version != refusalKeysVersion {
				previous = append(previous, migration)
			}
		}
		if len(previous) != len(all)-1 {
			t.Fatal("the migration set must contain the refusal-key migration once")
		}
		if _, err := st.migrate(ctx, previous); err != nil {
			t.Fatalf("migrate the release without refusal counts: %v", err)
		}
		const conversationVersion = 20261226063429
		if got := timesRecorded(t, st, conversationVersion); got != 1 {
			t.Fatalf("the conversation migration is recorded %d times, want one", got)
		}
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('role_message', 'LEGION-208', '{"role":"legion-legion-legion-208-implementer","body":"the check finished"}', 0, now(), '');
			insert into answer_questions (id, project, identity, session, token, issue, role, kind,
				may_ask_nothing, handoff, state, received_at, last_seen_at, updated_at)
			values ('earlier-question', 'legion', 'dispatch:earlier-question', 'ses_tester',
				'legion-legion-legion-208-tester', 'LEGION-208', 'tester', 'message',
				false, '{}', 'received', now(), now(), now())`); err != nil {
			t.Fatalf("seed rows from the release without refusal counts: %v", err)
		}
		if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
			t.Fatalf("upgrade applied %d migrations, error %v, want only the missing refusal-key migration", applied, err)
		}
		var outboxCount, questionCount int
		if err := st.Pool().QueryRow(ctx, `select
			(select refusals from outbox where issue = 'LEGION-208'),
			(select forward_refusals from answer_questions where id = 'earlier-question')`).
			Scan(&outboxCount, &questionCount); err != nil || outboxCount != 0 || questionCount != 0 {
			t.Fatalf("existing rows have refusal counts %d/%d, error %v, want both zero", outboxCount, questionCount, err)
		}
		if timesRecorded(t, st, refusalKeysVersion) != 1 || timesRecorded(t, st, conversationVersion) != 1 {
			t.Fatal("the upgrade must record both refusal counts and the conversation migration once")
		}
		if _, err := st.Pool().Exec(ctx, `update outbox set refusals = 2 where issue = 'LEGION-208';
			update answer_questions set forward_refusals = 3 where id = 'earlier-question'`); err != nil {
			t.Fatal(err)
		}
		if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
			t.Fatalf("second upgrade applied %d migrations, error %v, want none", applied, err)
		}
		if err := st.Pool().QueryRow(ctx, `select
			(select refusals from outbox where issue = 'LEGION-208'),
			(select forward_refusals from answer_questions where id = 'earlier-question')`).
			Scan(&outboxCount, &questionCount); err != nil || outboxCount != 2 || questionCount != 3 {
			t.Fatalf("second upgrade changed refusal counts to %d/%d, error %v, want 2/3", outboxCount, questionCount, err)
		}
	})
	const release = "the release before a refused message goes out under a new key"
	t.Run("round trip", func(t *testing.T) {
		t.Parallel()
		store := emptyStore(t)
		migrateThrough(t, store, refusalKeysVersion-1)
		if _, err := store.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, first_publish)
			values ('controller_notice', 'LEGION-208', '{"kind": "held", "role": "planner", "phase": "planning"}', 1, now(),
				'publish the controller notice: listener returned 503 Service Unavailable',
				jsonb_build_object('message', 'held on LEGION-208', 'dedupe_key', 'legion-outbox:1:1797665400123456',
					'payload', '{"key": "legion-outbox:1:1797665400123456", "kind": "held", "role": "planner"}'))`); err != nil {
			t.Fatalf("seed a queued controller notice with no count: %v", err)
		}
		if _, err := store.Pool().Exec(t.Context(), `insert into processed_events (source, event_id, processed_at)
			values ('unrelated-history', 'kept-event', '2026-12-01T00:00:00Z')`); err != nil {
			t.Fatalf("seed unrelated processed history: %v", err)
		}
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, refusalKeysVersion, wayBackOf(t, refusalKeysVersion, release))
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
		}
	})
	for _, count := range []int{0, 2} {
		t.Run("a legacy copy across rollback with initial count "+strconv.Itoa(count), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := emptyStore(t)
			migrateThrough(t, store, refusalKeysVersion)
			records := record.NewStore()
			notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request", ResendOf: 7, Resends: 1}
			row, err := record.NewOutboxRow("LEGION-208", notice, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.Refusals = count
			var id int64
			if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				id, err = records.EnqueueID(ctx, tx, row)
				if err != nil {
					return err
				}
				_, err = records.MarkProcessed(ctx, tx, record.LegacyNoticeCopySource, strconv.FormatInt(id, 10))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if count > 0 {
				if _, err := store.Pool().Exec(ctx, `update outbox set first_publish = jsonb_build_object(
					'message', 'the counted publication', 'payload', payload::text,
					'dedupe_key', 'legion-outbox:7:' || (extract(epoch from created_at) * 1000000)::bigint::text || ':r2')
					where id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			readKey := func(stage string, countedColumn bool, wantCount int) {
				t.Helper()
				var legacy bool
				var saved []byte
				counter := "0"
				if countedColumn {
					counter = "refusals"
				}
				if err := TransactWith(ctx, store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					if err := tx.QueryRow(ctx, `select id, kind, issue, payload, created_at, first_publish, `+counter+` from outbox where id = $1`, id).
						Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt, &saved, &row.Refusals); err != nil {
						return err
					}
					var err error
					legacy, err = records.Processed(ctx, tx, record.LegacyNoticeCopySource, strconv.FormatInt(id, 10))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				decoded, err := record.DecodeOutboxPayload(row)
				if err != nil {
					t.Fatal(err)
				}
				key, err := record.SendKey(row, decoded, "legion", legacy)
				wantKey := "legion-outbox:7"
				if wantCount > 0 {
					wantKey += ":" + strconv.FormatInt(row.CreatedAt.UnixMicro(), 10) + ":r2"
				}
				if err != nil || key != wantKey || !legacy || row.Refusals != wantCount ||
					(saved != nil) != (wantCount > 0) || row.CreatedAt.IsZero() {
					t.Fatalf("%s: legacy copy sends %q (%v), marked %t, count %d, saved publication %s, created_at %s; want key %s and count %d",
						stage, key, err, legacy, row.Refusals, saved, row.CreatedAt, wantKey, wantCount)
				}
			}
			readKey("before rollback", true, count)
			if err := runWayBack(t, store, wayBackOf(t, refusalKeysVersion, release)); err != nil {
				t.Fatal(err)
			}
			readKey("after the way back", false, 0)
			migrateThrough(t, store, refusalKeysVersion)
			readKey("after migration again without running the older daemon", true, 0)
		})
	}
	const clear = "update outbox set first_publish = null where refusals > 0;"
	for _, tc := range []struct {
		name, clear string
		wanted      bool
	}{
		{name: "the way back", clear: clear, wanted: true},
		{name: "control: no clear"},
		{name: "control: a clear of every row", clear: "update outbox set first_publish = null;"},
		{name: "control: a clear only where the count is 1", clear: "update outbox set first_publish = null where refusals = 1;"},
		{name: "control: a clear only of controller notices",
			clear: "update outbox set first_publish = null where refusals > 0 and kind = 'controller_notice';"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := emptyStore(t)
			migrateThrough(t, store, refusalKeysVersion)
			if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, first_publish, refusals)
				values ('controller_notice', 'LEGION-208', '{"kind": "held", "role": "planner", "phase": "planning"}', 2, now(),
					'publish the controller notice: listener returned 404 Not Found',
					jsonb_build_object('message', 'held on LEGION-208', 'dedupe_key', 'legion-outbox:1:1797665400123456:r1',
						'payload', '{"key": "legion-outbox:1:1797665400123456:r1", "kind": "held", "role": "planner"}'), 1),
				('role_message', 'LEGION-209', '{"role": "legion-legion-legion-209-implementer", "body": "CI settled at head"}', 3, now(),
					'publish the message: listener returned 404 Not Found',
					'{"message": "CI settled at head", "payload": "\"CI settled at head\"", "dedupe_key": "legion-outbox:2:1797665400123457:r2"}', 2),
				('role_message', 'LEGION-210', '{"role": "legion-legion-legion-210-implementer", "body": "CI settled at head"}', 1, now(),
					'publish the message: listener returned 503 Service Unavailable',
					'{"message": "CI settled at head", "payload": "\"CI settled at head\"", "dedupe_key": "legion-outbox:3:1797665400123458"}', 0)`); err != nil {
				t.Fatalf("seed two rows with a count and one with none: %v", err)
			}
			block := wayBackOf(t, refusalKeysVersion, release)
			if tc.clear != clear {
				changed := strings.Replace(block, clear, tc.clear, 1)
				if changed == block {
					t.Fatalf("the way back of %d holds no %q to change", refusalKeysVersion, clear)
				}
				block = changed
			}
			if err := runWayBack(t, store, block); err != nil {
				t.Fatalf("run the way back: %v", err)
			}
			var keys []string
			if err := store.Pool().QueryRow(ctx, `select coalesce(array_agg(issue || ' ' || coalesce(first_publish->>'dedupe_key', 'none') order by issue), '{}')
				from outbox`).Scan(&keys); err != nil {
				t.Fatalf("read the first publishes after the way back: %v", err)
			}
			want := []string{"LEGION-208 none", "LEGION-209 none", "LEGION-210 legion-outbox:3:1797665400123458"}
			if tc.wanted != (strings.Join(keys, ", ") == strings.Join(want, ", ")) {
				t.Fatalf("after the way back the rows keep the first publishes %q; want %q: %t", keys, want, tc.wanted)
			}
		})
	}
}
