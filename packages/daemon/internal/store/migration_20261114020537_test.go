package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const claimHandshakeVersion = 20261114020537

func TestTheClaimHandshakeMigrationLeavesEveryClaimWithNoneAndTheHandshakeRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimHandshakeVersion-1)
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 3, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, given_entry, served_entry)
			values ('legion-LEGION-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 3, 'ses_a', '',
				'idle', 0, 0, 0, 0, 3, 1, 1)`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the claim handshake: %v", err)
	}
	upgraded := onlyClaim(t, store)
	if upgraded.GivenEntry != 1 || upgraded.ServedEntry != 1 || upgraded.Handshake != (supervise.EntryHandshake{}) {
		t.Fatalf("the architect claim after the migration was given entry %d, served entry %d and holds the handshake %+v; "+
			"want 1, 1 and none: a claim of the release before this one names no handshake, so both times read as absent",
			upgraded.GivenEntry, upgraded.ServedEntry, upgraded.Handshake)
	}

	want := upgraded
	want.GivenEntry = 2
	want.Handshake = supervise.EntryHandshake{Entry: 2, Generation: 3, QueuedAt: at(3)}
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put the claim queued entry 2: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)

	want.ServedEntry = 2
	want.Handshake.ConfirmedAt = at(4)
	if _, err := store.PutClaim(ctx, want); err != nil {
		t.Fatalf("put the claim whose turn confirmed entry 2: %v", err)
	}
	sameClaim(t, onlyClaim(t, store), want)
	sameClaim(t, onlyClaim(t, reopenStore(t, store)), want)
}
