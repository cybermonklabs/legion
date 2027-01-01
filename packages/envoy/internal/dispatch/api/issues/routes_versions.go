package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	handoffBodyLimit = core.BodyLimitOf(handoffRequestLimit, errHandoffTooLarge)
)
