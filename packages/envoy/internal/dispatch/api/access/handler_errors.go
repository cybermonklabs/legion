package access

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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
