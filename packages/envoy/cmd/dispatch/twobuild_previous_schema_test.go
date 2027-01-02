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
		"/api/v2/broadcasts",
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
	previous.documentText(t, document)
	requireThePreviousReleaseReadsTheMergeQueue(t, b)
}

func requireThePreviousReleaseReadsTheMergeQueue(t *testing.T, b *twoBuilds) {
	t.Helper()
	const repo = "acme/widgets"
	if _, err := b.database.Pool.Exec(t.Context(), `
		with read as (
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, github_readiness_complete_at)
			values ($1, 'main', 'base', '{merge-window}', now(), now()) returning repo, read_at
		)
		insert into merge_bot_queue_reads (repo, read_at, groups, entries) select repo, read_at, '[]',
			'[{"number": 7, "head": "head-7", "group": "group-7", "position": 1, "state": "AWAITING_CHECKS"},
			  {"number": 8, "head": "head-8", "position": 2, "state": "QUEUED", "against_held": true}]' from read`, repo); err != nil {
		t.Fatal(err)
	}
	binary := b.build.executable()
	output, err := runTwoBuildCommand(t, binary, dispatchCommand(t, binary.path, map[string]string{
		"DATABASE_URL":                     b.databaseURL(t),
		"DISPATCH_MERGE_WINDOW_REPOS":      repo,
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": repo + "=1",
	}, "merge-window-tail", repo))
	if err != nil {
		t.Fatalf("the previous release's merge-window-tail: %v\n%s", err, output)
	}
	for _, want := range []string{
		"place 1: #7 at head-7 (AWAITING_CHECKS), merge group group-7",
		"place 2: #8 at head-8 (QUEUED), put in against a held verdict",
	} {
		if !strings.Contains(string(output), want) {
			t.Errorf("the previous release's merge-window-tail lacks %q:\n%s", want, output)
		}
	}
}
