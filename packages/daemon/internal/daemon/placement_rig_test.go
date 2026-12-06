package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/placement"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const transitionPrivateNamespace = "legion-legion"

// transitionRepositoryID is the GitHub id of the rig's one repository (podUpdateRepo), which the
// board admits while closing or private and the rig's GitHub answers.
const transitionRepositoryID int64 = 7031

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
		if since != nil && fenced {
			p.ReturnConfirmations = append(p.ReturnConfirmations, dispatch.PrivacyReturnConfirmation{Stopper: "store-fence", PublicSince: *since, ConfirmedAt: time.Now()})
		}
	}
	if state != dispatch.PrivacyPublic {
		p.AdmittedRepositories = []dispatch.AdmittedRepository{{Repository: podUpdateRepo, RepositoryID: transitionRepositoryID}}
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
	w.WriteHeader(200)
}
func (b *transitionBoard) confirmations() []transitionConfirmation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]transitionConfirmation(nil), b.confirmed...)
}

// This store has one live tree and no extra plan agents. Once the round's supervision exists,
// the runtime reads that same store's claims, including the real launcher's pod locator.
type transitionStore struct {
	mu         sync.Mutex
	readClaims func(context.Context) ([]supervise.Claim, error)
}

func (*transitionStore) TreeLive(context.Context, string, string) (bool, error) { return true, nil }
func (*transitionStore) IssueRunsElsewhere(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (*transitionStore) IssueSandboxHome(_ context.Context, _ string, issue string) (string, error) {
	return issue, nil
}
func (*transitionStore) ClaimUnretired(context.Context, claim.Token) (bool, error) { return true, nil }
func (s *transitionStore) Claims(ctx context.Context) ([]supervise.Claim, error) {
	s.mu.Lock()
	read := s.readClaims
	s.mu.Unlock()
	if read != nil {
		return read(ctx)
	}
	return nil, nil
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
	router                  *placement.Runtime
	public, private         *sandbox.Runtime
	publicPods, privatePods *idleRigPods
	listener                *stream.Listener
	mu                      sync.Mutex
	dirs                    map[string]string
	publicOptions           sandbox.Options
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
	// Every start of a closing or private project asks its repository's admission
	// (privacy.Gate.AdmitsRepository): the board admits the rig's one repository at its GitHub id,
	// resolves every issue to it, and the rig's GitHub answers that id, through the daemon's own
	// reads (admissionReads).
	github := githubtest.Server(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/repos/"+podUpdateRepo {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": transitionRepositoryID, "full_name": podUpdateRepo})
			return
		}
		githubtest.Unexpected(t, w, req)
	}})
	r.gate.SetRepositoryReads(admissionReads(r.client, outboxTokens{}, github, nil, func(context.Context, string) (ghrepo.Repository, string, error) {
		return ghrepo.MustParse(podUpdateRepo), "main", nil
	}, quietLogger()))
	board.beforeConfirm = func(returning bool) error {
		namespace := sandboxNamespace
		if returning {
			namespace = transitionPrivateNamespace
		}
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		for _, resource := range []string{"sandboxes", "pods"} {
			for _, object := range r.api.objects[resource] {
				meta, _ := object["metadata"].(map[string]any)
				if meta["namespace"] == namespace {
					t.Errorf("daemon confirmed while an API-server %s object remained in %s", resource, namespace)
					return fmt.Errorf("old placement remains")
				}
			}
		}
		return nil
	}
	return r
}

// newPlacementRig is the placement rig of the gate of project, which reads the Dispatch board
// serves with the daemon's own credential: the issue-sandbox API, both placements' real Sandbox
// runtimes, the router over them and a real launcher for each role of every pod the API reports
// Ready. The gate has no repository reads until its caller gives it some.
func newPlacementRig(t *testing.T, project string, board http.Handler, edit ...func(*sandbox.Options)) *transitionRig {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	r := &transitionRig{t: t, ctx: ctx, cancel: cancel, api: newIssueSandboxAPI(), dirs: map[string]string{}, prompt: transitionPrompt(t), store: &transitionStore{}, conns: fake.NewConns()}
	t.Cleanup(cancel)
	dispatchServer := httptest.NewServer(board)
	t.Cleanup(dispatchServer.Close)
	r.client = dispatch.New(dispatchServer.URL, dispatch.BearerTransport("own-daemon", dispatchServer.Client().Transport))
	r.gate = privacy.New(project, r.client, privacy.Options{})
	r.gate.SetPrivatePlacement(true)
	if read := r.gate.Refresh(ctx); read.Err != nil {
		t.Fatal(read.Err)
	}
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", nil, stream.Options{RPCTimeout: time.Minute, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	apiURL := r.api.serve(t)
	r.cfg = kubernetesConfig(t, apiURL)
	r.listener = listener
	r.cfg.Project = "LEGION"
	r.cfg.DispatchTokenBroker = true
	r.cfg.Runtime.Kubernetes.PrivatePlacement = &config.PrivatePlacement{Namespace: transitionPrivateNamespace, Pod: config.PodConfig{ServiceAccount: "private-worker", ControllerServiceAccount: "private-controller"}}
	p := newIdleRigPods(t, func(string, string) (string, bool, bool) { return listener.Addr(), false, true }, ompsessions.Database{}, nil)
	q := newIdleRigPods(t, func(string, string) (string, bool, bool) { return listener.Addr(), false, true }, ompsessions.Database{}, nil)
	q.configure = func(_, _ string, cfg *launcher.Config) { cfg.Placement = "private" }
	r.publicPods, r.privatePods = p, q
	podsFor := func(pod string) *idleRigPods {
		ns, _ := kubeObjectIdentity(pod)
		if ns == transitionPrivateNamespace {
			return q
		}
		return p
	}
	r.api.onSecret = func(pod, slot string, data map[string][]byte) { podsFor(pod).project(pod, slot, data) }
	r.api.onPodGone = func(pod string) { podsFor(pod).podGone(pod) }
	r.api.onPodReady = func(pod, uid string, roles map[string]string) {
		podsFor(pod).podReady(pod, uid, roles, func(role, dir string, _ *idleRigPodProcesses) { r.mu.Lock(); r.dirs[pod+"/"+role] = dir; r.mu.Unlock() })
	}
	opts := issueSandboxOptions(t, r.store, quietLogger())
	opts.BootTimeout, opts.SlowCommandTimeout = testwait.Remaining(t), testwait.Remaining(t)
	opts.Conns, opts.StreamURL = r.conns, listener.Addr()
	opts.Pod.ServiceAccount, opts.Pod.ControllerServiceAccount = "public-worker", "public-controller"
	opts.ProviderKeys = map[string]string{"OPENAI_API_KEY": "GATEWAY_KEY"}
	opts.Privacy, opts.PlacementLock = r.gate, &sync.RWMutex{}
	opts.GitHubRefreshInterval = time.Hour
	opts.GitHubBundles = appauth.BundlesOf(func(_ context.Context, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, nil)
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
	if err := execfile.Write(opts.Tools.Legion, []byte("#!/bin/sh\nif [ -n \"$PLACEMENT_TEST_ENV_FILE\" ]; then printf '%s\\n' \"$OMP_SESSION_SQL_DSN_FILE\" > \"$PLACEMENT_TEST_ENV_FILE\"; fi\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts.Agent = []string{"/bin/true"}
	for _, configure := range edit {
		configure(&opts)
	}
	r.publicOptions = opts
	r.public, err = sandbox.New(ctx, sandboxRESTConfig(apiURL), opts)
	if err != nil {
		t.Fatal(err)
	}
	r.private, err = sandbox.New(ctx, sandboxRESTConfig(apiURL), sandbox.PrivateOptions(opts, transitionPrivateNamespace, sandbox.Pod(r.cfg.Runtime.Kubernetes.PrivatePlacement.Pod)))
	if err != nil {
		t.Fatal(err)
	}
	r.router, err = placement.New(r.public, r.private, r.gate)
	if err != nil {
		t.Fatal(err)
	}
	listener.SetLauncherResolver(r.router.LauncherResolver())
	r.api.run(t)
	t.Cleanup(func() { cancel(); p.stopAll(); q.stopAll(); r.api.requireServed(t) })
	return r
}
func (r *transitionRig) set(state dispatch.PrivacyState, since *time.Time, fenced bool) {
	r.t.Helper()
	r.board.set(state, since, fenced)
	if read := r.gate.Refresh(r.ctx); read.Err != nil {
		r.t.Fatal(read.Err)
	}
}
func (r *transitionRig) spec(role claim.Role, generation uint64) runtime.SpawnSpec {
	token := claim.Token("legion-legion-legion-484-" + string(role))
	if role == claim.RoleController {
		token = claim.Token("legion-legion-controller")
	}
	spec := runtime.SpawnSpec{Claim: token, Project: "legion", Issue: podUpdateIssue, Tree: podUpdateIssue, Role: role, Generation: generation, BootToken: fmt.Sprintf("boot-%s-%d", role, generation), Repository: ghrepo.MustParse(podUpdateRepo), DefaultBranch: "main", Prompt: r.prompt, Secrets: map[string]string{"ENVOY_TOKEN": "shared-envoy-sentinel", "NATS_NKEY_SEED": "shared-seed-sentinel"}}
	spec.Env = map[string]string{"PLACEMENT_TEST_ENV_FILE": filepath.Join(filepath.Dir(r.publicOptions.Tools.Legion), fmt.Sprintf("env-%s-%d", role, generation))}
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
	loc, err := r.router.Spawn(r.ctx, r.spec(role, generation))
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
	got := newPodUpdateRigWith(r.t, podUpdateRigOptions{runtime: r.router, taskHold: privacyTaskHold(r.gate, r.cfg)}, role)
	got.s.cfg.Runtime, got.s.cfg.DispatchTokenBroker = r.cfg.Runtime, true
	got.s.plan.privacy = r.gate
	// The runtime validates the reviewer's stored process and connection before asking the
	// actual launcher to read the issue workspace. Use the same claims and worker connection
	// as supervision; an empty runtime store would correctly keep every round as unreadable.
	r.store.mu.Lock()
	r.store.readClaims = got.st.Claims
	r.store.mu.Unlock()
	r.conns.Register(loc.Claim, got.workers[claim.RoleReviewer])
	if work, err := r.router.WorkspaceWork(r.ctx, podUpdateIssue, claim.RoleReviewer); err != nil || work.HoldsWork() {
		r.t.Fatalf("placement round requires a readable clean workspace: work=%+v error=%v", work, err)
	}
	return got
}
func (r *transitionRig) askAndEnd(round *podUpdateRig, loc runtime.Locator) {
	r.t.Helper()
	id := supervise.PodRound(loc.Sandbox.PodUID)
	round.tick()
	round.awaitRound(claim.RoleReviewer, id)
	round.awaitAsked(claim.RoleReviewer, id)
	round.clockAt(round.clock.Now().Add(2 * podUpdateGrace))
	round.tick()
	round.awaitClaim(claim.RoleReviewer, "the placement round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
}
func (r *transitionRig) readWork() runtime.WorkspaceWork {
	r.t.Helper()
	work, err := r.router.PodWorkspaceWork(r.ctx, podUpdateIssue, false)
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
