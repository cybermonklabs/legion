package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func budgetsUntilTheDeadline(t *testing.T, listeners ...*listenerDeps) {
	t.Helper()
	budget := testwait.Remaining(t, testwait.Margin())
	for _, deps := range listeners {
		deps.registrationBudget = budget
		deps.consumers.registrationCallBudget = budget
	}
}
