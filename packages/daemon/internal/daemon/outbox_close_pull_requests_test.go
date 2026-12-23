package daemon

import (
	"context"
	"encoding/json"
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
)

type closingGitHub struct {
	mu                       sync.Mutex
	called                   []string
	now                      func() time.Time
	behind                   time.Duration
	comments                 map[string][]closingComment
	ids                      int64
	lists                    int
	refusedSince             []string
	seen                     []string
	commentFault, closeFault *closingFault
}

type closingComment struct {
	id      int64
	body    string
	updated time.Time
	visible time.Time
}

type closingFault struct {
	status int
	taken  bool
	lag    time.Duration
}

func (g *closingGitHub) clock() time.Time {
	if g.now == nil {
		return time.Now()
	}
	return g.now()
}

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

func (g *closingGitHub) bodies(number int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var bodies []string
	for _, comment := range g.comments[strconv.Itoa(number)] {
		bodies = append(bodies, comment.body)
	}
	return bodies
}

func (g *closingGitHub) listed() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lists
}

func (g *closingGitHub) refusedSinces() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.refusedSince)
}

func (g *closingGitHub) closed(r *http.Request) {
	g.mu.Lock()
	g.seen = append(g.seen, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	if number, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"); ok && r.Method == http.MethodPatch {
		g.record(fmt.Sprintf("close #%s with %s", number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}
}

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

func (g *closingGitHub) calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.called)
}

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

func (rig *taskBranchRig) merge(t *testing.T, number int) {
	t.Helper()
	applyFact(t, rig.pool, "test", fmt.Sprintf("merged-%d", number),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: fmt.Sprintf("merge-%d", number)}, rig.runner.handlers...)
}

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
