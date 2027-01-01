package going

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).GoingAgentFailed,
		(*Server).GoingWorkerError,
		(*Server).goingRowCheckRefusal,
		GoingAgentRefusal,
	)
}
