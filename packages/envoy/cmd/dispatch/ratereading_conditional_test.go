package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type rateRequest struct {
	path, ifNoneMatch, etag string
	status                  int
}

type revalidatingRateGitHub struct {
	github *rateReadingGitHub
	mu     sync.Mutex
	seen   []rateRequest
}

func (g *revalidatingRateGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/rate_limit" && !strings.HasSuffix(r.URL.Path, "/actions/workflows") {
		g.github.serve(w, r)
		return
	}
	answered := httptest.NewRecorder()
	g.github.serve(answered, r)
	digest := sha256.Sum256(answered.Body.Bytes())
	request := rateRequest{
		path: r.URL.Path, ifNoneMatch: r.Header.Get("If-None-Match"),
		etag: `"` + hex.EncodeToString(digest[:8]) + `"`, status: answered.Code,
	}
	for name, values := range answered.Header() {
		w.Header()[name] = values
	}
	w.Header().Set("ETag", request.etag)
	if answered.Code == http.StatusOK && request.ifNoneMatch == request.etag {
		request.status = http.StatusNotModified
	}
	g.mu.Lock()
	g.seen = append(g.seen, request)
	g.mu.Unlock()
	if request.status == http.StatusNotModified {
		w.Header().Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(answered.Code)
	_, _ = w.Write(answered.Body.Bytes())
}

func (g *revalidatingRateGitHub) requests(path string) []rateRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	var matched []rateRequest
	for _, request := range g.seen {
		if request.path == path {
			matched = append(matched, request)
		}
	}
	return matched
}

func TestTheRateReadingsCoreReadIsConditional(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	github := &rateReadingGitHub{
		t: t, coreReset: start.Add(time.Hour).Unix(), graphQLReset: start.Add(time.Hour).Unix(),
		installations: []rateInstallation{{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 11, coreLimit: 5000, graphQLLimit: 5000}},
		tokens:        map[string]int64{}, repositoryListings: map[int64]int{}, tokenCalls: map[int64]int{},
	}
	fake := &revalidatingRateGitHub{github: github}
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.serve})
	var written logtest.Buffer
	lines := readPasses(t, rateReadingClient(t, base), &written, &steppedClock{at: start, passes: 2, between: func(int) {
		github.change(func(installations []rateInstallation) []rateInstallation {
			installations[0].coreUsed = 12
			return installations
		})
	}})

	workflows := fake.requests("/repos/acme/widgets/actions/workflows")
	var ok, notModified int
	for _, request := range workflows {
		switch request.status {
		case http.StatusOK:
			ok++
		case http.StatusNotModified:
			notModified++
		}
	}
	t.Logf("GitHub's answers to the rate reading's core read over two passes: %d 200, %d 304", ok, notModified)
	if len(workflows) != 2 || workflows[0].ifNoneMatch != "" || workflows[0].status != http.StatusOK ||
		workflows[1].ifNoneMatch != workflows[0].etag || workflows[1].status != http.StatusNotModified {
		t.Fatalf("the core reads were %+v, want the first with no If-None-Match answered 200 and the second with its ETag answered 304", workflows)
	}
	rateLimits := fake.requests("/rate_limit")
	if len(rateLimits) != 2 {
		t.Fatalf("GitHub was asked GET /rate_limit %d times over two passes, want once a pass: %+v", len(rateLimits), rateLimits)
	}
	for i, request := range rateLimits {
		if request.ifNoneMatch != "" {
			t.Errorf("pass %d's GET /rate_limit sent If-None-Match %q, want none", i+1, request.ifNoneMatch)
		}
	}
	if len(lines) != 2 || lines[0]["core_used"] != float64(11) || lines[1]["core_used"] != float64(12) {
		t.Fatalf("the two passes logged %v, want core_used 11 and then 12, the 304's own counter:\n%s", lines, written.String())
	}
}
