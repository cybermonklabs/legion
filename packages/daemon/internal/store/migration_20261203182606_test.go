package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// releaseSuspendsClaimsVersion is the version of the migration this file tests, so the test migrates
// through everything before it whatever lands beside it. releaseSuspendsClaimsMigration is its file.
const (
	releaseSuspendsClaimsVersion   = 20261203182606
	releaseSuspendsClaimsMigration = "20261203182606_release_suspends_claims.up.sql"
)

// releaseSuspendsClaimsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const releaseSuspendsClaimsRelease = "the release that marks a release's claims by their tokens"

// 20261203182606 marks each release by the tokens of the claims it suspended, not by their roles:
// two claims of one issue can hold one role (record.WorkerClaim), so a set of roles named claims the
// release never suspended. The backfill rewrites each mark in flight, whose suspended set holds
// roles, to the tokens of the issue's claims that hold those roles, and adds pod_releases.claims.
// The way back, the last paragraph of the migration's header (migrations.WayBack), writes each mark
// back as the role its claim records, with the token's suffix as the fallback only for a claim
// that no longer exists. It deduplicates roles in first-stop order, drops pod_releases.claims and
// deletes the version row. The negative control is the store before the migration, whose
// pod_releases hold no claims column.
func TestTheReleaseSuspendsClaimsBackfillsTokensAndTheWayBackWritesTheRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, releaseSuspendsClaimsVersion-1)
	// A mark in flight names the roles its stops suspended, as the release before wrote it.
	if _, err := store.Pool().Exec(ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', 'LEGION-208', 1, 1, 2, 3, 0, 'implementer', $1, now())`,
		[]string{"implementer", "tester"}); err != nil {
		t.Fatalf("seed the release mark: %v", err)
	}
	// The claims of those roles, by their own tokens, which the backfill names the mark by.
	for _, c := range []struct{ token, role string }{
		{"legion-legion-legion-208-implementer", "implementer"},
		{"legion-legion-legion-208-implementer-2", "implementer"},
		{"legion-legion-legion-208-tester", "tester"},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', $2, 1, '', '', 'suspended', 0, 0, 0, 0)`, c.token, c.role); err != nil {
			t.Fatalf("seed the %s claim: %v", c.role, err)
		}
	}
	// A token from another project or issue must not borrow that claim's role at rollback.
	if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-other-legion-208-prober-2', 'other', 'LEGION-208', 'LEGION-208', 'prober', 1, '', '', 'suspended', 0, 0, 0, 0),
		('legion-legion-legion-209-prober-3', 'legion', 'LEGION-209', 'LEGION-209', 'prober', 1, '', '', 'suspended', 0, 0, 0, 0)`); err != nil {
		t.Fatalf("seed unrelated claims: %v", err)
	}
	const releaseColumns = `select column_name::text from information_schema.columns where table_name = 'pod_releases' order by column_name`
	if before := rowsAsText(t, store, releaseColumns); slices.Contains(before, "claims") {
		t.Fatalf("pod_releases before the migration hold the column claims, want none: %v", before)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the release suspends claims: %v", err)
	}
	if migrated := rowsAsText(t, store, releaseColumns); !slices.Contains(migrated, "claims") {
		t.Fatalf("pod_releases after the migration have no column claims: %v", migrated)
	}
	const suspended = `select array_to_string(suspended, ',') from issue_releases`
	if got, want := rowsAsText(t, store, suspended), []string{
		"legion-legion-legion-208-implementer,legion-legion-legion-208-implementer-2,legion-legion-legion-208-tester",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the mark's suspended set after the migration = %v, want the tokens of the claims of its roles", got)
	}

	// The two stored implementer claims collapse to one role. The absent prober-2 claim keeps
	// its historical suffix reading, in first occurrence order despite repeated tokens.
	if _, err := store.Pool().Exec(ctx, `update issue_releases set suspended = $1`,
		[]string{"legion-legion-legion-208-prober-2", "legion-legion-legion-208-implementer-2",
			"legion-legion-legion-208-implementer", "legion-legion-legion-208-prober-2",
			"legion-other-legion-208-prober-2", "legion-legion-legion-209-prober-3"}); err != nil {
		t.Fatalf("name a numbered agent's token in the mark: %v", err)
	}
	block := wayBackOf(t, releaseSuspendsClaimsVersion, releaseSuspendsClaimsRelease)
	lines := strings.Split(block, "\n")
	if lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is %q, want one transaction opened by begin and closed by commit", releaseSuspendsClaimsMigration, block)
	}
	if _, err := store.Pool().Exec(ctx, block); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, store, releaseColumns); slices.Contains(got, "claims") {
		t.Fatalf("pod_releases after the way back still hold the column claims: %v", got)
	}
	if got, want := rowsAsText(t, store, suspended), []string{"prober-2,implementer,prober-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the mark's suspended set after the way back = %v, want stored roles once in first-stop order, retaining an absent claim's suffix", got)
	}
	const version = `select count(*)::text from schema_version where version = 20261203182606`
	if got := rowsAsText(t, store, version); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the migration's version rows after the way back = %v, want none", got)
	}
}
