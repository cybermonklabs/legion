package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The pause's upsert waits while a retirement holds the claim row. When the retirement commits,
// the pause must keep its completion, not the empty value from the machine's older claim.
func TestAPauseClaimKeepsACompletionCommittedWhileItWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	retirement, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = retirement.Rollback(ctx) }()
	var pid int
	if err := retirement.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	want := supervise.PhaseCompletion{Session: c.Session, Generation: 7, Phase: phase.Testing, PlanTask: "task", Entry: 4}
	if _, err := retirement.Exec(ctx, `update claims set completed_phase_session=$2, completed_phase_generation=$3,
		completed_phase_name=$4, completed_phase_task=$5, completed_phase_entry=$6 where token=$1`,
		string(c.Token), want.Session, want.Generation, string(want.Phase), want.PlanTask, want.Entry); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateSuspended
	c.Locator = nil
	done := make(chan error, 1)
	go func() {
		done <- Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return st.PutPauseClaimTx(ctx, tx, c, true)
		})
	}()
	testwait.Eventually(t, "the pause upsert to wait on the retirement's row lock", func() bool {
		var waiting bool
		err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
		if err != nil {
			t.Fatalf("read the blocked transaction: %v", err)
		}
		return waiting
	})
	if err := retirement.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pause write", done); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.State != supervise.StateSuspended || got.CompletedPhase != want {
		t.Fatalf("the paused claim is %+v, found %v, error %v; want suspended with completion %+v", got, found, err, want)
	}
	// An ordinary pause still writes the completion it is given, including an intentional clear.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return st.PutPauseClaimTx(ctx, tx, c, false)
	}); err != nil {
		t.Fatal(err)
	}
	got, found, err = st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.CompletedPhase != (supervise.PhaseCompletion{}) {
		t.Fatalf("the ordinary pause left %+v, found %v, error %v; want a cleared completion", got.CompletedPhase, found, err)
	}
}

// A pause that owns an intentional clear must not retain an older completion.
func TestAnOrdinaryPauseCanClearACompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-tester")
	c.CompletedPhase = supervise.PhaseCompletion{Session: c.Session, Generation: 7, Phase: phase.Testing, Entry: 4}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.CompletedPhase = supervise.PhaseCompletion{}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return st.PutPauseClaimTx(ctx, tx, c, false)
	}); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.CompletedPhase != (supervise.PhaseCompletion{}) {
		t.Fatalf("the ordinary pause left %+v, found %v, error %v; want a cleared completion", got.CompletedPhase, found, err)
	}
}
