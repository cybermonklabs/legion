package intake

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim failure (ClaimFailedOf) keeps both its pending phase's zero-look identity and the served
// check's opening, so the workflow can attribute it by the issue's state. An unread pending look
// overrides the served opening. The pending identity comes from the persisted delivery, survives a
// replay of the fact, and is copied by value.
func TestAProductionClaimFailureKeepsItsPendingWorkIdentity(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 4, 0, 0, 0, time.UTC)
	served := supervise.CheckLook{OpenedAt: at, Look: 1}
	next := supervise.CheckLook{OpenedAt: at.Add(time.Minute), Look: 2}
	for _, tc := range []struct {
		name    string
		pending *supervise.Delivery
		// want is the pending work's identity, and opened the opening the fact names.
		want   supervise.CheckLook
		opened time.Time
	}{
		// The served look's opening stays, as a verifying or done issue charges it; the zero
		// pending look is what gives the failure to the phase on an issue working its change.
		{name: "pending phase", pending: &supervise.Delivery{Phase: phase.Testing, Entry: 7}, opened: served.OpenedAt},
		{name: "unread pending look", pending: &supervise.Delivery{CheckLook: next}, want: next, opened: next.OpenedAt},
		{name: "served look with no pending work", opened: served.OpenedAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := supervise.Claim{Issue: "LEGION-208", Role: claim.RoleTester, ServingCheckLook: served, Pending: tc.pending}
			fact := ClaimFailedOf(c, supervise.Limits{})
			if !fact.OpenedAt.Equal(tc.opened) || (fact.PendingLook != nil) != (tc.pending != nil) ||
				fact.PendingLook != nil && *fact.PendingLook != tc.want {
				t.Fatalf("failure identity = %+v, want opening %s and pending work %+v", fact, tc.opened, tc.want)
			}
			encoded, err := json.Marshal(fact)
			if err != nil {
				t.Fatal(err)
			}
			var replay ClaimFailed
			if err := json.Unmarshal(encoded, &replay); err != nil || !reflect.DeepEqual(replay, fact) {
				t.Fatalf("failure replay lost its work identity: %+v, error %v", replay, err)
			}
			if c.Pending != nil {
				c.Pending.CheckLook = served
				if !reflect.DeepEqual(replay, fact) {
					t.Fatal("changing a delivery changed an already-recorded failure identity")
				}
			}
		})
	}
}
