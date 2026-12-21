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
	"time"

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

// Only an exact head on the default branch can be closed after a sibling merge. The merge of
// #2 leaves #1 and #3 as cleanup candidates, but only #1 is on main. #5 is not any task's pull
// request and cannot be a candidate.
func TestTheMergeClosesEachOtherPullRequestOfTheIssue(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a", "c", "d"}}, plannedTask{id: "c"}, plannedTask{id: "d"})
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"), rig.branch(t, "b"), rig.branch(t, "c"), rig.branch(t, "d"), "legion/LEGION-208.gone")
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
	if err := client.Post(t.Context(), "/merges", map[string]string{"base": "main", "head": rig.branch(t, "a")}, nil); err != nil {
		t.Fatalf("integrate only #1's exact head into main: %v", err)
	}
	closeRows := func() []record.TaskPullRequestsClose {
		return queuedPayloadsOf[record.TaskPullRequestsClose](t, rig, record.OutboxKindTaskPullRequestsClose)
	}

	rig.merge(t, 4)
	if closes := closeRows(); len(closes) != 0 {
		t.Fatalf("the rows that close pull requests after d's merge = %+v, want none: d is no task that merges", closes)
	}

	rig.merge(t, 2)
	closes := closeRows()
	if len(closes) != 1 || closes[0].Generation != taskBranchIssue.Generation || len(closes[0].Numbers) != 0 ||
		closes[0].Comment != "Merged in #2." || !slices.Equal(closes[0].SiblingHeads, []record.CloseTaskHead{
		{Task: "a", Repo: "acme/widgets", Number: 1, Head: rig.github.Head(t, rig.branch(t, "a")), DefaultBranch: "main"},
		{Task: "c", Repo: "acme/widgets", Number: 3, Head: rig.github.Head(t, rig.branch(t, "c")), DefaultBranch: "main"},
	}) {
		t.Fatalf("sibling cleanup rows after b's merge = %+v, want the guarded candidates #1 and #3 only", closes)
	}
	var id int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindTaskPullRequestsClose)).Scan(&id); err != nil {
		t.Fatalf("read the guarded cleanup row: %v", err)
	}
	if err := rig.execute(id); err != nil {
		t.Fatalf("execute the guarded cleanup row: %v", err)
	}
	calls := []string{
		"close #1 with implement-app-token-for-acme", `comment "Merged in #2." on #1 with implement-app-token-for-acme`,
	}
	if got := closing.calls(); !slices.Equal(got, calls) {
		t.Errorf("the comments and closes GitHub received = %q, want %q", got, calls)
	}
	if got, want := rig.pullRequestStates(), map[int]string{1: "closed", 2: "open", 3: "open", 4: "open", 5: "open"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the pull requests on GitHub stand %v, want %v: only #1 was proved on main", got, want)
	}
}

func TestASiblingCloseSettlesBeforeTheIssueCanFinish(t *testing.T) {
	t.Parallel()
	t.Run("the proved head stays put", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{}) })
	t.Run("a missing comment route does not hold a proved close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{commentMissing: true})
	})
	t.Run("a PATCH 404 settles a missing pull request", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{patchMissing: true})
	})
	t.Run("a PATCH 5xx retries after checking the unchanged head", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, serverError: true})
	})
	t.Run("a rate-limited PATCH still retries", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, rateLimited: true})
	})
	t.Run("the head moves during the close", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true}) })
	t.Run("the head moved before the close", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{pushBefore: true}) })
	t.Run("a rejected close retries the unchanged head", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true}) })
	t.Run("recovery does not reopen a later explicit close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, recloseDuringRecovery: true})
	})
	t.Run("a same-second reopen during the comment wins", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{reopenOnComment: true})
	})
	t.Run("a same-second reopen before the post-close read wins", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, reopenBeforeRead: true})
	})
	t.Run("a generation change during the pre-close read prevents the write", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{changeGenerationOnRead: true})
	})
	t.Run("a lost close response does not close an explicitly reopened pull request again", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{lostClose: true, reopenBeforeRead: true})
	})
	t.Run("a lost close response still settles the proved head that stayed closed", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{lostClose: true})
	})
	t.Run("a human close delivered during the final read is counted after a new read", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, closeDuringRead: true})
	})
}

type siblingCloseScenario struct {
	pushBefore, pushDuring, rejectOnce       bool
	recloseDuringRecovery, reopenOnComment   bool
	reopenBeforeRead, changeGenerationOnRead bool
	lostClose, closeDuringRead               bool
	commentMissing                           bool
	patchMissing, serverError                bool
	rateLimited                              bool
}

func siblingCloseInVerifying(t *testing.T, scenario siblingCloseScenario) {
	t.Helper()
	const advanced = "9999999999999999999999999999999999999999"
	rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
	closing := &closingGitHub{}
	branch := rig.branch(t, "t")
	rig.pullRequestsOnGitHub(t, closing, branch, rig.branch(t, "m"))
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
	if err := client.Post(t.Context(), "/merges", map[string]string{"base": "main", "head": branch}, nil); err != nil {
		t.Fatal(err)
	}
	proved := rig.github.Head(t, branch)
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue := taskBranchIssue
		task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "t")
		if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		m := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "m")
		return rig.records.MoveTask(ctx, tx, m, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	input := taskBranchIssue
	input.Phase, input.Status = "merging", "retro"
	putOutboxIssue(t, rig.pool, rig.records, input)
	rig.merge(t, 2)
	issue := recordOf(t, rig.pool, rig.records, input.Key)
	if issue.Phase != "verifying" {
		t.Fatalf("after #2's merge the issue stands at %s, want verifying", issue.Phase)
	}
	now := time.Now().UTC()
	proof := record.CloseTaskHead{Task: "t", Repo: "acme/widgets", Number: 1, Head: proved, DefaultBranch: "main"}
	applyFact(t, rig.pool, "test", "counted-close-check", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
		ReadAt: now, Answer: &record.CheckReadAnswer{TaskHeadsOnDefault: []record.CloseTaskHead{proof}}}, rig.runner.handlers...)
	held := recordOf(t, rig.pool, rig.records, issue.Key)
	var wait record.StoredWait
	if err := json.Unmarshal(held.CloseWait, &wait); err != nil {
		t.Fatal(err)
	}
	if held.Phase != "verifying" || wait.Unread != nil || wait.Unapproved != nil || wait.NextChange != nil ||
		len(wait.Checks)+len(wait.Beneath)+len(wait.OpenChildren)+len(wait.PullRequests)+len(wait.ProductionHolds())+len(wait.Defects) != 0 ||
		len(wait.UnmergedTaskHeads) != 0 || len(wait.CleaningTaskHeads) != 1 || wait.CleaningTaskHeads[0].CloseTaskHead != proof {
		t.Fatalf("before cleanup, #1's head must be the sole hold on verifying: phase = %s, wait = %s", held.Phase, held.CloseWait)
	}

	var mu sync.Mutex
	head, state, at := proved, "open", now.Truncate(time.Second)
	if scenario.pushBefore {
		head, at = advanced, now.Add(time.Second)
	}
	reject := scenario.rejectOnce
	var loseReopenRead bool
	var closedAt time.Time
	changeGeneration := scenario.changeGenerationOnRead
	var writes []string
	loseClose, closeDuringRead := scenario.lostClose, scenario.closeDuringRead
	var humanClose time.Time
	var refusedComments int
	var reads int
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls/1" {
			if scenario.commentMissing && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/1/comments" {
				mu.Lock()
				refusedComments++
				mu.Unlock()
				http.Error(w, "pull request comment not found", http.StatusNotFound)
				return
			}
			if scenario.reopenOnComment && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/1/comments" {
				mu.Lock()
				state = "open"
				reopened := intake.PullRequestOpened{Repo: "acme/widgets", Number: 1, Branch: branch, Base: "main",
					HeadSHA: head, UpdatedAt: closedAt, Reopened: true}
				mu.Unlock()
				if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "same-second-reopen", reopened, rig.runner.handlers...); err != nil {
					t.Errorf("apply the same-second reopen before answering the comment: %v", err)
				}
			}
			if !closing.comment(w, r) && !rig.github.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			reads++
		}
		if state == "missing" {
			http.Error(w, "pull request not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet && loseReopenRead {
			loseReopenRead = false
			http.Error(w, "the reopen succeeded but its read failed", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodGet && changeGeneration {
			changeGeneration = false
			tag, err := rig.pool.Exec(r.Context(), `update issues set generation = generation + 1 where key = $1 and generation = $2`,
				issue.Key, int64(issue.Generation))
			if err != nil || tag.RowsAffected() != 1 {
				t.Errorf("change generation during the live pull request read: %v, %v", tag, err)
			}
		}
		replyState := state
		replyAt := at
		if r.Method == http.MethodGet && closeDuringRead && slices.Equal(writes, []string{"closed", "open"}) {
			closeDuringRead = false
			humanClose = at.Add(time.Second)
			state, at, closedAt = "closed", humanClose, humanClose
			if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "close-during-final-read", intake.PullRequestClosed{
				Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: humanClose, ClosedAt: humanClose,
			}, rig.runner.handlers...); err != nil {
				t.Errorf("apply the human close during the final read: %v", err)
			}
		}
		if r.Method == http.MethodPatch {
			var body struct{ State string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				http.Error(w, "invalid state change", http.StatusBadRequest)
				return
			}
			if scenario.patchMissing {
				state = "missing"
				writes = append(writes, state)
				http.Error(w, "pull request not found", http.StatusNotFound)
				return
			}
			if reject {
				reject = false
				status := http.StatusUnprocessableEntity
				if scenario.serverError {
					status = http.StatusServiceUnavailable
				} else if scenario.rateLimited {
					status = http.StatusForbidden
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("Retry-After", "1")
				}
				http.Error(w, "request failed before any write", status)
				return
			}
			state = body.State
			replyState = state
			writes = append(writes, state)
			if state == "closed" {
				at = at.Add(time.Second)
				closedAt = at
				if scenario.pushDuring {
					head = advanced
				}
				if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "provisional-close", intake.PullRequestClosed{
					Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: at, ClosedAt: at,
				}, rig.runner.handlers...); err != nil {
					t.Errorf("apply the provisional webhook: %v", err)
				}
				if after, err := rig.runner.recordedIssue(r.Context(), issue.Key); err != nil || after == nil || after.Phase != "verifying" {
					t.Errorf("issue after the provisional webhook = %+v, %v, want verifying before settlement", after, err)
				}
				replyAt = at
				if scenario.reopenBeforeRead {
					state = "open"
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "reopen-before-post-close-read", intake.PullRequestOpened{
						Repo: "acme/widgets", Number: 1, Branch: branch, Base: "main", HeadSHA: head,
						UpdatedAt: closedAt, Reopened: true,
					}, rig.runner.handlers...); err != nil {
						t.Errorf("apply the same-second reopen before the next read: %v", err)
					}
				}
				if loseClose {
					loseClose = false
					loseReopenRead = true
					http.Error(w, "the gateway lost GitHub's response after the close", http.StatusBadGateway)
					return
				}
			}
			if state == "open" && scenario.recloseDuringRecovery {
				loseReopenRead = true
			}
		}
		repository := map[string]string{"full_name": "acme/widgets"}
		var closed *time.Time
		if replyState == "closed" {
			closed = &closedAt
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "state": replyState, "merged": false,
			"head": map[string]any{"sha": head, "ref": branch, "repo": repository},
			"base": map[string]any{"ref": "main", "repo": repository}, "updated_at": replyAt, "closed_at": closed})
	}})
	var id int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindTaskPullRequestsClose)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	runErr := rig.execute(id)
	if scenario.rejectOnce {
		if runErr == nil {
			t.Fatal("the failed PATCH did not request a retry")
		}
		mu.Lock()
		readCount := reads
		mu.Unlock()
		if scenario.serverError && readCount < 2 {
			t.Fatalf("a PATCH 5xx was retried without reconciling the live pull request: %d reads, want the pre- and post-close reads", readCount)
		}
		var due time.Time
		var attempting bool
		if err := rig.pool.QueryRow(t.Context(), `select next_at, payload ? 'closing_head' from outbox where id = $1`, id).
			Scan(&due, &attempting); err != nil || attempting {
			t.Fatalf("retry after an unchanged open head: checkpoint = %v, read error = %v", attempting, err)
		}
		runErr = rig.executeAt(id, due.Add(time.Second))
	}
	if scenario.lostClose || scenario.closeDuringRead {
		// Drive each scheduled retry through the real executor. A lost post-write read does
		// not entitle it to send another close. An invalidated read must get another answer.
		for retries := 0; runErr != nil && retries < 2; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the queued reconciliation: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		if runErr != nil {
			t.Fatalf("reconcile the pull request: %v", runErr)
		}
		mu.Lock()
		gotWrites, gotState, reportedClose := slices.Clone(writes), state, humanClose
		reopenedAt := at
		mu.Unlock()
		if scenario.closeDuringRead {
			if gotState != "closed" || !slices.Equal(gotWrites, []string{"closed", "open"}) {
				t.Fatalf("the explicit close must stand without another GitHub write: state = %q, writes = %q", gotState, gotWrites)
			}
			assertSiblingPullState(t, rig, advanced, record.PullRequestClosed, reportedClose)
			if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
				t.Fatalf("issue after the fresh read of the explicit close = %s, want done", got.Phase)
			}
			return
		}
		if !scenario.reopenBeforeRead {
			if gotState != "closed" || !slices.Equal(gotWrites, []string{"closed"}) || len(closing.calls()) != 1 {
				t.Fatalf("the proved close must stand without another write: state = %q, writes = %q, comments = %q", gotState, gotWrites, closing.calls())
			}
			assertSiblingPullState(t, rig, proved, record.PullRequestClosed, reopenedAt)
			if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
				t.Fatalf("issue after the fresh read of the proved close = %s, want done", got.Phase)
			}
			return
		}
		if gotState != "open" || !slices.Equal(gotWrites, []string{"closed"}) || len(closing.calls()) != 0 {
			t.Fatalf("the response was lost after the close: GitHub has state %q, writes %q and comments %q; want just the first close and no comment",
				gotState, gotWrites, closing.calls())
		}
		assertSiblingPullState(t, rig, proved, record.PullRequestOpen, reopenedAt)
		applyFact(t, rig.pool, "test", "late-close-after-lost-response", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: proved, UpdatedAt: reopenedAt, ClosedAt: reopenedAt}, rig.runner.handlers...)
		assertSiblingPullState(t, rig, proved, record.PullRequestOpen, reopenedAt)
		applyFact(t, rig.pool, "test", "repeat-proof-after-reopen", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
			ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{TaskHeadsOnDefault: []record.CloseTaskHead{proof}}}, rig.runner.handlers...)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
			t.Fatalf("after the ambiguous close and explicit reopen, issue = %s, want verifying", got.Phase)
		}
		var notices int
		if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice'
			and payload->>'kind' = 'close-unmerged-task-head' and strpos(payload->>'reason', $2) > 0`, issue.Key, proved).
			Scan(&notices); err != nil || notices != 1 {
			t.Fatalf("architect notices for the reopened head = %d, %v, want one", notices, err)
		}
		explicitAt := reopenedAt.Add(2 * time.Minute)
		applyFact(t, rig.pool, "test", "close-after-ambiguous-reopen", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: proved, UpdatedAt: explicitAt, ClosedAt: explicitAt}, rig.runner.handlers...)
		assertSiblingPullState(t, rig, proved, record.PullRequestClosed, explicitAt)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
			t.Fatalf("issue after the later explicit close = %s, want done", got.Phase)
		}
		return
	}
	if scenario.recloseDuringRecovery || scenario.reopenOnComment {
		if runErr == nil {
			t.Fatal("the incomplete attempt must retry without retiring its checkpoint")
		}
		var due time.Time
		var raw []byte
		if err := rig.pool.QueryRow(t.Context(), `select next_at, payload from outbox where id = $1`, id).
			Scan(&due, &raw); err != nil {
			t.Fatalf("read the pending cleanup: %v", err)
		}
		var pending record.TaskPullRequestsClose
		if err := json.Unmarshal(raw, &pending); err != nil || pending.ClosingHead == nil {
			t.Fatalf("cleanup checkpoint was lost: %s, %v", raw, err)
		}
		if after := recordOf(t, rig.pool, rig.records, issue.Key); after.Phase != "verifying" {
			t.Fatalf("the incomplete cleanup moved the issue to %s", after.Phase)
		}
		mu.Lock()
		firstClose := closedAt
		mu.Unlock()
		if scenario.recloseDuringRecovery {
			if pending.ClosedAt == nil || !pending.ClosedAt.Equal(firstClose) || pending.ClosedHead != advanced {
				t.Fatalf("durable compensation target = %s, want the changed head at the first close", raw)
			}
			secondClose := firstClose.Add(time.Second)
			mu.Lock()
			state, at, closedAt = "closed", secondClose, secondClose
			mu.Unlock()
			applyFact(t, rig.pool, "test", "explicit-second-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: advanced, UpdatedAt: secondClose, ClosedAt: secondClose}, rig.runner.handlers...)
		} else {
			if !pending.ConfirmedClosed || !strings.Contains(runErr.Error(), "recorded lifecycle") {
				t.Fatalf("same-second reopen did not reject the stale settlement: checkpoint = %s, error = %v", raw, runErr)
			}
			assertSiblingPullState(t, rig, proved, record.PullRequestOpen, firstClose)
		}
		if err := rig.executeAt(id, due.Add(time.Second)); err != nil {
			t.Fatalf("retry after the race: %v", err)
		}
		mu.Lock()
		gotWrites, gotState := slices.Clone(writes), state
		mu.Unlock()
		if scenario.recloseDuringRecovery {
			if !slices.Equal(gotWrites, []string{"closed", "open"}) || gotState != "closed" {
				t.Fatalf("the later explicit close must stay closed: writes = %q, state = %s", gotWrites, gotState)
			}
			assertSiblingPullState(t, rig, advanced, record.PullRequestClosed, firstClose.Add(time.Second))
			key := fmt.Sprintf("acme/widgets#1/%q/%s", advanced, firstClose.UTC().Format(time.RFC3339Nano))
			var marked bool
			if err := rig.pool.QueryRow(t.Context(), `select exists (select from processed_events
				where source = 'compensated-sibling-pr-close' and event_id = $1)`, key).Scan(&marked); err != nil || !marked {
				t.Fatalf("the first provisional close lost its compensation mark: %t, %v", marked, err)
			}
		} else {
			if !slices.Equal(gotWrites, []string{"closed"}) || gotState != "open" {
				t.Fatalf("the explicit reopen must stay open without another close write: writes = %q, state = %s", gotWrites, gotState)
			}
			assertSiblingPullState(t, rig, proved, record.PullRequestOpen, firstClose)
		}
		return
	}
	if runErr != nil {
		t.Fatalf("execute the guarded sibling cleanup: %v", runErr)
	}
	mu.Lock()
	gotWrites, gotState := slices.Clone(writes), state
	firstClose := closedAt
	gotRefusals := refusedComments
	mu.Unlock()
	if scenario.changeGenerationOnRead {
		after := recordOf(t, rig.pool, rig.records, issue.Key)
		if after.Generation != issue.Generation+1 || gotState != "open" || len(gotWrites) != 0 || len(closing.calls()) != 0 {
			t.Fatalf("the old generation performed GitHub writes after the live read: generation = %d, state = %q, writes = %q, comments = %q",
				after.Generation, gotState, gotWrites, closing.calls())
		}
		return
	}
	if scenario.patchMissing {
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" ||
			!slices.Equal(gotWrites, []string{"missing"}) || gotState != "missing" || len(closing.calls()) != 0 {
			t.Fatalf("PATCH 404: phase = %s, GitHub state writes = %q, state = %q, comments = %q",
				got.Phase, gotWrites, gotState, closing.calls())
		}
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
			if err == nil && pr != nil {
				t.Errorf("GitHub reported #1 absent, but its record is still %+v", pr)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !scenario.pushDuring && !scenario.pushBefore {
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" ||
			!slices.Equal(gotWrites, []string{"closed"}) || gotState != "closed" {
			t.Fatalf("unchanged proved head: phase = %s, GitHub state writes = %q, final state = %q, want done and one close",
				got.Phase, gotWrites, gotState)
		}
		if scenario.commentMissing && gotRefusals != 1 {
			t.Fatalf("GitHub refused %d comments, want one refusal before the completed close", gotRefusals)
		}
		return
	}
	var wantWrites []string
	if scenario.reopenBeforeRead {
		wantWrites = []string{"closed"}
	} else if scenario.pushDuring {
		wantWrites = []string{"closed", "open"}
	}
	if gotState != "open" || !slices.Equal(gotWrites, wantWrites) || len(closing.calls()) != 0 {
		t.Fatalf("an unproved head must stay open without a merge comment: writes = %q, state = %q, comments = %q",
			gotWrites, gotState, closing.calls())
	}
	if scenario.pushDuring {
		applyFact(t, rig.pool, "test", "late-close-webhook", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: advanced, UpdatedAt: firstClose, ClosedAt: firstClose}, rig.runner.handlers...)
	}
	if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
		t.Fatalf("issue stands at %s, want verifying", got.Phase)
	}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
		if err == nil && (pr == nil || pr.HeadSHA != advanced || pr.State != record.PullRequestOpen) {
			t.Errorf("recorded pull request = %+v, want open at %s", pr, advanced)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	applyFact(t, rig.pool, "test", "repeat-close-check", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
		ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{}}, rig.runner.handlers...)
	var notices int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = 'close-unmerged-task-head' and strpos(payload->>'reason', $2) > 0`, issue.Key, advanced).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("architect notices on the advanced head = %d, %v, want exactly one", notices, err)
	}
	if scenario.reopenBeforeRead {
		// The suppression key names the bot's close response, not all closes of that head.
		later := firstClose.Add(2 * time.Minute)
		applyFact(t, rig.pool, "test", "later-human-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: advanced, UpdatedAt: later, ClosedAt: later}, rig.runner.handlers...)
		assertSiblingPullState(t, rig, advanced, record.PullRequestClosed, later)
	}
}

func TestSiblingSettlementFromAnExpiredLeaseCannotConsumeTheCurrentLease(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
	rig.pullRequestsOnGitHub(t, &closingGitHub{}, rig.branch(t, "t"), rig.branch(t, "m"))
	rig.merge(t, 2)
	var id int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = 'task_pull_requests_close'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	claim := func(now time.Time) record.OutboxRow {
		t.Helper()
		var row record.OutboxRow
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			claimed, ok, err := rig.records.ClaimRow(ctx, tx, id, now, rowLease)
			if err == nil && !ok {
				return fmt.Errorf("could not claim sibling cleanup row %d", id)
			}
			row = claimed
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	now := time.Now()
	stale, current := claim(now), claim(now.Add(rowLease+time.Second))
	if stale.LeaseToken == current.LeaseToken || stale.Attempts != current.Attempts {
		t.Fatalf("reclaim must change the lease without incrementing attempts: stale = %+v, current = %+v", stale, current)
	}
	pending := func() record.TaskPullRequestsClose {
		t.Helper()
		var raw []byte
		if err := rig.pool.QueryRow(t.Context(), `select payload from outbox where id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var row record.TaskPullRequestsClose
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	// Main does not contain the sibling head, so both executors reach ApplyFact to retire the
	// candidate without making a GitHub write. Let the expired executor reach it first.
	if err := rig.runner.execute(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	if row := pending(); row.SiblingDone || len(row.SiblingHeads) != 1 {
		t.Fatalf("stale lease changed the cleanup: %+v", row)
	}
	if err := rig.runner.execute(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	if row := pending(); !row.SiblingDone || len(row.SiblingHeads) != 0 {
		t.Fatalf("the current lease's settlement was suppressed: %+v", row)
	}
}

func assertSiblingPullState(t *testing.T, rig *taskBranchRig, head string, state record.PullRequestState, at time.Time) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
		if err == nil && (pr == nil || pr.HeadSHA != head || pr.State != state || !pr.HeadUpdatedAt.Equal(at)) {
			t.Errorf("recorded pull request = %+v, want %s at head %s and clock %s", pr, state, head, at)
		}
		return err
	}); err != nil {
		t.Fatal(err)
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
