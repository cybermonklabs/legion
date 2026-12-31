//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (tour *RouteTour) Walking(table []core.ApiRouteForTest) *RouteTour {
	tour.Routes = v2BoundRoutes(table)
	return tour
}

// TourFixture holds the parent of one caller check's mounted write.
type TourFixture struct {
	Project        string
	issue          apitest.TourIssue
	document       string
	parentApprover TourCaller
}

// WithStepFixtures scopes reuse to one synchronous request build on this tour.
func (tour *RouteTour) WithStepFixtures(fixture *TourFixture, setup func() TourRequest) TourRequest {
	previous := tour.stepFixture
	tour.stepFixture = fixture
	defer func() { tour.stepFixture = previous }()
	return setup()
}

func (tour *RouteTour) stepIssue(t *testing.T) apitest.TourIssue {
	t.Helper()
	fixture := tour.stepFixture
	if fixture == nil {
		return tour.Issue(t)
	}
	if fixture.issue.Key == "" {
		fixture.issue = tour.Issue(t)
		fixture.Project = core.LegionProjectOfForTest(fixture.issue.Key)
	}
	return fixture.issue
}

func (tour *RouteTour) stepDocument(t *testing.T) string {
	t.Helper()
	fixture := tour.stepFixture
	if fixture == nil {
		return tour.Document(t)
	}
	if fixture.document == "" {
		fixture.Project = tour.Project(t)
		fixture.document = tour.documentIn(t, fixture.Project)
	}
	return fixture.document
}
