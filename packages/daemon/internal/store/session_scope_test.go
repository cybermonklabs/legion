package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A session's scope holds the tree of the claim that holds the session (claim_sessions), and a
// session no claim holds gives no tree. Control: a take that does not read the sessions' claims
// holds no tree for the held session, and the first check fails.
func TestASessionsScopeHoldsTheTreeOfTheClaimThatHoldsIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, death_charged, last_turn_start, last_turn_end)
		values ('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, '', '', 'working',
		0, 0, 0, 0, true, '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`,
		`insert into claim_sessions (project, kind, name, claim) values ('legion', 'session', 'ses-1', 'legion-legion-legion-208-architect')`)
	var first error
	tries := 0
	if err := TransactScoped(ctx, st.Pool(), "a wake of ses-1", treelock.ForSessions("ses-1"), func(ctx context.Context, tx pgx.Tx) error {
		if tries++; tries == 1 {
			first = treelock.RequireTrees(ctx, tx, "LEGION-208")
			return first
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if first != nil || tries != 1 {
		t.Fatalf("a wake of the session LEGION-208's architect holds, on its first attempt: %v (%d attempts), want its tree held", first, tries)
	}
	attempts := 0
	err := TransactScoped(ctx, st.Pool(), "a wake of an unknown session", treelock.ForSessions("ses-unknown"), func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		if attempts == 1 {
			if err := treelock.RequireTrees(ctx, tx, "LEGION-208"); !errors.Is(err, treelock.ErrNeedsExclusive) {
				t.Errorf("an unknown session's scope requiring LEGION-208: %v, want ErrNeedsExclusive (no tree held)", err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
