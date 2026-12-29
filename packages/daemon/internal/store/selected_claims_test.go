package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestSelectedClaimMarksFollowSavepointsAndPooledTransactions(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	failed := errors.New("roll back the selector mutation")
	read := func(ctx context.Context, tx pgx.Tx, want ...string) error {
		got, err := records.SelectedClaimIssues(ctx, tx, stateProject, "legion")
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) {
			t.Errorf("changed issues = %v, want %v", got, want)
		}
		return nil
	}
	write := func(ctx context.Context, tx pgx.Tx, key string) error {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, state, generation,
			session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $2, 'implementer', 'working', 1, '', '', 0, 0, 0, 0)`, "claim-"+key, key)
		return err
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "LEGION-501"); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return err
		}
		if err := read(ctx, tx); err != nil {
			return err
		}
		if err := write(ctx, tx, "LEGION-502"); err != nil {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "LEGION-503"); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			return write(ctx, tx, "LEGION-504")
		}); err != nil {
			return err
		}
		return read(ctx, tx, "LEGION-502", "LEGION-504")
	}); err != nil {
		t.Fatal(err)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := read(ctx, tx); err != nil {
			return err
		}
		if err := write(ctx, tx, "LEGION-505"); err != nil {
			return err
		}
		return read(ctx, tx, "LEGION-505")
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectedClaimBaselineAndEventRollBackTogether(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	failed := errors.New("roll back the baseline")
	err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := records.SelectedClaimBaselines(ctx, tx, stateProject, []string{"LEGION-507"}); err != nil {
			return err
		}
		if err := records.PutSelectedClaimBaselines(ctx, tx, stateProject, []record.SelectedClaimBaseline{{Issue: "LEGION-507",
			States: map[claim.Role]supervise.ClaimState{claim.RoleImplementer: supervise.StateWorking}}}); err != nil {
			return err
		}
		if err := records.EnqueueStateChange(ctx, tx, stateevent.Change{Project: stateProject, Run: stateRun, Issue: "LEGION-507",
			Changes: []stateevent.FieldChange{{Field: stateevent.FieldClaim, Role: claim.RoleImplementer,
				Old: stateevent.Null, New: []byte(`"working"`)}}}, at(1)); err != nil {
			return err
		}
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	var n int
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from selected_claim_states where issue = 'LEGION-507'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rolled-back baseline rows = %d, %v", n, err)
	}
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = 'state_change'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rolled-back event rows = %d, %v", n, err)
	}
}
