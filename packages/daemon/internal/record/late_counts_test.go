package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestBoundaryCheckedAwaitsRequireABoundaryAwareReader(t *testing.T) {
	want := []AwaitedEnd{{Span: 0, Generation: 2}}
	count := LateCount{Awaits: want, EndBoundary: time.Unix(10, 0).UTC()}
	encoded, err := json.Marshal(count)
	must(t, err)
	var legacy struct {
		Awaits []AwaitedEnd `json:"awaits"`
	}
	must(t, json.Unmarshal(encoded, &legacy))
	if len(legacy.Awaits) != 0 {
		t.Fatalf("the old reader can consume %+v without the end boundary", legacy.Awaits)
	}
	var current LateCount
	must(t, json.Unmarshal(encoded, &current))
	if !current.EndBoundary.Equal(count.EndBoundary) || !reflect.DeepEqual(current.Awaits, want) {
		t.Fatalf("decoded boundary and awaits = %v, %+v, want %v, %+v", current.EndBoundary, current.Awaits, count.EndBoundary, want)
	}
	var old LateCount
	must(t, json.Unmarshal([]byte(`{"awaits":[{"span":0,"generation":2}]}`), &old))
	if !old.EndBoundary.IsZero() || !reflect.DeepEqual(old.Awaits, want) {
		t.Fatalf("decoded old boundary and awaits = %v, %+v, want zero time and %+v", old.EndBoundary, old.Awaits, want)
	}
}

func TestALateCountIsFoundByTheLaunchItAwaits(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	store := NewStore()
	const agent claim.Token = "legion-legion-legion-209-planner"
	count := func(id string, generations ...uint64) LateCount {
		awaits := make([]AwaitedEnd, 0, len(generations))
		spans := []CountSpan{}
		for i, generation := range generations {
			awaits = append(awaits, AwaitedEnd{Span: i, Generation: generation})
			spans = append(spans, CountSpan{SetModel: "stand-in/model", Start: &shimwire.Totals{}})
		}
		return LateCount{Project: "LEGION", Issue: "LEGION-209", Spans: spans, Awaits: awaits, SetModelWritten: true,
			Record: StepRecord{ID: id, Task: "default", Step: 1, Kind: "step", Role: "planner", Agent: string(agent), Generation: 1}}
	}
	awaiting := func(t *testing.T, tx pgx.Tx, key LaunchKey) []string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `select id from step_late_counts where agent = $1 and $2 = any(awaits) order by id`, string(key.Claim), int64(key.Generation))
		must(t, err)
		defer rows.Close()
		ids := []string{}
		for rows.Next() {
			var id string
			must(t, rows.Scan(&id))
			ids = append(ids, id)
		}
		must(t, rows.Err())
		return ids
	}
	const first, second = "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", "25f62afd-6a38-5b4e-b39c-d02c62e3eac4"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, store.KeepLateCount(t.Context(), tx, count(first, 2)))
		for _, tc := range []struct {
			key  LaunchKey
			want []string
		}{
			{LaunchKey{Claim: agent, Generation: 2}, []string{first}},
			{LaunchKey{Claim: agent, Generation: 3}, []string{}},
			{LaunchKey{Claim: "legion-legion-legion-209-tester", Generation: 2}, []string{}},
		} {
			if got := awaiting(t, tx, tc.key); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the late counts awaiting %s at %d = %v, want %v", tc.key.Claim, tc.key.Generation, got, tc.want)
			}
		}
		var stored LateCount
		var raw []byte
		must(t, tx.QueryRow(t.Context(), `select count from step_late_counts where id = $1`, first).Scan(&raw))
		must(t, json.Unmarshal(raw, &stored))
		if want := count(first, 2); !reflect.DeepEqual(stored, want) {
			t.Fatalf("the late count kept = %+v, want %+v", stored, want)
		}
		must(t, store.KeepLateCount(t.Context(), tx, count(first, 3)))
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 2}); len(got) != 0 {
			t.Fatalf("a count kept again awaiting launch 3 is still found by launch 2: %v", got)
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 3}); !reflect.DeepEqual(got, []string{first}) {
			t.Fatalf("a count kept again awaiting launch 3 is found by it as %v, want %v", got, []string{first})
		}
		must(t, store.DropLateCount(t.Context(), tx, first))
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 3}); len(got) != 0 {
			t.Fatalf("a dropped count is still found: %v", got)
		}
		must(t, store.KeepLateCount(t.Context(), tx, count(first, 2)))
		if _, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1) where id = $2`,
			LateCountKept.Seconds()+1, first); err != nil {
			t.Fatalf("age the late count: %v", err)
		}
		other := count("8c1f9a7e-7a1b-5c2d-9e3f-4a5b6c7d8e9f", 2)
		other.Project = "OTHER"
		other.Record.Agent = "legion-other-other-209-planner"
		must(t, store.KeepLateCount(t.Context(), tx, other))
		if _, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1) where id = $2`,
			LateCountKept.Seconds()+1, other.Record.ID); err != nil {
			t.Fatalf("age the other project's late count: %v", err)
		}
		must(t, store.KeepLateCount(t.Context(), tx, count(second, 2)))
		duringRecovery, err := store.DropStaleLateCounts(t.Context(), tx, "LEGION", true)
		must(t, err)
		if len(duringRecovery) != 0 {
			t.Fatalf("expiry dropped legacy counts during end recovery: %+v", duringRecovery)
		}
		dropped, err := store.DropStaleLateCounts(t.Context(), tx, "LEGION", false)
		must(t, err)
		if want := count(first, 2); len(dropped) != 1 || !reflect.DeepEqual(dropped[0], want) {
			t.Fatalf("the stale counts dropped = %+v, want the count older than %s alone: %+v", dropped, LateCountKept, want)
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 2}); !reflect.DeepEqual(got, []string{second}) {
			t.Fatalf("after the drop of a count older than %s, the counts awaiting launch 2 are %v, want the younger one alone", LateCountKept, got)
		}
		var others int
		if err := tx.QueryRow(t.Context(), `select count(*) from step_late_counts where project = 'OTHER'`).Scan(&others); err != nil {
			t.Fatalf("read the other project's late counts: %v", err)
		}
		if others != 1 {
			t.Fatalf("the LEGION drop left %d OTHER-project counts, want the one it aged untouched", others)
		}
	})
}

func TestLegacyStepEndExpiryUsesTheClockAfterWaitingForItsRow(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	count := LateCount{Project: "LEGION", Issue: "LEGION-209", StartedAt: time.Now().UTC(),
		Awaits: []AwaitedEnd{{Generation: 2}}, Record: StepRecord{
			ID: "5be053cd-8f04-5cef-a880-505f7b4ef93b", Agent: "legion-legion-legion-209-planner",
			Task: "default", Step: 1, Kind: "step", Role: "planner", Generation: 1,
		}}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.KeepLateCount(ctx, tx, count))
	})
	var expiry time.Time
	must(t, st.Pool().QueryRow(ctx, `update step_late_counts
		set kept_at = clock_timestamp() - make_interval(secs => $1 - 2)
		where id = $2 returning kept_at + make_interval(secs => $1)`, LateCountKept.Seconds(), count.Record.ID).Scan(&expiry))
	held, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = held.Rollback(ctx) }()
	var holder int32
	must(t, held.QueryRow(ctx, `select pg_backend_pid() from step_late_counts where id = $1 for update`, count.Record.ID).Scan(&holder))

	type outcome struct {
		resolution LegacyStepEndResolution
		err        error
	}
	transactionStart := make(chan time.Time, 1)
	done := make(chan outcome, 1)
	go func() {
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			done <- outcome{err: err}
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var started time.Time
		if err := tx.QueryRow(ctx, "select now()").Scan(&started); err != nil {
			done <- outcome{err: err}
			return
		}
		transactionStart <- started
		result, err := records.ResolveLegacyStepEnd(ctx, tx, count, time.Time{})
		if err == nil {
			err = tx.Commit(ctx)
		}
		done <- outcome{resolution: result, err: err}
	}()
	select {
	case started := <-transactionStart:
		if !started.Before(expiry) {
			t.Fatalf("resolver transaction started at %s after expiry %s", started, expiry)
		}
	case result := <-done:
		t.Fatalf("resolver returned before it could wait for the locked row: %+v", result)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	testwait.Eventually(t, "the resolver to wait for the exact pending row", func() bool {
		var waiting bool
		must(t, st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&waiting))
		return waiting
	})
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the locked row to reach its expiry", func() bool {
		var expired bool
		must(t, st.Pool().QueryRow(ctx, "select clock_timestamp() >= $1::timestamptz", expiry).Scan(&expired))
		return expired
	})
	must(t, held.Commit(ctx))
	result := testwait.Receive(t, "the resolver to take the row after expiry", done)
	if result.err != nil || !result.resolution.Pending || result.resolution.Expiry.IsZero() || result.resolution.Expiry.After(time.Now()) {
		t.Fatalf("resolver waited through expiry %s but produced %+v, error %v, want a fresh retry due now", expiry, result.resolution, result.err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		fresh, err := records.ResolveLegacyStepEnd(ctx, tx, count, time.Time{})
		if err != nil || !fresh.Dropped {
			t.Fatalf("a fresh absence after expiry returned %+v, error %v, want the count dropped", fresh, err)
		}
	})
	var left int
	must(t, st.Pool().QueryRow(ctx, "select count(*) from step_late_counts where id = $1", count.Record.ID).Scan(&left))
	if left != 0 {
		t.Fatalf("expired count still has %d rows after the resolver committed", left)
	}
}
