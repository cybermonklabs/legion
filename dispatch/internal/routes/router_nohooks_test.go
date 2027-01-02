//go:build !testhooks

package routes

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func everyRouteHooks() core.TestHooks { return core.TestHooks{} }
