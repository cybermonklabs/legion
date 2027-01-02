package access

import (
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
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
