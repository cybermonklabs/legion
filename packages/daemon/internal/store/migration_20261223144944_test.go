package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const wakeRecordGenerationVersion = 20261223144944

// legacyWakeStore starts with the activation, acknowledgement floor and failed message that the
// daemon can write before it records wake generations.
func legacyWakeStore(t *testing.T) *Store {
	t.Helper()
	st := emptyStore(t)
	migrateThrough(t, st, wakeRecordGenerationVersion-1)
	_, err := st.Pool().Exec(t.Context(), `
		insert into wake_trust (project, stream_id, boundary, private)
		values ('LEGION', 'stream-1', 80, false);
		insert into wake_ack_floors (consumer, stream_id, stream_seq)
		values ('legion-go-LEGION-wake-project', 'stream-1', 82);
		insert into intake_failures (project, consumer, subject, stream_seq, wake_stream_id,
			stored_at, payload, first_failed_at, updated_at, deliveries)
		values ('LEGION', 'legion-go-LEGION-wake-project', 'notifications.legion.legion.wake', 83,
			'stream-1', now(), 'wake bytes', now(), now(), 1),
		('LEGION', 'legion-go-LEGION-wake', 'notifications.legion.wake', 83,
			'', now(), 'shared wake bytes', now(), now(), 1);`)
	if err != nil {
		t.Fatalf("seed generation-one wake data before the migration: %v", err)
	}
	return st
}

func TestWakeRecordGenerationWayBackRestoresGenerationOne(t *testing.T) {
	t.Parallel()
	st := legacyWakeStore(t)
	block := wayBackOf(t, wakeRecordGenerationVersion, "record generations for wake activation")
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, wakeRecordGenerationVersion, block)
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	got := rowsAsText(t, st, `select 'trust:' || record_generation || ':' || (supersedes is null)::text from wake_trust
		union all select 'floor:' || record_generation from wake_ack_floors
		union all select 'failure:' || wake_record_generation from intake_failures order by 1`)
	if want := []string{"failure:0", "failure:1", "floor:1", "trust:1:true"}; !slices.Equal(got, want) {
		t.Fatalf("generation backfill after upgrade = %q, want %q", got, want)
	}
}

func TestWakeRecordGenerationWayBackRefusesSupersession(t *testing.T) {
	t.Parallel()
	block := wayBackOf(t, wakeRecordGenerationVersion, "record generations for wake activation")
	const advance = `update wake_trust set record_generation = 2, boundary = 30,
		supersedes = '{"generation":1,"boundary_seq":80,"observed_last_seq":30,"read_at":"2026-12-01T00:00:00Z","reason":"stream-rollback"}'
		where project = 'LEGION' and stream_id = 'stream-1'`
	const archive = `insert into wake_trust_history (project, stream_id, record_generation, boundary, private)
		values ('LEGION', 'stream-1', 1, 80, false)`
	seed := func(t *testing.T, statements ...string) *Store {
		t.Helper()
		st := legacyWakeStore(t)
		if applied := migrateThrough(t, st, wakeRecordGenerationVersion); applied != 1 {
			t.Fatalf("applied %d migrations, want wake record generation alone", applied)
		}
		for _, statement := range statements {
			tag, err := st.Pool().Exec(t.Context(), statement)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed supersession with %q: %v, %v; want one row", statement, tag, err)
			}
		}
		return st
	}

	t.Run("control without the guard drops the history", func(t *testing.T) {
		before, guard, ok := strings.Cut(block, "do $$")
		if !ok {
			t.Fatal("the way back has no guard to remove")
		}
		_, after, ok := strings.Cut(guard, "end $$;")
		if !ok {
			t.Fatal("the guard has no closing delimiter")
		}
		st := seed(t, archive, advance)
		if err := runWayBack(t, st, before+after); err != nil {
			t.Fatalf("run the unguarded way back across a supersession: %v", err)
		}
		got := rowsAsText(t, st, `select (to_regclass('wake_trust_history') is null)::text`)
		if !slices.Equal(got, []string{"true"}) {
			t.Fatalf("the unguarded way back did not drop wake_trust_history: %q", got)
		}
	})

	for _, tc := range []struct{ name, statement string }{
		{"active generation above one", advance},
		{"retained history", archive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := seed(t, tc.statement)
			before := databaseState(t, st)
			err := runWayBack(t, st, block)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != "P0001" || !strings.Contains(refused.Message, "wake activation has been superseded") {
				t.Fatalf("way back across a supersession = %v, want PostgreSQL to refuse it", err)
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) != 0 {
				t.Fatalf("the refused way back added %q and removed %q", extra, missing)
			}
		})
	}
}
