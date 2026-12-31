//go:build testhooks

package apitest

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

var RoutePolicyViolations struct {
	Mu       sync.Mutex
	Recorded []apirefusal.Violation
}

func RecordRoutePolicyViolation(violation apirefusal.Violation) {
	RoutePolicyViolations.Mu.Lock()
	defer RoutePolicyViolations.Mu.Unlock()
	RoutePolicyViolations.Recorded = append(RoutePolicyViolations.Recorded, violation)
}

func LeftRoutePolicyViolations() []apirefusal.Violation {
	RoutePolicyViolations.Mu.Lock()
	defer RoutePolicyViolations.Mu.Unlock()
	return slices.Clone(RoutePolicyViolations.Recorded)
}

func TakeRoutePolicyViolations(route string) []apirefusal.Violation {
	RoutePolicyViolations.Mu.Lock()
	defer RoutePolicyViolations.Mu.Unlock()
	taken := slices.DeleteFunc(slices.Clone(RoutePolicyViolations.Recorded), func(v apirefusal.Violation) bool { return v.Route != route })
	RoutePolicyViolations.Recorded = slices.DeleteFunc(RoutePolicyViolations.Recorded, func(v apirefusal.Violation) bool { return v.Route == route })
	return taken
}

func FormatRoutePolicyViolations(violations []apirefusal.Violation) string {
	var out strings.Builder
	fmt.Fprintf(&out, "api: %d refusal(s) written with a code their route does not declare:\n", len(violations))
	for _, violation := range violations {
		fmt.Fprintf(&out, "  %s: the %s wrote %s: %s\n", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	out.WriteString("A handler's refusal is declared by its row (Refusals) or is a code the row's columns derive (handlerRefusalCodes);\n")
	out.WriteString("a layer's is one the published document names for the row (routeRefusalPolicy).\n")
	return out.String()
}
