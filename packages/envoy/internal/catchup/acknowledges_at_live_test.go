//go:build natslive

package catchup_test

import (
	"testing"
	"time"
)

// An acknowledges whose at is later than step 2's read is not at most 72 hours before that read, so
// it replaces no recovery state: the registration is answered the same binding's challenge again and
// commits nothing.
func TestAnAcknowledgementWhoseAtIsAfterStep2sReadReplacesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest(alphaTopic)
	held := challengeOf(t, r, c, "the registration of a new context", request)
	future := held.Challenge
	future.At = future.At.Add(time.Hour)
	fresh := challengeOf(t, r, c, "the acknowledgement whose at is an hour after its challenge's read", acknowledging(request, future))
	if !sameButAt(fresh.Challenge, held.Challenge) || !fresh.Challenge.At.Before(future.At) {
		t.Errorf("the acknowledgement %+v was answered %+v, want the same binding read before its at", future, fresh.Challenge)
	}
}
