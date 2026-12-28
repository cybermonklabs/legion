package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const budgetsUntilTheDeadlineMargin = 30 * time.Second

func budgetsUntilTheDeadline(t *testing.T, listeners ...*listenerDeps) {
	t.Helper()
	budget := testwait.Remaining(t, budgetsUntilTheDeadlineMargin)
	for _, deps := range listeners {
		deps.registrationBudget = budget
		deps.consumers.registrationCallBudget = budget
	}
}
