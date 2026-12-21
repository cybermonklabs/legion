package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The backfill's test rig: a migrated database, a hub holding the notification stream, the CI
// intake where a test needs its answers applied, a fake GitHub that answers the backfill's reads
// with rate-limit headers on every answer, and a fake clock that moves to each wait the backfill
// arms, so hours of pacing pass at once.

// backfillRepo is the repository every rig head is of, and its owner the installation acme.
const backfillRepo = "acme/widgets"

// backfillSHA is a 40-hex head commit named by n.
func backfillSHA(n int) string { return fmt.Sprintf("%040x", n) }

// backfillRequest is one request the fake GitHub received: its method, path and query, its
// User-Agent, the installation whose token it carried ("" for none), when the fake clock read it,
// and for a token's request its number among that installation's answers (1-based).
type backfillRequest struct {
	method, path, query, agent, owner string
	at                                time.Time
	n                                 int
}

func (r backfillRequest) String() string {
	return fmt.Sprintf("%s %s?%s (%s, %s)", r.method, r.path, r.query, r.owner, r.at.Format(time.RFC3339))
}

// fakeInstallation is one installation of the fake: its id, its limit, and for the answers to its
// token, by number, a header left out (omit) or a remaining count at 60 % of the limit with a reset
// that far ahead (low).
type fakeInstallation struct {
	id      int64
	limit   int
	answers int
	omit    map[int]string
	low     map[int]time.Duration
}

// fakeHead is what GitHub holds of one head: its check runs, suites and workflow runs, and its
// status list, newest first, whose page failPage (1-based, 0 for none) answers 502.
type fakeHead struct {
	runs, suites, workflowRuns []map[string]any
	statuses                   []map[string]any
	failPage                   int
}

// backfillGitHub is the fake GitHub of the backfill's tests.
type backfillGitHub struct {
	t     *testing.T
	clock *clocktest.Fake
	url   string

	mu            sync.Mutex
	installations map[string]*fakeInstallation
	heads         map[string]*fakeHead
	requests      []backfillRequest
	// onRequest, where set, runs for each request before the fake answers it, outside its lock.
	onRequest func(backfillRequest)
}

func newBackfillGitHub(t *testing.T, clk *clocktest.Fake) *backfillGitHub {
	g := &backfillGitHub{t: t, clock: clk, installations: map[string]*fakeInstallation{}, heads: map[string]*fakeHead{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

// installation adds owner's installation, its limit limit.
func (g *backfillGitHub) installation(owner string, id int64, limit int) *fakeInstallation {
	g.mu.Lock()
	defer g.mu.Unlock()
	inst := &fakeInstallation{id: id, limit: limit, omit: map[int]string{}, low: map[int]time.Duration{}}
	g.installations[owner] = inst
	return inst
}

// head sets what GitHub holds of sha.
func (g *backfillGitHub) head(sha string, head *fakeHead) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heads[sha] = head
}

// seen is every request the fake received, in order.
func (g *backfillGitHub) seen() []backfillRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]backfillRequest(nil), g.requests...)
}

// tokenPattern names the owner of a fake installation token, ghs_<owner>.
var tokenPattern = regexp.MustCompile(`^Bearer ghs_([a-z]+)$`)

func (g *backfillGitHub) serve(w http.ResponseWriter, r *http.Request) {
	request := backfillRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, agent: r.Header.Get("User-Agent"), at: g.clock.Now()}
	g.mu.Lock()
	var inst *fakeInstallation
	if match := tokenPattern.FindStringSubmatch(r.Header.Get("Authorization")); match != nil {
		request.owner, inst = match[1], g.installations[match[1]]
		if inst != nil {
			inst.answers++
			request.n = inst.answers
		}
	}
	g.requests = append(g.requests, request)
	onRequest := g.onRequest
	g.mu.Unlock()
	if onRequest != nil {
		onRequest(request)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rateHeaders(w.Header(), inst, request)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		owned := g.installations[parts[1]]
		if owned == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"app_slug":"dispatch","account":{"login":%q},"permissions":{"actions":"read","checks":"read","statuses":"read","metadata":"read"}}`, owned.id, parts[1])
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[3] == "access_tokens":
		for owner, owned := range g.installations {
			if strconv.FormatInt(owned.id, 10) == parts[2] {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_%s","expires_at":%q}`, owner, time.Now().Add(time.Hour).Format(time.RFC3339))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case inst == nil:
		githubtest.Unexpected(g.t, w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/rate_limit":
		fmt.Fprintf(w, `{"resources":{"core":{"limit":%d,"used":1,"remaining":%d}}}`, inst.limit, inst.limit-1)
	case r.Method == http.MethodGet && len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits":
		head := g.heads[parts[4]]
		if head == nil {
			head = &fakeHead{}
		}
		switch parts[5] {
		case "check-runs":
			writeBackfillList(w, "check_runs", head.runs)
		case "check-suites":
			writeBackfillList(w, "check_suites", head.suites)
		case "statuses":
			g.writeStatusPage(w, r, head)
		default:
			githubtest.Unexpected(g.t, w, r)
		}
	case r.Method == http.MethodGet && len(parts) == 5 && parts[0] == "repos" && parts[3] == "actions" && parts[4] == "runs":
		head := g.heads[r.URL.Query().Get("head_sha")]
		if head == nil {
			head = &fakeHead{}
		}
		writeBackfillList(w, "workflow_runs", head.workflowRuns)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// rateHeaders writes the rate-limit headers of an answer: the installation's limit, a remaining
// count one below it (60 % of it, with a reset low ahead, for an answer low names), a reset an hour
// ahead, less any header omit names; the App's own for a request no installation token made.
func (g *backfillGitHub) rateHeaders(header http.Header, inst *fakeInstallation, request backfillRequest) {
	limit, remaining, reset := 5000, 4999, request.at.Add(time.Hour)
	if inst != nil {
		limit, remaining = inst.limit, inst.limit-1
		if ahead, low := inst.low[request.n]; low {
			remaining, reset = inst.limit*60/100, request.at.Add(ahead)
		}
	}
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	header.Set("X-RateLimit-Used", strconv.Itoa(limit-remaining))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
	if inst != nil {
		if name := inst.omit[request.n]; name != "" {
			header.Del("X-RateLimit-" + name)
		}
	}
}

func writeBackfillList(w http.ResponseWriter, member string, objects []map[string]any) {
	if objects == nil {
		objects = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(objects), member: objects})
}

// writeStatusPage answers one page of 100 of head's status list, with the next page's link where
// the list goes on.
func (g *backfillGitHub) writeStatusPage(w http.ResponseWriter, r *http.Request, head *fakeHead) {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	if page == head.failPage {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"Server Error"}`)
		return
	}
	first, last := (page-1)*100, min(page*100, len(head.statuses))
	if last < len(head.statuses) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	statuses := []map[string]any{}
	if first < last {
		statuses = head.statuses[first:last]
	}
	_ = json.NewEncoder(w).Encode(statuses)
}

// fakeCheckRun is a check run of suite at sha as GitHub's REST answer carries it.
func fakeCheckRun(id, suite int64, sha, name, status, conclusion string) map[string]any {
	run := map[string]any{
		"id": id, "name": name, "head_sha": sha, "status": status, "conclusion": nil,
		"started_at": "2026-12-19T09:00:00Z", "completed_at": nil,
		"html_url":    fmt.Sprintf("https://github.com/%s/actions/runs/9/job/%d", backfillRepo, id),
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": suite},
		"output":      map[string]any{"title": name, "summary": "", "text": "a long text no reader keeps"},
	}
	if status == "completed" {
		run["conclusion"], run["completed_at"] = conclusion, "2026-12-19T09:10:00Z"
	}
	return run
}

// fakeCheckSuite is a completed GitHub Actions suite of sha holding runs runs.
func fakeCheckSuite(id int64, sha string, runs int) map[string]any {
	return map[string]any{
		"id": id, "head_sha": sha, "head_branch": "feature", "status": "completed", "conclusion": "success",
		"app": map[string]any{"id": 15368, "slug": "github-actions"}, "latest_check_runs_count": runs,
		"created_at": "2026-12-19T09:00:00Z", "updated_at": "2026-12-19T09:10:00Z",
	}
}

// fakeWorkflowRun is a completed workflow run of suite at sha.
func fakeWorkflowRun(id, suite int64, sha string) map[string]any {
	return map[string]any{
		"id": id, "check_suite_id": suite, "head_sha": sha, "path": ".github/workflows/ci.yaml", "event": "pull_request",
		"status": "completed", "conclusion": "success", "run_attempt": 1,
		"run_started_at": "2026-12-19T09:00:00Z", "updated_at": "2026-12-19T09:10:00Z",
	}
}

// fakeStatus is a status of context at state, created minutesAgo before 2026-12-19T10:00Z, by
// creator (login and id), or by no creator where login is "".
func fakeStatus(id int64, context, state string, minutesAgo int, login string, creatorID int64) map[string]any {
	status := map[string]any{
		"id": id, "context": context, "state": state, "description": "", "target_url": "",
		"created_at": time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC).Add(-time.Duration(minutesAgo) * time.Minute).Format(time.RFC3339),
		"updated_at": time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC).Add(-time.Duration(minutesAgo) * time.Minute).Format(time.RFC3339),
		"creator":    nil,
	}
	if login != "" {
		status["creator"] = map[string]any{"login": login, "id": creatorID}
	}
	return status
}

// backfillRig is one test's database, hub, fake GitHub and fake clock.
type backfillRig struct {
	t       *testing.T
	db      *store.Store
	natsURL string
	js      nats.JetStreamContext
	github  *backfillGitHub
	clock   *clocktest.Fake
	env     map[string]string
	// network, where set, is the transport the backfill's GitHub client sends through.
	network http.RoundTripper
}

// newBackfillRig makes the rig, its fake clock at start, moving to each wait as it is armed, on a
// lane activated long ago (activateLongAgo).
func newBackfillRig(t *testing.T, start time.Time) *backfillRig {
	t.Helper()
	r := &backfillRig{t: t, db: storetest.Open(t), clock: clocktest.New(start)}
	r.activateLongAgo()
	r.clock.MoveAtEachArm(t)
	_, r.natsURL = testnats.Start(t)
	conn := testnats.Connect(t, r.natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r.js = js
	stream := bus.StreamConfig()
	stream.Replicas, stream.Storage = 1, nats.MemoryStorage
	if _, err := js.AddStream(&stream); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}
	r.github = newBackfillGitHub(t, r.clock)
	_, pemText := githubtest.Key(t)
	r.env = map[string]string{
		"DATABASE_URL": r.db.Pool.Config().ConnString(), "NATS_URLS": r.natsURL, "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_APP_CLIENT_ID": "Iv1.ci-backfill", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": r.github.url,
	}
	return r
}

// startIntake runs the CI intake until the test ends, and waits for it to make its durable, so
// what the backfill publishes reaches it.
func (r *backfillRig) startIntake() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	connect := func(name string) (*bus.Client, error) { return bus.Connect([]string{r.natsURL}, bus.WithName(name)) }
	stop, err := delivery.StartCIIntake(ctx, connect, r.db.Pool, storetest.RawLeases(r.t, r.db.Pool), nil)
	if err != nil {
		r.t.Fatalf("start the CI intake: %v", err)
	}
	r.t.Cleanup(func() {
		cancel()
		stop()
	})
	testwait.Until(r.t, "the CI intake to make its durable", func() (string, bool) {
		_, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		return fmt.Sprint(err), err == nil
	})
}

// activateLongAgo records an activation of the lane, generation 1, long before every GitHub time a
// test writes, as the intake writes one (cievents.LaneControlHandler) but for its time: a test of
// the backfill's other rules reads its facts as made after the activation.
func (r *backfillRig) activateLongAgo() {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(context.Background(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'rig-long-ago', 'rig', '2000-01-01T00:00:00Z', 0, 0, 'lane-control:1:rig-long-ago', '{}')`); err != nil {
		r.t.Fatalf("record the lane's activation: %v", err)
	}
}

// exec runs a statement on the rig's database.
func (r *backfillRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// openPR records pull request number of the rig's repository open at sha.
func (r *backfillRig) openPR(number int, sha string) {
	r.t.Helper()
	r.openPRIn(backfillRepo, number, sha)
}

// openPRIn records pull request number of repo open at sha.
func (r *backfillRig) openPRIn(repo string, number int, sha string) {
	r.t.Helper()
	r.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, $2, $3, 'open', now())`, repo, number, sha)
}

// mergedPR records pull request number merged at sha at mergedAt.
func (r *backfillRig) mergedPR(number int, sha string, mergedAt time.Time) {
	r.t.Helper()
	r.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at, merged_at) values ($1, $2, $3, 'merged', $4, $4)`,
		backfillRepo, number, sha, mergedAt)
}

// formerHead records sha as a former head of open pull request number.
func (r *backfillRig) formerHead(number int, sha string) {
	r.t.Helper()
	r.exec(`insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`, backfillRepo, number, sha)
}

// storeRun stores check run id of suite at sha in the record, completed with success, and
// unresolved where unresolved is set, with its suite completed (wholeRun).
func (r *backfillRig) storeRun(sha string, id, suite int64, name string, unresolved bool) {
	r.t.Helper()
	for _, statement := range wholeRun(sha, id, suite, name) {
		r.exec(statement)
	}
	if unresolved {
		r.exec(`update ci_check_runs set unresolved = true where check_run_id = $1`, id)
	}
}

// wholeRun are the statements that store check run id of suite at sha, completed with success, and
// its suite completed by its one attempt: a run of an App other than GitHub Actions, so the suite
// owes no workflow run, and a head of such runs alone reads whole. The suite's GitHub creation time,
// on the run and on the suite, is the database's now, long after the rig's activation
// (activateLongAgo), so both count as made after it.
func wholeRun(sha string, id, suite int64, name string) []string {
	return []string{
		fmt.Sprintf(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id,
			check_suite_created_at, status, conclusion, completed_at, html_url, first_stored_at, first_delivery_at, last_delivery_at,
			last_message_at, stream_seq, stream_epoch, delivery)
			values (%d, 1, '%s', '%s', '%s', 9999, 'other-ci', %d, now(), 'completed', 'success', now(), 'https://github.com/x',
			now(), now(), now(), now(), 1, 1, 'seeded-%d')`, id, backfillRepo, sha, name, suite, id),
		fmt.Sprintf(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			latest_check_runs_count, lists_pull_request, created_at, updated_at, completed_attempt, first_stored_at, last_message_at,
			stream_seq, stream_epoch, delivery)
			values (%d, 1, '%s', '%s', 9999, 'other-ci', 'completed', 'success', 1, true, now(), now(), 1, now(), now(), 1, 1,
			'seeded-suite-%d') on conflict (check_suite_id) do nothing`, suite, backfillRepo, sha, suite),
	}
}

// run runs `envoy-dispatch ci-backfill args` on the rig and answers its exit code and its output.
func (r *backfillRig) run(args ...string) (int, string) {
	r.t.Helper()
	var out bytes.Buffer
	code := runCIBackfill(r.t.Context(), args, envGetter(r.env), &out, &out, r.clock, r.network)
	return code, out.String()
}

// lastLinePattern reads the backfill's last line.
var lastLinePattern = regexp.MustCompile(`ci-backfill: started (\S+), last call (\S+), (\d+) heads listed, (\d+) heads read, (\d+) heads whole before read, (\d+) heads covered after the activation, (\d+) open heads still held, (\d+) objects published, (\d+) GitHub calls, (\d+) heads still not whole, (\d+) heads whose only gaps are suites running now, (\d+) heads GitHub holds no CI for, (\d+) status contexts the list did not reach, (\d+) heads whose status list stopped at 10 pages; window ([^;]+)(.*)`)

// backfillLastLine is the backfill's last line, read.
type backfillLastLine struct {
	started, lastCall                                                                                      string
	listed, read, wholeBefore, covered, held, published, calls, notWhole, running, noCI, unreached, capped int
	window, installations                                                                                  string
}

// lastLine reads the last line of out, failing the test where there is none.
func lastLine(t *testing.T, out string) backfillLastLine {
	t.Helper()
	match := lastLinePattern.FindStringSubmatch(out)
	if match == nil {
		t.Fatalf("the output holds no last line:\n%s", out)
	}
	n := func(i int) int {
		v, _ := strconv.Atoi(match[i])
		return v
	}
	return backfillLastLine{
		started: match[1], lastCall: match[2], listed: n(3), read: n(4), wholeBefore: n(5), covered: n(6), held: n(7), published: n(8),
		calls: n(9), notWhole: n(10), running: n(11), noCI: n(12), unreached: n(13), capped: n(14), window: strings.TrimSpace(match[15]),
		installations: match[16],
	}
}

// headRequests are the requests among requests that read sha's CI, by its path or its query.
func headRequests(requests []backfillRequest, sha string) []backfillRequest {
	var named []backfillRequest
	for _, request := range requests {
		if strings.Contains(request.path, sha) || strings.Contains(request.query, sha) {
			named = append(named, request)
		}
	}
	return named
}

// countedRequests are the requests among requests that Dispatch's counter counts: all but
// GET /rate_limit, which GitHub does not count.
func countedRequests(requests []backfillRequest) []backfillRequest {
	var counted []backfillRequest
	for _, request := range requests {
		if request.path != "/rate_limit" {
			counted = append(counted, request)
		}
	}
	return counted
}

// tokenCalls are the requests among requests made with owner's token that its limit counts, in
// order.
func tokenCalls(requests []backfillRequest, owner string) []backfillRequest {
	var calls []backfillRequest
	for _, request := range countedRequests(requests) {
		if request.owner == owner {
			calls = append(calls, request)
		}
	}
	return calls
}
