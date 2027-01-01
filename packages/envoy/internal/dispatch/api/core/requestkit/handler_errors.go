package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteV2DecodeError,
	)
}
