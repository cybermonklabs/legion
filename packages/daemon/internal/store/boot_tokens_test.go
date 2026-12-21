package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func keptBootTokens(t *testing.T, s *Store, c supervise.Claim) int {
	t.Helper()
	var count int
	if err := s.Pool().QueryRow(t.Context(), `select count(*) from claim_boot_tokens where claim_token = $1`, string(c.Token)).Scan(&count); err != nil {
		t.Fatalf("count the kept tokens: %v", err)
	}
	return count
}

func TestALaunchKeepsTheBootTokenOfTheLaunchItReplacesAcrossARestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("claim-worker")
	c.Generation, c.BootTokenHash = 1, nil
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the claim before its first token: %v", err)
	}
	c.BootTokenHash = supervise.HashBootToken("generation 1")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the first launch: %v", err)
	}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the same launch again: %v", err)
	}
	if kept := keptBootTokens(t, st, c); kept != 0 {
		t.Fatalf("kept %d hashes without replacing a token, want none", kept)
	}
	for generation := uint64(2); generation <= 11; generation++ {
		c.Generation = generation
		c.BootTokenHash = supervise.HashBootToken(fmt.Sprintf("generation %d", generation))
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("put launch %d: %v", generation, err)
		}
		if generation == 2 {
			read, launched, found, err := reopenStore(t, st).ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken("generation 1"))
			if err != nil || !found || launched != 1 {
				t.Fatalf("first launch after a restart: generation %d, found %t, %v; want generation 1", launched, found, err)
			}
			sameClaim(t, read, c)
		}
	}
	if kept := keptBootTokens(t, st, c); kept != 10 {
		t.Fatalf("kept %d hashes after ten replacements, want 10", kept)
	}
	second := reopenStore(t, st)
	read, launched, found, err := second.ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken("generation 1"))
	if err != nil || !found || launched != 1 {
		t.Fatalf("first launch after ten replacements and a restart: generation %d, found %t, %v; want generation 1", launched, found, err)
	}
	sameClaim(t, read, c)
	for _, hash := range [][]byte{c.BootTokenHash, supervise.HashBootToken("a token no launch minted")} {
		if _, _, found, err := second.ClaimByPriorBootTokenHash(ctx, hash); err != nil || found {
			t.Fatalf("a hash no previous launch holds resolved: found %t, %v", found, err)
		}
	}
}

func TestALaunchWrittenByNoCodeOfThisReleaseStillKeepsTheTokenItReplaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("claim-worker")
	c.Generation, c.BootTokenHash = 4, supervise.HashBootToken("generation 4")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the first launch: %v", err)
	}
	for generation := 5; generation <= 6; generation++ {
		if _, err := st.Pool().Exec(ctx, `update claims set generation = $2, boot_token_hash = $3, state = 'launching', updated_at = now() where token = $1`,
			string(c.Token), generation, supervise.HashBootToken(fmt.Sprintf("generation %d", generation))); err != nil {
			t.Fatalf("write launch %d as an earlier release would: %v", generation, err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `update claims set boot_token_hash = boot_token_hash, state = 'ready' where token = $1`, string(c.Token)); err != nil {
		t.Fatalf("write the same hash again: %v", err)
	}
	if kept := keptBootTokens(t, st, c); kept != 2 {
		t.Fatalf("kept %d hashes after two replacements, want 2", kept)
	}
	second := reopenStore(t, st)
	for _, generation := range []uint64{4, 5} {
		read, launched, found, err := second.ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken(fmt.Sprintf("generation %d", generation)))
		if err != nil || !found || read.Token != c.Token || launched != generation || read.Generation != 6 {
			t.Fatalf("generation %d's token: claim %s at %d, archived generation %d, found %t, %v; want %s at 6, archived generation %d",
				generation, read.Token, read.Generation, launched, found, err, c.Token, generation)
		}
	}
	if _, _, found, err := second.ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken("generation 6")); err != nil || found {
		t.Fatalf("the current launch's token resolved as a previous one: found %t, %v", found, err)
	}
}

func TestTheBootTokensMigrationKeepsOnlyTheHashesReplacedAfterIt(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	previous := 0
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, "_claim_boot_tokens.up.sql") {
			break
		}
		previous = migration.Version
	}
	if previous == 0 || previous == all[len(all)-1].Version {
		t.Fatal("no boot tokens migration with an earlier embedded migration")
	}
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, previous)
	// The two launches before the migration are written by SQL, in columns the claims table has
	// held since 0002_claims, not by this release's PutClaim: PutClaim writes every claims column
	// this release has, among them columns that migrations after this one add.
	c := tmuxClaim("claim-worker")
	for generation := uint64(1); generation <= 2; generation++ {
		c.Generation, c.BootTokenHash = generation, supervise.HashBootToken(fmt.Sprintf("generation %d", generation))
		if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, 0, 0, 0, $10)
			on conflict (token) do update set generation = excluded.generation, boot_token_hash = excluded.boot_token_hash`,
			string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), c.Session, c.SessionFile,
			string(c.State), c.BootTokenHash); err != nil {
			t.Fatalf("write launch %d before the migration: %v", generation, err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("apply the boot tokens migration: %v", err)
	}
	if kept := keptBootTokens(t, st, c); kept != 0 {
		t.Fatalf("migration invented %d previous hashes, want none", kept)
	}
	c.Generation, c.BootTokenHash = 3, supervise.HashBootToken("generation 3")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the launch after the migration: %v", err)
	}
	read, generation, found, err := st.ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken("generation 2"))
	if err != nil || !found || read.Token != c.Token || read.Generation != 3 || generation != 2 {
		t.Fatalf("launch replaced after migration: claim %s at %d, archived generation %d, found %t, %v; want %s at 3, archived generation 2",
			read.Token, read.Generation, generation, found, err, c.Token)
	}
	if _, _, found, err := st.ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken("generation 1")); err != nil || found {
		t.Fatalf("a hash replaced before migration resolved: found %t, %v", found, err)
	}
}

func TestAClaimsDeletionTakesItsKeptBootTokens(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("claim-worker")
	for generation := uint64(1); generation <= 3; generation++ {
		c.Generation, c.BootTokenHash = generation, supervise.HashBootToken(fmt.Sprintf("generation %d", generation))
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("put launch %d: %v", generation, err)
		}
	}
	if kept := keptBootTokens(t, st, c); kept != 2 {
		t.Fatalf("kept %d hashes before deletion, want 2", kept)
	}
	if _, err := st.Pool().Exec(ctx, `delete from claims where token = $1`, string(c.Token)); err != nil {
		t.Fatalf("delete the claim: %v", err)
	}
	for _, token := range []string{"generation 1", "generation 2"} {
		if _, _, found, err := st.ClaimByPriorBootTokenHash(ctx, supervise.HashBootToken(token)); err != nil || found {
			t.Fatalf("deleted claim's token resolved: found %t, %v", found, err)
		}
	}
	if kept := keptBootTokens(t, st, c); kept != 0 {
		t.Fatalf("kept %d hashes of the deleted claim, want none", kept)
	}
}
