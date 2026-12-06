package store

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The merger's mark of the owner's sign-off is written apart from the claim (MarkClaimSignOff), so
// a machine's write of the claim it holds in memory undoes no mark, and the boot reads it with the
// claim. It is tied to the start row that wrote it: it stands while that row is the claim's last
// start row and the merger's session has been neither ready nor in a turn since the row was made.
// A later start row ends it, and so do a ready and a turn; of two marks the newer row's is kept,
// and of one row's two the later; a retry of the row once its mark has ended answers no mark. A
// retired claim takes the mark of the start that brings it back and keeps it through that start's
// admission, which writes the claim still retired, and through the launch's write; the move into
// retired clears both columns; and a token of no claim takes none.
func TestASignOffMarkStandsForItsStartRowUntilTheMergersReadyOrTurnOrALaterStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-merger")
	c.Role = claim.RoleMerger
	c.LastStartRow = 41
	put := func() {
		t.Helper()
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	mark := func(what string, row int64, at time.Time, standsRow int64, standsAt time.Time) {
		t.Helper()
		gotRow, gotAt, err := MarkClaimSignOff(ctx, st.Pool(), c.Token, row, at)
		if err != nil {
			t.Fatal(err)
		}
		if gotRow != standsRow || !gotAt.Equal(standsAt) {
			t.Fatalf("%s: a mark of row %d at %s answers row %d at %s, want the standing mark of row %d at %s",
				what, row, at, gotRow, gotAt, standsRow, standsAt)
		}
	}
	read := func(what string, wantRow int64, wantAt time.Time, standing bool) {
		t.Helper()
		claims, err := st.Claims(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := claims[0]; got.SignOffMarkRow != wantRow || !got.SignOffMarkAt.Equal(wantAt) || got.SignOffMarked() != standing {
			t.Fatalf("%s: the claim reads the mark of row %d at %s, standing %t; want row %d at %s, %t",
				what, got.SignOffMarkRow, got.SignOffMarkAt, got.SignOffMarked(), wantRow, wantAt, standing)
		}
	}
	put()
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	mark("the sign-off's start", 41, at, 41, at)
	mark("an older row's retry", 40, at.Add(time.Minute), 41, at)
	mark("an earlier time of the same row", 41, at.Add(-time.Minute), 41, at)
	put()
	read("a machine's write after the mark", 41, at, true)

	c.LastStartRow = 42
	put()
	read("a later start row", 41, at, false)
	mark("a retry of the marked row after a later start row", 41, at, 0, time.Time{})

	next := at.Add(time.Hour)
	c.LastStartRow = 43
	put()
	mark("the next sign-off's start", 43, next, 43, next)
	c.LastReady = next.Add(time.Minute)
	put()
	read("the merger's ready after the mark", 43, next, false)
	mark("a retry of the row after the ready", 43, next, 0, time.Time{})

	third := next.Add(time.Hour)
	c.LastStartRow = 44
	put()
	mark("a sign-off's start over a live session", 44, third, 44, third)
	c.LastTurnStart = third.Add(time.Second)
	put()
	read("a turn of the live session after the mark", 44, third, false)

	c.State = supervise.StateRetired
	put()
	read("the retirement", 0, time.Time{}, false)
	var cleared bool
	if err := st.Pool().QueryRow(ctx, `select sign_off_mark_row is null and sign_off_mark_at is null from claims where token = $1`,
		string(c.Token)).Scan(&cleared); err != nil {
		t.Fatal(err)
	}
	if !cleared {
		t.Fatal("the retirement left a column of the sign-off mark set")
	}

	// The start that brings the retired claim back runs against it (its write of the start row)
	// and marks it, and its admission writes the claim still retired before its launch.
	fourth := third.Add(time.Hour)
	c.LastStartRow = 45
	put()
	mark("the sign-off's start of the retired claim", 45, fourth, 45, fourth)
	put()
	read("the admission of the retired claim", 45, fourth, true)
	c.State = supervise.StateLaunching
	put()
	read("the launch that brings the claim back", 45, fourth, true)

	if row, got, err := MarkClaimSignOff(ctx, st.Pool(), "legion-LEGION-404-merger", 45, at); err != nil || row != 0 || !got.IsZero() {
		t.Fatalf("a mark of a token of no claim answers row %d at %s, %v; want no mark and no error", row, got, err)
	}
}
