//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func DefaultDependencyIssue(t *testing.T, tour *RouteTour) TaskWorkflowRig {
	t.Helper()
	issue := tour.Issue(t)
	return TaskWorkflowRig{tour, issue, OutageByItsDaemon(t, tour, api.LegionProjectOfForTest(issue.Key), nil).As}
}
