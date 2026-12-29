package daemon

// RECONSTRUCTED TEST. THE ORIGINAL TRACE IS MISSING.
//
// This file is a reconstruction. It is not the original evidence. Session PairingReconstruct
// (Oh My Pi session 01a2c225-8c53-7464-93f3-2baceb940ec1, a subagent of STAGE, session
// 01a296f3-6630-7684-8dc5-226440e6ccfa) wrote it on 2026-12-29 (`date -u` read 14:35:31Z) for
// dispatch://INFRA-10219, because LEGION asked for the pairing test to be made again and kept.
// The same session last edited it on 2026-12-29 (`date -u` read 14:51:42Z).
//
// What is missing. The first test of this pairing had this file name and the test name
// TestPairing5923. It existed only in an extracted copy of tag legion-v41.4.6 at
// /work/.tmp/session/pairing/packages/daemon/internal/daemon/pairing_59_2_3_test.go. That copy is
// deleted, no repository holds the file, and its run (reported as a pass at 2026-12-29T12:24:26Z)
// kept no output. Only its author's report survives (lane DispatchApiFailures), with the row of
// INFRA-10219's plan that quotes it. That test called the daemon's functions one by one and booted
// no daemon. This test boots the daemon and sends a real notification through its intake. So it
// checks the same claim in a different way. It is not a copy of the first test.
//
// The revisions it binds (cybermonklabs/legion tags, read with `git ls-remote` on 2026-12-29):
//
//	daemon under test        legion-v41.4.6         0d96bd3e0125782a022e0cae9ad1ede678e35a84 (this file's parent commit)
//	Dispatch, mismatched     legion-envoy-v59.2.3   b9a52b825241dff7e092fa749f02d9a5bf1496ca
//	Dispatch, matching       legion-envoy-v59.8.45  99849d053a93113832632cbc1ffad3ac04847bb2 (the positive control)
//
// The 404 path. legion-envoy-v59.2.3 has no route for GET /api/v2/issues/{key}/workflow and none
// for POST /api/v2/issues/{key}/tasks/{task}/take. Their route files do not exist at that tag, and
// `git grep` for the two patterns in the tag's Go files finds no line. At legion-envoy-v59.8.45 the
// same search finds route_api_v2_issues_{key}_workflow+get.go:9 and
// route_api_v2_issues_{key}_tasks_{task}_take+post.go:12. A request with no route goes to
// writeNoRoute (packages/envoy/internal/dispatch/routes/router.go:715-716 and :1052-1062 at
// b9a52b82). On /api/v2 it answers 404 {"code":"NO_ROUTE","error":"no route for <METHOD> <path>",
// "hint":"GET /api/v2 lists every route"}. The daemon reads the workflow in
// taskIssueQueue.reconcile (task_reconcile.go:184). On any 404 it returns nil (:185-188, with
// dispatch.Missing at internal/dispatch/types.go:751-754, which is true for any 404). That return
// comes before apply, so the daemon never reaches launchSelectedTask (task_reconcile.go:2078).
// So the daemon drops the issue with no warning and no error. That silent drop is the defect this
// test holds.
//
// Staging. On 2026-12-29 agent-infra main 634a0340 pins staging's Dispatch to 59.3.0
// (dispatch/Pulumi.staging.yaml:216-219, moved by agent-infra #25040). At legion-envoy-v59.3.0
// (aa4eb952116edd592e90481a8c79e8a7d04e64ee) both route files are absent too, so the same
// silent drop applies to staging. This test does not run 59.3.0.
//
// The intake. A Dispatch notification on the ENVOY_NOTIFICATIONS stream goes to the daemon's
// Dispatch consumer. The consumer gives the issue to the issue worker
// (intake/task_issue.go:1015-1052; HandoffIssue is taskIssueQueue.offer, task_reconcile.go:450).
// The worker's result settles the notification. A nil result acknowledges it
// (task_issue.go:1044-1046). An error logs a warning and returns the notification to the stream
// (:1038-1042).
//
// The three arms, each on its own daemon, store and NATS stream:
//
//   - mismatch: the server lacks the routes legion-envoy-v59.2.3 lacks. The daemon boots. It reads
//     the workflow, gets 404 NO_ROUTE, acknowledges the notification, takes no task, starts no
//     process, and logs no warning that names the issue.
//   - control: the server lacks only the route legion-envoy-v59.8.45 lacks. The same notification
//     makes the daemon read the workflow, take the task in Dispatch, bind the launch and start
//     the implementer (a Spawn call on the fake runtime). The control must see the Spawn.
//   - control_5xx: the matching server, but its workflow route answers 500 after the
//     notification. The daemon logs a warning that names the issue and does not acknowledge.
//     This arm shows that the instrument can see a warning and a held notification. Without it,
//     the mismatch arm's "acknowledged, no warning" could mean that the instrument cannot see a
//     warning at all.
//
// PAIRING_5923_SWAP=1 gives each arm the other tag's route table, so every arm must fail. That run
// shows that the checks can fail.
//
// The answers the fixture adds for the matching server. These are fixture answers, not changes to
// the daemon:
//
//   - rank-order: the package's stand-in answers GET /api/v2/projects/{key}/rank-order 404
//     NO_ROUTE (daemon_test.go:2435-2438). legion-envoy-v59.8.45 has the route, so serveTask
//     serves it. Under the 59.2.3 table the route still answers NO_ROUTE.
//   - history: when the task is taken, the stand-in stores the issue's event at sequence 3
//     (workflow.task.changed), so the issue's history reaches the workflow's revision 3.
//   - launch confirmation: an earlier run of this test failed its control. The daemon took the
//     task but started no process, and warned "Dispatch did not confirm the durable report
//     binding". The cause was the fixture: its launch answer had no report_write_route.
//     legion-envoy-v59.8.45 confirms a durable bind with report_write_route "reports"
//     (packages/envoy/internal/dispatch/workflowstore/task_custody.go:829 at 99849d05), and the
//     daemon refuses a confirmation without it (internal/dispatch/task_workflow.go:605-606). The
//     fixture now sends the field when the bind asks for it. Nothing in the daemon was changed.
//
// What this test does not show. The server is this package's Dispatch stand-in (liveDispatch).
// For each tag it answers the routes the tag lacks as writeNoRoute does. The routes a tag has get
// the stand-in's answers, not that tag's handlers; GET /api/v2/openapi, for example, is the
// stand-in's catalogue, not the tag's. The route tables are the difference between the two tags'
// route files (packages/envoy/internal/dispatch/api/route_*.go, one route for each file, named
// for its path and method; a route_api_v2_ row without Versions: onlyV2 is also mounted at
// /api/v1, api/routes_versions.go:382-401 at b9a52b82). The test prints each Dispatch request it
// served, so a reader can compare each request with both tags. The import of an issue from an
// older release (prepareTaskWorkflow) is not covered here.
//
// To run it outside Bazel, set LEGION_TEST_PG_DSN, LEGION_TEST_NATS_URL and
// LEGION_TEST_NATS_MONITOR_URL, then run:
//
//	go test ./internal/daemon -run TestPairing5923 -count=1 -v

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pairingDaemonTag    = "legion-v41.4.6"
	pairingDaemonCommit = "0d96bd3e0125782a022e0cae9ad1ede678e35a84"
	pairingOldTag       = "legion-envoy-v59.2.3"
	pairingOldCommit    = "b9a52b825241dff7e092fa749f02d9a5bf1496ca"
	pairingNewTag       = "legion-envoy-v59.8.45"
	pairingNewCommit    = "99849d053a93113832632cbc1ffad3ac04847bb2"
	pairingSwapEnv      = "PAIRING_5923_SWAP"

	// pairingBound is how long an arm waits for something that must happen.
	pairingBound = 3 * taskCutoverObservation
	// pairingQuiet is how long an arm watches for something that must not happen. The control
	// arm prints how long its take and its process took, to compare with this window.
	pairingQuiet = taskCutoverObservation
)

type pairingRoute struct{ method, pattern string }

type pairingTable struct {
	tag, commit string
	// lacks holds the routes this tag does not have and the other tag has.
	lacks []pairingRoute
}

// pairingOld lists the 19 route files that legion-envoy-v59.8.45 has and legion-envoy-v59.2.3
// lacks. Source: `git ls-tree -r --name-only <tag> packages/envoy/internal/dispatch/api/`, the
// route_*.go files of each tag compared by name, read on 2026-12-29.
var pairingOld = pairingTable{tag: pairingOldTag, commit: pairingOldCommit, lacks: []pairingRoute{
	{http.MethodGet, "/api/v2/agents/{session_id}/unsubscribe-requests"},
	{http.MethodPut, "/api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report"},
	{http.MethodGet, "/api/v2/issues/{key}/close"},
	{http.MethodPost, "/api/v2/issues/{key}/close"},
	{http.MethodGet, "/api/v2/issues/{key}/runs/{run}/launches/{number}"},
	{http.MethodPut, "/api/v2/issues/{key}/runs/{run}/launches/{number}/execution"},
	{http.MethodPut, "/api/v2/issues/{key}/runs/{run}/reports"},
	{http.MethodPost, "/api/v2/issues/{key}/tasks/{task}/release/close"},
	{http.MethodPost, "/api/v2/issues/{key}/tasks/{task}/release/open"},
	{http.MethodPost, "/api/v2/issues/{key}/tasks/{task}/take"},
	{http.MethodGet, "/api/v2/issues/{key}/workflow"},
	{http.MethodPut, "/api/v2/issues/{key}/workflow/import"},
	{http.MethodPut, "/api/v2/issues/{key}/workflow/import/continuation"},
	{http.MethodPost, "/api/v2/issues/{key}/workflow/prepared-pull-check"},
	{http.MethodPut, "/api/v2/issues/{key}/workflow/waits/{id}"},
	{http.MethodPut, "/api/v2/issues/{key}/workflow/waits/{id}/acknowledgement"},
	{http.MethodGet, "/api/v2/projects/{key}/outside-task-grants"},
	{http.MethodGet, "/api/v2/projects/{key}/rank-order"},
	{http.MethodPut, "/api/v2/results/{id}/supersession"},
}}

// pairingNew lists the one route file that legion-envoy-v59.2.3 has and legion-envoy-v59.8.45
// lacks. Same source as pairingOld.
var pairingNew = pairingTable{tag: pairingNewTag, commit: pairingNewCommit, lacks: []pairingRoute{
	{http.MethodPut, "/api/v2/issues/{key}/runs/{run}/report"},
}}

func (tb pairingTable) lacksRoute(method, requested string) bool {
	segments := strings.Split(strings.Trim(requested, "/"), "/")
	return slices.ContainsFunc(tb.lacks, func(route pairingRoute) bool {
		if route.method != method {
			return false
		}
		pattern := strings.Split(strings.Trim(route.pattern, "/"), "/")
		if len(pattern) != len(segments) {
			return false
		}
		for i, part := range pattern {
			if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
				if segments[i] == "" {
					return false
				}
				continue
			}
			if part != segments[i] {
				return false
			}
		}
		return true
	})
}

// pairingNoRoute writes what writeNoRoute writes at both tags
// (packages/envoy/internal/dispatch/routes/router.go:1052-1062 at b9a52b82, the same function at
// 99849d05): status 404, "Connection: close", and api.WriteJSON's body of code, error and hint
// (api/server.go:3108-3118 at b9a52b82: Content-Type application/json, json.Encoder).
func pairingNoRoute(w http.ResponseWriter, req *http.Request) {
	code, hint := "NOT_FOUND", "GET /api/v1 lists every route"
	if cleaned := path.Clean("/" + req.URL.Path); cleaned == "/api/v2" || strings.HasPrefix(cleaned, "/api/v2/") {
		code, hint = "NO_ROUTE", "GET /api/v2 lists every route"
	}
	w.Header().Set("Connection", "close")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code":  code,
		"error": "no route for " + req.Method + " " + req.URL.Path,
		"hint":  hint,
	})
}

type pairingRequest struct {
	method, path string
	status       int
	noRoute      bool
	afterPublish bool
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusRecorder) Write(body []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(body)
}

type pairingArm struct {
	t     *testing.T
	r     *busRig
	issue string
	table pairingTable
	// fault, when not zero, is the status the workflow route answers once the notification is out.
	fault int

	armed     atomic.Bool
	mu        sync.Mutex
	team      string
	takes     int
	requests  []pairingRequest
	published time.Time
	// afterTake is the issue's event at sequence 3, which the stand-in holds once the task is
	// taken, so that the issue's history reaches the workflow's revision 3.
	afterTake busEvent
}

const (
	pairingTaskID = "work"
	pairingBlock  = "67f85d71-257a-4241-9105-a299cee51d8c"
	pairingRun    = "93f067a9-c001-43cd-ac0d-7afc390e661f"
	pairingPlanID = "3a0df619-5900-48b7-894d-88ca376f380d"
	pairingHead   = "0123456789abcdef0123456789abcdef01234567"
)

// newPairingArm seeds one implementing root with a booked slot, the same issue the task-start test
// at readback_stored_bus_test.go:206 seeds, and serves Dispatch through table.
func newPairingArm(t *testing.T, table pairingTable, fault int) *pairingArm {
	t.Helper()
	r := newBusRig(t)
	a := &pairingArm{t: t, r: r, issue: r.key(2), table: table, fault: fault}
	r.seedRoot(r.rootAt(a.issue, phase.Implementing))
	r.seed("the issue's booked admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: a.issue, AdmittedAt: time.Now().UTC()})
	})
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(a.serve)))
	t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
	return a
}

func (a *pairingArm) serve(w http.ResponseWriter, req *http.Request) {
	recorder := &statusRecorder{ResponseWriter: w}
	entry := pairingRequest{method: req.Method, path: req.URL.Path, afterPublish: a.armed.Load()}
	defer func() {
		entry.status = recorder.status
		a.mu.Lock()
		a.requests = append(a.requests, entry)
		a.mu.Unlock()
	}()
	if a.table.lacksRoute(req.Method, req.URL.Path) {
		entry.noRoute = true
		pairingNoRoute(recorder, req)
		return
	}
	if !a.serveTask(recorder, req) {
		a.r.board.ServeHTTP(recorder, req)
	}
}

// serveTask answers the task routes as readback_stored_bus_test.go:232-293 does, with the launch
// confirmation that legion-envoy-v59.8.45 gives: before the notification the workflow shows no
// plan; after it, one ready implementer task, which the daemon can take and launch.
func (a *pairingArm) serveTask(w http.ResponseWriter, req *http.Request) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	issuePath := "/api/v2/issues/" + a.issue
	definition := map[string]any{
		"id": pairingTaskID, "block_id": pairingBlock, "role": "implementer", "type": "implementation",
		"needs": []string{}, "attests": []string{}, "merges": false,
	}
	var answer any
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/api/v2/projects/"+a.r.cfg.Project+"/rank-order":
		// The package's stand-in answers this route NO_ROUTE (daemon_test.go:2435-2438).
		// legion-envoy-v59.8.45 has it, so this arm serves it.
		return serveFixtureRankOrder(a.t, w, req, a.r.cfg.Project, []string{a.issue})
	case cutoverSnapshot(req, a.issue):
		if !a.armed.Load() {
			writeCutoverSnapshot(a.t, w, a.r.cfg.Project, a.issue, 1)
			return true
		}
		if a.fault != 0 {
			http.Error(w, "injected fault", a.fault)
			return true
		}
		revision := int64(2)
		task := map[string]any{
			"id": pairingTaskID, "key": pairingBlock, "role": "implementer", "serves": nil, "merge_occurrence": nil,
			"child": nil, "readiness_revision": revision, "ready": true, "launch_ready": false, "cancelled": false,
		}
		attempts := []any{}
		if a.team != "" {
			revision++
			task["readiness_revision"], task["attempt"], task["team_run"], task["ready"] = revision, pairingRun, a.team, false
			task["launch_ready"] = true
			attempts = append(attempts, map[string]any{
				"id": pairingRun, "task": pairingTaskID, "task_key": pairingBlock, "team_run": a.team, "team_project": a.r.cfg.Project,
				"plan_id": pairingPlanID, "current": true, "definition": definition,
				"inputs": []any{}, "launches": []any{}, "findings": []any{}, "independent_for": []any{},
			})
		}
		answer = map[string]any{
			"issue": a.issue, "project": a.r.cfg.Project, "revision": revision, "repository": liveRepo, "open": true,
			"status": "in_progress", "labeled": true,
			"approval":  map[string]any{"required": false, "approved": true, "revision": revision, "cited": []any{}},
			"admission": map[string]any{"eligible": true, "rank": nil, "blocked_by": []any{}},
			"parent":    nil, "children": []any{}, "asks": []any{},
			"plan":  map[string]any{"id": pairingPlanID, "issue": a.issue, "source": "default", "generation": 1, "tasks": []any{definition}},
			"tasks": []any{task}, "attempts": attempts, "failure_rounds": []any{}, "checks": []any{},
			"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
		}
	case req.Method == http.MethodPost && req.URL.Path == issuePath+"/tasks/"+pairingBlock+"/take":
		var take struct {
			Team      string `json:"team_run"`
			Request   string `json:"request_id"`
			Readiness int64  `json:"readiness_revision"`
		}
		if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.Team == "" || take.Request == "" || take.Readiness != 2 {
			a.t.Errorf("the take of %s carried %+v, decode error %v", a.issue, take, err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		a.team = take.Team
		a.takes++
		a.r.store(a.afterTake)
		answer = map[string]any{"task": pairingBlock, "attempt": pairingRun, "team_run": a.team}
	case req.Method == http.MethodPut && req.URL.Path == issuePath+"/runs/"+pairingRun+"/launches/1" && a.team != "":
		confirmation := map[string]any{"placement": map[string]any{
			"workspace": "issue", "place_key": a.issue, "repository": liveRepo, "revision": pairingHead,
		}}
		// A bind that asks for durable reports is confirmed with report_write_route "reports"
		// (workflowstore/task_custody.go:829 at legion-envoy-v59.8.45). The daemon refuses a
		// confirmation without it (internal/dispatch/task_workflow.go:605-606).
		if req.URL.Query().Get("report_write_route") == report.DurableWriteRoute {
			confirmation["report_write_route"] = report.DurableWriteRoute
		}
		answer = confirmation
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		a.t.Errorf("write %s: %v", req.URL.Path, err)
	}
	return true
}

func (a *pairingArm) spawned() bool {
	return slices.ContainsFunc(a.r.rt.Calls(), func(call fake.Call) bool {
		return call.Method == "Spawn" && call.Spec.Issue == a.issue && call.Spec.Role == claim.RoleImplementer
	})
}

func (a *pairingArm) taken() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.takes > 0
}

// workflowReadsAfter returns the workflow reads of the issue that came after the notification.
func (a *pairingArm) workflowReadsAfter() []pairingRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(a.requests), func(entry pairingRequest) bool {
		return !entry.afterPublish || entry.method != http.MethodGet || entry.path != "/api/v2/issues/"+a.issue+"/workflow"
	})
}

func (a *pairingArm) ackFloor() uint64 {
	a.t.Helper()
	ctx := a.t.Context()
	stream, err := a.r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		a.t.Fatalf("open the notification stream: %v", err)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-"+a.r.cfg.Project+"-dispatch")
	if err != nil {
		return 0
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		return 0
	}
	return info.AckFloor.Stream
}

// warnings returns the daemon's WARN and ERROR lines written after the notification that name
// the issue.
func (a *pairingArm) warnings() []string {
	var out []string
	for line := range strings.SplitSeq(a.r.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		level, _ := entry["level"].(string)
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(entry["time"]))
		if (level == "WARN" || level == "ERROR") && !at.Before(a.published) && strings.Contains(line, a.issue) {
			out = append(out, line)
		}
	}
	return out
}

// report prints each Dispatch request the arm served, once for each method, path and answer,
// with its count, so a reader can compare each request with both tags.
func (a *pairingArm) report() {
	a.t.Helper()
	a.mu.Lock()
	counts := map[string]int{}
	for _, entry := range a.requests {
		when := "before the notification"
		if entry.afterPublish {
			when = "after the notification"
		}
		answer := fmt.Sprint(entry.status)
		if entry.noRoute {
			answer += " NO_ROUTE (" + a.table.tag + " lacks the route)"
		}
		counts[fmt.Sprintf("%s %s -> %s, %s", entry.method, entry.path, answer, when)]++
	}
	a.mu.Unlock()
	lines := make([]string, 0, len(counts))
	for line, n := range counts {
		lines = append(lines, fmt.Sprintf("%3dx %s", n, line))
	}
	sort.Strings(lines)
	a.t.Logf("Dispatch requests served as %s (%s), %d distinct:\n%s", a.table.tag, a.table.commit, len(lines), strings.Join(lines, "\n"))
}

// notify boots the daemon, then publishes one issue.updated notification for the issue, as
// Dispatch sends it, and returns its stream sequence.
func (a *pairingArm) notify() uint64 {
	a.t.Helper()
	changed := a.r.issueUpdated(a.issue, "in_progress", 2)
	a.r.store(changed)
	a.r.board.feed(a.issue, 2)
	a.afterTake = a.r.event(a.issue, report.TaskChangedEvent, 3, busSession, map[string]any{"task": pairingBlock})
	a.r.boot()
	a.t.Logf("the %s daemon (%s) booted against the server of %s (%s)", pairingDaemonTag, pairingDaemonCommit, a.table.tag, a.table.commit)
	a.mu.Lock()
	a.published = time.Now().UTC()
	a.armed.Store(true)
	a.mu.Unlock()
	seq := a.r.publish(changed)
	a.t.Logf("published %s (event %d, issue sequence 2) as stream message %d", dispatchSubject(a.issue, changed.Type), changed.ID, seq)
	return seq
}

func pairingTables(t *testing.T) (mismatched, matching pairingTable) {
	if os.Getenv(pairingSwapEnv) == "1" {
		t.Logf("%s=1: each arm gets the other tag's route table, so each arm must fail", pairingSwapEnv)
		return pairingNew, pairingOld
	}
	return pairingOld, pairingNew
}

func TestPairing5923(t *testing.T) {
	mismatched, matching := pairingTables(t)

	t.Run("mismatch", func(t *testing.T) {
		a := newPairingArm(t, mismatched, 0)
		defer a.report()
		seq := a.notify()
		acked := testwait.Holds(pairingBound, testwait.Poll, func() bool { return a.ackFloor() >= seq })
		if !acked {
			t.Errorf("the daemon did not acknowledge stream message %d within %s; ack floor %d", seq, pairingBound, a.ackFloor())
		} else {
			t.Logf("the daemon acknowledged stream message %d %s after it was published", seq, time.Since(a.published).Round(time.Millisecond))
		}
		reads := a.workflowReadsAfter()
		noRoute := slices.ContainsFunc(reads, func(entry pairingRequest) bool { return entry.noRoute && entry.status == http.StatusNotFound })
		if !noRoute {
			t.Errorf("after the notification the daemon made %d reads of GET /api/v2/issues/%s/workflow, and none was answered 404 NO_ROUTE: %+v", len(reads), a.issue, reads)
		} else {
			t.Logf("after the notification the daemon read GET /api/v2/issues/%s/workflow %d times; %s answered 404 NO_ROUTE", a.issue, len(reads), a.table.tag)
		}
		acted := testwait.Holds(pairingQuiet, testwait.Poll, func() bool { return a.taken() || a.spawned() })
		if acted {
			t.Errorf("the daemon took the task (%v) or started the implementer (%v) against %s", a.taken(), a.spawned(), a.table.tag)
		} else {
			t.Logf("in the %s after the acknowledgement the daemon took no task and started no process", pairingQuiet)
		}
		if lines := a.warnings(); len(lines) > 0 {
			t.Errorf("the daemon logged %d warnings or errors that name %s after the notification:\n%s", len(lines), a.issue, strings.Join(lines, "\n"))
		} else {
			t.Logf("the daemon logged no warning and no error that names %s after the notification", a.issue)
		}
	})

	t.Run("control", func(t *testing.T) {
		a := newPairingArm(t, matching, 0)
		defer a.report()
		seq := a.notify()
		if !testwait.Holds(pairingBound, testwait.Poll, a.taken) {
			t.Errorf("against %s the daemon did not take the task within %s", a.table.tag, pairingBound)
		} else {
			t.Logf("against %s the daemon took task %s of %s %s after the notification", a.table.tag, pairingTaskID, a.issue, time.Since(a.published).Round(time.Millisecond))
		}
		if !testwait.Holds(pairingBound, testwait.Poll, a.spawned) {
			t.Errorf("against %s the daemon started no implementer process for %s within %s", a.table.tag, a.issue, pairingBound)
		} else {
			t.Logf("against %s the daemon started the implementer of %s %s after the notification", a.table.tag, a.issue, time.Since(a.published).Round(time.Millisecond))
		}
		reads := a.workflowReadsAfter()
		served := slices.ContainsFunc(reads, func(entry pairingRequest) bool { return !entry.noRoute && entry.status == http.StatusOK })
		if !served {
			t.Errorf("after the notification no read of GET /api/v2/issues/%s/workflow was answered 200: %+v", a.issue, reads)
		}
		if !testwait.Holds(pairingBound, testwait.Poll, func() bool { return a.ackFloor() >= seq }) {
			t.Errorf("the daemon did not acknowledge stream message %d within %s", seq, pairingBound)
		}
	})

	t.Run("control_5xx", func(t *testing.T) {
		a := newPairingArm(t, matching, http.StatusInternalServerError)
		defer a.report()
		seq := a.notify()
		warned := testwait.Holds(pairingBound, testwait.Poll, func() bool { return len(a.warnings()) > 0 })
		if !warned {
			t.Errorf("a 500 on the workflow read gave no warning that names %s within %s", a.issue, pairingBound)
		} else {
			t.Logf("a 500 on the workflow read gave %d warning lines that name %s; the first:\n%s", len(a.warnings()), a.issue, a.warnings()[0])
		}
		if testwait.Holds(pairingQuiet, testwait.Poll, func() bool { return a.ackFloor() >= seq }) {
			t.Errorf("the daemon acknowledged stream message %d although every workflow read failed", seq)
		} else {
			t.Logf("in %s the daemon did not acknowledge stream message %d; ack floor %d", pairingQuiet, seq, a.ackFloor())
		}
		if a.taken() || a.spawned() {
			t.Errorf("the daemon took the task or started a process although every workflow read failed")
		}
	})
}
