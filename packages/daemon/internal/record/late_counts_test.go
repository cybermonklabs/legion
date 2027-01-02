package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBoundaryCheckedAwaitsRequireABoundaryAwareReader(t *testing.T) {
	var legacy struct {
	}
	if len(legacy.Awaits) != 0 {
		t.Fatalf("the old reader can consume %+v without the end boundary", legacy.Awaits)
	}
}

func TestALateCountIsFoundByTheLaunchItAwaits(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	_ = NewStore()
	const agent claim.Token = "legion-legion-legion-209-planner"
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
		var raw []byte
		must(t, tx.QueryRow(t.Context(), `select count from step_late_counts where id = $1`, first).Scan(&raw))
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 2}); len(got) != 0 {
			t.Fatalf("a count kept again awaiting launch 3 is still found by launch 2: %v", got)
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 3}); !reflect.DeepEqual(got, []string{first}) {
			t.Fatalf("a count kept again awaiting launch 3 is found by it as %v, want %v", got, []string{first})
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 3}); len(got) != 0 {
			t.Fatalf("a dropped count is still found: %v", got)
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 2}); !reflect.DeepEqual(got, []string{second}) {
			t.Fatalf("after the drop of a count older than, the counts awaiting launch 2 are %v, want the younger one alone", got)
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
	_ = NewStore()
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
	})
	var expiry time.Time
	held, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = held.Rollback(ctx) }()
	var holder int32

	type outcome struct {
		err error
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
		done <- outcome{}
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
	})
	var left int
	if left != 0 {
		t.Fatalf("expired count still has %d rows after the resolver committed", left)
	}
}
