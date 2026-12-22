package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Drive the real startup reader for a task. Fixtures written before task keys were stored can
// omit the task and let the issue's current plan name it.
func (w *workflowRuntime) readIssuePullRequest(ctx context.Context, key, task string) (bool, error) {
	if task == "" {
		recorded, err := issueRecord(ctx, w.pool, w.records, key, task)
		if err != nil || recorded.issue == nil || !recorded.judged {
			return false, err
		}
		task = recorded.task
	}
	answer, err := w.readStartRead(ctx, startRead{issue: key, task: task})
	return answer.computing, err
}

// A webhook GitHub never delivers leaves the record at a head GitHub has moved past, and every
// decision after it - a review, READY, a CI verdict - judged against that head. The per-issue read
// is the backstop: it reads the issue's own pull request and applies the synchronize the webhook
// would have carried, with GitHub's updated_at as its clock, so the record stands at the head
// GitHub shows.
func TestThePerIssueReadFollowsAStaleRecordedHead(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
	w := readRuntime(pool, pullRequestStandIn(t, "pushed", read, &atomic.Int32{}).URL, quietLogger())
	if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
		t.Fatalf("read the issue's pull request: %v", err)
	}
	_, pr := capturePhase(t, pool)
	if pr.HeadSHA != "pushed" || !pr.HeadUpdatedAt.Equal(read) {
		t.Fatalf("after the read the record is at %q (clock %v), want pushed (clock %v)", pr.HeadSHA, pr.HeadUpdatedAt, read)
	}
	if got := headReads(t, pool, "head-read"); got != 1 {
		t.Fatalf("the read applied %d head facts, want 1", got)
	}
	// A second read of the same pull request finds the head it already applied and moves it no
	// further: the read is safe to run twice. What that second read does apply is the
	// mergeability fact every answering read applies, whose read time is what moved
	// (applyMergeability).
	if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
		t.Fatalf("read the issue's pull request again: %v", err)
	}
	if got := headReads(t, pool, "head-read"); got != 1 {
		t.Fatalf("two reads applied %d head facts, want 1: the second read found the record at the head GitHub shows", got)
	}
}

// Startup can recover an opened event for a task that has not handed off. It records the pull
// request without advancing the task before its implementer completes.
func TestStartupFindsAnOpenPullRequestForAnUnheldTask(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "")
	var listed atomic.Int32
	w := readRuntime(pool, pullRequestStandIn(t, "handoff", opened, &listed).URL, quietLogger())
	if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
		t.Fatalf("read the issue's pull request: %v", err)
	}
	got, pr := capturePhase(t, pool)
	if got != phase.Implementing {
		t.Fatalf("after the read the issue is in %s, want implementing until the implementer completes", got)
	}
	if pr == nil || pr.State != record.PullRequestOpen || pr.Number != 86 || pr.Branch != "legion/CAPTURE-1" || pr.HeadSHA != "handoff" || !pr.HeadUpdatedAt.Equal(opened) {
		t.Fatalf("after the read the record is %+v, want #86 open on legion/CAPTURE-1 at handoff, clock %v", pr, opened)
	}
	if listed.Load() != 1 || headReads(t, pool, "opened-read") != 1 {
		t.Fatalf("the read listed the branch %d times and applied %d opened facts, want 1 and 1", listed.Load(), headReads(t, pool, "opened-read"))
	}
}

// A held report from a prior boot waits for an opened event. Startup must not list the branch
// or apply the legacy missing-pull-request notice on its account.
func TestStartupDoesNotListTheBranchForAnAlreadyHeldReport(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	w := readRuntime(pool, server.URL, quietLogger())
	for range 2 {
		if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
			t.Fatalf("read the issue's pull request: %v", err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("two startup reads made %d GitHub requests while the report was held, want none", requests.Load())
	}
	if reasons := noticeReasons(t, pool, "pull-request-missing"); len(reasons) != 0 {
		t.Fatalf("startup told the architect %q for a held report, want no legacy notice", reasons)
	}
}

// The daemon reads an issue's pull request when one of its agents hands off: the completion is the
// moment it decides the issue's next step, and the state it decides by must be GitHub's own. The
// read is queued by the completion and made on the runtime's own goroutine, for that issue alone -
// another issue's pull request is not read, and its record stands where its own webhooks left it.
func TestAHandoffCompletionReadsThatIssuesPullRequestAlone(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
	seedSecondIssue(t, pool)
	github := newIssueReadStandIn(t, read)
	w := readRuntime(pool, github.URL, quietLogger())
	w.handedOff = newWakeSetBy(compareTaskReads)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.readHandedOff(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the handed-off reader to stop", stopped)
	}()

	w.handoffCompleted("CAPTURE-1", "")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, pr := capturePhase(t, pool); pr.HeadSHA == "pushed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the completion's read did not follow CAPTURE-1's head; GitHub was read %v", github.counts())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := github.count("/repos/acme/widgets/pulls/86"); got != 1 {
		t.Fatalf("the completion read pull request 86 %d times, want 1", got)
	}
	if got := github.count("/repos/acme/widgets/pulls/87"); got != 0 {
		t.Fatalf("the completion read pull request 87 %d times, want none: the handoff was CAPTURE-1's", got)
	}
	var other *record.PullRequest
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		other, err = record.NewStore().PullRequestOnBranch(context.Background(), tx, "CAPTURE-2", claim.IssueBranch("CAPTURE-2"))
		return err
	}); err != nil {
		t.Fatalf("read CAPTURE-2's pull request: %v", err)
	}
	if other == nil || other.HeadSHA != "code" {
		t.Fatalf("CAPTURE-2's record is %+v, want it still at code", other)
	}
}

func TestAHeldHandoffRetriesItsPullRequestRead(t *testing.T) {
	t.Parallel()
	const (
		issue  = "CAPTURE-1"
		task   = "default"
		repo   = "acme/widgets"
		branch = "legion/CAPTURE-1"
		parent = "1111111111111111111111111111111111111111"
		head   = "2222222222222222222222222222222222222222"
		report = "implement-on-head"
		number = 86
	)
	for _, tc := range []struct {
		name           string
		rateLimited    bool
		firstWorks     bool
		persistent     bool
		afterInventory bool
		startupWorks   bool
	}{
		{name: "recovers_after_numbered_read_fails"},
		{name: "numbered_read_is_rate_limited", rateLimited: true},
		{name: "first_handoff_read_succeeds", firstWorks: true},
		{name: "persistent_failure_backs_off", persistent: true},
		{name: "startup_numbered_read_fails_after_inventory", afterInventory: true},
		{name: "startup_numbered_answer_arrives_after_hold", afterInventory: true, startupWorks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			captureOnMain(phase.Implementing, "in_progress")(t, pool)
			token, err := claim.NewToken("capture", issue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			updated := captureHeadUpdated.Add(time.Second)
			answer := currentAnswer
			answer.head = head
			if tc.startupWorks {
				answer.mergeable, answer.mergeState = "false", "dirty"
			}
			body := answer.json(number, issue, updated)
			startReading, allowStartRead := make(chan struct{}), make(chan struct{})
			var detailReads, failedReads, recoveredReads atomic.Int32
			var available atomic.Bool
			github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" || r.URL.RawQuery != "" {
					githubtest.Unexpected(t, w, r)
					return
				}
				if count := detailReads.Add(1); count == 1 && tc.afterInventory {
					close(startReading)
					select {
					case <-allowStartRead:
					case <-r.Context().Done():
						return
					}
				}
				if !available.Load() {
					failedReads.Add(1)
					if tc.rateLimited {
						w.Header().Set("Retry-After", "1")
						http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusTooManyRequests)
					} else {
						http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
					}
					return
				}
				recoveredReads.Add(1)
				fmt.Fprint(w, body)
			}})
			w := readRuntime(pool, github.URL, quietLogger())
			available.Store(tc.firstWorks)
			ctx, cancel := context.WithCancel(t.Context())
			var workers sync.WaitGroup
			defer func() {
				cancel()
				workers.Wait()
			}()

			read := func() issueRecords {
				t.Helper()
				got, err := issueRecord(ctx, pool, w.records, issue, task)
				if err != nil {
					t.Fatal(err)
				}
				if got.issue == nil || got.plan == nil || got.task != task {
					t.Fatalf("no stored task %s of %s: %+v", task, issue, got)
				}
				return got
			}
			implementation, _ := read().plan.TaskOf(task)
			standing := func(got issueRecords) phase.Phase {
				row, _ := got.plan.TaskOf(task)
				merging, _ := got.plan.MergingTask()
				at, _ := record.StandingOfTask(*got.issue, row, record.Line(got.plan.Steps[task], task == merging))
				return at
			}
			assertHead := func(want string) {
				t.Helper()
				if pr := read().pullRequest(); pr == nil || pr.Number != number || pr.HeadSHA != want || !pr.HeadUpdatedAt.Equal(updated) {
					t.Fatalf("task %s pull request = %+v; want #%d at %s, updated at %s", task, pr, number, want, updated)
				}
			}
			assertHeld := func() {
				t.Helper()
				assertHead(parent)
				if got := read(); got.issue.Phase != phase.Implementing || standing(got) != phase.Implementing {
					t.Fatalf("issue/task = %s/%s; want the completion still held in implementing", got.issue.Phase, standing(got))
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					rows, err := w.records.Phases(ctx, tx, issue)
					if err != nil {
						return err
					}
					row, _ := record.StepRowOf(rows, claim.RoleImplementer, task, implementation.Place.Position)
					if row.HandoffRecord != report || row.HandoffCommit != head {
						return fmt.Errorf("implementation report is %q at %q; want %q at %q", row.HandoffRecord, row.HandoffCommit, report, head)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}

			applyFact(t, pool, "github", "synchronize-head", intake.PullRequestSynchronized{
				Repo: repo, Number: number, Branch: branch, Base: "main", Before: parent, HeadSHA: head, Sender: "worker", UpdatedAt: updated,
			}, w.handlers...)
			assertHead(head)
			applyFact(t, pool, "github", "late-synchronize-parent", intake.PullRequestSynchronized{
				Repo: repo, Number: number, Branch: branch, Base: "main", Before: "code", HeadSHA: parent, Sender: "worker", UpdatedAt: updated,
			}, w.handlers...)
			assertHead(parent)
			writeReport := func() {
				t.Helper()
				result, err := complete(t, ctx, pool, "report-complete", intake.HandoffComplete{
					Issue: issue, Task: task, Generation: 1, Role: claim.RoleImplementer, Claim: token,
					Commit: head, Summary: "implemented", HandoffRecord: report, HandoffVersion: 1, RequireRecordedHead: true,
				}, w.handlers...)
				if err != nil || result.Refusal != nil || result.Duplicate {
					t.Fatalf("apply the report at %s = %+v, %v; want accepted", head, result, err)
				}
				assertHeld()
			}
			if !tc.afterInventory {
				writeReport()
			}

			if tc.afterInventory {
				done := make(chan struct{})
				workers.Go(func() {
					w.readIssuesAtStart(ctx)
					close(done)
				})
				await := func(reason string, signal <-chan struct{}) {
					t.Helper()
					testwait.Eventually(t, reason, func() bool {
						select {
						case <-signal:
							return true
						default:
							return false
						}
					})
				}
				await("the numbered startup read to get past inventory", startReading)
				writeReport()
				if tc.startupWorks {
					available.Store(true)
					close(allowStartRead)
					await("the numbered startup read to finish", done)
					// The in-flight startup answer must not lead to a branch activity or rules
					// read once the task holds a report. The handler refuses every such call.
					if calls := detailReads.Load(); calls != 1 {
						t.Fatalf("startup made %d numbered reads, want one", calls)
					}
					runHeldPullRequestReads(t, w)
					if at, pr := capturePhase(t, pool); at != phase.Testing || pr == nil || pr.HeadSHA != head {
						t.Fatalf("after startup and its durable read: %s at %+v, want testing at %s", at, pr, head)
					}
					return
				}
				// An older daemon could accept the report after the inventory, but write no
				// durable read. Leave recovery to the startup read, which GitHub fails.
				deleted, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind = $2", issue, record.OutboxKindHeldPullRequestRead)
				if err != nil || deleted.RowsAffected() != 1 {
					t.Fatalf("remove the live read to model the prior release: %v, %v", deleted, err)
				}
				close(allowStartRead)
				await("the numbered startup read to finish", done)
				assertHeld()
				if detailReads.Load() != 1 || failedReads.Load() != 1 {
					t.Fatalf("startup made %d detail reads with %d failures; want one failed numbered read", detailReads.Load(), failedReads.Load())
				}
				if got := outboxRowsOfKind(t, pool, issue, record.OutboxKindHeldPullRequestRead); got != 1 {
					t.Fatalf("the failed startup read left %d durable reads, want one", got)
				}
			}
			if tc.afterInventory {
				available.Store(true)
			}
			runner := w.newOutbox(nil, nil, nil, nil, false)
			runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneDocuments }
			now := time.Now().UTC()
			if tc.afterInventory {
				now = now.Add(3 * time.Hour)
			}
			runner.now = func() time.Time { return now }
			run := func() {
				t.Helper()
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			run()
			if !tc.firstWorks && !tc.afterInventory {
				if failedReads.Load() != 1 {
					t.Fatalf("the first outbox read did not fail its numbered read: %d failed reads", failedReads.Load())
				}
				assertHeld()
				if !tc.persistent {
					available.Store(true)
				}
				nextRetry := func(failures int32) time.Time {
					t.Helper()
					var attempts int
					var due time.Time
					if err := pool.QueryRow(ctx, `select attempts, next_at from outbox where issue = $1 and kind = $2`,
						issue, record.OutboxKindHeldPullRequestRead).Scan(&attempts, &due); err != nil {
						t.Fatalf("read durable retry deadline: %v", err)
					}
					if got := failedReads.Load(); got != failures || detailReads.Load() != failures || attempts != int(failures) {
						t.Fatalf("%d detail reads, %d failed reads and %d attempts; want %d of each",
							detailReads.Load(), got, attempts, failures)
					}
					if wait := due.Sub(now); wait <= 0 || wait > heldPullRequestReadRetryCap {
						t.Fatalf("held read retry waits %s; want positive backoff up to %s", wait, heldPullRequestReadRetryCap)
					}
					return due
				}
				due := nextRetry(1)
				if tc.persistent {
					for failures := int32(1); failures < 4; failures++ {
						wait := due.Sub(now)
						now = due.Add(-time.Nanosecond)
						run()
						if got := detailReads.Load(); got != failures {
							t.Fatalf("GitHub was read before its retry deadline: %d detail reads, want %d", got, failures)
						}
						now = due
						run()
						due = nextRetry(failures + 1)
						if next := due.Sub(now); next <= wait && wait < heldPullRequestReadRetryCap {
							t.Fatalf("after another failure the retry waits %s, want longer than %s up to the cap", next, wait)
						}
						assertHeld()
					}
					return
				}
				now = due
				run()
			}
			testwait.Until(t, "GitHub recovery to release the same completion at its reported head", func() ([3]string, bool) {
				got := read()
				pr := got.numbered(repo, number)
				state := [3]string{string(got.issue.Phase), string(standing(got)), "(missing pull request)"}
				if pr != nil {
					state[2] = pr.HeadSHA
				}
				return state, state == [3]string{string(phase.Testing), string(phase.Testing), head}
			})
			if got := recoveredReads.Load(); got != 1 {
				t.Fatalf("GitHub answered %d successful numbered reads; want one", got)
			}
		})
	}
}

// seedSecondIssue records CAPTURE-2 in testing with its own pull request 87 open on its own branch
// at head code, so a read of another issue that reaches for it is seen.
func seedSecondIssue(t *testing.T, pool *store.Pool) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: "CAPTURE-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-2", Project: "CAPTURE", Title: "another root",
			Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}, phase.Testing); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-2", Repo: "acme/widgets",
			Number: 87, Branch: "legion/CAPTURE-2", HeadSHA: "code", CheckedHead: "code", Failing: []string{},
			Generation: 1, Snapshot: "settled"}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-2", Role: claim.RoleImplementer, Claim: "implement-claim-2"})
	}); err != nil {
		t.Fatalf("seed the second issue: %v", err)
	}
}

// issueReadStandIn is GitHub's REST API for acme/widgets with a pull request for each of two
// issues - 86 on legion/CAPTURE-1 and 87 on legion/CAPTURE-2, both open at head pushed, where both
// records stand at code - counting every path it answers, so a test can see which pull request a
// read asked for and which it left alone.
type issueReadStandIn struct {
	*httptest.Server
	mu   sync.Mutex
	read map[string]int
}

func newIssueReadStandIn(t *testing.T, updated time.Time) *issueReadStandIn {
	t.Helper()
	stand := &issueReadStandIn{read: map[string]int{}}
	pull := func(number int, issue string) string {
		return `{"number":` + strconv.Itoa(number) + `,"state":"open","html_url":"https://github.com/acme/widgets/pull/` + strconv.Itoa(number) + `",` +
			`"body":"Dispatch: ` + issue + `","base":{"ref":"main"},"head":{"ref":"legion/` + issue + `","sha":"pushed"},` +
			`"updated_at":"` + updated.Format(time.RFC3339) + `","mergeable":true}`
	}
	stand.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stand.mu.Lock()
		stand.read[r.URL.Path]++
		stand.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/compare/") {
			w.Write([]byte(`{"status":"ahead","files":[{"filename":"src/widget.go"}]}`))
			return
		}
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(pull(86, "CAPTURE-1")))
		case "/repos/acme/widgets/pulls/87":
			w.Write([]byte(pull(87, "CAPTURE-2")))
		case "/repos/acme/widgets/pulls/86/reviews", "/repos/acme/widgets/pulls/87/reviews":
			w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(stand.Server.Close)
	return stand
}

// count is how often the stand-in answered path, and counts every path it answered.
func (s *issueReadStandIn) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read[path]
}

func (s *issueReadStandIn) counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	counted := map[string]int{}
	for path, n := range s.read {
		counted[path] = n
	}
	return counted
}

// The read stamp (record.PullRequest.StateReadAt) is the moment GitHub's answer was in hand, as
// its own doc and intake.PullRequestMergeability.ReadAt's say, and never a later moment of the
// read's own work. A per-issue read that finds GitHub showing a head the record has not recorded
// follows that head before it applies what the answer said about merging it (followHead): it asks
// GitHub for the branch's activity and applies the synchronize under the fact lock, which the
// GitHub consumer's backlog can hold for a while. A stamp taken once the follow is over dates the
// answer later than GitHub gave it, which is the freshness the stamp exists not to invent: a
// reader then trusts a merge state as newer than it is by however long the follow took. So the
// stamp must be no later than the first request the read makes after GitHub's answer, here the
// activity read, which the stand-in holds for a moment to stand in for a slow follow.
func TestTheReadStampIsWhenGitHubAnsweredNotWhenTheHeadFollowEnded(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
	pull := `{"number":86,"state":"open","html_url":"https://github.com/acme/widgets/pull/86","body":"Dispatch: CAPTURE-1",` +
		`"base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"pushed","repo":{"full_name":"acme/widgets"}},"updated_at":"` +
		updated.Format(time.RFC3339) + `","mergeable":true,"mergeable_state":"blocked"}`
	const followTakes = 300 * time.Millisecond
	var mu sync.Mutex
	var answered, followed time.Time
	api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch strings.ToLower(r.URL.Path) {
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(pull))
			mu.Lock()
			if answered.IsZero() {
				answered = time.Now()
			}
			mu.Unlock()
		case "/repos/acme/widgets/pulls/86/reviews":
			w.Write([]byte(`[]`))
		case "/repos/acme/widgets/activity":
			mu.Lock()
			if followed.IsZero() {
				followed = time.Now()
			}
			mu.Unlock()
			time.Sleep(followTakes)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}})
	w := readRuntime(pool, api.URL, quietLogger())
	readCapture(t, w)
	_, pr := capturePhase(t, pool)
	mu.Lock()
	defer mu.Unlock()
	if pr.HeadSHA != "pushed" || followed.IsZero() {
		t.Fatalf("the read left the record at %q and asked for the branch's activity at %v; want it to follow GitHub's head pushed, asking for the activity",
			pr.HeadSHA, followed)
	}
	if pr.StateReadAt.IsZero() || pr.MergeState != record.MergeStateBlocked {
		t.Fatalf("the read recorded merge state %q read at %v, want blocked with the moment of the read", pr.MergeState, pr.StateReadAt)
	}
	if pr.StateReadAt.After(followed) {
		t.Fatalf("stateReadAt = %s, %s after the read went on to ask GitHub for the branch's activity (%s) and %s after GitHub answered the pull request (%s): "+
			"the stamp is the moment the follow ended, not the moment GitHub's answer was in hand",
			pr.StateReadAt.UTC().Format(time.RFC3339Nano), pr.StateReadAt.Sub(followed), followed.UTC().Format(time.RFC3339Nano),
			pr.StateReadAt.Sub(answered), answered.UTC().Format(time.RFC3339Nano))
	}
}

// startAnswer is one pull request as GitHub's GET /pulls/{number} answers the start read: its
// state, whether that close was a merge, its head and base, and its `mergeable` and
// `mergeable_state`.
type startAnswer struct {
	state, head, base, mergeable, mergeState string
	merged                                   bool
}

// currentAnswer is how GitHub answers a pull request whose record the stand-ins here seed: open at
// head code on base main, mergeable and clean.
var currentAnswer = startAnswer{state: "open", head: "code", base: "main", mergeable: "true", mergeState: "clean"}

// json is a as GitHub answers it for pull request number of issue, changed at updated.
func (a startAnswer) json(number int, issue string, updated time.Time) string {
	at := updated.Format(time.RFC3339)
	closed := ""
	if a.state == "closed" {
		closed = fmt.Sprintf(`,"closed_at":%q`, at)
	}
	if a.merged {
		closed += fmt.Sprintf(`,"merged":true,"merge_commit_sha":"merge-%d","merged_at":%q`, number, at)
	}
	return fmt.Sprintf(`{"number":%d,"state":%q,"html_url":"https://github.com/acme/widgets/pull/%d","body":"Dispatch: %s",`+
		`"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/%s","sha":%q,"repo":{"full_name":"acme/widgets"}},`+
		`"updated_at":%q,"mergeable":%s,"mergeable_state":%q,"requested_reviewers":[],"requested_teams":[]%s}`,
		number, a.state, number, issue, a.base, issue, a.head, at, a.mergeable, a.mergeState, closed)
}

// The daemon's start reads every open pull request the record holds again, and a fact GitHub
// answers that the record does not hold is one some event never brought: a lost synchronize, close
// or merge, a review whose webhook never came, a base GitHub retargeted the pull request onto (its
// `edited` is decoded to no fact), or a push onto the base that changed whether the head merges or
// that GitHub is still recomputing it after: `mergeable` null for the head and base the record holds
// a computed answer for, which is what GitHub answers the first request after such a push.
// For each record that owes the start no read, the start read logs one recovered_by_boot_read line
// naming each such fact with what the record held and what GitHub answered, beside the clocks a
// reader matches to Dispatch's delivery log, and logs nothing for a record GitHub answers as it
// holds it. A record that owes the start a read (startReadOwed) - one holding no merge answer the
// readers stop at, or one whose round an approval waits on GitHub for - stands for a read the
// restart ended, which is expected to change it, so nothing of it is compared. So does one whose
// debt cannot be worked out, which the start read then takes as owed rather than stop its reads. A
// record that comes to hold no merge answer the readers stop at only after the listing, as a push
// onto its base the stream replays meanwhile leaves it, has its mergeable left out, which that push
// owes a read of, and every other fact compared: no push brings a review. A merge state GitHub
// recomputed when checks concluded is no such fact either: no event carries it, and the daemon reads
// it only where a fact owes the read. One boot_read_summary line counts the records read, those
// whose read failed or that a rate limit left unread, those that owed a read, and those a fact was
// recovered of. CAPTURE-1's #86, read first, is the record each case varies, CAPTURE-2's #87 the
// one GitHub answers as recorded, except where a case says otherwise.
func TestTheStartReadLogsEachFactOfARecordThatNoEventBrought(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	at := func(change func(*startAnswer)) startAnswer {
		answer := currentAnswer
		change(&answer)
		return answer
	}
	for _, tc := range []struct {
		name         string
		approved86   bool
		unreadable86 bool
		pr86         startAnswer
		limit86      bool
		pr87         startAnswer
		fail87       bool
		unknown87    bool
		baseMoved87  bool
		cutAt86      bool
		want         map[string][2]string
		summary      map[string]float64
	}{
		{name: "a lost synchronize", pr86: at(func(a *startAnswer) { a.head = "pushed" }),
			want: map[string][2]string{"head": {"code", "pushed"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "a lost close", pr86: at(func(a *startAnswer) { a.state = "closed" }),
			want: map[string][2]string{"state": {"open", "closed"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "a lost merge", pr86: at(func(a *startAnswer) { a.state, a.merged = "closed", true }),
			want: map[string][2]string{"state": {"open", "merged"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "a base GitHub retargeted", pr86: at(func(a *startAnswer) { a.base = "release/1.0" }),
			want: map[string][2]string{"base": {"main", "release/1.0"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "a lost push onto the base", pr86: at(func(a *startAnswer) { a.mergeable, a.mergeState = "false", "dirty" }),
			want: map[string][2]string{"mergeable": {"MERGEABLE", "CONFLICTING"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "a lost push onto the base that GitHub still computes", pr86: at(func(a *startAnswer) { a.mergeable, a.mergeState = "null", "unknown" }),
			want: map[string][2]string{"mergeable": {"MERGEABLE", "UNKNOWN"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "a lost synchronize that GitHub still computes", pr86: at(func(a *startAnswer) { a.head, a.mergeable, a.mergeState = "pushed", "null", "unknown" }),
			want: map[string][2]string{"head": {"code", "pushed"}}, summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 1}},
		{name: "nothing GitHub answers differs", pr86: currentAnswer,
			summary: map[string]float64{"listed": 2, "read": 2, "failed": 0, "owed": 0, "recovered": 0}},
		{name: "a merge state checks moved", pr86: at(func(a *startAnswer) { a.mergeState = "unstable" }),
			summary: map[string]float64{"read": 2, "failed": 0, "owed": 0, "recovered": 0}},
		{name: "a record holding no answer is counted and not compared", pr86: currentAnswer, unknown87: true,
			pr87:    startAnswer{state: "open", head: "pushed", base: "main", mergeable: "true", mergeState: "clean"},
			summary: map[string]float64{"read": 2, "failed": 0, "owed": 1, "recovered": 0}},
		{name: "a record whose round an approval waits on is counted and not compared", approved86: true, pr86: at(func(a *startAnswer) { a.head = "pushed" }),
			summary: map[string]float64{"read": 2, "failed": 0, "owed": 1, "recovered": 0}},
		{name: "a mergeable a push after the listing explains is counted owed", baseMoved87: true, pr86: currentAnswer,
			pr87:    startAnswer{state: "open", head: "code", base: "main", mergeable: "false", mergeState: "dirty"},
			summary: map[string]float64{"read": 2, "failed": 0, "owed": 1, "recovered": 0}},
		{name: "a record whose debt cannot be worked out is counted and not compared", unreadable86: true, pr86: at(func(a *startAnswer) { a.head = "pushed" }),
			summary: map[string]float64{"read": 2, "failed": 0, "owed": 1, "recovered": 0}},
		{name: "a read that fails", pr86: currentAnswer, fail87: true,
			summary: map[string]float64{"read": 1, "failed": 1, "owed": 0, "recovered": 0}},
		{name: "a start cut short counts only the reads it finished", cutAt86: true, pr86: currentAnswer,
			summary: map[string]float64{"listed": 2, "read": 0, "failed": 0, "owed": 0, "recovered": 0}},
		{name: "a rate limit", limit86: true,
			summary: map[string]float64{"read": 0, "failed": 2, "owed": 0, "recovered": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			switch {
			case tc.approved86:
				seedCapture(t, pool, phase.Reviewing, "needs_review", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: "review-claim",
					Decision: &record.ReviewDecision{State: "approved", Head: "code"}})
			default:
				seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
			}
			seedSecondIssue(t, pool)
			if _, err := pool.Exec(context.Background(), "update pull_requests set base = 'main'"); err != nil {
				t.Fatalf("record the base: %v", err)
			}
			if !tc.unknown87 {
				if _, err := pool.Exec(context.Background(), "update pull_requests set mergeability = 'MERGEABLE', merge_state = 'clean' where number = 87"); err != nil {
					t.Fatalf("record #87's answer: %v", err)
				}
			}
			pr87 := currentAnswer
			if tc.pr87 != (startAnswer{}) {
				pr87 = tc.pr87
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/pulls/86":
					if tc.cutAt86 {
						cancel()
						select {
						case <-r.Context().Done():
						case <-time.After(10 * time.Second):
						}
						return
					}
					if tc.limit86 {
						w.Header().Set("X-Ratelimit-Remaining", "0")
						http.Error(w, `{"message":"API rate limit exceeded for installation ID 1."}`, http.StatusForbidden)
						return
					}
					if tc.baseMoved87 {
						if _, err := pool.Exec(r.Context(), "update pull_requests set base_moved = 'moved' where number = 87"); err != nil {
							t.Errorf("record the push onto #87's base: %v", err)
						}
					}
					w.Write([]byte(tc.pr86.json(86, "CAPTURE-1", updated)))
				case "/repos/acme/widgets/pulls/87":
					if tc.fail87 {
						http.NotFound(w, r)
						return
					}
					w.Write([]byte(pr87.json(87, "CAPTURE-2", updated)))
				default:
					http.NotFound(w, r)
				}
			}})
			logs := &syncBuffer{}
			log := slog.New(slog.NewJSONHandler(logs, nil))
			w := readRuntime(pool, api.URL, log)
			if tc.unreadable86 {
				armed := &armedFailure{}
				armed.on.Store(true)
				w.engineOver(issueUnreadable{Store: record.NewStore(), key: "CAPTURE-1", armed: armed})
			}

			w.readIssuesAtStart(ctx)

			lines := loggedMessages(t, logs.String(), "recovered_by_boot_read")
			if len(tc.want) == 0 {
				if len(lines) != 0 {
					t.Fatalf("the start read logged %v, want no recovered_by_boot_read line", lines)
				}
			} else {
				if len(lines) != 1 {
					t.Fatalf("the start read logged %d recovered_by_boot_read lines %v, want one, of #86", len(lines), lines)
				}
				line := lines[0]
				if line["repo"] != "acme/widgets" || line["pullRequest"] != float64(86) || line["issue"] != "CAPTURE-1" {
					t.Fatalf("the line names %v#%v of %v, want acme/widgets#86 of CAPTURE-1: %v", line["repo"], line["pullRequest"], line["issue"], line)
				}
				if line["head_updated_at"] != captureHeadUpdated.Format(time.RFC3339) || line["updated_at"] != updated.Format(time.RFC3339) {
					t.Fatalf("the line names the record changed at %v and GitHub's answer at %v, want %s and %s: %v",
						line["head_updated_at"], line["updated_at"], captureHeadUpdated.Format(time.RFC3339), updated.Format(time.RFC3339), line)
				}
				var fields []any
				for field, values := range tc.want {
					fields = append(fields, field)
					if got, want := line[field], map[string]any{"recorded": values[0], "read": values[1]}; !reflect.DeepEqual(got, want) {
						t.Fatalf("the line names %s as %v, want %v: %v", field, got, want, line)
					}
				}
				if !reflect.DeepEqual(line["fields"], fields) {
					t.Fatalf("the line names the fields %v, want %v: %v", line["fields"], fields, line)
				}
			}
			summaries := loggedMessages(t, logs.String(), "boot_read_summary")
			if len(summaries) != 1 {
				t.Fatalf("the start read logged %d boot_read_summary lines %v, want one", len(summaries), summaries)
			}
			for key, want := range tc.summary {
				if got := summaries[0][key]; got != want {
					t.Fatalf("the summary counts %s %v, want %v: %v", key, got, want, summaries[0])
				}
			}
		})
	}
}

// issueUnreadable is an engine's records whose first read of issue key, once armed, runs a
// statement the database refuses, which aborts the transaction it runs in, and fails as that
// statement does; every other read is the records' own.
type issueUnreadable struct {
	record.Store
	key   string
	armed *armedFailure
}

func (s issueUnreadable) Issue(ctx context.Context, tx pgx.Tx, issue string) (*record.Issue, error) {
	if issue == s.key && s.armed.fire() {
		_, err := tx.Exec(ctx, "select from no_such_relation")
		return nil, err
	}
	return s.Store.Issue(ctx, tx, issue)
}

// baseMovesBeforeItsRead is a runtime's records whose first read of pull request number's row, once
// armed, first records a push onto its base (base_moved), as the stream's replay of that push does
// between the start's listing and its read of the pull request; every other read is the records'
// own.
type baseMovesBeforeItsRead struct {
	record.Store
	pool   *store.Pool
	number int
	armed  *armedFailure
}

func (s baseMovesBeforeItsRead) PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	if number == s.number && s.armed.fire() {
		if _, err := s.pool.Exec(context.Background(), "update pull_requests set base_moved = 'moved' where number = $1", number); err != nil {
			return nil, err
		}
	}
	return s.Store.PullRequestRowByNumber(ctx, tx, repo, number)
}
