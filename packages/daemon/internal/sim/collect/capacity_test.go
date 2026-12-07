package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func (f *fixture) allRuns() string {
	var runs []json.RawMessage
	for _, event := range []string{"merge_group", "pull_request"} {
		var page struct {
			Runs []json.RawMessage `json:"workflow_runs"`
		}
		if err := json.Unmarshal([]byte(f.runs(event)), &page); err != nil {
			panic(err)
		}
		runs = append(runs, page.Runs...)
	}
	body, err := json.Marshal(struct {
		Total int               `json:"total_count"`
		Runs  []json.RawMessage `json:"workflow_runs"`
	}{len(runs), runs})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// The shared fake serves empty, successfully read capacity listings unless a
// test supplies evidence, and the all-event runs listing of acme/repo-1 as the
// union of its two event listings, to a collection that names a census
// repository alone (serveGitHub). A missing immutable contents file is a real
// 404, not an empty source file, and the collector must retain that distinction.
func (f *fixture) serveCapacity(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == "/repos/acme/repo-1/actions/runs" && r.URL.Query().Get("event") == "":
		fmt.Fprint(w, f.allRuns())
	case strings.HasSuffix(p, "/pulls") && strings.Count(p, "/") == 4, strings.HasSuffix(p, "/activity"), strings.HasSuffix(p, "/commits") && strings.Contains(p, "/pulls/"):
		fmt.Fprint(w, `[]`)
	case strings.HasSuffix(p, "/jobs"):
		fmt.Fprint(w, `{"total_count":0,"jobs":[]}`)
	case strings.HasSuffix(p, "/check-runs"):
		fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
	case strings.HasSuffix(p, "/actions/workflows"):
		fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case strings.Contains(p, "/contents/"):
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case strings.Contains(p, "/actions/jobs/") && strings.HasSuffix(p, "/logs"):
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	default:
		return false
	}
	return true
}

// capacityOnly says whether a request is one a collection sends for the capacity facts alone,
// which a collection that names no census repository never sends: the all-event runs listing,
// a run's jobs, a job's log, the workflow list, a repository's whole pull request listing (by
// its name or its numeric id), a pull request's commits, a head's check runs, a check run's
// annotations, a branch's activity, a reviewer's permission and a file's contents. The event
// listings of runs, a pull request, its timeline and the walk's reads of a base branch are a
// collection's own.
func capacityOnly(sent request) bool {
	p := sent.path
	query, err := url.ParseQuery(sent.query)
	switch {
	case strings.HasSuffix(p, "/actions/runs"):
		return err != nil || query.Get("event") == ""
	case strings.HasSuffix(p, "/pulls"):
		return strings.Count(p, "/") == 4 || strings.HasPrefix(p, "/repositories/")
	}
	return strings.Contains(p, "/actions/runs/") && strings.HasSuffix(p, "/jobs") || strings.Contains(p, "/actions/jobs/") ||
		strings.HasSuffix(p, "/actions/workflows") || strings.Contains(p, "/pulls/") && strings.HasSuffix(p, "/commits") ||
		strings.HasSuffix(p, "/check-runs") || strings.Contains(p, "/check-runs/") && strings.HasSuffix(p, "/annotations") ||
		strings.HasSuffix(p, "/activity") || strings.Contains(p, "/collaborators/") || strings.Contains(p, "/contents/")
}

func censusPull(f *fixture, number int, state, closed, merged, updated string) string {
	nullable := func(s string) string {
		if s == "" {
			return "null"
		}
		return strconv.Quote(s)
	}
	return fmt.Sprintf(`{"number":%d,"state":%q,"draft":false,"user":{"login":"person-1"},`+
		`"head":{"ref":"unattributed-%d","sha":%q,"repo":{"full_name":"acme/repo-1"}},`+
		`"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1"}},`+
		`"created_at":"2001-03-05T09:10:00Z","updated_at":%q,"closed_at":%s,"merged_at":%s,"merge_commit_sha":null}`,
		number, state, number, f.head20, f.base2, updated, nullable(closed), nullable(merged))
}

func TestACollectionReadsEveryPullRequestIntoTheBaseBranch(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := "complete historical discovery"
		if partial {
			name = "missing inventory page"
		}
		t.Run(name, func(t *testing.T) {
			// acme/repo-1 is the census repository. other/repo-2 is a background repository whose
			// pull request, named by ACME-2 of the window's own project, has the number of one of
			// the census repository's own, and third/repo-3, named by ACME-3, is skipped.
			f := newFixtureOf(t, filepath.Join(t.TempDir(), "raw"), "other/repo-2", "third/repo-3")
			f.cfg.GitHubTokens = map[string]string{"acme": f.tokens["acme"], "other": f.tokens["other"]}
			f.cfg.SkipRepositories = []string{"third/repo-3"}
			f.cfg.CensusRepository = "acme/repo-1"
			f.cfg.Now = func() time.Time { return at(t, "2001-03-06T00:00:00Z") }
			retargeted := strings.NewReplacer(
				`"ref":"main"`, `"ref":"elsewhere"`,
				`"created_at":"2001-03-05T09:10:00Z"`, `"created_at":"2001-03-02T09:10:00Z"`,
			).Replace(censusPull(f, 44, "open", "", "", "2001-03-05T14:00:00Z"))
			quiet := strings.NewReplacer(
				`"ref":"main"`, `"ref":"elsewhere"`,
				`"created_at":"2001-03-05T09:10:00Z"`, `"created_at":"2001-03-01T09:10:00Z"`,
			).Replace(censusPull(f, 45, "open", "", "", "2001-03-04T08:00:00Z"))
			numericPulls := "/repositories/" + fixtureRepositoryID + "/pulls"
			numericPage := numericPulls + "?state=all&sort=created&direction=asc&per_page=100&page=2"
			f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/repos/acme/repo-1/actions/runs" {
					// The candidate's old run exists, but not in any requested reach.
					from, to, held := strings.Cut(r.URL.Query().Get("created"), "..")
					first, firstErr := time.Parse(time.RFC3339, from)
					last, lastErr := time.Parse(time.RFC3339, to)
					old := at(t, "2001-03-05T08:30:00Z")
					if held && firstErr == nil && lastErr == nil && !old.Before(first) && !old.After(last) {
						fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":9400,"name":"CI","event":"pull_request","head_branch":"unattributed-44","head_sha":%q,"status":"completed","conclusion":"success","run_attempt":1,"created_at":"2001-03-05T08:30:00Z","run_started_at":"2001-03-05T08:30:00Z","updated_at":"2001-03-05T08:35:00Z","pull_requests":[{"number":44}]}]}`, f.head20)
						return true
					}
					return false
				}
				// GitHub's Link names the inventory's later page by the repository's numeric
				// id, not by the owner and name the collector asked for.
				if r.URL.Path == "/repos/acme/repo-1/pulls" || r.URL.Path == numericPulls {
					q := r.URL.Query()
					if q.Get("state") != "all" || q.Get("per_page") != "100" {
						t.Errorf("census query = %v", q)
					}
					if q.Get("base") != "" {
						if q.Get("base") != "main" || q.Get("sort") != "updated" || q.Get("direction") != "desc" || r.URL.Path != "/repos/acme/repo-1/pulls" {
							t.Errorf("base census query = %s?%v", r.URL.Path, q)
						}
						fmt.Fprintf(w, "[%s,%s,%s,%s]", censusPull(f, 41, "closed", "2001-03-05T12:10:00Z", "2001-03-05T12:10:00Z", fixtureTo),
							censusPull(f, 42, "closed", "2001-03-05T12:20:00Z", "", fixtureTo), censusPull(f, 43, "open", "", "", fixtureTo),
							censusPull(f, fixtureOtherPull, "open", "", "", fixtureTo))
					} else {
						if q.Get("sort") != "created" || q.Get("direction") != "asc" {
							t.Errorf("inventory query = %v", q)
						}
						if q.Get("page") == "2" {
							if r.URL.Path != numericPulls {
								t.Errorf("inventory page 2 was read at %s, not at the page GitHub's Link named", r.URL.Path)
							}
							if partial {
								http.Error(w, "inventory page is unavailable", http.StatusServiceUnavailable)
								return true
							}
							fmt.Fprintf(w, "[%s]", retargeted)
						} else {
							if r.URL.Path != "/repos/acme/repo-1/pulls" {
								t.Errorf("inventory page 1 was read at %s", r.URL.Path)
							}
							w.Header().Set("Link", "<"+f.cfg.GitHubAPI+numericPage+">; rel=\"next\"")
							fmt.Fprintf(w, "[%s]", quiet)
						}
					}
					return true
				}
				// GitHub's default filter=latest serves only the newest check run of each
				// name; the earlier ci-ok report of the head is served under filter=all alone.
				if r.URL.Path == "/repos/acme/repo-1/commits/"+f.head20+"/check-runs" {
					report := func(id int, conclusion, started, completed string) string {
						return fmt.Sprintf(`{"id":%d,"name":"ci-ok","head_sha":%q,"status":"completed","conclusion":%q,`+
							`"started_at":%q,"completed_at":%q,"app":{"id":15368,"slug":"github-actions"}}`, id, f.head20, conclusion, started, completed)
					}
					newer := report(4411, "success", "2001-03-05T11:00:00Z", "2001-03-05T11:05:00Z")
					if r.URL.Query().Get("filter") == "all" {
						fmt.Fprintf(w, `{"total_count":2,"check_runs":[%s,%s]}`, newer, report(4410, "failure", "2001-03-05T10:00:00Z", "2001-03-05T10:05:00Z"))
					} else {
						fmt.Fprintf(w, `{"total_count":1,"check_runs":[%s]}`, newer)
					}
					return true
				}
				if r.URL.Path == "/repos/acme/repo-1/issues/44/timeline" {
					fmt.Fprintf(w, `[{"event":"committed","sha":%q,"committer":{"date":"2001-03-05T08:00:00Z"}},{"event":"reviewed","id":4401,"submitted_at":"2001-03-05T10:15:00Z","state":"approved","commit_id":%q,"user":{"login":"person-1","type":"User"}},{"event":"base_ref_changed","id":4402,"created_at":"2001-03-05T14:00:00Z","actor":{"login":"person-1","type":"User"}}]`, f.head20, f.head20)
					return true
				}
				if r.URL.Path == "/repos/acme/repo-1/collaborators/person-1/permission" {
					fmt.Fprint(w, `{"permission":"write","role_name":"write","user":{"login":"person-1","id":1,"type":"User"}}`)
					return true
				}
				if r.URL.Path == "/repos/acme/repo-1/rules/branches/elsewhere" {
					fmt.Fprint(w, `[]`)
					return true
				}
				for _, n := range []int{fixtureOtherPull, 41, 42, 43, 45} {
					if r.URL.Path == fmt.Sprintf("/repos/acme/repo-1/issues/%d/timeline", n) {
						fmt.Fprint(w, `[]`)
						return true
					}
				}
				return false
			}
			_, err := Collect(context.Background(), f.cfg)
			if partial {
				if err == nil {
					t.Fatal("a missing inventory page produced an accepted collection")
				}
				if _, err := raw.ReadCapacity(f.cfg.Out); err == nil {
					t.Fatal("an incomplete discovery passed as a completed capacity input")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// The census repository is fixed at the collection's start: a resume may neither
			// drop it nor name another.
			for _, census := range []string{"", "other/repo-2"} {
				changed := f.cfg
				changed.Resume, changed.CensusRepository = true, census
				if _, err := Collect(context.Background(), changed); err == nil || !strings.Contains(err.Error(), "censusRepository") {
					t.Fatalf("a resume changed the census repository to %q: %v", census, err)
				}
			}
			for _, request := range f.github.all() {
				if request.path == "/repos/other/repo-2/pulls" {
					t.Errorf("a background repository was listed for discovery: %s?%s", request.path, request.query)
				}
			}
			facts, err := raw.ReadCapacity(f.cfg.Out)
			if err != nil {
				t.Fatal(err)
			}
			r := facts.Repositories["acme/repo-1"]
			for _, n := range []int{fixtureOtherPull, 41, 42, 43, 44, 45} {
				if _, held := r.Pulls[n]; !held {
					t.Errorf("unnamed census PR %d is missing", n)
				}
				if _, held := r.Timelines[n]; !held {
					t.Errorf("unnamed census PR %d timeline is missing", n)
				}
				if _, held := r.Commits[n]; !held {
					t.Errorf("unnamed census PR %d commits are missing", n)
				}
			}
			if r.Inventory == nil || !r.Inventory.Complete || len(r.Inventory.Pages) != 2 || r.Inventory.Validate() != nil ||
				r.Inventory.Pages[0].Path != "/repos/acme/repo-1/pulls?direction=asc&per_page=100&sort=created&state=all" || r.Inventory.Pages[1].Path != numericPage {
				t.Fatalf("inventory pagination evidence = %+v", r.Inventory)
			}
			if r.Pulls[44].BaseRef != "elsewhere" || len(r.Timelines[44]) != 3 || !r.Timelines[44][2].At.After(f.cfg.To) {
				t.Fatal("the historical retarget candidate or its frozen-membership evidence was lost")
			}
			if slices.ContainsFunc(r.Runs, func(run raw.Run) bool { return run.ID == 9400 }) {
				t.Fatal("the historical PR depended on expanding the run-list reach")
			}
			if facts.Manifest.CensusRepository != "acme/repo-1" || facts.Repositories["other/repo-2"] == nil {
				t.Fatalf("the manifest's census repository is %q, and the background repository was kept: %t",
					facts.Manifest.CensusRepository, facts.Repositories["other/repo-2"] != nil)
			}
			if _, held := facts.Repositories["other/repo-2"].Pulls[fixtureOtherPull]; !held {
				t.Fatal("the background repository's own pull request was discarded")
			}
			w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			windowDigest, _, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
			if err != nil {
				t.Fatal(err)
			}
			input, err := capacity.BuildInputs(facts, w, windowDigest)
			if err != nil {
				t.Fatal(err)
			}
			inputFile := filepath.Join(t.TempDir(), "capacity.json.gz")
			inputDigest, _, err := capacity.WriteInputs(inputFile, input)
			if err != nil {
				t.Fatal(err)
			}
			handoff, _, err := capacity.ReadInputs(inputFile, inputDigest)
			if err != nil {
				t.Fatal(err)
			}
			discovery := handoff.PullRequestDiscovery
			if discovery == nil || discovery.Status != capacity.DiscoveryComplete || len(discovery.Pages) != 2 || discovery.Pages[1].Query != numericPage ||
				!slices.Contains(discovery.Candidates, capacity.DiscoveryCandidate{Repository: "acme/repo-1", Number: 44}) {
				t.Fatalf("the population handoff lost retargeted discovery: %+v", discovery)
			}
			if handoff.Repositories["acme/repo-1"].Pulls[44].BaseRef != "elsewhere" || len(handoff.Repositories["acme/repo-1"].Timelines[44]) != 3 {
				t.Fatal("the offline input lost the unknown-membership candidate's actual facts")
			}
			// The population is the census repository's alone: the background repository's pull
			// request of the same number, which an issue of the window's own project names, is
			// no candidate, the skipped repository is no gap, and the background facts stay.
			if handoff.CensusRepository != "acme/repo-1" || !slices.Equal(discovery.Repositories, []string{"acme/repo-1"}) || len(discovery.Reasons) != 0 ||
				!slices.Contains(discovery.Candidates, capacity.DiscoveryCandidate{Repository: "acme/repo-1", Number: fixtureOtherPull}) ||
				slices.ContainsFunc(discovery.Candidates, func(c capacity.DiscoveryCandidate) bool { return c.Repository != "acme/repo-1" }) {
				t.Fatalf("the population of %q is not the census repository's alone: %+v", handoff.CensusRepository, discovery)
			}
			if background := handoff.Repositories["other/repo-2"]; background == nil || background.Pulls[fixtureOtherPull].Number != fixtureOtherPull {
				t.Fatal("the capacity input discarded the background repository")
			}
			// The head's earlier ci-ok report, which GitHub's default listing leaves out,
			// keeps its own id, conclusion and times in the input beside the newer one.
			checks := handoff.Repositories["acme/repo-1"].CheckRuns[f.head20]
			older := slices.IndexFunc(checks, func(c raw.CheckRun) bool { return c.ID == 4410 })
			if len(checks) != 2 || older < 0 || checks[older].Conclusion == nil || *checks[older].Conclusion != "failure" ||
				checks[older].Started == nil || !checks[older].Started.Equal(at(t, "2001-03-05T10:00:00Z")) ||
				checks[older].Completed == nil || !checks[older].Completed.Equal(at(t, "2001-03-05T10:05:00Z")) {
				t.Fatalf("the head's earlier check report did not reach the capacity input: %+v", checks)
			}
			// Removing the final recorded page must not turn the remaining population
			// into a complete census, even when the file's integrity digest is updated.
			inventory := capacityPath("acme/repo-1", "inventory.jsonl")
			inventoryFile := filepath.Join(f.cfg.Out, filepath.FromSlash(inventory))
			whole, err := os.ReadFile(inventoryFile)
			if err != nil {
				t.Fatal(err)
			}
			first := append(bytes.Clone(bytes.SplitN(whole, []byte{'\n'}, 2)[0]), '\n')
			if err := os.WriteFile(inventoryFile, first, 0o644); err != nil {
				t.Fatal(err)
			}
			manifest := facts.Manifest
			sum := sha256.Sum256(first)
			manifest.Files[inventory] = hex.EncodeToString(sum[:])
			manifestBytes, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.cfg.Out, raw.RawManifestFile), manifestBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			short, err := raw.ReadCapacity(f.cfg.Out)
			if err != nil {
				t.Fatal(err)
			}
			baseline, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
			if err != nil {
				t.Fatal("incomplete discovery blocked an unrelated baseline build:", err)
			}
			if !reflect.DeepEqual(baseline.Issues, w.Issues) || !reflect.DeepEqual(baseline.Repositories, w.Repositories) {
				t.Fatal("a discovery-only gap changed baseline queue or issue facts")
			}
			partialInput, err := capacity.BuildInputs(short, baseline, windowDigest)
			if err != nil {
				t.Fatal(err)
			}
			if partialInput.PullRequestDiscovery.Status != capacity.DiscoveryIncomplete || len(partialInput.PullRequestDiscovery.Reasons) == 0 {
				t.Fatal("a missing retained inventory page was accepted as a smaller complete population")
			}
			// A window built with --removal-reasons names that one input beside the raw
			// files, and still binds to its own raw directory.
			reasons := filepath.Join(t.TempDir(), "reasons.json")
			if err := os.WriteFile(reasons, []byte("[]"), 0o644); err != nil {
				t.Fatal(err)
			}
			withReasons, err := raw.Build(f.cfg.Out, raw.BuildOptions{RemovalReasonsPath: reasons})
			if err != nil {
				t.Fatal(err)
			}
			reasonsDigest, _, err := window.Write(filepath.Join(t.TempDir(), "reasons-window.json.gz"), withReasons)
			if err != nil {
				t.Fatal(err)
			}
			if _, held := withReasons.RawFiles[raw.RemovalReasonsInput]; !held {
				t.Fatal("the window does not name its --removal-reasons input")
			}
			if bound, err := capacity.BuildInputs(short, withReasons, reasonsDigest); err != nil || bound.WindowDigest != reasonsDigest {
				t.Fatalf("the window's --removal-reasons input refused its own raw directory: %v", err)
			}
			// A window built from a raw directory that held a file this one lacks is
			// another directory's window, whatever digests the two share.
			coverage := capacityPath("acme/repo-1", "coverage.json")
			delete(manifest.Files, coverage)
			if manifestBytes, err = json.Marshal(manifest); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.cfg.Out, raw.RawManifestFile), manifestBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(f.cfg.Out, filepath.FromSlash(coverage))); err != nil {
				t.Fatal(err)
			}
			subset, err := raw.ReadCapacity(f.cfg.Out)
			if err != nil {
				t.Fatal(err)
			}
			for _, superset := range []window.Window{baseline, withReasons} {
				if _, err := capacity.BuildInputs(subset, superset, windowDigest); err == nil || !strings.Contains(err.Error(), coverage) {
					t.Fatalf("a window of a larger raw directory was bound to this one: %v", err)
				}
			}
		})
	}
	// With no census repository, the collection is the one it was before there were capacity
	// facts: it sends no capacity request of any repository, though GitHub refuses each one,
	// writes no capacity file, collects no population however many repositories the window
	// reads, and builds the window it built before.
	t.Run("no census repository", func(t *testing.T) {
		f := newFixtureOf(t, filepath.Join(t.TempDir(), "raw"), "other/repo-2")
		f.cfg.GitHubTokens = map[string]string{"acme": f.tokens["acme"], "other": f.tokens["other"]}
		f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
			if !capacityOnly(request{path: r.URL.Path, query: r.URL.RawQuery}) {
				return false
			}
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return true
		}
		collected, err := Collect(context.Background(), f.cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, request := range f.github.all() {
			if capacityOnly(request) {
				t.Errorf("a collection with no census repository sent the capacity request %s?%s", request.path, request.query)
			}
		}
		for name := range collected.Files {
			if strings.HasPrefix(name, raw.RawCapacityDir+"/") {
				t.Errorf("a collection with no census repository wrote %s", name)
			}
		}
		facts, err := raw.ReadCapacity(f.cfg.Out)
		if err != nil {
			t.Fatal(err)
		}
		// ReadCapacity names each repository the window holds, with the pull requests the window
		// read of it; none holds a capacity fact.
		for repo, r := range facts.Repositories {
			if r.Coverage != nil || r.Inventory != nil || len(r.Census) != 0 || len(r.Jobs) != 0 || len(r.CheckRuns) != 0 {
				t.Errorf("%s holds capacity facts", repo)
			}
		}
		if facts.Manifest.CensusRepository != "" || facts.DiscoveryScope != nil {
			t.Fatalf("a collection with no census repository recorded scope %q %+v", facts.Manifest.CensusRepository, facts.DiscoveryScope)
		}
		w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
		if err != nil {
			t.Fatal(err)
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
			!slices.Equal(numbers("acme/repo-1"), []int{10, 20, 77}) || !slices.Equal(numbers("other/repo-2"), []int{fixtureOtherPull}) ||
			w.Issues["ACME-1"] == nil {
			t.Fatalf("the window holds %v, acme/repo-1's pull requests %v and other/repo-2's %v, want the two repositories "+
				"with [10 20 77] and [%d], and ACME-1", got, numbers("acme/repo-1"), numbers("other/repo-2"), fixtureOtherPull)
		}
		windowDigest, _, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
		if err != nil {
			t.Fatal(err)
		}
		input, err := capacity.BuildInputs(facts, w, windowDigest)
		if err != nil {
			t.Fatal(err)
		}
		if discovery := input.PullRequestDiscovery; input.CensusRepository != "" || discovery.Status != capacity.DiscoveryNotCollected ||
			len(discovery.Repositories) != 0 || len(discovery.Candidates) != 0 ||
			!slices.Equal(discovery.Reasons, []capacity.DiscoveryReason{{Code: "census_repository_not_collected", Source: raw.RawManifestFile}}) {
			t.Fatalf("a window with no census repository has a population: %q %+v", input.CensusRepository, discovery)
		}
		// A resume cannot add a census repository to a collection that named none, and the
		// refusal leaves the directory as it was.
		before := rawFiles(t, f.cfg.Out)
		f.cfg.Resume, f.cfg.CensusRepository = true, "acme/repo-1"
		if _, err := Collect(context.Background(), f.cfg); err == nil || !strings.Contains(err.Error(), "censusRepository (none in the directory, acme/repo-1 now)") {
			t.Fatalf("a resume added a census repository: %v", err)
		}
		if !reflect.DeepEqual(rawFiles(t, f.cfg.Out), before) {
			t.Error("the refused resume changed the directory")
		}
	})
	// The census repository may be named by a name GitHub renamed it from: the collection
	// resolves that name as it resolves every name its inputs give, discovers the repository
	// under the canonical name GitHub answers with, and records that name as the scope.
	t.Run("census repository named by a name GitHub renamed it from", func(t *testing.T) {
		f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
		f.cfg.CensusRepository = "acme/repo-old"
		f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/acme/repo-old" {
				return false
			}
			fmt.Fprint(w, `{"full_name":"acme/repo-1","default_branch":"main"}`)
			return true
		}
		collected, err := Collect(context.Background(), f.cfg)
		if err != nil {
			t.Fatal(err)
		}
		var old []string
		for _, sent := range f.github.all() {
			if strings.HasPrefix(sent.path, "/repos/acme/repo-old") {
				old = append(old, sent.path)
			}
		}
		if !slices.Equal(old, []string{"/repos/acme/repo-old"}) {
			t.Errorf("the collection read %v of acme/repo-old, want the one read that resolves its name", old)
		}
		// The answer of that read is kept under the name it read; every other file is under
		// the canonical name.
		for name := range collected.Files {
			if strings.Contains(name, raw.RepoDir("acme/repo-old")) && name != capacityPath("acme/repo-old", "repository.json") {
				t.Errorf("the collection wrote %s under the name it was given", name)
			}
		}
		if _, held := collected.Files[capacityPath("acme/repo-1", "inventory.jsonl")]; !held {
			t.Fatalf("the collection discovered no pull request of acme/repo-1: %v", slices.Sorted(maps.Keys(collected.Files)))
		}
		held, marked, err := readMarker(f.cfg.Out)
		if err != nil || !marked || held.CensusRepository != "acme/repo-1" {
			t.Fatalf("%s names the census repository %q (%v), want the canonical acme/repo-1", collectMarkerFile, held.CensusRepository, err)
		}
		facts, err := raw.ReadCapacity(f.cfg.Out)
		if err != nil {
			t.Fatal(err)
		}
		if facts.Manifest.CensusRepository != "acme/repo-1" || facts.DiscoveryScope == nil ||
			!slices.Equal(facts.DiscoveryScope.Repositories, []string{"acme/repo-1"}) {
			t.Fatalf("the raw directory's scope is %q %+v, want the canonical acme/repo-1", facts.Manifest.CensusRepository, facts.DiscoveryScope)
		}
		// No input of the window names acme/repo-old, so the window lists no rename of it.
		if len(facts.Manifest.Renamed) != 0 {
			t.Errorf("the manifest records the renames %+v of a name no input gives", facts.Manifest.Renamed)
		}
		w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		windowDigest, _, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
		if err != nil {
			t.Fatal(err)
		}
		input, err := capacity.BuildInputs(facts, w, windowDigest)
		if err != nil {
			t.Fatal(err)
		}
		if d := input.PullRequestDiscovery; input.CensusRepository != "acme/repo-1" || d.Status != capacity.DiscoveryComplete ||
			!slices.Equal(d.Repositories, []string{"acme/repo-1"}) {
			t.Fatalf("the capacity input's population is %q %+v, want acme/repo-1's, complete", input.CensusRepository, d)
		}
	})
}

func jobJSON(id int, run int64, attempt int) string {
	return fmt.Sprintf(`{"id":%d,"name":"job-%d","run_id":%d,"run_attempt":%d,"created_at":"2001-03-05T10:00:00Z",`+
		`"started_at":"2001-03-05T10:00:00Z","completed_at":"2001-03-05T10:01:00Z","status":"completed","conclusion":"success",`+
		`"runner_id":1,"runner_name":"runner-1","labels":["ubuntu-24.04"],"check_run_url":"https://example.invalid/check/1",`+
		`"steps":[{"number":1,"name":"work","status":"completed","conclusion":"success","started_at":"2001-03-05T10:00:00Z","completed_at":"2001-03-05T10:01:00Z"}]}`, id, id, run, attempt)
}

func TestACollectionReadsEveryAttemptsJobs(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	// The capacity reads are a census collection's.
	f.cfg.CensusRepository = "acme/repo-1"
	f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/acme/repo-1/actions/runs" && r.URL.Query().Get("event") == "" {
			fmt.Fprint(w, strings.ReplaceAll(f.runs("pull_request"), `"run_attempt":1`, `"run_attempt":2`))
			return true
		}
		if r.URL.Path != "/repos/acme/repo-1/actions/runs/9100/jobs" {
			return false
		}
		if r.URL.Query().Get("filter") != "all" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("jobs query = %v", r.URL.Query())
		}
		from, to := 1, 100
		if r.URL.Query().Get("page") == "2" {
			from, to = 101, 150
		} else {
			w.Header().Set("Link", "<"+f.cfg.GitHubAPI+r.URL.Path+"?filter=all&per_page=100&page=2>; rel=\"next\"")
		}
		var jobs []string
		for n := from; n <= to; n++ {
			attempt := 1
			if n > 75 {
				attempt = 2
			}
			jobs = append(jobs, jobJSON(n, 9100, attempt))
		}
		fmt.Fprintf(w, `{"total_count":150,"jobs":[%s]}`, strings.Join(jobs, ","))
		return true
	}
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	facts, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	jobs := facts.Repositories["acme/repo-1"].Jobs[9100]
	if len(jobs) != 150 || jobs[0].Attempt != 1 || jobs[149].Attempt != 2 {
		t.Fatalf("all attempts' jobs = %d: %+v", len(jobs), jobs)
	}
	reads := 0
	for _, request := range f.github.all() {
		if strings.HasSuffix(request.path, "/runs/9100/jobs") {
			reads++
		}
	}
	if reads != 2 {
		t.Errorf("job requests = %d, want exactly two pages of one listing", reads)
	}
}

// pagedJobsPath is the jobs listing of acme/repo-1's run 9100, which pagedJobs serves.
const pagedJobsPath = "/repos/acme/repo-1/actions/runs/9100/jobs"

// pagedJobs is a capacityHandler serving total jobs of run 9100 at whatever page size a request
// asks for, each page but the last linking the next, as GitHub pages a listing. A page refusal
// gives an answer of its own is answered with that alone.
func (f *fixture) pagedJobs(t *testing.T, total int, refusal func(size, page int) func(http.ResponseWriter)) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != pagedJobsPath {
			return false
		}
		query := r.URL.Query()
		size, err := strconv.Atoi(query.Get("per_page"))
		page := 1
		if p := query.Get("page"); p != "" && err == nil {
			page, err = strconv.Atoi(p)
		}
		if err != nil || query.Get("filter") != "all" || size < 1 || page < 1 {
			t.Errorf("jobs query = %v", query)
			http.Error(w, `{"message":"Bad Request"}`, http.StatusBadRequest)
			return true
		}
		if answer := refusal(size, page); answer != nil {
			answer(w)
			return true
		}
		from, to := (page-1)*size+1, min(page*size, total)
		if to < total {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?filter=all&per_page=%d&page=%d>; rel="next"`, f.cfg.GitHubAPI, pagedJobsPath, size, page+1))
		}
		var jobs []string
		for n := from; n <= to; n++ {
			jobs = append(jobs, jobJSON(n, 9100, 1))
		}
		fmt.Fprintf(w, `{"total_count":%d,"jobs":[%s]}`, total, strings.Join(jobs, ","))
		return true
	}
}

// refusingPage2 answers page 2 of a listing at each of sizes with answer, and no other page.
func refusingPage2(answer func(http.ResponseWriter), sizes ...int) func(size, page int) func(http.ResponseWriter) {
	return func(size, page int) func(http.ResponseWriter) {
		if page == 2 && slices.Contains(sizes, size) {
			return answer
		}
		return nil
	}
}

// badGateway is GitHub's 502 Bad Gateway, which it answers some page shapes with on every read.
func badGateway(w http.ResponseWriter) {
	http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
}

// cutAnswer starts a 200 answer and closes the connection part way through its body, so the
// reader gets no whole answer, as a page too large to serve can end. A close before the status
// line would not do: Go's transport sends a GET that meets one on a reused connection again by
// itself, a request the fake would count and the collector would not.
func cutAnswer(w http.ResponseWriter) {
	w.Header().Set("Content-Length", "4096")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"total_count":`)
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

// GitHub can answer a page too large for it to serve with a 5xx, or with no whole answer, on
// every read: page 2 of a run's jobs at 100 a page answered 502 Bad Gateway through every retry,
// while the same listing read whole at 50 a page. A capacity listing whose page the reader still
// meets such a refusal on after its retries is read again from its first page at half the page
// size, and the first size that reads it whole is the file written; where every size is refused,
// the collection stops naming the path and each size, and writes no file of the listing.
func TestAListingPageGitHubKeepsRefusingIsReadAtASmallerPageSize(t *testing.T) {
	const jobsPath = pagedJobsPath
	const total = 195
	for _, row := range []struct {
		name    string
		refusal func(size, page int) func(http.ResponseWriter)
		// read is the page size that reads the listing whole, 0 where none does.
		read int
		// requests is every request the listing sends, hand-worked from the reader's
		// retryAttempts, and outcome what its stderr line says after that count.
		requests int
		outcome  string
	}{{
		name:    "page 2 answers 502 at 100 a page",
		refusal: refusingPage2(badGateway, 100),
		read:    50,
		// Page 1 at 100 a page, retryAttempts reads of its page 2, then the four pages of 50,
		// 50, 50 and 45 jobs.
		requests: 1 + retryAttempts + 4,
		outcome:  "; after the reader's retries, per_page=100 page 2 answered 502 Bad Gateway; per_page=50 read the listing whole",
	}, {
		name:    "page 2 gets no whole answer at 100 a page",
		refusal: refusingPage2(cutAnswer, 100),
		read:    50,
		// Page 1 at 100 a page, retryAttempts reads of its page 2, each cut short, then the four
		// pages of 50, 50, 50 and 45 jobs.
		requests: 1 + retryAttempts + 4,
		outcome:  "; after the reader's retries, per_page=100 page 2 got no whole answer; per_page=50 read the listing whole",
	}, {
		name:    "page 2 answers 502 at every page size",
		refusal: refusingPage2(badGateway, 100, 50, 25),
		// At each of 100, 50 and 25 a page: page 1, then retryAttempts reads of page 2.
		requests: 3 * (1 + retryAttempts),
		outcome: "; after the reader's retries, per_page=100 page 2 answered 502 Bad Gateway, " +
			"per_page=50 page 2 answered 502 Bad Gateway, per_page=25 page 2 answered 502 Bad Gateway",
	}} {
		t.Run(row.name, func(t *testing.T) {
			f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
			// The capacity reads are a census collection's.
			f.cfg.CensusRepository = "acme/repo-1"
			var said bytes.Buffer
			f.cfg.Stderr = &said
			f.capacityHandler = f.pagedJobs(t, total, row.refusal)
			sent := func() int {
				n := 0
				for _, request := range f.github.all() {
					if request.path == jobsPath {
						n++
					}
				}
				return n
			}
			_, err := Collect(context.Background(), f.cfg)
			if n := sent(); n != row.requests {
				t.Errorf("the jobs listing sent %d requests, want %d", n, row.requests)
			}
			if line := fmt.Sprintf("collect: GET %s: %d requests%s\n", jobsPath, row.requests, row.outcome); !strings.Contains(said.String(), line) {
				t.Errorf("stderr holds no line %q:\n%s", line, said.String())
			}
			jobsDir := filepath.Join(f.cfg.Out, filepath.FromSlash(capacityPath("acme/repo-1", "jobs")))
			if row.read == 0 {
				if err == nil {
					t.Fatal("a listing GitHub refuses at every page size ended no collection")
				}
				for _, named := range []string{jobsPath, "per_page=100", "per_page=50", "per_page=25"} {
					if !strings.Contains(err.Error(), named) {
						t.Errorf("the collection's error names no %s: %v", named, err)
					}
				}
				entries, err := os.ReadDir(jobsDir)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "9100.") {
						t.Errorf("the listing GitHub refused left %s", entry.Name())
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(jobsDir, "9100.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var sizes, want []int
			for left := total; left > 0; left -= row.read {
				want = append(want, min(left, row.read))
			}
			seen := map[int64]bool{}
			for _, page := range linesOf(body) {
				count, jobs, err := raw.ParseJobs(page)
				if err != nil {
					t.Fatal(err)
				}
				if count != total {
					t.Errorf("a page's total_count = %d, want %d", count, total)
				}
				sizes = append(sizes, len(jobs))
				for _, job := range jobs {
					if seen[job.ID] {
						t.Errorf("the jobs file holds job %d twice", job.ID)
					}
					seen[job.ID] = true
				}
			}
			if !slices.Equal(sizes, want) || len(seen) != total {
				t.Errorf("the jobs file holds pages of %v jobs, %d distinct; want pages of %v, %d distinct", sizes, len(seen), want, total)
			}
			facts, err := raw.ReadCapacity(f.cfg.Out)
			if err != nil {
				t.Fatal(err)
			}
			if jobs := facts.Repositories["acme/repo-1"].Jobs[9100]; len(jobs) != total {
				t.Errorf("the capacity facts hold %d of run 9100's jobs, want %d", len(jobs), total)
			}
			// A resume takes the file written at the smaller page size whole and lists the jobs
			// no more.
			f.cfg.Resume = true
			if _, err := Collect(context.Background(), f.cfg); err != nil {
				t.Fatal(err)
			}
			if n := sent(); n != row.requests {
				t.Errorf("the resume sent %d requests for the jobs listing it holds whole", n-row.requests)
			}
		})
	}
}

func TestTheReviewerPermissionsAreRead(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	f.cfg.CensusRepository = "acme/repo-1"
	// #46 of the census repository, opened before the reach, holds four distinct reviewers:
	// person-early, whose only review is an approval before the reach of the head #46 still
	// has, which stands inside the reach; person-1, who reviewed twice inside the reach; a Bot;
	// and person-late, who reviewed only after the inputs' end.
	opened := strings.Replace(censusPull(f, 46, "open", "", "", fixtureTo),
		`"created_at":"2001-03-05T09:10:00Z"`, `"created_at":"2001-03-04T09:10:00Z"`, 1)
	review := func(id int, submitted, login, kind string) string {
		return fmt.Sprintf(`{"event":"reviewed","id":%d,"submitted_at":%q,"state":"approved","commit_id":%q,"user":{"login":%q,"type":%q}}`,
			id, submitted, f.head20, login, kind)
	}
	f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/repos/acme/repo-1/pulls":
			fmt.Fprintf(w, "[%s]", opened)
		case "/repos/acme/repo-1/issues/46/timeline":
			fmt.Fprintf(w, "[%s,%s,%s,%s,%s]",
				review(4601, "2001-03-05T08:00:00Z", "person-early", "User"),
				review(4602, "2001-03-05T10:10:00Z", "person-1", "User"),
				review(4603, "2001-03-05T10:20:00Z", "person-1", "User"),
				review(4604, "2001-03-05T10:30:00Z", "reviewer[bot]", "Bot"),
				review(4605, "2001-03-05T14:00:00Z", "person-late", "User"))
		case "/repos/acme/repo-1/collaborators/person-early/permission":
			fmt.Fprint(w, `{"permission":"admin","role_name":"admin","user":{"login":"person-early","id":2,"type":"User"}}`)
		case "/repos/acme/repo-1/collaborators/person-1/permission":
			fmt.Fprint(w, `{"permission":"write","role_name":"write","user":{"login":"person-1","id":1,"type":"User"}}`)
		default:
			return false
		}
		return true
	}
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	reads := map[string]int{}
	for _, request := range f.github.all() {
		if rest, held := strings.CutPrefix(request.path, "/repos/acme/repo-1/collaborators/"); held {
			reads[strings.TrimSuffix(rest, "/permission")]++
		}
	}
	if !maps.Equal(reads, map[string]int{"person-early": 1, "person-1": 1}) {
		t.Fatalf("permission requests = %v, want one for each User who reviewed before the inputs' end and none for a Bot or a later review", reads)
	}
	facts, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	stored := facts.Repositories["acme/repo-1"].Permissions
	if len(stored) != 2 || stored["person-1"].Permission.Permission != "write" || !stored["person-1"].ReadAt.Equal(f.cfg.Now()) {
		t.Fatalf("permission reads = %+v", stored)
	}
	w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	windowDigest, _, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
	if err != nil {
		t.Fatal(err)
	}
	input, err := capacity.BuildInputs(facts, w, windowDigest)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "capacity.json.gz")
	digest, _, err := capacity.WriteInputs(file, input)
	if err != nil {
		t.Fatal(err)
	}
	handoff, _, err := capacity.ReadInputs(file, digest)
	if err != nil {
		t.Fatal(err)
	}
	// The pre-reach reviewer's permission keeps the time it was read, not the time
	// of the approval, in the raw directory and in the input, beside that approval.
	r := handoff.Repositories["acme/repo-1"]
	for name, early := range map[string]raw.PermissionRead{"raw": stored["person-early"], "input": r.Permissions["person-early"]} {
		if early.Permission.Permission != "admin" || early.User.Login != "person-early" || !early.ReadAt.Equal(f.cfg.Now()) {
			t.Fatalf("the pre-reach reviewer's %s permission = %+v, want admin read at %s", name, early, f.cfg.Now())
		}
	}
	if !slices.ContainsFunc(r.Timelines[46], func(e raw.TimelineEvent) bool {
		return e.Kind == raw.EventReviewed && e.ID == 4601 && e.Actor == "person-early" && e.ActorType == "User" &&
			e.State == "approved" && e.At.Equal(at(t, "2001-03-05T08:00:00Z"))
	}) {
		t.Fatalf("the input lost the pre-reach approval: %+v", r.Timelines[46])
	}
}

// An occupancy repository named without a census repository is read for its runs and jobs, and
// the repositories of the window keep the reads a collection made before there were capacity
// facts: the occupancy option enables no capacity read of theirs.
func TestAnOccupancyRepositoryIsReadForRunsAndJobsAlone(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	f.cfg.OccupancyRepositories = []string{"acme/occupancy"}
	f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/repos/acme/occupancy/actions/runs":
			fmt.Fprint(w, f.runs("pull_request"))
		case "/repos/acme/occupancy/actions/runs/9100/jobs":
			fmt.Fprintf(w, `{"total_count":1,"jobs":[%s]}`, jobJSON(7, 9100, 1))
		default:
			return false
		}
		return true
	}
	collected, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range f.github.all() {
		if strings.HasPrefix(request.path, "/repos/acme/occupancy") && request.path != "/repos/acme/occupancy/actions/runs" && request.path != "/repos/acme/occupancy/actions/runs/9100/jobs" {
			t.Errorf("occupancy read reached %s", request.path)
		}
		if strings.HasPrefix(request.path, "/repos/acme/repo-1") && capacityOnly(request) {
			t.Errorf("an occupancy repository enabled the capacity read %s?%s of a repository of the window", request.path, request.query)
		}
	}
	for name := range collected.Files {
		if strings.HasPrefix(name, raw.RawCapacityDir+"/") && !strings.HasPrefix(name, capacityPath("acme/occupancy")+"/") {
			t.Errorf("an occupancy repository enabled the capacity file %s", name)
		}
	}
	facts, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.Manifest.OccupancyRepositories) != 1 || facts.Manifest.OccupancyRepositories[0].Repository != "acme/occupancy" || !facts.Manifest.OccupancyRepositories[0].From.Equal(f.cfg.From.Add(-f.cfg.Before)) {
		t.Fatalf("occupancy coverage = %+v", facts.Manifest.OccupancyRepositories)
	}
	occupancy := facts.Repositories["acme/occupancy"]
	if occupancy == nil || occupancy.Coverage == nil || !occupancy.Coverage.OccupancyOnly ||
		!slices.ContainsFunc(occupancy.Runs, func(run raw.Run) bool { return run.ID == 9100 }) ||
		len(occupancy.Jobs[9100]) != 1 || occupancy.Jobs[9100][0].ID != 7 {
		t.Fatalf("the occupancy repository's runs and jobs were not kept: %+v", occupancy)
	}
	if project := facts.Repositories["acme/repo-1"]; project != nil && project.Coverage != nil {
		t.Fatalf("the repository of the window has capacity coverage %+v without a census repository", project.Coverage)
	}
	w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if w.Repositories["acme/occupancy"] != nil {
		t.Fatal("occupancy-only jobs became baseline queue evidence")
	}
}

func TestAResumeTakesTheCapacityFilesWhole(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	// The capacity reads are a census collection's.
	f.cfg.CensusRepository = "acme/repo-1"
	// A refusal for now, a spent rate limit and a refused credential say nothing of the
	// immutable file: each ends the collection with no source file a resume takes whole,
	// and the resume after them reads the file GitHub then serves.
	const codeowners = "* @acme/owners\n"
	refusals := []func(http.ResponseWriter){
		func(w http.ResponseWriter) {
			http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
		},
		func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
		},
		func(w http.ResponseWriter) { http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized) },
	}
	// GitHub's default filter=latest lists only the newest check run of each name: #10's head
	// has an earlier failing ci-ok report that only filter=all lists.
	report := func(id int, conclusion, started, completed string) string {
		return fmt.Sprintf(`{"id":%d,"name":"ci-ok","head_sha":%q,"status":"completed","conclusion":%q,`+
			`"started_at":%q,"completed_at":%q,"app":{"id":15368,"slug":"github-actions"}}`, id, f.head10, conclusion, started, completed)
	}
	newer := report(1011, "success", "2001-03-05T11:00:00Z", "2001-03-05T11:05:00Z")
	latestPage := `{"total_count":1,"check_runs":[` + newer + `]}`
	allPage := `{"total_count":2,"check_runs":[` + newer + `,` + report(1010, "failure", "2001-03-05T10:00:00Z", "2001-03-05T10:05:00Z") + `]}`
	var refusal atomic.Int32
	f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/repos/acme/repo-old":
			// A name GitHub renamed the census repository from.
			fmt.Fprint(w, `{"full_name":"acme/repo-1","default_branch":"main"}`)
			return true
		case "/repos/acme/repo-moved":
			// A name GitHub answers with another repository.
			fmt.Fprint(w, `{"full_name":"acme/repo-2","default_branch":"main"}`)
			return true
		}
		if r.URL.Path == "/repos/acme/repo-1/commits/"+f.head10+"/check-runs" {
			if r.URL.Query().Get("filter") == "all" {
				fmt.Fprint(w, allPage)
			} else {
				fmt.Fprint(w, latestPage)
			}
			return true
		}
		if !strings.Contains(r.URL.Path, "/contents/") {
			return false
		}
		if step := int(refusal.Load()); step < len(refusals) {
			refusals[step](w)
			return true
		}
		fmt.Fprint(w, codeowners)
		return true
	}
	sources := filepath.Join(f.cfg.Out, raw.RawCapacityDir, raw.RepoDir("acme/repo-1"), "sources")
	for step := range refusals {
		refusal.Store(int32(step))
		if _, err := Collect(context.Background(), f.cfg); err == nil || !strings.Contains(err.Error(), "/contents/") {
			t.Fatalf("refusal %d of the contents read ended no collection: %v", step, err)
		}
		f.cfg.Resume = true
		files, err := os.ReadDir(sources)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, entry := range files {
			body, err := os.ReadFile(filepath.Join(sources, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if file, err := raw.ParseSourceFile(body); err != nil || file.Content == nil {
				t.Fatalf("refusal %d left a source file a resume takes as the file's absence: %s %v", step, body, err)
			}
		}
	}
	refusal.Store(int32(len(refusals)))
	first, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	obtained, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(obtained.Repositories["acme/repo-1"].Sources, func(file raw.SourceFile) bool {
		return file.Path == ".github/CODEOWNERS" && file.Source == "contents" && file.Content != nil && *file.Content == codeowners &&
			file.BlobSHA == raw.BlobSHA([]byte(codeowners))
	}) {
		t.Fatalf("the resume after the refusals did not read the file: %+v", obtained.Repositories["acme/repo-1"].Sources)
	}
	// An earlier collector listed each head's check runs as GitHub's default lists them, under
	// raw.LatestCheckRunsDir. Make this finished directory the one it left: each listing whole,
	// raw.json naming it with its true digest, and no all-history listing beside it.
	head10 := f.head10 + ".jsonl"
	manifestFile := filepath.Join(f.cfg.Out, raw.RawManifestFile)
	manifestBytes, err := os.ReadFile(manifestFile)
	if err != nil {
		t.Fatal(err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]string{}
	for name := range first.Files {
		head, all := strings.CutPrefix(name, capacityPath("acme/repo-1", raw.CheckRunsDir)+"/")
		if !all {
			continue
		}
		latest := []byte(`{"total_count":0,"check_runs":[]}` + "\n")
		if head == head10 {
			latest = []byte(latestPage + "\n")
		}
		kept := capacityPath("acme/repo-1", raw.LatestCheckRunsDir, head)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(f.cfg.Out, filepath.FromSlash(kept))), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.cfg.Out, filepath.FromSlash(kept)), latest, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(f.cfg.Out, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(latest)
		legacy[kept] = hex.EncodeToString(sum[:])
		manifest.Files[kept] = legacy[kept]
		delete(manifest.Files, name)
	}
	if _, held := legacy[capacityPath("acme/repo-1", raw.LatestCheckRunsDir, head10)]; !held {
		t.Fatalf("the collection listed no check runs of #10's head: %v", legacy)
	}
	if manifestBytes, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestFile, manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	// That directory reads whole and verified, and its latest-only listing is no history of
	// the head's check runs.
	cached, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	if checks, held := cached.Repositories["acme/repo-1"].CheckRuns[f.head10]; held {
		t.Fatalf("a filter=latest listing supplied the head's check history: %+v", checks)
	}
	// The first corrected resume lists each head again with filter=all, keeps every other file
	// and the latest-only listings as they are, and reads nothing else of capacity again.
	mark := f.github.count()
	second, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	capacityRead := func(sent request) bool {
		return strings.Contains(sent.path, "/actions/") || strings.HasSuffix(sent.path, "/pulls") || strings.Contains(sent.path, "/contents/") ||
			strings.HasSuffix(sent.path, "/activity") || strings.HasSuffix(sent.path, "/check-runs") || strings.Contains(sent.path, "/collaborators/") ||
			strings.Contains(sent.path, "/pulls/") && strings.HasSuffix(sent.path, "/commits")
	}
	listed := false
	for _, request := range f.github.since(mark) {
		switch {
		case strings.HasSuffix(request.path, "/check-runs"):
			if !strings.Contains("&"+request.query+"&", "&filter=all&") {
				t.Errorf("the resume listed %s?%s without filter=all", request.path, request.query)
			}
			listed = listed || request.path == "/repos/acme/repo-1/commits/"+f.head10+"/check-runs"
		case capacityRead(request):
			t.Errorf("resume repeated capacity GET %s", request.path)
		}
	}
	if !listed {
		t.Fatal("the resume took the latest-only listing for the head's history and listed none")
	}
	for name, digest := range legacy {
		if second.Files[name] != digest {
			t.Errorf("the resume changed or dropped the latest-only listing %s", name)
		}
	}
	for name, digest := range first.Files {
		if strings.HasPrefix(name, raw.RawCapacityDir+"/") && second.Files[name] != digest {
			t.Errorf("resume changed %s", name)
		}
	}
	resumed, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	checks := resumed.Repositories["acme/repo-1"].CheckRuns[f.head10]
	older := slices.IndexFunc(checks, func(c raw.CheckRun) bool { return c.ID == 1010 })
	if len(checks) != 2 || older < 0 || checks[older].Conclusion == nil || *checks[older].Conclusion != "failure" ||
		checks[older].Started == nil || !checks[older].Started.Equal(at(t, "2001-03-05T10:00:00Z")) ||
		checks[older].Completed == nil || !checks[older].Completed.Equal(at(t, "2001-03-05T10:05:00Z")) {
		t.Fatalf("the corrected resume did not keep the head's earlier report: %+v", checks)
	}
	if len(resumed.Repositories["acme/repo-1"].Runs) != 3 {
		t.Fatal("resume lost all-event runs")
	}
	// A later resume takes the all-history listing whole and sends no capacity request.
	mark = f.github.count()
	third, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range f.github.since(mark) {
		if capacityRead(request) {
			t.Errorf("resume repeated capacity GET %s", request.path)
		}
	}
	if !reflect.DeepEqual(second.Files, third.Files) {
		t.Error("resume changed the raw files")
	}
	// The census repository is held by the canonical name GitHub gives it. A resume that names
	// it by a name GitHub renamed it from carries the collection on: it reads that name once,
	// keeps the answer under it, sends no capacity request and changes no file it took, and the
	// marker and the manifest keep the canonical name. A later resume by that name takes its
	// answer whole.
	alias := f.cfg
	alias.CensusRepository = "acme/repo-old"
	mark = f.github.count()
	renamed, err := Collect(context.Background(), alias)
	if err != nil {
		t.Fatalf("a resume naming the census repository by a name GitHub renamed it from: %v", err)
	}
	var resolved []string
	for _, request := range f.github.since(mark) {
		if capacityRead(request) {
			t.Errorf("the resume by another name of the census repository repeated capacity GET %s", request.path)
		}
		if strings.HasPrefix(request.path, "/repos/acme/repo-old") {
			resolved = append(resolved, request.path)
		}
	}
	if !slices.Equal(resolved, []string{"/repos/acme/repo-old"}) {
		t.Errorf("the resume read %v of acme/repo-old, want the one read that resolves its name", resolved)
	}
	for name, digest := range third.Files {
		if renamed.Files[name] != digest {
			t.Errorf("the resume by another name of the census repository changed or dropped %s", name)
		}
	}
	if answer := capacityPath("acme/repo-old", "repository.json"); len(renamed.Files) != len(third.Files)+1 || renamed.Files[answer] == "" {
		t.Errorf("the resume by another name wrote %d files beside the %d it took, want %s alone",
			len(renamed.Files)-len(third.Files), len(third.Files), answer)
	}
	held, marked, err := readMarker(f.cfg.Out)
	if err != nil || !marked {
		t.Fatalf("read %s: %v", collectMarkerFile, err)
	}
	if again := rawManifest(t, f.cfg.Out); held.CensusRepository != "acme/repo-1" || again.CensusRepository != "acme/repo-1" || len(again.Renamed) != 0 {
		t.Fatalf("after the resume by another name, %s names %q and %s names %q with the renames %+v; want acme/repo-1 in both and no rename",
			collectMarkerFile, held.CensusRepository, raw.RawManifestFile, again.CensusRepository, again.Renamed)
	}
	mark = f.github.count()
	if _, err := Collect(context.Background(), alias); err != nil {
		t.Fatalf("a later resume by that name: %v", err)
	}
	for _, request := range f.github.since(mark) {
		if strings.HasPrefix(request.path, "/repos/acme/repo-old") || capacityRead(request) {
			t.Errorf("a later resume by that name read %s again", request.path)
		}
	}
	// A name GitHub answers with another repository names another census repository, however it
	// is spelled: the resume is refused and leaves the directory as it was.
	before := rawFiles(t, f.cfg.Out)
	moved := f.cfg
	moved.CensusRepository = "acme/repo-moved"
	if _, err := Collect(context.Background(), moved); err == nil ||
		!strings.Contains(err.Error(), "censusRepository (acme/repo-1 in the directory, acme/repo-2 now, GitHub's name for acme/repo-moved)") {
		t.Fatalf("a resume changed the census repository to the one acme/repo-moved names: %v", err)
	}
	if !reflect.DeepEqual(rawFiles(t, f.cfg.Out), before) {
		t.Error("the refused resume changed the directory")
	}
}

func TestTheActivityRecordKeepsEveryBaseTip(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	// The capacity reads are a census collection's.
	f.cfg.CensusRepository = "acme/repo-1"
	f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/repo-1/activity" || r.URL.Query().Get("ref") != "refs/heads/main" {
			return false
		}
		if r.URL.Query().Get("time_period") != "" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("activity query = %v", r.URL.Query())
		}
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprintf(w, `[{"id":1,"before":%q,"after":%q,"ref":"refs/heads/main","timestamp":"2001-03-05T08:00:00Z","activity_type":"branch_creation"}]`, strings.Repeat("0", 40), f.base1)
		} else {
			w.Header().Set("Link", "<"+f.cfg.GitHubAPI+r.URL.Path+"?ref=refs/heads/main&per_page=100&page=2>; rel=\"next\"")
			fmt.Fprintf(w, `[{"id":2,"before":%q,"after":%q,"ref":"refs/heads/main","timestamp":"2001-03-05T11:00:00Z","activity_type":"future_tip_kind"},`+
				`{"id":3,"before":%q,"after":%q,"ref":"refs/heads/main","timestamp":"2001-03-05T12:00:00Z","activity_type":"metadata"}]`, f.base1, f.head20, f.head20, f.head20)
		}
		return true
	}
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	facts, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	entries := facts.Repositories["acme/repo-1"].Activity
	if len(entries) != 3 || !slices.ContainsFunc(entries, func(a raw.Activity) bool { return a.ID == 1 && a.Before == strings.Repeat("0", 40) }) {
		t.Fatalf("activity opening-page evidence = %+v", entries)
	}
	for _, a := range entries {
		if a.MovesTip("refs/heads/main") != (a.ID != 3) {
			t.Errorf("activity tip decision = %+v", a)
		}
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Out, capacityPath("acme/repo-1", "activity", raw.RepoDir("acme/repo-1")+"@"+capacityKey("refs/heads/main")+".jsonl"))); err != nil {
		t.Fatal(err)
	}
}
