// packages/envoy/cmd/cipher/relogin_refused_linux_test.go
//go:build linux

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
)

// TestADeniedReLoginSaysDeniedWhenTheOldCredentialIsRefusedMeanwhile: an approved machine login,
// then a re-login that is still waiting for approval when the broker refuses the first login's
// credential, then the operator denies the re-login. The person who ran `machine login` must be
// told it was denied: the refusal is about the earlier credential, and this login's own outcome is
// the denial. Only its message is at stake (it exits 1 either way); "expired" would send them
// looking for a timeout that never happened.
func TestADeniedReLoginSaysDeniedWhenTheOldCredentialIsRefusedMeanwhile(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)

	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("approved machine login (code %s): exit %d, stderr %q; want 0", code, exit, stderr)
	}
	code, exit, stderr := machineLoginAround(t, rig, binary, h, "deny", func() { refuseTheHeldCredential(t, rig, h.srv, h.sock) })
	if exit != 1 || stderr != "agent-secrets machine login: denied\n" {
		t.Fatalf("re-login denied after the old credential was refused (code %s): exit %d, stderr %q; want 1, %q",
			code, exit, stderr, "agent-secrets machine login: denied\n")
	}
}
