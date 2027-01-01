package indexretirement

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps the default logger to observe actual retirement outcomes.
func TestTheRetirementLogsItsOwnBoundButNotAnEarlierCancellation(t *testing.T) {
	for _, early := range []bool{false, true} {
		name := "own bound"
		if early {
			name = "early cancellation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			running, cancel := context.WithCancel(ctx)
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(ctx, "create index user_threads_unread on user_threads (login, replied_at desc, thread_id desc) where unread"); err != nil {
				t.Fatal(err)
			}
			holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.Background())
			if _, err := holder.Exec(ctx, "begin; select from user_threads limit 1"); err != nil {
				t.Fatal(err)
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			fake := clocktest.New(time.Now())
			serving := make(chan struct{})
			close(serving)
			done := make(chan struct{})
			bound := 100 * time.Millisecond
			if early {
				bound = 10 * time.Second
			}
			retiring, err := store.Open(ctx, database.Pool.Config().ConnString(), store.WithLocking(pgmigrate.Locking{
				Clock: clock.Real(), Timeout: 10 * time.Second, StatementTimeout: bound,
			}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(retiring.Pool.Close)
			go func() {
				defer close(done)
				runIndexRetirementOn(running, fake, retiring.RetireIndexes, time.Minute, serving)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the retirement loop to stop", done)
			})
			if early {
				pid := testwait.Until(t, "the retirement drop waiting for its reader", func() (int32, bool) {
					var pid int32
					err := database.Pool.QueryRow(ctx, `select a.pid from pg_stat_activity a join pg_locks l on l.pid = a.pid
						where a.datname = current_database() and a.query like 'drop index concurrently%' and l.locktype = 'virtualxid' and not l.granted`).Scan(&pid)
					return pid, err == nil
				})
				if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
					t.Fatal(err)
				}
			}
			fake.AwaitArmed(t, "the next retirement try after the real PostgreSQL cancellation", 1)
			var failures []string
			for _, record := range records.Records() {
				if record.Level == slog.LevelError {
					failures = append(failures, record.Message)
				}
			}
			if early && len(failures) != 0 || !early && (len(failures) != 1 || failures[0] != indexRetirementFailedLine) {
				t.Fatalf("early %t: failure lines = %v, want an own-bound failure only", early, failures)
			}
			if _, err := holder.Exec(ctx, "rollback"); err != nil {
				t.Fatal(err)
			}
			fake.Advance(time.Minute)
			testwait.Receive(t, "the same retirement loop's successful next pass", done)
			var remains bool
			if err := database.Pool.QueryRow(ctx, "select to_regclass('public.user_threads_unread') is not null").Scan(&remains); err != nil || remains {
				t.Fatalf("retired index remains = %t (%v)", remains, err)
			}
		})
	}
}
