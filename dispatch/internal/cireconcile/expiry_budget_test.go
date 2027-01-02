package cireconcile

import (
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Each installation has its own share of the cap on expiry reads, the base share where the heads
// due can all be read within the bound at that pace, and a raised share for this pass only where
// they cannot: the raise reads, in this pass, the heads the base pace of the passes left would
// leave past the bound. The shares are worked out from the heads due alone, so a pass that starts
// over (a restart) works out the same ones.
func TestEachInstallationSharesTheExpiryCapAndARaiseOnlyMeetsTheBound(t *testing.T) {
	t.Parallel()
	r := &Reconciler{PassTimeout: Interval}
	due := func(owner string, heads int, overdue time.Duration) []unreadHead {
		line := make([]unreadHead, heads)
		for i := range line {
			line[i] = unreadHead{repo: owner + "/widgets", number: i + 1, sha: strconv.Itoa(i), capped: true, overdue: overdue,
				expiresAt: pgtype.Timestamptz{Time: time.Unix(0, 0).Add(-overdue), Valid: true}}
		}
		return line
	}
	const fits = 828
	for _, row := range []struct {
		name   string
		heads  []unreadHead
		owner  string
		share  int
		raised bool
	}{
		{"800 heads that just expired fit the base pace", due("acme", 800, time.Minute), "acme", 76, false},
		{"as many heads as the later passes read at the base pace fit it", due("acme", fits, time.Minute), "acme", 76, false},
		{"18 heads more fit this pass's base share", due("acme", fits+18, time.Minute), "acme", 76, false},
		{"19 heads more raise this pass's share to read them", due("acme", fits+19, time.Minute), "acme", 80, true},
		{"heads past the bound are all due now", due("acme", 40, expiryBound+time.Minute), "acme", 164, true},
		{"a few heads past the bound fit the base share", due("acme", 5, expiryBound+time.Minute), "acme", 76, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			budget := r.expiryBudget(t.Context(), row.heads, 0)
			if got := budget.share[row.owner]; got != row.share || budget.raised[row.owner] != row.raised {
				t.Fatalf("the share of %s for %d heads is %d (raised %t), want %d (raised %t)", row.owner, len(row.heads), got, budget.raised[row.owner], row.share, row.raised)
			}
		})
	}

	t.Run("each installation has a share of its own", func(t *testing.T) {
		t.Parallel()
		budget := r.expiryBudget(t.Context(), append(due("Acme", 30, time.Minute), due("other", 30, time.Minute)...), 0)
		if budget.share["acme"] != 76 || budget.share["other"] != 76 || len(budget.share) != 2 {
			t.Fatalf("the shares are %v, want 76 for each of acme and other", budget.share)
		}
	})

	t.Run("a pass with no record of itself has no base share, only what the bound needs", func(t *testing.T) {
		t.Parallel()
		unrecorded := &Reconciler{PassTimeout: Interval, Instance: func() string { return "" }}
		if budget := unrecorded.expiryBudget(t.Context(), due("acme", 30, time.Minute), 0); budget.share["acme"] != 0 {
			t.Fatalf("the share of a pass that recorded no row is %d, want none", budget.share["acme"])
		}
		budget := unrecorded.expiryBudget(t.Context(), due("acme", 3, expiryBound+time.Minute), 0)
		if budget.share["acme"] != 16 || !budget.raised["acme"] {
			t.Fatalf("the share of a pass that recorded no row, for heads past the bound, is %d (raised %t), want 16 raised", budget.share["acme"], budget.raised["acme"])
		}
	})

	if expiryPassesPerHour*expiryShare > expiryCallCap {
		t.Fatalf("%d passes in an hour at %d calls each exceed the cap of %d", expiryPassesPerHour, expiryShare, expiryCallCap)
	}
}
