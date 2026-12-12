package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type visibilityBackend struct {
	pid                int32
	application, state string
	xmin               string
}

func olderVisibilityBackends(ctx context.Context, st *Store, xid string) ([]visibilityBackend, error) {
	rows, err := st.pool.Query(ctx, `select pid, coalesce(application_name, ''), coalesce(state, ''), backend_xmin::text
		from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and backend_xmin is not null
			and age(backend_xmin) >= age($1::text::xid)
		order by pid`, xid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blockers []visibilityBackend
	for rows.Next() {
		var b visibilityBackend
		if err := rows.Scan(&b.pid, &b.application, &b.state, &b.xmin); err != nil {
			return nil, err
		}
		blockers = append(blockers, b)
	}
	return blockers, rows.Err()
}

func waitForVisibilityHorizon(ctx context.Context, st *Store, xid string, seen chan<- []visibilityBackend) ([]visibilityBackend, error) {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	var last []visibilityBackend
	for {
		blockers, err := olderVisibilityBackends(ctx, st, xid)
		if err != nil {
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			return nil, err
		}
		if len(blockers) == 0 {
			return nil, nil
		}
		last = blockers
		if seen != nil {
			select {
			case seen <- blockers:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-tick.C:
		}
	}
}

func hasVisibilityBackend(blockers []visibilityBackend, pid int32) bool {
	for _, b := range blockers {
		if b.pid == pid {
			return true
		}
	}
	return false
}

func TestMeasuredVisibilityDetectsAnUpdatedPage(t *testing.T) {
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the visibility control runs with the measurement")
	}
	ctx := context.Background()
	st := migratedStore(t)
	tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var snapshot string
	var pid int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), pg_current_snapshot()::text`).Scan(&pid, &snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuumMeasuredClaims(ctx, st); err == nil || !strings.Contains(err.Error(), "0 occupied pages") {
		t.Fatalf("empty claims fixture returned %v, want an empty-fixture refusal", err)
	}
	c := supervise.Claim{Token: "legion-legion-legion-210-tester", Project: "legion", Tree: "LEGION-210", Issue: "LEGION-210", Role: claim.RoleTester, State: supervise.StateIdle}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var xid string
	if err := st.pool.QueryRow(ctx, `select xmin::text from claims where token = $1`, c.Token).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuumMeasuredClaims(ctx, st); err == nil || !strings.Contains(err.Error(), "1 not all-visible") {
		t.Fatalf("vacuum under the old snapshot %s returned %v, want a visibility refusal", snapshot, err)
	}
	occupied, hidden, err := measuredClaimsVisibility(ctx, st)
	if err != nil || occupied != 1 || hidden != 1 {
		t.Fatalf("under the old snapshot: occupied=%d hidden=%d err=%v, want one hidden block", occupied, hidden, err)
	}
	bounded, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	blockers, waitErr := waitForVisibilityHorizon(bounded, st, xid, nil)
	cancel()
	if !errors.Is(waitErr, context.DeadlineExceeded) || !hasVisibilityBackend(blockers, pid) {
		t.Fatalf("held snapshot wait returned blockers=%+v err=%v, want deadline naming pid %d", blockers, waitErr, pid)
	}
	type waitResult struct {
		blockers []visibilityBackend
		err      error
	}
	seen := make(chan []visibilityBackend, 1)
	done := make(chan waitResult, 1)
	horizon, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	go func() {
		blockers, err := waitForVisibilityHorizon(horizon, st, xid, seen)
		done <- waitResult{blockers, err}
	}()
	select {
	case blockers := <-seen:
		if !hasVisibilityBackend(blockers, pid) {
			t.Fatalf("horizon wait saw %+v, want pid %d", blockers, pid)
		}
	case result := <-done:
		t.Fatalf("horizon wait returned before releasing pid %d: %+v", pid, result)
	case <-horizon.Done():
		t.Fatalf("horizon wait did not observe pid %d: %v", pid, horizon.Err())
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if errors.Is(result.err, context.DeadlineExceeded) && len(result.blockers) > 0 {
		t.Skipf("not run: visibility horizon blockers last observed: %+v", result.blockers)
	}
	if result.err != nil {
		t.Fatal(result.err)
	}
	requireVacuumMeasuredClaims(t, st)
	if _, err := st.pool.Exec(ctx, `update claims set failure = 'changed' where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	occupied, hidden, err = measuredClaimsVisibility(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if occupied == 0 || hidden == 0 {
		t.Fatalf("after updating a claim, visibility saw %d occupied and %d non-visible pages", occupied, hidden)
	}
	requireVacuumMeasuredClaims(t, st)
}
