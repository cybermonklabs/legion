// packages/envoy/internal/cipher/helper/credential_installed_test.go
//go:build linux

package helper

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnInstallsWakeReachesOnlyTheSubscribersBeforeIt holds installCredential's one publication:
// a subscriber that took CredentialInstalled before an install is woken by it, and a reader that
// has seen the install issued (LoginStatus) takes a channel that install does not close. A
// session registered just after a login otherwise took that login's wake and retried at once from
// the install it had already used (enroll_session_held_test.go's hang). The hook reads inside the
// install, so a split publication fails row 2 on every run.
func TestAnInstallsWakeReachesOnlyTheSubscribersBeforeIt(t *testing.T) {
	t.Parallel()
	b := &Broker{}
	t.Cleanup(b.Close)
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	install := func(id string) {
		cred := &machineCredential{key: key, id: id, expiresAt: time.Now().Add(7 * 24 * time.Hour), gone: make(chan struct{})}
		b.installCredential(cred, &loginState{State: "issued"})
	}

	pre := b.CredentialInstalled()
	var seen loginState
	var after <-chan struct{}
	b.testInstalled = func() {
		seen = b.LoginStatus()
		after = b.CredentialInstalled()
	}
	install("lcred-first")
	// A replacement stops the previous expiry watch. Stop the last one when the test ends.
	defer func() { close(b.cred.Load().gone) }()
	testwait.Receive(t, "the install to wake the subscriber that took its channel before it", pre)

	if seen.State != "issued" {
		t.Fatalf("the install hook saw login state %q, want issued", seen.State)
	}
	if after == pre {
		t.Fatal("a reader that saw the install issued took the channel the install closes")
	}
	select {
	case <-after:
		t.Fatal("the channel taken after the first install issued is closed")
	default:
	}

	b.testInstalled = nil
	install("lcred-second")
	testwait.Receive(t, "the second install to wake the subscriber that took its channel after the first", after)
	if seen := b.LoginStatus(); seen.State != "issued" {
		t.Fatalf("the login state after the second install is %q, want issued", seen.State)
	}
	select {
	case <-b.CredentialInstalled():
		t.Fatal("the channel taken after the second install issued is closed")
	default:
	}
}
