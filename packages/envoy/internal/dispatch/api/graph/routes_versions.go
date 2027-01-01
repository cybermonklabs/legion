package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var (
	MarkdownRoundTripBodyLimit = core.BodyLimitOf(MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge)
	FileRoundTripBodyLimit     = core.BodyLimitOf(FileRoundTripLimit, ErrFileRoundTripTooLarge)
)
