package collect

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The collector reads the record and writes nothing anywhere but its own raw directory: every
// request it sends to Dispatch and to GitHub is a GET, of a route the one table of them names
// (raw.Routes, which step 2's inventory holds to the shapes captured from the real systems).
// Both fakes refuse a request that carries another credential than the collection's, so a read
// that sent none would fail the collect, and a fake that served no request fails the test: the
// check means nothing where nothing was read. The collection names a census repository, so its
// capacity reads are held to the table too, and GitHub keeps refusing page 2 of one run's jobs
// at 100 and at 50 a page, so the listing's reads at each page size it falls back to are as well.
func TestTheCollectorSendsGetAlone(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.CensusRepository = "acme/repo-1"
	fixture.capacityHandler = fixture.pagedJobs(t, 150, refusingPage2(badGateway, 100, 50))
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	sizes := map[string]bool{}
	for _, sent := range fixture.github.all() {
		if query, err := url.ParseQuery(sent.query); err == nil && sent.path == pagedJobsPath {
			sizes[query.Get("per_page")] = true
		}
	}
	if !sizes["100"] || !sizes["50"] || !sizes["25"] {
		t.Errorf("the jobs listing was read at the page sizes %v, want 100, 50 and 25", slices.Sorted(maps.Keys(sizes)))
	}
	for _, server := range []struct {
		name   string
		system raw.System
		seen   []request
	}{
		{name: "Dispatch", system: raw.Dispatch, seen: fixture.dispatch.all()},
		{name: "GitHub", system: raw.GitHub, seen: fixture.github.all()},
	} {
		if len(server.seen) == 0 {
			t.Errorf("the fake %s served no request, so this test read nothing of it", server.name)
		}
		for _, sent := range server.seen {
			if sent.method != http.MethodGet {
				t.Errorf("the collector sent %s %s to %s; it reads with GET alone", sent.method, sent.path, server.name)
			}
			if !routed(server.system, sent) {
				t.Errorf("the collector read %s?%s of %s, which no route of raw.Routes names", sent.path, sent.query,
					server.name)
			}
		}
	}
}

// routed says whether a request the collector sent is of a route the table names: its path
// matches the route's, each part the route writes in braces standing for the value the collector
// fills in, and it carries each query the route names, with that value where the route gives one,
// or one of the values the route joins by "|" where it gives several, as a capacity listing's page
// size is. A request may carry a query the route does not name, as a listing's page number is, and
// the page size of a listing whose route names none.
func routed(system raw.System, sent request) bool {
	for _, route := range raw.Routes {
		if route.System != system {
			continue
		}
		path, query, _ := strings.Cut(route.Pattern, "?")
		if !matchingPath(path, sent.path) {
			continue
		}
		asked, err := url.ParseQuery(sent.query)
		if err != nil {
			return false
		}
		named, err := url.ParseQuery(query)
		if err != nil {
			return false
		}
		matches := true
		for name, values := range named {
			held := asked[name]
			if len(held) == 0 || (!strings.HasPrefix(values[0], "{") && !slices.Contains(strings.Split(values[0], "|"), held[0])) {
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

// matchingPath says whether the path a request took is the route's, each part the route writes
// in braces standing for any one part of the path.
func matchingPath(route, path string) bool {
	named, took := strings.Split(route, "/"), strings.Split(path, "/")
	if strings.HasSuffix(route, "/{path}") && len(took) >= len(named) {
		took = append(took[:len(named)-1], strings.Join(took[len(named)-1:], "/"))
	}
	if len(named) != len(took) {
		return false
	}
	for i, part := range named {
		if !strings.HasPrefix(part, "{") && part != took[i] {
			return false
		}
	}
	return true
}

// A repository the caller skips is read of nothing: no request of GitHub names it and no git
// command runs, and the raw directory's manifest names it with the issues whose inputs name it,
// so the window built from that directory lists it among the inputs it lacks.
func TestTheCollectorReadsNothingOfASkippedRepository(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.SkipRepositories = []string{"acme/repo-1"}
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := []raw.RawSkipped{{Repo: "acme/repo-1", Issues: []string{"ACME-1"}}}
	if !reflect.DeepEqual(collected.Skipped, want) {
		t.Errorf("Collected.Skipped = %+v, want %+v", collected.Skipped, want)
	}
	if len(collected.Repositories) != 0 {
		t.Errorf("Collected.Repositories = %v, want none read", collected.Repositories)
	}
	for _, sent := range fixture.github.all() {
		t.Errorf("the collector read %s of GitHub, and acme/repo-1 is a repository it reads nothing of", sent.path)
	}
	if argv := fixture.gitCommands(); len(argv) > 0 {
		t.Errorf("the collector ran %d git commands, and acme/repo-1 is a repository it reads nothing of: %v",
			len(argv), argv[0])
	}
	built, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the collected raw directory: %v", err)
	}
	lacks := slices.ContainsFunc(built.Unreadable, func(input window.UnreadableInput) bool {
		return input.Kind == "repository" && input.Subject == "acme/repo-1" && input.Reason == "skipped" &&
			input.Detail == "named by ACME-1"
	})
	if !lacks {
		t.Errorf("the window lacks %+v, want acme/repo-1 as a repository skipped and named by ACME-1", built.Unreadable)
	}
}

// A collect against the fakes and a repository of git's own writes a raw directory that build
// reads: the window it builds holds the project's issue, its pull requests with their heads and
// git's verdicts of them, the queue's entries and settings, the ancestor Dispatch does not have,
// and it reads back from the file it is written to.
func TestTheCollectorWritesAWindowThatBuilds(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !slices.Equal(collected.Repositories, []string{"acme/repo-1"}) {
		t.Errorf("Collected.Repositories = %v, want [acme/repo-1]", collected.Repositories)
	}
	built, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the collected raw directory: %v", err)
	}
	file := filepath.Join(t.TempDir(), "w.json.gz")
	sum, size, err := window.Write(file, built)
	if err != nil {
		t.Fatalf("window.Write: %v", err)
	}
	if size <= 0 {
		t.Errorf("the window file is %d bytes", size)
	}
	w, read, err := window.Read(file, sum)
	if err != nil {
		t.Fatalf("window.Read: %v", err)
	}
	if read != sum {
		t.Errorf("window.Read gives the sha256 %s, want %s", read, sum)
	}

	if w.Project != "ACME" {
		t.Errorf("Project = %q, want ACME", w.Project)
	}
	if len(w.Parts) != 1 || w.Parts[0].Rule != "legion-v20.42.5" {
		t.Errorf("Parts = %+v, want one part under legion-v20.42.5", w.Parts)
	}
	if len(w.Boots) != 1 {
		t.Errorf("Boots = %+v, want the one boot of the log", w.Boots)
	}
	if w.Issues["ACME-1"] == nil {
		t.Fatalf("the window holds no ACME-1; it holds %v", issueKeys(w))
	}
	if !slices.Equal(w.MissingAncestors, []string{"OTHERA-99"}) {
		t.Errorf("MissingAncestors = %v, want [OTHERA-99]: Dispatch has no OTHERA-99", w.MissingAncestors)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil {
		t.Fatalf("the window holds no repository acme/repo-1")
	}
	if repo.BaseBranch != "main" {
		t.Errorf("BaseBranch = %q, want main", repo.BaseBranch)
	}
	if len(repo.QueueSettings) != 1 || repo.QueueSettings[0].Source != "taken" {
		t.Errorf("QueueSettings = %+v, want one taken from the branch's rules, since GitHub refuses the history",
			repo.QueueSettings)
	} else if params := repo.QueueSettings[0].Params; params == nil || params.MaxEntriesToBuild != 5 {
		t.Errorf("the queue's parameters = %+v, want max_entries_to_build 5", params)
	}
	if len(repo.MergeGroups) != 2 {
		t.Errorf("MergeGroups = %+v, want the two the window's runs give", repo.MergeGroups)
	}

	numbers := make([]int, 0, len(repo.PullRequests))
	for _, pull := range repo.PullRequests {
		numbers = append(numbers, pull.Number)
	}
	slices.Sort(numbers)
	if !slices.Equal(numbers, []int{10, 20, 77}) {
		t.Errorf("the repository's pull requests = %v, want [10 20 77]: the window's two and the queue's other entry",
			numbers)
	}

	ten := pullRequest(t, repo, 10)
	if ten.Issue != "ACME-1" {
		t.Errorf("#10's issue = %q, want ACME-1", ten.Issue)
	}
	if len(ten.QueueStays) != 1 || !ten.QueueStays[0].Merged {
		t.Errorf("#10's queue stays = %+v, want the one it merged from", ten.QueueStays)
	}
	if len(ten.Reviews) != 1 || ten.Reviews[0].State != "approved" {
		t.Errorf("#10's reviews = %+v, want the one approval of its timeline", ten.Reviews)
	}
	head := headOf(t, ten, fixture.head10)
	if head.MergeBase != fixture.base1 {
		t.Errorf("#10's head's merge base = %q, want the first base commit %q", head.MergeBase, fixture.base1)
	}
	if len(head.Verdicts) != 1 || !head.Verdicts[0].Conflict || head.Verdicts[0].PathCount != 1 {
		t.Errorf("#10's head = %+v, want one verdict, a conflict in one path against the second base commit; "+
			"the window lacks %+v", head, w.Unreadable)
	} else if base := repo.BaseCommits[head.Verdicts[0].Base]; base.SHA != fixture.base2 {
		t.Errorf("#10's head's verdict stands at %q, want the second base commit %q", base.SHA, fixture.base2)
	}

	seventySeven := pullRequest(t, repo, 77)
	if !seventySeven.OtherProject {
		t.Errorf("#77 = %+v, want an entry of no issue of the window", seventySeven)
	}

	if len(repo.PairVerdicts) != 1 {
		t.Fatalf("PairVerdicts = %+v, want the one pair whose stretches overlap and whose paths meet", repo.PairVerdicts)
	}
	pair := repo.PairVerdicts[0]
	if pair.PR1 != 10 || pair.PR2 != 20 || !pair.Conflict || pair.PathCount != 1 {
		t.Errorf("the pair verdict = %+v, want #10 with #20 conflicting in one path", pair)
	}
	if got := repo.HeadSHAs[pair.Head1]; got != fixture.head10 {
		t.Errorf("the pair's first head = %q, want %q", got, fixture.head10)
	}
	if got := repo.HeadSHAs[pair.Head2]; got != fixture.head20 {
		t.Errorf("the pair's second head = %q, want %q", got, fixture.head20)
	}
}

// GitHub renamed a repository, and the window's inputs name it under both names: a line of the
// daemon's holds a read of a merge state under the name it was renamed from, and the project's
// issue names the name it has now. The collector resolves the name of each repository before it
// reads it, reads the repository once under the canonical name GitHub answers with, writes every
// file under that name, and records the rename in the raw directory's manifest, so the window
// built from it holds the repository once, under its canonical name, and reads the clone given
// under either name.
func TestTheCollectorReadsARenamedRepositoryOnceUnderItsNewName(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureNamed(t, out, "acme-old/repo-1")
	fixture.cfg.GitDirs = map[string]string{"acme-old/repo-1": fixture.clone}
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !slices.Equal(collected.Repositories, []string{"acme/repo-1"}) {
		t.Errorf("Collected.Repositories = %v, want [acme/repo-1]", collected.Repositories)
	}
	if collected.PullRequests != 3 {
		t.Errorf("the collection read %d pull requests, want the three of acme/repo-1, each read once",
			collected.PullRequests)
	}
	var old []string
	for _, sent := range fixture.github.all() {
		if strings.HasPrefix(sent.path, "/repos/acme-old/repo-1") {
			old = append(old, sent.path)
		}
	}
	if !slices.Equal(old, []string{"/repos/acme-old/repo-1"}) {
		t.Errorf("the collector read %v of acme-old/repo-1, want the one read that resolves its name", old)
	}
	for _, name := range slices.Sorted(maps.Keys(collected.Files)) {
		if strings.Contains(name, "acme-old__repo-1") {
			t.Errorf("the collector wrote %s, and it read the repository under acme/repo-1", name)
		}
	}
	if _, held := collected.Files["pulls/acme__repo-1/10.json"]; !held {
		t.Errorf("the collector wrote %v, want pulls/acme__repo-1/10.json among them",
			slices.Sorted(maps.Keys(collected.Files)))
	}
	if collected.Verdicts == 0 {
		t.Error("git gave no verdict, and the clone was given under the name GitHub renamed the repository from")
	}

	manifest := rawManifest(t, out)
	wantRenamed := []raw.RawRenamed{{From: "acme-old/repo-1", To: "acme/repo-1"}}
	if !reflect.DeepEqual(manifest.Renamed, wantRenamed) {
		t.Errorf("the manifest records the renames %+v, want %+v", manifest.Renamed, wantRenamed)
	}
	built, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of the collected raw directory: %v", err)
	}
	if got := slices.Sorted(maps.Keys(built.Repositories)); !slices.Equal(got, []string{"acme/repo-1"}) {
		t.Errorf("the window holds the repositories %v, want acme/repo-1 alone", got)
	}
	reads := built.Issues["ACME-1"].Timeline.MergeStateReads
	elsewhere := slices.ContainsFunc(reads, func(read window.MergeStateRead) bool { return read.Repo != "acme/repo-1" })
	if len(reads) != 2 || elsewhere {
		t.Errorf("ACME-1's merge state reads are %+v, want the log's two, each of acme/repo-1, the name it was "+
			"renamed to", reads)
	}
	wantInput := window.UnreadableInput{Kind: "repository", Subject: "acme-old/repo-1", Reason: "renamed",
		Detail: "GitHub renamed it to acme/repo-1, which the collection read it under"}
	if !slices.Contains(built.Unreadable, wantInput) {
		t.Errorf("the window's inputs are %+v, want %+v among them", built.Unreadable, wantInput)
	}
}

// rawManifest is the manifest of the raw directory the collector wrote.
func rawManifest(t *testing.T, dir string) raw.RawManifest {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, raw.RawManifestFile))
	if err != nil {
		t.Fatalf("read the raw directory's manifest: %v", err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		t.Fatalf("decode the raw directory's manifest: %v", err)
	}
	return manifest
}

// pullRequest is the repository's pull request number, or the test's failure where it holds none.
func pullRequest(t *testing.T, repo *window.Repository, number int) window.PullRequest {
	t.Helper()
	for _, pull := range repo.PullRequests {
		if pull.Number == number {
			return pull
		}
	}
	t.Fatalf("the repository holds no pull request #%d", number)
	return window.PullRequest{}
}

// headOf is the pull request's head sha, or the test's failure where it holds none.
func headOf(t *testing.T, pull window.PullRequest, sha string) window.PRHead {
	t.Helper()
	for _, head := range pull.Heads {
		if head.SHA == sha {
			return head
		}
	}
	t.Fatalf("#%d holds no head %s; it holds %+v", pull.Number, sha, pull.Heads)
	return window.PRHead{}
}

// issueKeys is the keys of the window's issues, sorted, for a failure that names what it holds.
func issueKeys(w window.Window) []string {
	keys := make([]string, 0, len(w.Issues))
	for key := range w.Issues {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
