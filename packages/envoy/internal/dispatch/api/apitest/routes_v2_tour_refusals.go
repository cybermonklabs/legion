//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const TourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
