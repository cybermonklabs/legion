package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALaunchThatNamesNoIncarnationWaitsOnACallOnTheIncarnationItsStoredClaimHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stored string
		waits        bool
	}{
		{name: "the stored claim holds the call's incarnation", stored: "pod-a/2", waits: true},
		{name: "control: the stored claim holds another incarnation", stored: "pod-a/9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			c := stateClaim(t, "LEGION-305", claim.RoleImplementer, supervise.StateIdle)
			c.Locator = capturedAt(c.Token, tc.stored)
			if _, err := st.PutClaim(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			row := anEffect(EffectLaunchUncertain, testProject, "the launch may have been sent")
			row.Claim, row.Incarnation = c.Token, "pod-a/2"
			id := seedEffect(t, st, row, "pending", "")

			effect, pending, err := st.PendingProcessEffectOf(t.Context(), c.Token, "")

			if err != nil || pending != tc.waits || tc.waits && effect.ID != id {
				t.Fatalf("a launch of %s that names no incarnation, with %s stored, waits on %+v (%t, %v); want a wait %t on row %d",
					c.Token, tc.stored, effect, pending, err, tc.waits, id)
			}
		})
	}
}
