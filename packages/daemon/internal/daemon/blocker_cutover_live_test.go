package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Dispatch gives the daemon structured eligibility, and the daemon keeps no copy of the blocker
// list and reads no repository evidence to judge a wait (R68, spec.md:473). These tests hold a
// dependent while Dispatch holds it on its blocker and start it once Dispatch says it is eligible.
// Dispatch's rule for when a blocker is met is Dispatch's own (store.IssueUnmetBlockersOf).

func TestBlockersWaitForDoneUntilDeployCutoverLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, false)
	b1, d1 := r.pair(t, "deploy-only", 1)
	b2, d2 := r.pair(t, "ledger reconciliation", 2)
	r.tick(t)
	r.wantHeld(t, d1, b1)
	r.wantHeld(t, d2, b2)

	r.mergeAttributed(t, 1)
	r.mergeAttributed(t, 2)
	r.tick(t)
	t.Run("deploy-dependent-still-held-at-merge", func(t *testing.T) { r.wantHeld(t, d1, b1) })
	t.Run("code-dependent-still-held-at-merge", func(t *testing.T) { r.wantHeld(t, d2, b2) })
	if t.Failed() {
		return
	}
	if got := r.github.pullReads.Load(); got != 0 {
		t.Fatalf("read %d pull requests to judge a blocker; Dispatch alone judges it", got)
	}

	setDispatchStatus(t, r.base, b1, "done")
	setDispatchStatus(t, r.base, b2, "done")
	r.tick(t)
	t.Run("deploy-dependent-starts-at-done", func(t *testing.T) { r.wantStarted(t, d1) })
	t.Run("code-dependent-starts-at-done", func(t *testing.T) { r.wantStarted(t, d2) })

	client := r.client()
	before, err := client.IssueRow(t.Context(), d1)
	if err != nil || before.LastSeq == 0 || !slices.Equal(before.BlockedBy, []string{b1}) {
		t.Fatalf("read before deploy-only link removal: %+v, %v", before, err)
	}
	dispatchCall(t, r.base, http.MethodPatch, "/api/v1/issues/"+d1, map[string]any{
		"blocked_by": []string{}, "expected_sequence": before.LastSeq,
	}, nil)
	after, err := client.IssueRow(t.Context(), d1)
	if err != nil || len(after.BlockedBy) != 0 {
		t.Fatalf("read after deploy-only link removal: %+v, %v", after, err)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot(true)
	b3, d3 := r.pair(t, "shipping manifest", 3)
	r.tick(t)
	r.wantHeld(t, d3, b3)
	r.mergeAttributed(t, 3)
	r.tick(t)
	t.Run("code-dependent-still-held-at-merge-after-cutover", func(t *testing.T) { r.wantHeld(t, d3, b3) })
	if t.Failed() {
		return
	}
	setDispatchStatus(t, r.base, b3, "done")
	r.tick(t)
	t.Run("code-dependent-starts-at-done-after-cutover", func(t *testing.T) { r.wantStarted(t, d3) })
}

func TestBlockerMergeUnstartedPlanTaskHoldsDespiteAttributedPullLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "selected plan", 11)
	r.putPlan(t, blocker)
	r.mergeAttributed(t, 11)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)

	// The hold above is only evidence if this run can see a start: once Dispatch makes the dependent
	// eligible, it takes a slot and its first worker reaches the runtime.
	setDispatchStatus(t, r.base, blocker, "done")
	r.tick(t)
	r.wantStarted(t, dependent)
}

type blockerCutoverLive struct {
	t          *testing.T
	base       string
	token      string
	cfg        config.Config
	clock      *waveClock
	ticks      chan time.Time
	st         *store.Store
	d          *daemon
	o          overrides
	rt         *fake.Runtime
	github     *cutoverGitHub
	logs       syncBuffer
	dispatchDB *pgx.Conn
}

const (
	blockerCutoverWait = time.Minute
	blockerCutoverRead = 10 * time.Second
	// blockerHeldWindow is how long a hold must stand: one read right after a tick could pass before
	// the daemon judged the dependent.
	blockerHeldWindow = 3 * time.Second
)

func cutoverContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverWait)
	t.Cleanup(cancel)
	return ctx
}

func newBlockerCutoverLive(t *testing.T, active bool) *blockerCutoverLive {
	t.Helper()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	base, token := scratch.base, scratch.token
	db, err := pgx.Connect(cutoverContext(t), scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), blockerCutoverWait)
		defer cancel()
		_ = db.Close(ctx)
	})
	cfg := workflowConfig(t, natsURL)
	cfg.Project = "C" + randomSuffix(t)[:9]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.DispatchURL = base
	cfg.AdmissionCap = 8
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.ControllerWakeInterval = time.Hour
	cfg.WorkerBootTimeout, cfg.ProbeInterval = 7*24*time.Hour, 7*24*time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchProject(t, base, cfg.Project, "acme/widgets")
	notices := newNoticeListener()
	registry := &registryListener{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" ||
			req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/") {
			notices.ServeHTTP(w, req)
			return
		}
		if registry.serveRegistryWrite(w, req) {
			return
		}
		t.Errorf("unexpected listener request %s %s", req.Method, req.URL.Path)
		http.NotFound(w, req)
	}))
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	st, err := store.Open(cutoverContext(t), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r := &blockerCutoverLive{t: t, base: base, token: token, cfg: cfg, clock: newWaveClock(), ticks: make(chan time.Time), st: st,
		dispatchDB: db, github: &cutoverGitHub{t: t, pulls: make(map[int]githubrest.PullRequest)}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(r.logs.String())
		}
	})
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.o = fakeRuntime(r.rt, &built{})
	r.o.clock, r.o.controllerTicks = r.clock, r.ticks
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: r.github.serveHTTP})
	r.boot(active)
	return r
}

func (r *blockerCutoverLive) boot(active bool) {
	r.t.Helper()
	r.cfg.BlockerMergeEndsWait = active
	r.d = startDaemonLogging(r.t, r.cfg, r.o, slog.New(slog.NewTextHandler(&r.logs, nil)))
}

func (r *blockerCutoverLive) pair(t *testing.T, kind string, number int) (blocker, dependent string) {
	t.Helper()
	blocker = r.blocker(t, kind, number)
	return blocker, r.dependent(t, kind, []string{blocker})
}

func (r *blockerCutoverLive) blocker(t *testing.T, kind string, number int) string {
	t.Helper()
	title := kind + " blocker"
	blocker := createDispatchIssue(t, r.base, title, map[string]any{"project": r.cfg.Project, "title": title, "force": true}, asPerson)
	setDispatchStatus(t, r.base, blocker, "in_progress")
	if number == 0 {
		return blocker
	}
	at := r.dispatchTime(t)
	r.github.open(number, blocker, at)
	url := fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)
	_, err := r.dispatchDB.Exec(cutoverContext(t), `
		insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
		values ('acme/widgets', $1, $2, $3, 'main', 'open', $4, 'title_body', $5, $6, $7, $7)
	`, number, cutoverHead, "legion/"+blocker, blocker, blocker+" changes", url, at)
	if err != nil {
		t.Fatalf("attribute pull request #%d to %s: %v", number, blocker, err)
	}
	return blocker
}

func (r *blockerCutoverLive) dependent(t *testing.T, kind string, blockers []string) string {
	t.Helper()
	title := kind + " dependent"
	dependent := createDispatchIssue(t, r.base, title, map[string]any{
		"project": r.cfg.Project, "title": title, "labels": []string{"legion"}, "blocked_by": blockers, "force": true,
	}, asSession)
	setDispatchStatus(t, r.base, dependent, "todo")
	r.awaitState(t, "the dependent in the admission line or active set", func(state api.State) bool {
		return slices.Contains(state.Admission.Waiting, dependent) || slices.Contains(state.Admission.Active, dependent)
	})
	return dependent
}

func (r *blockerCutoverLive) awaitState(t *testing.T, what string, want func(api.State) bool) {
	t.Helper()
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, what, func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverRead)
		defer cancel()
		return want(r.readState(ctx, t))
	})
}

// readState reads the daemon's state. The state route answers a retryable 503 when the state
// changes under three reads in a row (api/state_route.go), so it reads again until ctx ends.
func (r *blockerCutoverLive) readState(ctx context.Context, t *testing.T) api.State {
	t.Helper()
	for {
		status, body := r.d.requestUnder(ctx, http.MethodGet, "/legion/v1/state", nil, true)
		if status == http.StatusServiceUnavailable && bytes.Equal(bytes.TrimSpace(body), []byte(`{"error":"state changed while reading"}`)) {
			select {
			case <-ctx.Done():
				t.Fatalf("GET the state still answered %d %s when its wait ended: %v", status, body, ctx.Err())
			case <-time.After(testwait.Poll):
			}
			continue
		}
		if status != http.StatusOK {
			t.Fatalf("GET the state = %d; body %s", status, body)
		}
		var state api.State
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatalf("decode the state %s: %v", body, err)
		}
		return state
	}
}

func (r *blockerCutoverLive) dispatchTime(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.dispatchDB.QueryRow(cutoverContext(t), "select clock_timestamp()").Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

func (r *blockerCutoverLive) mergeAttributed(t *testing.T, number int) {
	t.Helper()
	at := r.dispatchTime(t)
	r.github.merge(number, at)
	tag, err := r.dispatchDB.Exec(cutoverContext(t), `
		update pull_request_heads set state = 'merged', merged_at = $2, event_at = $2, checked_at = $2
		where repo = 'acme/widgets' and number = $1
	`, number, at)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the attributed merge of #%d: %d rows, %v", number, tag.RowsAffected(), err)
	}
}

func (r *blockerCutoverLive) client() *dispatch.HTTPClient {
	return dispatch.New(r.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.token, nil))
}

func (r *blockerCutoverLive) putPlan(t *testing.T, blocker string) {
	t.Helper()
	needs := []string{}
	err := r.client().PutPlan(cutoverContext(t), blocker, uuid.NewString(), dispatch.PlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{{ID: "ship", Steps: []string{"implementer"}, Needs: &needs}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (r *blockerCutoverLive) tick(t *testing.T) {
	t.Helper()
	r.clock.advanceTo(r.dispatchTime(t))
	at := r.clock.Now()
	ctx := cutoverContext(t)
	select {
	case r.ticks <- at:
	case <-ctx.Done():
		t.Fatal("controller did not receive its tick")
	}
	id := fmt.Sprintf("controller-tick:%s:%%:%d", r.cfg.Project, at.UnixNano())
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, "controller tick committed", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverRead)
		defer cancel()
		var applied bool
		if err := r.st.Pool().QueryRow(ctx, "select exists(select 1 from processed_events where source = 'controller' and event_id like $1)", id).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	})
}

func (r *blockerCutoverLive) wantHeld(t *testing.T, dependent, blocker string) {
	t.Helper()
	for until := time.Now().Add(blockerHeldWindow); ; time.Sleep(testwait.Poll) {
		r.wantWaiting(t, dependent, blocker)
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == dependent {
				t.Fatalf("%s reached the runtime before its wait for %s ended", dependent, blocker)
			}
		}
		if time.Now().After(until) {
			return
		}
	}
}

// wantWaiting checks that Dispatch holds dependent on exactly blocker and that the daemon keeps it in
// the admission line with no slot. The daemon keeps no copy of the blocker list (R68), so the
// state's admission.blocked does not name the wait: Dispatch's workflow read does.
func (r *blockerCutoverLive) wantWaiting(t *testing.T, dependent, blocker string) {
	t.Helper()
	snapshot, err := r.client().WorkflowSnapshot(cutoverContext(t), dependent)
	if err != nil || snapshot.Admission.Eligible || !slices.Equal(snapshot.Admission.BlockedBy, []string{blocker}) {
		t.Fatalf("Dispatch does not hold %s on %s: admission %+v, %v", dependent, blocker, snapshot.Admission, err)
	}
	state := r.readState(cutoverContext(t), t)
	if slices.Contains(state.Admission.Active, dependent) || state.Issues[dependent].Slot != nil ||
		!slices.Contains(state.Admission.Waiting, dependent) {
		t.Fatalf("%s has a slot or left the admission line while Dispatch holds it on %s: active=%v waiting=%v",
			dependent, blocker, state.Admission.Active, state.Admission.Waiting)
	}
}

func (r *blockerCutoverLive) wantStarted(t *testing.T, dependent string) {
	t.Helper()
	r.awaitState(t, dependent+" to take a slot", func(state api.State) bool {
		return slices.Contains(state.Admission.Active, dependent)
	})
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, dependent+" reaching the fake runtime", func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == dependent {
				return true
			}
		}
		return false
	})
}

type cutoverGitHub struct {
	t         *testing.T
	mu        sync.Mutex
	pulls     map[int]githubrest.PullRequest
	pullReads atomic.Int32
}

const cutoverHead = "c0ffee0123456789abcdef0123456789abcdef01"

func (g *cutoverGitHub) open(number int, blocker string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := githubrest.PullRequest{Number: number, State: "open", CreatedAt: at, UpdatedAt: at,
		HTMLURL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)}
	pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: "acme/widgets"}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "legion/"+blocker, cutoverHead, &githubrest.Repo{FullName: "acme/widgets"}
	g.pulls[number] = pull
}

func (g *cutoverGitHub) merge(number int, at time.Time) {
	g.finish(number, at, true)
}

func (g *cutoverGitHub) finish(number int, at time.Time, merged bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	pull.State, pull.ClosedAt, pull.UpdatedAt = "closed", &at, at
	if merged {
		pull.Merged, pull.MergedAt, pull.MergeCommitSHA = true, &at, cutoverHead
	}
	g.pulls[number] = pull
}

func (g *cutoverGitHub) serveHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/acme/widgets")
	if path == req.URL.Path {
		githubtest.Unexpected(g.t, w, req)
		return
	}
	var answer any
	switch {
	case req.Method == http.MethodGet && path == "":
		answer = map[string]string{"full_name": "acme/widgets", "default_branch": "main"}
	case req.Method == http.MethodGet && path == "/git/ref/heads/main":
		answer = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": cutoverHead, "type": "commit"}}
	case req.Method == http.MethodGet && path == "/git/trees/"+cutoverHead:
		answer = map[string]any{"sha": cutoverHead, "tree": []any{}, "truncated": false}
	case req.Method == http.MethodPost && path == "/git/refs":
		var ref struct{ Ref, SHA string }
		if err := json.NewDecoder(req.Body).Decode(&ref); err != nil || ref.Ref == "" || ref.SHA != cutoverHead {
			g.t.Errorf("create branch = %+v, %v", ref, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		answer = map[string]any{"ref": ref.Ref, "object": map[string]string{"sha": cutoverHead}}
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/contents/"):
		http.NotFound(w, req)
		return
	case req.Method == http.MethodGet && path == "/pulls":
		g.pullReads.Add(1)
		branch, ok := strings.CutPrefix(req.URL.Query().Get("head"), "acme:")
		state := req.URL.Query().Get("state")
		if !ok || (state != "open" && state != "all") {
			githubtest.Unexpected(g.t, w, req)
			return
		}
		g.mu.Lock()
		listed := []githubrest.PullRequest{}
		for _, pull := range g.pulls {
			if pull.Head.Ref == branch && (state == "all" || pull.State == "open") {
				listed = append(listed, pull)
			}
		}
		g.mu.Unlock()
		answer = listed
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/pulls/"):
		g.pullReads.Add(1)
		number, err := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
		g.mu.Lock()
		pull, found := g.pulls[number]
		g.mu.Unlock()
		if err != nil || !found {
			githubtest.Unexpected(g.t, w, req)
			return
		}
		answer = pull
	default:
		githubtest.Unexpected(g.t, w, req)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		g.t.Error(err)
	}
}
