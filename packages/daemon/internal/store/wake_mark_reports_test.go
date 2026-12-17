package store

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A message reported while the claim's turn start was on its way to the store keeps its mark once
// that turn start lands (PutClaim). The claim's machine dates a turn start before its write lands,
// or owes that write and makes it again later. A message reported in between, after the turn
// began, meets the mark the turn has worked past, which the store still sees standing, and the
// report keeps that mark and answers it. The store keeps the report's time all the same
// (claims.message_reports_at), and the write of the turn start makes the earliest kept time later
// than it the mark. Here the claim holds a standing mark, two messages are reported while the
// turn start is on its way, one before the turn began and one after, and the turn start lands:
// the mark is the one after, standing, and the next turn start, past it, leaves it standing no
// more.
//
// The negative control is a write of the turn start that leaves the mark as it stands: the claim
// holds the mark the turn worked past, which does not stand, and the message after the turn's
// start has none.
func TestAMessageReportedWhileItsTurnStartIsOnItsWayIsMarkedOnceItLands(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	origin := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	c.LastTurnStart = origin
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	standing := origin.Add(time.Minute)
	read := func(what string) supervise.Claim {
		t.Helper()
		stored, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found {
			t.Fatalf("%s: read claim %s = %t, %v", what, c.Token, found, err)
		}
		return stored
	}
	for _, report := range []struct {
		at   time.Time
		what string
	}{
		{standing, "the standing mark"},
		{origin.Add(2 * time.Minute), "a message the turn reads"},
		{origin.Add(4 * time.Minute), "a message after the turn began"},
	} {
		if got, err := MarkClaimMessage(ctx, st.Pool(), c.Token, report.at); err != nil || !got.Equal(standing) {
			t.Fatalf("%s at %s answers %s, %v; want the standing mark %s", report.what, report.at, got, err, standing)
		}
	}

	turn := origin.Add(3 * time.Minute)
	c.LastTurnStart = turn
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	after := origin.Add(4 * time.Minute)
	if got := read("once the turn start landed"); !got.MessageMarkAt.Equal(after) || !got.MessageMarked() {
		t.Fatalf("once the turn start %s landed the claim holds mark %s, standing %t; want the message after the turn began, %s, standing",
			turn, got.MessageMarkAt, got.MessageMarked(), after)
	}

	c.LastTurnStart = origin.Add(5 * time.Minute)
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := read("once the next turn start landed"); got.MessageMarked() {
		t.Fatalf("once the next turn start %s landed the claim holds mark %s, standing; want it worked past", c.LastTurnStart, got.MessageMarkAt)
	}
}

// A mark the upgrade found standing keeps standing through a later report and a write of the
// claim that carries the same turn start (PutClaim): the upgrade kept no report of it
// (claims.message_reports_at), and the write counts the mark itself among the times it takes the
// earliest of, so the later report does not replace it.
//
// The negative control is a write that takes the earliest kept report alone: the later report
// replaces the earlier mark, and the claim reads its message as waiting since the later one.
func TestAMarkTheUpgradeFoundStandingKeepsStandingThroughALaterReport(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	origin := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	c.LastTurnStart = origin
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	upgraded := origin.Add(time.Minute)
	if _, err := st.Pool().Exec(ctx, `update claims set message_mark_at = $2, message_reports_at = '{}' where token = $1`,
		string(c.Token), upgraded); err != nil {
		t.Fatal(err)
	}
	later := origin.Add(2 * time.Minute)
	if got, err := MarkClaimMessage(ctx, st.Pool(), c.Token, later); err != nil || !got.Equal(upgraded) {
		t.Fatalf("a report at %s answers %s, %v; want the standing mark %s", later, got, err, upgraded)
	}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	stored, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || !stored.MessageMarkAt.Equal(upgraded) || !stored.MessageMarked() {
		t.Fatalf("after a write of the same turn start the claim holds mark %s, standing %t, %t, %v; want the upgrade's %s, standing",
			stored.MessageMarkAt, stored.MessageMarked(), found, err, upgraded)
	}
}

// A message reported at or before the claim's last retirement marks nothing (MarkClaimMessageTx),
// once a start has brought the claim back too: the message is the run's that retired, and the
// token's next run is another run's. A message after the retirement marks the brought-back claim.
// The retirement's moment (claims.retired_at) is only ever raised, so a write of the claim that
// carries no retirement, as a machine built over a row of a release before this one would write
// it, leaves it.
//
// The negative control is a mark that refuses only a claim retired now: the brought-back claim
// takes the mark of the message reported before its retirement.
func TestAMessageReportedAtOrBeforeTheClaimsRetirementMarksNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	origin := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	c.LastTurnStart = origin
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	retired := origin.Add(10 * time.Minute)
	c.State, c.RetiredAt = supervise.StateRetired, retired
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.State, c.RetiredAt = supervise.StateIdle, time.Time{}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	stored, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || stored.State != supervise.StateIdle || !stored.RetiredAt.Equal(retired) {
		t.Fatalf("control: the brought-back claim reads %s retired at %s, %t, %v; want it idle, retired at %s", stored.State, stored.RetiredAt, found, err, retired)
	}

	for _, at := range []time.Time{retired.Add(-time.Minute), retired} {
		if got, err := MarkClaimMessage(ctx, st.Pool(), c.Token, at); err != nil || !got.IsZero() {
			t.Fatalf("a message at %s, at or before the retirement at %s, answers %s, %v; want no mark", at, retired, got, err)
		}
	}
	if stored, _, err := st.ReadClaim(ctx, c.Token); err != nil || !stored.MessageMarkAt.IsZero() {
		t.Fatalf("the brought-back claim holds mark %s, %v; want none from the run that retired", stored.MessageMarkAt, err)
	}
	later := retired.Add(time.Minute)
	if got, err := MarkClaimMessage(ctx, st.Pool(), c.Token, later); err != nil || !got.Equal(later) {
		t.Fatalf("a message at %s, after the retirement, answers %s, %v; want its mark", later, got, err)
	}
}
