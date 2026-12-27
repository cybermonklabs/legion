package envoybus_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
)

func TestLegacyRelayRetirementRejectsInvalidCredentials(t *testing.T) {
	t.Parallel()
	reader, err := envoybus.ConnectLegacyRelayRetirement(t.Name(), []string{"nats://127.0.0.1:1"}, func(name string) (string, bool) {
		if name == "NATS_NKEY_SEED" {
			return "invalid-seed", true
		}
		return "", false
	})
	if err == nil || reader != nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED does not hold a valid nkey seed") {
		t.Fatalf("connect answered (%v, %v), want (nil, error)", reader, err)
	}
}
