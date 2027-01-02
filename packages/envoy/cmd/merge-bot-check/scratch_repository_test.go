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

func TestScratchRepositoryRefusesProductionBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()
	widgets := githubStackTarget{AppID: 903, CheckName: "queue approval", CIAppID: 904, WindowAppID: 905, WindowCheck: "queue window", MainRef: "trunk", ProductionRepo: "acme/widgets"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		// A run with no --repo is refused by the repository flag itself, before github-stack reads
		// anything: the command has no default repository.
		{standTarget.flags(), "--repo must name owner/repository"},
		{append([]string{"--repo", "cybermonklabs/legion"}, standTarget.flags()...), "not the production repository cybermonklabs/legion"},
		{append([]string{"--repo", "CyberMonkLabs/Legion"}, standTarget.flags()...), "not the production repository cybermonklabs/legion"},
		{append([]string{"--repo", "ACME/Widgets"}, widgets.flags()...), "not the production repository acme/widgets"},
		{[]string{"--repo", "acme/spike", "--merge-bot-app-id", "903", "--merge-bot-check", "queue approval", "--main-ref", "trunk"}, "--production-repo must name the operator's production repository"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"github-stack", "--github-api", server.URL}, tc.args...), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("args %v: exit %d, want 2 naming %q: %s%s", tc.args, code, tc.want, &stdout, &stderr)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the refused runs sent %d requests", n)
	}
}

func TestScratchRepositoryLiveGuardsTheRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		set      func(*stackStandIn)
		message  string
		repoOnly bool
	}{
		{"an old name that resolves to legion", func(s *stackStandIn) { s.fullName, s.repoID = standTarget.ProductionRepo, standProductionID }, "the production repository is refused", true},
		{"legion's id under another name", func(s *stackStandIn) { s.repoID = standProductionID }, "is cybermonklabs/legion on GitHub (acme/spike, id 1146927990)", true},
		{"another operator's production id under another name", func(s *stackStandIn) {
			s.target = githubStackTarget{AppID: 903, CheckName: "queue approval", CIAppID: 904, WindowAppID: 905, WindowCheck: "queue window", MainRef: "trunk", ProductionRepo: "acme/widgets"}
			s.productionID, s.repoID = 7700, 7700
		}, "is acme/widgets on GitHub (acme/spike, id 7700)", true},
		{"a production repository the token cannot see, named by its scratch name", func(s *stackStandIn) {
			s.productionID, s.fullName = 0, standTarget.ProductionRepo
		}, "the production repository is refused", true},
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
				wantWrites = 1
			}
			if code != 3 || replay != 3 || len(writes) != wantWrites || s.legionHits != 0 || len(s.prs) != 0 || !strings.Contains(out, tc.message) {
				t.Fatalf("live exit %d, replay exit %d, writes %v, %d requests reaching legion, %d pull requests; want UNKNOWN naming %q: %s", code, replay, writes, s.legionHits, len(s.prs), tc.message, out)
			}
			if want := []string{"GET /repos/" + s.target.ProductionRepo, "GET /repos/acme/spike"}; tc.repoOnly && !slices.Equal(s.requests, want) {
				t.Errorf("requests %v, want only the reads of the production and scratch repositories %v", s.requests, want)
			}
		})
	}
}
