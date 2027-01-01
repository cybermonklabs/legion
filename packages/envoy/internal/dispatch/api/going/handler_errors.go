package going

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).GoingAgentFailed,
		(*Server).GoingWorkerError,
		(*Server).goingRowCheckRefusal,
		GoingAgentRefusal,
	)
}
