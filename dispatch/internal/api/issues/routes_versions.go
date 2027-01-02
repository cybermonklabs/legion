package issues

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

var (
	handoffBodyLimit = core.BodyLimitOf(handoffRequestLimit, errHandoffTooLarge)
)
