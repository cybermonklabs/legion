package daemon

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var blockerMergeBeforeCutover = flag.Bool("blocker-merge-before-cutover", false, "Enable merge-ended waits before the deploy-only holds are removed.")

func TestBlockersWaitForDoneUntilDeployCutoverLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t)
	b1, d1 := r.pair("deploy-only", 1)
	b2, d2 := r.pair("plain", 2)
	dispatchCall(t, r.base, http.MethodPost, "/api/v1/issues/"+d1+"/comments", map[string]any{
		"body": "This issue needs only its blocker's deploy. Its work needs none of the blocker's code.",
	}, nil)
	r.tick()
	r.wantHeld(t, d1, b1)
	r.wantHeld(t, d2, b2)

	mergedAt := r.clock.Now()
	r.github.merge(1, mergedAt)
	r.github.merge(2, mergedAt)
	r.clock.advance(r.cfg.ControllerWakeInterval)
	r.tick()
	// With the switch off the turn makes no read for a blocker's merge, so it records none; the
	// control that turns the switch on before the cutover reads and records each merge, and fails
	// at D1's and D2's no-start checks below.
	for _, key := range []string{b1, b2} {
		merge := storedMerge(t, r.st.Pool(), key)
		if *blockerMergeBeforeCutover {
			if merge == nil || !merge.Known || !merge.HistoryKnown || len(merge.PullRequests) != 1 || merge.PullRequests[0].State != record.PullRequestMerged {
				t.Fatalf("with the switch on the real controller read did not record %s's default-branch merge: %+v", key, merge)
			}
		} else if merge != nil {
			t.Fatalf("with the switch off the controller read recorded %s's merge %+v, want no read for a merge", key, merge)
		}
	}
	t.Run("D1-does-not-start-at-merge", func(t *testing.T) { r.wantHeld(t, d1, b1) })
	t.Run("D2-does-not-start-at-merge", func(t *testing.T) { r.wantHeld(t, d2, b2) })
	if t.Failed() {
		return
	}

	r.clock.advanceTo(mergedAt.Add(24 * time.Hour))
	setDispatchStatus(t, r.base, b1, "done")
	setDispatchStatus(t, r.base, b2, "done")
	r.tick()
	t.Run("D1-starts-at-done", func(t *testing.T) { r.wantStarted(t, d1) })
	t.Run("D2-starts-at-done", func(t *testing.T) { r.wantStarted(t, d2) })

	t.Run("cutover-removes-the-deploy-only-hold", func(t *testing.T) {
		client := dispatch.New(r.base, dispatch.BearerTransport(r.token, nil))
		before, err := client.IssueRow(t.Context(), d1)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(before.BlockedBy, []string{b1}) || before.LastSeq == 0 {
			t.Fatalf("the cutover read = %+v, want the deploy-only link and its sequence", before)
		}
		dispatchCall(t, r.base, http.MethodPatch, "/api/v1/issues/"+d1, map[string]any{
			"blocked_by": []string{}, "expected_sequence": before.LastSeq,
		}, nil)
		after, err := client.IssueRow(t.Context(), d1)
		if err != nil || len(after.BlockedBy) != 0 {
			t.Fatalf("the guarded cutover removal left blockers %v: %v", after.BlockedBy, err)
		}
	})
	if t.Failed() {
		return
	}
	r.d.stop()
	r.cfg.BlockerMergeEndsWait = true
	rebindHeldPorts(t, &r.cfg)
	r.d = startDaemon(t, r.cfg, r.o)
	b3, d3 := r.pair("plain after activation", 3)
	r.clock.advance(time.Minute)
	r.tick()
	r.wantHeld(t, d3, b3)
	thirdMerge := r.clock.Now()
	r.github.merge(3, thirdMerge)
	// The one controller turn after the merge runs one wake interval after it, so a start at that
	// turn is a start within one wake interval of the merge (R14). The clock is the test's, so no
	// reading of it after the turn can say more; the rule-off run above shows the start can fail.
	r.clock.advance(r.cfg.ControllerWakeInterval)
	r.tick()
	t.Run("D3-starts-within-one-wake-interval-at-merge", func(t *testing.T) {
		r.wantStarted(t, d3)
		row, err := dispatch.New(r.base, dispatch.BearerTransport(r.token, nil)).IssueRow(t.Context(), b3)
		if err != nil || row.Status == "done" {
			t.Fatalf("B3 at D3's start = %+v, %v, want not done", row, err)
		}
	})
	r.clock.advanceTo(thirdMerge.Add(24 * time.Hour))
	setDispatchStatus(t, r.base, b3, "done")
	awaitDispatchStatus(t, r.base, b3, "done")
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
}

func newBlockerCutoverLive(t *testing.T) *blockerCutoverLive {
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
	cfg.BlockerMergeEndsWait = *blockerMergeBeforeCutover
	cfg.WorkerBootTimeout, cfg.ProbeInterval = 7*24*time.Hour, 7*24*time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "Blocker cutover"}, nil)
	dispatchCall(t, base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": "acme/widgets"}, nil)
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
		github: &cutoverGitHub{t: t, pulls: map[int]githubrest.PullRequest{}}}
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.clock, o.controllerTicks, o.outboxOnClock = r.clock, r.ticks, true
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: r.github.serveHTTP})
	r.o, r.rt = o, rt
	r.d = startDaemon(t, cfg, o)
	return r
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
		r.t.Fatal("the real controller loop never received its tick")
	}
	id := fmt.Sprintf("controller-tick:%s:%%:%d", r.cfg.Project, at.UnixNano())
	testwait.Eventually(r.t, "the real controller read and admission transaction", func() bool {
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
		t.Fatalf("%s started or lost its wait before %s was done: active=%v waiting=%v blocked=%v", dependent, blocker,
			state.Admission.Active, state.Admission.Waiting, state.Admission.Blocked)
	}
	var starts int
	if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from claims where issue = $1", dependent).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatalf("%s has %d claims before %s is done", dependent, starts, blocker)
	}
}

func (r *blockerCutoverLive) wantStarted(t *testing.T, dependent string) {
	t.Helper()
	settled(t, r.d, dependent+" taking its admission slot", func(state api.State) bool {
		return slices.Contains(state.Admission.Active, dependent)
	})
	testwait.Eventually(t, dependent+" reaching the fake runtime", func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == dependent {
				return true
			}
		}
		return false
	})
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	var claims []record.IssueClaim
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claims, err = record.NewStore().IssueClaims(ctx, tx, project, dependent)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(claims) == 0 {
		t.Fatalf("%s has a slot but no started role", dependent)
	}
}

type cutoverGitHub struct {
	t     *testing.T
	mu    sync.Mutex
	pulls map[int]githubrest.PullRequest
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
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/pulls/"):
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
