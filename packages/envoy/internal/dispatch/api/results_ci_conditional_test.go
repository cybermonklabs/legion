package api

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

func TestTheSecondCheckRunReadOfAnUnchangedHeadIsANotModified(t *testing.T) {
	t.Parallel()
	const head = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	const etag = `"check-runs-1"`
	var mu sync.Mutex
	var ok, notModified int
	checkRuns := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			notModified++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		ok++
		_, _ = fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"id":81,"name":"go-checks","head_sha":%q,"status":"completed","conclusion":"success"}]}`, head)
	}
	_, _, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", handler: checkRuns})

	names := map[string]struct{}{"go-checks": {}}
	for i := range 2 {
		read := served.readCIRuns(t.Context(), delivery.NewestHead{Repo: "acme/widgets", HeadSHA: head}, names)
		if read.err != nil {
			t.Fatalf("check-run read %d: %v", i+1, read.err)
		}
		if run := read.byID[81]; run == nil || run.name != "go-checks" {
			t.Fatalf("check-run read %d answered %+v, want go-checks run 81", i+1, read.byID)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("GitHub's answers to two check-run reads of an unchanged head: %d 200, %d 304", ok, notModified)
	if ok != 1 || notModified != 1 {
		t.Fatalf("GitHub answered two check-run reads of an unchanged head %d times 200 and %d times 304, want once each", ok, notModified)
	}
}
