//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type schedulingRig struct {
	t               *testing.T
	ctx             context.Context
	cfg             config.Config
	st              *store.Store
	d               *daemon
	sup             *supervisor
	rt              *schedulingRuntime
	project         string
	work            string
	control         string
	github          string
	log             *syncBuffer
	logger          *slog.Logger
	listener        *noticeListener
	board           *liveDispatch
	issueReplacer   bool
	mu              sync.Mutex
	plans           map[claim.Token]schedulingPlan
	issues          map[claim.Token]string
	aliases         map[claim.Token]schedulingAlias
	candidates      map[claim.Token]supervise.Claim
	publications    []map[string]any
	snapshots       []map[string]any
	selected        []map[string]any
	rounds          []map[string]any
	slowSteps       []map[string]any
	answerOutcomes  []map[string]any
	failures        []string
	publicationHeld bool
	launchesHeld    bool
	agentPostsHeld  bool
	quietSessions   map[string]bool
	started         time.Time
}

type schedulingPlan struct {
	Turn             string `json:"turn"`
	Answer           string `json:"answer"`
	AnswerSession    string `json:"-"`
	AnswerGeneration uint64 `json:"-"`
	Report           bool   `json:"report"`
	Offline          bool   `json:"offline"`
}

type schedulingTokens struct{ *workflowTokenRecorder }

func (schedulingTokens) ReadToken(ctx context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return (outboxTokens{}).ReadToken(ctx, app, owner)
}

var schedulingBroker func(t *testing.T, path string) func(http.Handler) http.Handler

func newSchedulingRig(t *testing.T, issueReplacer bool, seeds map[string][]claim.Role) *schedulingRig {
	t.Helper()
	for _, name := range []string{
		"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST",
		"LEGION_E2E_WORK", "LEGION_E2E_STORE_DSN", "LEGION_E2E_ARM", "LEGION_E2E_CASE", "LEGION_E2E_REVISION",
	} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is required; run scripts/e2e/pod-update-scheduling-kind.sh", name)
		}
	}
	if !strings.HasPrefix(os.Getenv("LEGION_E2E_KUBE_CONTEXT"), "kind-legion-pod-update-") {
		t.Fatal("the proof refuses any context except its own kind-legion-pod-update-* cluster")
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &schedulingRig{t: t, ctx: ctx, work: os.Getenv("LEGION_E2E_WORK"), log: &syncBuffer{},
		listener: newNoticeListener(), plans: map[claim.Token]schedulingPlan{}, issues: map[claim.Token]string{}, candidates: map[claim.Token]supervise.Claim{},
		issueReplacer: issueReplacer, started: time.Now().UTC(), selected: []map[string]any{}, rounds: []map[string]any{},
		slowSteps: []map[string]any{}, snapshots: []map[string]any{}}
	r.logger = slog.New(slog.NewJSONHandler(r.log, nil))
	dir := filepath.Join(r.work, "configuration")
	host := os.Getenv("LEGION_E2E_STREAM_HOST")
	path := writeBurstableLiveConfig(t, dir, schedulingProject, host, os.Getenv("LEGION_E2E_IMAGE"),
		os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBE_CONTEXT"), schedulingResources+"advertise_host: "+host+"\n")
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bindLine := "\nbind: " + host + "\n"
	if n := strings.Count(string(written), bindLine); n != 1 {
		t.Fatalf("%s holds the line %q %d times, want exactly once", path, strings.TrimSpace(bindLine), n)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(written), bindLine, "\nbind: 0.0.0.0\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	board := func(h http.Handler) http.Handler { return h }
	if schedulingBroker != nil {
		board = schedulingBroker(t, path)
	}
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bind != "0.0.0.0" || cfg.AdvertiseHost != host {
		t.Fatalf("the loaded configuration binds %q and advertises %q, want bind 0.0.0.0 and advertise_host %q", cfg.Bind, cfg.AdvertiseHost, host)
	}
	cfg.PostgresDSN = os.Getenv("LEGION_E2E_STORE_DSN")
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	cfg.PodUpdateGrace = schedulingGrace
	cfg.WorkerWakesPerMinute = 0
	cfg.ControllerWakeInterval = time.Hour
	cfg.NatsURLs = []string{workflowNATS(t)}
	cfg.LeakCheck, err = liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.OperatorTokenFile, []byte(testOperatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg.DispatchTokenFile != "" {
		if err := os.WriteFile(cfg.DispatchTokenFile, []byte(workflowDispatchToken+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.project, err = claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	r.board = newLiveDispatch(t, cfg.Project)
	boardServer := httptest.NewServer(board(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		recorder := httptest.NewRecorder()
		r.board.ServeHTTP(recorder, req)
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(bytes.ReplaceAll(recorder.Body.Bytes(), []byte(liveRepo), []byte(schedulingRepository.String())))
	})))
	t.Cleanup(boardServer.Close)
	cfg.DispatchURL = boardServer.URL
	r.control = r.serve(http.HandlerFunc(r.serveControl))
	cfg.EnvoyURL = r.serve(http.HandlerFunc(r.serveListener))
	leakURL, err := url.Parse(serveLiveLeakCheck(t))
	if err != nil {
		t.Fatal(err)
	}
	leakProxy := httputil.NewSingleHostReverseProxy(leakURL)
	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/tarball/") {
			leakProxy.ServeHTTP(w, req)
			return
		}
		if strings.HasPrefix(req.URL.Path, "/repos/") && req.Method == http.MethodGet {
			switch rest := strings.TrimPrefix(req.URL.Path, "/repos/"+schedulingRepository.String()); {
			case rest == "/git/ref/heads/master":
				_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/master", "object": map[string]string{"sha": schedulingRepositoryHead}})
			case strings.HasPrefix(rest, "/contents/"):
				w.WriteHeader(http.StatusNotFound)
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"full_name": schedulingRepository.String(), "default_branch": "master"})
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(githubServer.Close)
	r.github, r.cfg = githubServer.URL, cfg
	r.st, err = store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	recordOutboxWrites(t, r.st.Pool())
	for _, statement := range []string{
		`alter table outbox_written add column captured_at timestamptz not null default clock_timestamp(), add column created_at timestamptz`,
		`create or replace function record_outbox_write() returns trigger language plpgsql as $$
			begin insert into outbox_written (id, issue, kind, payload, created_at) values (new.id, new.issue, new.kind, new.payload, new.created_at); return null; end $$`,
	} {
		if _, err := r.st.Pool().Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	putLiveProvidersSecret(ctx, t, cfg, r.logger)
	for issue, roles := range seeds {
		r.board.show(issue, "in_progress")
		var claims []supervise.Claim
		for _, role := range roles {
			token := r.token(issue, role)
			c := supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role,
				State: supervise.StateLaunching, Generation: 1, ServingGeneration: 1,
				BootTokenHash: supervise.HashBootToken("interrupted-" + string(token))}
			switch os.Getenv("LEGION_E2E_CASE") {
			case "main", "records", "nearbound", "unanswered":
				if role == schedulingRoles.C {
					c.State, c.Generation, c.ServingGeneration, c.BootTokenHash = supervise.StateQueued, 0, 0, nil
				}
			}
			claims = append(claims, c)
			writePrompt(t, cfg, token)
		}
		seedWorkflowTree(t, cfg.PostgresDSN, r.project, record.Issue{Key: issue, Project: cfg.Project,
			Repo: schedulingRepository.String(), GitHubRepo: schedulingRepository.String(), DefaultBranch: "master",
			Tree: issue, Title: issue, Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"}, claims...)
	}
	r.boot()
	t.Cleanup(func() {
		if r.rt != nil {
			r.rt.mu.Lock()
			if r.rt.orphan != nil {
				r.rt.orphan.letGo()
			}
			for _, barrier := range r.rt.replacements {
				barrier.letGo()
			}
			r.rt.mu.Unlock()
		}
		cancel()
	})
	return r
}

func (r *schedulingRig) token(issue string, role claim.Role) claim.Token {
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.issues[token] = issue
	r.mu.Unlock()
	return token
}
func (r *schedulingRig) issueOf(token claim.Token) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.issues[token]
}
func (r *schedulingRig) serve(handler http.Handler) string {
	listener, err := net.Listen("tcp", net.JoinHostPort(os.Getenv("LEGION_E2E_STREAM_HOST"), "0"))
	if err != nil {
		r.t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = server.Serve(listener) }()
	r.t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String()
}
func (r *schedulingRig) serveControl(w http.ResponseWriter, req *http.Request) {
	if r.ctx.Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("content-type", "application/json")
	if req.URL.Path == "/answer" {
		var outcome map[string]any
		if json.NewDecoder(req.Body).Decode(&outcome) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		outcome["at"] = time.Now().UTC()
		r.mu.Lock()
		r.answerOutcomes = append(r.answerOutcomes, outcome)
		r.mu.Unlock()
		if outcome["accepted"] != true {
			r.fail("answer-refused/"+fmt.Sprint(outcome["claim"]), "round=%v session=%v status=%v body=%v",
				outcome["round"], outcome["session"], outcome["status"], outcome["body"])
		}
		_, _ = w.Write([]byte(`{}`))
		return
	}
	if req.URL.Path == "/quiet" {
		var quiet struct {
			Session string
		}
		if json.NewDecoder(req.Body).Decode(&quiet) != nil || quiet.Session == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		r.quietSessions[quiet.Session] = true
		r.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
		return
	}
	if req.URL.Path == "/ready" {
		var ready struct {
			Claim   claim.Token
			Session string
		}
		if json.NewDecoder(req.Body).Decode(&ready) != nil {
			w.WriteHeader(400)
			return
		}
		r.listener.holds(string(ready.Claim), ready.Session)
		candidate := r.stored(ready.Claim)
		r.mu.Lock()
		r.candidates[ready.Claim] = candidate
		r.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
		return
	}
	r.mu.Lock()
	plan := r.plans[claim.Token(req.URL.Query().Get("claim"))]
	if req.URL.Query().Get("session") != plan.AnswerSession ||
		req.URL.Query().Get("generation") != strconv.FormatUint(plan.AnswerGeneration, 10) {
		plan.Answer = ""
	}
	plan.Offline = r.agentPostsHeld
	r.mu.Unlock()
	_ = json.NewEncoder(w).Encode(plan)
}
func (r *schedulingRig) serveListener(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/v1/messages/publish" {
		r.listener.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if err != nil {
		w.WriteHeader(400)
		return
	}
	r.mu.Lock()
	held := r.publicationHeld
	r.mu.Unlock()
	if held {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	r.listener.ServeHTTP(recorder, req)
	if recorder.Code == http.StatusOK {
		var publication listenerPublish
		if json.Unmarshal(body, &publication) == nil {
			r.mu.Lock()
			r.publications = append(r.publications, map[string]any{"at": time.Now().UTC(), "topic": publication.Topic,
				"message": publication.Message, "payload": publication.Payload, "dedupeKey": publication.DedupeKey})
			r.mu.Unlock()
		}
	}
	for key, values := range recorder.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(recorder.Code)
	_, _ = w.Write(recorder.Body.Bytes())
}

func (r *schedulingRig) boot() {
	r.d = startDaemonLoggingFor(r.t, r.t, r.cfg, overrides{
		workflowTokens: schedulingTokens{&workflowTokenRecorder{}}, githubAPI: r.github,
		controllerFirstWake: time.Hour,
		sandboxOptions:      func(opts *sandbox.Options) { opts.Agent = schedulingAgent(r.control, api.DaemonAPIVersion()) },
		probe: func(_ context.Context, built runtime.Runtime) (bootprobe.ImageReport, error) {
			if _, ok := built.(*sandbox.Runtime); !ok {
				return bootprobe.ImageReport{}, fmt.Errorf("the image probe stand-in was handed %T, not the *sandbox.Runtime boot built", built)
			}
			r.logger.Info("scheduling proof: the image probe is stood in for; roles run the stub agent and no Oh My Pi")
			fmt.Printf("IMAGE-PROBE-STAND-IN runtime=%T\n", built)
			return bootprobe.ImageReport{}, nil
		},
		wrapRuntime: func(actual runtime.Runtime) runtime.Runtime {
			real, ok := actual.(*sandbox.Runtime)
			if !ok {
				r.t.Fatalf("the actual boot factory returned %T, not *sandbox.Runtime", actual)
			}
			wrapped := &schedulingRuntime{Runtime: actual, real: real, rig: r, drift: map[string]bool{}, unread: map[string]bool{},
				replacements: map[string]*schedulingBarrier{}}
			if r.rt != nil {
				r.rt.mu.Lock()
				wrapped.drift = r.rt.drift
				r.rt.mu.Unlock()
			}
			r.rt = wrapped
			if r.issueReplacer {
				return &schedulingIssueRuntime{wrapped}
			}
			return wrapped
		},
		supervising: func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			r.sup = sup
		},
		holdOutbox: func(row record.OutboxRow) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.launchesHeld && row.Issue == schedulingHoldIssue && row.Kind == record.OutboxKindSupervise {
				var request struct {
					Op string `json:"op"`
				}
				if json.Unmarshal(row.Payload, &request) != nil || request.Op == "start" {
					return true
				}
			}
			return r.publicationHeld && row.Kind == record.OutboxKindUpdateAsk
		},
	}, r.logger)
}

func (r *schedulingRig) fail(name, format string, args ...any) {
	line := name + ": " + fmt.Sprintf(format, args...)
	r.mu.Lock()
	r.failures = append(r.failures, line)
	r.mu.Unlock()
	fmt.Printf("FAIL %s\n", line)
}
func (r *schedulingRig) until(deadline time.Time, predicate func() bool) bool {
	for {
		if predicate() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-r.ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
}
func (r *schedulingRig) require(name string, ok bool, detail string) {
	if !ok {
		r.fail(name, "%s", detail)
	} else {
		fmt.Printf("ok %s\n", name)
	}
}
func (r *schedulingRig) stored(token claim.Token) supervise.Claim {
	c, found, err := r.st.ReadClaim(r.ctx, token)
	if err != nil || !found {
		r.t.Fatalf("read %s: found=%t error=%v", token, found, err)
	}
	return c
}
func (r *schedulingRig) group(issue string) []supervise.Claim {
	claims, err := r.st.IssueClaims(r.ctx, r.project, issue)
	if err != nil {
		r.t.Fatal(err)
	}
	return claims
}
func (r *schedulingRig) tell(token claim.Token, plan schedulingPlan) {
	r.mu.Lock()
	if plan.Answer != "" {
		candidate := r.candidates[token]
		plan.AnswerSession, plan.AnswerGeneration = candidate.Session, candidate.Generation
	}
	r.plans[token] = plan
	r.mu.Unlock()
}

func (r *schedulingRig) quietAgents() {
	var sessions []string
	r.mu.Lock()
	tokens := make([]claim.Token, 0, len(r.issues))
	for token := range r.issues {
		tokens = append(tokens, token)
	}
	r.quietSessions = make(map[string]bool)
	r.agentPostsHeld = true
	r.mu.Unlock()
	for _, token := range tokens {
		c := r.stored(token)
		if supervise.SaidReady(c.State) && c.Locator != nil {
			sessions = append(sessions, c.Session)
		}
	}
	if !r.until(time.Now().Add(time.Minute), func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, session := range sessions {
			if !r.quietSessions[session] {
				return false
			}
		}
		return true
	}) {
		r.t.Fatal("setup: agents did not acknowledge the fixture's planned daemon restart")
	}
}

func (r *schedulingRig) resumeAgentPosts() {
	r.mu.Lock()
	r.agentPostsHeld = false
	r.mu.Unlock()
}
func (r *schedulingRig) ready(token claim.Token, deadline time.Time) bool {
	return r.until(deadline, func() bool {
		c := r.stored(token)
		return supervise.SaidReady(c.State) && c.Locator != nil && c.Locator.Sandbox != nil && !c.LastReady.IsZero()
	})
}

func (r *schedulingRig) startInPod(token claim.Token) {
	machine, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("setup: no machine %s for delayed launch", token)
	}
	go func() {
		if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token, Exempt: true}); err != nil && r.ctx.Err() == nil {
			r.fail("setup-launch/"+string(token), "%v", err)
		}
	}()
}

func (r *schedulingRig) endProcess(token claim.Token) {
	machine, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("setup: no machine %s to end its process", token)
	}
	if err := machine.Handle(r.ctx, supervise.RequestEnd{Claim: token, Reason: "fixture ends its settled session"}); err != nil {
		r.t.Fatal(err)
	}
	if !r.until(time.Now().Add(2*time.Minute), func() bool {
		c := r.stored(token)
		return c.State == supervise.StateQueued && c.Locator == nil
	}) {
		r.t.Fatalf("setup: %s did not become queued without a process", token)
	}
}

func (r *schedulingRig) readyInRound(c supervise.Claim, round string) bool {
	return supervise.SaidReady(c.State) && c.Session != "" && !c.LastReady.IsZero() &&
		c.Locator != nil && c.Locator.Sandbox != nil && supervise.PodRound(c.Locator.Sandbox.PodUID) == round
}
func (r *schedulingRig) open(issue string) (string, time.Time, time.Time) {
	for _, candidate := range r.group(issue) {
		r.mu.Lock()
		r.candidates[candidate.Token] = candidate
		r.mu.Unlock()
	}
	r.rt.mu.Lock()
	r.rt.drift[issue] = true
	r.rt.mu.Unlock()
	var round string
	var opened time.Time
	if !r.until(time.Now().Add(3*time.Minute), func() bool {
		for _, c := range r.group(issue) {
			if c.State == supervise.StateQueued && c.Generation == 0 {
				continue
			}
			if c.UpdateRound == "" || c.UpdateOpenedAt == nil {
				return false
			}
			round = c.UpdateRound
			if opened.IsZero() || c.UpdateOpenedAt.Before(opened) {
				opened = *c.UpdateOpenedAt
			}
		}
		return round != ""
	}) {
		r.t.Fatalf("setup: no round over %s through daemon startup scheduling", issue)
	}
	bound := opened.Add(schedulingGrace)
	fmt.Printf("ROUND issue=%s round=%s opened=%s effectiveBound=%s\n", issue, round, opened.Format(time.RFC3339Nano), bound.Format(time.RFC3339Nano))
	return round, opened, bound
}
func (r *schedulingRig) selectClaim(token claim.Token, round string, opened, bound time.Time) map[string]any {
	c := r.stored(token)
	r.mu.Lock()
	candidate, selected := r.candidates[token]
	r.mu.Unlock()
	pod := ""
	if c.Locator != nil && c.Locator.Sandbox != nil {
		pod = c.Locator.Sandbox.PodUID
	}
	row := map[string]any{"id": string(token) + "/" + c.Session, "issue": c.Issue, "role": c.Role, "claim": string(token),
		"session": c.Session, "state": string(c.State), "pod": pod, "round": round, "openedAt": opened,
		"lastReady": c.LastReady, "effectiveBound": bound, "snapshotAt": time.Now().UTC(), "selectedBeforeEvents": true,
		"eligibilityKnown": selected && candidate.Session == c.Session && r.readyInRound(c, round), "eligible": true, "clockKnown": true,
		"alreadyDelivered": candidate.UpdateRound == round && candidate.UpdateTaskedAt != nil,
		"alreadyAnswered":  candidate.UpdateRound == round && candidate.UpdateSignalledAt != nil}
	r.selected = append(r.selected, row)
	r.snapshot(c.Issue)
	return row
}
func (r *schedulingRig) snapshot(issue string) {
	for _, c := range r.group(issue) {
		pod := ""
		if c.Locator != nil && c.Locator.Sandbox != nil {
			pod = c.Locator.Sandbox.PodUID
		}
		r.snapshots = append(r.snapshots, map[string]any{"at": time.Now().UTC(), "claim": c.Token, "issue": c.Issue, "role": c.Role,
			"generation": c.Generation, "incarnation": func() string {
				if c.Locator != nil {
					return c.Locator.Incarnation
				}
				return ""
			}(),
			"state": c.State, "session": c.Session, "pod": pod, "round": c.UpdateRound, "openedAt": c.UpdateOpenedAt,
			"lastReady": c.LastReady, "deliveredAt": c.UpdateTaskedAt, "answeredAt": c.UpdateSignalledAt,
			"lastTurnStart": c.LastTurnStart, "lastTurnEnd": c.LastTurnEnd, "activityAt": c.ActivityAt,
			"backgroundRunning": c.ActivityBackground})
	}
}
func (r *schedulingRig) logLines(message, round string) []map[string]any {
	var found []map[string]any
	for _, line := range loggedLines(r.t, r.log.String(), message) {
		if round == "" || line["round"] == round {
			found = append(found, line)
		}
	}
	return found
}

func (r *schedulingRig) schedulerLines(message, round string) []map[string]any {
	return slices.DeleteFunc(r.logLines(message, round), func(line map[string]any) bool { return line["atLaunch"] == true })
}

func schedulingLineTime(line map[string]any, key string) (time.Time, bool) {
	s, ok := line[key].(string)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func sameSchedulingTime(live, stored time.Time) bool {
	return live.Truncate(time.Microsecond).Equal(stored.Truncate(time.Microsecond))
}

func (r *schedulingRig) askRows(issue, round string, role claim.Role) []map[string]any {
	rows, err := r.st.Pool().Query(r.ctx, `select id::text,captured_at,created_at,payload from outbox_written where issue=$1 and kind='update_ask' and payload->>'round'=$2 and payload->>'role'=$3 order by id`, issue, round, string(role))
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id string
		var at, created time.Time
		var payload []byte
		if err := rows.Scan(&id, &at, &created, &payload); err != nil {
			r.t.Fatal(err)
		}
		result = append(result, map[string]any{"rowId": id, "rowAt": at, "rowCreatedAt": created, "payload": json.RawMessage(payload)})
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return result
}
func (r *schedulingRig) checkAsk(row map[string]any, waitBy time.Time) {
	token := claim.Token(row["claim"].(string))
	round := row["round"].(string)
	issue := row["issue"].(string)
	role := row["role"].(claim.Role)
	deadline := row["openedAt"].(time.Time)
	if ready := row["lastReady"].(time.Time); ready.After(deadline) {
		deadline = ready
	}
	deadline = deadline.Add(schedulingLimit)
	r.until(waitBy, func() bool { return len(r.askRows(issue, round, role)) > 0 && r.stored(token).UpdateTaskedAt != nil })
	r.require("round-member/"+string(token), r.stored(token).UpdateRound == round, "ready claim in the round's pod must record the open round")
	rows := r.askRows(issue, round, role)
	r.require("ask-row/"+string(token), len(rows) == 1, fmt.Sprintf("exactly one committed ask required; got %d", len(rows)))
	var enqueues []map[string]any
	for _, written := range rows {
		at := written["rowAt"].(time.Time)
		r.require("ask-deadline/"+string(token), !at.After(deadline), fmt.Sprintf("enqueue %s after deadline %s", at, deadline))
		for _, line := range r.logLines(schedulingEnqueueLog, round) {
			if line["claim"] != string(token) {
				continue
			}
			loggedAt, dated := schedulingLineTime(line, "enqueuedAt")
			opened, openOK := schedulingLineTime(line, "roundOpenedAt")
			ready, readyOK := schedulingLineTime(line, "lastReady")
			r.require("enqueue-fields/"+string(token), line["issue"] == issue && line["pod"] == row["pod"] && line["role"] == string(role) && line["session"] == row["session"] && dated && openOK && readyOK &&
				sameSchedulingTime(opened, row["openedAt"].(time.Time)) && sameSchedulingTime(ready, row["lastReady"].(time.Time)) && loggedAt.Sub(at).Abs() <= 2*time.Second,
				"enqueue identity/times must match independent snapshot and committed row")
			enqueues = append(enqueues, map[string]any{"claim": string(token), "session": line["session"], "round": round,
				"enqueuedAt": line["enqueuedAt"], "roundOpenedAt": line["roundOpenedAt"], "lastReady": line["lastReady"],
				"rowAt": at, "rowId": written["rowId"]})
		}
	}
	r.require("enqueue-log/"+string(token), len(enqueues) == 1, "one matching structured production enqueue line required")
	row["enqueues"] = enqueues
	asks := map[string]string{}
	for _, written := range rows {
		asks[written["rowId"].(string)] = strconv.FormatInt(written["rowCreatedAt"].(time.Time).UnixMicro(), 10)
	}
	topic := notify.RoleTopicPrefix + string(token)
	var pubs []map[string]any
	correct := 0
	r.mu.Lock()
	for _, pub := range r.publications {
		key, _ := pub["dedupeKey"].(string)
		if !namesAskRow(key, string(token), asks) {
			continue
		}
		published := ""
		if strings.Contains(pub["message"].(string), round) || strings.Contains(pub["payload"].(string), round) {
			published = round
		}
		if pub["topic"] == topic && published == round {
			correct++
		}
		pubs = append(pubs, map[string]any{"topic": pub["topic"], "at": pub["at"], "round": published})
	}
	r.mu.Unlock()
	row["publications"] = pubs
	r.require("publication/"+string(token), len(pubs) == 1 && correct == 1,
		fmt.Sprintf("one ask publication, to the correct role topic and round, required; got %d, %d of them to that topic and round", len(pubs), correct))
}

func schedulingTurnSettled(current, working supervise.Claim) bool {
	return working.State == supervise.StateWorking && !working.LastTurnStart.IsZero() &&
		current.Session == working.Session && current.Generation == working.Generation &&
		current.State != supervise.StateWorking && sameSchedulingTime(current.LastTurnStart, working.LastTurnStart) &&
		!current.LastTurnEnd.Before(working.LastTurnStart) && !current.ActivityAt.Before(current.LastTurnEnd) &&
		claim.ReadSessionWork(current.ActivityAt, current.LastTurnStart, current.ActivityBackground) == claim.WorkSettled
}
func (r *schedulingRig) settled(issue string, round string, unanswered claim.Token) bool {
	count := 0
	for _, c := range r.group(issue) {
		if c.PassedOverByRound() {
			continue
		}
		if c.UpdateRound != round || c.State == supervise.StateWorking || c.Locator == nil ||
			claim.ReadSessionWork(c.ActivityAt, c.LastTurnStart, c.ActivityBackground) != claim.WorkSettled {
			return false
		}
		if c.UpdateSignalledAt == nil {
			count++
			if c.Token != unanswered {
				return false
			}
		}
	}
	return (unanswered == "" && count == 0) || (unanswered != "" && count == 1)
}
func (r *schedulingRig) newRoundRow(issue, round string, opened, bound time.Time) map[string]any {
	row := map[string]any{"id": round, "issue": issue, "round": round, "openedAt": opened, "effectiveBound": bound,
		"clockKnown": true, "holdKnown": true, "selectedBeforeEvents": true, "holds": []map[string]any{}, "decisions": []map[string]any{}, "completions": []map[string]any{}, "launches": []map[string]any{}}
	r.rounds = append(r.rounds, row)
	return row
}
func (r *schedulingRig) decide(row map[string]any, earliest, deadline time.Time) {
	round := row["round"].(string)
	r.until(deadline, func() bool { return len(r.schedulerLines(schedulingDecisionLog, round)) > 0 })
	lines := r.schedulerLines(schedulingDecisionLog, round)
	row["decisions"] = lines
	r.require("decision/"+row["issue"].(string), len(lines) > 0, "no scheduling decision by "+deadline.Format(time.RFC3339Nano))
	for _, line := range lines {
		at, ok := schedulingLineTime(line, "decidedAt")
		bound, boundOK := schedulingLineTime(line, "effectiveBound")
		opened, openedOK := schedulingLineTime(line, "roundOpenedAt")
		r.require("decision-time/"+round, ok && boundOK && openedOK && sameSchedulingTime(opened, row["openedAt"].(time.Time)) &&
			sameSchedulingTime(bound, row["effectiveBound"].(time.Time)) && !at.Before(earliest) && !at.After(deadline),
			"decision must carry its own time, opening and the independent effective bound")
	}
}
func (r *schedulingRig) calls(issue string) []schedulingCall {
	var result []schedulingCall
	for _, call := range r.rt.observations() {
		if call.Issue == issue && call.Method != "Spawn" && call.Method != "Resume" {
			result = append(result, call)
		}
	}
	return result
}
func (r *schedulingRig) finish() {
	r.t.Helper()
	for _, row := range r.selected {
		written := r.askRows(row["issue"].(string), row["round"].(string), row["role"].(claim.Role))
		row["committedRows"] = written
		r.require("final-ask-count/"+row["claim"].(string), len(written) == 1, "the full committed ask history must contain exactly one row for this role and round")
		encoded, _ := json.Marshal(row)
		fmt.Printf("CLAIM-TIMES %s\n", encoded)
	}
	for _, row := range r.rounds {
		r.fillRound(row)
		encoded, _ := json.Marshal(row)
		fmt.Printf("DECISION-TIMES %s\n", encoded)
	}
	for _, snapshot := range r.snapshots {
		encoded, _ := json.Marshal(snapshot)
		fmt.Printf("CLAIM-STATE %s\n", encoded)
	}
	r.mu.Lock()
	failed := slices.Clone(r.failures)
	answers := slices.Clone(r.answerOutcomes)
	r.mu.Unlock()
	bundle := map[string]any{"schema": 1, "source": "fixture", "observedAt": time.Now().UTC(), "observationStarted": r.started,
		"clockKnown": true, "provenance": map[string]any{
			"arm": os.Getenv("LEGION_E2E_ARM"), "variant": os.Getenv("LEGION_E2E_CASE"),
			"revision": os.Getenv("LEGION_E2E_REVISION"), "image": os.Getenv("LEGION_E2E_IMAGE"), "configuration": api.SettingsOf(r.cfg)},
		"claims": r.selected, "rounds": r.rounds, "slowSteps": r.slowSteps, "snapshots": r.snapshots, "runtimeCalls": r.rt.observations(), "failures": failed}
	bundle["answerOutcomes"] = answers
	for _, key := range []string{"claims", "rounds", "slowSteps", "snapshots"} {
		if bundle[key] == nil {
			bundle[key] = []any{}
		}
	}
	body, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.work, "cohort.json"), body, 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.work, "daemon.jsonl"), []byte(r.log.String()), 0o600); err != nil {
		r.t.Fatal(err)
	}
	fmt.Println("OBSERVATIONS-COMPLETE")
	for _, failure := range failed {
		r.t.Error(failure)
	}
}

func (r *schedulingRig) fillRound(row map[string]any) {
	round, issue := row["round"].(string), row["issue"].(string)
	decisions := r.schedulerLines(schedulingDecisionLog, round)
	row["decisions"] = decisions
	r.recordCompletions(row)
	var decided []time.Time
	for _, line := range decisions {
		if at, ok := schedulingLineTime(line, "decidedAt"); ok {
			decided = append(decided, at)
		}
	}
	slices.SortFunc(decided, time.Time.Compare)
	holds, _ := row["holds"].([]map[string]any)
	bound, _ := row["effectiveBound"].(time.Time)
	calls := r.replacementCalls(issue)
	var finishes []map[string]any
	for _, line := range r.logLines(schedulingFinishLog, "") {
		if line["issue"] == issue {
			finishes = append(finishes, line)
		}
	}
	for _, line := range r.schedulerLines(schedulingOperationLog, round) {
		started, a := schedulingLineTime(line, "startedAt")
		completed, b := schedulingLineTime(line, "completedAt")
		next := slices.IndexFunc(decided, completed.Before)
		if !a || !b || next < 0 {
			continue
		}
		var first time.Time
		for _, call := range calls {
			if !call.Started.Before(started) && !call.Started.After(completed) && (first.IsZero() || call.Started.Before(first)) {
				first = call.Started
			}
		}
		if first.IsZero() {
			continue
		}
		end := completed
		for _, finish := range finishes {
			from, c := schedulingLineTime(finish, "startedAt")
			to, d := schedulingLineTime(finish, "completedAt")
			if c && d && !from.Before(completed) && to.Before(decided[next]) && to.After(end) {
				end = to
			}
		}
		holds = append(holds, map[string]any{"kind": "replacement-operation", "startedAt": first, "endedAt": end,
			"evidence": fmt.Sprintf("operation %v: its first runtime replacement call, to its operation line's completedAt or the last finish of its standing record before the next decision", line["operation"])})
		if cleared, _ := row["lastHoldClearedAt"].(time.Time); end.After(bound) && end.After(cleared) {
			row["lastHoldClearedAt"] = end
		}
	}
	row["holds"] = holds
}

func (r *schedulingRig) assertPod(token claim.Token) {
	c := r.stored(token)
	if c.Locator == nil || c.Locator.Sandbox == nil {
		r.t.Fatal("setup: claim records no real pod")
	}
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		r.t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		r.t.Fatal(err)
	}
	pods, err := client.CoreV1().Pods(r.cfg.Runtime.Kubernetes.Namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, pod := range pods.Items {
		if string(pod.UID) == c.Locator.Sandbox.PodUID {
			if pod.Spec.RuntimeClassName == nil || *pod.Spec.RuntimeClassName != "gvisor" {
				r.t.Fatal("setup: issue pod is not under gVisor")
			}
			fmt.Printf("SANDBOX-POD issue=%s pod=%s uid=%s runtime=gvisor\n", c.Issue, pod.Name, pod.UID)
			return
		}
	}
	r.t.Fatal("setup: the API server holds no pod with the claim's UID")
}
