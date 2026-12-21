package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closingGitHub is what a test of a close of pull requests adds to the fake repository, which opens,
// reads and closes pull requests itself and leaves a comment on one to its caller: it answers each
// comment, and keeps each comment's body and each close, with the bearer token of the request that
// made it, in the order they came.
type closingGitHub struct {
	mu     sync.Mutex
	called []string
}

// comment answers r where it is a comment on a pull request of acme/widgets, and reports whether
// it was.
func (g *closingGitHub) comment(w http.ResponseWriter, r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/issues/")
	number, isComment := strings.CutSuffix(rest, "/comments")
	if !ok || !isComment || r.Method != http.MethodPost {
		return false
	}
	var body struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return false
	}
	g.record(fmt.Sprintf("comment %q on #%s with %s", body.Body, number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{}`))
	return true
}

// closed keeps the close of a pull request that r is, before the fake answers it.
func (g *closingGitHub) closed(r *http.Request) {
	if number, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"); ok && r.Method == http.MethodPatch {
		g.record(fmt.Sprintf("close #%s with %s", number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}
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
		if !closing.comment(w, r) && !rig.github.Handler(w, r) {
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

// B's merge contains the heads of A and C but not E. Neither is a reason for Legion to close
// a sibling's pull request. Only GitHub decides whether the merge also merged another request.
func TestAMergeDoesNotCloseASiblingsPullRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a", "c", "d", "e"}}, plannedTask{id: "c"}, plannedTask{id: "d"}, plannedTask{id: "e"})
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"), rig.branch(t, "b"), rig.branch(t, "c"), rig.branch(t, "d"), "legion/LEGION-208.gone", rig.branch(t, "e"))
	closeRows := func() []record.TaskPullRequestsClose {
		return queuedPayloadsOf[record.TaskPullRequestsClose](t, rig, record.OutboxKindTaskPullRequestsClose)
	}

	rig.merge(t, 4)
	if closes := closeRows(); len(closes) != 0 {
		t.Fatalf("the rows that close pull requests after d's merge = %+v, want none: d is no task that merges", closes)
	}

	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
	mergeOn := func(base, head string) string {
		t.Helper()
		var answer struct{ SHA string }
		if err := client.Post(t.Context(), "/merges", map[string]string{"base": base, "head": head}, &answer); err != nil || answer.SHA == "" {
			t.Fatalf("merge %s into %s through the fake GitHub = %q, %v", head, base, answer.SHA, err)
		}
		return answer.SHA
	}
	b := rig.branch(t, "b")
	mergeOn(b, rig.branch(t, "a"))
	mergeOn(b, rig.branch(t, "c"))
	mergeSHA := mergeOn("main", b)
	applyFact(t, rig.pool, "test", "merged-2", intake.PullRequestMerged{Repo: "acme/widgets", Number: 2,
		MergeSHA: mergeSHA, HeadSHA: rig.github.Head(t, b)}, rig.runner.handlers...)
	if closes := closeRows(); len(closes) != 0 {
		t.Fatalf("b's merge queued sibling closes %+v; want none, even for absorbed heads", closes)
	}
	if got := closing.calls(); len(got) != 0 {
		t.Errorf("the comments and closes GitHub received = %q, want none", got)
	}
	if got, want := rig.pullRequestStates(), map[int]string{1: "open", 2: "open", 3: "open", 4: "open", 5: "open", 6: "open"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Legion changed the pull request states: got %v, want %v", got, want)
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
