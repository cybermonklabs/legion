package legiontest

import (
	"os"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func Hermetic() {
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE", "NATS_DAEMON_SERVICE_TOKEN_FILE"} {
		_ = os.Unsetenv(name)
	}
	clicmd.TLSTimeoutCurl, clicmd.TLSTimeoutStampDir = leakguardtest.NoCurl, TLSTimeoutStamps
}
