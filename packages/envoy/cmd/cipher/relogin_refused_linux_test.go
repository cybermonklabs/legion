//go:build linux

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
)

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
