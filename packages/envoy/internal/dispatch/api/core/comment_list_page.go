package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CommentPageBounds is the page size served by the v2 comment lists.
var CommentPageBounds = routing.ListBounds{Default: routing.DefaultListLimit, Max: 5000}
