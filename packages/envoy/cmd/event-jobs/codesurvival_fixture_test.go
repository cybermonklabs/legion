package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const survivalRepo = "example-org/example-repo"

// survivalT0 is the repository's start in these tests; at gives a time days after it.
var survivalT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func at(days float64) time.Time { return survivalT0.Add(time.Duration(days * float64(24*time.Hour))) }

// lines is the text of lines from through to of a file, each naming the file and its number, so
// a line's text never repeats across files.
func lines(file string, from, to int) string {
	var text strings.Builder
	for n := from; n <= to; n++ {
		fmt.Fprintf(&text, "%s-%d\n", file, n)
	}
	return text.String()
}

// gitTestEnvironment is the environment the fixture's git runs in: a home of the test's own and
// none of this machine's git configuration, so it reads no person's or pod's settings.
func gitTestEnvironment(t *testing.T) []string {
	home := t.TempDir()
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=Example", "GIT_AUTHOR_EMAIL=example@example.com",
		"GIT_COMMITTER_NAME=Example", "GIT_COMMITTER_EMAIL=example@example.com"}
}

// survivalRemote is a bare repository the job clones from a file:// base, and a work tree whose
// commits a test pushes to its main branch.
type survivalRemote struct {
	t          *testing.T
	base       string
	bare, work string
	env        []string
}

func newSurvivalRemote(t *testing.T, repository string) *survivalRemote {
	t.Helper()
	root := t.TempDir()
	r := &survivalRemote{t: t, base: "file://" + filepath.Join(root, "remotes"), bare: filepath.Join(root, "remotes", repository+".git"),
		work: filepath.Join(root, "work"), env: gitTestEnvironment(t)}
	if err := os.MkdirAll(r.bare, 0o755); err != nil {
		t.Fatal(err)
	}
	r.git(root, nil, "init", "-q", "--bare", "--initial-branch=main", r.bare)
	r.git(root, nil, "init", "-q", "--initial-branch=main", r.work)
	return r
}

func (r *survivalRemote) git(dir string, env []string, args ...string) string {
	r.t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(slices.Clip(r.env), env...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func dated(when time.Time) []string {
	date := when.Format(time.RFC3339)
	return []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
}

// commit gives each file of files its whole text, or deletes it where the text is "", and commits
// on the work tree's head with committer time when, as a squash merge lands.
func (r *survivalRemote) commit(when time.Time, message string, files map[string]string) string {
	r.t.Helper()
	for name, text := range files {
		file := filepath.Join(r.work, name)
		var err error
		if text == "" {
			err = os.Remove(file)
		} else if err = os.MkdirAll(filepath.Dir(file), 0o755); err == nil {
			err = os.WriteFile(file, []byte(text), 0o644)
		}
		if err != nil {
			r.t.Fatal(err)
		}
	}
	r.git(r.work, nil, "add", "-A")
	r.git(r.work, dated(when), "commit", "-q", "--allow-empty", "-m", message)
	return r.git(r.work, nil, "rev-parse", "HEAD")
}

// merge commits second's tree with parents first and second, in that order, at when.
func (r *survivalRemote) merge(when time.Time, first, second string) string {
	r.t.Helper()
	return r.git(r.work, dated(when), "commit-tree", second+"^{tree}", "-p", first, "-p", second, "-m", "merge")
}

// push sets the remote's main branch to sha, whatever it held.
func (r *survivalRemote) push(sha string) {
	r.t.Helper()
	r.git(r.work, nil, "push", "-q", "--force", r.bare, sha+":refs/heads/main")
}

// survivalHistory is the main branch most tests measure, with its commits' SHAs:
//
//	c0  before the start   base.txt: 5 lines
//	m1  #1 at day 1        adds f1.txt (10 lines)
//	m2  #2 at day 2        adds f2.txt (8 lines); removes f1's lines 1-3
//	d   no pull request    day 3: moves f2.txt to docs/f2.txt and removes its lines 1-2
//	e   no pull request    day 3.5: changes nothing
//	m3  #3 at day 4        adds f3.txt (4 lines); removes f1's line 4 and f2's line 3
//	m4  #4 at day 40       adds f4.txt (2 lines); removes f1's lines 5-6, after #1's mark
type survivalHistory struct {
	remote                   *survivalRemote
	c0, m1, m2, d, e, m3, m4 string
}

func buildSurvivalHistory(t *testing.T) *survivalHistory {
	t.Helper()
	r := newSurvivalRemote(t, survivalRepo)
	h := &survivalHistory{remote: r}
	h.c0 = r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	h.m1 = r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	h.m2 = r.commit(at(2), "second", map[string]string{"f2.txt": lines("f2", 1, 8), "f1.txt": lines("f1", 4, 10)})
	h.d = r.commit(at(3), "direct", map[string]string{"f2.txt": "", "docs/f2.txt": lines("f2", 3, 8)})
	h.e = r.commit(at(3.5), "empty", nil)
	h.m3 = r.commit(at(4), "third", map[string]string{"f1.txt": lines("f1", 5, 10), "docs/f2.txt": lines("f2", 4, 8), "f3.txt": lines("f3", 1, 4)})
	h.m4 = r.commit(at(40), "fourth", map[string]string{"f1.txt": lines("f1", 7, 10), "f4.txt": lines("f4", 1, 2)})
	r.push(h.m4)
	return h
}

// The titles and bodies of the history's pull requests, which no written row may hold.
const (
	title1   = "EXAMPLE-1: first change"
	body1    = "Adds f1.\n\nDispatch: EXAMPLE-1\n"
	title2   = "Second change for EXAMPLE-2"
	body2    = "Refs EXAMPLE-20."
	title3   = "Third change"
	cutBody3 = "The first part of a long body"
	body3    = "The first part of a long body, and the rest of it.\n\nDispatch: EXAMPLE-3\n"
	title4   = "EXAMPLE-4: fourth change"
	body4    = "Adds f4."
	// retitled1 is #1's title on GitHub, edited after the merge the store recorded.
	retitled1 = "EXAMPLE-9: first change, retitled"
)

var survivalTexts = []string{title1, body1, title2, body2, title3, cutBody3, body3, title4, body4, retitled1}

// fakeBusMessage is a stored merged pr message: the repository its payload names, as GitHub
// cased it, when the store's stream published it, and the fields the job reads.
type fakeBusMessage struct {
	repo      string
	published time.Time
	pull      pullMessage
}

// storedMessages are the store's merged pr messages of the history, each published when its pull
// request merged: #1, #3 with its body cut, and #4. #2 and the direct commit have none.
func (h *survivalHistory) storedMessages(repo string) []fakeBusMessage {
	return []fakeBusMessage{
		{repo: repo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: h.m1, HeadRef: "legion/EXAMPLE-1-first", Author: "legion-bot", Title: title1, Body: body1}},
		{repo: survivalRepo, published: at(4), pull: pullMessage{Number: 3, MergeCommit: h.m3, HeadRef: "legion/EXAMPLE-3-third", Author: "legion-bot", Title: title3, Body: cutBody3, BodyTruncated: true}},
		{repo: survivalRepo, published: at(40), pull: pullMessage{Number: 4, MergeCommit: h.m4, HeadRef: "legion/EXAMPLE-4-fourth", Author: "legion-bot", Title: title4, Body: body4}},
	}
}

// listedPullJSON is one entry of GitHub's pull request list, in its shape.
func listedPullJSON(number int, title, body, login, headRef, mergeCommit string, mergedAt *time.Time, updated time.Time) map[string]any {
	entry := map[string]any{
		"number": number, "state": "closed", "title": title, "body": body,
		"html_url":         fmt.Sprintf("https://github.com/%s/pull/%d", survivalRepo, number),
		"user":             map[string]any{"login": login, "type": "User"},
		"head":             map[string]any{"ref": headRef, "sha": strings.Repeat("e", 40)},
		"base":             map[string]any{"ref": "main"},
		"merge_commit_sha": mergeCommit, "merged_at": nil,
		"updated_at": updated.Format(time.RFC3339), "closed_at": updated.Format(time.RFC3339),
	}
	if mergedAt != nil {
		entry["merged_at"] = mergedAt.Format(time.RFC3339)
	}
	return entry
}

// githubPages is GitHub's list for the history, newest update first. #5 closed unmerged, and
// GitHub names a merge commit for it all the same. Page 2 ends with a pull request updated before
// the start, so page 3, whose #8 names the direct commit, is past the list's stop.
func (h *survivalHistory) githubPages() [][]map[string]any {
	merged := func(days float64) *time.Time { m := at(days); return &m }
	return [][]map[string]any{
		{
			listedPullJSON(4, title4, body4, "legion-bot", "legion/EXAMPLE-4-fourth", h.m4, merged(40), at(41)),
			listedPullJSON(1, retitled1, body1, "legion-bot", "legion/EXAMPLE-1-first", h.m1, merged(1), at(30)),
			listedPullJSON(3, title3, body3, "legion-bot", "legion/EXAMPLE-3-third", h.m3, merged(4), at(5)),
			listedPullJSON(5, "Abandoned", "Closed unmerged.", "octocat", "feature/abandoned", h.d, nil, at(3)),
		},
		{
			listedPullJSON(2, title2, body2, "octocat", "feature/two", h.m2, merged(2), at(2)),
			listedPullJSON(9, "Older", "Merged before the start.", "octocat", "feature/older", strings.Repeat("9", 40), merged(-6), at(-5)),
		},
		{
			listedPullJSON(8, "Oldest", "Past the stop.", "octocat", "feature/oldest", h.d, merged(-7), at(-6)),
		},
	}
}

// fakeGitHub serves GitHub's pull request list in pages, each naming the next in its Link header
// as GitHub does, single pull requests' bodies, and the pull requests that hold a commit: those a
// test gives answer, and none for any other commit, as GitHub answers for a direct push. It fails
// the test on a request without the token's header, and on a read of a page past stopPage. It
// answers 502 to a read of the pull requests of the commit refused names. passPages, where it
// holds the number of a read of the list (1 for the first read of its page 1), are that read's
// pages in place of pages.
type fakeGitHub struct {
	t         *testing.T
	token     string
	pages     [][]map[string]any
	passPages map[int][][]map[string]any
	stopPage  int
	bodies    map[string]string
	server    *httptest.Server

	mu          sync.Mutex
	commits     map[string][]map[string]any
	refused     string
	requests    int
	listReads   int
	listPasses  int
	bodyReads   []string
	commitReads []string
}

func newFakeGitHub(t *testing.T, token string, pages [][]map[string]any, stopPage int, bodies map[string]string) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{t: t, token: token, pages: pages, stopPage: stopPage, bodies: bodies, commits: map[string][]map[string]any{}}
	g.server = httptest.NewServer(g)
	t.Cleanup(g.server.Close)
	return g
}

// answer has GitHub list pulls as the pull requests that hold sha.
func (g *fakeGitHub) answer(sha string, pulls ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commits[sha] = pulls
}

// refuse has GitHub answer 502 to each read of sha's pull requests, until a refusal of "".
func (g *fakeGitHub) refuse(sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused = sha
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.requests++
	g.mu.Unlock()
	want := ""
	if g.token != "" {
		want = "Bearer " + g.token
	}
	if got := r.Header.Get("Authorization"); got != want {
		g.t.Errorf("GitHub %s: Authorization %q, want %q", r.URL, got, want)
		http.Error(w, "Bad credentials", http.StatusUnauthorized)
		return
	}
	list := "/repos/" + survivalRepo + "/pulls"
	switch {
	case r.URL.Path == list:
		query := r.URL.Query()
		for name, value := range map[string]string{"state": "closed", "sort": "updated", "direction": "desc", "per_page": "100"} {
			if query.Get(name) != value {
				g.t.Errorf("GitHub list %s: %s=%q, want %q", r.URL, name, query.Get(name), value)
			}
		}
		page := 1
		if query.Has("page") {
			page, _ = strconv.Atoi(query.Get("page"))
		}
		g.mu.Lock()
		g.listReads++
		if page == 1 {
			g.listPasses++
		}
		pages := g.pages
		if passPages, ok := g.passPages[g.listPasses]; ok {
			pages = passPages
		}
		g.mu.Unlock()
		if page > g.stopPage || page < 1 || page > len(pages) {
			g.t.Errorf("GitHub list: read page %d, past page %d, the last one the read needs", page, g.stopPage)
			http.NotFound(w, r)
			return
		}
		if page < len(pages) {
			next := fmt.Sprintf("%s%s?direction=desc&page=%d&per_page=100&sort=updated&state=closed", g.server.URL, list, page+1)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next", <%s>; rel="last"`, next, next))
		}
		_ = json.NewEncoder(w).Encode(pages[page-1])
	case path.Dir(r.URL.Path) == list:
		number := path.Base(r.URL.Path)
		body, ok := g.bodies[number]
		if !ok {
			g.t.Errorf("GitHub: read pull request %s, which the test does not serve", number)
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		g.bodyReads = append(g.bodyReads, number)
		g.mu.Unlock()
		n, _ := strconv.Atoi(number)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "closed", "body": body})
	case strings.HasPrefix(r.URL.Path, "/repos/"+survivalRepo+"/commits/") && path.Base(r.URL.Path) == "pulls":
		sha := path.Base(path.Dir(r.URL.Path))
		g.mu.Lock()
		g.commitReads = append(g.commitReads, sha)
		pulls, refused := append([]map[string]any{}, g.commits[sha]...), sha == g.refused
		g.mu.Unlock()
		if refused {
			http.Error(w, "Server Error", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(pulls)
	default:
		g.t.Errorf("GitHub: unexpected request %s", r.URL)
		http.NotFound(w, r)
	}
}

func (g *fakeGitHub) client() githubClient {
	return newGitHubClient(g.server.URL, g.token, g.server.Client().Transport)
}

// codeSchema holds the fixture's table and view columns and the job's grants: the tables it may
// read, insert into and sync.
type codeSchema struct {
	columns              map[string][]string
	reads, writes, syncs []string
}

var (
	createTable = regexp.MustCompile(`(?s)^CREATE TABLE IF NOT EXISTS events\.(\w+) \((.*)\) ENGINE = `)
	createView  = regexp.MustCompile(`(?s)^CREATE OR REPLACE VIEW events\.(\w+)\s+DEFINER = CURRENT_USER SQL SECURITY DEFINER AS\s+SELECT\s+(.*?)\s+FROM\s`)
	eventsTable = regexp.MustCompile(`\bevents\.(\w+)`)
	alterTable  = regexp.MustCompile(`(?s)^ALTER TABLE events\.(\w+)\s+(.*)$`)
	addColumn   = regexp.MustCompile(`^ADD COLUMN IF NOT EXISTS (\w+) `)
	grantTable  = regexp.MustCompile(`^GRANT ([A-Z, ]+) ON events\.(\w+) TO events_code_survival$`)
)

// testSchema reads the SQL fixture once. An unrecognized statement fails the test.
var testSchema = sync.OnceValues(func() (codeSchema, error) {
	schema := codeSchema{columns: map[string][]string{}}
	for _, file := range []string{"testdata/schema.sql"} {
		text, err := os.ReadFile(file)
		if err != nil {
			return codeSchema{}, err
		}
		for statement := range strings.SplitSeq(string(text), ";") {
			var code []string
			for line := range strings.Lines(statement) {
				if !strings.HasPrefix(strings.TrimSpace(line), "--") {
					code = append(code, line)
				}
			}
			statement = strings.TrimSpace(strings.Join(code, ""))
			create, view := createTable.FindStringSubmatch(statement), createView.FindStringSubmatch(statement)
			alter, grant := alterTable.FindStringSubmatch(statement), grantTable.FindStringSubmatch(statement)
			switch {
			case statement == "" || strings.HasPrefix(statement, "CREATE USER "):
			case statement == "GRANT SELECT ON system.columns TO events_code_survival",
				statement == "GRANT SELECT ON system.processes TO events_code_survival",
				statement == "GRANT SELECT ON system.replicas TO events_code_survival":
			case create != nil:
				for _, column := range topLevel(create[2]) {
					schema.columns[create[1]] = append(schema.columns[create[1]], strings.Fields(column)[0])
				}
			case view != nil:
				for _, column := range topLevel(view[2]) {
					fields := strings.Fields(column)
					schema.columns[view[1]] = append(schema.columns[view[1]], fields[len(fields)-1])
				}
			case alter != nil:
				for _, clause := range topLevel(alter[2]) {
					added := addColumn.FindStringSubmatch(strings.TrimSpace(clause))
					if added == nil {
						return codeSchema{}, fmt.Errorf("%s: %q adds no column", file, clause)
					}
					schema.columns[alter[1]] = append(schema.columns[alter[1]], added[1])
				}
			case grant != nil:
				for privilege := range strings.SplitSeq(grant[1], ",") {
					switch strings.TrimSpace(privilege) {
					case "SELECT":
						schema.reads = append(schema.reads, grant[2])
					case "INSERT":
						schema.writes = append(schema.writes, grant[2])
					case "SYSTEM SYNC REPLICA":
						schema.syncs = append(schema.syncs, grant[2])
					default:
						return codeSchema{}, fmt.Errorf("%s: %q grants %q", file, statement, privilege)
					}
				}
			default:
				return codeSchema{}, fmt.Errorf("%s: %q is a statement the test cannot read", file, statement)
			}
		}
	}
	return schema, nil
})

// topLevel splits list at its commas outside parentheses.
func topLevel(list string) []string {
	var parts []string
	depth, from := 0, 0
	for i, r := range list {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, list[from:i])
				from = i + 1
			}
		}
	}
	return append(parts, list[from:])
}

type linesRecord struct {
	Project       string   `json:"project"`
	Repository    string   `json:"repository"`
	PullRequest   uint64   `json:"pull_request"`
	MergedAt      string   `json:"merged_at"`
	CountedAt     string   `json:"counted_at"`
	LinesAdded    uint64   `json:"lines_added"`
	LinesSurvived uint64   `json:"lines_survived"`
	MergeCommit   string   `json:"merge_commit"`
	HeadBranch    string   `json:"head_branch"`
	Login         string   `json:"login"`
	IssueKeys     []string `json:"issue_keys"`
	TrailerKeys   []string `json:"trailer_keys"`
	Gone          uint8    `json:"gone"`
}

type removalRecord struct {
	Repository         string   `json:"repository"`
	PullRequest        uint64   `json:"pull_request"`
	CountedAt          string   `json:"counted_at"`
	Remover            uint64   `json:"remover"`
	RemoverMergeCommit string   `json:"remover_merge_commit"`
	RemoverMergedAt    string   `json:"remover_merged_at"`
	RemoverHeadBranch  string   `json:"remover_head_branch"`
	RemoverLogin       string   `json:"remover_login"`
	RemoverIssueKeys   []string `json:"remover_issue_keys"`
	RemoverTrailerKeys []string `json:"remover_trailer_keys"`
	LinesRemoved       uint64   `json:"lines_removed"`
}

type tipRecord struct {
	Repository string `json:"repository"`
	ReadAt     string `json:"read_at"`
	Tip        string `json:"tip"`
	StartAt    string `json:"start_at"`
}

// survivalView is what a reader takes of one repository's committed rows: each pull request's
// newest code_line_versions row of a committed run, and the code_removals rows of that row's
// measurement, by remover, each with its counted_at left out so two runs at different times
// compare.
type survivalView struct {
	lines    map[uint64]linesRecord
	removals map[uint64][]removalRecord
}

// committedStamps is the stamps of the repository's committed runs: those its code_tips rows read.
func committedStamps(tips []tipRecord, repository string) map[string]bool {
	committed := map[string]bool{}
	for _, tip := range tips {
		if tip.Repository == repository {
			committed[tip.ReadAt] = true
		}
	}
	return committed
}

// newestLines is each pull request's newest code_line_versions row of a committed run of the
// repository: a stopped run's rows are left out before the newest is chosen.
func newestLines(lines []linesRecord, tips []tipRecord, repository string) map[uint64]linesRecord {
	committed := committedStamps(tips, repository)
	newest := map[uint64]linesRecord{}
	for _, row := range lines {
		if old, ok := newest[row.PullRequest]; row.Repository == repository && committed[row.CountedAt] && (!ok || row.CountedAt >= old.CountedAt) {
			newest[row.PullRequest] = row
		}
	}
	return newest
}

func viewOf(lines []linesRecord, removals []removalRecord, tips []tipRecord, repository string) survivalView {
	view := survivalView{lines: newestLines(lines, tips, repository), removals: map[uint64][]removalRecord{}}
	for number, row := range view.lines {
		for _, removal := range removals {
			if removal.Repository == repository && removal.PullRequest == number && removal.CountedAt == row.CountedAt {
				removal.CountedAt = ""
				view.removals[number] = append(view.removals[number], removal)
			}
		}
		sort.Slice(view.removals[number], func(a, b int) bool { return view.removals[number][a].Remover < view.removals[number][b].Remover })
		row.CountedAt = ""
		view.lines[number] = row
	}
	return view
}

// without is the view less the pull requests numbers names.
func (v survivalView) without(numbers ...uint64) survivalView {
	kept := survivalView{lines: maps.Clone(v.lines), removals: maps.Clone(v.removals)}
	for _, number := range numbers {
		delete(kept.lines, number)
		delete(kept.removals, number)
	}
	return kept
}

func (v survivalView) String() string {
	var text strings.Builder
	for _, number := range slices.Sorted(maps.Keys(v.lines)) {
		fmt.Fprintf(&text, "\n  #%d %+v", number, v.lines[number])
		for _, removal := range v.removals[number] {
			fmt.Fprintf(&text, "\n      removal %+v", removal)
		}
	}
	return text.String()
}

func equalViews(a, b survivalView) bool {
	if len(a.lines) != len(b.lines) {
		return false
	}
	for number, row := range a.lines {
		other, ok := b.lines[number]
		if !ok || fmt.Sprintf("%#v", row) != fmt.Sprintf("%#v", other) || fmt.Sprintf("%#v", a.removals[number]) != fmt.Sprintf("%#v", b.removals[number]) {
			return false
		}
	}
	return true
}

// historyLines and historyRemovals are the history's rows once every pull request is measured,
// counted by hand from the history's diagram.
func (h *survivalHistory) historyLines() map[uint64]linesRecord {
	return map[uint64]linesRecord{
		1: {Repository: survivalRepo, PullRequest: 1, MergedAt: "2026-01-02 00:00:00.000", LinesAdded: 10, LinesSurvived: 6, MergeCommit: h.m1,
			HeadBranch: "legion/EXAMPLE-1-first", Login: "legion-bot", IssueKeys: []string{"EXAMPLE-1"}, TrailerKeys: []string{"EXAMPLE-1"}},
		2: {Repository: survivalRepo, PullRequest: 2, MergedAt: "2026-01-03 00:00:00.000", LinesAdded: 8, LinesSurvived: 5, MergeCommit: h.m2,
			HeadBranch: "feature/two", Login: "octocat", IssueKeys: []string{"EXAMPLE-2", "EXAMPLE-20"}, TrailerKeys: []string{}},
		3: {Repository: survivalRepo, PullRequest: 3, MergedAt: "2026-01-05 00:00:00.000", LinesAdded: 4, LinesSurvived: 4, MergeCommit: h.m3,
			HeadBranch: "legion/EXAMPLE-3-third", Login: "legion-bot", IssueKeys: []string{"EXAMPLE-3"}, TrailerKeys: []string{"EXAMPLE-3"}},
		4: {Repository: survivalRepo, PullRequest: 4, MergedAt: "2026-02-10 00:00:00.000", LinesAdded: 2, LinesSurvived: 2, MergeCommit: h.m4,
			HeadBranch: "legion/EXAMPLE-4-fourth", Login: "legion-bot", IssueKeys: []string{"EXAMPLE-4"}, TrailerKeys: []string{}},
	}
}

func (h *survivalHistory) removedBy2(pr uint64, lines uint64) removalRecord {
	return removalRecord{Repository: survivalRepo, PullRequest: pr, Remover: 2, RemoverMergeCommit: h.m2, RemoverMergedAt: "2026-01-03 00:00:00.000",
		RemoverHeadBranch: "feature/two", RemoverLogin: "octocat", RemoverIssueKeys: []string{"EXAMPLE-2", "EXAMPLE-20"}, RemoverTrailerKeys: []string{}, LinesRemoved: lines}
}

func (h *survivalHistory) removedBy3(pr uint64, lines uint64) removalRecord {
	return removalRecord{Repository: survivalRepo, PullRequest: pr, Remover: 3, RemoverMergeCommit: h.m3, RemoverMergedAt: "2026-01-05 00:00:00.000",
		RemoverHeadBranch: "legion/EXAMPLE-3-third", RemoverLogin: "legion-bot", RemoverIssueKeys: []string{"EXAMPLE-3"}, RemoverTrailerKeys: []string{"EXAMPLE-3"}, LinesRemoved: lines}
}

// historyView is the whole history measured: #1 lost 3 lines to #2 and 1 to #3 by its mark (#4's
// removal falls after it); #2 lost 2 to the direct commit, which writes no row, and 1 to #3.
func (h *survivalHistory) historyView() survivalView {
	return survivalView{lines: h.historyLines(), removals: map[uint64][]removalRecord{
		1: {h.removedBy2(1, 3), h.removedBy3(1, 1)},
		2: {h.removedBy3(2, 1)},
	}}
}

// gone is row as a gone row writes it: its facts, no lines.
func gone(row linesRecord) linesRecord {
	row.LinesAdded, row.LinesSurvived, row.Gone = 0, 0, 1
	return row
}

// fakeCodeStore holds the events tables as the job reads and writes them. Each insert is read as
// ClickHouse reads JSONEachRow: a row whose columns are not exactly those the job's test schema
// gives its table fails the test, as does an insert into a table the schema does not let the job's
// user insert into, and an insert of a run's result before the run settled the store.
type fakeCodeStore struct {
	t        *testing.T
	listed   []listedRepository
	messages []fakeBusMessage
	// refuse is a table whose every insert fails, as it does when the store cannot take it.
	refuse string
	// lose is a table whose every insert the store takes and whose answer is lost: the run reads
	// an error.
	lose string
	// settleErr fails settle, as a sync that fails or times out does, or a statement of the job's
	// login that survives its kill.
	settleErr error
	// late is inserts of an earlier run that land after the run stopped: a part that waited for its
	// quorum, or an insert that was still running. settle takes them in, as its sync and its kill
	// do. With lateAfterStamp, the control, they land just after the run read its newest stamp,
	// as they would with no sync and no kill.
	late           []fakeInsert
	lateAfterStamp bool
	// lacks is what the store's columns read does not see: a table, or a table's column as
	// "table.column".
	lacks []string

	settled bool
	// sent is the table of each insert the run sent, in order, one the store refused included.
	sent     []string
	inserts  []fakeInsert
	lines    []linesRecord
	removals []removalRecord
	tips     []tipRecord
	answers  []commitPullRow
}

type fakeInsert struct {
	table, body string
}

func (f *fakeCodeStore) settle(context.Context) error {
	if f.settleErr != nil {
		return f.settleErr
	}
	f.settled = true
	if !f.lateAfterStamp {
		f.land()
	}
	return nil
}

// land stores the late inserts.
func (f *fakeCodeStore) land() {
	for _, late := range f.late {
		f.store(late.table, late.body)
	}
	f.late = nil
}

// newestStamp is the newest stamp of the repository's rows in any table a run writes, committed
// or not.
func (f *fakeCodeStore) newestStamp(_ context.Context, repository string) (int64, error) {
	var newest int64
	stamp := func(repo, at string) {
		if repo == repository {
			newest = max(newest, f.millis(at))
		}
	}
	for _, row := range f.lines {
		stamp(row.Repository, row.CountedAt)
	}
	for _, row := range f.removals {
		stamp(row.Repository, row.CountedAt)
	}
	for _, row := range f.tips {
		stamp(row.Repository, row.ReadAt)
	}
	if f.lateAfterStamp {
		f.land()
	}
	return newest, nil
}

// columns answers, as system.columns does for the job's login, the columns of each of tables the
// job's test schema creates and lets events_code_survival read or insert into.
func (f *fakeCodeStore) columns(_ context.Context, tables []string) (map[string][]string, error) {
	schema, err := testSchema()
	if err != nil {
		return nil, err
	}
	found := map[string][]string{}
	for _, table := range tables {
		columns, ok := schema.columns[table]
		if !ok || slices.Contains(f.lacks, table) || !slices.Contains(schema.reads, table) && !slices.Contains(schema.writes, table) {
			continue
		}
		found[table] = slices.DeleteFunc(slices.Clone(columns), func(column string) bool { return slices.Contains(f.lacks, table+"."+column) })
	}
	return found, nil
}

func (f *fakeCodeStore) listedRepositories(context.Context) ([]listedRepository, error) {
	return f.listed, nil
}

func (f *fakeCodeStore) keptTip(_ context.Context, repository string) (keptTip, error) {
	var newest tipRecord
	for _, tip := range f.tips {
		if tip.Repository == repository && tip.ReadAt >= newest.ReadAt {
			newest = tip
		}
	}
	if newest.Tip == "" {
		return keptTip{}, nil
	}
	return keptTip{Tip: newest.Tip, StartMillis: f.millis(newest.StartAt)}, nil
}

func (f *fakeCodeStore) storedPulls(_ context.Context, repository string) ([]storedPull, error) {
	newest := newestLines(f.lines, f.tips, repository)
	var stored []storedPull
	for _, number := range slices.Sorted(maps.Keys(newest)) {
		row := newest[number]
		stored = append(stored, storedPull{PullRequest: row.PullRequest, MergeCommit: row.MergeCommit,
			MergedMillis: f.millis(row.MergedAt), HeadBranch: row.HeadBranch, Login: row.Login,
			IssueKeys: row.IssueKeys, TrailerKeys: row.TrailerKeys, Gone: row.Gone})
	}
	return stored, nil
}

func (f *fakeCodeStore) millis(stamp string) int64 {
	at, err := time.Parse("2006-01-02 15:04:05.000", stamp)
	if err != nil {
		f.t.Fatalf("a time column holds %q: %v", stamp, err)
	}
	return at.UnixMilli()
}

// githubCoverage finds the oldest message for any name of the repository.
func (f *fakeCodeStore) githubCoverage(_ context.Context, names []string) (githubCoverage, error) {
	var coverage githubCoverage
	for _, message := range f.messages {
		if !slices.Contains(names, strings.ToLower(message.repo)) {
			continue
		}
		if message.published.IsZero() {
			f.t.Fatalf("the stored message of #%d has no publish time", message.pull.Number)
		}
		if published := message.published.UnixMilli(); coverage.Messages == 0 || published < coverage.OldestMillis {
			coverage.OldestMillis = published
		}
		coverage.Messages++
	}
	return coverage, nil
}

func (f *fakeCodeStore) mergedPulls(_ context.Context, names []string) ([]pullMessage, error) {
	var pulls []pullMessage
	for _, message := range f.messages {
		if slices.Contains(names, strings.ToLower(message.repo)) {
			pulls = append(pulls, message.pull)
		}
	}
	return pulls, nil
}

func (f *fakeCodeStore) commitPulls(_ context.Context, repository string) ([]commitPullRow, error) {
	newest := map[string]commitPullRow{}
	for _, row := range f.answers {
		if old, ok := newest[row.Commit]; row.Repository == repository && (!ok || row.ReadAt >= old.ReadAt) {
			newest[row.Commit] = row
		}
	}
	return slices.Collect(maps.Values(newest)), nil
}

// insert takes an insert as the store does: one whose context has ended is never sent.
func (f *fakeCodeStore) insert(ctx context.Context, table string, body []byte) error {
	f.t.Helper()
	if slices.Contains(runTables, table) && !f.settled {
		f.t.Fatalf("insert into events.%s before the run settled the store", table)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("insert into events.%s: %w", table, err)
	}
	f.sent = append(f.sent, table)
	if table == f.refuse {
		return fmt.Errorf("clickhouse insert %s: Code: 999. DB::Exception: refused", table)
	}
	f.store(table, string(body))
	if table == f.lose {
		return fmt.Errorf("insert into events.%s: send a statement to clickhouse: connection reset", table)
	}
	return nil
}

// store takes one insert's rows into its table.
func (f *fakeCodeStore) store(table, body string) {
	f.t.Helper()
	schema, schemaErr := testSchema()
	if schemaErr != nil {
		f.t.Fatal(schemaErr)
	}
	columns, ok := schema.columns[table]
	if !ok || !slices.Contains(schema.writes, table) {
		f.t.Fatalf("insert into events.%s, which the job's test schema does not let events_code_survival insert into", table)
	}
	f.inserts = append(f.inserts, fakeInsert{table: table, body: body})
	for line := range strings.Lines(body) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			f.t.Fatalf("events.%s row %q: %v", table, line, err)
		}
		if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, slices.Sorted(slices.Values(columns))) {
			f.t.Fatalf("events.%s row has columns %v, want %v", table, got, columns)
		}
		var err error
		switch table {
		case "code_line_versions":
			var row linesRecord
			err = json.Unmarshal([]byte(line), &row)
			f.lines = append(f.lines, row)
		case "code_removals":
			var row removalRecord
			err = json.Unmarshal([]byte(line), &row)
			f.removals = append(f.removals, row)
		case "code_tips":
			var row tipRecord
			err = json.Unmarshal([]byte(line), &row)
			f.tips = append(f.tips, row)
		case "code_commit_pulls":
			var row commitPullRow
			err = json.Unmarshal([]byte(line), &row)
			f.answers = append(f.answers, row)
		default:
			f.t.Fatalf("insert into events.%s, a table this fake does not hold", table)
		}
		if err != nil {
			f.t.Fatalf("events.%s row %q: %v", table, line, err)
		}
	}
}

func (f *fakeCodeStore) view() survivalView { return viewOf(f.lines, f.removals, f.tips, survivalRepo) }

// stampsOf is every stamp of the repository's rows in table, committed or not, in insert order.
func (f *fakeCodeStore) stampsOf(table, repository string) []string {
	var stamps []string
	switch table {
	case "code_line_versions":
		for _, row := range f.lines {
			if row.Repository == repository {
				stamps = append(stamps, row.CountedAt)
			}
		}
	case "code_removals":
		for _, row := range f.removals {
			if row.Repository == repository {
				stamps = append(stamps, row.CountedAt)
			}
		}
	case "code_tips":
		for _, row := range f.tips {
			if row.Repository == repository {
				stamps = append(stamps, row.ReadAt)
			}
		}
	default:
		f.t.Fatalf("stamps of events.%s, a table a run does not write", table)
	}
	return stamps
}

func (f *fakeCodeStore) tipsOf(repository string) []string {
	var tips []string
	for _, tip := range f.tips {
		if tip.Repository == repository {
			tips = append(tips, tip.Tip)
		}
	}
	return tips
}

func listedAt(start time.Time) listedRepository {
	return listedRepository{Project: "EXAMPLE", Repository: survivalRepo, StartMillis: start.UnixMilli()}
}

// survivalJobAt is the job over store, remote and github, at now, cloning under a directory of the
// test's.
func survivalJobAt(t *testing.T, store codeStore, remote *survivalRemote, github *fakeGitHub, now time.Time) *codeSurvivalJob {
	return &codeSurvivalJob{store: store, github: github.client(), gitBase: remote.base, git: "git",
		gitEnv: gitEnvironment(t.TempDir(), github.token), tempDir: t.TempDir(), now: func() time.Time { return now }}
}

// smallHistory is a branch whose first pull request can predate the store's GitHub messages:
//
//	c0  before the start   base.txt: 3 lines
//	m1  #1 at day 5        adds a.txt (6 lines)
//	z   no pull request    day 6: removes a.txt's line 1
//	m2  #2 at day 7        adds b.txt (4 lines); removes a.txt's line 2
type smallHistory struct {
	remote        *survivalRemote
	c0, m1, z, m2 string
}

func buildSmallHistory(t *testing.T) *smallHistory {
	t.Helper()
	r := newSurvivalRemote(t, survivalRepo)
	h := &smallHistory{remote: r}
	h.c0 = r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 3)})
	h.m1 = r.commit(at(5), "one", map[string]string{"a.txt": lines("a", 1, 6)})
	h.z = r.commit(at(6), "direct", map[string]string{"a.txt": lines("a", 2, 6)})
	h.m2 = r.commit(at(7), "two", map[string]string{"b.txt": lines("b", 1, 4), "a.txt": lines("a", 3, 6)})
	r.push(h.m2)
	return h
}

// messages are the store's merged pr messages of the pull requests numbers names, each published
// when it merged. #6 merged on day 3.9, into a branch the chain does not hold.
func (h *smallHistory) messages(numbers ...int) []fakeBusMessage {
	all := map[int]fakeBusMessage{
		1: {published: at(5), pull: pullMessage{Number: 1, MergeCommit: h.m1, HeadRef: "feature/one", Author: "octocat", Title: "EXAMPLE-11: one"}},
		2: {published: at(7), pull: pullMessage{Number: 2, MergeCommit: h.m2, HeadRef: "legion/EXAMPLE-12-two", Author: "legion-bot", Title: "EXAMPLE-12: two", Body: "Dispatch: EXAMPLE-12"}},
		6: {published: at(3.9), pull: pullMessage{Number: 6, MergeCommit: strings.Repeat("6", 40), HeadRef: "feature/elsewhere", Author: "octocat", Title: "Elsewhere"}},
	}
	var messages []fakeBusMessage
	for _, number := range numbers {
		message := all[number]
		message.repo = survivalRepo
		messages = append(messages, message)
	}
	return messages
}

// pullJSON is the entry of GitHub's list for the small history's pull request number.
func (h *smallHistory) pullJSON(number int) map[string]any {
	for _, page := range h.githubPages() {
		for _, entry := range page {
			if entry["number"] == number {
				return entry
			}
		}
	}
	h.remote.t.Fatalf("GitHub's list holds no #%d", number)
	return nil
}

// githubPages is GitHub's list for the small history. A read that looks for #1 stops after page 2,
// whose last pull request was updated before day 4, a day before #1 merged; page 3, whose #5 names
// the direct commit, is past that stop and past the start.
func (h *smallHistory) githubPages() [][]map[string]any {
	merged := func(days float64) *time.Time { m := at(days); return &m }
	return [][]map[string]any{
		{
			listedPullJSON(2, "EXAMPLE-12: two", "Dispatch: EXAMPLE-12", "legion-bot", "legion/EXAMPLE-12-two", h.m2, merged(7), at(8)),
			listedPullJSON(1, "EXAMPLE-11: one", "", "octocat", "feature/one", h.m1, merged(5), at(5.5)),
		},
		{
			listedPullJSON(7, "Abandoned", "", "octocat", "feature/abandoned", strings.Repeat("7", 40), nil, at(4.5)),
			listedPullJSON(6, "Elsewhere", "", "octocat", "feature/elsewhere", strings.Repeat("6", 40), merged(3.9), at(3.9)),
		},
		{
			listedPullJSON(5, "Older", "", "octocat", "feature/older", h.z, merged(2), at(2)),
		},
	}
}

// view is the small history measured: #1 lost a line to the direct commit, which writes no row,
// and one to #2.
func (h *smallHistory) view() survivalView {
	return survivalView{
		lines: map[uint64]linesRecord{
			1: {Repository: survivalRepo, PullRequest: 1, MergedAt: "2026-01-06 00:00:00.000", LinesAdded: 6, LinesSurvived: 4, MergeCommit: h.m1,
				HeadBranch: "feature/one", Login: "octocat", IssueKeys: []string{"EXAMPLE-11"}, TrailerKeys: []string{}},
			2: {Repository: survivalRepo, PullRequest: 2, MergedAt: "2026-01-08 00:00:00.000", LinesAdded: 4, LinesSurvived: 4, MergeCommit: h.m2,
				HeadBranch: "legion/EXAMPLE-12-two", Login: "legion-bot", IssueKeys: []string{"EXAMPLE-12"}, TrailerKeys: []string{"EXAMPLE-12"}},
		},
		removals: map[uint64][]removalRecord{
			1: {{Repository: survivalRepo, PullRequest: 1, Remover: 2, RemoverMergeCommit: h.m2, RemoverMergedAt: "2026-01-08 00:00:00.000",
				RemoverHeadBranch: "legion/EXAMPLE-12-two", RemoverLogin: "legion-bot", RemoverIssueKeys: []string{"EXAMPLE-12"},
				RemoverTrailerKeys: []string{"EXAMPLE-12"}, LinesRemoved: 1}},
		},
	}
}
