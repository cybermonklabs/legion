package store

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The merger's mark of the owner's sign-off is written apart from the claim (MarkClaimSignOff), so
// a machine's write of the claim it holds in memory undoes no mark, and the boot reads it with the
// claim (dispatch://INFRA-8036 R1). It stands until the merger's session is next ready or takes a
// turn, which is what ends it for a later start of the merger in merging (R2); an earlier mark never
// replaces a later one; a retry of the start row at the row's own time after the merger's ready
// answers no mark, which moves no wake; a retired claim takes no mark and loses the one it holds as
// it retires; and a token of no claim takes none.
func TestASignOffMarkOutlivesMachineWritesAndStandsUntilTheMergersReadyOrTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-merger")
	c.Role = claim.RoleMerger
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	mark := func(what string, at, stands time.Time) {
		t.Helper()
		got, err := MarkClaimSignOff(ctx, st.Pool(), c.Token, at)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(stands) {
			t.Fatalf("%s: a mark at %s answers %s, want the standing mark %s", what, at, got, stands)
		}
	}
	put := func() {
		t.Helper()
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	read := func(what string, want time.Time, standing bool) {
		t.Helper()
		claims, err := st.Claims(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := claims[0]; !got.SignOffMarkAt.Equal(want) || got.SignOffMarked() != standing {
			t.Fatalf("%s: the claim reads mark %s, standing %t; want %s, %t", what, got.SignOffMarkAt, got.SignOffMarked(), want, standing)
		}
	}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	mark("the sign-off's start", at, at)
	mark("an earlier mark", at.Add(-time.Minute), at)
	put()
	read("a machine's write after the mark", at, true)

	c.LastReady = at.Add(time.Minute)
	put()
	read("the merger's ready after the mark", at, false)
	mark("a retry of the start row after the ready", at, time.Time{})
	read("the retry after the ready", at, false)

	next := at.Add(time.Hour)
	mark("the next sign-off's start", next, next)
	read("the next sign-off's mark", next, true)
	c.LastTurnStart = next.Add(time.Second)
	put()
	read("a turn of the live session after the mark", next, false)
	mark("a retry of the next start row after the turn", next, time.Time{})

	c.State = supervise.StateRetired
	put()
	read("the retirement", time.Time{}, false)
	mark("a mark of the retired claim", next.Add(time.Hour), time.Time{})
	read("the retired claim after a mark", time.Time{}, false)

	if got, err := MarkClaimSignOff(ctx, st.Pool(), "legion-LEGION-404-merger", at); err != nil || !got.IsZero() {
		t.Fatalf("a mark of a token of no claim answers %s, %v; want no mark and no error", got, err)
	}
}
