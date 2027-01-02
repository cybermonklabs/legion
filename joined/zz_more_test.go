package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZZALimitedHolderGetsNoPushOfAnotherProject(t *testing.T) {
	r := newRig(t)
	a := r.agentOfMember(native.TokenMemberLimited, lovelace, "ses_a", "ACME").holds()
	pushed := r.pushesTo(a)
	r.dispatches("event-1", issueEvent(t, "CORE", "of another project"))
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes at the send of a message that it does not see", n)
	}
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes at the pass after it", n)
	}
	r.dispatches("event-2", issueEvent(t, "ACME", "of its own"))
	if n := a.takes(pushed); n != 1 {
		t.Errorf("%d pushes at the send of its own project's event, want 1", n)
	}
}

func TestZZTheOutcomesAndThePresencesAreSetBack(t *testing.T) {
	for _, stream := range []string{"KV_" + bus.RoleOutcomesBucket, "KV_" + native.PresenceBucket} {
		t.Run(stream, func(t *testing.T) {
			l := newRig(t).twoRoles()
			old, epoch := l.copyOf(stream), l.running.epoch
			l.clock.Pass(time.Hour)
			l.running.beat()
			l.setBack(stream, old)
			at := l.clock.Now()
			l.running.beat()
			if got := l.running.asks(); got.Result != native.LeaseResultLease || got.Holder == nil || got.Holder.Session != "ses_running" {
				t.Errorf("the running agent asks who holds its role and hears %+v", got)
			}
			l.handlesAll(true)
			if took := l.clock.Now().Sub(at); took > 100*time.Second || l.running.epoch != epoch {
				t.Errorf("after %s the running agent holds epoch %d, and held %d", took, l.running.epoch, epoch)
			}
		})
	}
}
