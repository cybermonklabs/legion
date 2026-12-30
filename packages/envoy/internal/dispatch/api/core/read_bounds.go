package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
)

const fileOpenReadBound = files.OpenTimeout + httpanswer.OwnBoundMargin
