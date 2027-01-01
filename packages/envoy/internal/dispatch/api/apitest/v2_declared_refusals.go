//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

var routePolicyViolations struct {
	mu       sync.Mutex
	recorded []apirefusal.Violation
}

func RecordRoutePolicyViolation(violation apirefusal.Violation) {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	routePolicyViolations.recorded = append(routePolicyViolations.recorded, violation)
}

func TakeRoutePolicyViolations(route string) []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	taken := slices.DeleteFunc(slices.Clone(routePolicyViolations.recorded), func(v apirefusal.Violation) bool { return v.Route != route })
	routePolicyViolations.recorded = slices.DeleteFunc(routePolicyViolations.recorded, func(v apirefusal.Violation) bool { return v.Route == route })
	return taken
}

// UnrecordedRoutePolicyViolations is ctx for one request to a route that a test mounts otherwise than its
// row declares it. forget takes the violations that this request made out of the record, and leaves those
// that other requests to the same route made meanwhile.
func UnrecordedRoutePolicyViolations(ctx context.Context) (unrecorded context.Context, forget func()) {
	var made []apirefusal.Violation
	unrecorded = apirefusal.WithViolationReport(ctx, func(violation apirefusal.Violation) { made = append(made, violation) })
	return unrecorded, func() {
		routePolicyViolations.mu.Lock()
		defer routePolicyViolations.mu.Unlock()
		for _, violation := range made {
			if at := slices.Index(routePolicyViolations.recorded, violation); at >= 0 {
				routePolicyViolations.recorded = slices.Delete(routePolicyViolations.recorded, at, at+1)
			}
		}
	}
}

func LeftRoutePolicyViolations() []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	return slices.Clone(routePolicyViolations.recorded)
}

func FormatRoutePolicyViolations(violations []apirefusal.Violation) string {
	var out strings.Builder
	fmt.Fprintf(&out, "api: %d refusal(s) written with a code their route does not declare:\n", len(violations))
	for _, violation := range violations {
		fmt.Fprintf(&out, "  %s: the %s wrote %s: %s\n", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	out.WriteString("A handler's refusal is declared by its row (Refusals) or is a code the row's columns derive (routeRefusalPolicy);\n")
	out.WriteString("a layer's is one the published document names for the row (routeRefusalPolicy).\n")
	return out.String()
}
