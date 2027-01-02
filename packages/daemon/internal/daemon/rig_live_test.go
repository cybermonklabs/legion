//go:build e2e

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	rigModelBaseEnv       = "LEGION_E2E_MODEL_BASE_URL"
	rigModelKeyCommandEnv = "LEGION_E2E_MODEL_KEY_COMMAND"
	rigModelKeyFileEnv    = "LEGION_E2E_MODEL_KEY_FILE"
	rigModelIDEnv         = "LEGION_E2E_MODEL"
	rigModelDefault       = sessionsDefaultModel
	rigModelProvider      = "rig-model"
	rigSessionAge         = 2 * time.Hour
)

const (
	rigLeaveOutEnv      = "LEGION_E2E_RIG_LEAVE_OUT"
	rigLeaveOutListener = "listener"
)

const rigRunEnv = "LEGION_E2E_RUN"

const rigWorkEnv = "LEGION_E2E_RIG_WORK"

var rigListenerClient = &http.Client{Timeout: 10 * time.Second}

type rigOptions struct {
	script              string
	model               rigModel
	dispatch            bool
	listenerBinary      string
	listenerEnv         []string
	dispatchTokenFile   string
	shared              *rig
	listenerPublishDeny []string
	supervising         func(sup *supervisor, apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error))
	headListener        bool
	project             string
	dispatchBinary      string
	dispatchGitHub      string
	dispatchEnv         []string
	withoutDesignGate   bool
}

type rig struct {
	liveAgentProof
	opts                       rigOptions
	built                      *built
	relay                      *rigRelay
	nats                       *rigNATS
	listener                   *testenvoy.Listener
	listenerURL, listenerToken string
	front                      *rigFront
	scratch                    *scratchDispatch
	standin                    *paneStandin
	githubAPI                  string
	choice                     rigModel
	model                      string
	home                       string
	profile                    string
	evidence                   string
	apiSocket                  *os.File
	booted                     time.Time
	failedAt                   string
	root                       *testing.T
	afterPanes                 []func()
}

func (r *rig) cleanupAfterPanes(cleanup func()) {
	r.afterPanes = append(r.afterPanes, cleanup)
}

func startRig(t *testing.T, opts rigOptions) *rig {
	t.Helper()
	fixtureenv.Live(t)
	for _, name := range []string{liveOmpPathEnv, testenvoy.PinnedListenerEnv, rigGrantsEnv} {
		if os.Getenv(name) == "" {
			t.Skipf("%s is unset: %s, through scripts/e2e/lib/live-rig.sh, sets it, and this driver runs under that script alone", name, opts.script)
		}
	}
	omp := os.Getenv(liveOmpPathEnv)
	natsBinary := os.Getenv(rigNATSBinEnv)
	if natsBinary == "" {
		t.Fatalf("%s is unset, and scripts/e2e/lib/live-rig.sh names the nats-server it built there beside %s", rigNATSBinEnv, rigGrantsEnv)
	}
	if _, err := exec.LookPath(natsBinary); err != nil {
		t.Fatalf("%s names %s, which is no executable: %v", rigNATSBinEnv, natsBinary, err)
	}
	leaveOut := os.Getenv(rigLeaveOutEnv)
	if leaveOut != "" && leaveOut != rigLeaveOutListener {
		t.Fatalf("%s is %q: it takes %q, which leaves the listener out, or the empty value, which runs every part", rigLeaveOutEnv, leaveOut, rigLeaveOutListener)
	}
	var grants rigGrants
	if opts.shared == nil {
		grants = readRigGrants(t, os.Getenv(rigGrantsEnv))
		grants.Listener.Publish.Deny = append(grants.Listener.Publish.Deny, opts.listenerPublishDeny...)
	}
	listenerBinary, listenerRevision := opts.listenerBinary, ""
	checkoutListener := os.Getenv("LIVE_RIG_LISTENER") == "checkout"
	if opts.headListener {
		listenerBinary, listenerRevision = rigHeadListener(t)
	} else if listenerBinary == "" && checkoutListener {
		listenerBinary = os.Getenv(testenvoy.PinnedListenerEnv)
	} else if listenerBinary == "" {
		listenerBinary, listenerRevision = testenvoy.PinnedBinary(t), testenvoy.PinnedRevision
	}
	r := &rig{opts: opts, built: &built{}, root: t}
	work := newRigWork(t)
	stateDir := filepath.Join(work, "state")
	if len(filepath.Join(stateDir, streamSocket)) > testtmp.MaxSocketPath {
		stateDir = newRigScratch(t, "/tmp", true)
		t.Logf("rig state directory %s: %s leaves no room for %s", stateDir, work, streamSocket)
	} else if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatalf("create rig state directory: %v", err)
	}
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		r.evidence = filepath.Dir(daemonLog)
	} else {
		r.evidence = filepath.Join(work, "evidence")
		if err := os.Mkdir(r.evidence, 0o700); err != nil {
			t.Fatalf("create rig evidence directory: %v", err)
		}
	}
	model := r.modelInputs(t)
	r.choice = model.choice

	if opts.shared == nil {
		r.nats = startRigNATS(t, natsBinary, grants, filepath.Join(work, "nats"), r.evidence)
	} else {
		r.nats = opts.shared.nats
	}
	cfg := workflowConfig(t, r.nats.url)
	if opts.withoutDesignGate {
		cfg.Gates.Design = config.DesignGateOff.Steps()
	}
	if opts.project != "" {
		settings := cfg.Projects[cfg.Project]
		delete(cfg.Projects, cfg.Project)
		cfg.Project, cfg.Projects[opts.project] = opts.project, settings
	}
	cfg.StateDir = stateDir
	r.liveAgentProof = liveAgentProof{liveProof: liveProof{
		t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), records: record.NewStore(), js: r.nats.js,
	}, omp: omp}
	r.cfg.DispatchURL = r.board.url
	r.cfg.NatsDaemonNkeySeedFile = r.nats.daemonSeedFile
	if opts.shared != nil {
		r.listener = opts.shared.listener
		r.listenerURL, r.listenerToken = opts.shared.listenerURL, opts.shared.listenerToken
		r.cfg.EnvoyTokenFile = opts.shared.cfg.EnvoyTokenFile
	} else if leaveOut == rigLeaveOutListener {
		held, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("hold a socket for the left-out listener: %v", err)
		}
		t.Cleanup(func() { _ = held.Close() })
		r.listenerURL = "http://" + held.Addr().String()
		r.listenerToken = "rig-left-out-listener-" + strings.ToLower(randomSuffix(t))
		r.cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		writeProofFile(t, r.cfg.EnvoyTokenFile, r.listenerToken)
	} else {
		if opts.headListener || opts.listenerBinary != "" || checkoutListener {
			r.nats.provisionCopiedBuckets()
		}
		r.listener = testenvoy.Start(t, listenerBinary, r.nats.url, testenvoy.Options{
			MachineID: grants.Machine, NATSSeedFile: r.nats.listenerSeedFile, SessionAge: rigSessionAge,
			Env: opts.listenerEnv,
		})
		r.listenerURL, r.listenerToken = r.listener.BaseURL(), r.listener.Token()
		r.cfg.EnvoyTokenFile = r.listener.TokenFile(t)
	}
	r.front = newRigFront(t, r.listenerURL)
	r.cfg.EnvoyURL = r.front.url
	r.apiSocket = takeHeldSocket(t, net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port)))
	var err error
	if r.project, err = claim.ProjectToken(r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if r.st, err = testpg.OpenStore(ctx, r.cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	migrateTestStore(t, ctx, r.cfg.PostgresDSN, r.st)
	root := proofCheckoutRoot(t)
	if opts.shared != nil {
		r.scratch = opts.shared.scratch
	} else if opts.dispatch {
		dispatchBinary := opts.dispatchBinary
		if dispatchBinary == "" {
			dispatchBinary = os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY")
		}
		env := []string{"ENVOY_MACHINE_ID=" + grants.outboxMachine()}
		if opts.dispatchTokenFile != "" {
			env = append(env, "ENVOY_URL="+r.front.url, "ENVOY_ACCOUNT_TOKEN_FILE="+opts.dispatchTokenFile)
		}
		dispatchOpts := scratchDispatchOptions{root: root, natsURL: r.nats.dispatchURL, natsSetupURL: r.nats.fixtureURL,
			binary: dispatchBinary, github: opts.dispatchGitHub, env: append(env, opts.dispatchEnv...)}
		if dispatchBinary != "" {
			log, err := os.OpenFile(filepath.Join(r.evidence, "dispatch.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatalf("open scratch Dispatch log: %v", err)
			}
			t.Cleanup(func() { _ = log.Close() })
			dispatchOpts.log = log
		}
		r.scratch = startScratchDispatchOn(t, dispatchOpts)
	}

	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-rig-" + strings.ToLower(r.cfg.Project)
	installProofPluginsWithTeardown(t, root, proofPluginsDir(), work, r.home, r.profile, omp, stopOmpHomeProcesses)
	r.writeProfile(model)
	initialise := exec.Command(omp, "config", "list")
	initialise.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile, "LANG=C.UTF-8"}
	if out, err := initialise.CombinedOutput(); err != nil {
		t.Fatalf("initialise the profile %s's agent.db: %v\n%s", r.profile, err, out)
	}
	overlay := filepath.Join(work, "rig-model.yml")
	writeRoleOverlay(t, overlay, r.model)

	r.relay = newRigRelay(t)
	t.Cleanup(func() {
		for _, cleanup := range r.afterPanes {
			defer cleanup()
		}
	})
	local := newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	local.daemonURL, local.envoyURL, local.natsURLs = r.cfg.DaemonURL, r.front.url, r.cfg.NatsURLs
	if r.scratch != nil {
		local.dispatchURL, local.dispatchTokenFile = r.scratch.base, filepath.Join(work, "dispatch-token")
		writeProofFile(t, local.dispatchTokenFile, r.scratch.token+"\n")
	}
	local.overlays = func(claim.Token) []string { return []string{overlay} }
	local.secretFiles, local.stateHome = rigSecretFiles, rigRoleStateHome
	if run := os.Getenv(rigRunEnv); run != "" {
		local.environment = append(local.environment, rigRunEnv+"="+run)
	}
	r.rt = local
	r.relay.resolve = local.bootTokenOf
	r.daemon = newRecordingLog(r.log())

	if r.listener == nil {
		r.note("the listener is left out (%s=%s): the front and the rig's reads of the listener reach %s, a socket the rig holds and never accepts on",
			rigLeaveOutEnv, rigLeaveOutListener, r.listenerURL)
	} else {
		health := r.listenerHealth()
		if opts.headListener {
			r.note("the listener built from checkout revision %s at %s: %v, session_max_age %v", listenerRevision, r.listenerURL, health["status"], health["session_max_age"])
		} else if opts.listenerBinary != "" || checkoutListener {
			r.note("the listener supplied by the proof at %s: %v, session_max_age %v", r.listenerURL, health["status"], health["session_max_age"])
		} else {
			r.note("the listener: %s (%s) at %s: %v, session_max_age %v, its NATS user holding core.ListenerHostPermissions(%s) of %s (%s)",
				testenvoy.PinnedRelease, testenvoy.PinnedRevision, r.listenerURL, health["status"], health["session_max_age"],
				grants.Machine, testenvoy.PinnedGrantsRelease, grants.Revision)
		}
	}
	r.note("nats-server on %s, /connz on %s:%d, sessions admitted with no credential as members (core.SessionPermissions)",
		r.nats.url, r.nats.host, r.nats.monitorPort)
	r.note("every pane's turns go to %s (%s)", r.model, r.choice)
	return r
}

func newRigWork(t *testing.T) string {
	t.Helper()
	parent := os.Getenv(rigWorkEnv)
	if parent != "" && (!filepath.IsAbs(parent) || parent != os.Getenv(rigRunEnv)) {
		t.Fatalf("%s=%q must be the absolute run directory named by %s", rigWorkEnv, parent, rigRunEnv)
	}
	return newRigScratch(t, parent, parent == "")
}

func newRigScratch(t *testing.T, parent string, driverOwns bool) string {
	t.Helper()
	dir, err := os.MkdirTemp(parent, "lr")
	if err != nil {
		t.Fatalf("allocate rig scratch under %q: %v", parent, err)
	}
	if driverOwns {
		t.Cleanup(func() { removeRigScratch(t, dir, 5*time.Second) })
	}
	return dir
}

func removeRigScratch(t *testing.T, dir string, budget time.Duration) {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	for attempt := 1; attempt <= 3 && ctx.Err() == nil; attempt++ {
		cmd := exec.CommandContext(ctx, "rm", "-rf", "--", dir)
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
		select {
		case err := <-done:
			if err == nil {
				return
			}
			t.Logf("remove rig scratch %s, attempt %d: %v", dir, attempt, err)
		case <-ctx.Done():
		}
	}
	t.Logf("could not confirm removal of rig scratch %s; it may remain", dir)
}

func (r *rig) modelInputs(t *testing.T) rigModelInputs {
	t.Helper()
	choice, err := rigModelFor(r.opts.model)
	if err != nil {
		t.Fatalf("the panes' model: %v; %s, through scripts/e2e/lib/live-rig.sh, names it", err, r.opts.script)
	}
	in := rigModelInputs{choice: choice}
	if choice == rigModelStandin {
		return in
	}
	in.base, in.command, in.file, in.id = os.Getenv(rigModelBaseEnv), os.Getenv(rigModelKeyCommandEnv), os.Getenv(rigModelKeyFileEnv), os.Getenv(rigModelIDEnv)
	if in.base == "" {
		in.base = os.Getenv("ANTHROPIC_BASE_URL")
	}
	if in.id == "" {
		in.id = rigModelDefault
	}
	if in.base == "" {
		t.Fatalf("the run takes the gateway and names no base URL: set %s, or ANTHROPIC_BASE_URL; %s says how", rigModelBaseEnv, r.opts.script)
	}
	if in.command == "" && in.file == "" {
		t.Fatalf("the run takes the gateway and names no key: set %s or %s; %s says how", rigModelKeyCommandEnv, rigModelKeyFileEnv, r.opts.script)
	}
	if in.command == "" {
		info, err := os.Stat(in.file)
		if err != nil {
			t.Fatalf("%s names %s, which cannot be read: %v", rigModelKeyFileEnv, in.file, err)
		}
		if !info.Mode().IsRegular() {
			t.Fatalf("%s names %s, which is no file", rigModelKeyFileEnv, in.file)
		}
	}
	return in
}

type rigModelInputs struct {
	choice                  rigModel
	base, command, file, id string
}

func (r *rig) writeProfile(in rigModelInputs) {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var provider string
	switch in.choice {
	case rigModelStandin:
		r.standin = newPaneStandin(t, rigModelProvider)
		r.model = standinModel(rigModelProvider)
		provider = fmt.Sprintf("  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        input: [text]\n        contextWindow: 200000\n        maxTokens: 8192\n",
			rigModelProvider, r.standin.url, rigModelProvider+standinModelID, rigModelProvider)
	default:
		key := "!cat " + shellprefix.Word(in.file)
		if in.command != "" {
			key = "!" + strings.TrimPrefix(in.command, "!")
		}
		r.model = rigModelProvider + "/" + in.id
		provider = fmt.Sprintf("  %s:\n    baseUrl: %s\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: %s\n"+
			"    compat:\n      replayUnsignedThinking: false\n"+
			"    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
			rigModelProvider, in.base, strconv.Quote(key), in.id, in.id)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"),
		"# Written by packages/daemon/internal/daemon/rig_live_test.go.\nproviders:\n"+provider)
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/rig_live_test.go.\nenabledModels:\n  - "+r.model+"\n"+
			"startup:\n  setupWizard: false\n")
}

func (r *rig) listenerHealth() map[string]any {
	r.t.Helper()
	if r.listener == nil {
		return nil
	}
	response, err := rigListenerClient.Get(r.listenerURL + "/healthz")
	if err != nil {
		r.t.Fatalf("read the listener's /healthz: %v", err)
	}
	defer response.Body.Close()
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		r.t.Fatalf("decode the listener's /healthz: %v", err)
	}
	return health
}

type rigSeed struct {
	issue              string
	phase              phase.Phase
	role               claim.Role
	task               string
	repository, branch string
}

func (r *rig) seed(seeds ...rigSeed) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	keys := make([]string, 0, len(seeds))
	for _, s := range seeds {
		r.board.show(s.issue, "in_progress")
		keys = append(keys, s.issue)
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, s := range seeds {
			repository, branch := s.repository, s.branch
			if repository == "" {
				repository, branch = liveRepo, "main"
			}
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: s.issue, Repo: repository, DefaultBranch: branch, GitHubRepo: repository, Tree: s.issue,
				Project: r.cfg.Project, Title: "the rig's issue " + s.issue, Phase: s.phase, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, s.phase); err != nil {
				return err
			}
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, s := range seeds {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, s.issue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", s.issue, err)
		}
		token := r.admitLaunching(s.issue, s.role)
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: s.task, Generation: 1, Phase: s.phase, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
		writePrompt(t, r.cfg, token)
		r.note("seeded %s (%s, %s), its claim %s mid-launch with its start's task pending", s.issue, s.phase, s.role, token)
	}
}

func (r *rig) token(key string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *rig) admitLaunching(issue string, role claim.Role) claim.Token {
	t := r.t
	t.Helper()
	token := r.token(issue, role)
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s: %v", token, err)
	}
	return token
}

func (r *rig) boot() {
	r.bootWith(nil)
}

func (r *rig) bootWith(edit func(*overrides)) {
	r.t.Helper()
	r.booted = time.Now()
	r.failedAt = "daemon-boot"
	o := r.overrides()
	if edit != nil {
		edit(&o)
	}
	r.d = startDaemonLoggingFor(r.root, r.t, r.cfg, o, slog.New(r.daemon))
	r.failedAt = ""
	r.d.t = r.t
}

func (r *rig) restartDaemon() (stopped, serving time.Time) {
	r.t.Helper()
	r.d.stop()
	stopped = time.Now()
	r.boot()
	return stopped, time.Now()
}

func (r *rig) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository, held func() bool) (runtime.Runtime, error) {
		rt, err := build(ctx, listener, address, apps, roleApps, repository, st, cached, held)
		if err != nil {
			return nil, err
		}
		r.built.mu.Lock()
		r.built.conns, r.built.address = listener, address
		r.built.mu.Unlock()
		r.rt.stream = r.relay.address
		r.relay.setUpstream(address)
		return rt, nil
	}
	o.listen = heldSocketListen(r.apiSocket, r.cfg.Port)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.githubAPI
	o.supervising = r.opts.supervising
	return o
}

func (r *rig) conn(token claim.Token) (runtime.Conn, bool) {
	r.built.mu.Lock()
	conns := r.built.conns
	r.built.mu.Unlock()
	if conns == nil {
		return nil, false
	}
	return conns.Conn(token)
}

type rigSessionRow struct {
	SessionID string `json:"session_id"`
	State     string `json:"state"`
	LastSeen  int64  `json:"last_seen"`
	raw       json.RawMessage
}

func (r *rig) sessionRow(session string) (rigSessionRow, bool, error) {
	req, err := http.NewRequest(http.MethodGet, r.listenerURL+"/v1/sessions?include=unresponsive", nil)
	if err != nil {
		return rigSessionRow{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	response, err := rigListenerClient.Do(req)
	if err != nil {
		return rigSessionRow{}, false, fmt.Errorf("read the listener's session list: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return rigSessionRow{}, false, fmt.Errorf("read the listener's session list: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return rigSessionRow{}, false, fmt.Errorf("the listener's session list answered %s: %s", response.Status, body)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return rigSessionRow{}, false, fmt.Errorf("decode the listener's session list %s: %w", body, err)
	}
	for _, raw := range rows {
		var row rigSessionRow
		if err := json.Unmarshal(raw, &row); err != nil {
			return rigSessionRow{}, false, fmt.Errorf("decode a row of the listener's session list %s: %w", raw, err)
		}
		if row.SessionID == session {
			row.raw = raw
			return row, true, nil
		}
	}
	return rigSessionRow{}, false, nil
}

func (r *rig) lastSeen(session string) int64 {
	r.t.Helper()
	row, _, err := r.sessionRow(session)
	if err != nil {
		r.t.Fatal(err)
	}
	return row.LastSeen
}

func (r *rig) roleHolder(token claim.Token) (holder, state string, err error) {
	named, err := notify.New(r.listenerURL, r.listenerToken).RoleHolder(context.Background(), string(token))
	return named.Session, named.State, err
}

func (r *rig) storedFor(session string) []storedMessage {
	stored := r.nats.storedOn("notifications.agent." + session)
	stored = append(stored, r.nats.storedOn("notifications.agent.*."+session)...)
	slices.SortFunc(stored, func(a, b storedMessage) int { return cmp.Compare(a.seq, b.seq) })
	return stored
}

func (r *rig) roleNotices(token claim.Token, kind string) []rigNotice {
	r.t.Helper()
	holder, state, err := r.roleHolder(token)
	if err != nil || holder == "" || state != notify.StateLive {
		r.fails("role-holder", "the listener names no live holder of %s (holder %q, state %q, %v), so nothing it stored for the role can be read",
			token, holder, state, err)
	}
	return r.noticesFor(holder, kind)
}

func (r *rig) noticesFor(session, kind string) []rigNotice {
	var notices []rigNotice
	for _, stored := range r.storedFor(session) {
		notice, ok := noticeIn(stored.data)
		if !ok || notice.kind != kind {
			continue
		}
		notice.at, notice.seq, notice.data = stored.at, stored.seq, stored.data
		notices = append(notices, notice)
	}
	return notices
}

func (r *rig) heldClaim(token claim.Token) (api.OperatorClaim, bool) {
	for _, held := range r.d.claims() {
		if held.Token == token {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

func (r *rig) markedProcesses() map[int]uint64 {
	r.t.Helper()
	run := os.Getenv(rigRunEnv)
	if run == "" {
		r.fails("run-mark", "%s is unset, so the run's processes carry no mark: scripts/e2e/lib/live-rig.sh sets it, and this driver runs under it", rigRunEnv)
	}
	library := filepath.Join(proofCheckoutRoot(r.t), "scripts", "e2e", "lib", "process-tree.sh")
	read := exec.Command("bash", "-c", `. "$1" && marked_processes "$LEGION_E2E_RUN"`, "marked-processes", library)
	var stderr strings.Builder
	read.Stderr = &stderr
	out, err := read.Output()
	if err != nil {
		r.fails("marked-processes", "marked_processes %s: %v\n%s", run, err, stderr.String())
	}
	marked := map[int]uint64{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		start, startErr := strconv.ParseUint(fields[1], 10, 64)
		if pidErr != nil || startErr != nil {
			r.fails("marked-processes", "marked_processes printed %q, which is no `PID START`", line)
		}
		marked[pid] = start
	}
	return marked
}

func (r *rig) step(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.failedAt = t, ""
		r.rt.t, r.d.t, r.nats.t = t, t, t
		started := time.Now()
		defer func() {
			r.t = parent
			r.rt.t, r.d.t, r.nats.t = parent, parent, parent
			if t.Failed() {
				at := r.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

func (r *rig) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

func clockAt(at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return at.UTC().Format("15:04:05.000Z")
}
