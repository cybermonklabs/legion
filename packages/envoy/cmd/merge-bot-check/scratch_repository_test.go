package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// github-stack writes to the repository it names, so it refuses cybermonklabs/legion, in any letter
// case, and a --repo left to its default, before it sends any request.
func TestScratchRepositoryRefusesProductionBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()
	for _, args := range [][]string{nil, {"--repo", "cybermonklabs/legion"}, {"--repo", "CyberMonkLabs/Legion"}} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"github-stack", "--github-api", server.URL}, args...), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "github-stack requires --repo naming a scratch repository") {
			t.Errorf("args %v: exit %d, want 2: %s%s", args, code, &stdout, &stderr)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the refused runs sent %d requests", n)
	}
}

// GitHub answers a renamed repository's old name with the repository it now names, and re-sends a
// write there, so the run judges the repository by the name and id GitHub answers before any other
// request, and refuses to follow any write GitHub redirects. GitHub leaves the rules of a ruleset
// that is not active out of main's, so a disabled or evaluate-only ruleset leaves main without the
// route's rules, and the run refuses before its first write.
func TestScratchRepositoryLiveGuardsTheRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*stackStandIn)
		message string
		// repoOnly needs the refusal to follow the read of the repository and no other request.
		repoOnly bool
	}{
		{"an old name that resolves to legion", func(s *stackStandIn) { s.fullName, s.repoID = productionRepo, productionRepoID }, "the production repository is refused", true},
		{"legion's id under another name", func(s *stackStandIn) { s.repoID = productionRepoID }, "is cybermonklabs/legion on GitHub (acme/spike, id 1146927990)", true},
		{"a name GitHub answers as another repository", func(s *stackStandIn) { s.fullName = "acme/renamed" }, "GitHub answers acme/spike as acme/renamed", true},
		{"a default branch other than main", func(s *stackStandIn) { s.defaultBranch = "trunk" }, `default branch must be main, not "trunk"`, true},
		{"a disabled ruleset", func(s *stackStandIn) { s.enforcement = "disabled" }, "main's rules do not require linear history", false},
		{"an evaluate-only ruleset", func(s *stackStandIn) { s.enforcement = "evaluate" }, "main's rules do not require merge-bot from App 5341240", false},
		{"a write GitHub redirects", func(s *stackStandIn) { s.redirectWrite = true }, "refusing GitHub's redirect of a write", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			tc.set(s)
			code, out, replay := runStackAgainst(t, s)
			writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
			wantWrites := 0
			if s.redirectWrite {
				wantWrites = 1 // the write GitHub answered 307, never sent on
			}
			if code != 3 || replay != 3 || len(writes) != wantWrites || s.legionHits != 0 || len(s.prs) != 0 || !strings.Contains(out, tc.message) {
				t.Fatalf("live exit %d, replay exit %d, writes %v, %d requests reaching legion, %d pull requests; want UNKNOWN naming %q: %s", code, replay, writes, s.legionHits, len(s.prs), tc.message, out)
			}
			if tc.repoOnly && !slices.Equal(s.requests, []string{"GET /repos/acme/spike"}) {
				t.Errorf("requests %v, want only the read of the repository", s.requests)
			}
		})
	}
}
