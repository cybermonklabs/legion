package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// claimStartWorkVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it. claimStartWorkMigration is its file.
const (
	claimStartWorkVersion   = 20261130114611
	claimStartWorkMigration = "20261130114611_claim_start_work.up.sql"
)

// claimStartWorkRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const claimStartWorkRelease = "the release that keeps the work of a claim's start with the claim"

// 20261130114611 adds claims.start_phase and claims.start_generation at their defaults, the empty
// phase and 0. Its way back, the last paragraph of the migration's header (migrations.WayBack),
// drops both columns and deletes the migration's version row, so the store is as it stood before
// the migration, every other column and every claim kept; the roll-forward's Migrate applies the
// file again and adds both columns again at their defaults. The block is one transaction, opened by
// begin and closed by commit, and a block of another shape stops the test by name. The negative
// control is the store before the migration, whose claims hold neither column.
func TestTheClaimStartWorksWayBackLeavesTheStoreAsBeforeTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimStartWorkVersion-1)
	const columns = `select column_name::text from information_schema.columns where table_name = 'claims' order by column_name`
	if before := rowsAsText(t, store, columns); slices.Contains(before, "start_phase") || slices.Contains(before, "start_generation") {
		t.Fatalf("the claims before the migration have a start column, want neither: %v", before)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the start's work: %v", err)
	}
	migrated := rowsAsText(t, store, columns)
	if !slices.Contains(migrated, "start_phase") || !slices.Contains(migrated, "start_generation") {
		t.Fatalf("the claims after the migration lack a start column: %v", migrated)
	}

	const token = "legion-LEGION-209-implementer"
	launching := tmuxClaim(token)
	launching.State, launching.Generation, launching.Locator = supervise.StateLaunching, 2, nil
	launching.Start = supervise.StartWork{Phase: phase.Implementing, Generation: 2}
	if err := store.PutClaim(ctx, launching); err != nil {
		t.Fatalf("put the launching claim: %v", err)
	}
	const start = `select start_phase || ' ' || start_generation::text from claims order by token`
	if got := rowsAsText(t, store, start); !reflect.DeepEqual(got, []string{"implementing 2"}) {
		t.Fatalf("the claim's start after PutClaim = %v, want implementing 2, the start the way back then drops", got)
	}

	block := wayBackOf(t, claimStartWorkVersion, claimStartWorkRelease)
	lines := strings.Split(block, "\n")
	if lines[0] != "begin;" {
		t.Fatalf("the way back of %s opens with %q, want %q: its statements must run as one transaction",
			claimStartWorkMigration, lines[0], "begin;")
	}
	if last := lines[len(lines)-1]; len(lines) < 2 || last != "commit;" {
		t.Fatalf("the way back of %s closes with %q, want %q: its statements must run as one transaction",
			claimStartWorkMigration, last, "commit;")
	}
	if _, err := store.Pool().Exec(ctx, block); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	want := slices.DeleteFunc(slices.Clone(migrated), func(column string) bool {
		return column == "start_phase" || column == "start_generation"
	})
	if got := rowsAsText(t, store, columns); !reflect.DeepEqual(got, want) {
		t.Fatalf("the claims' columns after the way back = %v, want %v: the migration's columns gone and every other kept", got, want)
	}
	const version = `select count(*)::text from schema_version where version = 20261130114611`
	if got := rowsAsText(t, store, version); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the migration's version rows after the way back = %v, want none", got)
	}
	const claims = `select token from claims order by token`
	if got := rowsAsText(t, store, claims); !reflect.DeepEqual(got, []string{token}) {
		t.Fatalf("the claims after the way back = %v, want the claim the migration's columns held a start of", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, start); !reflect.DeepEqual(got, []string{" 0"}) {
		t.Fatalf("the claim's start after the roll-forward = %v, want the columns again, at their defaults", got)
	}
}
