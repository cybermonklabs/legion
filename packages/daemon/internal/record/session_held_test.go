package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestSessionHeldReadsTheHoldsOfItsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	holder := claim.Token("legion-legion-LEGION-208-implementer")
	other := claim.Token("legion-legion-LEGION-208-tester")
	const session, file = "ses_holder", "/sessions/ses_holder.jsonl"
	if _, err := st.HoldSessions(ctx, "legion", holder, supervise.RecordedHolds(session, file)); err != nil {
		t.Fatalf("hold %s for %s: %v", session, holder, err)
	}
	for _, tc := range []struct {
		name          string
		project       string
		token         claim.Token
		session, file string
		want          bool
	}{
		{"the claim holding every name", "legion", holder, session, file, true},
		{"another claim recording the same session", "legion", other, session, file, false},
		{"the holder in another project", "acme", holder, session, file, false},
		{"the holder recording a file it does not hold", "legion", holder, session, "/sessions/ses_other.jsonl", false},
		{"a claim recording no session", "legion", holder, "", "", false},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			held, err := SessionHeld(ctx, tx, tc.project, tc.token, tc.session, tc.file)
			if err != nil || held != tc.want {
				t.Errorf("%s: SessionHeld = %t, %v; want %t", tc.name, held, err, tc.want)
			}
		})
	}
}

func TestAFailedSessionHeldReadLeavesTheFactUsable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	holder := claim.Token("legion-legion-LEGION-208-implementer")
	if _, err := st.HoldSessions(ctx, "legion", holder, supervise.RecordedHolds("ses_holder", "")); err != nil {
		t.Fatalf("hold ses_holder for %s: %v", holder, err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `alter table claim_sessions rename to claim_sessions_away`); err != nil {
			t.Fatalf("rename claim_sessions: %v", err)
		}
	})
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := SessionHeld(ctx, tx, "legion", holder, "ses_holder", "")
		if err == nil || held {
			t.Errorf("SessionHeld with no claim_sessions table = %t, %v; want false and the read's error", held, err)
		}
		var one int
		if err := tx.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
			t.Fatalf("the fact's next statement after the failed read: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("the fact did not commit after a failed read of a step's agent: %v", err)
	}
}
