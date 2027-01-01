package graph

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	MarkdownRoundTripBodyLimit = core.BodyLimitOf(MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge)
	FileRoundTripBodyLimit     = core.BodyLimitOf(FileRoundTripLimit, ErrFileRoundTripTooLarge)
)
