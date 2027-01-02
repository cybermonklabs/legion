package going

import (
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).GoingAgentFailed,
		(*Server).GoingWorkerError,
		(*Server).goingRowCheckRefusal,
		GoingAgentRefusal,
	)
}
