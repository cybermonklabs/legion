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

func (tour *RouteTour) stepIssue(t *testing.T, step string) apitest.TourIssue {
	t.Helper()
	if !tour.inStepScope() {
		return tour.Issue(t)
	}
	tour.stepFixturesMu.Lock()
	defer tour.stepFixturesMu.Unlock()
	if fixture, made := tour.stepFixtures[step]; made {
		return fixture.Issue
	}
	issue := tour.Issue(t)
	tour.stepFixtures[step] = TourFixture{Project: core.LegionProjectOfForTest(issue.Key), Issue: issue}
	return issue
}

func (tour *RouteTour) stepDocument(t *testing.T, step string) string {
	t.Helper()
	if !tour.inStepScope() {
		return tour.Document(t)
	}
	tour.stepFixturesMu.Lock()
	defer tour.stepFixturesMu.Unlock()
	if fixture, made := tour.stepFixtures[step]; made {
		return fixture.Document
	}
	project := tour.Project(t)
	document := tour.documentIn(t, project)
	tour.stepFixtures[step] = TourFixture{Project: project, Document: document}
	return document
}

func (tour *RouteTour) inStepScope() bool {
	tour.stepFixturesMu.Lock()
	defer tour.stepFixturesMu.Unlock()
	return tour.stepFixtures != nil
}

func (tour *RouteTour) WithStepFixtures(fixtures map[string]TourFixture, setup func() TourRequest) TourRequest {
	tour.stepFixturesMu.Lock()
	outer := tour.stepFixtures
	tour.stepFixtures = fixtures
	tour.stepFixturesMu.Unlock()
	defer func() {
		tour.stepFixturesMu.Lock()
		tour.stepFixtures = outer
		tour.stepFixturesMu.Unlock()
	}()
	return setup()
}
