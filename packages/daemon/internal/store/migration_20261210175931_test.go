package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// claimPodSessionRegisteredVersion is the version of the migration this file tests, so the test
// can migrate through everything before it whatever lands beside it.
const (
	claimPodSessionRegisteredVersion   = 20261210175931
	claimPodSessionRegisteredMigration = "20261210175931_claim_pod_session_registered.up.sql"
)

// claimPodSessionRegisteredRelease names the release whose way back the migration's header
// carries, as a failure to read that block names it.
const claimPodSessionRegisteredRelease = "the release that records each claim's taken pod-session registration"

// 20261210175931 adds claims.agent_secrets_registered_incarnation as a nullable text column with
// no default and no backfill, so pre-existing rows hold NULL and fall back to process state and
// ready age until their first taken write under the new daemon. Its way back, the last paragraph
// of the migration's header (migrations.WayBack), drops the column and deletes the migration's
// version row as one transaction, keeping every other column and every claim row; rolling forward
// applies the migration again and restores the nullable column with NULL on existing rows.
func TestTheClaimPodSessionRegisteredWayBackLeavesTheStoreAsBeforeTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimPodSessionRegisteredVersion-1)

	const columns = `select column_name::text from information_schema.columns where table_name = 'claims' order by column_name`
	if before := rowsAsText(t, store, columns); slices.Contains(before, "agent_secrets_registered_incarnation") {
		t.Fatalf("claims before the migration already has agent_secrets_registered_incarnation: %v", before)
	}

	const existingToken = "legion-LEGION-208-implementer"
	const releaseBeforesClaim = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses_i', '', $2, 0, 0, 0, 0)
		on conflict (token) do update set state = excluded.state`
	if _, err := store.Pool().Exec(ctx, releaseBeforesClaim, existingToken, "ready"); err != nil {
		t.Fatalf("insert pre-migration claim: %v", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through %s: %v", claimPodSessionRegisteredMigration, err)
	}
	migrated := rowsAsText(t, store, columns)
	if !slices.Contains(migrated, "agent_secrets_registered_incarnation") {
		t.Fatalf("claims after the migration lacks agent_secrets_registered_incarnation: %v", migrated)
	}

	const shape = `select column_name::text || ' ' || data_type::text || ' ' || is_nullable::text || ' ' || coalesce(column_default::text, 'no default')
		from information_schema.columns where table_name = 'claims' and column_name = 'agent_secrets_registered_incarnation'`
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"agent_secrets_registered_incarnation text YES no default"}) {
		t.Fatalf("the registered incarnation column is %v, want nullable text with no default", got)
	}

	const markerQuery = `select token || '=' || coalesce(agent_secrets_registered_incarnation, '<null>') from claims order by token`
	if got := rowsAsText(t, store, markerQuery); !reflect.DeepEqual(got, []string{existingToken + "=<null>"}) {
		t.Fatalf("pre-migration claim after migration = %v, want NULL", got)
	}
	if read := onlyClaim(t, store); read.PodSessionRegistered != "" {
		t.Fatalf("pre-migration claim read back PodSessionRegistered=%q, want empty", read.PodSessionRegistered)
	}

	const writtenToken = "legion-LEGION-209-implementer"
	written := tmuxClaim(writtenToken)
	written.PodSessionRegistered = "pod-uid-9/1"
	if _, err := store.PutClaim(ctx, written); err != nil {
		t.Fatalf("put claim with registration marker: %v", err)
	}
	if got := rowsAsText(t, store, markerQuery); !reflect.DeepEqual(got, []string{
		existingToken + "=<null>",
		writtenToken + "=pod-uid-9/1",
	}) {
		t.Fatalf("claims after PutClaim = %v, want recorded marker beside pre-migration NULL", got)
	}
	// An older release updating a claim neither reads nor writes the new column, so it leaves
	// a recorded marker standing.
	if _, err := store.Pool().Exec(ctx, releaseBeforesClaim, writtenToken, "idle"); err != nil {
		t.Fatalf("older release updates claim: %v", err)
	}
	if got := rowsAsText(t, store, markerQuery); !reflect.DeepEqual(got, []string{
		existingToken + "=<null>",
		writtenToken + "=pod-uid-9/1",
	}) {
		t.Fatalf("claims after older release update = %v, want recorded marker preserved", got)
	}

	block := wayBackOf(t, claimPodSessionRegisteredVersion, claimPodSessionRegisteredRelease)
	lines := strings.Split(block, "\n")
	if lines[0] != "begin;" {
		t.Fatalf("the way back of %s opens with %q, want %q: its statements must run as one transaction",
			claimPodSessionRegisteredMigration, lines[0], "begin;")
	}
	if last := lines[len(lines)-1]; len(lines) < 2 || last != "commit;" {
		t.Fatalf("the way back of %s closes with %q, want %q: its statements must run as one transaction",
			claimPodSessionRegisteredMigration, last, "commit;")
	}
	if _, err := store.Pool().Exec(ctx, block); err != nil {
		t.Fatalf("run the way back: %v", err)
	}

	wantColumns := slices.DeleteFunc(slices.Clone(migrated), func(column string) bool {
		return column == "agent_secrets_registered_incarnation"
	})
	if got := rowsAsText(t, store, columns); !reflect.DeepEqual(got, wantColumns) {
		t.Fatalf("claims columns after the way back = %v, want %v", got, wantColumns)
	}
	const versionQuery = `select count(*)::text from schema_version where version = 20261210175931`
	if got := rowsAsText(t, store, versionQuery); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("version rows after the way back = %v, want none", got)
	}
	const tokensQuery = `select token from claims order by token`
	if got := rowsAsText(t, store, tokensQuery); !reflect.DeepEqual(got, []string{existingToken, writtenToken}) {
		t.Fatalf("claims after the way back = %v, want both claims kept", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, shape); !reflect.DeepEqual(got, []string{"agent_secrets_registered_incarnation text YES no default"}) {
		t.Fatalf("the registered incarnation column after roll-forward is %v, want nullable text with no default", got)
	}
	if got := rowsAsText(t, store, markerQuery); !reflect.DeepEqual(got, []string{
		existingToken + "=<null>",
		writtenToken + "=<null>",
	}) {
		t.Fatalf("claims after roll-forward = %v, want restored NULL markers on existing rows", got)
	}
}
