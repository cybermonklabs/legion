package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The first boot after the upgrade reads the over claims that owe its relaunch before the daemon
// has built claims_relaunch_owed, which it builds only once it serves (BuildClaimIndexes): the
// boot's read (OverClaimsOwingRelaunch) answers the same claims with the index absent as with it,
// and the build then leaves the index valid, of its planned definition. The claims are the
// implementer of a done issue, queued and owing the boot's relaunch, and, as the control, the
// tester of the same issue, queued and over but owing none, which the read never answers.
func TestTheBootsReadOfOverClaimsOwingRelaunchAnswersBeforeAndAfterItsIndexIsBuilt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := claimIndexClone(t)
	execAll(t, st, "drop index claims_relaunch_owed",
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-209', 'LEGION-208', 'LEGION', 'a child', 'retro', 1, 'in_progress', 'z', 1)`)
	owed := tmuxClaim("legion-legion-legion-209-implementer")
	owed.State, owed.Locator, owed.RelaunchOwedAt = supervise.StateQueued, nil, time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	control := tmuxClaim("legion-legion-legion-209-tester")
	control.Role, control.State, control.Locator = claim.RoleTester, supervise.StateQueued, nil
	for _, c := range []supervise.Claim{owed, control} {
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("write %s: %v", c.Token, err)
		}
	}
	execAll(t, st, `update issues set status = 'done', phase = 'done' where key = 'LEGION-209'`)
	for _, c := range []supervise.Claim{owed, control} {
		stored, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || !supervise.ClaimOver(&stored) || stored.OwedBootRelaunch() != (c.Token == owed.Token) {
			t.Fatalf("UNKNOWN: %s reads %s, over %t, relaunch owed at %v (found %t, %v); want both over and only the implementer owing the relaunch",
				c.Token, stored.State, stored.Over, stored.RelaunchOwedAt, found, err)
		}
	}

	index := func() (found, valid bool, definition string) {
		t.Helper()
		err := st.pool.QueryRow(ctx, `select i.indisvalid and i.indisready and i.indislive, pg_get_indexdef(c.oid)
			from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = to_regclass('claims') and c.relname = 'claims_relaunch_owed'`).Scan(&valid, &definition)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, ""
		}
		if err != nil {
			t.Fatalf("read claims_relaunch_owed: %v", err)
		}
		return true, valid, definition
	}
	read := func(when string) {
		t.Helper()
		claims, err := st.OverClaimsOwingRelaunch(ctx, "legion")
		if err != nil {
			t.Fatalf("the boot's read of the over claims owing its relaunch %s: %v", when, err)
		}
		var tokens []claim.Token
		for _, c := range claims {
			tokens = append(tokens, c.Token)
		}
		if !slices.Equal(tokens, []claim.Token{owed.Token}) {
			t.Errorf("the boot's read of the over claims owing its relaunch %s answers %v, want %s alone", when, tokens, owed.Token)
		}
	}

	if found, _, _ := index(); found {
		t.Fatal("UNKNOWN: claims_relaunch_owed stands after its drop, so the read cannot be shown without it")
	}
	read("with claims_relaunch_owed absent")
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatalf("BuildClaimIndexes: %v", err)
	}
	if found, valid, definition := index(); !found || !valid || definition != plannedClaimIndexes["claims_relaunch_owed"] {
		t.Fatalf("after the build claims_relaunch_owed reads found %t, valid %t, %q; want it valid, as %s",
			found, valid, definition, plannedClaimIndexes["claims_relaunch_owed"])
	}
	read("once claims_relaunch_owed is built")
}
