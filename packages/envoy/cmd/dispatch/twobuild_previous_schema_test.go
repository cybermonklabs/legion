//go:build twobuild

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// The previous release serves beside this tree's migrations while a release rolls, and it serves
// them alone after a rollback.
func TestThePreviousReleaseServesTheSchemaOfThisTree(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPair(t), build: build}
	facts.DropHandWrittenRows(t, b.database.Pool)
	previous := b.startPrevious(t, nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the previous release's output:\n%s", previous.Output.String())
		}
	})
	waitReadyz(t, previous)
	t.Logf("the build of %s is ready", shortCommit(build.commit))
	issue, document := seedThroughTheEarlierBuild(t, previous, b.databaseURL(t))
	previous.call(t, http.MethodPost, "/api/v2/priorities", `{"id":"prev","title":"Written by the previous release"}`, http.StatusCreated)
	for _, page := range []string{
		"/",
		"/api/v1/inbox",
		"/api/v1/broadcasts",
		"/api/v1/priorities",
		"/api/v1/projects",
		"/api/v1/projects/" + seedProject + "/artifacts",
		"/api/v1/issues?project=" + seedProject,
		"/api/v1/issues/" + issue,
		"/api/v1/issues/" + issue + "/comments",
		"/api/v1/issues/" + issue + "/asks",
		"/api/v1/issues/" + issue + "/artifacts",
		"/api/v1/artifacts/" + document,
		"/api/v1/search?q=upgrade",
		"/api/v2/issues?project=" + seedProject,
	} {
		if _, err := previous.tryCall(http.MethodGet, page, "", http.StatusOK); err != nil {
			t.Error(err)
		}
	}
	previous.editWhatItRead(t, document, "The first block of this document.", "The previous release edits the text that it read.")
}

func (p *dispatchProcess) editWhatItRead(t *testing.T, document, find, with string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", jsonBody(t, map[string]any{
		"ops":          []map[string]string{{"op": "replace", "find": find, "with": with}},
		"precondition": map[string]string{"document": p.documentToken(t, document)},
	}), http.StatusOK)
	if text := p.documentText(t, document); !strings.Contains(text, with) {
		t.Errorf("the edit %q is not in the text that its server reads:\n%s", with, text)
	}
}
