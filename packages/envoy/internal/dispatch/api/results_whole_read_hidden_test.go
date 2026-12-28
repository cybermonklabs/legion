package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAResultsReadAsksAWholeReadOfAHeadItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const number = 100
	fake := newCheckRunsFake()
	fake.record = newListenerCIRig(t)
	options := resultsGitHubOptions(t, map[string]bool{standingRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.serve))
	options.stagedCI, options.ciRecords = true, fake.record.reader
	f := newAccessFixture(t, options)
	visible, hidden := f.project(t, "WHOLOPEN"), f.project(t, "WHOLHIDE")
	seedExec(t, f.database, "open the repository to the visible project", `update projects set default_repo = $1 where key = 'WHOLOPEN'`, standingRepo)
	seedMember(t, f.database, f.deps, accessRestricted, "restricted", "WHOLOPEN")
	uploadDocument(t, f.handler, "/api/v1/issues/"+visible, "verification.md", ciCheckBlock("c1", ciCheckKept))
	f.makePrivate(t, "WHOLHIDE")
	writeHead(t, f.database, standingRepo, number, headCommit, "open", visible)
	seedExec(t, f.database, "link the pull request from the hidden issue", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		hidden, "https://github.com/"+standingRepo+"/pull/100")
	if err := f.database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	fake.set(headCommit, completedRun(31, ciCheckRun, "success"))

	reader := store.WithViewer(t.Context(), store.Viewer{Person: accessRestricted, Sees: []string{"WHOLOPEN"}})
	asReader, err := storetest.Request(t, f.database).Pool.Exec(reader,
		`update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = $2`, standingRepo, number)
	if err != nil || asReader.RowsAffected() != 0 {
		t.Fatalf("control, the write as the reader reached %d heads, %v; want none", asReader.RowsAffected(), err)
	}
	for _, path := range []string{"/api/v1/issues/" + visible + "/results", "/api/v2/issues/" + visible + "/checks"} {
		seedExec(t, f.database, "clear the request", `update pull_request_heads set ci_read_whole_sha = null where repo = $1 and number = $2`, standingRepo, number)
		response := f.send(t, http.MethodGet, path, nil, accessRestricted)
		requireTaken(t, "read the check as the limited member", response, http.StatusOK)
		if strings.Contains(response.Body.String(), hidden) {
			t.Errorf("%s names the hidden issue that claims the pull request: %s", path, response.Body)
		}
		if asked := ciReadWholeSHA(t, f.database, standingRepo, number); asked != headCommit {
			t.Errorf("%s asks a whole read of %q, want %s: %s", path, asked, headCommit, response.Body)
		}
	}
}
