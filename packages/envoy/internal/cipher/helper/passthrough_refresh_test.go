//go:build linux

package helper

import (
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPassThroughOpAnswersInsideItsBoundWhileARefreshHoldsTheMachineLogin(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	dropping := make(chan struct{})
	r.srv.Broker.testBeforeDrop = sync.OnceFunc(func() { close(dropping) })
	r.login(t)
	signed := r.srv.Broker.cred.Load()

	release := heldRefresh(t, r.fake, r.srv.Broker)
	var (
		finishOnce sync.Once
		finishErr  error
	)
	finishRefresh := func() error {
		finishOnce.Do(func() { finishErr = release() })
		return finishErr
	}
	t.Cleanup(func() { _ = finishRefresh() })

	r.fake.mu.Lock()
	r.fake.enrollUnauthorizedNext = 1
	r.fake.mu.Unlock()
	const what = "enroll-session-key refused while the machine login is refreshing"
	replies := sendCall(t, r.sock, Request{Op: "enroll-session-key", RuntimeID: "rt-during-the-refresh", Thumbprint: "tp-during-the-refresh"})
	armBrokerCall(t, r.clock, replies, what)
	testwait.Receive(t, what+": the drop of the refused credential to wait for the refresh", dropping)
	r.clock.Advance(DefaultBrokerCallBound)
	resp := replyOf(t, replies, what)
	if resp.OK || resp.Code != CodeEnrollFailed || !strings.Contains(resp.Error, "LAUNCHER_INVALID") || strings.Contains(resp.Error, "the outcome is unknown") {
		t.Fatalf("%s: %+v; want %s with the broker's LAUNCHER_INVALID, a known refusal", what, resp, CodeEnrollFailed)
	}

	if err := finishRefresh(); err != nil {
		t.Fatalf("the refresh the call stood behind: %v", err)
	}
	if held := r.srv.Broker.cred.Load(); held == nil || held == signed || held.id != signed.id {
		t.Fatalf("after the refresh the helper holds %+v; want the refreshed %s", held, signed.id)
	}
	if ls := r.srv.Broker.LoginStatus(); ls.State != "issued" || ls.Refused || !ls.CredentialHeld {
		t.Fatalf("login-status after the refresh: %+v; want issued and held, not refused", ls)
	}
}
