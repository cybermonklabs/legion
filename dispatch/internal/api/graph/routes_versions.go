package graph

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

var (
	MarkdownRoundTripBodyLimit = core.BodyLimitOf(MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge)
	FileRoundTripBodyLimit     = core.BodyLimitOf(FileRoundTripLimit, ErrFileRoundTripTooLarge)
)
