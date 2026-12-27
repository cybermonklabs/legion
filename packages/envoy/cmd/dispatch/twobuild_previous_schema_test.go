//go:build twobuild

package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The previous release serves beside this tree's migrations while a release rolls, and it serves
// them alone after a rollback.
func TestThePreviousReleaseServesTheSchemaOfThisTree(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPairOn(t, storetest.Open(t)), build: build}
	previous := b.startPrevious(t, nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the previous release's output:\n%s", previous.Output.String())
		}
	})
	waitReadyz(t, previous)
	t.Logf("the build of %s is ready", shortCommit(build.commit))
	const project = "PREV"
	previous.createProject(t, project, "Written by the previous release")
	previous.call(t, http.MethodPost, "/api/v1/priorities", `{"id":"prev","title":"Written by the previous release"}`, http.StatusCreated)
	issue, document := previous.createIssueIn(t, project, "Written by the previous release", "It writes a document too.")
	previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		`{"body":"A comment for the pages to show."}`, http.StatusCreated)
	previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		`{"question":"Ship it?","options":[{"label":"Ship"},{"label":"Hold"}]}`, http.StatusCreated)
	for _, page := range []string{
		"/",
		"/api/v1/inbox",
		"/api/v1/broadcasts",
		"/api/v1/priorities",
		"/api/v1/projects",
		"/api/v1/projects/" + project + "/artifacts",
		"/api/v1/issues?project=" + project,
		"/api/v1/issues/" + issue,
		"/api/v1/issues/" + issue + "/comments",
		"/api/v1/issues/" + issue + "/asks",
		"/api/v1/issues/" + issue + "/artifacts",
		"/api/v1/artifacts/" + document,
		"/api/v1/search?q=release",
		"/api/v2/issues?project=" + project,
	} {
		if _, err := previous.tryCall(http.MethodGet, page, "", http.StatusOK); err != nil {
			t.Error(err)
		}
	}
	previous.documentText(t, document)
}
