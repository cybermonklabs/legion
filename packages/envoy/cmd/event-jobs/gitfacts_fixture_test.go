package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// factsT0 is the day the git facts tests start, after gitBackfillSince; factsAt gives a time days
// after it.
var factsT0 = time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

func factsAt(days float64) time.Time {
	return factsT0.Add(time.Duration(days * float64(24*time.Hour)))
}

func factsStamp(days float64) string { return factsAt(days).Format(millisLayout) }

// reviewerLogin is the login events.review_app_list names legion-reviewer in these tests.
const reviewerLogin = "example-reviewer[bot]"

// checkout sets the remote's work tree to sha, detached, so the next commit is its child.
func (r *survivalRemote) checkout(sha string) {
	r.t.Helper()
	r.git(r.work, nil, "checkout", "-q", "--force", "--detach", sha)
}

// commitOn commits files on parent, as commit does on the work tree's head.
func (r *survivalRemote) commitOn(parent string, when time.Time, message string, files map[string]string) string {
	r.t.Helper()
	r.checkout(parent)
	return r.commit(when, message, files)
}

// forwardMerge merges base into head as a pull request's forward merge does, with git merge; a
// conflict resolves to head's side, as a person resolving it by hand might.
func (r *survivalRemote) forwardMerge(when time.Time, head, base string) string {
	r.t.Helper()
	r.checkout(head)
	r.git(r.work, dated(when), "merge", "-q", "--no-ff", "--no-edit", "-X", "ours", base)
	return r.git(r.work, nil, "rev-parse", "HEAD")
}

// pull sets the remote's refs/pull/<number>/head to sha, as GitHub does for a pull request's head.
func (r *survivalRemote) pull(number int, sha string) {
	r.t.Helper()
	r.git(r.work, nil, "push", "-q", "--force", r.bare, fmt.Sprintf("%s:refs/pull/%d/head", sha, number))
}

// handMergeTree reports whether a hand git merge-tree of a and b conflicts, for a control.
func (r *survivalRemote) handMergeTree(a, b string) bool {
	r.t.Helper()
	cmd := exec.Command("git", "merge-tree", "--write-tree", "--name-only", a, b)
	cmd.Dir, cmd.Env = r.work, r.env
	err := cmd.Run()
	if err != nil && cmd.ProcessState.ExitCode() != 1 {
		r.t.Fatalf("git merge-tree %s %s: %v", a, b, err)
	}
	return err != nil
}

// fakeGitHub for git facts serves the pull requests and reviews of one repository and counts each
// read, so a test can see that a run after the backfill reads nothing.
type factsGitHub struct {
	t      *testing.T
	repo   string
	server *httptest.Server

	mu       sync.Mutex
	pulls    map[uint64]map[string]any
	reviews  map[uint64][]map[string]any
	requests []string
}

func newFactsGitHub(t *testing.T, repo string) *factsGitHub {
	t.Helper()
	g := &factsGitHub{t: t, repo: repo, pulls: map[uint64]map[string]any{}, reviews: map[uint64][]map[string]any{}}
	g.server = httptest.NewServer(g)
	t.Cleanup(g.server.Close)
	return g
}

// addPull has GitHub hold pull request number, created at created, in state (open, closed or
// merged).
func (g *factsGitHub) addPull(number int, created time.Time, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := map[string]any{"number": number, "state": state, "created_at": created.Format(time.RFC3339), "merged_at": nil}
	if state == "merged" {
		p["state"], p["merged_at"] = "closed", created.Add(time.Hour).Format(time.RFC3339)
	}
	g.pulls[uint64(number)] = p
}

// addReview has GitHub hold a review of pull request number.
func (g *factsGitHub) addReview(number int, id uint64, login, state, commit string, submitted time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reviews[uint64(number)] = append(g.reviews[uint64(number)], map[string]any{
		"id": id, "user": map[string]any{"login": login}, "state": state, "commit_id": commit, "submitted_at": submitted.Format(time.RFC3339),
	})
}

func (g *factsGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

func (g *factsGitHub) requested(prefix string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, request := range g.requests {
		if strings.HasPrefix(request, prefix) {
			n++
		}
	}
	return n
}

func (g *factsGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	list := "/repos/" + g.repo + "/pulls"
	query := r.URL.Query()
	switch {
	case !strings.HasPrefix(r.URL.Path, "/repos/"+g.repo+"/"):
		// Another repository's pull requests: GitHub answers 404 to a repository it does not have.
		g.requests = append(g.requests, "other "+r.URL.Path)
		http.NotFound(w, r)
	case r.URL.Path == list:
		var page []map[string]any
		for _, number := range slices.Sorted(maps.Keys(g.pulls)) {
			p := g.pulls[number]
			if query.Get("state") == "open" && p["state"] != "open" {
				continue
			}
			page = append(page, p)
		}
		if query.Get("state") == "all" {
			if query.Get("sort") != "created" || query.Get("direction") != "desc" {
				g.t.Errorf("GitHub list %s: want sort=created&direction=desc", r.URL)
			}
			slices.Reverse(page)
			g.requests = append(g.requests, "list all")
		} else {
			g.requests = append(g.requests, "list open")
		}
		_ = json.NewEncoder(w).Encode(page)
	case path.Base(r.URL.Path) == "reviews" && path.Dir(path.Dir(r.URL.Path)) == list:
		number, _ := strconv.ParseUint(path.Base(path.Dir(r.URL.Path)), 10, 64)
		g.requests = append(g.requests, fmt.Sprintf("reviews %d", number))
		_ = json.NewEncoder(w).Encode(append([]map[string]any{}, g.reviews[number]...))
	case path.Dir(r.URL.Path) == list:
		number, _ := strconv.ParseUint(path.Base(r.URL.Path), 10, 64)
		g.requests = append(g.requests, fmt.Sprintf("pull %d", number))
		p, ok := g.pulls[number]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(p)
	default:
		g.t.Errorf("GitHub: unexpected request %s", r.URL)
		http.NotFound(w, r)
	}
}

func (g *factsGitHub) client() githubClient {
	return newGitHubClient(g.server.URL, "", g.server.Client().Transport)
}

// storedItem is one stored pr or review item, as events.github_pull_items gives it: received is
// the time the listener sent it, written the time the store wrote it, which the job reads of pr
// items alone.
type storedItem struct {
	kind        string
	number      uint64
	state       string
	merged      bool
	reviewID    uint64
	action      string
	reviewState string
	commit      string
	author      string
	submitted   time.Time
	received    time.Time
	written     time.Time
}

// prItem is a pr item the store wrote when the listener sent it.
func prItem(number uint64, state string, received time.Time) storedItem {
	item := storedItem{kind: "pr", number: number, state: state, action: state, received: received, written: received}
	if state == "merged" {
		item.state, item.merged = "closed", true
	}
	return item
}

func reviewOf(number, id uint64, action, state, commit, author string, submitted time.Time) storedItem {
	return storedItem{kind: "review", number: number, reviewID: id, action: action, reviewState: state, commit: commit,
		author: author, submitted: submitted, received: submitted.Add(time.Minute)}
}

// fakeGitStore holds the git facts tables as the job reads and writes them, each read as the
// store reads it with FINAL.
type fakeGitStore struct {
	t      *testing.T
	listed []listedRepository
	apps   []reviewApp
	items  []storedItem
	// roots are the tree roots events.git_pull_roots answers; rootsAvailable false is a store
	// with no tree yet.
	roots          []pullRoot
	rootsAvailable bool
	// refuse is a table whose every insert fails, as one the store did not confirm.
	refuse string
	// lacks is what the store's columns read does not see: a table, or "table.column".
	lacks []string

	quorumRead bool
	sent       []string
	baseRows   []gitBaseCommitRow
	mergeRows  []gitMergeRow
	runRows    []gitPRRunRow
	conflicts  []gitConflictRow
	pairs      []gitPairConflictRow
	fixes      []gitReturnFixRow
	approved   []gitApprovalRow
	runs       []gitRunRow
}

func newFakeGitStore(t *testing.T, repos ...string) *fakeGitStore {
	f := &fakeGitStore{t: t, apps: []reviewApp{}}
	for _, repo := range repos {
		f.listed = append(f.listed, listedRepository{Project: "EXAMPLE", Repository: repo, StartMillis: factsAt(-100).UnixMilli()})
		f.apps = append(f.apps, reviewApp{Repo: repo, Login: reviewerLogin})
	}
	return f
}

// columns answers the columns of each written row and each read column list the job declares.
func (f *fakeGitStore) columns(_ context.Context, tables []string) (map[string][]string, error) {
	found := map[string][]string{}
	for _, table := range tables {
		if slices.Contains(f.lacks, table) {
			continue
		}
		var columns []string
		if row, ok := gitWrittenRows[table]; ok {
			columns = jsonColumns(row)
		}
		columns = append(columns, gitReadOnlyColumns[table]...)
		found[table] = slices.DeleteFunc(columns, func(column string) bool { return slices.Contains(f.lacks, table+"."+column) })
	}
	return found, nil
}

func (f *fakeGitStore) readMergeQuorum(context.Context) error {
	f.quorumRead = true
	return nil
}

func (f *fakeGitStore) listedRepositories(context.Context) ([]listedRepository, error) {
	return f.listed, nil
}

func (f *fakeGitStore) reviewApps(context.Context) ([]reviewApp, error) { return f.apps, nil }

func millisOf(t *testing.T, stamp string) int64 {
	at, err := time.Parse(millisLayout, stamp)
	if err != nil {
		t.Fatalf("stamp %q: %v", stamp, err)
	}
	return at.UnixMilli()
}

func (f *fakeGitStore) lastRun(_ context.Context, repository string) (lastGitRun, error) {
	var last lastGitRun
	for _, run := range f.runs {
		if run.Repo == repository && run.OK == 1 && millisOf(f.t, run.RunAt) >= last.RunMillis {
			last = lastGitRun{Tip: run.Tip, RunMillis: millisOf(f.t, run.RunAt), BackfillMillis: millisOf(f.t, run.BackfillFrom)}
		}
	}
	return last, nil
}

// pullItems is the job's read of events.github_pull_items: the state of each pull request's pr
// item received last, and the newest write of any of its pr items.
func (f *fakeGitStore) pullItems(context.Context, string) ([]pullItem, error) {
	newest := map[uint64]storedItem{}
	written := map[uint64]time.Time{}
	for _, item := range f.items {
		if item.kind != "pr" {
			continue
		}
		if !item.received.Before(newest[item.number].received) {
			newest[item.number] = item
		}
		if item.written.After(written[item.number]) {
			written[item.number] = item.written
		}
	}
	var items []pullItem
	for _, number := range slices.Sorted(maps.Keys(newest)) {
		item := newest[number]
		items = append(items, pullItem{Number: number, State: item.state, Merged: item.merged, WrittenMillis: written[number].UnixMilli()})
	}
	return items, nil
}

func (f *fakeGitStore) reviewItems(context.Context, string) ([]reviewItem, error) {
	var items []reviewItem
	for _, item := range f.items {
		if item.kind == "review" {
			items = append(items, reviewItem{Number: item.number, ReviewID: item.reviewID, Action: item.action, ReviewState: item.reviewState,
				CommitID: item.commit, Author: item.author, SubmittedMillis: item.submitted.UnixMilli()})
		}
	}
	return items, nil
}

func (f *fakeGitStore) firstItem(context.Context, string) (int64, error) {
	var first int64
	for _, item := range f.items {
		if at := item.received.UnixMilli(); first == 0 || at < first {
			first = at
		}
	}
	return first, nil
}

// newestRuns is events.git_pr_runs FINAL: each pull request's row of the newest run_at, the later
// insert where two share it.
func (f *fakeGitStore) newestRuns(repository string) map[uint64]gitPRRunRow {
	newest := map[uint64]gitPRRunRow{}
	for _, run := range f.runRows {
		if kept, ok := newest[run.PR]; run.Repo == repository && (!ok || run.RunAt >= kept.RunAt) {
			newest[run.PR] = run
		}
	}
	return newest
}

func (f *fakeGitStore) prRuns(_ context.Context, repository string) ([]prRun, error) {
	var runs []prRun
	for _, run := range f.newestRuns(repository) {
		runs = append(runs, prRun{PR: run.PR, RunMillis: millisOf(f.t, run.RunAt), HeadSHA: run.HeadSHA, State: run.State})
	}
	return runs, nil
}

func (f *fakeGitStore) conflictStates(_ context.Context, repository string) ([]conflictState, error) {
	newest := map[uint64]gitConflictRow{}
	for _, row := range f.conflicts {
		if kept, ok := newest[row.PR]; row.Repo == repository && (!ok || row.RunAt >= kept.RunAt) {
			newest[row.PR] = row
		}
	}
	var states []conflictState
	for pr, row := range newest {
		states = append(states, conflictState{PR: pr, Conflicted: row.Conflicted})
	}
	return states, nil
}

func (f *fakeGitStore) storedMerges(_ context.Context, repository string) ([]storedMerge, error) {
	var merges []storedMerge
	for _, row := range f.mergeRows {
		if row.Repo == repository {
			merges = append(merges, storedMerge{SHA: row.SHA, Conflicted: row.Conflicted, ConflictFiles: row.ConflictFiles})
		}
	}
	return merges, nil
}

func (f *fakeGitStore) returnFixReviews(_ context.Context, repository string) ([]storedReturnFix, error) {
	var fixes []storedReturnFix
	for _, row := range f.fixes {
		if row.Repo == repository {
			fixes = append(fixes, storedReturnFix{PR: row.PR, ReviewID: row.ReviewID, Reviewer: row.Reviewer,
				ReviewedMillis: millisOf(f.t, row.ReviewedAt), ReviewSHA: row.ReviewSHA})
		}
	}
	return fixes, nil
}

// approvalsFinal is events.git_approvals FINAL: each review's row of the highest dismissed, the
// later insert where two share it.
func (f *fakeGitStore) approvalsFinal(repository string) map[uint64]gitApprovalRow {
	final := map[uint64]gitApprovalRow{}
	for _, row := range f.approved {
		if kept, ok := final[row.ReviewID]; row.Repo == repository && (!ok || row.Dismissed >= kept.Dismissed) {
			final[row.ReviewID] = row
		}
	}
	return final
}

func (f *fakeGitStore) approvals(_ context.Context, repository string) ([]storedApproval, error) {
	var rows []storedApproval
	for id, row := range f.approvalsFinal(repository) {
		rows = append(rows, storedApproval{PR: row.PR, ReviewID: id, Reviewer: row.Reviewer, ApprovedMillis: millisOf(f.t, row.ApprovedAt),
			ApprovedHead: row.ApprovedHead, Dismissed: row.Dismissed})
	}
	return rows, nil
}

func (f *fakeGitStore) pullRoots(_ context.Context, _, _ string) ([]pullRoot, bool, error) {
	return f.roots, f.rootsAvailable, nil
}

func (f *fakeGitStore) insert(_ context.Context, table string, body []byte) error {
	f.sent = append(f.sent, table)
	if table == f.refuse {
		return fmt.Errorf("the store refused an insert into events.%s", table)
	}
	if table == "git_merges" && !f.quorumRead {
		f.t.Errorf("an insert into events.git_merges before the run read its replicas")
	}
	scanner := bufio.NewScanner(strings.NewReader(string(body)))
	scanner.Buffer(nil, 1<<24)
	for scanner.Scan() {
		line := scanner.Bytes()
		var err error
		switch table {
		case "git_base_commits":
			err = decodeAppend(line, &f.baseRows)
		case "git_merges":
			err = decodeAppend(line, &f.mergeRows)
		case "git_pr_runs":
			err = decodeAppend(line, &f.runRows)
		case "git_conflicts":
			err = decodeAppend(line, &f.conflicts)
		case "git_pair_conflicts":
			err = decodeAppend(line, &f.pairs)
		case "git_return_fixes":
			err = decodeAppend(line, &f.fixes)
		case "git_approvals":
			err = decodeAppend(line, &f.approved)
		case "git_runs":
			err = decodeAppend(line, &f.runs)
		default:
			f.t.Fatalf("an insert into events.%s, which the job does not write", table)
		}
		if err != nil {
			f.t.Fatalf("insert into events.%s: %v", table, err)
		}
	}
	return nil
}

// decodeAppend reads line as ClickHouse reads a JSONEachRow row: a field the row type has no
// column for fails it.
func decodeAppend[T any](line []byte, rows *[]T) error {
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	var row T
	if err := decoder.Decode(&row); err != nil {
		return err
	}
	*rows = append(*rows, row)
	return nil
}

// mergesCurrent counts pr's rows of events.git_merges_current: the merges of events.git_merges
// FINAL whose run_at is at or after the pull request's newest events.git_pr_runs run_at.
func (f *fakeGitStore) mergesCurrent(repository string, pr uint64) []string {
	last := f.newestRuns(repository)[pr].RunAt
	var shas []string
	for sha, row := range f.mergesFinal(repository, pr) {
		if row.RunAt >= last {
			shas = append(shas, sha)
		}
	}
	slices.Sort(shas)
	return shas
}

// mergesFinal is events.git_merges FINAL for pr: each merge's row of the newest run_at.
func (f *fakeGitStore) mergesFinal(repository string, pr uint64) map[string]gitMergeRow {
	final := map[string]gitMergeRow{}
	for _, row := range f.mergeRows {
		if kept, ok := final[row.SHA]; row.Repo == repository && row.PR == pr && (!ok || row.RunAt >= kept.RunAt) {
			final[row.SHA] = row
		}
	}
	return final
}

// firstApproval is events.git_first_approvals for pr: its earliest approval not dismissed.
func (f *fakeGitStore) firstApproval(repository string, pr uint64) uint64 {
	var first *gitApprovalRow
	for _, row := range f.approvalsFinal(repository) {
		if row.PR != pr || row.Dismissed == 1 {
			continue
		}
		if first == nil || cmp.Or(strings.Compare(row.ApprovedAt, first.ApprovedAt), cmp.Compare(row.ReviewID, first.ReviewID)) < 0 {
			first = &row
		}
	}
	if first == nil {
		return 0
	}
	return first.ReviewID
}

// conflictsAt answers the events.git_conflicts rows of the run at stamp, by pull request.
func (f *fakeGitStore) conflictsAt(stamp string) map[uint64]gitConflictRow {
	rows := map[uint64]gitConflictRow{}
	for _, row := range f.conflicts {
		if row.RunAt == stamp {
			rows[row.PR] = row
		}
	}
	return rows
}

// runsAt answers the events.git_pr_runs rows of the run at stamp, by pull request.
func (f *fakeGitStore) runsAt(stamp string) map[uint64]gitPRRunRow {
	rows := map[uint64]gitPRRunRow{}
	for _, row := range f.runRows {
		if row.RunAt == stamp {
			rows[row.PR] = row
		}
	}
	return rows
}

// factsFixture is a scripted repository, its GitHub and its store, and a work directory the
// job's clone stays in between runs.
type factsFixture struct {
	t       *testing.T
	remote  *survivalRemote
	github  *factsGitHub
	store   *fakeGitStore
	workDir string
}

func newFactsFixture(t *testing.T) *factsFixture {
	t.Helper()
	return &factsFixture{t: t, remote: newSurvivalRemote(t, survivalRepo), github: newFactsGitHub(t, survivalRepo),
		store: newFakeGitStore(t, survivalRepo), workDir: t.TempDir()}
}

func (x *factsFixture) job(now time.Time) *gitFactsJob {
	return &gitFactsJob{store: x.store, github: x.github.client(), gitBase: x.remote.base, git: "git",
		gitEnv: gitTestEnvironment(x.t), workDir: x.workDir, backfillPRs: map[string][]uint64{}, now: func() time.Time { return now }}
}

// run runs the job at days after factsT0 and fails the test on an error.
func (x *factsFixture) run(days float64) string {
	x.t.Helper()
	if err := x.job(factsAt(days)).run(context.Background()); err != nil {
		x.t.Fatalf("run at day %v: %v", days, err)
	}
	return factsStamp(days)
}
