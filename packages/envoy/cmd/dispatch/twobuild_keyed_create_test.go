//go:build twobuild

package main

import (
	"net/http"
	"testing"
)

func TestThePreviousBuildCreatesAnIssueUnderAnIdempotencyKeyOnThisBuildsSchema(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "KEYED")
	previous.createProject(t, project, "Keyed writes across builds")
	answer := previous.send(t, http.MethodPost, "/api/v1/issues",
		jsonBody(t, map[string]any{"project": project, "title": "Created under a key", "spec": "A spec.\n", "force": true}),
		asKeyed(dispatchTestLogin, "rolling-issue-create"))
	if answer.status != http.StatusCreated {
		t.Fatalf("the %s answered a keyed create on this build's schema %s; want 201:\n%s", builds.buildName(previous), answer, previous.Output)
	}
}
