//go:build linux

package helper

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnUnenrollPastItsBoundSaysItsOutcomeIsUnknown(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)
	enrolled := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "rt-ended-box", Thumbprint: "tp-ended-box"})
	if !enrolled.OK || enrolled.EnrollmentID == "" {
		t.Fatalf("enroll the key this row ends: %+v", enrolled)
	}
	gate, _ := testGate(t)
	r.fake.mu.Lock()
	r.fake.revokeGate = gate
	r.fake.mu.Unlock()
	testwait.Until(t, "the enroll's op and connection to disarm their timers", func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 0
	})

	const what = "unenroll-session-key past its bound"
	replies := sendCall(t, r.sock, Request{Op: "unenroll-session-key", EnrollmentID: enrolled.EnrollmentID})
	armBrokerCall(t, r.clock, replies, what)
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts == 1
	})
	r.clock.Advance(DefaultBrokerCallBound)
	resp := replyOf(t, replies, what)
	r.fake.mu.Lock()
	attempts := r.fake.revokeAttempts
	r.fake.mu.Unlock()
	if attempts != 1 {
		t.Fatalf("the fake received %d DELETEs, want 1, held at its gate; answer %+v", attempts, resp)
	}
	wantSettled(t, what, resp, CodeUnenrollUnknown)
}
