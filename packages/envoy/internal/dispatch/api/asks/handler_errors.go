package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		AskKit.Refuse,
		AskKit.Decode,
		AskKit.ReadBody,
	)
}
