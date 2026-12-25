//go:build twobuild

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The previous release serves beside this tree's migrations while a release rolls, and it serves
// them alone after a rollback.
func TestThePreviousReleaseServesTheSchemaOfThisTree(t *testing.T) {
	began := time.Now()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPairOn(t, storetest.Open(t)), build: build}
	t.Logf("this tree's schema is there after %s", time.Since(began))
	previous := b.startPrevious(t, nil)
	waitReadyz(t, previous)
	t.Logf("the build of %s is ready after %s", shortCommit(build.commit), time.Since(began))
	const project = "PREV"
	previous.createProject(t, project, "Written by the previous release")
	issue, _ := previous.createIssueIn(t, project, "Written by the previous release", "It writes a document too.")
	for _, page := range []string{
		"/", "/api/v1/projects", "/api/v1/issues?project=" + project, "/api/v1/issues/" + issue,
		"/api/v1/search?q=release", "/api/v1/inbox", "/api/v1/priorities",
	} {
		previous.call(t, http.MethodGet, page, "", http.StatusOK)
	}
	t.Logf("the reads and the writes are done after %s", time.Since(began))
}
