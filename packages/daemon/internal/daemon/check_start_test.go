package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// checkStartGitHub is a fake GitHub of acme/widgets for a check-start read of sha-1: the base's
// rulesets and classic protection, the head's check runs and its commit statuses, each the JSON
// the case gives, and every request it took. A check-runs page given as "" answers 502.
type checkStartGitHub struct {
	mu        sync.Mutex
	requests  []string
	rulesets  string
	runs      []string
	statuses  string
	serverURL string
}

func (g *checkStartGitHub) took() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

func (g *checkStartGitHub) serve(t *testing.T) string {
	t.Helper()
	g.serverURL = githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.requests = append(g.requests, r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/acme/widgets/rules/branches/main":
				fmt.Fprint(w, g.rulesets)
			case "/repos/acme/widgets/branches/main":
				fmt.Fprint(w, `{"protection":{"enabled":false}}`)
			case "/repos/acme/widgets/commits/sha-1/check-runs":
				page := 0
				if r.URL.Query().Get("page") == "2" {
					page = 1
				}
				if page+1 < len(g.runs) {
					w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=2&per_page=100>; rel="next"`, g.serverURL, r.URL.Path))
				}
				if g.runs[page] == "" {
					w.WriteHeader(http.StatusBadGateway)
					fmt.Fprint(w, `{"message":"bad gateway"}`)
					return
				}
				fmt.Fprint(w, g.runs[page])
			case "/repos/acme/widgets/commits/sha-1/statuses":
				fmt.Fprint(w, g.statuses)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	return g.serverURL
}

// checkStartOutbox is mergeForwardRunner's outbox, LEGION-208 in testing on #86 at sha-1, with the
// workflow applying the read's fact and a read of the pull request that answers it open at sha-1,
// through a client of the fake GitHub, and no read queued.
func checkStartOutbox(t *testing.T, github *checkStartGitHub) (*outbox, *store.Pool) {
	t.Helper()
	runner, _, pool, _ := mergeForwardRunner(t, &holderPublisher{}, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	runner.handlers = []intake.Handler{engine}
	api := github.serve(t) + "/repos/acme/widgets"
	runner.readPullRequest = func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error) {
		github.mu.Lock()
		github.requests = append(github.requests, "/repos/acme/widgets/pulls/86")
		github.mu.Unlock()
		pull := githubPullRequest{State: "open"}
		pull.Head.SHA = "sha-1"
		return githubrest.Client{API: api}, pull, nil
	}
	runner.mergeStateWait = func() time.Duration { return time.Minute }
	runner.reviewAppID = checkStartReviewApp
	return runner, pool
}

// checkStartRunner is checkStartOutbox with a check-start read of sha-1 queued due at due, armed
// on the record for the life of sha-1 it names (record.PullRequest.CheckStart), as armCheckStart
// arms it.
func checkStartRunner(t *testing.T, github *checkStartGitHub, due time.Time) (*outbox, *store.Pool) {
	t.Helper()
	runner, pool := checkStartOutbox(t, github)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		since := due.Add(-workflow.CheckStartDeadline)
		row, err := record.NewOutboxRow("LEGION-208", record.StallRead{What: record.StallReadCheckStart, Number: 86, Head: "sha-1",
			Since: since}, due)
		if err != nil {
			return err
		}
		if err := runner.records.PutCheckStart(ctx, tx, "LEGION-208", record.CheckStart{Head: "sha-1", Since: since}); err != nil {
			return err
		}
		return runner.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the check-start read: %v", err)
	}
	return runner, pool
}

// runAt runs runner's outbox once with its clock at at.
func runAt(t *testing.T, runner *outbox, at time.Time) {
	t.Helper()
	runner.now = func() time.Time { return at }
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("drain at %s: %v", at, err)
	}
}

// missingStalls is the detail of each stall of cause LEGION-208's pull request records.
func stallDetails(t *testing.T, runner *outbox, pool *store.Pool, cause record.StallCause) []string {
	t.Helper()
	var details []string
	for _, notice := range recordedStalls(t, runner, pool) {
		if notice.Cause == cause {
			details = append(details, notice.Detail)
		}
	}
	return details
}

// The read at the deadline tells each check the base requires that no run and no status of the
// head names: one held to an App is not satisfied by a run of another App of its name, and a
// commit status of a required context satisfies it though no check run does. The read is not made
// a moment before its deadline.
func TestACheckStartReadTellsEachRequiredCheckWithNoRunOrStatus(t *testing.T) {
	t.Parallel()
	github := &checkStartGitHub{
		rulesets: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"},{"context":"lint","integration_id":15368},{"context":"docs"}],"strict_required_status_checks_policy":false}}]`,
		runs:     []string{`{"total_count":1,"check_runs":[{"name":"lint","app":{"id":999}}]}`},
		statuses: `[{"context":"docs","state":"pending"}]`,
	}
	due := time.Now().Add(-time.Second).UTC().Truncate(time.Millisecond)
	runner, pool := checkStartRunner(t, github, due)
	runAt(t, runner, due.Add(-time.Millisecond))
	if took := github.took(); len(took) != 0 {
		t.Fatalf("GitHub was read %v a millisecond before the deadline, want nothing", took)
	}
	runAt(t, runner, due)
	if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 2 || missing[0] != "build" || missing[1] != "lint" {
		t.Fatalf("missing checks told = %v, want build and lint (docs has a status)", missing)
	}
}

// stallNoticeRows is how many held stall notices the outbox holds.
func stallNoticeRows(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = $1 and payload ? 'stall'`,
		string(record.OutboxKindRoleMessage)).Scan(&n); err != nil {
		t.Fatalf("count the stall notices: %v", err)
	}
	return n
}

// A required check held to an App stays missing when progress names a run the authoritative read
// already identified as another App's. That unchanged identity owes no second read. An unseen run
// of its name does owe a read, and resolves the missing check once that read confirms its App.
func TestAnAppsMissingCheckIsKeptOnAnotherAppsRunAndResolvedOnItsOwn(t *testing.T) {
	t.Parallel()
	github := &checkStartGitHub{
		rulesets: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint","integration_id":15368}]}}]`,
		runs:     []string{`{"total_count":1,"check_runs":[{"id":77,"name":"lint","app":{"id":999}}]}`},
		statuses: `[{"context":"lint","state":"success"}]`,
	}
	due := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	runner, pool := checkStartRunner(t, github, due)
	runAt(t, runner, due)
	if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 1 || missing[0] != "lint" {
		t.Fatalf("missing checks told = %v, want lint: its run and its status are not of its App", missing)
	}
	progress := func(id int64) {
		t.Helper()
		fact := intake.PullRequestChecksProgress{Repo: "acme/widgets", Number: 86, HeadSHA: "sha-1", Snapshot: fmt.Sprint(id),
			Checks: []intake.ProgressCheck{{Name: "lint", ID: id, Status: "in_progress", ObservedAt: due.Add(time.Duration(id) * time.Second)}}}
		if _, err := intake.ApplyFact(context.Background(), pool, "github", fmt.Sprintf("progress-%d", id), fact, runner.handlers...); err != nil {
			t.Fatalf("apply the progress of run %d: %v", id, err)
		}
	}
	progress(77)
	if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 1 {
		t.Fatalf("missing checks after a progress of a run of lint's name = %v, want lint still owed", missing)
	}
	before := len(github.took())
	runAt(t, runner, time.Now())
	if took := github.took()[before:]; len(took) != 0 {
		t.Fatalf("GitHub was read %v for the already-known wrong-App run, want no read", took)
	}
	if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 1 || missing[0] != "lint" {
		t.Fatalf("missing checks after the known wrong-App progress = %v, want lint still owed", missing)
	}
	if notices := stallNoticeRows(t, pool); notices != 1 {
		t.Fatalf("stall notice rows after the known wrong-App progress = %d, want lint's still queued for its owner", notices)
	}
	github.mu.Lock()
	github.runs = []string{`{"total_count":2,"check_runs":[{"id":77,"name":"lint","app":{"id":999}},{"id":78,"name":"lint","app":{"id":15368}}]}`}
	github.mu.Unlock()
	progress(78)
	before = len(github.took())
	runAt(t, runner, time.Now())
	if took := github.took()[before:]; !slices.Contains(took, "/repos/acme/widgets/commits/sha-1/check-runs") {
		t.Fatalf("GitHub was read %v for the unseen run, want the head's check runs read again", took)
	}
	if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 0 {
		t.Fatalf("missing checks after the recheck read lint's App's run = %v, want none", missing)
	}
}

// A read that cannot read a whole list is unread, never missing: a second page of check runs that
// fails tells no check missing, the row reads again, and only once every attempt failed is the
// owner told the checks could not be read. Rules that require nothing tell nothing.
func TestACheckStartReadThatFailsIsUnreadAndNoRuleIsNoStall(t *testing.T) {
	t.Parallel()
	t.Run("a second page fails", func(t *testing.T) {
		t.Parallel()
		github := &checkStartGitHub{
			rulesets: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"}]}}]`,
			runs:     []string{`{"total_count":101,"check_runs":[{"name":"lint","app":{"id":1}}]}`, ""},
			statuses: `[]`,
		}
		due := time.Now().Add(-time.Second).UTC()
		runner, pool := checkStartRunner(t, github, due)
		runAt(t, runner, due)
		if stalls := recordedStalls(t, runner, pool); len(stalls) != 0 {
			t.Fatalf("stalls after a failed page = %+v, want none: a read that failed is no missing check", stalls)
		}
		for attempt := 2; attempt <= 5; attempt++ {
			runAt(t, runner, due.Add(time.Duration(attempt)*10*time.Minute))
		}
		if unread, missing := stallDetails(t, runner, pool, record.StallChecksUnread), stallDetails(t, runner, pool, record.StallChecksMissing); len(unread) != 1 || len(missing) != 0 {
			t.Fatalf("after every attempt failed, unread %v and missing %v; want the checks told unread and none missing", unread, missing)
		}
	})
	t.Run("no required check", func(t *testing.T) {
		t.Parallel()
		github := &checkStartGitHub{rulesets: `[]`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
		due := time.Now().Add(-time.Second).UTC()
		runner, pool := checkStartRunner(t, github, due)
		runAt(t, runner, due)
		if stalls := recordedStalls(t, runner, pool); len(stalls) != 0 {
			t.Fatalf("stalls when the base requires nothing = %+v, want none", stalls)
		}
		if rows := outboxRows(t, pool); rows != 0 {
			t.Fatalf("outbox rows after the read = %d, want the read finished", rows)
		}
	})
}

// A read of a head the record no longer holds finishes without reading GitHub.
func TestACheckStartReadOfAnOldHeadReadsNothing(t *testing.T) {
	t.Parallel()
	github := &checkStartGitHub{rulesets: `[]`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
	due := time.Now().Add(-time.Second).UTC()
	runner, pool := checkStartRunner(t, github, due)
	if _, err := pool.Exec(context.Background(), `update pull_requests set head_sha = 'sha-2' where issue = 'LEGION-208'`); err != nil {
		t.Fatalf("move the head: %v", err)
	}
	runAt(t, runner, due)
	if took := github.took(); len(took) != 0 {
		t.Fatalf("GitHub was read %v for a head the record no longer holds, want nothing", took)
	}
	var payloads []json.RawMessage
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox rows = %d (%v), want the read finished", rows, payloads)
	}
}

// A read armed for an earlier life of the head - the record armed the head again after the branch
// returned to it, or after a reopen - finishes without reading GitHub: the later life has a read of
// its own.
func TestACheckStartReadOfAnEarlierLifeOfTheHeadReadsNothing(t *testing.T) {
	t.Parallel()
	github := &checkStartGitHub{rulesets: `[]`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
	due := time.Now().Add(-time.Second).UTC()
	runner, pool := checkStartRunner(t, github, due)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutCheckStart(ctx, tx, "LEGION-208", record.CheckStart{Head: "sha-1", Since: due})
	}); err != nil {
		t.Fatalf("arm a later life of the head: %v", err)
	}
	runAt(t, runner, due)
	if took := github.took(); len(took) != 0 {
		t.Fatalf("GitHub was read %v for an earlier life of the head, want nothing", took)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox rows = %d, want the read finished", rows)
	}
}

// The boot arms the check-start read of an open head that a release before this one recorded with
// no read armed, due the deadline after the boot; the boot after it arms nothing more.
func TestTheBootArmsTheCheckStartReadOfAnOpenHeadWithNone(t *testing.T) {
	t.Parallel()
	runner, _, pool, _ := mergeForwardRunner(t, &holderPublisher{}, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	w := &workflowRuntime{pool: pool, records: runner.records, engine: engine, dispatchProject: "LEGION", log: quietLogger()}
	reads := func() []record.StallRead {
		t.Helper()
		rows, err := pool.Query(context.Background(), `select payload from outbox where kind = $1 and issue = 'LEGION-208'`, string(record.OutboxKindStallRead))
		if err != nil {
			t.Fatalf("read the stall reads: %v", err)
		}
		defer rows.Close()
		var got []record.StallRead
		for rows.Next() {
			var payload []byte
			var read record.StallRead
			if err := rows.Scan(&payload); err != nil {
				t.Fatalf("scan a stall read: %v", err)
			}
			if err := json.Unmarshal(payload, &read); err != nil {
				t.Fatalf("decode a stall read: %v", err)
			}
			got = append(got, read)
		}
		return got
	}
	before := time.Now().UTC()
	if err := w.armCheckStarts(context.Background()); err != nil {
		t.Fatalf("the boot's arming: %v", err)
	}
	first := reads()
	if len(first) != 1 || first[0].What != record.StallReadCheckStart || first[0].Head != "sha-1" || first[0].Since.Before(before) {
		t.Fatalf("stall reads after the boot = %+v, want one check-start read of sha-1 seen at the boot", first)
	}
	if err := w.armCheckStarts(context.Background()); err != nil {
		t.Fatalf("the second boot's arming: %v", err)
	}
	if again := reads(); len(again) != 1 || !again[0].Since.Equal(first[0].Since) {
		t.Fatalf("stall reads after a second boot = %+v, want the first alone", again)
	}
}

// checkStartReviewApp is the review App the check-start outbox is configured with
// (outbox.reviewAppID), whose tester and architect runs alone are verdicts.
const checkStartReviewApp = 271000

// failedThenRunning is a fake GitHub of sha-1 whose base requires nothing and whose head holds a
// failed run beside one that never finishes, a tester verdict run of the review App that failed, an
// architect run of another App that failed, a commit status that errored, an older pass of that
// context, and a pending one.
func failedThenRunning() *checkStartGitHub {
	return &checkStartGitHub{
		rulesets: `[]`,
		runs: []string{`{"total_count":5,"check_runs":[` +
			`{"id":72,"name":"unit","status":"completed","conclusion":"success","started_at":"2026-11-30T01:00:00Z","completed_at":"2026-11-30T01:01:00Z","app":{"id":15368}},` +
			`{"id":73,"name":"unit","status":"completed","conclusion":"failure","started_at":"2026-11-30T01:02:00Z","completed_at":"2026-11-30T01:03:00Z","html_url":"https://github.com/acme/widgets/runs/73","app":{"id":15368}},` +
			`{"id":74,"name":"lint","status":"in_progress","started_at":"2026-11-30T01:02:00Z","app":{"id":15368}},` +
			`{"id":75,"name":"architect","status":"completed","conclusion":"failure","completed_at":"2026-11-30T01:03:00Z","app":{"id":98765}},` +
			`{"id":76,"name":"tester","status":"completed","conclusion":"failure","completed_at":"2026-11-30T01:03:00Z","app":{"id":271000}}]}`},
		statuses: `[{"context":"ci/pending","state":"pending","created_at":"2026-11-30T01:05:00Z"},` +
			`{"context":"ci/legacy","state":"error","created_at":"2026-11-30T01:04:00Z"},` +
			`{"context":"ci/legacy","state":"success","created_at":"2026-11-30T01:00:00Z"}]`,
	}
}

// The check-start read tells each failure it finds on the head that no progress told, as a progress
// would - the newest run of each name, the newest finished status of each context - so a failure
// beside a check that never finishes is told although its progress never reached the daemon. A
// verdict run is counted from the review App alone, as the listener counts it: the review App's
// failed tester run is told, another App's architect run nothing of.
func TestACheckStartReadTellsTheFailuresItFinds(t *testing.T) {
	t.Parallel()
	due := time.Now().Add(-time.Second).UTC().Truncate(time.Millisecond)
	runner, pool := checkStartRunner(t, failedThenRunning(), due)
	runAt(t, runner, due)
	if failed := stallDetails(t, runner, pool, record.StallChecksFailed); len(failed) != 2 || !slices.Contains(failed, "unit") || !slices.Contains(failed, "tester") {
		t.Fatalf("failed checks told = %v, want unit and the review App's tester", failed)
	}
	if errored := stallDetails(t, runner, pool, record.StallStatusFailed); len(errored) != 1 || errored[0] != "ci/legacy" {
		t.Fatalf("failed statuses told = %v, want ci/legacy alone", errored)
	}
}

// The rollout of this release: an open head an earlier release recorded, whose progress that
// release read no fact of, gets its check-start read at the first boot of this one, and that read
// tells the failure beside the check that never finishes.
func TestAFailureAnEarlierReleaseDroppedIsToldAfterTheBoot(t *testing.T) {
	t.Parallel()
	runner, pool := checkStartOutbox(t, failedThenRunning())
	engine := runner.handlers[0].(*workflow.Engine)
	w := &workflowRuntime{pool: pool, records: runner.records, engine: engine, dispatchProject: "LEGION", log: quietLogger()}
	if err := w.armCheckStarts(context.Background()); err != nil {
		t.Fatalf("the boot's arming: %v", err)
	}
	runAt(t, runner, time.Now().Add(workflow.CheckStartDeadline+time.Second))
	if failed := stallDetails(t, runner, pool, record.StallChecksFailed); len(failed) != 2 || !slices.Contains(failed, "unit") || !slices.Contains(failed, "tester") {
		t.Fatalf("failed checks told after the boot's read = %v, want unit and the review App's tester", failed)
	}
}

// A run fails by the listener's own rule (packages/envoy/internal/cistore's classify), as the
// shared fixture's settlement groups each run: the check-start read and the listener's progress
// name the same failures.
func TestARunFailsByTheListenersRule(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "listener-rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		CheckRuns []struct {
			ID         int64  `json:"id"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"checkRuns"`
		Settlement struct {
			CheckRuns []struct {
				Name json.RawMessage `json:"name"`
				ID   int64           `json:"id"`
			} `json:"check_runs"`
			Failed []json.RawMessage `json:"failed"`
		} `json:"settlement"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	failed := map[string]bool{}
	for _, name := range fixture.Settlement.Failed {
		failed[string(name)] = true
	}
	judged := 0
	for _, kept := range fixture.Settlement.CheckRuns {
		for _, run := range fixture.CheckRuns {
			if run.ID != kept.ID {
				continue
			}
			judged++
			if got, want := runFailed(run.Status, run.Conclusion), failed[string(kept.Name)]; got != want {
				t.Errorf("run %d (%s, %s) failed = %v, want %v as the listener's settlement groups it", run.ID, run.Status, run.Conclusion, got, want)
			}
		}
	}
	if judged != len(fixture.Settlement.CheckRuns) || judged == 0 {
		t.Fatalf("judged %d of the settlement's %d runs, want every one", judged, len(fixture.Settlement.CheckRuns))
	}
	for _, status := range []string{"queued", "in_progress", "waiting", "requested", "pending"} {
		if runFailed(status, "") {
			t.Errorf("a run %s failed, want it not failed until it completes", status)
		}
	}
}
