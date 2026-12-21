package daemon

import (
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

func TestBlockersWaitForDoneUntilDeployCutoverLive(t *testing.T) {
	t.Parallel()
	premature := os.Getenv("LEGION_BLOCKER_MERGE_BEFORE_CUTOVER") == "1"
	r := newBlockerCutoverLive(t, premature)
	b1, d1 := r.pair("deploy-only", 1)
	b2, d2 := r.pair("ledger reconciliation", 2)
	r.tick()
	r.wantHeld(t, d1, b1)
	r.wantHeld(t, d2, b2)

	mergedAt := r.clock.Now()
	r.github.merge(1, mergedAt)
	r.github.merge(2, mergedAt)
	r.clock.advance(r.cfg.ControllerWakeInterval)
	r.tick()
	if premature {
		r.wantStarted(t, d1)
		r.wantStarted(t, d2)
	}
	t.Run("deploy-dependent-still-held-at-merge", func(t *testing.T) { r.wantHeld(t, d1, b1) })
	t.Run("code-dependent-still-held-at-merge", func(t *testing.T) { r.wantHeld(t, d2, b2) })
	if t.Failed() {
		return
	}
	if got := r.github.pullReads.Load(); got != 0 {
		t.Fatalf("read %d pull requests before the cutover", got)
	}

	r.clock.advanceTo(mergedAt.Add(24 * time.Hour))
	setDispatchStatus(t, r.base, b1, "done")
	setDispatchStatus(t, r.base, b2, "done")
	r.tick()
	t.Run("deploy-dependent-starts-at-done", func(t *testing.T) { r.wantStarted(t, d1) })
	t.Run("code-dependent-starts-at-done", func(t *testing.T) { r.wantStarted(t, d2) })

	client := dispatch.New(r.base, dispatch.BearerTransport(r.token, nil))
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
	b3, d3 := r.pair("shipping manifest", 3)
	r.clock.advance(time.Minute)
	r.tick()
	r.wantHeld(t, d3, b3)
	thirdMerge := r.clock.Now()
	r.github.merge(3, thirdMerge)
	r.clock.advance(r.cfg.ControllerWakeInterval)
	r.tick()
	t.Run("code-dependent-starts-within-one-tick-of-merge", func(t *testing.T) {
		r.wantStarted(t, d3)
		issue, err := client.IssueRow(t.Context(), b3)
		if err != nil || issue.Status != "in_progress" {
			t.Fatalf("blocker at the dependent's start: status %q, %v", issue.Status, err)
		}
	})
	r.clock.advanceTo(thirdMerge.Add(24 * time.Hour))
	setDispatchStatus(t, r.base, b3, "done")
}

type blockerCutoverLive struct {
	t      *testing.T
	base   string
	token  string
	cfg    config.Config
	clock  *waveClock
	ticks  chan time.Time
	st     *store.Store
	d      *daemon
	o      overrides
	rt     *fake.Runtime
	github *cutoverGitHub
	logs   syncBuffer
}

func newBlockerCutoverLive(t *testing.T, active bool) *blockerCutoverLive {
	t.Helper()
	natsURL := testnats.URL(t)
	base, token := startScratchDispatchWithNATS(t, natsURL)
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
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" ||
			req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/") {
			notices.ServeHTTP(w, req)
			return
		}
		t.Errorf("unexpected listener request %s %s", req.Method, req.URL.Path)
		http.NotFound(w, req)
	}))
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	st, err := store.Open(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r := &blockerCutoverLive{t: t, base: base, token: token, cfg: cfg, clock: newWaveClock(), ticks: make(chan time.Time), st: st,
		github: &cutoverGitHub{t: t, pulls: make(map[int]githubrest.PullRequest)}}
	// Dispatch stamps rank reads on wall time. Advancing from the past keeps the simulated
	// day from making a fresh rank read look a day old to admission.
	r.clock.now = r.clock.now.Add(-49 * time.Hour)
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

func (r *blockerCutoverLive) pair(kind string, number int) (blocker, dependent string) {
	r.t.Helper()
	blocker = createUnhandedIssue(r.t, r.base, r.cfg.Project, kind+" blocker")
	setDispatchStatus(r.t, r.base, blocker, "in_progress")
	r.github.open(number, blocker, r.clock.Now())
	dispatchCall(r.t, r.base, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{
		"external_links": []dispatch.IssueLink{{URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), Kind: "url"}},
	}, nil)
	dependent = createBlockersIssue(r.t, r.base, r.cfg.Project, kind+" dependent", "", []string{blocker})
	setDispatchStatus(r.t, r.base, dependent, "todo")
	settled(r.t, r.d, "the dependent in the admission line or active set", func(state api.State) bool {
		return slices.Contains(state.Admission.Waiting, dependent) || slices.Contains(state.Admission.Active, dependent)
	})
	return blocker, dependent
}

func (r *blockerCutoverLive) tick() {
	r.t.Helper()
	at := r.clock.Now()
	select {
	case r.ticks <- at:
	case <-testwait.Context(r.t).Done():
		r.t.Fatal("controller did not receive its tick")
	}
	id := fmt.Sprintf("controller-tick:%s:%%:%d", r.cfg.Project, at.UnixNano())
	testwait.Eventually(r.t, "controller tick committed", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(r.t.Context(), "select exists(select 1 from processed_events where source = 'controller' and event_id like $1)", id).Scan(&applied); err != nil {
			r.t.Fatal(err)
		}
		return applied
	})
}

func (r *blockerCutoverLive) wantHeld(t *testing.T, dependent, blocker string) {
	t.Helper()
	state := r.d.state()
	waits, listed := blockedOn(state, dependent)
	if slices.Contains(state.Admission.Active, dependent) || !listed || !slices.Equal(waits, []string{blocker}) {
		t.Fatalf("%s started or lost its wait for %s: active=%v waiting=%v blocked=%v", dependent, blocker,
			state.Admission.Active, state.Admission.Waiting, state.Admission.Blocked)
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == dependent {
			t.Fatalf("%s reached the runtime before its wait for %s ended", dependent, blocker)
		}
	}
}

func (r *blockerCutoverLive) wantStarted(t *testing.T, dependent string) {
	t.Helper()
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		return slices.Contains(r.d.state().Admission.Active, dependent)
	}) {
		t.Fatalf("%s did not take a slot: %+v", dependent, r.d.state().Admission)
	}
	testwait.WithinPolling(t, time.Minute, testwait.Poll, dependent+" reaching the fake runtime", func() bool {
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
	pull := githubrest.PullRequest{Number: number, State: "open", UpdatedAt: at,
		HTMLURL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)}
	pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: "acme/widgets"}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "legion/"+blocker, cutoverHead, &githubrest.Repo{FullName: "acme/widgets"}
	g.pulls[number] = pull
}

func (g *cutoverGitHub) merge(number int, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	pull.State, pull.Merged, pull.MergedAt, pull.ClosedAt, pull.UpdatedAt = "closed", true, &at, &at, at
	pull.MergeCommitSHA = cutoverHead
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
		if !ok || req.URL.Query().Get("state") != "open" {
			githubtest.Unexpected(g.t, w, req)
			return
		}
		g.mu.Lock()
		open := []githubrest.PullRequest{}
		for _, pull := range g.pulls {
			if pull.State == "open" && pull.Head.Ref == branch {
				open = append(open, pull)
			}
		}
		g.mu.Unlock()
		answer = open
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
