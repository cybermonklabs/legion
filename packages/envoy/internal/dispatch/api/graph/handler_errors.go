package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteTextRefusal,
		(*Server).WriteRoundTrip,
	)
}
