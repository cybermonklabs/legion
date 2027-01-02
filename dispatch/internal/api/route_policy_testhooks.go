//go:build testhooks

package api

import "github.com/cybermonklabs/legion/dispatch/internal/apirefusal"

var routePolicyReport func(apirefusal.Violation)

func routePolicyHooks() apirefusal.PolicyHooks {
	return apirefusal.PolicyHooks{Report: routePolicyReport}
}
