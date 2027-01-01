package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var (
	handoffBodyLimit = core.BodyLimitOf(handoffRequestLimit, errHandoffTooLarge)
)
