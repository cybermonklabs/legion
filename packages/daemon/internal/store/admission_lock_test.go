package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestPauseAndResumeWaitForTheAdmissionTransaction(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	operator := PauseActor{Kind: PauseByOperator}
	for _, change := range []struct {
		name string
		run  func() error
	}{
		{"pause", func() error {
			_, _, err := st.Pause(ctx, PauseRequest{Project: "LEGION", By: operator, Reason: "pause work", At: pausedAt, StopRow: pauseStopRow})
			return err
		}},
		{"resume", func() error {
			_, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: operator, At: pausedAt.Add(time.Minute)})
			return err
		}},
	} {
		holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if err := pg.TakeLock(ctx, holder, pg.KeyEngine, "admission"); err != nil {
			t.Fatal(err)
		}
		var pid int32
		if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- change.run() }()
		if !testwait.Holds(4*time.Second, testwait.Poll, func() bool {
			var waiting bool
			if err := st.Pool().QueryRow(ctx, `select exists (
				select 1 from pg_locks where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
			)`, pid).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting
		}) {
			t.Fatalf("%s did not wait for the admission transaction", change.name)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s after admission committed: %v", change.name, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not finish: %v", change.name, ctx.Err())
		}
	}
}
