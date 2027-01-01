package access

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteBrokerUnanswered,
	)
}

func init() {
	apirefusal.Forwards(
		(*Server).WriteBrokerLookupError,
	)
}
