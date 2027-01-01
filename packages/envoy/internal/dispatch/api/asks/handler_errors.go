package asks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		AskKit.Refuse,
		AskKit.LogUnread,
	)
}
