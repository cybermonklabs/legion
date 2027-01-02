package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const backfillRepo = "acme/widgets"

func backfillSHA(n int) string { return fmt.Sprintf("%040x", n) }

type backfillRequest struct {
	method, path, query, agent, owner string
	at                                time.Time
	n                                 int
}

func (r backfillRequest) String() string {
	return fmt.Sprintf("%s %s?%s (%s, %s)", r.method, r.path, r.query, r.owner, r.at.Format(time.RFC3339))
}

type fakeInstallation struct {
	id          int64
	limit       int
	answers     int
	omit        map[int]string
	low         map[int]time.Duration
	usedPercent int
	usedUntil   time.Time

	tokensExpireAtOnce bool
	minted, expired    int
}

type fakeHead struct {
	runs, suites, workflowRuns []map[string]any
	earlierAttempts            []map[string]any
	newestRuns                 map[int64][]map[string]any
	attemptStatus, suiteStatus int
	statuses                   []map[string]any
	failPage                   int
	refusal                    string
	shortReads                 int
	nullPage, movedPage        bool
}

type backfillGitHub struct {
	t     *testing.T
	clock *clocktest.Fake
	url   string

	mu            sync.Mutex
	installations map[string]*fakeInstallation
	heads         map[string]*fakeHead
	requests      []backfillRequest
	onRequest     func(backfillRequest)
}

func newBackfillGitHub(t *testing.T, clk *clocktest.Fake) *backfillGitHub {
	g := &backfillGitHub{t: t, clock: clk, installations: map[string]*fakeInstallation{}, heads: map[string]*fakeHead{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *backfillGitHub) installation(owner string, id int64, limit int) *fakeInstallation {
	g.mu.Lock()
	defer g.mu.Unlock()
	inst := &fakeInstallation{id: id, limit: limit, omit: map[int]string{}, low: map[int]time.Duration{}}
	g.installations[owner] = inst
	return inst
}

func (g *backfillGitHub) head(sha string, head *fakeHead) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heads[sha] = head
}

func (g *backfillGitHub) seen() []backfillRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]backfillRequest(nil), g.requests...)
}

// expireTokens has GitHub refuse each token that it has minted for owner so far.
func (g *backfillGitHub) expireTokens(owner string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.installations[owner].expired = g.installations[owner].minted
}

var tokenPattern = regexp.MustCompile(`^Bearer ghs_([a-z]+)([0-9]+)$`)

func (g *backfillGitHub) serve(w http.ResponseWriter, r *http.Request) {
	request := backfillRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, agent: r.Header.Get("User-Agent"), at: g.clock.Now()}
	if r.URL.Path == "/graphql" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			g.t.Errorf("read the GraphQL request: %v", err)
		}
		request.query = string(body)
	}
	g.mu.Lock()
	var inst *fakeInstallation
	var refused bool
	if match := tokenPattern.FindStringSubmatch(r.Header.Get("Authorization")); match != nil {
		request.owner, inst = match[1], g.installations[match[1]]
		if inst != nil {
			inst.answers++
			request.n = inst.answers
			token, _ := strconv.Atoi(match[2])
			refused = token <= inst.expired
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
	case refused:
		w.WriteHeader(http.StatusUnauthorized)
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
				owned.minted++
				life := time.Hour
				if owned.tokensExpireAtOnce {
					life = 0
				}
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_%s%d","expires_at":%q}`, owner, owned.minted, time.Now().Add(life).Format(time.RFC3339))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case inst == nil:
		githubtest.Unexpected(g.t, w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		if askedCommit.MatchString(request.query) {
			g.writeSuiteStates(w, request.query)
			return
		}
		g.writeRollups(w, request.query)
	case r.Method == http.MethodGet && r.URL.Path == "/rate_limit":
		fmt.Fprintf(w, `{"resources":{"core":{"limit":%[1]d,"used":1,"remaining":%[2]d,"reset":%[3]d},"graphql":{"limit":%[1]d,"used":1,"remaining":%[2]d,"reset":%[3]d}}}`,
			inst.limit, inst.limit-1, request.at.Add(time.Hour).Unix())
	case r.Method == http.MethodGet && len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits":
		head := g.heads[parts[4]]
		if head == nil {
			head = &fakeHead{}
		}
		if head.refusal != "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": head.refusal, "documentation_url": "https://docs.github.com/rest", "status": "422"})
			return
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
	case r.Method == http.MethodGet && len(parts) == 8 && parts[0] == "repos" && parts[3] == "actions" && parts[4] == "runs" && parts[6] == "attempts":
		for _, head := range g.heads {
			for _, run := range head.earlierAttempts {
				if fmt.Sprint(run["id"]) == parts[5] && fmt.Sprint(run["run_attempt"]) == parts[7] {
					if head.attemptStatus != 0 {
						w.WriteHeader(head.attemptStatus)
						return
					}
					_ = json.NewEncoder(w).Encode(run)
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet && len(parts) == 6 && parts[0] == "repos" && parts[3] == "check-suites" && parts[5] == "check-runs":
		suite, _ := strconv.ParseInt(parts[4], 10, 64)
		for _, head := range g.heads {
			if runs, held := head.newestRuns[suite]; held {
				if head.suiteStatus != 0 {
					w.WriteHeader(head.suiteStatus)
					return
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				first, last := (max(page, 1)-1)*100, min(max(page, 1)*100, len(runs))
				if last < len(runs) {
					githubtest.LinkNextPage(w, r, max(page, 1)+1)
				}
				writeBackfillList(w, "check_runs", runs[first:last])
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

var askedCommit = regexp.MustCompile(`(h\d+):object\(oid:\$(\w+)\)\{\.\.\. on Commit\{checkSuites\(`)

func (g *backfillGitHub) writeSuiteStates(w http.ResponseWriter, body string) {
	var request struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		g.t.Errorf("decode a GraphQL query: %v", err)
	}
	asked := askedCommit.FindAllStringSubmatch(request.Query, -1)
	commits := map[string]any{}
	for _, commit := range asked {
		nodes := []any{}
		if head := g.heads[request.Variables[commit[2]]]; head != nil {
			for _, suite := range head.suites {
				nodes = append(nodes, map[string]any{"databaseId": suite["id"], "status": strings.ToUpper(suite["status"].(string)),
					"conclusion": strings.ToUpper(suite["conclusion"].(string)), "updatedAt": suite["updated_at"],
					"app": map[string]any{"databaseId": suite["app"].(map[string]any)["id"]}})
			}
		}
		commits[commit[1]] = map[string]any{"checkSuites": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"r0": commits, "rateLimit": map[string]any{"cost": 1}}})
}

func (g *backfillGitHub) rateHeaders(header http.Header, inst *fakeInstallation, request backfillRequest) {
	limit, remaining, reset := 5000, 4999, request.at.Add(time.Hour)
	if inst != nil {
		limit, remaining = inst.limit, inst.limit-1
		if request.at.Before(inst.usedUntil) {
			remaining, reset = inst.limit*(100-inst.usedPercent)/100, inst.usedUntil
		}
		if ahead, low := inst.low[request.n]; low {
			remaining, reset = inst.limit*50/100, request.at.Add(ahead)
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

func (g *backfillGitHub) writeRollups(w http.ResponseWriter, body string) {
	var asked struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &asked); err != nil {
		g.t.Errorf("decode the GraphQL request: %v", err)
	}
	first, _ := asked.Variables["first"].(float64)
	data := map[string]any{}
	for i := 0; ; i++ {
		index := strconv.Itoa(i)
		sha, named := asked.Variables["s"+index].(string)
		if !named {
			break
		}
		after, _ := asked.Variables["a"+index].(string)
		head := g.heads[sha]
		if head == nil {
			head = &fakeHead{}
		}
		data["h"+index] = map[string]any{"object": head.commit(sha, int(first), after)}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (h *fakeHead) commit(sha string, first int, after string) any {
	if h.refusal != "" {
		return nil
	}
	suites := []map[string]any{}
	for _, suite := range h.suites {
		suites = append(suites, map[string]any{"databaseId": suite["id"], "status": strings.ToUpper(suite["status"].(string))})
	}
	return map[string]any{"oid": sha, "statusCheckRollup": h.rollup(first, after), "checkSuites": map[string]any{"nodes": suites}}
}

func (h *fakeHead) rollup(first int, after string) any {
	if len(h.runs)+len(h.statuses) == 0 || after != "" && h.nullPage {
		return nil
	}
	upper := func(value any) any {
		if text, ok := value.(string); ok {
			return strings.ToUpper(text)
		}
		return nil
	}
	nodes := []map[string]any{}
	for _, run := range h.runs {
		nodes = append(nodes, map[string]any{
			"__typename": "CheckRun", "id": fmt.Sprintf("CR_%v", run["id"]), "databaseId": run["id"], "name": run["name"],
			"status": upper(run["status"]), "conclusion": upper(run["conclusion"]),
			"checkSuite": map[string]any{"databaseId": run["check_suite"].(map[string]any)["id"], "status": upper(run["status"])},
		})
	}
	for _, status := range h.statuses {
		nodes = append(nodes, map[string]any{
			"__typename": "StatusContext", "id": fmt.Sprintf("SC_%v", status["id"]), "context": status["context"],
			"state": upper(status["state"]), "createdAt": status["created_at"],
		})
	}
	total := len(nodes)
	if after == "" && h.shortReads > 0 {
		h.shortReads--
		nodes = nodes[:total-1]
	}
	begin, _ := strconv.Atoi(after)
	end := min(begin+first, len(nodes))
	page := nodes[begin:end]
	if after != "" && h.movedPage {
		page = nodes[begin-1 : end-1]
	}
	return map[string]any{"contexts": map[string]any{
		"totalCount": total, "pageInfo": map[string]any{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)}, "nodes": page,
	}}
}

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

func fakeCheckSuite(id int64, sha string, runs int) map[string]any {
	return map[string]any{
		"id": id, "head_sha": sha, "head_branch": "feature", "status": "completed", "conclusion": "success",
		"app": map[string]any{"id": 15368, "slug": "github-actions"}, "latest_check_runs_count": runs,
		"created_at": "2026-12-19T09:00:00Z", "updated_at": "2026-12-19T09:10:00Z",
	}
}

func fakeWorkflowRun(id, suite int64, sha string) map[string]any {
	return map[string]any{
		"id": id, "check_suite_id": suite, "head_sha": sha, "path": ".github/workflows/ci.yaml", "event": "pull_request",
		"status": "completed", "conclusion": "success", "run_attempt": 1,
		"run_started_at": "2026-12-19T09:00:00Z", "updated_at": "2026-12-19T09:10:00Z",
	}
}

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

type backfillRig struct {
	t       *testing.T
	db      *store.Store
	natsURL string
	js      nats.JetStreamContext
	github  *backfillGitHub
	clock   *clocktest.Fake
	env     map[string]string
	network http.RoundTripper
	natsLog *slog.Logger
}

func startBackfillHub(t *testing.T) (js nats.JetStreamContext, url string, epoch int64) {
	t.Helper()
	_, url = testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := envoybustest.StreamConfig()
	stream.Replicas, stream.Storage = 1, nats.MemoryStorage
	info, err := js.AddStream(&stream)
	if err != nil {
		t.Fatalf("make %s: %v", testnatsstream.NotificationsStream, err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI streams and consumers: %v", err)
	}
	return js, url, envoybustest.StreamEpoch(info.Created)
}

func newBackfillRig(t *testing.T, start time.Time) *backfillRig {
	t.Helper()
	r := &backfillRig{t: t, db: storetest.Open(t), clock: clocktest.New(start), network: http.DefaultTransport.(*http.Transport).Clone(), natsLog: envoybustest.Logger(t)}
	r.activateLongAgo()
	r.clock.MoveAtEachArm(t)
	js, url, epoch := startBackfillHub(t)
	r.js, r.natsURL = js, url
	r.exec(`update ci_lane_controls set stream_epoch = $1 where generation = 1`, epoch)
	r.exec(`insert into ci_event_positions
		(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, 0, now(), now())`, cievidence.NotificationsDurable, epoch)
	r.github = newBackfillGitHub(t, r.clock)
	_, pemText := githubtest.Key(t)
	r.env = map[string]string{
		"DATABASE_URL": r.db.Pool.Config().ConnString(), "NATS_URLS": r.natsURL, "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_APP_CLIENT_ID": "Iv1.ci-backfill", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": r.github.url,
	}
	return r
}

func (r *backfillRig) startIntake() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	connect := func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{r.natsURL}, envoybustest.WithName(name), envoybustest.WithLogger(r.natsLog))
	}
	stop, err := delivery.StartDedicatedCIIntake(ctx, connect, r.db.Pool, storetest.RawLeases(r.t, r.db.Pool), nil, delivery.CIWindow{})
	if err != nil {
		cancel()
		r.t.Fatalf("start the CI intake: %v", err)
	}
	r.t.Cleanup(func() {
		cancel()
		stop()
	})
	testwait.Until(r.t, "the copy, receipt and repair intake checkpoints", func() (string, bool) {
		var count int
		err := r.db.Pool.QueryRow(ctx, `select count(*) from ci_event_positions where worker = 0 and durable = any($1)`,
			[]string{envoybustest.DispatchCICopiesPosition, cievidence.ReceiptsDurable, cievidence.NotificationsDurable}).Scan(&count)
		return fmt.Sprintf("positions=%d, error=%v", count, err), err == nil && count == 3
	})
}

func (r *backfillRig) activateLongAgo() {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(context.Background(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'rig-long-ago', 'rig', '2000-01-01T00:00:00Z', 0, 0, 'lane-control:1:rig-long-ago', '{}')`); err != nil {
		r.t.Fatalf("record the lane's activation: %v", err)
	}
}

func (r *backfillRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *backfillRig) cover(sha string) {
	r.t.Helper()
	r.exec(coverHead, backfillRepo, sha)
}

const coverHead = `insert into ci_lane_covers (generation, repo, head_sha, covered_at, covered_delivery)
	select max(generation), lower($1), $2, now(), 'backfill:lane_start_cover:rig' from ci_lane_controls where op = 'activate'`

func (r *backfillRig) openPR(number int, sha string) {
	r.t.Helper()
	r.openPRIn(backfillRepo, number, sha)
}

func (r *backfillRig) openPRIn(repo string, number int, sha string) {
	r.t.Helper()
	r.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, $2, $3, 'open', now())`, repo, number, sha)
}

func (r *backfillRig) mergedPR(number int, sha string, mergedAt time.Time) {
	r.t.Helper()
	r.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at, merged_at) values ($1, $2, $3, 'merged', $4, $4)`,
		backfillRepo, number, sha, mergedAt)
}

func (r *backfillRig) formerHead(number int, sha string) {
	r.t.Helper()
	r.exec(`insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`, backfillRepo, number, sha)
}

func (r *backfillRig) storeRun(sha string, id, suite int64, name string, unresolved bool) {
	r.t.Helper()
	for _, statement := range wholeRun(sha, id, suite, name) {
		r.exec(statement)
	}
	if unresolved {
		r.exec(`update ci_check_runs set unresolved = true where check_run_id = $1`, id)
	}
}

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

// run runs the command for an installation that has no event store.
func (r *backfillRig) run(args ...string) (int, string) {
	r.t.Helper()
	if !slices.ContainsFunc(args, func(arg string) bool { return arg == "--needed" || arg == "--head" || arg == "--compare" }) {
		args = append(slices.Clone(args), "--no-event-store")
	}
	var out bytes.Buffer
	code := runCIBackfill(r.t.Context(), args, envGetter(r.env), &out, &out, r.clock, r.network, r.natsLog)
	return code, out.String()
}

var lastLinePattern = regexp.MustCompile(`ci-backfill: started (\S+), last call (\S+), (\d+) heads listed, (\d+) heads read, (\d+) heads whole before read, (\d+) heads covered after the activation, (\d+) open heads still held, (\d+) objects published, (\d+) GitHub calls, (\d+) heads still not whole, (\d+) heads whose only gaps are suites running now, (\d+) heads GitHub holds no CI for, (\d+) status contexts the list did not reach, (\d+) heads whose status list stopped at 10 pages; window ([^;]+)(.*)`)

type backfillLastLine struct {
	started, lastCall                                                                                      string
	listed, read, wholeBefore, covered, held, published, calls, notWhole, running, noCI, unreached, capped int
	window, installations                                                                                  string
}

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

func headRequests(requests []backfillRequest, sha string) []backfillRequest {
	var named []backfillRequest
	for _, request := range requests {
		if strings.Contains(request.path, sha) || strings.Contains(request.query, sha) {
			named = append(named, request)
		}
	}
	return named
}

func tokenCalls(requests []backfillRequest, owner string) []backfillRequest {
	var calls []backfillRequest
	for _, request := range requests {
		if request.owner == owner {
			calls = append(calls, request)
		}
	}
	return calls
}

type fakeApp struct {
	id   int64
	slug string
}

var (
	actionsApp = fakeApp{id: 15368, slug: "github-actions"}
	otherCIApp = fakeApp{id: 9999, slug: "other-ci"}
)

func githubTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func (r *backfillRig) forgetActivation() {
	r.t.Helper()
	r.exec(`delete from ci_lane_controls where id = 'rig-long-ago'`)
}

func (r *backfillRig) laneControl(op string, generation int64, id string) time.Time {
	r.t.Helper()
	c := contracts.CILaneControl{Op: op, Generation: generation, ID: id}
	if op == contracts.LaneActivate {
		c.Evidence = &contracts.LaneEvidence{ObservedAt: time.Now().UTC(), Receivers: []contracts.LaneReceiver{{
			Name: "listener", Platform: "k8s", Endpoints: []string{"pod-1"}, Replicas: []contracts.LaneReplica{{ID: "pod-1", Copies: true}},
		}}}
	}
	envelope, err := contracts.GithubLaneControlEnvelope(c)
	if err != nil {
		r.t.Fatalf("the lane control %+v: %v", c, err)
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		r.t.Fatal(err)
	}
	msg := &nats.Msg{Subject: envelope.Topic, Data: data, Header: nats.Header{nats.MsgIdHdr: []string{c.MessageID()}}}
	ack, err := r.js.PublishMsg(msg)
	if err != nil || ack.Stream != testnatsstream.NotificationsStream {
		r.t.Fatalf("publish the lane's %s, generation %d on %s: ack=%+v, err=%v", op, generation, testnatsstream.NotificationsStream, ack, err)
	}
	r.awaitCIAck(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, ack.Sequence)
	return testwait.Until(r.t, fmt.Sprintf("the intake to apply the lane's %s, generation %d", op, generation), func() (time.Time, bool) {
		r.failParked(c.MessageID())
		var recorded time.Time
		err := r.db.Pool.QueryRow(context.Background(), `select recorded_at from ci_lane_controls where generation = $1 and id = $2`,
			generation, id).Scan(&recorded)
		return recorded, err == nil
	})
}

func (r *backfillRig) activate(generation int64, id string) time.Time {
	r.t.Helper()
	return r.laneControl(contracts.LaneActivate, generation, id)
}

func (r *backfillRig) suspend(generation int64, id string) time.Time {
	r.t.Helper()
	return r.laneControl(contracts.LaneSuspend, generation, id)
}

func (r *backfillRig) moveLaneControl(generation int64, back time.Duration) time.Time {
	r.t.Helper()
	var moved time.Time
	if err := r.db.Pool.QueryRow(context.Background(), `update ci_lane_controls set recorded_at = recorded_at - make_interval(secs => $2)
		where generation = $1 returning recorded_at`, generation, back.Seconds()).Scan(&moved); err != nil {
		r.t.Fatalf("move control %d's recorded_at back %s: %v", generation, back, err)
	}
	return moved
}

func (r *backfillRig) failParked(delivery string) {
	r.t.Helper()
	var parked string
	if err := r.db.Pool.QueryRow(context.Background(), `select coalesce(string_agg(reason || ': ' || error, '; '), '')
		from ci_event_parked where delivery = $1`, delivery).Scan(&parked); err != nil {
		r.t.Fatalf("read the parked messages: %v", err)
	}
	if parked != "" {
		r.t.Fatalf("the intake parked %s: %s", delivery, parked)
	}
}

func (r *backfillRig) deliverStatus(sha, name, state string, id int64, created time.Time, login string, senderID int64) {
	r.t.Helper()
	delivery, seq, err := r.publishStatus(sha, name, state, id, created, login, senderID)
	if err != nil {
		r.t.Fatalf("publish the status %d on %s: %v", id, cievidence.CopiesStream, err)
	}
	r.awaitCIAck(cievidence.CopiesStream, envoybustest.DispatchCIDurable, seq)
	testwait.Until(r.t, "the intake to apply "+delivery, func() (bool, bool) {
		r.failParked(delivery)
		var applied bool
		err := r.db.Pool.QueryRow(context.Background(), `select exists (select 1 from applied_deliveries where delivery_id = $1)`, delivery).Scan(&applied)
		return applied, err == nil && applied
	})
}

func (r *backfillRig) publishStatus(sha, name, state string, id int64, created time.Time, login string, senderID int64) (delivery string, seq uint64, err error) {
	raw, err := json.Marshal(map[string]any{
		"id": id, "sha": sha, "name": backfillRepo, "context": name, "state": state, "description": "", "target_url": "",
		"created_at": githubTime(created), "updated_at": githubTime(created), "branches": []any{},
		"repository": map[string]any{"id": 1, "name": "widgets", "full_name": backfillRepo, "owner": map[string]any{"login": "acme"}},
		"sender":     map[string]any{"login": login, "id": senderID},
	})
	if err != nil {
		return "", 0, err
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", 0, err
	}
	delivery = fmt.Sprintf("step-status-%d", id)
	item, copied := contracts.GithubCICopy(contracts.GithubEnvelopeInput{Event: "status", Delivery: delivery, Body: body, EventID: delivery, TraceID: delivery}, raw)
	if !copied {
		return "", 0, fmt.Errorf("the status %d has no copy on the CI lane", id)
	}
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	data, err := json.Marshal(item)
	if err != nil {
		return "", 0, err
	}
	ack, err := r.js.PublishMsg(&nats.Msg{Subject: item.Topic, Data: data, Header: nats.Header{nats.MsgIdHdr: []string{item.DedupeKey}}})
	if err != nil {
		return "", 0, err
	}
	if ack.Stream != cievidence.CopiesStream {
		return "", 0, fmt.Errorf("the stream %s took it", ack.Stream)
	}
	return delivery, ack.Sequence, nil
}

func (r *backfillRig) awaitCIAck(stream, durable string, seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("%s/%s to acknowledge %d", stream, durable, seq), func() (string, bool) {
		info, err := r.js.ConsumerInfo(stream, durable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor=%d", info.AckFloor.Stream), info.AckFloor.Stream >= seq
	})
}

func (r *backfillRig) recordLaneGap(now time.Time) time.Time {
	r.t.Helper()
	var to time.Time
	if err := r.db.Pool.QueryRow(context.Background(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		select stream_epoch, last_applied_seq + 1, last_applied_seq + 5, $1, $2 from ci_event_positions where durable = $3 and worker = 0
		returning gap_to`, now.Add(-time.Minute), now, envoybustest.DispatchCICopiesPosition).Scan(&to); err != nil {
		r.t.Fatalf("record a lane gap after the intake's position: %v", err)
	}
	return to
}

func (r *backfillRig) storeSuiteAt(sha string, suite int64, runs int, created time.Time) {
	r.t.Helper()
	r.exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, created_at, first_stored_at, last_message_at,
			stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, $5, 'completed', 'success', $6, true, $7, 1, $8, now(), now(), 1, 1, $9)`,
		suite, backfillRepo, sha, otherCIApp.id, otherCIApp.slug, runs, created.Add(time.Minute), created, fmt.Sprintf("seeded-suite-%d", suite))
}

func (r *backfillRig) storeCheckRunAt(sha string, id, suite int64, name string, suiteCreated, started time.Time) {
	r.t.Helper()
	r.exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
			conclusion, started_at, completed_at, html_url, output_title, check_suite_created_at, first_stored_at, first_delivery_at,
			last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, $5, $6, $7, 'completed', 'success', $8, $9, $10, $4, $11, now(), now(), now(), now(), 1, 1, $12)`,
		id, backfillRepo, sha, name, otherCIApp.id, otherCIApp.slug, suite, started, started.Add(time.Minute), fakeRunURL(id), suiteCreated,
		fmt.Sprintf("seeded-%d", id))
}

func (r *backfillRig) storeRunAt(sha string, id, suite int64, name string, created time.Time) {
	r.t.Helper()
	r.storeSuiteAt(sha, suite, 1, created)
	r.storeCheckRunAt(sha, id, suite, name, created, created.Add(time.Second))
}

func (r *backfillRig) storeStatusAt(sha, name, state string, id int64, created time.Time) {
	r.t.Helper()
	r.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_delivery_at, last_message_at, newer_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, $5, $6, $7, $7, $7, $7, 1, 1, $8)`,
		backfillRepo, sha, name, id, state, created, time.Now().UTC(), "seeded-"+name)
}

func fakeRunURL(id int64) string {
	return fmt.Sprintf("https://github.com/%s/runs/%d", backfillRepo, id)
}

func fakeRunAt(id, suite int64, sha, name string, app fakeApp, suiteCreated, started time.Time) map[string]any {
	return map[string]any{
		"id": id, "name": name, "head_sha": sha, "status": "completed", "conclusion": "success",
		"started_at": githubTime(started), "completed_at": githubTime(started.Add(time.Minute)), "html_url": fakeRunURL(id),
		"app":         map[string]any{"id": app.id, "slug": app.slug},
		"check_suite": map[string]any{"id": suite, "created_at": githubTime(suiteCreated)},
		"output":      map[string]any{"title": name, "summary": ""},
	}
}

func fakeSuiteAt(id int64, sha string, runs int, app fakeApp, created time.Time) map[string]any {
	return map[string]any{
		"id": id, "head_sha": sha, "head_branch": "feature", "status": "completed", "conclusion": "success",
		"app": map[string]any{"id": app.id, "slug": app.slug}, "latest_check_runs_count": runs,
		"created_at": githubTime(created), "updated_at": githubTime(created.Add(time.Minute)),
	}
}

func fakeWorkflowRunAt(id, suite int64, sha string, started time.Time) map[string]any {
	return map[string]any{
		"id": id, "check_suite_id": suite, "head_sha": sha, "path": ".github/workflows/ci.yaml", "event": "pull_request",
		"status": "completed", "conclusion": "success", "run_attempt": 1,
		"run_started_at": githubTime(started), "updated_at": githubTime(started.Add(2 * time.Minute)),
	}
}

func fakeStatusAt(id int64, context, state string, created time.Time, login string, creatorID int64) map[string]any {
	status := map[string]any{
		"id": id, "context": context, "state": state, "description": "", "target_url": "",
		"created_at": githubTime(created), "updated_at": githubTime(created), "creator": nil,
	}
	if login != "" {
		status["creator"] = map[string]any{"login": login, "id": creatorID}
	}
	return status
}

func (r *backfillRig) deliveries() map[string]string {
	r.t.Helper()
	rows, err := r.db.Pool.Query(context.Background(), `select 'check_run:' || check_run_id, delivery from ci_check_runs
		union all select 'check_suite:' || check_suite_id, delivery from ci_check_suites
		union all select 'workflow_run:' || run_id || ':' || run_attempt, delivery from ci_workflow_runs
		union all select 'status:' || head_sha || ':' || context, delivery from ci_commit_statuses`)
	if err != nil {
		r.t.Fatalf("read the record's deliveries: %v", err)
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var key, delivery string
		if err := rows.Scan(&key, &delivery); err != nil {
			r.t.Fatalf("read the record's deliveries: %v", err)
		}
		held[key] = delivery
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the record's deliveries: %v", err)
	}
	return held
}
