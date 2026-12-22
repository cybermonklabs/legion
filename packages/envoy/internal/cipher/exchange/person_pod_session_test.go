package exchange_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
)

// TestPersonPodSessionNamesAreReserved rejects a caller's session name even when an exchange
// entry fixes it. The broker alone constructs pod/<UID> for a person's pod.
func TestPersonPodSessionNamesAreReserved(t *testing.T) {
	name := "pod/pod-uid-one"
	if exchange.ValidSession(name) {
		t.Errorf("ValidSession(%q) = true; want false for the reserved pod prefix", name)
	}
	if _, err := exchange.ResolveSession(name, name, "caller"); err == nil {
		t.Errorf("ResolveSession(%q, %q) succeeded; want a reserved-name refusal", name, name)
	}
	if err := exchange.CheckGrant("test entry", "", "", exchange.JobProjects{}, name, true); err == nil {
		t.Errorf("CheckGrant with fixed session %q succeeded; want a reserved-name refusal", name)
	}
	if !exchange.ValidSession("other/pod-uid-one") {
		t.Error("a session outside the reserved prefix was refused")
	}
}
