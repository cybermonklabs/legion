//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func DefaultDependencyIssue(t *testing.T, tour *RouteTour) TaskWorkflowRig {
	t.Helper()
	issue := tour.Issue(t)
	return TaskWorkflowRig{tour, issue, OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}
