package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// closingGitHub is what a test of a close of pull requests adds to the fake repository, which opens,
// reads and closes pull requests itself and leaves the comments on one to its caller: it takes each
// comment and answers its id, lists a pull request's comments as GitHub shows them at the time of
// the test's clock, and keeps each comment's body and each close, with the bearer token of the
// request that made it, in the order they came. A test can have it answer the next comment or the
// next close with a fault of its own (closingFault).
type closingGitHub struct {
	mu     sync.Mutex
	called []string
	// now is the test's clock, which the fake makes comments and lists them by; nil is time.Now.
	now func() time.Time
	// behind is how far GitHub's clock, which stamps a comment's updated_at, is behind now.
	behind   time.Duration
	comments map[string][]closingComment
	ids      int64
	lists    int
	// refusedSince is each since a read named that is no RFC 3339 time, which the fake refused.
	refusedSince []string
	seen         []string
	// commentFault and closeFault answer the next comment and the next close, once.
	commentFault, closeFault *closingFault
}

// closingComment is a comment the fake took: its id and body, its updated_at as GitHub stamps it,
// and the moment from which the fake's list shows it.
type closingComment struct {
	id      int64
	body    string
	updated time.Time
	visible time.Time
}

// closingFault is the fake's answer to a write: status, with nothing made, or, where taken, the
// write made and its answer lost (githubtest.TookThenLost). A comment made so shows in the list lag
// after it was made.
type closingFault struct {
	status int
	taken  bool
	lag    time.Duration
}

// clock is the fake's time.
func (g *closingGitHub) clock() time.Time {
	if g.now == nil {
		return time.Now()
	}
	return g.now()
}

// handle answers r where it is a comment on a pull request of acme/widgets, a read of a pull
// request's comments, or a close the test faulted, and reports whether it was.
func (g *closingGitHub) handle(w http.ResponseWriter, r *http.Request) bool {
	rest, onIssue := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/issues/")
	number, onComments := strings.CutSuffix(rest, "/comments")
	switch {
	case onIssue && onComments && r.Method == http.MethodPost:
		return g.comment(w, r, number)
	case onIssue && onComments && r.Method == http.MethodGet:
		return g.list(w, r, number)
	case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls/") && r.Method == http.MethodPatch:
		g.mu.Lock()
		fault := g.closeFault
		g.closeFault = nil
		g.mu.Unlock()
		if fault == nil {
			return false
		}
		w.WriteHeader(fault.status)
		_, _ = w.Write([]byte(`{"message":"the test's fault"}`))
		return true
	}
	return false
}

// comment takes the comment r is on pull request number, as the test's fault for it says.
func (g *closingGitHub) comment(w http.ResponseWriter, r *http.Request, number string) bool {
	var body struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return false
	}
	g.record(fmt.Sprintf("comment %q on #%s with %s", body.Body, number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	g.mu.Lock()
	fault := g.commentFault
	g.commentFault = nil
	g.mu.Unlock()
	take := func(w http.ResponseWriter, _ *http.Request) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.comments == nil {
			g.comments = map[string][]closingComment{}
		}
		g.ids++
		now := g.clock()
		made := closingComment{id: g.ids, body: body.Body, updated: now.Add(-g.behind), visible: now}
		if fault != nil {
			made.visible = now.Add(fault.lag)
		}
		g.comments[number] = append(g.comments[number], made)
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"id":%d}`, made.id)
		return true
	}
	switch {
	case fault == nil:
		return take(w, r)
	case fault.taken:
		githubtest.TookThenLost(w, r, take)
	default:
		w.WriteHeader(fault.status)
		_, _ = w.Write([]byte(`{"message":"the test's fault"}`))
	}
	return true
}

// list answers the comments of pull request number the fake shows at its time, each updated at or
// after the since r names, on one page. A since that is no RFC 3339 time is refused, as GitHub
// refuses it, and kept (refusedSinces), so a read that drops or garbles its since fails rather than
// reading every comment.
func (g *closingGitHub) list(w http.ResponseWriter, r *http.Request, number string) bool {
	raw := r.URL.Query().Get("since")
	since, err := time.Parse(time.RFC3339, raw)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		g.refusedSince = append(g.refusedSince, raw)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"Validation Failed: since"}`))
		return true
	}
	g.lists++
	now := g.clock()
	shown := []map[string]any{}
	for _, comment := range g.comments[number] {
		if !now.Before(comment.visible) && !comment.updated.Before(since) {
			shown = append(shown, map[string]any{"id": comment.id, "body": comment.body, "updated_at": comment.updated.UTC().Format(time.RFC3339)})
		}
	}
	_ = json.NewEncoder(w).Encode(shown)
	return true
}

// bodies is the body of each comment the fake holds on pull request number, in the order it took
// them.
func (g *closingGitHub) bodies(number int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var bodies []string
	for _, comment := range g.comments[strconv.Itoa(number)] {
		bodies = append(bodies, comment.body)
	}
	return bodies
}

// listed is how many reads of a pull request's comments the fake answered.
func (g *closingGitHub) listed() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lists
}

// refusedSinces is each since the fake refused, in order.
func (g *closingGitHub) refusedSinces() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.refusedSince)
}

// closed keeps the close of a pull request that r is, before the fake answers it, and the method and
// path of every request (requests).
func (g *closingGitHub) closed(r *http.Request) {
	g.mu.Lock()
	g.seen = append(g.seen, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	if number, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"); ok && r.Method == http.MethodPatch {
		g.record(fmt.Sprintf("close #%s with %s", number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}
}

// requests is the method and path of each request the fake received, in order.
func (g *closingGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seen)
}

func (g *closingGitHub) record(call string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.called = append(g.called, call)
}

// calls is each comment and close the fake received, in order.
func (g *closingGitHub) calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.called)
}

// pullRequestsOnGitHub stands the fake of the rig up with closing's answers beside its own, and
// opens, as the fake opens pull requests of a branch that holds a commit main lacks, one pull request
// of each branch of branches, in order, so the first is its #1. It records each as the issue's
// pull request of its branch, open against main.
func (rig *taskBranchRig) pullRequestsOnGitHub(t *testing.T, closing *closingGitHub, branches ...string) {
	t.Helper()
	api := githubtest.Server(t, githubtest.Spec{Record: closing.closed, Handle: func(w http.ResponseWriter, r *http.Request) {
		if !closing.handle(w, r) && !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.runner.githubAPI = api
	ctx := context.Background()
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
	for i, branch := range branches {
		number := i + 1
		head := rig.github.Commit(t, branch, map[string]string{fmt.Sprintf("pull-%d.txt", number): "work\n"}, fmt.Sprintf("work for #%d", number))
		if err := client.Post(ctx, "/pulls", map[string]string{"title": fmt.Sprintf("LEGION-208: #%d", number), "head": branch, "base": "main"}, nil); err != nil {
			t.Fatalf("open the pull request of %s: %v", branch, err)
		}
		pr := record.PullRequest{Issue: taskBranchIssue.Key, Repo: "acme/widgets", Number: number, Branch: branch, Base: "main",
			HeadSHA: head, Failing: []string{}, State: record.PullRequestOpen, MergeState: record.MergeStateClean}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error { return rig.records.PutPullRequest(ctx, tx, pr) }); err != nil {
			t.Fatalf("record pull request #%d: %v", number, err)
		}
	}
}

// merge applies the merge of pull request number as GitHub sends it (applyFact).
func (rig *taskBranchRig) merge(t *testing.T, number int) {
	t.Helper()
	applyFact(t, rig.pool, "test", fmt.Sprintf("merged-%d", number),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: fmt.Sprintf("merge-%d", number)}, rig.runner.handlers...)
}

// queuedPayloadsOf is the payload of each row of kind the outbox holds, in the order they were queued,
// each decoded as a T.
func queuedPayloadsOf[T any](t *testing.T, rig *taskBranchRig, kind record.OutboxKind) []T {
	t.Helper()
	rows, err := rig.pool.Query(context.Background(), `select payload from outbox where kind = $1 order by id`, string(kind))
	var payloads [][]byte
	if err == nil {
		payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		t.Fatalf("read the %s rows: %v", kind, err)
	}
	decoded := make([]T, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &decoded[i]); err != nil {
			t.Fatalf("decode a %s row: %v", kind, err)
		}
	}
	return decoded
}

// pullRequestStates is the state the fake holds each pull request in, by number.
func (rig *taskBranchRig) pullRequestStates() map[int]string {
	states := map[int]string{}
	for _, pull := range rig.github.PullRequests() {
		states[pull.Number] = pull.State
	}
	return states
}

// The merge of the pull request of the task that merges closes each other open pull request of the
// issue's tasks, as the implement App, each with the comment `Merged in #<n>.`: b needs a, c and d,
// so b is the task that merges. a's pull request #1 is on the issue's branch, b's #2, c's #3 and
// d's #4 on their own, and #5 is on a branch no task of the issue holds, which Legion did not open.
// #4 merges first, which queues no close: d is no task that merges. Then #2 merges: the merge
// queues one row that closes #1 and #3, which comments `Merged in #2.` on each and then closes it,
// and leaves #2, the merged #4 and #5 alone. The row run again finds both closed and does nothing
// more.
//
// The fault it catches is the pull requests of the other tasks left open after the issue merged,
// which GitHub leaves open (its control: the merge without the row, which leaves #1 and #3 open),
// and the implement App's close of a pull request it did not open (its control: the row that reads
// each open pull request of the issue, whatever its branch, which closes #5).
func TestTheMergeClosesEachOtherPullRequestOfTheIssue(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a", "c", "d"}}, plannedTask{id: "c"}, plannedTask{id: "d"})
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"), rig.branch(t, "b"), rig.branch(t, "c"), rig.branch(t, "d"), "legion/LEGION-208.gone")
	closeRows := func() []record.TaskPullRequestsClose {
		return queuedPayloadsOf[record.TaskPullRequestsClose](t, rig, record.OutboxKindTaskPullRequestsClose)
	}

	rig.merge(t, 4)
	if closes := closeRows(); len(closes) != 0 {
		t.Fatalf("the rows that close pull requests after d's merge = %+v, want none: d is no task that merges", closes)
	}

	rig.merge(t, 2)
	want := record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation, Numbers: []int{1, 3}, Comment: "Merged in #2."}
	closes := closeRows()
	if len(closes) != 1 || !reflect.DeepEqual(closes[0], want) {
		t.Errorf("the rows that close pull requests after b's merge = %+v, want the one %+v: the open pull request of each other task, and none on a branch no task holds", closes, want)
	}
	for _, queued := range closes {
		row := mustOutboxRow(t, taskBranchIssue.Key, queued, time.Now())
		for range 2 {
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute the row that closes pull requests: %v", err)
			}
		}
	}
	marked := func(number int) string {
		return "Merged in #2." + ghbranch.CommentMarker(record.CloseCommentKey("acme/widgets", number, "Merged in #2.")[:16])
	}
	calls := []string{
		fmt.Sprintf("comment %q on #1 with implement-app-token-for-acme", marked(1)), "close #1 with implement-app-token-for-acme",
		fmt.Sprintf("comment %q on #3 with implement-app-token-for-acme", marked(3)), "close #3 with implement-app-token-for-acme",
	}
	if got := closing.calls(); !slices.Equal(got, calls) {
		t.Errorf("the comments and closes GitHub received = %q, want %q", got, calls)
	}
	if got, want := rig.pullRequestStates(), map[int]string{1: "closed", 2: "open", 3: "closed", 4: "open", 5: "open"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the pull requests on GitHub stand %v, want %v: #2 and #4 merged, and #5 is no task's", got, want)
	}
}

// The merge of an issue of one task finds no other pull request of its tasks, so it queues no close:
// task a's pull request #1 merges, and the issue's other open pull request, #2 on a branch no task
// holds, is no task's.
func TestTheMergeOfAnIssueOfOneTaskQueuesNoCloseOfPullRequests(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	rig.pullRequestsOnGitHub(t, &closingGitHub{}, rig.branch(t, "a"), "legion/LEGION-208.gone")

	rig.merge(t, 1)

	if closes := outboxRowsOfKindAnywhere(t, rig.pool, record.OutboxKindTaskPullRequestsClose); closes != 0 {
		t.Fatalf("the rows that close pull requests after the merge of a plan of one task = %d, want none", closes)
	}
}

// A close of task pull requests queued before Dispatch stops the issue calls GitHub for nothing
// while the stop lasts (R36 of dispatch://INFRA-3570/spec), in each of backlogStops: each run is a
// wait (wait.ErrWaiting), and #1 stays open with no comment. Once the issue is back the same row
// comments on #1 once and closes it. The fault it catches is a close that runs while its issue is
// stopped (agents-b-red-revq-close-backlog.patch), which closes #1 during the backlog.
func TestACloseOfTaskPullRequestsWaitsForTheIssuesReturnFromBacklog(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"))
	opened := len(closing.requests())
	row := mustOutboxRow(t, taskBranchIssue.Key, record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation,
		Numbers: []int{1}, Comment: "Merged in #2."}, time.Now())
	for _, stop := range backlogStops {
		standIssue(t, rig.pool, taskBranchIssue.Key, stop.set)
		if err := rig.runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("where %s, the close answered %v, want a wait for the issue's return (wait.ErrWaiting)", stop.name, err)
		}
		if called := closing.requests()[opened:]; len(called) != 0 {
			t.Fatalf("where %s, the close called GitHub %v, want no call", stop.name, called)
		}
	}
	standIssue(t, rig.pool, taskBranchIssue.Key, backlogReturn)
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("after the return, the close answered %v, want #1 closed", err)
	}
	if state := rig.pullRequestStates()[1]; state != "closed" {
		t.Errorf("after the return, #1 on GitHub stands %s, want closed", state)
	}
	if got := closing.bodies(1); len(got) != 1 {
		t.Errorf("after the return, the comments on #1 = %q, want one", got)
	}
}

// A person's done of the issue while an issue above it stands in backlog takes it out of the
// workflow (the engine's ObserveBacklog keeps a done's own transition and writes no ancestor bit),
// and Dispatch tells no done issue when that ancestor returns, so its record may keep the bit for
// good. A close of its task pull requests queued before that done runs all the same: a backlog stops
// only an issue in the workflow (backlogWait). The fault it catches is a wait that reads the bit of
// an issue out of the workflow (agents-b-red-p1f-done-under-backlog.patch), which waits for ever.
func TestACloseOfTaskPullRequestsOfAnIssueClosedUnderABackloggedAncestorRuns(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"))
	row := mustOutboxRow(t, taskBranchIssue.Key, record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation,
		Numbers: []int{1}, Comment: "Merged in #2."}, time.Now())
	standIssue(t, rig.pool, taskBranchIssue.Key, `status = 'done', dispatch_status = 'done', ancestor_in_backlog = true, backlog_at = null, backlog_stopped = false`)
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the close of %s, done while an issue above it stood in backlog, answered %v, want #1 closed: a backlog stops no issue out of the workflow", taskBranchIssue.Key, err)
	}
	if state := rig.pullRequestStates()[1]; state != "closed" {
		t.Errorf("#1 on GitHub stands %s, want closed", state)
	}
}
