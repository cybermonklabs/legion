//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
)

const TourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
