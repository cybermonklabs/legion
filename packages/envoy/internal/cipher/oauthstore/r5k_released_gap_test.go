package oauthstore_test

import (
	"context"
	"testing"
)

// TestR5KAPassGivesAnExpiryToAHoldAnotherPrincipalTookWithNoExpiry lets the hold of a live actor
// binding's session lapse, as the pass of a broker from before the rule that keeps it left it and
// time passed, and then runs the pass of a broker whose settings fix the same name for another
// principal, which takes the lapsed name with no expiry through its held arm. A pass of a third
// broker, whose settings fix no name, must give that hold an expiry: the binding's registration
// did not make it, and the row says so, since it names another holder.
func TestR5KAPassGivesAnExpiryToAHoldAnotherPrincipalTookWithNoExpiry(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	b := registeredActorBinding(t, s)
	lapsed, err := pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, b.Session)
	if err != nil || lapsed.RowsAffected() != 1 {
		t.Fatalf("lapse the hold of %s: %d rows, %v; want 1", b.Session, lapsed.RowsAffected(), err)
	}
	left, err := s.ReserveSessions(ctx, map[string]string{b.Session: daemonPrincipal})
	if err != nil {
		t.Fatalf("the pass of the broker whose settings fix %s for %s: %v", b.Session, daemonPrincipal, err)
	}
	if _, kept := left[b.Session]; kept {
		t.Fatalf("that pass left %s to its holder (%v); want it taken, since the hold had lapsed", b.Session, left)
	}
	r5kHoldIs(t, pool, b.Session, daemonPrincipal, true, "after the pass of the broker that fixes the name for another principal")
	if holder := r5kHolderOf(t, pool, b.Session, "after that pass"); holder != r5kPilotHolder {
		t.Fatalf("the binding of %s names holder %q; want %s, which its registration wrote", b.Session, holder, r5kPilotHolder)
	}
	r5kPass(t, s, "on a broker whose settings fix no name")
	r5kHoldIs(t, pool, b.Session, daemonPrincipal, false, "after the pass of the broker whose settings fix no name")
}
