package store

import (
	"strings"
	"testing"
)

// refusalKeysVersion is 20261222215111_refusal_keys.up.sql, the counts of the Envoy listener's
// refusals of a row's publish and of a question's forward.
const refusalKeysVersion = 20261222215111

// The way back of 20261222215111_refusal_keys (migrations.WayBack) goes up, back and up again: on a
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
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, store, refusalKeysVersion, wayBackOf(t, refusalKeysVersion, release))
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
		}
	})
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
