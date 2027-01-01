package graph

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteTextRefusal,
		(*Server).WriteRoundTrip,
	)
}
