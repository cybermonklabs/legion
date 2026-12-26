package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimUpdateSandboxVersion = 20261225112630

func TestUpdateSandboxWayBackKeepsTheClaimAndDiscardsTheName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	want := tmuxClaim("legion-LEGION-209-sandboxrollback")
	want.UpdateRound = supervise.PodRound("9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22")
	want.UpdateReasons = "image"
	want.UpdateSandbox = "legion-209-task-sandbox"
	if _, err := st.PutClaim(ctx, want); err != nil {
		t.Fatalf("write the claim before rollback: %v", err)
	}
	if got := onlyClaim(t, st).UpdateSandbox; got != want.UpdateSandbox {
		t.Fatalf("Sandbox before rollback = %q, want %q", got, want.UpdateSandbox)
	}

	execAll(t, st, wayBackOf(t, claimUpdateSandboxVersion, "the release that records the update round's Sandbox"))
	var round, reasons string
	if err := st.pool.QueryRow(ctx, `select update_round, update_reasons from claims where token = $1`,
		string(want.Token)).Scan(&round, &reasons); err != nil {
		t.Fatalf("read the claim's round columns as the previous release: %v", err)
	}
	if round != want.UpdateRound || reasons != want.UpdateReasons {
		t.Fatalf("previous release reads round %q with reasons %q, want %q with %q", round, reasons, want.UpdateRound, want.UpdateReasons)
	}
	if _, err := st.pool.Exec(ctx, `update claims set update_round = '', update_reasons = '' where token = $1`,
		string(want.Token)); err != nil {
		t.Fatalf("clear the round as the previous release: %v", err)
	}

	want.UpdateReasons = "configuration"
	if _, err := st.pool.Exec(ctx, `update claims set update_round = $2, update_reasons = $3 where token = $1`,
		string(want.Token), want.UpdateRound, want.UpdateReasons); err != nil {
		t.Fatalf("write a round on the same pod as the previous release: %v", err)
	}
	if count, err := st.Migrate(ctx); err != nil || count != 1 {
		t.Fatalf("roll forward applied %d migrations, want 1: %v", count, err)
	}
	want.UpdateSandbox = ""
	sameClaim(t, onlyClaim(t, st), want)
}
