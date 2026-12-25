package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// mergeReadIssue is the closed issue every merge read test reads the merge of, at generation 3.
const mergeReadIssue = "ACME-1"

// mergeReadStart is when each rig's clock stands as it begins: a UTC day's late evening, so a test
// that waits two days crosses two UTC midnights.
var mergeReadStart = time.Date(2026, 11, 27, 22, 0, 0, 0, time.UTC)

// mergeReadBoard is Dispatch as a merge read reads it: the issue's links, the repository it
// resolves the issue to and its results, each read counted, and each answering failErr while fail
// is set. onIssue, where set, runs once, during the next issue read: a door's write while the read
// is under way.
type mergeReadBoard struct {
	*outboxDispatch
	mu       sync.Mutex
	links    []dispatch.IssueLink
	resolved string
	results  dispatch.IssueResults
	reads    map[string]int
	failErr  error
	onIssue  func()
}

func (d *mergeReadBoard) count(read string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads[read]++
	return d.failErr
}

func (d *mergeReadBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	if err := d.count("issue"); err != nil {
		return dispatch.Issue{}, err
	}
	d.mu.Lock()
	during := d.onIssue
	d.onIssue = nil
	issue := dispatch.Issue{Key: key, Status: "done", ResolvedRepo: d.resolved, Links: slices.Clone(d.links)}
	d.mu.Unlock()
	if during != nil {
		during()
	}
	return issue, nil
}

func (d *mergeReadBoard) IssueResults(context.Context, string) (dispatch.IssueResults, error) {
	if err := d.count("results"); err != nil {
		return dispatch.IssueResults{}, err
	}
	return d.results, nil
}

// counted is how many reads of read the board answered or refused.
func (d *mergeReadBoard) counted(read string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads[read]
}

// mergeReadPull is one pull request as the GitHub stand-in answers it: its base is main where base
// is empty.
type mergeReadPull struct {
	branch, head, merge, base string
	merged                    bool
	at                        time.Time
}

// mergeReadGitHub is GitHub as a merge read reads it: each pull request it holds, the pages of
// pull requests each commit is in, the redirects it answers instead, and the paths it fails, each
// GET counted by its path.
type mergeReadGitHub struct {
	url       string
	mu        sync.Mutex
	pulls     map[string]mergeReadPull // "owner/repo#n"
	pages     map[string][][]int       // "owner/repo@sha", each page's numbers
	redirects map[string]string        // request URI to the path it moved to
	failing   map[string]int           // request URI to failures left
	answered  func(path string)
	gets      []string
}

func newMergeReadGitHub(t *testing.T) *mergeReadGitHub {
	t.Helper()
	g := &mergeReadGitHub{pulls: map[string]mergeReadPull{}, pages: map[string][][]int{}, redirects: map[string]string{}, failing: map[string]int{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.gets = append(g.gets, r.URL.Path)
		failing := g.failing[r.URL.RequestURI()]
		if failing > 0 {
			g.failing[r.URL.RequestURI()] = failing - 1
		}
		moved := g.redirects[r.URL.RequestURI()]
		answered := g.answered
		g.mu.Unlock()
		if answered != nil {
			defer answered(r.URL.Path)
		}
		switch {
		case r.Method != http.MethodGet:
			githubtest.Unexpected(t, w, r)
		case failing > 0:
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
		case moved != "":
			http.Redirect(w, r, moved, http.StatusMovedPermanently)
		default:
			g.answer(t, w, r)
		}
	}})
	return g
}

// answer writes the pull request or the page r asks for.
func (g *mergeReadGitHub) answer(t *testing.T, w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case len(parts) == 5 && parts[0] == "repos" && parts[3] == "pulls":
		pull, ok := g.pulls[parts[1]+"/"+parts[2]+"#"+parts[4]]
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		number, _ := strconv.Atoi(parts[4])
		base := pull.base
		if base == "" {
			base = "main"
		}
		answer := map[string]any{"number": number, "state": "closed", "merged": pull.merged, "merge_commit_sha": pull.merge,
			"head": map[string]string{"ref": pull.branch, "sha": pull.head}, "base": map[string]string{"ref": base}}
		if pull.merged {
			answer["merged_at"] = pull.at.Format(time.RFC3339)
		}
		_ = json.NewEncoder(w).Encode(answer)
	case len(parts) >= 5 && parts[len(parts)-1] == "pulls" && parts[len(parts)-3] == "commits":
		repo, sha := parts[1]+"/"+parts[2], parts[len(parts)-2]
		if parts[0] == "repositories" {
			repo = "acme/widgets"
		}
		pages := g.pages[repo+"@"+sha]
		page := 1
		if asked := r.URL.Query().Get("page"); asked != "" {
			page, _ = strconv.Atoi(asked)
		}
		if page > len(pages) {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		if page < len(pages) {
			w.Header().Set("Link", fmt.Sprintf("<%s%s?per_page=100&page=%d>; rel=\"next\"", g.url, r.URL.Path, page+1))
		}
		listed := []map[string]int{}
		for _, number := range pages[page-1] {
			listed = append(listed, map[string]int{"number": number})
		}
		_ = json.NewEncoder(w).Encode(listed)
	default:
		githubtest.Unexpected(t, w, r)
	}
}

// count is how many GETs the stand-in was asked, of every path whose suffix is suffix, "" for all.
func (g *mergeReadGitHub) count(suffix string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, path := range g.gets {
		if strings.HasSuffix(path, suffix) {
			n++
		}
	}
	return n
}

// mergeReadRig is one merge read of mergeReadIssue over the real outbox runner and a record of its
// own, on a clock the test moves.
type mergeReadRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	board   *mergeReadBoard
	github  *mergeReadGitHub
	handler *outboxFactHandler
	runner  *outbox
	mu      sync.Mutex
	now     time.Time
}

func newMergeReadRig(t *testing.T) *mergeReadRig {
	t.Helper()
	r := &mergeReadRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		board: &mergeReadBoard{outboxDispatch: &outboxDispatch{}, reads: map[string]int{}}, github: newMergeReadGitHub(t),
		handler: &outboxFactHandler{}, now: mergeReadStart}
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: mergeReadIssue, Tree: mergeReadIssue, Project: "ACME", Title: mergeReadIssue,
		Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "todo", Rank: "A", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", LastDispatchSeq: 9})
	r.restart()
	return r
}

// restart is a new runner over the same record and stand-ins: a daemon that started again, whose
// pass begins empty and whose only memory of the read is the row's progress. Its workflow engine
// judges the base of each merged candidate (judgeCandidateBase).
func (r *mergeReadRig) restart() {
	r.runner = &outbox{log: quietLogger(), pool: r.pool, records: r.records, dispatch: r.board, handlers: []intake.Handler{r.handler},
		tokens: outboxTokens{}, githubAPI: r.github.url, dispatchProject: "ACME", project: "acme", now: r.clock,
		engine: workflow.New(r.records, workflow.Config{Project: "ACME"}, quietLogger(), workflowtest.Core), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock}
}

func (r *mergeReadRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// at moves the rig's clock to at.
func (r *mergeReadRig) at(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = at
}

// exec runs each statement on the record, in a transaction of its own.
func (r *mergeReadRig) exec(statements ...string) {
	r.t.Helper()
	for _, statement := range statements {
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement)
			return err
		}); err != nil {
			r.t.Fatalf("%s: %v", statement, err)
		}
	}
}

// clock records the clock a clear kept of acme/widgets#number for the issue.
func (r *mergeReadRig) clearedClock(number int) {
	r.exec(fmt.Sprintf(`insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
		values ('acme/widgets', %d, '%s', now(), now())`, number, mergeReadIssue))
}

// productionCheck records the issue's closed production check of pull request number at merge.
func (r *mergeReadRig) productionCheck(number int, merge string) {
	r.exec(fmt.Sprintf(`insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, closed_at, outcome)
		values ('%s', 'ACME', '%s', 'acme/widgets', %d, '%s', now(), now() + interval '1 hour', now(), 'recorded')`,
		mergeReadIssue, mergeReadIssue, number, merge))
}

// queue writes the issue's pending merge_read row, a person's request at generation 3.
func (r *mergeReadRig) queue() {
	r.t.Helper()
	row, err := record.NewOutboxRow(mergeReadIssue, record.MergeRead{Issue: mergeReadIssue, Generation: 3, Requester: record.RequesterPerson,
		Request: "issue.updated: todo"}, r.clock())
	if err != nil {
		r.t.Fatalf("build the merge_read row: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, row) }); err != nil {
		r.t.Fatalf("queue the merge_read row: %v", err)
	}
}

// doorRefresh is a door's ask for one more read of the issue's links (record.Store.RefreshMergeRead),
// in a transaction of its own, at the rig's clock.
func (r *mergeReadRig) doorRefresh() error {
	return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.RefreshMergeRead(ctx, tx, mergeReadIssue, r.clock())
		return err
	})
}

// pending is the issue's merge_read row as the outbox holds it: its progress and when it is due
// next, and whether it stands at all.
func (r *mergeReadRig) pending() (record.MergeReadProgress, time.Time, bool) {
	r.t.Helper()
	var payload []byte
	var due time.Time
	err := r.pool.QueryRow(r.ctx, `select payload, next_at from outbox where issue = $1 and kind = 'merge_read'`, mergeReadIssue).Scan(&payload, &due)
	if err == pgx.ErrNoRows {
		return record.MergeReadProgress{}, time.Time{}, false
	}
	if err != nil {
		r.t.Fatalf("read the merge_read row: %v", err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindMergeRead, Issue: mergeReadIssue, Payload: payload})
	if err != nil {
		r.t.Fatalf("decode the merge_read row: %v", err)
	}
	return decoded.(record.MergeRead).Progress, due.UTC(), true
}

// turn runs the outbox once at the rig's clock: the row runs where it is due.
func (r *mergeReadRig) turn() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
}

// gets is every GET the read sent: Dispatch's reads and GitHub's.
func (r *mergeReadRig) gets() int {
	return r.board.counted("issue") + r.board.counted("results") + r.github.count("")
}

// drain runs the read's turns, each at the moment its row is due, until the row is gone or waits
// unread or stopped, for at most limit turns, and answers each turn's GETs.
func (r *mergeReadRig) drain(limit int) []int {
	r.t.Helper()
	var sent []int
	for range limit {
		progress, due, standing := r.pending()
		if !standing || progress.State != "" && !progress.RefreshAsked() {
			return sent
		}
		if due.After(r.clock()) {
			r.at(due)
		}
		before := r.gets()
		r.turn()
		sent = append(sent, r.gets()-before)
	}
	r.t.Fatalf("the merge read did not end in %d turns", limit)
	return nil
}

// facts is the MergeRead facts the read posted.
func (r *mergeReadRig) facts() []intake.MergeRead {
	var read []intake.MergeRead
	for _, fact := range r.handler.facts() {
		if merge, ok := fact.(intake.MergeRead); ok {
			read = append(read, merge)
		}
	}
	return read
}

// The merge read of a closed issue whose record proves no merge takes its candidates from every
// source and posts the newest merge that names the issue. Its sources are the issue's links, its
// cleared clock, and the merge commits Dispatch's results compare a check with, which GitHub maps
// to their pull requests. A production check of pull request 0 is one more such merge commit and
// proves no merge itself. A candidate whose branch names another issue is not taken, and of two
// merged candidates the later merge is posted. The fact names the pending row's issue and
// generation, and the row finishes. A failed stage posts no fact: it counts its attempt and keeps
// the row for its retry. A search with no answering candidate posts no fact, and saves its
// progress as completed and unread.
func TestAMergeReadRecoversTheSnapshot(t *testing.T) {
	t.Parallel()
	const resultsMerge, productionMerge = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	earlier, later, latest := mergeReadStart.Add(-72*time.Hour), mergeReadStart.Add(-48*time.Hour), mergeReadStart.Add(-24*time.Hour)

	t.Run("the newest merge that names the issue", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.clearedClock(41)
		r.productionCheck(0, productionMerge)
		r.board.links = []dispatch.IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
		r.board.results = dispatch.IssueResults{Issue: mergeReadIssue, Checks: []dispatch.CheckBlock{{BlockID: "k1", When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: resultsMerge}}}}}
		r.github.pages["acme/widgets@"+resultsMerge] = [][]int{{72}}
		r.github.pages["acme/widgets@"+productionMerge] = [][]int{{73}}
		r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41"}
		r.github.pulls["acme/widgets#70"] = mergeReadPull{branch: "legion/ACME-1", head: "h70", merge: "m70", merged: true, at: earlier}
		r.github.pulls["acme/widgets#72"] = mergeReadPull{branch: "legion/ACME-1", head: "h72", merge: "m72", merged: true, at: later}
		r.github.pulls["acme/widgets#73"] = mergeReadPull{branch: "legion/ACME-9", head: "h73", merge: "m73", merged: true, at: latest}
		r.queue()

		sent := r.drain(40)
		for i, n := range sent {
			if n > 1 {
				t.Fatalf("turn %d sent %d GETs, want at most one: %v", i+1, n, sent)
			}
		}
		want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 72, Head: "h72", SHA: "m72", Base: "main",
			Repo: "acme/widgets", MergedAt: later}}}
		if got := r.facts(); !slices.Equal(got, want) {
			t.Fatalf("the read posted %+v, want the one fact of #72, the later merge that names the issue: #73 names ACME-9", got)
		}
		if _, _, standing := r.pending(); standing {
			t.Fatal("the merge_read row stands after the read posted its fact, want it finished")
		}
		for _, path := range []string{"/pulls/41", "/pulls/70", "/pulls/72", "/pulls/73", resultsMerge + "/pulls", productionMerge + "/pulls"} {
			if n := r.github.count(path); n != 1 {
				t.Fatalf("GitHub was asked %s %d times, want once: each candidate and base is read once", path, n)
			}
		}
		if r.board.counted("issue") != 1 || r.board.counted("results") != 1 {
			t.Fatalf("Dispatch was asked the issue %d and its results %d times, want once each", r.board.counted("issue"), r.board.counted("results"))
		}
	})

	t.Run("a failed stage posts no fact and keeps the row", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.board.failErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
		r.queue()
		r.turn()
		progress, due, standing := r.pending()
		if !standing || len(r.facts()) != 0 {
			t.Fatalf("after a failed read the row stands %t and %d facts were posted, want the row kept and no fact", standing, len(r.facts()))
		}
		if progress.Attempts != 1 || progress.Failures != 1 || progress.Reserved || progress.Cause == "" || !progress.RetryAt.Equal(mergeReadStart.Add(time.Minute)) ||
			!due.Equal(progress.RetryAt) {
			t.Fatalf("the progress after a failed read = %+v due %s, want one attempt and one failure, its cause, and its retry a minute on", progress, due)
		}
	})

	t.Run("a search no candidate answers saves its progress unread", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.clearedClock(41)
		r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41"}
		r.queue()
		r.drain(10)
		progress, _, standing := r.pending()
		if !standing || len(r.facts()) != 0 {
			t.Fatalf("after a search with no merge the row stands %t and %d facts were posted, want the row kept and no fact", standing, len(r.facts()))
		}
		if progress.State != "unread" || len(progress.Candidates) != 1 || progress.Candidates[0].Answer == nil || progress.Candidates[0].Answer.Merged {
			t.Fatalf("the progress = %+v, want it unread with #41 read and not merged", progress)
		}
	})
}

// A merge read logs each read of its issue's results, naming the row and the issue, before it
// sends it, and logs no read of any other stage so: the close read reads the same route of
// Dispatch, so an operator who counts Dispatch's reads of that route tells the two apart by these
// lines.
func TestAMergeReadLogsEachReadOfItsIssueResults(t *testing.T) {
	t.Parallel()
	const resultsMerge, productionMerge = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	earlier, later, latest := mergeReadStart.Add(-72*time.Hour), mergeReadStart.Add(-48*time.Hour), mergeReadStart.Add(-24*time.Hour)
	r := newMergeReadRig(t)
	logs := &syncBuffer{}
	r.runner.log = jsonLogger(logs)
	r.clearedClock(41)
	r.productionCheck(0, productionMerge)
	r.board.links = []dispatch.IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
	r.board.results = dispatch.IssueResults{Issue: mergeReadIssue, Checks: []dispatch.CheckBlock{{BlockID: "k1", When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: resultsMerge}}}}}
	r.github.pages["acme/widgets@"+resultsMerge] = [][]int{{72}}
	r.github.pages["acme/widgets@"+productionMerge] = [][]int{{73}}
	r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41"}
	r.github.pulls["acme/widgets#70"] = mergeReadPull{branch: "legion/ACME-1", head: "h70", merge: "m70", merged: true, at: earlier}
	r.github.pulls["acme/widgets#72"] = mergeReadPull{branch: "legion/ACME-1", head: "h72", merge: "m72", merged: true, at: later}
	r.github.pulls["acme/widgets#73"] = mergeReadPull{branch: "legion/ACME-9", head: "h73", merge: "m73", merged: true, at: latest}
	r.queue()
	r.drain(40)

	logged := 0
	for _, line := range loggedMessages(t, logs.String(), "outbox merge read reads the issue's results") {
		if line["issue"] == mergeReadIssue {
			logged++
		}
	}
	if reads := r.board.counted("results"); logged != reads || reads < 1 {
		t.Fatalf("the merge read logged %d reads of the results of %s and sent %d, want one line for each read it sent, and at least one read\n%s",
			logged, mergeReadIssue, reads, logs.String())
	}
}

// A merge read resumes where it stopped and spends a bounded pass. Its results compare checks with
// two merge commits, one of them twice, which is read once. The first commit's pull requests take
// a full page of 100, then a page GitHub moved, whose redirect is a GET of its own. Each turn sends
// at most one GET, and eight GET attempts spend a pass, so the ninth turn sends nothing and waits
// for the next pass. A daemon that starts again goes on from the saved progress, and replays no
// first page and loses no candidate. A failed attempt spends one too. A turn that sent its GET and
// stopped before it saved the answer leaves its attempt spent, and the next turn counts it
// uncertain.
func TestAMergeReadResumesItsPageAndBudget(t *testing.T) {
	t.Parallel()
	const first, second = "3333333333333333333333333333333333333333", "4444444444444444444444444444444444444444"
	r := newMergeReadRig(t)
	full := make([]int, 100)
	for i := range full {
		full[i] = 1000 + i
	}
	r.board.results = dispatch.IssueResults{Issue: mergeReadIssue, Checks: []dispatch.CheckBlock{
		{BlockID: "k1", When: dispatch.CheckAfterMerge, ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: first},
			{Kind: dispatch.CheckBasisBranch, Branch: "release", MergeCommit: first}}},
		{BlockID: "k2", When: dispatch.CheckAfterMerge, ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: first},
			{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: second}}},
	}}
	r.github.pages["acme/widgets@"+first] = [][]int{full, {2000}}
	r.github.pages["acme/widgets@"+second] = [][]int{{3000}}
	r.github.redirects["/repos/acme/widgets/commits/"+first+"/pulls?per_page=100&page=2"] = "/repositories/42/commits/" + first + "/pulls?per_page=100&page=2"
	for _, number := range append(slices.Clone(full), 2000, 3000) {
		r.github.pulls["acme/widgets#"+strconv.Itoa(number)] = mergeReadPull{branch: "legion/ACME-1", head: fmt.Sprintf("h%d", number)}
	}
	r.queue()

	var sent []int
	for range 8 {
		before := r.gets()
		r.turn()
		sent = append(sent, r.gets()-before)
		_, due, _ := r.pending()
		r.at(due)
	}
	if !slices.Equal(sent, []int{1, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("the first eight turns sent %v GETs, want one each", sent)
	}
	if r.github.count(first+"/pulls") != 3 || r.github.count(second+"/pulls") != 1 {
		t.Fatalf("GitHub was asked %d pages of %s (its two pages and the redirect, want 3) and %d of %s (want 1)",
			r.github.count(first+"/pulls"), first, r.github.count(second+"/pulls"), second)
	}
	before := r.gets()
	r.turn()
	progress, due, _ := r.pending()
	if r.gets() != before || !due.Equal(mergeReadStart.Add(mergeReadPass)) {
		t.Fatalf("the ninth turn sent %d GETs and waits until %s, want none and the next pass at %s", r.gets()-before, due, mergeReadStart.Add(mergeReadPass))
	}
	if progress.Attempts != 8 || len(progress.Candidates) != 102 {
		t.Fatalf("the progress after the pass = %d attempts and %d candidates, want 8 and the 102 the pages listed", progress.Attempts, len(progress.Candidates))
	}

	// The daemon starts again: its pass begins empty, and the read goes on from the row.
	r.restart()
	r.at(due)
	next := progress.Candidates[2]
	failing := fmt.Sprintf("/repos/acme/widgets/pulls/%d", next.Number)
	r.github.mu.Lock()
	r.github.failing[failing] = 1
	r.github.mu.Unlock()
	before = r.gets()
	r.turn()
	progress, due, _ = r.pending()
	if r.gets()-before != 1 || progress.Attempts != 9 || progress.Failures != 1 {
		t.Fatalf("the restarted turn sent %d GETs to %d attempts and %d failures, want the one failed GET counted as the ninth attempt", r.gets()-before,
			progress.Attempts, progress.Failures)
	}
	if r.github.count(first+"/pulls") != 3 || len(progress.Candidates) != 102 || progress.Candidates[2] != next {
		t.Fatalf("after the restart GitHub was asked %d pages of %s and the read holds %d candidates, want no page replayed and none lost",
			r.github.count(first+"/pulls"), first, len(progress.Candidates))
	}

	// The retry's answer comes, and the daemon stops before it saves it.
	r.at(due)
	r.github.mu.Lock()
	r.github.answered = func(path string) {
		if path == failing {
			r.exec(fmt.Sprintf(`update outbox set lease_token = 'a-later-runner', lease_until = '%s' where kind = 'merge_read'`,
				due.Add(-time.Second).Format(time.RFC3339Nano)))
		}
	}
	r.github.mu.Unlock()
	r.turn()
	r.github.mu.Lock()
	r.github.answered = nil
	r.github.mu.Unlock()
	progress, _, _ = r.pending()
	if !progress.Reserved || progress.Attempts != 10 || progress.Candidates[2].Answer != nil {
		t.Fatalf("the progress after a turn that stopped before it saved = %+v, want its tenth attempt reserved and no answer", progress)
	}
	r.restart()
	before = r.gets()
	r.turn()
	progress, _, _ = r.pending()
	if r.gets() != before || progress.Reserved || progress.Uncertain != 1 || progress.Attempts != 10 || progress.Failures != 2 {
		t.Fatalf("the turn after the stop sent %d GETs and left %+v, want none sent, the reserved attempt spent and counted uncertain", r.gets()-before, progress)
	}
}

// A merge read tries a failed stage three times: a minute and then five minutes after a failure.
// No turn in between sends anything. The third failure stops the read with its progress unread,
// and no fourth attempt comes, across days, until new input does: a door's refresh whose links
// name a merged pull request. A search that ended with no answer sends nothing either across two
// UTC days of turns. A refresh with the same links reads the links alone, and a refresh with a new
// link reads it and posts its merge.
func TestAMergeReadStopsAfterThreeStageFailures(t *testing.T) {
	t.Parallel()
	refresh := func(r *mergeReadRig) {
		r.t.Helper()
		if err := r.doorRefresh(); err != nil {
			r.t.Fatalf("ask the merge read to read its links again: %v", err)
		}
	}
	twoDays := func(t *testing.T, r *mergeReadRig) {
		t.Helper()
		before := r.gets()
		for hour := 1; hour <= 50; hour++ {
			r.at(r.clock().Add(time.Hour))
			r.turn()
		}
		if r.gets() != before {
			t.Fatalf("across two days of turns the read sent %d GETs, want none", r.gets()-before)
		}
	}

	t.Run("three failures stop the read until new input", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.board.failErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
		r.queue()
		for i, wait := range []time.Duration{0, time.Minute, 5 * time.Minute} {
			r.at(r.clock().Add(wait - 30*time.Second))
			r.turn()
			if r.board.counted("issue") != i {
				t.Fatalf("a turn before attempt %d is due sent %d reads in all, want %d", i+1, r.board.counted("issue"), i)
			}
			r.at(r.clock().Add(30 * time.Second))
			r.turn()
			if r.board.counted("issue") != i+1 {
				t.Fatalf("attempt %d sent %d reads in all, want %d", i+1, r.board.counted("issue"), i+1)
			}
		}
		progress, _, _ := r.pending()
		if progress.State != "stopped" || progress.Failures != 3 || progress.Attempts != 3 {
			t.Fatalf("the progress after three failures = %+v, want it stopped after three attempts", progress)
		}
		twoDays(t, r)
		r.board.mu.Lock()
		r.board.failErr = nil
		r.board.links = []dispatch.IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}}
		r.board.mu.Unlock()
		r.github.pulls["acme/widgets#70"] = mergeReadPull{branch: "legion/ACME-1", head: "h70", merge: "m70", merged: true, at: mergeReadStart}
		refresh(r)
		r.drain(5)
		if got := r.facts(); len(got) != 1 || got[0].Merge.Number != 70 {
			t.Fatalf("after the refresh the read posted %+v, want #70's merge", got)
		}
	})

	t.Run("a search with no answer sends nothing until a link changes", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.clearedClock(41)
		r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41"}
		r.queue()
		r.drain(10)
		if progress, _, _ := r.pending(); progress.State != "unread" {
			t.Fatalf("the search ended %+v, want it unread", progress)
		}
		twoDays(t, r)
		before, results := r.github.count(""), r.board.counted("results")
		refresh(r)
		r.drain(5)
		if r.board.counted("issue") != 2 || r.board.counted("results") != results || r.github.count("") != before {
			t.Fatalf("a refresh with the same links read the issue %d times in all, the results %d and GitHub %d more, want the links read once more and nothing else",
				r.board.counted("issue"), r.board.counted("results")-results, r.github.count("")-before)
		}
		r.board.mu.Lock()
		r.board.links = []dispatch.IssueLink{{URL: "https://github.com/acme/widgets/pull/80", Kind: "url"}}
		r.board.mu.Unlock()
		r.github.pulls["acme/widgets#80"] = mergeReadPull{branch: "legion/ACME-1", head: "h80", merge: "m80", merged: true, at: mergeReadStart}
		refresh(r)
		r.drain(5)
		if got := r.facts(); len(got) != 1 || got[0].Merge.Number != 80 || r.github.count("/pulls/80") != 1 {
			t.Fatalf("after a new link the read posted %+v, want #80's merge from one read of it", got)
		}
	})
}

// An issue whose record holds its merge (ANSWERED) takes no candidate read. Where the known merge
// lacks its final head and base, one ordinary read of its pull request gives them, and the posted
// fact carries the reviewed head, which is not the merge commit.
func TestAKnownMergeReadsMissingBranchMetadataOnce(t *testing.T) {
	t.Parallel()
	r := newMergeReadRig(t)
	merged := mergeReadStart.Add(-time.Hour)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, mergeReadIssue, record.Merge{Number: 70, SHA: "m70", Repo: "acme/widgets", MergedAt: merged})
		return err
	}); err != nil {
		t.Fatalf("store the merge snapshot: %v", err)
	}
	r.clearedClock(41)
	r.github.pulls["acme/widgets#70"] = mergeReadPull{branch: "legion/ACME-1", head: "reviewed", merge: "m70", merged: true, at: merged}
	r.queue()
	r.drain(5)
	want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 70, Head: "reviewed", SHA: "m70", Base: "main",
		Repo: "acme/widgets", MergedAt: merged}}}
	if got := r.facts(); !slices.Equal(got, want) {
		t.Fatalf("the read posted %+v, want %+v", got, want)
	}
	if r.github.count("") != 1 || r.github.count("/pulls/70") != 1 || r.board.counted("issue") != 0 || r.board.counted("results") != 0 {
		t.Fatalf("the read sent %d GETs to GitHub, %d to Dispatch, want one read of #70 alone", r.github.count(""),
			r.board.counted("issue")+r.board.counted("results"))
	}
}

// A known merge takes missing metadata only from its own repository and pull request number.
// Earlier answered candidates with the same number in another repository supply nothing.
func TestAKnownMergeMetadataStaysWithItsRepository(t *testing.T) {
	t.Parallel()
	const repoA, repoB = "acme/repo-a", "acme/repo-b"
	const headA, shaA = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	const headB, shaB = "3333333333333333333333333333333333333333", "4444444444444444444444444444444444444444"
	mergedA, mergedB := mergeReadStart.Add(-2*time.Hour), mergeReadStart.Add(-time.Hour)
	for _, tc := range []struct {
		name, knownRepo, recordedRepo, wantRepo string
	}{
		{"the known repository differs from the recorded repository", repoB, repoA, repoB},
		{"a legacy merge falls back to the recorded repository", "", repoB, repoB},
		{"the known repository matches without case", "ACME/Repo-B", repoA, "ACME/Repo-B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMergeReadRig(t)
			r.exec(fmt.Sprintf(`update issues set repo = '%s', github_repo = '%s' where key = '%s'`,
				tc.recordedRepo, tc.recordedRepo, mergeReadIssue))
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.records.PutMergeSnapshot(ctx, tx, mergeReadIssue, record.Merge{Number: 7, Repo: tc.knownRepo})
				return err
			}); err != nil {
				t.Fatalf("store the merge snapshot: %v", err)
			}
			progress := record.MergeReadProgress{Stage: record.MergeReadStageMetadata, Candidates: []record.MergeReadCandidate{
				{Repo: repoA, Number: 7, Source: record.MergeReadSourceLink,
					Answer: &record.MergeReadAnswer{Merged: true, Names: true, Head: headA, Base: "base-a", SHA: shaA, MergedAt: mergedA}},
				{Repo: repoB, Number: 7, Source: record.MergeReadSourceRetained,
					Answer: &record.MergeReadAnswer{Merged: true, Names: true, Head: headB, Base: "base-b", SHA: shaB, MergedAt: mergedB}},
			}}
			encoded, err := json.Marshal(progress)
			if err != nil {
				t.Fatalf("encode the saved merge read: %v", err)
			}
			r.queue()
			r.exec(fmt.Sprintf(`update outbox set payload = jsonb_set(payload, '{progress}', '%s'::jsonb)
				where issue = '%s' and kind = 'merge_read'`, encoded, mergeReadIssue))

			r.drain(3)
			want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 7, Head: headB, Base: "base-b",
				SHA: shaB, MergedAt: mergedB, Repo: tc.wantRepo}}}
			if got := r.facts(); !slices.Equal(got, want) {
				t.Fatalf("the read posted %+v, want only repo-b#7's metadata: %+v", got, want)
			}
			if got := r.gets(); got != 0 {
				t.Fatalf("the read sent %d GETs, want none: both candidates were already answered", got)
			}
			if _, _, standing := r.pending(); standing {
				t.Fatal("the merge_read row stands after the read posted its fact, want it finished")
			}
		})
	}
}

// A door's links refresh asked while a turn reads the links for an earlier refresh is a refresh of
// its own: the turn's save keeps it asked, and a later turn reads the links again.
func TestARefreshAskedWhileTheLinksAreReadIsKept(t *testing.T) {
	t.Parallel()
	r := newMergeReadRig(t)
	r.clearedClock(41)
	r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41"}
	r.queue()
	r.drain(10)
	if progress, _, _ := r.pending(); progress.State != "unread" {
		t.Fatalf("the search ended %+v, want it unread", progress)
	}
	r.board.mu.Lock()
	r.board.onIssue = func() {
		if err := r.doorRefresh(); err != nil {
			t.Errorf("ask a refresh while the links are read: %v", err)
		}
	}
	r.board.mu.Unlock()
	if err := r.doorRefresh(); err != nil {
		t.Fatalf("ask a refresh: %v", err)
	}
	reads := r.board.counted("issue")
	r.turn()
	if got := r.board.counted("issue") - reads; got != 1 {
		t.Fatalf("the refresh's turn read the issue %d times, want once", got)
	}
	r.drain(5)
	if got := r.board.counted("issue") - reads; got != 2 {
		t.Fatalf("the issue was read %d times after the first refresh, want 2: the refresh a door asked while the links were read was lost", got)
	}
}

// A merge read whose answer does not apply fails its row: the turn saves its progress and returns
// the apply's error alone, so the outbox settles the row as failed and never as a wait.
func TestAMergeReadWhoseAnswerDoesNotApplyFails(t *testing.T) {
	t.Parallel()
	r := newMergeReadRig(t)
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	r.clearedClock(41)
	r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41", merge: "m41", merged: true, at: mergeReadStart}
	r.handler.mu.Lock()
	r.handler.err = errors.New("the record refused the merge")
	r.handler.mu.Unlock()
	r.queue()
	for range 10 {
		_, due, standing := r.pending()
		if len(r.facts()) > 0 || !standing {
			break
		}
		if due.After(r.clock()) {
			r.at(due)
		}
		r.turn()
	}
	if got := r.facts(); len(got) != 1 {
		t.Fatalf("the read posted %+v in its turns, want #41's merge once", got)
	}
	progress, _, standing := r.pending()
	if !standing || progress.Attempts == 0 {
		t.Fatalf("the merge_read row = %+v (standing %t) after its answer did not apply, want it kept with its progress", progress, standing)
	}
	failed := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `"msg":"outbox row failed"`) && strings.Contains(line, `"kind":"merge_read"`) {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("the outbox settled %d turns of the merge read as failed, want the one whose answer did not apply: a failure read as a wait is retried as one\n%s",
			failed, logs.String())
	}
}

// A link on the issue names a candidate only in the repository the record holds the issue on, or
// in the one Dispatch resolves it to. A merged pull request a link names in any other repository
// is no merge of the issue, and the read never asks GitHub for it.
func TestALinkElsewhereNamesNoMerge(t *testing.T) {
	t.Parallel()
	t.Run("a link in another repository", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.board.links = []dispatch.IssueLink{{URL: "https://github.com/elsewhere/tools/pull/90", Kind: "github_pr"}}
		r.github.pulls["elsewhere/tools#90"] = mergeReadPull{branch: "feature/faster", head: "h90", merge: "m90", merged: true, at: mergeReadStart}
		r.queue()
		r.drain(10)
		if got := r.facts(); len(got) != 0 {
			t.Fatalf("the read posted %+v, want no merge: the link names a pull request of another repository", got)
		}
		if n := r.github.count("/repos/elsewhere/tools/pulls/90"); n != 0 {
			t.Fatalf("the read asked GitHub for elsewhere/tools#90 %d times, want never", n)
		}
		if progress, _, _ := r.pending(); progress.State != "unread" {
			t.Fatalf("the search ended %+v, want it unread", progress)
		}
	})
	t.Run("a link in the repository Dispatch resolves the issue to", func(t *testing.T) {
		t.Parallel()
		r := newMergeReadRig(t)
		r.board.resolved = "acme/gadgets"
		r.board.links = []dispatch.IssueLink{{URL: "https://github.com/acme/gadgets/pull/91", Kind: "github_pr"}}
		r.github.pulls["acme/gadgets#91"] = mergeReadPull{branch: "feature/faster", head: "h91", merge: "m91", merged: true, at: mergeReadStart}
		r.queue()
		r.drain(10)
		if got := r.facts(); len(got) != 1 || got[0].Merge.Number != 91 || got[0].Merge.Repo != "acme/gadgets" {
			t.Fatalf("the read posted %+v, want acme/gadgets#91's merge", got)
		}
	})
}

// A merge read that stands at its results stage after the upgrade, and whose progress decodes no
// resolved repository, reads the issue's links again before its results, rather than failing or
// ending. Every links read keeps the repository Dispatch resolves the issue to
// (record.MergeReadProgress.Resolved), so such a row was saved before the links stage kept it. Read
// with no resolved repository, its results would drop every basis outside the issue's own
// repository (linkOfIssue). Here Dispatch resolves the issue to acme/gadgets, and its results
// compare a check with a merge commit there, whose one pull request merged on the issue's branch.
// The row's stored progress names the results stage and nothing else. The read asks Dispatch for
// the issue once, keeps acme/gadgets, and posts that merge. Without the rule (nextMergeRequest's
// results case with no resolved repository), the read asks for no links, finds no base and ends
// unread.
func TestAResultsStageSavedWithNoResolvedRepositoryReadsTheLinksFirst(t *testing.T) {
	t.Parallel()
	const gadgetsMerge = "3333333333333333333333333333333333333333"
	r := newMergeReadRig(t)
	r.board.resolved = "acme/gadgets"
	r.board.results = dispatch.IssueResults{Issue: mergeReadIssue, Checks: []dispatch.CheckBlock{{BlockID: "k1", When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", Repo: "acme/gadgets", MergeCommit: gadgetsMerge}}}}}
	r.github.pages["acme/gadgets@"+gadgetsMerge] = [][]int{{92}}
	r.github.pulls["acme/gadgets#92"] = mergeReadPull{branch: "legion/ACME-1", head: "h92", merge: gadgetsMerge, merged: true, at: mergeReadStart}
	r.queue()
	r.exec(fmt.Sprintf(`update outbox set payload = jsonb_set(payload, '{progress}', '{"stage": "%s"}'::jsonb)
		where issue = '%s' and kind = 'merge_read'`, record.MergeReadStageResults, mergeReadIssue))
	if progress, _, standing := r.pending(); !standing || progress.Stage != record.MergeReadStageResults || progress.Resolved != "" {
		t.Fatalf("the stored row = %+v (standing %v), want it at the results stage with no resolved repository", progress, standing)
	}

	r.drain(20)
	if n := r.board.counted("issue"); n != 1 {
		t.Fatalf("the read asked Dispatch for the issue %d times, want once: a results stage with no resolved repository reads the links first", n)
	}
	want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 92, Head: "h92", SHA: gadgetsMerge, Base: "main",
		Repo: "acme/gadgets", MergedAt: mergeReadStart}}}
	if got := r.facts(); !slices.Equal(got, want) {
		t.Fatalf("the read posted %+v, want %+v: the merge commit Dispatch compares the check with, in the repository it resolves the issue to", got, want)
	}
	if _, _, standing := r.pending(); standing {
		t.Fatal("the merge_read row still stands after its fact, want it finished")
	}
}

// A candidate that merged into another issue's branch is no merge of the issue. The read judges each
// merged candidate's base with the workflow's one judge of that question (workflow's
// Engine.OtherIssueBase): the later merge of #42 into legion/ACME-0, which the record holds as the
// head of ACME-0's pull request #50, answers nothing, so the issue's earlier merge of #41 into main
// answers the read. Read alone, #42 leaves the read unread.
//
// The fault to plant is judgeCandidateBase without its `answer.Names = false`: the read then posts
// #42 in both cases.
func TestAMergeReadJudgesEachCandidatesBase(t *testing.T) {
	t.Parallel()
	stacked := mergeReadStart.Add(-24 * time.Hour)
	rig := func(t *testing.T) *mergeReadRig {
		t.Helper()
		r := newMergeReadRig(t)
		r.recordOtherIssuesBranch()
		r.clearedClock(42)
		r.github.pulls["acme/widgets#42"] = mergeReadPull{branch: "legion/ACME-1", head: "h42", merge: "m42", base: otherIssuesBranch, merged: true, at: stacked}
		return r
	}
	t.Run("beside the issue's own merge into main", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		own := mergeReadStart.Add(-48 * time.Hour)
		r.clearedClock(41)
		r.github.pulls["acme/widgets#41"] = mergeReadPull{branch: "legion/ACME-1", head: "h41", merge: "m41", merged: true, at: own}
		r.queue()
		r.drain(20)
		want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 41, Head: "h41", SHA: "m41", Base: "main",
			Repo: "acme/widgets", MergedAt: own}}}
		if got := r.facts(); !slices.Equal(got, want) {
			t.Fatalf("the read posted %+v, want %+v: the later merge into %s is no merge of the issue", got, want, otherIssuesBranch)
		}
	})
	t.Run("alone", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		r.queue()
		r.drain(20)
		if got := r.facts(); len(got) != 0 {
			t.Fatalf("the read posted %+v, want nothing: its one merged candidate went into %s", got, otherIssuesBranch)
		}
		if progress, _, standing := r.pending(); !standing || progress.State != record.MergeReadStateUnread {
			t.Fatalf("the stored row = %+v (standing %v), want it unread", progress, standing)
		}
	})
}

// otherIssuesBranch is the branch of ACME-0's pull request #50, which recordOtherIssuesBranch
// records: a merge into it is a merge into another issue's branch.
const otherIssuesBranch = "legion/ACME-0"

// recordOtherIssuesBranch records ACME-0, at work on acme/widgets, and its open pull request #50 on
// otherIssuesBranch into main.
func (r *mergeReadRig) recordOtherIssuesBranch() {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{Key: "ACME-0", Tree: "ACME-0", Project: "ACME", Title: "ACME-0", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", LastDispatchSeq: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "ACME-0", Repo: "acme/widgets", Number: 50, Branch: otherIssuesBranch,
			Base: "main", HeadSHA: "h50", State: record.PullRequestOpen})
	}); err != nil {
		r.t.Fatalf("record ACME-0's pull request on %s: %v", otherIssuesBranch, err)
	}
}

// An ANSWERED issue's known merge answers the read only where GitHub's read of its pull request
// names the issue (record.MergeReadAnswer.Names), its base judged as each candidate's is
// (judgeCandidateBase). ACME-1's production check names #70, which no row and no clock of the
// record holds, so the check is its known merge, with no base and no final head, and the read asks
// GitHub for #70 once. Where #70 merged on ACME-1's branch into legion/ACME-0, the branch of
// ACME-0's pull request #50, or on another issue's branch, the read posts no merge and ends unread.
// Where it merged on ACME-1's branch into main, it posts that merge with the base, the final head
// and the merge time GitHub answered.
func TestAMergeReadJudgesTheKnownMergesPullRequest(t *testing.T) {
	t.Parallel()
	merged := mergeReadStart.Add(-time.Hour)
	for _, tc := range []struct {
		name, branch, base string
		posts              bool
	}{
		{"its own pull request into another issue's branch", "legion/ACME-1", otherIssuesBranch, false},
		{"another issue's pull request into main", "legion/ACME-2", "main", false},
		{"its own pull request into main", "legion/ACME-1", "main", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMergeReadRig(t)
			r.recordOtherIssuesBranch()
			r.productionCheck(70, "m70")
			r.github.pulls["acme/widgets#70"] = mergeReadPull{branch: tc.branch, head: "reviewed", merge: "m70", base: tc.base, merged: true, at: merged}
			r.queue()
			r.drain(5)
			if r.github.count("") != 1 || r.github.count("/pulls/70") != 1 || r.board.counted("issue") != 0 || r.board.counted("results") != 0 {
				t.Fatalf("the read sent %d GETs to GitHub, %d to Dispatch, want one read of #70 alone", r.github.count(""),
					r.board.counted("issue")+r.board.counted("results"))
			}
			if tc.posts {
				want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 70, Head: "reviewed", SHA: "m70",
					Base: "main", Repo: "acme/widgets", MergedAt: merged}}}
				if got := r.facts(); !slices.Equal(got, want) {
					t.Fatalf("the read posted %+v, want %+v", got, want)
				}
				return
			}
			if got := r.facts(); len(got) != 0 {
				t.Fatalf("the read posted %+v, want nothing: #70 merged on %s into %s, which is no merge of %s", got, tc.branch, tc.base, mergeReadIssue)
			}
			if progress, _, standing := r.pending(); !standing || progress.State != record.MergeReadStateUnread {
				t.Fatalf("the stored row = %+v (standing %v), want it unread", progress, standing)
			}
		})
	}
}

// withWorkflow has the rig's runner apply each fact it posts through the workflow as well, so a
// read's end with no answer queues the merge-unread notice (workflow's tellMergeUnread). The issue
// stands at done with the status done, so no MergeRead fact moves it.
func (r *mergeReadRig) withWorkflow() {
	r.runner.handlers = append(r.runner.handlers, r.runner.engine)
}

// mergeUnreadReasons is the reason of each merge-unread notice queued for the issue, oldest first.
func (r *mergeReadRig) mergeUnreadReasons() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload->>'reason' from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = 'merge-unread' order by id`, mergeReadIssue)
	if err != nil {
		r.t.Fatalf("read the merge-unread notices: %v", err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the merge-unread notices: %v", err)
	}
	return reasons
}

// toldWhatTheRecordLacks fails the test unless the controller was told once, and that notice names
// acme/widgets#70, the pull request of the known merge, and the base and final head it lacks.
func (r *mergeReadRig) toldWhatTheRecordLacks() string {
	r.t.Helper()
	reasons := r.mergeUnreadReasons()
	if len(reasons) != 1 || !strings.Contains(reasons[0], "acme/widgets#70") || !strings.Contains(reasons[0], "lacks its base and final head") {
		r.t.Fatalf("the merge-unread notices = %q, want one that names acme/widgets#70 and the base and final head its record lacks", reasons)
	}
	return reasons[0]
}

// An ANSWERED issue whose one evidence of its merge is its production check of #70, which holds no
// base and no final head, waits for one read of #70. Where GitHub holds no #70 (a 404) or #70's
// branch names another issue, that read cannot confirm the merge: it ends unread at once, posts no
// merge, and the controller is told which pull request lacks what. The notice's remedy then works:
// a door's refresh reads the issue's links, and the merged pull request a link names, #80, answers
// the read. Without the rule (nextMergeRequest's unconfirmed known merge), a 404 is a failure tried
// three times, the notice names no pull request, and a link is never read.
func TestAKnownMergeItsReadCannotConfirmEndsWithANotice(t *testing.T) {
	t.Parallel()
	merged := mergeReadStart.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		pull *mergeReadPull
		// answer is what the read stores of #70: a pull request GitHub does not hold neither
		// merged nor names the issue, and one whose branch names another issue merged and does not.
		answer record.MergeReadAnswer
	}{
		{name: "GitHub holds no such pull request"},
		{name: "its branch names another issue",
			pull:   &mergeReadPull{branch: "legion/ACME-2", head: "h70", merge: "m70", merged: true, at: merged},
			answer: record.MergeReadAnswer{Merged: true, Head: "h70", SHA: "m70", Base: "main", MergedAt: merged}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMergeReadRig(t)
			r.withWorkflow()
			r.productionCheck(70, "m70")
			if tc.pull != nil {
				r.github.pulls["acme/widgets#70"] = *tc.pull
			}
			r.queue()
			r.drain(5)
			if got := r.github.count("/pulls/70"); got != 1 {
				t.Fatalf("the read asked GitHub for #70 %d times, want once: its answer ends the read", got)
			}
			if got := r.facts(); len(got) != 0 {
				t.Fatalf("the read posted %+v, want no merge: GitHub did not confirm #70 as the issue's", got)
			}
			progress, _, standing := r.pending()
			if !standing || progress.State != record.MergeReadStateUnread {
				t.Fatalf("the stored row = %+v (standing %v), want it unread", progress, standing)
			}
			if len(progress.Candidates) != 1 || progress.Candidates[0].Number != 70 || progress.Candidates[0].Answer == nil ||
				*progress.Candidates[0].Answer != tc.answer {
				t.Fatalf("the stored candidates = %+v, want #70 answered %+v", progress.Candidates, tc.answer)
			}
			r.toldWhatTheRecordLacks()

			r.board.mu.Lock()
			r.board.links = []dispatch.IssueLink{{URL: "https://github.com/acme/widgets/pull/80", Kind: "github_pr"}}
			r.board.mu.Unlock()
			r.github.mu.Lock()
			r.github.pulls["acme/widgets#80"] = mergeReadPull{branch: "legion/ACME-1", head: "h80", merge: "m80", merged: true, at: merged}
			r.github.mu.Unlock()
			if err := r.doorRefresh(); err != nil {
				t.Fatalf("ask the merge read to read its links again: %v", err)
			}
			r.drain(5)
			want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 80, Head: "h80", SHA: "m80", Base: "main",
				Repo: "acme/widgets", MergedAt: merged}}}
			if got := r.facts(); !slices.Equal(got, want) {
				t.Fatalf("after a link of #80 the read posted %+v, want %+v", got, want)
			}
		})
	}
}

// A read of an ANSWERED issue's known merge that keeps failing ends at its bound: three attempts, a
// minute and then five minutes apart, stop it, and the controller is told which pull request lacks
// what. The read then posts no merge across two UTC days of turns, the known merge's least of all,
// since a merge with no base and no final head starts no branch. A door's refresh, which a link
// makes, tries the read again, and once GitHub answers, the read posts #70 with its base and final
// head. Without the rule (nextMergeRequest's stopped metadata read), the read posts the known merge
// with neither a day after it stopped.
func TestAKnownMergeReadThatKeepsFailingEndsAtItsBound(t *testing.T) {
	t.Parallel()
	merged := mergeReadStart.Add(-time.Hour)
	r := newMergeReadRig(t)
	r.withWorkflow()
	r.productionCheck(70, "m70")
	r.github.failing["/repos/acme/widgets/pulls/70"] = 3
	r.github.pulls["acme/widgets#70"] = mergeReadPull{branch: "legion/ACME-1", head: "reviewed", merge: "m70", merged: true, at: merged}
	r.queue()
	r.drain(5)
	progress, _, standing := r.pending()
	if !standing || progress.State != record.MergeReadStateStopped || progress.Stage != record.MergeReadStageMetadata || r.github.count("/pulls/70") != 3 {
		t.Fatalf("the stored row = %+v (standing %v) after %d reads of #70, want it stopped at its metadata stage after three", progress, standing,
			r.github.count("/pulls/70"))
	}
	if reason := r.toldWhatTheRecordLacks(); !strings.Contains(reason, "metadata stage failed three times") {
		t.Fatalf("the merge-unread notice = %q, want it to name the stage that failed three times", reason)
	}
	before := r.gets()
	for range 50 {
		r.at(r.clock().Add(time.Hour))
		r.turn()
	}
	if got := r.facts(); len(got) != 0 || r.gets() != before {
		t.Fatalf("across two days after the stop the read posted %+v and sent %d GETs, want neither", got, r.gets()-before)
	}
	if err := r.doorRefresh(); err != nil {
		t.Fatalf("ask the merge read to read its links again: %v", err)
	}
	r.drain(5)
	want := []intake.MergeRead{{Issue: mergeReadIssue, Generation: 3, Merge: record.Merge{Number: 70, Head: "reviewed", SHA: "m70", Base: "main",
		Repo: "acme/widgets", MergedAt: merged}}}
	if got := r.facts(); !slices.Equal(got, want) {
		t.Fatalf("after a door's refresh the read posted %+v, want %+v", got, want)
	}
}

func TestAMergeReadThatCannotTellQueuesOneArchitectNoticeAndNoAsk(t *testing.T) {
	t.Parallel()
	for _, tickFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("tick-first=%t", tickFirst), func(t *testing.T) {
			r := newMergeReadRig(t)
			r.runner.engine = workflow.New(r.records, workflow.Config{Project: "ACME", Clock: r.clock}, quietLogger(), workflowtest.Core)
			tick := func(id string) {
				applyFact(t, r.pool, "controller", id, intake.ReconcileTick{}, r.runner.engine)
			}
			if !tickFirst {
				r.withWorkflow()
			}
			r.productionCheck(70, "m70")
			r.queue()
			tick("while-reading")
			asks := func(issue string) []string {
				t.Helper()
				rows, err := r.pool.Query(r.ctx, `select payload->>'question' from outbox where issue = $1 and kind = 'person_ask'`, issue)
				if err != nil {
					t.Fatal(err)
				}
				questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return questions
			}
			if got := asks(mergeReadIssue); len(got) != 0 {
				t.Fatalf("a read still in progress queued asks: %q", got)
			}
			r.drain(5)
			if tickFirst {
				tick("first-tick-after-checkpoint")
				replayed := false
				for _, fact := range r.handler.facts() {
					if unread, ok := fact.(intake.MergeUnread); ok {
						applyFact(t, r.pool, "outbox", "delayed-merge-unread", unread, r.runner.engine)
						replayed = true
					}
				}
				if !replayed {
					t.Fatal("the merge read produced no terminal fact to apply after the tick")
				}
			}
			if questions := asks(mergeReadIssue); len(questions) != 0 {
				t.Fatalf("person asks = %q, want none", questions)
			}
			var copies int
			if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'controller_notice'
				and payload->>'kind' = 'merge-unread'`, mergeReadIssue).Scan(&copies); err != nil || copies != 0 {
				t.Fatalf("controller copies = %d, %v; want none", copies, err)
			}
			r.toldWhatTheRecordLacks()
			const newRoot = "ACME-2"
			putOutboxIssue(t, r.pool, r.records, record.Issue{Key: newRoot, Tree: newRoot, Project: "ACME", Title: newRoot,
				Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "B", Repo: "acme/widgets",
				DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1})
			r.exec("update issues set tree = 'ACME-2' where key = 'ACME-1'")
			r.at(r.clock().Add(24 * time.Hour))
			tick("next-day")
			if got := append(asks(mergeReadIssue), asks(newRoot)...); len(got) != 0 {
				t.Fatalf("the next day's tick asked again after a change of tree: %q", got)
			}
			if notices := r.mergeUnreadReasons(); len(notices) != 1 {
				t.Fatalf("the next day's tick left %d architect notices, want the original one only", len(notices))
			}
			r.exec("delete from outbox where kind = 'merge_read'")
			r.queue()
			r.runner.handlers = []intake.Handler{r.handler, r.runner.engine}
			r.drain(5)
			if got := asks(newRoot); len(got) != 0 {
				t.Fatalf("a new read of the same generation queued asks on the new root %q, want none", got)
			}
		})
	}
}
