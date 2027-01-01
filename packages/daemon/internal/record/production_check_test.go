package record

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestCurrentLookIDNamesOnlyTheLookItWasMadeFor(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 27, 9, 0, 0, 123456000, time.UTC)
	check := ProductionCheck{Issue: "LEGION-209", OpenedAt: opened, Looks: 3, LookOpen: true}
	for _, tc := range []struct {
		name     string
		id       string
		look     int
		openedAt time.Time
		want     string
	}{
		{name: "made for this look of this check", id: "LOOKIDOFLOOKTHREE", look: 3, openedAt: opened, want: "LOOKIDOFLOOKTHREE"},
		{name: "made for this look of this check, read in another zone", id: "LOOKIDOFLOOKTHREE", look: 3,
			openedAt: opened.In(time.FixedZone("UTC+2", 2*60*60)), want: "LOOKIDOFLOOKTHREE"},
		{name: "made for the previous look", id: "LOOKIDOFLOOKTWO", look: 2, openedAt: opened, want: ""},
		{name: "made for the check of another opening time", id: "LOOKIDOFTHEOLDCHECK", look: 3, openedAt: opened.Add(-time.Hour), want: ""},
		{name: "made for no check instance", id: "LOOKIDOFNOCHECK", look: 3, want: ""},
		{name: "empty", look: 3, openedAt: opened, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := check
			check.LookID, check.LookIDLook, check.LookIDOpenedAt = tc.id, tc.look, tc.openedAt
			if got := check.CurrentLookID(); got != tc.want {
				t.Fatalf("CurrentLookID of look %d opened at %s, the id %q made for look %d opened at %s = %q, want %q",
					check.Looks, check.OpenedAt, tc.id, tc.look, tc.openedAt, got, tc.want)
			}
		})
	}
}

// SAMI-1: a look that a release before SAMI-1 started holds no longer, even under its own look id,
// so a start of it that the outbox still holds is not delivered, whether or not the boot has closed
// its check, and whatever bound that release stored: a bound at the check's opening, as a
// sub-microsecond production_check_hours stored, holds no look either.
func TestALookOfAnOpenCheckHoldsNotWhateverItsStoredBound(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	parent := "LEGION-208"
	issue := Issue{Key: "LEGION-209", Project: "LEGION", Tree: "LEGION-208", Parent: &parent, Phase: phase.Verifying, Generation: 3,
		Status: "in_progress", DispatchStatus: "in_progress"}
	look := supervise.CheckLook{Look: 1, OpenedAt: opened}
	for _, tc := range []struct {
		name  string
		bound time.Duration
	}{
		{name: "a bound at its opening"},
		{name: "a bound after its opening", bound: 336 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check := ProductionCheck{Issue: issue.Key, Project: "LEGION", Tree: "LEGION-208", Role: claim.RoleTester, OpenedAt: opened,
				BoundAt: opened.Add(tc.bound), Generation: 3, OpenedGeneration: 3, Looks: 1, LookOpen: true, LookID: "LOOKIDOFLOOKONE",
				LookIDLook: 1, LookIDOpenedAt: opened}
			if check.CurrentLookID() == "" || !check.Open() {
				t.Fatalf("premise: the check %+v is not open at look 1 under its own look id", check)
			}
			if LookHolds(&issue, &check, claim.RoleTester, look, check.CurrentLookID()) {
				t.Fatalf("look 1 of the check with %s holds under its own id %q, want it not to hold: the daemon runs no production look",
					tc.name, check.CurrentLookID())
			}
			if why := WhyLookDoesNotHold(&issue, &check, claim.RoleTester, look, check.CurrentLookID()); !strings.Contains(why, "runs no production look") {
				t.Fatalf("why look 1 of the check with %s does not hold = %q, want that the daemon runs no production look", tc.name, why)
			}
		})
	}
}
