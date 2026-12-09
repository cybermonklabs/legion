package collect

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// nativeGitHubReads is every GitHub read of a collection now that the capacity facts come from the
// bundle that ci-reading.py writes, each written as raw.Routes writes a route: the repository's
// name, the walk of a base branch and the pull requests GitHub lists of each of its commits, each
// pull request and its timeline, the merge_group and pull_request runs of the inputs' reach, and
// the merge queue's rules, ruleset and history. A read of any other route is a capacity read: a
// pull request listing, the all-event runs listing, a run read alone, a run's jobs, a ref's
// activity, a head's check runs, a pull request's commits, the workflow list, a reviewer's
// permission, a file's contents, a job's log or a check run's annotations.
var nativeGitHubReads = []string{
	"/repos/{owner}/{repo}",
	"/repos/{owner}/{repo}/commits?sha={branch}&since={time}",
	"/repos/{owner}/{repo}/commits/{sha}/pulls",
	"/repos/{owner}/{repo}/pulls/{number}",
	"/repos/{owner}/{repo}/issues/{number}/timeline",
	"/repos/{owner}/{repo}/actions/runs?event=merge_group&created={range}",
	"/repos/{owner}/{repo}/actions/runs?event=pull_request&created={range}",
	"/repos/{owner}/{repo}/rules/branches/{branch}",
	"/repos/{owner}/{repo}/rulesets/{id}",
	"/repos/{owner}/{repo}/rulesets/{id}/history",
	"/repos/{owner}/{repo}/rulesets/{id}/history/{version}",
}

// nativeRead says whether a request the collector sent is one of nativeGitHubReads: its path is
// the route's, each part the route writes in braces standing for one part of the path
// (matchingPath), and it carries each query the route names, with the value the route gives where
// it gives one. It may carry a query the route does not name, as a page size. A runs listing with
// no event, or one of another event, is none of them.
func nativeRead(sent request) bool {
	asked, err := url.ParseQuery(sent.query)
	if err != nil {
		return false
	}
	for _, route := range nativeGitHubReads {
		path, query, _ := strings.Cut(route, "?")
		if !matchingPath(path, sent.path) {
			continue
		}
		named, err := url.ParseQuery(query)
		if err != nil {
			return false
		}
		matches := true
		for name, values := range named {
			held := asked[name]
			if len(held) == 0 || (!strings.HasPrefix(values[0], "{") && held[0] != values[0]) {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// heldCapacityFacts is each capacity fact a repository of raw.ReadCapacity holds, by name: none of
// them is the pull requests or the timelines the window read of it, which ReadCapacity names every
// repository of the window with.
func heldCapacityFacts(r *raw.CapacityRepository) []string {
	var held []string
	for _, fact := range []struct {
		name  string
		count int
	}{
		{"census", len(r.Census)}, {"runs", len(r.Runs)}, {"jobs", len(r.Jobs)}, {"check runs", len(r.CheckRuns)},
		{"commits", len(r.Commits)}, {"permissions", len(r.Permissions)}, {"activity", len(r.Activity)},
		{"workflows", len(r.Workflows)}, {"sources", len(r.Sources)}, {"checkout logs", len(r.CheckoutLogs)},
		{"cancel logs", len(r.CancelLogs)}, {"cancel diagnostics", len(r.CancelDiagnostics)},
		{"traced runs", len(r.TracedRuns)}, {"traced jobs", len(r.TracedJobs)},
	} {
		if fact.count != 0 {
			held = append(held, fact.name)
		}
	}
	if r.Coverage != nil {
		held = append(held, "coverage")
	}
	if r.Inventory != nil {
		held = append(held, "inventory")
	}
	if r.DefaultBranch != "" {
		held = append(held, "repository.json's default branch")
	}
	slices.Sort(held)
	return held
}

// A collection of the native configuration reads a window whose pull requests lie in two
// repositories of two owners, each read with the token of its own owner, and keeps what a
// collection kept before there were capacity facts. It sends GitHub no read but a native one:
// no pull request listing, no all-event runs listing, no run read alone by its id and none of
// the other capacity reads, though the fake GitHub answers an all-event listing of the other
// owner's repository as it answers that repository's event listings (serveOther). It writes no
// capacity file, and the raw directory holds no capacity fact and no census or discovery scope.
// The window built from it holds both repositories, acme/repo-1's #10, #20 and #77, other/repo-2's
// one pull request and ACME-1, and the capacity input built from that directory and that window
// names no population: its discovery is not collected, for the one reason that no census
// repository was collected, with no repository, page or candidate of its own.
func TestNoCapacityNetworkCallerRemains(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f := newFixtureOf(t, out, "other/repo-2")
	f.cfg.GitHubTokens = map[string]string{"acme": f.tokens["acme"], "other": f.tokens["other"]}
	collected, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	read := map[string]bool{}
	for _, sent := range f.github.all() {
		if !nativeRead(sent) {
			t.Errorf("the collection sent GitHub %s %s?%s, which is no native collection read: a collection reads no capacity fact",
				sent.method, sent.path, sent.query)
		}
		for _, repo := range []string{"acme/repo-1", "other/repo-2"} {
			if sent.path == "/repos/"+repo || strings.HasPrefix(sent.path, "/repos/"+repo+"/") {
				read[repo] = true
			}
		}
	}
	if !read["acme/repo-1"] || !read["other/repo-2"] {
		t.Fatalf("the collection read %v of GitHub, want both acme/repo-1 and other/repo-2: the reads of a repository it did not read "+
			"prove nothing", slices.Sorted(maps.Keys(read)))
	}

	for name := range collected.Files {
		if strings.HasPrefix(name, raw.RawCapacityDir+"/") {
			t.Errorf("the collection wrote %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(out, raw.RawCapacityDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the raw directory holds %s/ (stat: %v), want no capacity directory at all", raw.RawCapacityDir, err)
	}

	facts, err := raw.ReadCapacity(out)
	if err != nil {
		t.Fatalf("raw.ReadCapacity: %v", err)
	}
	for name := range facts.Manifest.Files {
		if strings.HasPrefix(name, raw.RawCapacityDir+"/") {
			t.Errorf("%s names the capacity file %s", raw.RawManifestFile, name)
		}
	}
	if facts.Manifest.CensusRepository != "" || len(facts.Manifest.OccupancyRepositories) != 0 || facts.DiscoveryScope != nil ||
		facts.DiscoveryPresent || len(facts.DiscoveryProblems) != 0 {
		t.Errorf("the raw directory names the census repository %q, the occupancy repositories %+v, the discovery scope %+v "+
			"(present %t) and the discovery problems %+v, want none of them", facts.Manifest.CensusRepository,
			facts.Manifest.OccupancyRepositories, facts.DiscoveryScope, facts.DiscoveryPresent, facts.DiscoveryProblems)
	}
	pulls := map[string][]int{"acme/repo-1": {10, 20, 77}, "other/repo-2": {fixtureOtherPull}}
	if got := slices.Sorted(maps.Keys(facts.Repositories)); !slices.Equal(got, slices.Sorted(maps.Keys(pulls))) {
		t.Errorf("raw.ReadCapacity names the repositories %v, want the window's %v", got, slices.Sorted(maps.Keys(pulls)))
	}
	for repo, r := range facts.Repositories {
		if r == nil {
			t.Errorf("raw.ReadCapacity names %s with no facts at all", repo)
			continue
		}
		if held := heldCapacityFacts(r); len(held) != 0 {
			t.Errorf("%s holds the capacity facts %v, want none", repo, held)
		}
		if got := slices.Sorted(maps.Keys(r.Pulls)); !slices.Equal(got, pulls[repo]) {
			t.Errorf("raw.ReadCapacity gives %s the pull requests %v, want the window's %v", repo, got, pulls[repo])
		}
	}

	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build: %v", err)
	}
	numbers := func(repo string) []int {
		var held []int
		if r := w.Repositories[repo]; r != nil {
			for _, pull := range r.PullRequests {
				held = append(held, pull.Number)
			}
		}
		slices.Sort(held)
		return held
	}
	if got := slices.Sorted(maps.Keys(w.Repositories)); !slices.Equal(got, []string{"acme/repo-1", "other/repo-2"}) ||
		!slices.Equal(numbers("acme/repo-1"), pulls["acme/repo-1"]) || !slices.Equal(numbers("other/repo-2"), pulls["other/repo-2"]) ||
		w.Issues["ACME-1"] == nil {
		t.Fatalf("the window holds the repositories %v, acme/repo-1's pull requests %v and other/repo-2's %v, want both "+
			"repositories with %v and %v, and ACME-1", got, numbers("acme/repo-1"), numbers("other/repo-2"),
			pulls["acme/repo-1"], pulls["other/repo-2"])
	}
	windowDigest, _, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
	if err != nil {
		t.Fatalf("window.Write: %v", err)
	}
	input, err := capacity.BuildInputs(facts, w, windowDigest)
	if err != nil {
		t.Fatalf("capacity.BuildInputs: %v", err)
	}
	none := &capacity.PullRequestDiscovery{
		Status:       capacity.DiscoveryNotCollected,
		Repositories: []string{},
		Pages:        []capacity.DiscoveryPage{},
		Candidates:   []capacity.DiscoveryCandidate{},
		Reasons:      []capacity.DiscoveryReason{{Code: "census_repository_not_collected", Source: raw.RawManifestFile}},
	}
	if input.CensusRepository != "" || len(input.OccupancyRepositories) != 0 || !reflect.DeepEqual(input.PullRequestDiscovery, none) {
		t.Errorf("the capacity input names the census repository %q, the occupancy repositories %+v and the discovery %+v, "+
			"want none, none and %+v", input.CensusRepository, input.OccupancyRepositories, input.PullRequestDiscovery, none)
	}
}
