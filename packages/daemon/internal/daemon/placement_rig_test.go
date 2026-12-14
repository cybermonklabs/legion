package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type transitionConfirmation struct {
	returning bool
	since     time.Time
}
type transitionBoard struct {
	mu            sync.Mutex
	state         dispatch.Privacy
	confirmed     []transitionConfirmation
	refusal       string
	beforeConfirm func(bool) error
}

func (b *transitionBoard) set(state dispatch.PrivacyState, since *time.Time, fenced bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := dispatch.Privacy{Project: "LEGION", State: state, Confirmations: []dispatch.PrivacyConfirmation{}, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{}}
	if state == dispatch.PrivacyClosing {
		p.ClosingSince = since
		if fenced {
			p.Confirmations = append(p.Confirmations, dispatch.PrivacyConfirmation{Stopper: "store-fence", ClosingSince: *since, ConfirmedAt: time.Now()})
		}
	} else if state == dispatch.PrivacyPublic {
		p.PublicSince = since
		if since != nil && b.state.State == dispatch.PrivacyPublic && b.state.PublicSince != nil && b.state.PublicSince.Equal(*since) {
			for _, proof := range b.state.ReturnConfirmations {
				if proof.Stopper == "daemon" && proof.PublicSince.Equal(*since) {
					p.ReturnConfirmations = append(p.ReturnConfirmations, proof)
				}
			}
		}
		if since != nil && fenced {
			p.ReturnConfirmations = append(p.ReturnConfirmations, dispatch.PrivacyReturnConfirmation{Stopper: "store-fence", PublicSince: *since, ConfirmedAt: time.Now()})
		}
	}
	b.state = p
}
func (b *transitionBoard) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if req.Header.Get("Authorization") != "Bearer own-daemon" {
		w.WriteHeader(401)
		return
	}
	if req.Method == http.MethodGet && req.URL.Path == "/api/v2/projects/LEGION/privacy" {
		_ = json.NewEncoder(w).Encode(b.state)
		return
	}
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v2/issues/") && req.URL.Query().Get("exclude") == "artifacts" {
		key := strings.TrimPrefix(req.URL.Path, "/api/v2/issues/")
		_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": "LEGION", "title": "placement work", "status": "in_progress", "labels": []string{}, "last_seq": 1, "resolved_repo": podUpdateRepo})
		return
	}
	returning := strings.HasSuffix(req.URL.Path, "/privacy/return-confirmations/daemon")
	if req.Method != http.MethodPut || (!returning && !strings.HasSuffix(req.URL.Path, "/privacy/confirmations/daemon")) {
		w.WriteHeader(404)
		return
	}
	var body struct {
		ClosingSince *time.Time `json:"closing_since"`
		PublicSince  *time.Time `json:"public_since"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		w.WriteHeader(400)
		return
	}
	want, got := b.state.ClosingSince, body.ClosingSince
	if returning {
		want, got = b.state.PublicSince, body.PublicSince
	}
	if want == nil || got == nil || !want.Equal(*got) {
		w.WriteHeader(409)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "CLOSING_STATE_CHANGED"})
		return
	}
	if b.refusal != "" {
		w.WriteHeader(403)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": b.refusal})
		return
	}
	if b.beforeConfirm != nil {
		if err := b.beforeConfirm(returning); err != nil {
			w.WriteHeader(409)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "WRITER_REMAINS"})
			return
		}
	}
	b.confirmed = append(b.confirmed, transitionConfirmation{returning, *got})
	if returning {
		b.state.ReturnConfirmations = append(b.state.ReturnConfirmations, dispatch.PrivacyReturnConfirmation{Stopper: "daemon", PublicSince: *got, ConfirmedAt: time.Now()})
	} else {
		b.state.Confirmations = append(b.state.Confirmations, dispatch.PrivacyConfirmation{Stopper: "daemon", ClosingSince: *got, ConfirmedAt: time.Now()})
	}
	w.WriteHeader(200)
}
func (b *transitionBoard) confirmations() []transitionConfirmation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]transitionConfirmation(nil), b.confirmed...)
}

// Before a round attaches its records, this fixture has no issue records or merged heads.
type transitionStore struct {
	mu      sync.Mutex
	records sandbox.Store
}

func (*transitionStore) TreeLive(context.Context, string, string) (bool, error) { return true, nil }
func (*transitionStore) IssueRunsElsewhere(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (*transitionStore) IssueSandboxHome(_ context.Context, _ string, issue string) (string, error) {
	return issue, nil
}
func (*transitionStore) ClaimUnretired(context.Context, claim.Token) (bool, error) { return true, nil }
func (s *transitionStore) IssueClaims(ctx context.Context, project, issue string) ([]supervise.Claim, error) {
	s.mu.Lock()
	records := s.records
	s.mu.Unlock()
	return records.IssueClaims(ctx, project, issue)
}
func (s *transitionStore) IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error) {
	s.mu.Lock()
	records := s.records
	s.mu.Unlock()
	return records.IssuesClaims(ctx, project, issues)
}
func (s *transitionStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	records := s.records
	s.mu.Unlock()
	return records.ReadClaim(ctx, token)
}
func (s *transitionStore) MergedHeads(ctx context.Context, project, issue string) ([]string, error) {
	s.mu.Lock()
	records := s.records
	s.mu.Unlock()
	return records.MergedHeads(ctx, project, issue)
}
func (*transitionStore) PlanAgents(context.Context, string, string) (map[claim.Agent]claim.Role, error) {
	return nil, nil
}

type transitionRig struct {
	t                       *testing.T
	ctx                     context.Context
	cancel                  context.CancelFunc
	cfg                     config.Config
	api                     *issueSandboxAPI
	board                   *transitionBoard
	client                  *dispatch.HTTPClient
	gate                    *privacy.Gate
	runtime                 *sandbox.Runtime
	publicPods, privatePods *idleRigPods
	listener                *stream.Listener
	mu                      sync.Mutex
	dirs                    map[string]string
	probes                  map[string]privacy.Login
	secretWrites            [][]byte
	options                 sandbox.Options
	prompt                  runtime.PromptParts
	store                   *transitionStore
	conns                   *fake.Conns
}

func transitionPrompt(t *testing.T) runtime.PromptParts {
	t.Helper()
	path := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(path, []byte("You are the placement test role.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return runtime.PromptParts{RolePromptPaths: []string{path}, Addressing: "placement sentinel brief"}
}

func newTransitionRig(t *testing.T, state dispatch.PrivacyState, since *time.Time, fenced bool, edit ...func(*sandbox.Options)) *transitionRig {
	t.Helper()
	board := &transitionBoard{}
	board.set(state, since, fenced)
	r := newPlacementRig(t, "LEGION", board, edit...)
	r.board = board
	board.beforeConfirm = func(returning bool) error {
		old := privacy.LoginPublic
		if returning {
			old = privacy.LoginPrivate
		}
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		for _, resource := range []string{"sandboxes", "pods"} {
			for _, object := range r.api.objects[resource] {
				login := transitionObjectLogin(t, object)
				if login == old || login == privacy.LoginUnknown {
					t.Errorf("daemon confirmed while an API-server %s object retained its %s login", resource, login)
					return fmt.Errorf("old or unknown login remains")
				}
			}
		}
		return nil
	}
	if state == dispatch.PrivacyPublic && since != nil && fenced {
		empty, err := r.runtime.PlacementEmpty(r.ctx, true, func(ctx context.Context) error {
			return r.client.ConfirmReturn(ctx, "LEGION", *since)
		})
		if err != nil || !empty {
			t.Fatalf("confirm the initial empty return: empty=%t error=%v", empty, err)
		}
		r.gate.Refresh(r.ctx)
	}
	return r
}

func newPlacementRig(t *testing.T, project string, board http.Handler, edit ...func(*sandbox.Options)) *transitionRig {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	r := &transitionRig{t: t, ctx: ctx, cancel: cancel, api: newIssueSandboxAPI(), dirs: map[string]string{}, prompt: transitionPrompt(t), store: &transitionStore{records: liveTrees{}}, conns: fake.NewConns()}
	t.Cleanup(cancel)
	dispatchServer := httptest.NewServer(board)
	t.Cleanup(dispatchServer.Close)
	r.client = dispatch.New(dispatchServer.URL, dispatch.BearerTransport("own-daemon", dispatchServer.Client().Transport))
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", nil, stream.Options{RPCTimeout: time.Minute, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/secrets") && (req.Method == http.MethodPost || req.Method == http.MethodPut || req.Method == http.MethodPatch) {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Errorf("record the Secret write: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			req.Body.Close()
			req.Body = io.NopCloser(bytes.NewReader(body))
			r.mu.Lock()
			r.secretWrites = append(r.secretWrites, body)
			r.mu.Unlock()
		}
		r.api.ServeHTTP(w, req)
	}))
	t.Cleanup(apiServer.Close)
	apiURL := apiServer.URL
	r.api.url = apiURL
	r.cfg = kubernetesConfig(t, apiURL)
	r.listener = listener
	r.cfg.Project = "LEGION"
	r.cfg.DispatchTokenBroker = true
	r.cfg.Runtime.Kubernetes.PrivateSessionDSNClass = "private-login"
	r.cfg.Runtime.Kubernetes.PrivateSessionDSNFile = "/daemon/private/OMP_SESSION_SQL_DSN"
	p := newIdleRigPods(t, func(string, string) (string, bool, bool) { return listener.Addr(), false, true }, ompsessions.Database{}, nil)
	q := newIdleRigPods(t, func(string, string) (string, bool, bool) { return listener.Addr(), false, true }, ompsessions.Database{}, nil)
	r.publicPods, r.privatePods = p, q
	podsFor := func(pod string) *idleRigPods {
		object := r.api.sandbox(pod)
		if object != nil && transitionObjectLogin(t, object) == privacy.LoginPrivate {
			return q
		}
		return p
	}
	r.api.onSecret = func(pod, slot string, data map[string][]byte) { podsFor(pod).project(pod, slot, data) }
	recordProbe := func(pod string) {
		_, name := kubeObjectIdentity(pod)
		if !strings.HasPrefix(name, "legion-probe-") {
			return
		}
		r.api.mu.Lock()
		object := r.api.objects["pods"][pod]
		if object != nil {
			object = kubeClone(object)
		}
		r.api.mu.Unlock()
		if object == nil {
			return
		}
		login := transitionObjectLogin(t, object)
		r.mu.Lock()
		if r.probes == nil {
			r.probes = map[string]privacy.Login{}
		}
		r.probes[pod] = login
		r.mu.Unlock()
	}
	r.api.onPodGone = func(pod string) { recordProbe(pod); p.podGone(pod); q.podGone(pod) }
	r.api.onPodReady = func(pod, uid string, roles map[string]string) {
		recordProbe(pod)
		podsFor(pod).podReady(pod, uid, roles, func(role, dir string, _ *idleRigPodProcesses) { r.mu.Lock(); r.dirs[pod+"/"+role] = dir; r.mu.Unlock() })
	}
	opts := issueSandboxOptions(t, r.store, quietLogger())
	opts.BootTimeout, opts.SlowCommandTimeout = testwait.Remaining(t), testwait.Remaining(t)
	opts.Conns, opts.StreamURL = r.conns, listener.Addr()
	opts.Pod.ServiceAccount, opts.Pod.ControllerServiceAccount = "public-worker", "public-controller"
	opts.ProviderKeys = map[string]string{"OPENAI_API_KEY": "GATEWAY_KEY"}
	opts.PlacementLock = &sync.RWMutex{}
	opts.PrivateSessionDSNClass = r.cfg.Runtime.Kubernetes.PrivateSessionDSNClass
	opts.GitHubRefreshInterval = time.Hour
	opts.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := opts.RoleApps.Of(ctx, issue, role)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		owner := strings.ToLower(repo.Owner())
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: ghconfig.Render("ghs_placement_"+string(app), string(app), time.Now().Add(time.Hour))}}, nil
	})
	opts.ControllerCredential = func(_ context.Context, owner string) (ghconfig.Bundle, error) {
		if owner == "" {
			owner = "acme"
		}
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: ghconfig.Render("ghs_placement_review", "review", time.Now().Add(time.Hour))}}, nil
	}
	// A pod's credential directory is its repository owner's, as GitHubBundles names it, and the
	// controller's, which works no repository, is ControllerCredential's default owner.
	opts.GitHubDirs = func(repo ghrepo.Repository, _ []appauth.AppRole) []string {
		if repo.IsZero() {
			return []string{"acme"}
		}
		return []string{strings.ToLower(repo.Owner())}
	}
	tools := t.TempDir()
	opts.Tools.Legion = filepath.Join(tools, "legion")
	if err := execfile.Write(opts.Tools.Legion, []byte("#!/bin/sh\nif [ -n \"$PLACEMENT_TEST_ENV_FILE\" ]; then printf '%s\\n' \"$OMP_SESSION_SQL_DSN_FILE\" > \"$PLACEMENT_TEST_ENV_FILE\"; printf '%s\\n%s\\n' \"$ENVOY_TOKEN\" \"$ENVOY_TOKEN_FILE\" > \"$PLACEMENT_TEST_ENV_FILE.bearer\"; fi\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts.Agent = []string{"/bin/true"}
	for _, configure := range edit {
		configure(&opts)
	}
	r.gate = privacy.New(project, r.client, privacy.Options{PrivateLoginConfigured: opts.PrivateSessionDSNClass != "", Log: opts.Log})
	if read := r.gate.Refresh(ctx); read.Err != nil {
		t.Fatal(read.Err)
	}
	opts.Privacy = r.gate
	r.options = opts
	r.runtime, err = sandbox.New(ctx, sandboxRESTConfig(apiURL), opts)
	if err != nil {
		t.Fatal(err)
	}
	listener.SetLauncherResolver(r.runtime.LauncherResolver())
	r.api.run(t)
	t.Cleanup(func() { cancel(); p.stopAll(); q.stopAll(); r.api.requireServed(t) })
	return r
}
func (r *transitionRig) set(state dispatch.PrivacyState, since *time.Time, fenced bool) {
	r.t.Helper()
	r.board.set(state, since, fenced)
	r.pollPrivacy()
}
func (r *transitionRig) spec(role claim.Role, generation uint64) runtime.SpawnSpec {
	token := claim.Token("legion-legion-legion-484-" + string(role))
	if role == claim.RoleController {
		token = claim.Token("legion-legion-controller")
	}
	spec := runtime.SpawnSpec{Claim: token, Project: "legion", Issue: podUpdateIssue, Tree: podUpdateIssue, Role: role, Generation: generation, BootToken: fmt.Sprintf("boot-%s-%d", role, generation), Repository: ghrepo.MustParse(podUpdateRepo), DefaultBranch: "main", Prompt: r.prompt, Secrets: map[string]string{"ENVOY_TOKEN": "shared-envoy-sentinel", "NATS_NKEY_SEED": "shared-seed-sentinel"}}
	spec.Env = map[string]string{"PLACEMENT_TEST_ENV_FILE": filepath.Join(filepath.Dir(r.options.Tools.Legion), fmt.Sprintf("env-%s-%d", role, generation))}
	if role == claim.RoleController {
		spec.Issue, spec.Tree = "", ""
		spec.Repository = ghrepo.Repository{}
		spec.DefaultBranch = ""
	}
	return spec
}

// A failed spawn cannot reach an API or launcher barrier. Watch its result too, so a fixture
// refusal reports its cause instead of waiting for the test binary's deadline.
func (r *transitionRig) awaitSpawnStep(what string, step <-chan struct{}, result <-chan error) {
	r.t.Helper()
	select {
	case <-step:
	case err := <-result:
		r.t.Fatalf("spawn ended before %s: %v\npublic launcher: %s\nprivate launcher: %s", what, err, r.publicPods.log(), r.privatePods.log())
	case <-r.ctx.Done():
		r.t.Fatalf("waiting for %s: %v", what, r.ctx.Err())
	}
}

func (r *transitionRig) sessionPointer(role claim.Role, generation uint64) string {
	r.t.Helper()
	path := r.spec(role, generation).Env["PLACEMENT_TEST_ENV_FILE"]
	var body []byte
	testwait.Eventually(r.t, "the real child to report its session-store pointer", func() bool { var err error; body, err = os.ReadFile(path); return err == nil })
	return strings.TrimSpace(string(body))
}
func (r *transitionRig) launch(role claim.Role, generation uint64) runtime.Locator {
	r.t.Helper()
	loc, err := r.runtime.Spawn(r.ctx, r.spec(role, generation))
	if err != nil {
		r.t.Fatalf("launch %s: %v\npublic launcher: %s\nprivate launcher: %s", role, err, r.publicPods.log(), r.privatePods.log())
	}
	return loc
}
func (r *transitionRig) key(loc runtime.Locator) string {
	return kubeObjectKey(loc.Sandbox.Namespace, loc.Sandbox.Name)
}
func (r *transitionRig) round(loc runtime.Locator) *podUpdateRig {
	r.t.Helper()
	role := readyWorker(claim.RoleReviewer)
	role.locator = &loc
	role.pod = loc.Sandbox.PodUID
	got := newPodUpdateRigWith(r.t, podUpdateRigOptions{runtime: r.runtime, taskHold: privacyTaskHold(r.gate, r.runtime)}, role)
	// Deletion waits otherwise hide whether the round kept or replaced its pod.
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("placement round supervision log:\n%s", got.logs.String())
		}
	})
	got.s.cfg.Runtime, got.s.cfg.DispatchTokenBroker = r.cfg.Runtime, true
	got.s.plan.privacy = r.gate
	// The shim double must answer from the same workspace the real launcher reads, or the round
	// would either remain unreadable or mistake an unconfigured answer for a clean workspace.
	r.store.mu.Lock()
	r.store.records = got.st
	r.store.mu.Unlock()
	got.workers[claim.RoleReviewer].SetWorkspaceWork(r.readWork())
	r.conns.Register(loc.Claim, got.workers[claim.RoleReviewer])
	if work, err := readWithMergedHeads(r.ctx, r.store, r.options.Project, podUpdateIssue, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.runtime.WorkspaceWork(r.ctx, podUpdateIssue, loc.Claim, heads)
	}); err != nil || work.HoldsWork() {
		r.t.Fatalf("placement round requires a readable clean workspace: work=%+v error=%v", work, err)
	}
	return got
}

// Git work between rounds can outlast the fixture's last privacy read.
func (r *transitionRig) askAndEnd(round *podUpdateRig, loc runtime.Locator) {
	r.t.Helper()
	r.pollPrivacy()
	id := supervise.PodRound(loc.Sandbox.PodUID)
	round.tick()
	round.awaitRound(claim.RoleReviewer, id)
	round.awaitAsked(claim.RoleReviewer, id)
	r.endRound(round, "the placement round to end")
}

// Replacing the pod leaves a suspended Sandbox for the privacy-read loop to drain.
func (r *transitionRig) endRound(round *podUpdateRig, what string) {
	r.t.Helper()
	round.clockAt(round.clock.Now().Add(2 * podUpdateGrace))
	round.tick()
	round.awaitClaim(claim.RoleReviewer, what, func(c supervise.Claim) bool { return c.UpdateRound == "" })
	r.pollPrivacy()
}

// The rig drives reads explicitly instead of starting the daemon's wall-clock poller.
func (r *transitionRig) pollPrivacy() {
	r.t.Helper()
	if read := r.gate.Refresh(r.ctx); read.Err != nil {
		r.t.Fatal(read.Err)
	}
}
func (r *transitionRig) readWork() runtime.WorkspaceWork {
	r.t.Helper()
	work, err := readWithMergedHeads(r.ctx, r.store, r.options.Project, podUpdateIssue, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.runtime.PodWorkspaceWork(r.ctx, podUpdateIssue, false, heads)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return work
}
func (r *transitionRig) workspace(private bool) string {
	if private {
		return r.privatePods.workspace
	}
	return r.publicPods.workspace
}
func (r *transitionRig) dirty(private bool) fixturegit.Runner {
	r.t.Helper()
	dir := r.workspace(private)
	run := fixturegit.Isolated(r.t, r.t.TempDir())
	remote := filepath.Join(r.t.TempDir(), "origin.git")
	run.Run(filepath.Dir(remote), fixturegit.InitBare(remote, "main")...)
	run.Run(dir, "jj", "git", "remote", "add", "origin", remote)
	if err := os.WriteFile(filepath.Join(dir, "unpublished.txt"), []byte("work that must survive the fence\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	run.Run(dir, "jj", "describe", "-m", "kept placement work")
	run.Run(dir, "jj", "bookmark", "create", "kept", "-r", "@")
	return run
}
func (r *transitionRig) push(run fixturegit.Runner, private bool) {
	r.t.Helper()
	dir := r.workspace(private)
	run.Run(dir, "jj", "git", "push", "--bookmark", "kept")
	run.Run(dir, "jj", "new")
}

func transitionObjectLogin(t *testing.T, object map[string]any) privacy.Login {
	t.Helper()
	template := transitionObjectTemplate(t, object)
	for _, volume := range template.Spec.Volumes {
		if volume.Name == "private-session-dsn" && volume.CSI != nil {
			return privacy.LoginPrivate
		}
		if volume.Secret != nil {
			for _, item := range volume.Secret.Items {
				if item.Path == ompsessions.DSNFileName {
					return privacy.LoginPublic
				}
			}
		}
	}
	for _, container := range template.Spec.Containers {
		for _, arg := range container.Command {
			if arg == "--session-instance" || strings.HasPrefix(arg, "--session-instance=") {
				return privacy.LoginPublic
			}
		}
		if len(container.Command) > 2 && container.Command[1] == "workspace-init" && container.Command[2] == "cache" {
			return privacy.LoginNone
		}
	}
	return privacy.LoginUnknown
}

func transitionObjectTemplate(t *testing.T, object map[string]any) corev1.PodTemplateSpec {
	t.Helper()
	if object == nil {
		t.Fatal("the API holds no pod or Sandbox template")
	}
	input := object
	if template, ok := object["spec"].(map[string]any)["podTemplate"].(map[string]any); ok {
		input = template
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var template corev1.PodTemplateSpec
	if err := json.Unmarshal(body, &template); err != nil {
		t.Fatal(err)
	}
	return template
}

func (r *transitionRig) requireLogin(loc runtime.Locator, want privacy.Login) {
	r.t.Helper()
	if loc.Sandbox.Namespace != sandboxNamespace {
		r.t.Fatalf("pod namespace = %s, want configured %s", loc.Sandbox.Namespace, sandboxNamespace)
	}
	testwait.Eventually(r.t, "the actual Pod to report its expected session login", func() bool {
		return r.runtime.PodSessionLogin(*loc.Sandbox) == want
	})
}

func (r *transitionRig) requireProbeLogin(want privacy.Login) {
	r.t.Helper()
	testwait.Eventually(r.t, "an actual image probe with the expected session login", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		for pod, login := range r.probes {
			namespace, _ := kubeObjectIdentity(pod)
			if namespace == sandboxNamespace && login == want {
				return true
			}
		}
		return false
	})
}
