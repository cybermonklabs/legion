//go:build linux

package helper

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnEnrollmentAnswersInsideItsBoundWhileARefreshHoldsTheMachineLogin(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	dropping := make(chan struct{})
	r.srv.Broker.testBeforeDrop = sync.OnceFunc(func() { close(dropping) })
	r.login(t)
	signed := r.srv.Broker.cred.Load()

	release := heldRefresh(t, r.fake, r.srv.Broker)
	finishRefresh := sync.OnceValue(release)
	t.Cleanup(func() { _ = finishRefresh() })

	r.fake.mu.Lock()
	r.fake.enrollUnauthorizedNext = 1
	r.fake.mu.Unlock()
	const what = "an enrollment refused while the machine login is refreshing"
	failed := make(chan error, 1)
	ctx, cancel := r.clock.WithTimeout(context.Background(), DefaultBrokerCallBound)
	t.Cleanup(cancel)
	go func() {
		_, _, err := r.srv.Broker.EnrollIdentity(ctx, identity{RuntimeID: "rt-during-the-refresh", Thumbprint: "tp-during-the-refresh"})
		failed <- err
	}()
	testwait.Receive(t, what+": the drop of the refused credential to wait for the refresh", dropping)
	r.clock.Advance(DefaultBrokerCallBound)
	err := testwait.Receive(t, what, failed)
	if err == nil || !strings.Contains(err.Error(), "LAUNCHER_INVALID") || outcomeUnknown(err) {
		t.Fatalf("%s: %v; want the broker's LAUNCHER_INVALID, a known refusal", what, err)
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
