package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

// An issue's pull request is recorded only by its opened webhook, so one lost leaves the issue in
// implementing with its pull request open on GitHub and its implementer waiting. The per-issue read
// of an issue whose record holds no pull request looks up the open one on the issue's branch and
// applies the opened that webhook would have carried, which records it and moves the issue on; it
// then reads that pull request, as it reads a recorded one.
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

// An implementer that completed with no pull request open on its branch leaves its issue waiting in
// implementing with nobody told. The per-issue read, the one its completion queues, finds no open
// pull request there and tells the issue's architect - once per handoff commit, however often the
// read runs.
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

// A restart must read a record with unfinished merge-state work without reading a current record.
func TestTheStartReadReadsOnlyARecordThatOwesItARead(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		approved86    bool
		unreadable86  bool
		hold87        string
		cut87         bool
		fail87Once    bool
		limit86       bool
		read86        int
		read87        int
		owed, skipped float64
	}{
		{name: "a record holding no merge answer", hold87: "merge_state = '', mergeability = ''", read87: 1, owed: 1, skipped: 1},
		{name: "a record holding unknown", hold87: "merge_state = 'unknown', mergeability = 'UNKNOWN'", read87: 1, owed: 1, skipped: 1},
		{name: "a record holding mergeable null", hold87: "merge_state = 'blocked', mergeability = 'UNKNOWN'", read87: 1, owed: 1, skipped: 1},
		{name: "a record holding an incomplete blocked", hold87: "merge_state = 'blocked', mergeability = 'MERGEABLE'", read87: 1, owed: 1, skipped: 1},
		{name: "a record read before its base moved", hold87: "merge_state = 'clean', mergeability = 'MERGEABLE', base_moved = 'main-2'", read87: 1, owed: 1, skipped: 1},
		{name: "a record whose round an approval waits on", approved86: true, hold87: "merge_state = 'clean', mergeability = 'MERGEABLE'", read86: 1, owed: 1, skipped: 1},
		{name: "a record whose debt cannot be worked out", unreadable86: true, hold87: "merge_state = 'clean', mergeability = 'MERGEABLE'", read86: 1, owed: 1, skipped: 1},
		{name: "a read the daemon's stop cuts short", hold87: "merge_state = '', mergeability = ''", cut87: true, read87: 1, owed: 1, skipped: 1},
		{name: "a failed read remains owed at the next start", hold87: "merge_state = 'unknown', mergeability = 'UNKNOWN'", fail87Once: true, read87: 1, owed: 1, skipped: 1},
		{name: "a rate limit leaves both owed reads failed", hold87: "merge_state = 'unknown', mergeability = 'UNKNOWN'", limit86: true, read86: 1, owed: 2},
		{name: "every record current", hold87: "merge_state = 'clean', mergeability = 'MERGEABLE'", owed: 0, skipped: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			if tc.approved86 {
				seedCapture(t, pool, phase.Reviewing, "needs_review", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: "review-claim",
					Decision: &record.ReviewDecision{State: "approved", Head: "code"}})
			} else {
				seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
			}
			seedSecondIssue(t, pool)
			if _, err := pool.Exec(context.Background(), "update pull_requests set base = 'main'"); err != nil {
				t.Fatalf("record the base: %v", err)
			}
			if tc.limit86 {
				if _, err := pool.Exec(context.Background(), `update pull_requests set merge_state = 'unknown', mergeability = 'UNKNOWN' where number = 86`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := pool.Exec(context.Background(), "update pull_requests set "+tc.hold87+" where number = 87"); err != nil {
				t.Fatalf("record #87's answer: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			var mu sync.Mutex
			reads := map[string]int{}
			api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Record: func(r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				reads[r.URL.Path]++
			}, Handle: func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				first := reads[r.URL.Path] == 1
				mu.Unlock()
				switch r.URL.Path {
				case "/repos/acme/widgets/pulls/86":
					if tc.limit86 && first {
						w.Header().Set("X-Ratelimit-Remaining", "0")
						http.Error(w, `{"message":"API rate limit exceeded for installation ID 1."}`, http.StatusForbidden)
						return
					}
					w.Write([]byte(currentAnswer.json(86, "CAPTURE-1", updated)))
				case "/repos/acme/widgets/pulls/87":
					if tc.fail87Once && first {
						http.NotFound(w, r)
						return
					}
					if tc.cut87 {
						cancel()
						select {
						case <-r.Context().Done():
						case <-time.After(10 * time.Second):
						}
						return
					}
					w.Write([]byte(currentAnswer.json(87, "CAPTURE-2", updated)))
				default:
					http.NotFound(w, r)
				}
			}})
			logs := &syncBuffer{}
			w := readRuntime(pool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
			if tc.unreadable86 {
				armed := &armedFailure{}
				armed.on.Store(true)
				w.engineOver(issueUnreadable{Store: record.NewStore(), key: "CAPTURE-1", armed: armed})
			}

			w.readIssuesAtStart(ctx)

			mu.Lock()
			read86, read87 := reads["/repos/acme/widgets/pulls/86"], reads["/repos/acme/widgets/pulls/87"]
			mu.Unlock()
			if read86 != tc.read86 || read87 != tc.read87 {
				t.Fatalf("the start read #86 %d times and #87 %d times, want %d and %d: GitHub was asked %v", read86, read87, tc.read86, tc.read87, reads)
			}
			summaries := loggedMessages(t, logs.String(), "boot_read_summary")
			failed := float64(0)
			if tc.fail87Once {
				failed = 1
			} else if tc.limit86 {
				failed = 2
			}
			if len(summaries) != 1 || summaries[0]["owed"] != tc.owed || summaries[0]["skipped"] != tc.skipped || summaries[0]["failed"] != failed {
				t.Fatalf("the start read logged %v, want one summary counting %v owed, %v skipped and %v failed", summaries, tc.owed, tc.skipped, failed)
			}
			if tc.fail87Once || tc.limit86 {
				restarted := readRuntime(pool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
				restarted.readIssuesAtStart(ctx)
				mu.Lock()
				total86, total87 := reads["/repos/acme/widgets/pulls/86"], reads["/repos/acme/widgets/pulls/87"]
				mu.Unlock()
				want86, want87 := 0, 2
				if tc.limit86 {
					want86, want87 = 2, 1
				}
				summaries := loggedMessages(t, logs.String(), "boot_read_summary")
				if total86 != want86 || total87 != want87 || len(summaries) != 2 || summaries[1]["failed"] != float64(0) {
					t.Fatalf("after two starts: #86 read %d times, #87 read %d times, summaries %v; want %d, %d and no failed retry",
						total86, total87, summaries, want86, want87)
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
