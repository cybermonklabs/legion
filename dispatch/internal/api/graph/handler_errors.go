package graph

import (
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteTextRefusal,
		(*Server).WriteRoundTrip,
	)
}
