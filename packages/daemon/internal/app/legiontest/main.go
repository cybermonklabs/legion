package legiontest

import (
	"os"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
)

// Hermetic clears inherited NATS credentials and prevents TLS diagnostics from running the
// system curl or recording a stamp outside the test.
func Hermetic() {
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE", "NATS_DAEMON_SERVICE_TOKEN_FILE"} {
		_ = os.Unsetenv(name)
	}
	clicmd.TLSTimeoutCurl, clicmd.TLSTimeoutStampDir = leakguardtest.NoCurl, TLSTimeoutStamps
}
