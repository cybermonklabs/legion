//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

func routePolicyHooks() apirefusal.PolicyHooks { return apirefusal.PolicyHooks{} }
