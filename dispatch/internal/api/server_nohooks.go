//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func everyRouteDeps() core.Deps { return core.Deps{} }

func (*server) wireDeliveryCommitHook() {}
