package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// TestTheCauseOfAClaimsLastEndIsReadBackAfterARestart writes the causes of a claim's ends through one store and reads
// each back through a second store opened on the same database, as a restarted daemon reads it.
func TestTheCauseOfAClaimsLastEndIsReadBackAfterARestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_test")
	open := func() *Store {
		t.Helper()
		st, err := Open(ctx, dsn)
		if err != nil {
			t.Fatalf("open the cloned database: %v", err)
		}
		st.Pool().UseProject(testProject)
		t.Cleanup(st.Close)
		return st
	}
	writer := open()
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := writer.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the running claim: %v", err)
	}
	var unset bool
	if err := writer.pool.QueryRow(ctx, `select end_cause is null from claims where token = $1`, string(c.Token)).Scan(&unset); err != nil || !unset {
		t.Fatalf("the row of a claim no end has written holds a null end cause = %t, %v; want true", unset, err)
	}

	readBack := func(when string, want supervise.EndCause) {
		t.Helper()
		restarted := open()
		read, found, err := restarted.ReadClaim(ctx, c.Token)
		if err != nil || !found {
			t.Fatalf("read the claim %s = %t, %v", when, found, err)
		}
		live, err := restarted.LiveClaims(ctx, "legion")
		if err != nil || len(live) != 1 {
			t.Fatalf("read the live claims %s = %+v, %v; want the one claim", when, live, err)
		}
		for _, got := range []struct {
			read string
			c    supervise.Claim
		}{{"ReadClaim", read}, {"LiveClaims", live[0]}} {
			if cause := got.c.EndCause; cause.Kind != want.Kind || cause.Request != want.Request || cause.By != want.By ||
				cause.Reason != want.Reason || cause.Generation != want.Generation || !cause.At.Equal(want.At) {
				t.Errorf("%s %s reads the end cause %+v, want %+v", got.read, when, cause, want)
			}
		}
	}

	stopped := supervise.EndCause{Kind: supervise.EndRequested, Request: "stop", By: "operator",
		Reason: "the operator stopped it", Generation: c.Generation, At: at(10)}
	c.State, c.Locator, c.EndCause = supervise.StateQueued, nil, stopped
	if _, err := writer.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the stopped claim: %v", err)
	}
	readBack("after a requested end", stopped)

	exited := supervise.EndCause{Kind: supervise.EndVoluntaryExit, Reason: "phase complete", Generation: c.Generation + 1, At: at(20)}
	c.Generation, c.EndCause = c.Generation+1, exited
	if _, err := writer.PutClaim(ctx, c); err != nil {
		t.Fatalf("put the exited claim: %v", err)
	}
	readBack("after a later voluntary exit", exited)
}
