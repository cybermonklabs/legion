package oauth_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
)

// TestR5KAReplicaRefusesAPaneUnderALiveBindingThatNamesNoHolder takes the holder off the pilot's
// live binding, as a build from before migration 0075 registered it, and gives its hold each
// shape an older pass or the sweep leaves. A replica whose settings do not name the pilot must
// still refuse another person's pane registration under the pilot's session, since a live actor
// binding holds the name: the refusal reads that a binding is live, not whom its registration
// held the name for. The replica's own pass then gives no hold back its lack of an expiry, since
// the row names no holder.
func TestR5KAReplicaRefusesAPaneUnderALiveBindingThatNamesNoHolder(t *testing.T) {
	t.Parallel()
	pilot := google.Principal(signInMachine)
	for _, row := range []struct {
		name, change, holder string
		live                 bool
	}{
		{"an expiry 90 days on", `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, pilot, true},
		{"an expiry that has passed", `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilot, false},
		{"a hold the sweep deleted", `delete from oauth_session_bindings where session = $1`, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: otherProject, Person: otherPerson}})
			registerPilot(t, f, newKey(t), 1)
			if changed, err := f.pool.Exec(t.Context(), `update oauth_actor_bindings set holder = null where session = $1 and ended_at is null`,
				pilotSession); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("take the holder off the binding, as a build before migration 0075 wrote it: %d rows, %v; want 1", changed.RowsAffected(), err)
			}
			if changed, err := f.pool.Exec(t.Context(), row.change, pilotSession); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("give the pilot's hold %s: %d rows, %v; want 1", row.name, changed.RowsAffected(), err)
			}
			replica := f.withoutPilot(t, func(c *oauth.Config) { listsPaneRegistrars(c, otherAccount) })
			refusesPaneUnderThePilotsName(t, f, registerPaneUnderThePilotsName(t, replica), row.holder, "on the replica, with a binding that names no holder and "+row.name)
			reservationPassOf(t, replica, "with a binding that names no holder and "+row.name)
			if !row.live {
				return
			}
			var held int
			if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_session_bindings
				where session = $1 and principal = $2 and expires_at > now() and expires_at <> 'infinity'::timestamptz`,
				pilotSession, row.holder).Scan(&held); err != nil || held != 1 {
				t.Fatalf("after the pass of the replica, %d live holds of %s by %s keep an expiry (%v); want 1, since the binding names no holder",
					held, pilotSession, row.holder, err)
			}
		})
	}
}
