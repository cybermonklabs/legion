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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
	if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
		t.Fatalf("read the issue's pull request again: %v", err)
	}
	if got := headReads(t, pool, "head-read"); got != 1 {
		t.Fatalf("two reads applied %d head facts, want 1: the second read found the record at the head GitHub shows", got)
	}
}

func TestThePerIssueReadFindsThePullRequestOfTheIssuesBranch(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var listed atomic.Int32
	w := readRuntime(pool, pullRequestStandIn(t, "handoff", opened, &listed).URL, quietLogger())
	if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
		t.Fatalf("read the issue's pull request: %v", err)
	}
	got, pr := capturePhase(t, pool)
	if got != phase.Testing {
		t.Fatalf("after the read the issue is in %s, want testing: the opened the read applied moves it on", got)
	}
	if pr == nil || pr.State != record.PullRequestOpen || pr.Number != 86 || pr.Branch != "legion/CAPTURE-1" || pr.HeadSHA != "handoff" || !pr.HeadUpdatedAt.Equal(opened) {
		t.Fatalf("after the read the record is %+v, want #86 open on legion/CAPTURE-1 at handoff, clock %v", pr, opened)
	}
	if listed.Load() != 1 || headReads(t, pool, "opened-read") != 1 {
		t.Fatalf("the read listed the branch %d times and applied %d opened facts, want 1 and 1", listed.Load(), headReads(t, pool, "opened-read"))
	}
}

func TestThePerIssueReadTellsTheArchitectOfAMissingPullRequest(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	w := readRuntime(pool, server.URL, quietLogger())
	for range 2 {
		if _, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", ""); err != nil {
			t.Fatalf("read the issue's pull request: %v", err)
		}
	}
	reasons := noticeReasons(t, pool, "pull-request-missing")
	if len(reasons) != 1 || !strings.Contains(reasons[0], "legion/CAPTURE-1") || !strings.Contains(reasons[0], "handoff") {
		t.Fatalf("two reads told pull-request-missing %q, want one naming the branch and the handoff commit", reasons)
	}
}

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
		case "/repos/acme/widgets/pulls", "/repos/acme/widgets/pulls/86/reviews", "/repos/acme/widgets/pulls/87/reviews":
			w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(stand.Server.Close)
	return stand
}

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

type startAnswer struct {
	state, head, base, mergeable, mergeState string
	merged                                   bool
}

var currentAnswer = startAnswer{state: "open", head: "code", base: "main", mergeable: "true", mergeState: "clean"}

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

func TestLegacyPullRequestReadersIgnoreOpenA2Rows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	seedOnMain(t, pool, "CAPTURE-2", 87, phase.Testing, "testing", "V")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, mode := range []string{"a1", "a2"} {
			if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{
				IssueKey: fmt.Sprintf("CAPTURE-%d", i+1), Project: "CAPTURE", Status: "testing",
				Mode: mode, ModeEpoch: 1, RunEpoch: 1, Revision: 1, AppliedEventSeq: int64(i + 1),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		read func(t *testing.T, w *workflowRuntime)
	}{
		{name: "boot", read: func(t *testing.T, w *workflowRuntime) {
			reads, err := w.issuesInWorkflow(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(reads) != 1 || reads[0].issue != "CAPTURE-1" || reads[0].pull.number != 86 {
				t.Errorf("boot selections = %+v, want only A1 pull request #86", reads)
			}
			w.readIssuesAtStart(ctx)
		}},
		{name: "queued merge-state reads", read: func(t *testing.T, w *workflowRuntime) {
			for _, number := range []int{86, 87} {
				if _, _, _, err := w.readMergeState(ctx, pullReadOf("acme/widgets", number)); err != nil {
					t.Fatalf("read the merge state of #%d: %v", number, err)
				}
			}
		}},
		{name: "queued handoff reads", read: func(t *testing.T, w *workflowRuntime) {
			for _, issue := range []string{"CAPTURE-1", "CAPTURE-2"} {
				if _, err := w.readIssuePullRequest(ctx, issue, ""); err != nil {
					t.Fatalf("read the pull request of %s: %v", issue, err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newIssueReadStandIn(t, captureHeadUpdated.Add(time.Hour))
			tc.read(t, readRuntime(pool, github.URL, quietLogger()))
			if got := github.count("/repos/acme/widgets/pulls/86"); got == 0 {
				t.Error("the legacy reader did not read the open A1 pull request #86")
			}
			if got := github.count("/repos/acme/widgets/pulls/87"); got != 0 {
				t.Errorf("the legacy reader read open A2 pull request #87 %d times, want none", got)
			}
		})
	}

	t.Run("base push", func(t *testing.T) {
		w := readRuntime(pool, "", quietLogger())
		pushOntoMain(t, pool, w, "new-base")
		for _, tc := range []struct {
			number int
			want   string
		}{{86, "new-base"}, {87, ""}} {
			var moved string
			if err := pool.QueryRow(ctx, "select base_moved from pull_requests where number = $1", tc.number).Scan(&moved); err != nil {
				t.Fatal(err)
			}
			if moved != tc.want {
				t.Errorf("pull request #%d records base push %q, want %q", tc.number, moved, tc.want)
			}
		}
	})
}

func TestQueuedLegacyPullConfirmationsDoNotPollA2(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"conflict confirm", "merge queue", "branch sweep"} {
		for _, mode := range []string{"a1", "a2"} {
			t.Run(read+"/"+mode, func(t *testing.T) {
				const issue, repo = "CAPTURE-1", "acme/widgets"
				const number = 86
				ctx := t.Context()
				rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return cleanPull })
				var payload record.OutboxPayload
				reads := func() int { return int(rig.reads.Load()) }
				switch read {
				case "conflict confirm":
					first := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
					rig.firstRead(t, first)
					payload = record.ConflictConfirm{Repo: repo, Number: number, Head: "code", FirstReadAt: first}
				case "merge queue":
					payload = record.MergeQueueRead{Repo: repo, Number: number, Head: "code"}
				case "branch sweep":
					payload = record.PullRequestBranchRead{Generation: 1, Repo: repo, Number: number, Branches: []string{claim.IssueBranch(issue)}}
					github := newIssueReadStandIn(t, captureHeadUpdated)
					rig.w.githubAPI = github.URL
					rig.runner.openPullRequestsOn = rig.w.openPullRequestsOn
					rig.runner.heardSpelling = func(repo string) string { return repo }
					reads = func() int { return github.count("/repos/acme/widgets/pulls") }
				}
				row := leasedOutboxRow(t, rig.pool, rig.runner.records, mustOutboxRow(t, issue, payload, time.Now()))
				if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "CAPTURE",
						Status: "in_progress", Mode: mode, ModeEpoch: 1, RunEpoch: 1, Revision: 1, AppliedEventSeq: 1})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if err := rig.runner.execute(ctx, row); err != nil {
					t.Fatal(err)
				}
				if got := reads(); (got > 0) != (mode == "a1") {
					t.Fatalf("legacy %s made %d GitHub reads in %s, want reads only in A1", read, got, mode)
				}
			})
		}
	}
}

func TestQueuedLinkedPullReadDoesNotPollOrNotifyA2(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const issue, number = "CAPTURE-1", 86
			ctx := t.Context()
			github := newLinkedGitHub(t)
			rig := newLinkedRig(t, isolatedOutboxPool(t), github)
			rig.seedWebhookIssue(t, number)
			enqueueOutbox(t, rig.pool, rig.w.records,
				mustOutboxRow(t, issue, record.PullRequestLinkRead{Repo: linkedDeploy, Number: number}, rig.clock.Now()))
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "CAPTURE",
					Status: "in_progress", Mode: mode, ModeEpoch: 1, RunEpoch: 1, Revision: 1, AppliedEventSeq: 1})
				return err
			}); err != nil {
				t.Fatal(err)
			}

			if err := rig.outbox().RunOnce(ctx); err != nil {
				t.Fatalf("drain the queued pull request link read: %v", err)
			}
			if reads := rig.webhookReads(t); len(reads) != 0 {
				t.Fatalf("queued link read left %+v, want it finished without retry", reads)
			}
			links := rig.webhookLinks(t)
			if len(links) != 1 {
				t.Fatalf("stored links = %+v, want the one seeded link", links)
			}
			told := noticeReasons(t, rig.pool, "pr-holds-close")
			if mode == "a2" {
				if requests := github.asked(); len(requests) != 0 {
					t.Errorf("A2 queued link read made GitHub requests %q, want none", requests)
				}
				if links[0].Refused != "" || links[0].ToldAt != nil || len(told) != 0 {
					t.Errorf("A2 queued link read left link %+v and close-hold notices %q, want neither refusal nor notice", links[0], told)
				}
				return
			}
			if got := github.askedAbout("/pulls/86"); !reflect.DeepEqual(got, []string{"GET /repos/acme/deploy/pulls/86"}) {
				t.Errorf("A1 read the linked pull request with %q, want one GitHub request", got)
			}
			if links[0].Refused != record.LinkRefusedUnreadable || links[0].ToldAt == nil ||
				len(told) != 1 || !strings.Contains(told[0], "GitHub answered 404") {
				t.Errorf("A1 queued link read left link %+v and close-hold notices %q, want one unreadable refusal and its notice", links[0], told)
			}
		})
	}
}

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
