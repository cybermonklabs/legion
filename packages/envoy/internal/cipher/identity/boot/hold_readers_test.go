package boot_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
)

func TestHoldReaderRefusesAnOmittedGoogleProvider(t *testing.T) {
	const reader = "google:example-reader@example-project.iam.gserviceaccount.com"
	boot.WithoutKind(t, "google")
	_, err := loadWith(t, map[string]string{"BROKER_NATS_HOLD_READERS": reader})
	if err == nil || !strings.Contains(err.Error(), "BROKER_NATS_HOLD_READERS") {
		t.Fatalf("hold reader in build without Google provider = %v, want setting refusal", err)
	}
}
