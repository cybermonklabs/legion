//go:build e2e

// The driver of the two role-profile live proofs: scripts/e2e/role-profile-tmux.sh runs it in a
// Legion pod under the tmux runtime, with the implementer on Claude Code through worker_backends;
// scripts/e2e/role-profile-kind.sh runs it in a container on a throwaway kind cluster's network,
// under the Agent Sandbox runtime and gVisor, on the worker image of the checkout's own commit.
// Each script builds it with `-tags e2e` and names its runtime in LEGION_E2E_ROLE_RUNTIME.
//
// Each first model request holds the current prompts, skill row, agents and tools.
// The daemon boots on five scratch repositories: plain role files, replace mode, overlay mode,
// absent role files, and this repository's own role files. No project selects a prompt catalog.
//
// Each leg seeds one tree through the daemon's own start path (startRoles, the
// workflow engine's StartArchitect and StartPromotedWorker, as admission's promotion starts them):
// its root's architect and its planner, the architect of a child (a sub-architect, whose claim a
// previous daemon began launching), and on five more children in their phases the implementer, the
// tester, the reviewer, the merger and the implementer's retro; the daemon launches its controller
// itself (`controller: daemon`). The proof holds each start row the outbox would run
// (overrides.holdOutbox) and lets one through at a time.
//
// The runtime is the production one. Under kubernetes it is the daemon's own factory, image probe
// included. Under tmux it is tmux.New on the configuration's own options (tmuxOptions), launchers
// (resolveLaunchers) and the daemon's environment, with one difference from boot's factory: the
// pane runs the `legion` this checkout builds, where boot names its own executable, which in a
// test is this binary (tmuxRuntime would hand it os.Executable).
//
// Each launch's model is one HTTP stand-in of the driver's (role_profile_requests_live_test.go),
// which records the whole body of every request and answers each turn with one text block. A
// request is the launch whose own role topic the daemon's addressing names first (ownTopic), or
// the controller where it holds the controller's composition; its main request is a turn that
// offers tools, which no token count, side question, summary or title request is. Every request
// is written to the evidence the moment it arrives.
//
// What each launch's first main request is held to:
//
//   - its prompt holds runtime.ComposePrompt of the role parts, backend part, repository role
//     file, addressing and deployment instructions, byte for byte;
//   - replace mode keeps only Working with Legion, overlay mode matches plain files, and an
//     absent repository file adds no text;
//   - its listed skills of Legion's and the community packages are its whole role row under Oh My
//     Pi, and the visible skills of its generated plugins under Claude Code, and other sources
//     remain visible;
//   - its task tool offers the canonical shipped agent definitions;
//   - it offers no `ask` (Oh My Pi) or `AskUserQuestion` (Claude Code), holds no superpowers start
//     text, and holds the dispatch-first text.
//
// And beyond those: the reviewer loads thermonuclear-code-quality through its own `read` tool in
// its launched session. The controller reads its default repository's skill references through
// its own read tool. A peer's message sent to the controller's session reaches its model, as a
// person's message does.
// Under tmux, ordinary sessions provide controls for the superpowers start text and ask tool.
// The ordinary architect reads the pinned simplification skill and dispatches its complete
// package persona through the offered generic task agent; that child's own request proves receipt.
// A final fresh tmux-side session, not a daemon role, observes native pi-legion package removal.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	roleProfileRuntimeEnv  = "LEGION_E2E_ROLE_RUNTIME"
	roleProfileControlEnv  = "LEGION_E2E_ROLE_PROFILE_CONTROL"
	roleProfileListenerEnv = "LEGION_E2E_LISTENER_BIN"
)

const roleProfileStructureAudit = "thermonuclear-code-quality"

const roleProfileSimplificationSkill = "ce-simplify-code"

const roleProfileGenericTaskDescription = "General-purpose subagent with full capabilities for delegated multi-step tasks"

var roleProfileFirstRequest = map[string]time.Duration{"tmux": 6 * time.Minute, "kubernetes": 15 * time.Minute}

type roleProfileLegSpec struct {
	name        string
	profile     string
	loadSkill   bool
	copy        roleProfileCopy
	readsSkills bool
	launches    []string
}

var roleProfileLegs = []roleProfileLegSpec{
	{name: "rebuilt", profile: "rebuilt", loadSkill: true, copy: roleProfileCopyPlain, readsSkills: true},
	{name: "rebuilt-replace", profile: "rebuilt", copy: roleProfileCopyReplace},
	{name: "rebuilt-overlay", profile: "rebuilt", copy: roleProfileCopyOverlay},
	{name: "rebuilt-no-role-files", profile: "rebuilt", copy: roleProfileCopyNoFiles,
		launches: []string{"controller", "sub-architect"}},
	{name: "rebuilt-legion-role-files", profile: "rebuilt", copy: roleProfileCopyLegion,
		launches: []string{"controller", "sub-architect", "root-architect", "planner", "implementer", "reviewer"}},
}

type roleProfileRole struct {
	slug  string
	issue int
	role  claim.Role
	row   string
	phase phase.Phase
}

var roleProfileRoles = []roleProfileRole{
	{slug: "controller", role: claim.RoleController, row: "controller"},
	{slug: "sub-architect", issue: 2, role: claim.RoleArchitect, row: "architect", phase: phase.Planning},
	{slug: "root-architect", issue: 1, role: claim.RoleArchitect, row: "architect", phase: phase.Planning},
	{slug: "planner", issue: 1, role: claim.RolePlanner, row: "planner", phase: phase.Planning},
	{slug: "implementer", issue: 3, role: claim.RoleImplementer, row: "implementer", phase: phase.Implementing},
	{slug: "tester", issue: 4, role: claim.RoleTester, row: "tester", phase: phase.Testing},
	{slug: "reviewer", issue: 5, role: claim.RoleReviewer, row: "reviewer", phase: phase.Reviewing},
	{slug: "merger", issue: 6, role: claim.RoleMerger, row: "merger", phase: phase.Merging},
	{slug: "retro", issue: 7, role: claim.RoleImplementer, row: "implementer", phase: phase.Retro},
}

// TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive is the proof (the file's header).
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newRoleProfileRun(t)
	defer r.writeReport()
	legs := map[string]*roleProfileLeg{}
	var booted []*roleProfileLeg
	for _, spec := range roleProfileLegs {
		leg := r.newLeg(spec)
		legs[spec.name] = leg
		booted = append(booted, leg)
		leg.drive()
	}
	r.check("rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text", func(c *roleProfileCheck) {
		r.replaceHoldsItsFile(c, legs["rebuilt-replace"], legs["rebuilt"])
	})
	r.check("rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter", func(c *roleProfileCheck) {
		r.overlayIsPlain(c, legs["rebuilt-overlay"], legs["rebuilt"])
	})
	r.check("every-other-source-gives-each-launch-the-same-skills", r.otherSkills)
	r.check("no-deployment-file-or-setting-names-the-repository-role-files", func(c *roleProfileCheck) { r.noDeploymentPointer(c, booted) })
	if r.tmux {
		r.check("the-start-text-and-ask-reads-see-what-a-control-holds", r.controls)
		r.check("a-session-with-pi-legion-removed-offers-no-canonical-agent", r.packageRemoved)
	}
}

type roleProfileRun struct {
	t                 *testing.T
	runtime           string
	tmux              bool
	root              string
	evidence          string
	work              string
	control           string
	host, bind        string
	dsn               string
	st                *store.Store
	natsURL           string
	listener          string
	envoyToken        string
	standin           *roleProfileStandin
	front             *roleProfileDispatch
	github            string
	repo              ghrepo.Repository
	branch            string
	head              string
	repoSuffix        string
	repoReads         []string
	treeReads         []string
	skills            []roleProfileRepoSkill
	scratch           *roleProfileScratch
	copies            map[roleProfileCopy]roleProfileCopyTree
	serving           roleProfileCopy
	instructions      string
	operatorTokenFile string
	envoyTokenFile    string
	dispatchTokenFile string
	expect            *roleProfileExpectations

	omp, legion, home, profile                 string
	claude, bun, claudePlugins, claudeKey      string
	claudeModel                                string
	tmuxDir, tmuxLinkDir                       string
	paneTmp                                    string
	kubeconfig, kubeContext, image, sessionDSN string
	kube                                       kubernetes.Interface
	sandboxes                                  dynamic.ResourceInterface

	mu              sync.Mutex
	registered      map[string]*roleProfileClaim
	controller      *roleProfileClaim
	controllerTexts []string
	controlName     string
	controlRequests map[string][]*roleProfileRequest
	results         []*roleProfileResult
	pulls           map[int]string
}

func newRoleProfileRun(t *testing.T) *roleProfileRun {
	t.Helper()
	kind := os.Getenv(roleProfileRuntimeEnv)
	if kind == "" {
		t.Skipf("%s is unset, so this driver runs outside its script; scripts/e2e/role-profile-tmux.sh and role-profile-kind.sh set it", roleProfileRuntimeEnv)
	}
	if kind != "tmux" && kind != "kubernetes" {
		t.Fatalf("%s is %q; it names tmux or kubernetes", roleProfileRuntimeEnv, kind)
	}
	daemonLog := os.Getenv(liveDaemonLogEnv)
	if daemonLog == "" {
		t.Fatalf("%s is unset; the scripts name daemon.log in the run's evidence directory, where every capture is written", liveDaemonLogEnv)
	}
	r := &roleProfileRun{
		t: t, runtime: kind, tmux: kind == "tmux", evidence: filepath.Dir(daemonLog), work: t.TempDir(),
		control: os.Getenv(roleProfileControlEnv), registered: map[string]*roleProfileClaim{},
		controlRequests: map[string][]*roleProfileRequest{},
	}
	if r.root = os.Getenv(testbuild.RootEnv); r.root == "" {
		r.root = proofCheckoutRoot(t)
	}
	for _, dir := range []string{"requests", "legs", "claims"} {
		if err := os.MkdirAll(filepath.Join(r.evidence, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.repo = ghrepo.MustParse(roleProfileEnv(t, "LEGION_E2E_REPOSITORY"))
	r.branch, r.head = roleProfileEnv(t, "LEGION_E2E_DEFAULT_BRANCH"), roleProfileEnv(t, "LEGION_E2E_REVIEW_HEAD")
	r.repoSuffix = randomSuffix(t)
	r.host, r.bind = "127.0.0.1", "127.0.0.1"
	if !r.tmux {
		r.host, r.bind = roleProfileEnv(t, "LEGION_E2E_HOST"), "0.0.0.0"
	}
	fmt.Printf("   runtime %s; services at %s; issues on %s at %s (%s); evidence %s\n", kind, r.host, r.repo, r.branch, r.head, r.evidence)
	if r.control != "" {
		fmt.Printf("   negative control %q: this run must fail where that control says (scripts/e2e/docs/role-profile-tmux.md)\n", r.control)
	}

	r.dsn = testDSN(t)
	ctx := context.Background()
	var err error
	if r.st, err = testpg.OpenStore(ctx, r.dsn); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	r.operatorTokenFile = r.secretFile("operator-token", testOperatorToken)
	r.envoyToken = "role-profile-" + randomSuffix(t)
	r.envoyTokenFile = r.secretFile("envoy-token", r.envoyToken)
	r.dispatchTokenFile = r.secretFile("dispatch-token", "role-profile-dispatch-"+randomSuffix(t))
	r.instructions = filepath.Join(r.work, "instructions.md")
	writeProofFile(t, r.instructions, "Role profile proof "+randomSuffix(t)+": these are the deployment's instructions, which every role's prompt ends with.\n")

	r.expect = newRoleProfileExpectations(t, r.root)
	r.controllerTexts = r.expect.controllerTexts
	r.standin = serveRoleProfileStandin(t, r, r.bind, r.host)
	r.front = serveRoleProfileDispatch(t, r)
	r.buildScratch()
	r.github = r.serveGitHub()
	if r.tmux {
		if r.natsURL = os.Getenv(liveNATSURLEnv); r.natsURL == "" {
			t.Fatalf("%s is unset; scripts/e2e/lib/live-daemon-proof.sh starts the run's nats-server and names it", liveNATSURLEnv)
		}
		testbuild.ProvisionFixtureBuckets(t, r.natsURL)
	} else {
		r.natsURL = r.startNATS()
	}
	r.startListener()
	if r.tmux {
		r.prepareTmux()
	} else {
		r.prepareKubernetes()
	}
	if r.control == "hidden-skill" {
		r.hideStructureAudit()
	}
	return r
}

func roleProfileEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is unset; the role-profile proof script sets it", name)
	}
	return value
}

func kindBrokerFromEnv(t *testing.T) kindBroker {
	t.Helper()
	return kindBroker{URL: roleProfileEnv(t, "LEGION_E2E_BROKER_URL"), TokenFile: roleProfileEnv(t, "LEGION_E2E_BROKER_TOKEN_FILE")}
}

func (r *roleProfileRun) secretFile(name, body string) string {
	path := filepath.Join(r.work, name)
	writeProofFile(r.t, path, body+"\n")
	return path
}

func heldPort(t *testing.T, bind string) (*net.TCPListener, int) {
	t.Helper()
	listener, err := net.Listen("tcp4", net.JoinHostPort(bind, "0"))
	if err != nil {
		t.Fatalf("hold a port on %s: %v", bind, err)
	}
	return listener.(*net.TCPListener), listener.Addr().(*net.TCPAddr).Port
}

func (r *roleProfileRun) startNATS() string {
	t := r.t
	bin := roleProfileEnv(t, rigNATSBinEnv)
	logPath := filepath.Join(r.evidence, "nats.log")
	log := evidenceFile(t, logPath)
	output := &testlog.Buffer{}
	cmd := exec.Command(bin, "-js", "-a", r.bind, "-p", "-1", "-sd", filepath.Join(r.work, "nats-store"))
	cmd.Stdout = io.MultiWriter(log, output)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", bin, err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(time.Minute)
	for !strings.Contains(output.String(), "Server is ready") {
		if time.Now().After(deadline) {
			t.Fatalf("the nats-server was not ready within a minute; its log is %s", logPath)
		}
		time.Sleep(100 * time.Millisecond)
	}
	port := portIn(t, natsClientPort, output.String(), logPath)
	address := net.JoinHostPort(r.host, strconv.Itoa(port))
	if !roleProfileDialable(address, time.Minute) {
		t.Fatalf("the nats-server took no connection at %s within a minute; its log is %s", address, filepath.Join(r.evidence, "nats.log"))
	}
	testbuild.ProvisionFixtureBuckets(t, "nats://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	return "nats://" + address
}

func roleProfileDialable(address string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("tcp", address, 2*time.Second); err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

func (r *roleProfileRun) startListener() {
	t := r.t
	bin := roleProfileEnv(t, roleProfileListenerEnv)
	held, port := heldPort(t, r.bind)
	socket, err := held.File()
	_ = held.Close()
	if err != nil {
		t.Fatalf("take the listener's socket: %v", err)
	}
	log := evidenceFile(t, filepath.Join(r.evidence, "listener.log"))
	cmd := exec.Command(bin)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(port), "ENVOY_LISTEN_HOST=" + r.bind, "ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID=role-profile-proof", "NATS_URLS=" + r.natsURL, "ENVOY_API_TOKEN=" + r.envoyToken,
	}
	if !r.tmux {
		cmd.Env = append(cmd.Env, "ENVOY_ALLOW_REMOTE_NATS=1")
	}
	if run := os.Getenv(rigRunEnv); run != "" {
		cmd.Env = append(cmd.Env, rigRunEnv+"="+run)
	}
	cmd.ExtraFiles = []*os.File{socket}
	cmd.Stdout, cmd.Stderr = log, log
	err = cmd.Start()
	_ = socket.Close()
	if err != nil {
		t.Fatalf("start the listener %s: %v", bin, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		testwait.Returns(t, "the listener to exit after its interrupt", func() { _ = cmd.Wait() })
	})
	r.listener = "http://" + net.JoinHostPort(r.host, strconv.Itoa(port))
	deadline := time.Now().Add(90 * time.Second)
	for {
		var health struct {
			Status string `json:"status"`
		}
		response, err := pollClient.Get(r.listener + "/healthz")
		if err == nil {
			_ = json.NewDecoder(response.Body).Decode(&health)
			response.Body.Close()
		}
		if health.Status == "healthy" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the listener at %s was not healthy within 90s; its log is %s", r.listener, filepath.Join(r.evidence, "listener.log"))
		}
		time.Sleep(250 * time.Millisecond)
	}
	fmt.Printf("   the listener this checkout builds serves at %s, on the run's NATS %s\n", r.listener, r.natsURL)
}

func (r *roleProfileRun) serveGitHub() string {
	t := r.t
	repo := "/repos/" + r.repo.String()
	var leakRoute string
	var tarball []byte
	if !r.tmux {
		setting, err := liveLeakCheckSetting()
		if err != nil {
			t.Fatal(err)
		}
		leakRoute, tarball = "/repos/"+setting.Repository.String()+"/tarball/", leakguardtest.GitHubTarball(t, liveLeakCheckMembers())
	}
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		var number int
		var key string
		if rest, isPull := strings.CutPrefix(path, repo+"/pulls/"); isPull && req.Method == http.MethodGet {
			if n, err := strconv.Atoi(rest); err == nil {
				r.mu.Lock()
				number, key = n, r.pulls[n]
				r.mu.Unlock()
			}
		}
		switch {
		case req.Method == http.MethodPost && path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/contents/.legion/roles/"):
			r.serveRepoRole(w, req, strings.TrimPrefix(path, repo+"/contents/.legion/roles/"))
		case req.Method == http.MethodGet && path == repo:
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q,"private":false}`, r.repo.String(), r.branch)
		case key != "":
			_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z","mergeable":true,"mergeable_state":"clean"}`,
				number, "legion/"+key, r.head, r.repo.String(), r.branch, r.head, r.repo.String())
		case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/git/ref/heads/"):
			_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+strings.TrimPrefix(path, repo+"/git/ref/heads/"), r.head)
		case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/git/trees/"):
			r.serveTree(w, req, strings.TrimPrefix(path, repo+"/git/trees/"))
		case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/git/blobs/"):
			r.serveBlob(w, strings.TrimPrefix(path, repo+"/git/blobs/"))
		case req.Method == http.MethodPost && path == repo+"/git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		case leakRoute != "" && req.Method == http.MethodGet && strings.HasPrefix(path, leakRoute):
			_, _ = w.Write(tarball)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

func (r *roleProfileRun) prepareTmux() {
	t := r.t
	r.omp = roleProfileEnv(t, liveOmpPathEnv)
	r.claude = roleProfileEnv(t, "LEGION_E2E_CLAUDE_PATH")
	r.bun = roleProfileEnv(t, "LEGION_E2E_BUN_PATH")
	r.claudePlugins = roleProfileEnv(t, "LEGION_E2E_CLAUDE_PLUGIN_DIR")
	r.claudeModel = roleProfileEnv(t, "LEGION_E2E_CLAUDE_MODEL")
	r.legion = buildProofLegion(t, r.root, r.work)
	r.home, r.profile = filepath.Join(r.work, "omp-home"), "legion-role-profile"
	installProofPlugins(t, r.root, r.work, r.home, r.profile, r.omp)
	r.writeProfile(r.home)
	r.claudeKey = filepath.Join(r.work, "claude-key")
	if err := testexec.WriteFile(r.claudeKey, []byte("#!/bin/sh\necho role-profile-stand-in-key\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.tmuxDir = shortTempDir(t)
	r.tmuxLinkDir, _ = hosttool.LinkDir(t, "tmux")
	r.paneTmp = testtmp.Dir(t, "legion-claude-4294967295/inbox.sock")
	r.expect.readClaude(t, r.claudePlugins)
	fmt.Printf("   Oh My Pi %s with this checkout's plugins in profile %s; Claude Code %s, its plugins %s, model %s\n",
		r.omp, r.profile, r.claude, r.claudePlugins, r.claudeModel)
}

func (r *roleProfileRun) writeProfile(home string) {
	t := r.t
	agent := filepath.Join(home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), roleProfileModels(r.standin.url))
	writeProofFile(t, filepath.Join(agent, "config.yml"), roleProfileOverlay(roleProfileModel)+"startup:\n  setupWizard: false\n")
}

func roleProfileModels(url string) string {
	return fmt.Sprintf(`# Written by packages/daemon/internal/daemon/role_profile_live_test.go.
providers:
  anthropic:
    baseUrl: %s
    auth: apiKey
    api: anthropic-messages
    apiKey: role-profile-stand-in-key
    models:
      - {id: %s, name: Role profile stand-in, input: [text], contextWindow: 200000, maxTokens: 8192}
      - {id: %s, name: Role profile control, input: [text], contextWindow: 200000, maxTokens: 8192}
`, url, roleProfileModel, roleProfileControlModel)
}

func roleProfileOverlay(model string) string {
	var body strings.Builder
	fmt.Fprintf(&body, "# Written by packages/daemon/internal/daemon/role_profile_live_test.go.\nenabledModels:\n  - anthropic/%s\n  - anthropic/%s\n",
		roleProfileModel, roleProfileControlModel)
	body.WriteString("disabledProviders: [amazon-bedrock, bedrock-mantle, google, ollama, llama.cpp, lm-studio, openai]\nretry:\n  enabled: false\nmodelRoles:\n")
	for _, role := range []string{"default", "smol", "slow", "vision", "plan", "commit", "tiny", "task", "advisor", "review", "oracle", "deep"} {
		fmt.Fprintf(&body, "  %s: anthropic/%s\n", role, model)
	}
	return body.String()
}

func (r *roleProfileRun) prepareKubernetes() {
	t := r.t
	r.kubeconfig, r.kubeContext = roleProfileEnv(t, "LEGION_E2E_KUBECONFIG"), roleProfileEnv(t, "LEGION_E2E_KUBE_CONTEXT")
	r.image, r.sessionDSN = roleProfileEnv(t, "LEGION_E2E_IMAGE"), roleProfileEnv(t, "LEGION_E2E_SESSION_DSN")
	if !strings.HasPrefix(r.kubeContext, "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>)", r.kubeContext)
	}
	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.CheckInstalled(context.Background(), rc, agentSandbox); err != nil {
		t.Fatalf("the cluster check: %v", err)
	}
	if r.kube, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		t.Fatalf("open the Sandbox client: %v", err)
	}
	r.sandboxes = dyn.Resource(controllerSweepLiveSandboxes).Namespace(roleProfileNamespace)
	r.apply(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: roleProfileRouteConfigMap, Namespace: roleProfileNamespace},
		Data:       map[string]string{"models.yml": roleProfileModels(r.standin.url), "overlay.yml": roleProfileOverlay(roleProfileModel)},
	})
	fmt.Printf("   cluster %s; worker image %s; the pods' model route is ConfigMap %s/%s, their sessions in the run's database\n",
		r.kubeContext, r.image, roleProfileNamespace, roleProfileRouteConfigMap)
}

const roleProfileRouteConfigMap = "role-profile-route"

func (r *roleProfileRun) apply(object any) {
	t := r.t
	ctx := context.Background()
	var err error
	switch o := object.(type) {
	case *corev1.ConfigMap:
		if _, err = r.kube.CoreV1().ConfigMaps(o.Namespace).Create(ctx, o, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
			_, err = r.kube.CoreV1().ConfigMaps(o.Namespace).Update(ctx, o, metav1.UpdateOptions{})
		}
	case *corev1.Secret:
		if _, err = r.kube.CoreV1().Secrets(o.Namespace).Create(ctx, o, metav1.CreateOptions{}); apierrors.IsAlreadyExists(err) {
			_, err = r.kube.CoreV1().Secrets(o.Namespace).Update(ctx, o, metav1.UpdateOptions{})
		}
	default:
		t.Fatalf("apply %T", object)
	}
	if err != nil {
		t.Fatalf("apply %T: %v", object, err)
	}
}

func (r *roleProfileRun) hideStructureAudit() {
	t := r.t
	if !r.tmux {
		t.Fatalf("the hidden-skill control removes the skill from the run's own Oh My Pi profile, which only the tmux proof installs")
	}
	installed, err := filepath.Glob(filepath.Join(r.home, ".omp", "profiles", "*", "plugins", "node_modules", "@sjawhar", "pi-envoy"))
	if err != nil {
		t.Fatal(err)
	}
	var removed []string
	for _, link := range installed {
		root, err := filepath.EvalSymlinks(link)
		if err != nil {
			t.Fatal(err)
		}
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || !entry.IsDir() || entry.Name() != roleProfileStructureAudit {
				return err
			}
			removed = append(removed, path)
			return filepath.SkipDir
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(removed) == 0 {
		t.Fatalf("the hidden-skill control found no %s directory of the pi-envoy installed under %s (%v)", roleProfileStructureAudit, r.home, installed)
	}
	for _, path := range removed {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Printf("   control hidden-skill: removed %s\n", strings.Join(removed, ", "))
}

type roleProfileLeg struct {
	run      *roleProfileRun
	spec     roleProfileLegSpec
	project  string
	ptoken   string
	stateDir string
	dir      string
	board    *liveDispatch
	cfg      config.Config
	d        *daemon
	claims   []*roleProfileClaim
	expected *prompts.Composer

	mu                       sync.Mutex
	released                 map[string]bool
	piped                    map[string]bool
	misses                   int
	home, claudePlugins      string
	instructions, deployment string
	configPath               string
}

type roleProfileClaim struct {
	leg *roleProfileLeg
	roleProfileRole
	token          claim.Token
	issue          string
	tree           string
	backend        runtime.Backend
	requests       []*roleProfileRequest
	simplification *roleProfileSimplification
	result         *roleProfileResult
	contribution   *roleProfileContribution
	promptFile     string
	captureDone    bool
}

type roleProfileSimplification struct {
	scope, call, brief string
	child              *roleProfileRequest
}

func (c *roleProfileClaim) name() string { return c.leg.spec.name + " " + c.slug }

func (c *roleProfileClaim) first() *roleProfileRequest {
	c.leg.run.mu.Lock()
	defer c.leg.run.mu.Unlock()
	if len(c.requests) == 0 {
		return nil
	}
	return c.requests[0]
}

func (c *roleProfileClaim) count() int {
	c.leg.run.mu.Lock()
	defer c.leg.run.mu.Unlock()
	return len(c.requests)
}

func (r *roleProfileRun) newLeg(spec roleProfileLegSpec) *roleProfileLeg {
	t := r.t
	l := &roleProfileLeg{run: r, spec: spec, released: map[string]bool{}, piped: map[string]bool{}, dir: filepath.Join(r.evidence, "legs", spec.name)}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.project = "R" + randomSuffix(t)[:8]
	l.stateDir = shortTempDir(t)
	l.board = newLiveDispatch(t, l.project)
	l.home, l.claudePlugins = r.home, r.claudePlugins
	var err error
	if l.ptoken, err = claim.ProjectToken(l.project); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(r.instructions)
	if err != nil {
		t.Fatal(err)
	}
	l.deployment = strings.TrimRight(fmt.Sprintf("# Deployment instructions (%s)\n\n%s", l.project, text), "\n")
	l.instructions = config.DeploymentInstructionsCopy(l.dir)
	writeProofFile(t, l.instructions, l.deployment+"\n")
	l.expected = roleProfileComposer(t)
	for _, role := range roleProfileRoles {
		if spec.launches != nil && !slices.Contains(spec.launches, role.slug) {
			continue
		}
		c := &roleProfileClaim{leg: l, roleProfileRole: role, tree: l.issue(1), backend: runtime.BackendOmp}
		if role.role == claim.RoleController {
			c.token = claim.ControllerToken(l.ptoken)
		} else {
			c.issue = l.issue(role.issue)
			if c.token, err = claim.NewToken(l.ptoken, c.issue, role.role); err != nil {
				t.Fatal(err)
			}
			if r.tmux && role.role == claim.RoleImplementer {
				c.backend = runtime.BackendClaude
			}
		}
		c.result = &roleProfileResult{
			Leg: spec.name, Profile: spec.profile, Slug: role.slug, Role: string(role.role),
			Row: role.row, Backend: string(c.backend), Claim: string(c.token), Issue: c.issue, Runtime: r.runtime,
		}
		r.results = append(r.results, c.result)
		l.claims = append(l.claims, c)
		if role.slug == "root-architect" && spec.loadSkill {
			c.simplification = &roleProfileSimplification{scope: "Scope (pipeline mode, read only): role-profile-simplification-" + randomSuffix(t) +
				"\nReview only this scratch diff; do not edit or run commands:\n" +
				"diff --git a/scratch.ts b/scratch.ts\n--- a/scratch.ts\n+++ b/scratch.ts\n@@ -1 +1 @@\n-export const value = 1;\n+export const value = 2;"}
		}
	}
	return l
}

func roleProfileComposer(t *testing.T) *prompts.Composer {
	t.Helper()
	c, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("snapshot the rebuilt catalog: %v", err)
	}
	return c
}

func (l *roleProfileLeg) issue(n int) string { return l.project + "-" + strconv.Itoa(n) }

func (l *roleProfileLeg) claim(slug string) *roleProfileClaim {
	for _, c := range l.claims {
		if c.slug == slug {
			return c
		}
	}
	l.run.t.Fatalf("the proof has no launch %s", slug)
	return nil
}

func (l *roleProfileLeg) reads(slug string) bool {
	return slices.ContainsFunc(l.claims, func(c *roleProfileClaim) bool { return c.slug == slug })
}

func (l *roleProfileLeg) drive() {
	r := l.run
	name := l.spec.name
	defer l.stop()
	r.check(name+"-boot", l.boot)
	l.captureFresh()
	r.check(name+"-each-prompt-is-the-selected-composition", l.checkPrompts)
	r.check(name+"-each-role-holds-its-repository-role-file", l.checkRepositoryRoles)
	if l.spec.copy != roleProfileCopyNoFiles {
		r.check(name+"-each-repository-role-file-follows-the-precedence-line", l.checkPrecedence)
	}
	if l.spec.copy == roleProfileCopyLegion {
		r.check(name+"-each-role-takes-its-repository-guidance-from-its-legion-file", l.checkLegionGuidance)
	}
	r.check(name+"-each-role-lists-its-selected-skills", l.checkSkills)
	r.check(name+"-each-role-offers-its-selected-task-agents", l.checkAgents)
	r.check(name+"-no-role-offers-ask-or-holds-a-start-text-its-profile-drops", l.checkTools)
}

func (l *roleProfileLeg) boot(c *roleProfileCheck) {
	r := l.run
	t := r.t
	port := holdPortOn(t, r.bindAll())
	f := roleProfileFile{
		Dir: l.dir, Project: l.project, StateDir: l.stateDir, DSN: r.dsn,
		Bind: r.bindAll(), Port: port, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(port)),
		EnvoyURL: r.listener, DispatchURL: r.front.url, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, DispatchFile: r.dispatchTokenFile,
		Instructions: r.instructions,
	}
	var workerStream *net.TCPListener
	if r.tmux {
		f.Tmux = &roleProfileTmux{PaneEnv: map[string]string{"ANTHROPIC_BASE_URL": r.standin.url}, Claude: []claim.Role{claim.RoleImplementer}}
	} else {
		var streamPort int
		workerStream, streamPort = heldPort(t, r.bind)
		setting, err := liveLeakCheckSetting()
		if err != nil {
			t.Fatal(err)
		}
		f.AdvertiseHost, f.WorkerStreamPort = r.host, streamPort
		f.Kubernetes = &roleProfileKubernetes{
			Image: r.image, Kubeconfig: r.kubeconfig, Context: r.kubeContext, RouteConfigMap: roleProfileRouteConfigMap,
			LeakCheckRepository: setting.Repository.String(), LeakCheckDigest: setting.ManifestSHA256,
			Broker: kindBrokerFromEnv(t),
		}
	}
	path := writeRoleProfileConfig(t, f)
	l.configPath = path
	l.cfg = loadRoleProfileConfig(t, path)
	c.note("project %s in %s, catalog %s; state %s", l.project, path, runtime.RebuiltRoleProfile, l.stateDir)
	c.note("the stand-in GitHub serves %s as the scratch repository's %s copy, root tree %s", r.repo, l.spec.copy, r.serve(l.spec.copy))
	r.front.use(l.board, l.project)
	l.seed(c)
	if r.tmux {
		l.claudeSettings()
	} else {
		r.apply(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(l.ptoken), Namespace: roleProfileNamespace},
			Data:       map[string][]byte{"SESSION_DSN": []byte(r.sessionDSN)},
		})
	}
	r.register(l)
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(l.dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := overrides{
		listen: heldListen, workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github, holdOutbox: l.hold,
	}
	if r.tmux {
		environ := l.daemonEnviron()
		lookup := environLookup(environ)
		getenv := func(name string) string { value, _ := lookup(name); return value }
		o.runtime, o.paneLegion, o.environ, o.getenv = l.tmuxRuntime(environ, lookup, getenv, log), r.legion, environ, getenv
	} else {
		held := net.JoinHostPort(r.bind, strconv.Itoa(workerStream.Addr().(*net.TCPAddr).Port))
		o.streamListen = func(network, address string) (net.Listener, error) {
			if address == held {
				return workerStream, nil
			}
			return net.Listen(network, address)
		}
	}
	l.d = startDaemonLoggingFor(t, t, l.cfg, o, log)
	c.note("the daemon serves at %s under runtime %s; its log is %s", l.cfg.DaemonURL, l.cfg.Runtime.Name, filepath.Join(l.dir, "daemon.log"))
}

func (r *roleProfileRun) bindAll() string {
	if r.tmux {
		return "127.0.0.1"
	}
	return "0.0.0.0"
}

func (l *roleProfileLeg) daemonEnviron() []string {
	r := l.run
	environ := []string{
		"PATH=" + workerbin.Path(r.tmuxLinkDir+string(os.PathListSeparator)+os.Getenv("PATH"), l.cfg.StateDir), "HOME=" + l.home, "OMP_PROFILE=" + r.profile, "TMUX_TMPDIR=" + r.tmuxDir,
		"TMPDIR=" + r.paneTmp, "XDG_STATE_HOME=" + filepath.Join(r.work, "xdg-state"), "TERM=xterm-256color",
		liveOmpPathEnv + "=" + r.omp, "LEGION_CLAUDE_PATH=" + r.claude, "LEGION_BUN_PATH=" + r.bun,
		claudePluginDirEnv + "=" + l.claudePlugins,
	}
	for _, name := range []string{"LANG", "LEGION_GH_PATH", "LEGION_JJ_PATH", "LEGION_GIT_PATH", rigRunEnv} {
		if value, ok := os.LookupEnv(name); ok {
			environ = append(environ, name+"="+value)
		}
	}
	return environ
}

func (l *roleProfileLeg) tmuxRuntime(environ []string, lookup func(string) (string, bool), getenv func(string) string, log *slog.Logger) runtimeFactory {
	r := l.run
	return func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store, _ func() []ghrepo.Repository,
		_ func() bool) (runtime.Runtime, error) {
		reads, err := resolveLaunchers(l.cfg, lookup, getenv, true)
		if err != nil {
			return nil, err
		}
		launchers := map[runtime.Backend]tmux.Launcher{}
		for backend, read := range reads {
			launchers[backend] = read.launcher
			read.log(log)
		}
		token, err := os.ReadFile(l.cfg.DispatchTokenFile)
		if err != nil {
			return nil, err
		}
		dispatchFile, err := runtime.WriteDispatchTokenFile(l.cfg.StateDir, strings.TrimSpace(string(token)), paneuser.Modes{})
		if err != nil {
			return nil, err
		}
		tmuxPath, err := resolveTmux(lookup, l.cfg.StateDir)
		if err != nil {
			return nil, err
		}
		opts := tmuxOptions(l.cfg, l.ptoken, launchers, "", dispatchFile, tmuxReads{environ: environ, tmuxPath: tmuxPath}, log)
		opts.StreamAddress, opts.Conns = address, listener
		opts.Executable = func() (string, error) { return r.legion, nil }
		rt, err := tmux.New(opts)
		if err != nil {
			return nil, err
		}
		if _, err := rt.ScrubServerEnvironment(ctx); err != nil {
			return nil, err
		}
		return rt, nil
	}
}

func (l *roleProfileLeg) claudeSettings() {
	r := l.run
	for _, c := range l.claims {
		if c.backend != runtime.BackendClaude {
			continue
		}
		dir := tmux.ClaudeConfigDir(l.stateDir, c.token)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			r.t.Fatal(err)
		}
		settings, _ := json.Marshal(map[string]string{"apiKeyHelper": r.claudeKey, "model": r.claudeModel})
		writeProofFile(r.t, filepath.Join(dir, "settings.json"), string(settings))
	}
}

func (l *roleProfileLeg) seed(c *roleProfileCheck) {
	r := l.run
	t := r.t
	ctx := context.Background()
	root, sub := l.issue(1), l.issue(2)
	artifact := "spec-" + root
	l.board.show(root, workflow.PhaseStatus(phase.Planning))
	l.board.approve(artifact, 1, 1)
	for _, role := range roleProfileRoles {
		if role.issue > 1 {
			l.board.place(l.issue(role.issue), workflow.PhaseStatus(role.phase), root, false)
		}
	}
	records := record.NewStore()
	engine := workflow.New(records, engineConfig(l.cfg, "", nil), quietLogger(), workflowtest.Core)
	proof := &liveProof{t: t, cfg: l.cfg, board: l.board, st: r.st, records: records, project: l.ptoken}
	number := int(time.Now().Unix() % 100000)
	issue := func(key string, at phase.Phase, rank string) record.Issue {
		i := record.Issue{
			Key: key, Repo: r.repo.String(), DefaultBranch: r.branch, GitHubRepo: r.repo.String(), Tree: root, Project: l.project,
			Title: "role profile proof: " + key, Phase: at, Generation: 1, Status: workflow.PhaseStatus(at),
			DispatchStatus: workflow.PhaseStatus(at), Rank: rank, LastDispatchSeq: 1,
		}
		if key == root {
			i.HandedOver = true
		} else {
			i.Parent = &root
		}
		return i
	}
	approved := 1
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rootIssue := issue(root, phase.Planning, "A")
		if _, err := seedIssueAt(ctx, tx, records, rootIssue, rootIssue.Phase); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if err := proof.admit(ctx, tx, root); err != nil {
			return err
		}
		if err := startRoles(ctx, tx, records, engine, rootIssue, []claim.Role{claim.RoleArchitect, claim.RolePlanner}); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, issue(sub, phase.Planning, "B"), phase.Planning); err != nil {
			return err
		}
		if err := proof.admit(ctx, tx, sub); err != nil {
			return err
		}
		for _, role := range roleProfileRoles {
			if role.issue < 3 {
				continue
			}
			key := l.issue(role.issue)
			member, err := seedIssueAt(ctx, tx, records, issue(key, role.phase, string(rune('A'+role.issue))), role.phase)
			if err != nil {
				return err
			}
			number++
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: key, Repo: r.repo.String(), Number: number, Branch: "legion/" + key,
				HeadSHA: r.head, Base: r.branch, Failing: []string{},
			}); err != nil {
				return err
			}
			if role.role == claim.RoleReviewer {
				r.mu.Lock()
				if r.pulls == nil {
					r.pulls = map[int]string{}
				}
				r.pulls[number] = key
				r.mu.Unlock()
			}
			if err := proof.admit(ctx, tx, key); err != nil {
				return err
			}
			if err := startRoles(ctx, tx, records, engine, member, []claim.Role{role.role}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the tree of %s through the daemon's start path: %v", root, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, l.ptoken, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	subArchitect := l.claim("sub-architect")
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: subArchitect.token, Project: l.ptoken, Tree: root, Issue: sub, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the sub-architect's unfinished launch: %v", err)
	}
	c.note("seeded %s in planning with its architect and planner started, %s's architect mid-launch, and on %s through %s the implementer, tester, reviewer, merger and retro each started in its phase",
		root, sub, l.issue(3), l.issue(7))
}

func (l *roleProfileLeg) hold(row record.OutboxRow) bool {
	if row.Kind != record.OutboxKindSupervise {
		return false
	}
	var request record.SuperviseRequest
	if json.Unmarshal(row.Payload, &request) != nil || request.Op != "start" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.released[row.Issue+"/"+string(request.Role)]
}

func (l *roleProfileLeg) release(c *roleProfileClaim) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released[c.issue+"/"+string(c.role)] = true
}

func (r *roleProfileRun) register(l *roleProfileLeg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.registered = map[string]*roleProfileClaim{}
	for _, c := range l.claims {
		if c.role == claim.RoleController {
			r.controller = c
			continue
		}
		r.registered[string(c.token)] = c
	}
}

func (l *roleProfileLeg) captureFresh() {
	r := l.run
	name := l.spec.name
	controller, sub := l.claim("controller"), l.claim("sub-architect")
	r.check(name+"-the-controller-and-the-sub-architect-send-their-first-requests", func(c *roleProfileCheck) {
		l.awaitFirst(c, controller, 0)
		if l.awaitState(c, sub, supervise.StateReady, supervise.StateIdle) {
			mark := r.standin.last()
			l.deliver(c, sub)
			l.awaitFirst(c, sub, mark)
		}
		l.stopClaim(c, sub)
		c.note("the controller runs on: the daemon's controller keeper starts the project's controller again after any stop")
	})
	if l.spec.readsSkills {
		r.check(name+"-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference", l.controllerSkills)
	}
	if !l.reads("root-architect") {
		return
	}
	root := l.claim("root-architect")
	r.check(name+"-the-root-architect-sends-its-first-request", func(c *roleProfileCheck) {
		l.release(root)
		l.awaitFirst(c, root, 0)
	})
	if l.spec.loadSkill {
		r.check(name+"-the-architect-dispatches-the-package-simplification-persona", l.simplificationPersona)
	}
	if l.spec.copy == roleProfileCopyPlain {
		r.check(name+"-the-controller-hears-another-session-as-its-profile-says", func(c *roleProfileCheck) { l.switchMessage(c, controller, root) })
	}
	r.check(name+"-each-phase-worker-sends-its-first-request", func(c *roleProfileCheck) {
		c.note("the controller and the root architect run on beside the phase workers: the keeper starts the controller again after a stop, and a tree's root claim refuses the operator's stop")
		for _, slug := range []string{"planner", "implementer", "tester", "reviewer", "merger", "retro"} {
			if !l.reads(slug) {
				continue
			}
			w := l.claim(slug)
			l.release(w)
			l.awaitFirst(c, w, 0)
			if slug == "reviewer" && w.first() != nil && w.first().toolUse != "" {
				l.awaitCount(c, w, 2)
			}
			l.stopClaim(c, w)
		}
	})
	if l.spec.loadSkill {
		r.check(name+"-the-reviewer-loads-the-structure-audit-through-its-own-tool", l.reviewerLoad)
	}
}

func (l *roleProfileLeg) awaitFirst(c *roleProfileCheck, w *roleProfileClaim, mark int) {
	r := l.run
	if l.misses >= 2 {
		c.failFor(w, "not waited for: the two launches before it sent no first request")
		return
	}
	bound := roleProfileFirstRequest[r.runtime]
	deadline := time.Now().Add(bound)
	var held map[string]any
	if r.tmux {
		stop, done := make(chan struct{}), make(chan struct{})
		go func() { defer close(done); l.keepPanes(stop) }()
		defer func() { close(stop); testwait.Receive(r.t, "the pane keeper to stop", done) }()
	}
	for time.Now().Before(deadline) {
		if first := w.first(); first != nil && first.seq > mark {
			l.misses = 0
			w.result.Request = first.file
			w.promptFile = l.keepPromptFile(w)
			l.checkLaunchProfile(c, w)
			c.note("%s (%s, %s) sent its first main request #%d: %d system blocks, %d tools, model %s; %s",
				w.slug, w.token, w.backend, first.seq, len(first.req.systemBlocks()), len(first.req.Tools), first.req.Model, first.file)
			return
		}
		if held = l.listed(w.token); held != nil && claimHeldIn(operatorClaimOf(held), supervise.StateFailed, nil) {
			break
		}
		time.Sleep(time.Second)
	}
	l.misses++
	shown, _ := json.Marshal(held)
	c.failFor(w, "%s sent no first main request within %s; the daemon lists it %s; every request the stand-in took is under %s, and under tmux each pane's output under %s",
		w.token, bound, shown, filepath.Join(r.evidence, "requests"), filepath.Join(r.evidence, "panes"))
	if w.backend == runtime.BackendClaude {
		l.keepClaudeDir(c, w)
	}
}

func (l *roleProfileLeg) awaitCount(c *roleProfileCheck, w *roleProfileClaim, n int) {
	deadline := time.Now().Add(3 * time.Minute)
	for w.count() < n {
		if time.Now().After(deadline) {
			c.failFor(w, "%s sent %d main requests within 3m, where the proof waits for %d", w.token, w.count(), n)
			return
		}
		time.Sleep(time.Second)
	}
}

func (l *roleProfileLeg) awaitState(c *roleProfileCheck, w *roleProfileClaim, states ...supervise.ClaimState) bool {
	bound := roleProfileFirstRequest[l.run.runtime]
	deadline := time.Now().Add(bound)
	var held map[string]any
	for time.Now().Before(deadline) {
		held = l.listed(w.token)
		served := operatorClaimOf(held)
		if slices.ContainsFunc(states, func(state supervise.ClaimState) bool { return claimHeldIn(served, state, nil) }) {
			return true
		}
		if claimHeldIn(served, supervise.StateFailed, nil) {
			break
		}
		time.Sleep(time.Second)
	}
	shown, _ := json.Marshal(held)
	c.failFor(w, "%s did not reach %v within %s; the daemon lists it %s", w.token, states, bound, shown)
	return false
}

func operatorClaimOf(held map[string]any) api.OperatorClaim {
	var served api.OperatorClaim
	if body, err := json.Marshal(held); err == nil {
		_ = json.Unmarshal(body, &served)
	}
	return served
}

func (l *roleProfileLeg) listed(token claim.Token) map[string]any {
	status, body := l.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		return nil
	}
	var list struct {
		Claims []map[string]any `json:"claims"`
	}
	if json.Unmarshal(body, &list) != nil {
		return nil
	}
	for _, held := range list.Claims {
		if held["token"] == string(token) {
			return held
		}
	}
	return nil
}

func (l *roleProfileLeg) checkLaunchProfile(c *roleProfileCheck, w *roleProfileClaim) {
	held := l.listed(w.token)
	want := runtime.RebuiltRoleProfile
	profile, _ := held["launchProfile"].(string)
	var generation int64
	var stored string
	err := l.run.st.Pool().QueryRow(context.Background(),
		`select generation, coalesce(role_profile, '') from claim_launches where claim = $1 order by generation desc limit 1`,
		string(w.token)).Scan(&generation, &stored)
	if err != nil || profile != want || stored != want {
		c.failFor(w, "actual launch profile: operator %q, row %d %q (%v); want %s", profile, generation, stored, err, want)
		return
	}
	if w.slug == "root-architect" {
		status, body := l.d.request(http.MethodGet, "/legion/v1/state", nil, true)
		var state api.State
		if status != http.StatusOK || json.Unmarshal(body, &state) != nil || state.Issues[w.issue].Architect == nil ||
			state.Issues[w.issue].Architect.LaunchProfile != want {
			c.failFor(w, "the root architect's state answer does not name its actual %s launch (HTTP %d)", want, status)
			return
		}
	}
	c.note("%s actual launch %d: operator and immutable row name profile %s", w.slug, generation, profile)
}

func (l *roleProfileLeg) session(token claim.Token) string {
	session, _ := l.listed(token)["session"].(string)
	return session
}

func (l *roleProfileLeg) deliver(c *roleProfileCheck, w *roleProfileClaim) {
	l.operator(c, w, "deliver", api.DeliverRequest{Task: "Role profile proof " + randomSuffix(l.run.t) + ": end your turn."})
}

func (l *roleProfileLeg) stopClaim(c *roleProfileCheck, w *roleProfileClaim) {
	if !l.operator(c, w, "stop", nil) {
		return
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		served := operatorClaimOf(l.listed(w.token))
		if state := served.State; claimHeldIn(served, supervise.StateQueued, nil) || claimHeldIn(served, supervise.StateFailed, nil) || state == "" {
			if state != "" {
				l.releaseCapturedIssue(w)
			}
			return
		}
		time.Sleep(time.Second)
	}
	c.note("%s was not listed retired within 3m of the operator's stop; the next launch runs beside it", w.token)
}

func (l *roleProfileLeg) releaseCapturedIssue(w *roleProfileClaim) {
	if l.run.runtime != "kubernetes" || w.issue == "" {
		return
	}
	w.captureDone = true
	for _, other := range l.claims {
		if other.issue == w.issue && !other.captureDone {
			return
		}
	}
	if err := l.deleteSandboxes(context.Background(), w.issue); err != nil {
		l.run.t.Fatalf("release captured issue %s: %v", w.issue, err)
	}
}

type roleProfileKubernetesObjectEvidence struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   any    `json:"metadata"`
	Status     any    `json:"status"`
}

func roleProfileKeepKubernetesRead(path string, value any, readErr error) error {
	if readErr != nil {
		return os.WriteFile(path+".error.txt", []byte(readErr.Error()+"\n"), 0o600)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(file).Encode(value)
	return errors.Join(err, file.Close())
}

func (r *roleProfileRun) keepPodLog(ctx context.Context, path, pod, container string, previous bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	logs, err := r.kube.CoreV1().Pods(roleProfileNamespace).GetLogs(pod, &corev1.PodLogOptions{
		Container: container, Previous: previous, Timestamps: true,
		TailLines: new(int64(200)), LimitBytes: new(int64(1 << 20)),
	}).Stream(ctx)
	if err != nil {
		return roleProfileKeepKubernetesRead(path, nil, err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		_, copyErr := io.Copy(file, io.LimitReader(logs, 1<<20))
		err = errors.Join(copyErr, logs.Close(), file.Close())
	} else {
		err = errors.Join(err, logs.Close())
	}
	if err != nil {
		reasonErr := roleProfileKeepKubernetesRead(path, nil, err)
		return fmt.Errorf("save container log %s: %w", path, errors.Join(err, reasonErr))
	}
	return nil
}

func (l *roleProfileLeg) keepKubernetesEvidence(ctx context.Context, issue string, options metav1.ListOptions) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	scope := issue
	if scope == "" {
		scope = "project"
	}
	dir := filepath.Join(l.dir, "pre-cleanup", scope)
	for _, child := range []string{"events", "logs"} {
		if err := os.MkdirAll(filepath.Join(dir, child), 0o755); err != nil {
			return err
		}
	}
	keepEvents := func(kind string, object metav1.Object) error {
		path := filepath.Join(dir, "events", kind+"-"+object.GetName()+".json")
		if object.GetUID() == "" {
			return roleProfileKeepKubernetesRead(path, nil, fmt.Errorf("%s %s has no UID to select its events", kind, object.GetName()))
		}
		readCtx, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		events, err := l.run.kube.CoreV1().Events(roleProfileNamespace).List(readCtx,
			metav1.ListOptions{FieldSelector: "involvedObject.uid=" + string(object.GetUID())})
		return roleProfileKeepKubernetesRead(path, events, err)
	}
	readCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	sandboxes, sandboxErr := l.run.sandboxes.List(readCtx, options)
	stop()
	var objects []roleProfileKubernetesObjectEvidence
	if sandboxErr == nil {
		objects = make([]roleProfileKubernetesObjectEvidence, 0, len(sandboxes.Items))
		for i := range sandboxes.Items {
			object := &sandboxes.Items[i]
			objects = append(objects, roleProfileKubernetesObjectEvidence{
				APIVersion: object.GetAPIVersion(), Kind: object.GetKind(),
				Metadata: object.Object["metadata"], Status: object.Object["status"],
			})
		}
	}
	if err := roleProfileKeepKubernetesRead(filepath.Join(dir, "sandboxes.json"), objects, sandboxErr); err != nil {
		return err
	}
	readCtx, stop = context.WithTimeout(ctx, 10*time.Second)
	pods, podErr := l.run.kube.CoreV1().Pods(roleProfileNamespace).List(readCtx, options)
	stop()
	objects = nil
	if podErr == nil {
		objects = make([]roleProfileKubernetesObjectEvidence, 0, len(pods.Items))
		for i := range pods.Items {
			pod := &pods.Items[i]
			objects = append(objects, roleProfileKubernetesObjectEvidence{
				APIVersion: "v1", Kind: "Pod", Metadata: &pod.ObjectMeta, Status: &pod.Status,
			})
		}
	}
	if err := roleProfileKeepKubernetesRead(filepath.Join(dir, "pods.json"), objects, podErr); err != nil {
		return err
	}
	if sandboxErr == nil {
		for i := range sandboxes.Items {
			if err := keepEvents("sandbox", &sandboxes.Items[i]); err != nil {
				return err
			}
		}
	}
	if podErr == nil {
		for i := range pods.Items {
			pod := &pods.Items[i]
			if err := keepEvents("pod", pod); err != nil {
				return err
			}
			logDir := filepath.Join(dir, "logs", pod.Name)
			if err := os.MkdirAll(logDir, 0o755); err != nil {
				return err
			}
			keepLog := func(container string, previous bool) error {
				name := container + ".log"
				if previous {
					name = container + ".previous.log"
				}
				return l.run.keepPodLog(ctx, filepath.Join(logDir, name), pod.Name, container, previous)
			}
			for _, containers := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
				for _, container := range containers {
					if err := keepLog(container.Name, false); err != nil {
						return err
					}
				}
			}
			for _, container := range pod.Spec.EphemeralContainers {
				if err := keepLog(container.Name, false); err != nil {
					return err
				}
			}
			for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses, pod.Status.EphemeralContainerStatuses} {
				for _, status := range statuses {
					if status.RestartCount > 0 {
						if err := keepLog(status.Name, true); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	fmt.Printf("   Kubernetes pre-cleanup evidence for %s: %s\n", options.LabelSelector, dir)
	return nil
}

func (l *roleProfileLeg) deleteSandboxes(ctx context.Context, issue string) error {
	r := l.run
	if r.runtime != "kubernetes" || r.kube == nil || r.sandboxes == nil {
		return nil
	}
	if l.ptoken == "" {
		return errors.New("refuse Sandbox cleanup without the leg's project token")
	}
	selector := "legion.dev/project=" + l.ptoken
	if issue != "" {
		selector += ",legion.dev/issue=" + issue
	}
	options := metav1.ListOptions{LabelSelector: selector}
	bound := testwait.Bounded(r.t, 3*time.Minute, 5*time.Second)
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	if err := l.keepKubernetesEvidence(ctx, issue, options); err != nil {
		return fmt.Errorf("save Kubernetes evidence before cleaning up namespace %s matching %q: %w", roleProfileNamespace, selector, err)
	}
	deadline, _ := ctx.Deadline()
	foreground := metav1.DeletePropagationForeground
	var cleanupErr error
	gone := testwait.Holds(time.Until(deadline), time.Second, func() bool {
		if cleanupErr = ctx.Err(); cleanupErr != nil {
			return true
		}
		objects, err := r.sandboxes.List(ctx, options)
		if err != nil {
			cleanupErr = fmt.Errorf("list Sandboxes: %w", err)
			return true
		}
		for i := range objects.Items {
			object := &objects.Items[i]
			if object.GetDeletionTimestamp() != nil {
				continue
			}
			uid := object.GetUID()
			err := r.sandboxes.Delete(ctx, object.GetName(), metav1.DeleteOptions{
				PropagationPolicy: &foreground, Preconditions: &metav1.Preconditions{UID: &uid},
			})
			if err != nil && !apierrors.IsNotFound(err) {
				cleanupErr = fmt.Errorf("delete Sandbox %s: %w", object.GetName(), err)
				return true
			}
		}
		pods, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(ctx, options)
		if err != nil {
			cleanupErr = fmt.Errorf("list pods: %w", err)
			return true
		}
		return len(objects.Items) == 0 && len(pods.Items) == 0
	})
	if !gone && cleanupErr == nil {
		cleanupErr = context.DeadlineExceeded
	}
	if cleanupErr != nil {
		return fmt.Errorf("clean up namespace %s matching %q: %w", roleProfileNamespace, selector, cleanupErr)
	}
	return nil
}

func (l *roleProfileLeg) operator(c *roleProfileCheck, w *roleProfileClaim, op string, body any) bool {
	status, answer := l.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(w.token)+"/"+op, body, true)
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusCreated {
		c.failFor(w, "the operator's %s of %s answered %d %s", op, w.token, status, answer)
		return false
	}
	return true
}

func (l *roleProfileLeg) stop() {
	r := l.run
	if l.d != nil {
		l.d.stop()
	}
	if r.tmux {
		r.killTmux("legion-" + l.ptoken)
	}
	if err := l.deleteSandboxes(context.Background(), ""); err != nil {
		r.t.Fatalf("clean up completed leg %s: %v", l.spec.name, err)
	}
}

func (r *roleProfileRun) killTmux(socket string) {
	cmd := r.tmuxCommand(socket, "kill-server")
	_ = cmd.Run()
}

func (r *roleProfileRun) tmuxCommand(socket string, args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", append([]string{"-L", socket}, args...)...)
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+r.tmuxDir)
	return cmd
}

func (l *roleProfileLeg) switchMessage(c *roleProfileCheck, controller, source *roleProfileClaim) {
	r := l.run
	target, from := l.session(controller.token), l.session(source.token)
	if target == "" || from == "" {
		c.failFor(controller, "the daemon lists no session for the controller (%q) or the root architect (%q), so no message can name them", target, from)
		return
	}
	peer, person := "role-profile-peer-"+randomSuffix(r.t), "role-profile-person-"+randomSuffix(r.t)
	mark := r.standin.last()
	sent := map[string]any{
		"peer":   r.listenerSend(map[string]any{"source_session": from, "target_session": target, "message": peer, "idempotency_key": peer}),
		"person": r.listenerSend(map[string]any{"source": "human", "target_session": target, "message": person, "idempotency_key": person}),
	}
	c.note("sent the controller (session %s) a peer message from %s's session %s, then a person's message on the same route: %v", target, source.token, from, sent)
	deadline := time.Now().Add(4 * time.Minute)
	var shownPerson, shownPeer *roleProfileRequest
	for time.Now().Before(deadline) && (shownPerson == nil || shownPeer == nil) {
		for _, request := range r.standin.requestsSince(mark) {
			r.mu.Lock()
			isController := request.claim == controller
			r.mu.Unlock()
			if !isController {
				continue
			}
			if shownPerson == nil && strings.Contains(string(request.body), person) {
				shownPerson = request
			}
			if shownPeer == nil && strings.Contains(string(request.body), peer) {
				shownPeer = request
			}
		}
		time.Sleep(time.Second)
	}
	result := map[string]any{"peer": peer, "person": person, "sent": sent, "controllerSession": target, "sourceSession": from}
	if shownPerson != nil {
		result["personRequest"] = shownPerson.file
	}
	if shownPeer != nil {
		result["peerRequest"] = shownPeer.file
	}
	controller.result.Switch = result
	switch {
	case shownPerson == nil:
		c.failFor(controller, "no request of the controller's model showed the person's message %s within 4m", person)
	case shownPeer == nil:
		c.failFor(controller, "no request of the rebuilt controller's model showed the peer message %s, sent to its session, within 4m: its inbound filter must keep a request another agent addresses to it", peer)
	default:
		c.note("the rebuilt controller's model was shown the peer message in request #%d and the person's message in request #%d", shownPeer.seq, shownPerson.seq)
	}
}

func (r *roleProfileRun) listenerSend(body map[string]any) int {
	encoded, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, r.listener+"/v1/messages/send", bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.envoyToken)
	req.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	fmt.Printf("   POST %s/v1/messages/send %s: %d %s\n", r.listener, encoded, response.StatusCode, strings.TrimSpace(string(answer)))
	return response.StatusCode
}

func (l *roleProfileLeg) reviewerLoad(c *roleProfileCheck) {
	reviewer := l.claim("reviewer")
	first := reviewer.first()
	switch {
	case first == nil:
		c.failFor(reviewer, "the reviewer sent no first request, so it loaded nothing")
		return
	case first.toolUse == "":
		c.failFor(reviewer, "the reviewer's first request offered no `read` tool taking a path, so the stand-in could not have it load skill://%s", roleProfileStructureAudit)
		return
	}
	l.run.mu.Lock()
	var next *roleProfileRequest
	if len(reviewer.requests) > 1 {
		next = reviewer.requests[1]
	}
	l.run.mu.Unlock()
	if next == nil {
		c.failFor(reviewer, "the reviewer sent no request after its call of read on skill://%s", roleProfileStructureAudit)
		return
	}
	text, isError, found := next.req.toolResult(first.toolUse)
	reviewer.result.SkillLoad = map[string]any{"call": first.toolUse, "request": next.file, "isError": isError, "bytes": len(text)}
	switch {
	case !found:
		c.failFor(reviewer, "the reviewer's request #%d carries no result of the call %s", next.seq, first.toolUse)
		return
	case isError:
		c.failFor(reviewer, "the reviewer's own read of skill://%s failed: %s", roleProfileStructureAudit, promptShown(text))
		return
	}
	var missing []string
	for _, line := range l.run.expect.auditLines {
		if !strings.Contains(text, line) {
			missing = append(missing, line)
		}
	}
	if len(missing) > 0 {
		c.failFor(reviewer, "the reviewer's read of skill://%s answered %d bytes without %d of the skill's %d lines, the first %s",
			roleProfileStructureAudit, len(text), len(missing), len(l.run.expect.auditLines), promptShown(missing[0]))
		return
	}
	if listed, _ := ompListedSkills(first.req.systemText()); slices.Contains(listed, roleProfileStructureAudit) {
		c.failFor(reviewer, "the reviewer's skill list shows %s, which its SKILL.md hides", roleProfileStructureAudit)
	}
	c.note("the reviewer's own read of skill://%s answered every one of its %d lines (request #%d, %s)", roleProfileStructureAudit, len(l.run.expect.auditLines), next.seq, next.file)
}

func (l *roleProfileLeg) simplificationPersona(c *roleProfileCheck) {
	r := l.run
	w := l.claim("root-architect")
	reads := r.expect.simplificationReads
	evidence := map[string]any{"skill": roleProfileSimplificationSkill, "agent": "task"}
	w.result.Simplification = evidence
	if w.first() == nil {
		c.failFor(w, "the architect sent no first request, so it read and dispatched no persona")
		return
	}
	listed, found := ompListedSkills(w.first().req.systemText())
	if !found || !slices.Contains(listed, roleProfileSimplificationSkill) {
		c.failFor(w, "the normal architect launch does not offer %s", roleProfileSimplificationSkill)
		return
	}
	l.awaitCount(c, w, len(reads)+1)
	r.mu.Lock()
	requests := slices.Clone(w.requests)
	proof := *w.simplification
	r.mu.Unlock()
	var loads []map[string]any
	for index, asset := range reads {
		if len(requests) <= index+1 {
			c.failFor(w, "no actual request carries the result of reading %s", asset.url)
			return
		}
		call := requests[index].toolUse
		text, isError, found := requests[index+1].req.toolResult(call)
		complete := found && !isError && strings.Contains(text, asset.text)
		loads = append(loads, map[string]any{
			"path": asset.path, "url": asset.url, "call": call, "request": requests[index+1].file,
			"bytes": len(text), "sha256": textDigest(text), "sourceSHA256": textDigest(asset.text),
			"isError": isError, "complete": complete,
		})
		evidence["reads"] = loads
		if !complete {
			c.failFor(w, "the architect's actual read of %s did not return the complete package-owned file (found %t, error %t)", asset.url, found, isError)
			return
		}
	}
	dispatch := requests[len(reads)]
	catalog, err := dispatch.req.ompTaskCatalog()
	generic := roleProfileAgent{name: "task", description: roleProfileGenericTaskDescription}
	if err != nil || !generic.namedIn(catalog) || !strings.Contains(catalog, generic.describes()) || proof.call == "" {
		c.failFor(w, "the architect could not dispatch the package persona through the offered native generic task agent (task catalog: %v, call %q)", err, proof.call)
		return
	}
	evidence["dispatchRequest"], evidence["call"] = dispatch.file, proof.call
	evidence["briefSHA256"] = textDigest(proof.brief)
	deadline := time.Now().Add(3 * time.Minute)
	var resultRequest, child *roleProfileRequest
	for time.Now().Before(deadline) {
		r.mu.Lock()
		if len(w.requests) > len(reads)+1 {
			resultRequest = w.requests[len(reads)+1]
		}
		child = w.simplification.child
		r.mu.Unlock()
		if resultRequest != nil && child != nil {
			break
		}
		time.Sleep(time.Second)
	}
	if resultRequest == nil {
		c.failFor(w, "the architect sent no actual request carrying the generic task call's result")
		return
	}
	input, called := resultRequest.req.toolCall(proof.call, "task")
	text, isError, returned := resultRequest.req.toolResult(proof.call)
	evidence["dispatchResultRequest"], evidence["dispatchInput"], evidence["dispatchIsError"] = resultRequest.file, input, isError
	var args struct {
		Agent string `json:"agent"`
		Task  string `json:"task"`
		Tasks []struct {
			Agent string `json:"agent"`
			Task  string `json:"task"`
		} `json:"tasks"`
	}
	if json.Unmarshal(input, &args) != nil || !called || !returned || isError {
		c.failFor(w, "the actual generic task call or its successful result is missing (called %t, returned %t, error %t): %s", called, returned, isError, promptShown(text))
		return
	}
	agent, brief := args.Agent, args.Task
	if len(args.Tasks) == 1 {
		agent, brief = args.Tasks[0].Agent, args.Tasks[0].Task
	}
	if agent != "task" || brief != proof.brief {
		c.failFor(w, "the captured dispatch did not send the actual complete read result to the generic task agent")
		return
	}
	if child == nil {
		c.failFor(w, "no generic subagent sent its own request with the package persona and scratch scope within 3m")
		return
	}
	evidence["subagentRequest"], evidence["subagentTools"] = child.file, child.req.toolNames()
	complete := strings.Contains(child.req.userText(), proof.brief)
	evidence["subagentReceivedCompleteBrief"] = complete
	if !complete || len(child.req.Tools) == 0 {
		c.failFor(w, "the generic subagent's actual request lacks the complete package-persona brief or its normal tools")
		return
	}
	c.note("the ordinary architect read %s and its dispatch instructions and complete persona; generic task received that read result in request #%d (%s)", roleProfileSimplificationSkill, child.seq, child.file)
}

func (l *roleProfileLeg) rolePaths(c *roleProfileClaim, composer *prompts.Composer) []string {
	t := l.run.t
	var paths []string
	if c.role == claim.RoleController {
		controller, err := composer.ControllerPromptPaths(true)
		if err != nil {
			t.Fatal(err)
		}
		paths = controller
	} else {
		parts, err := composer.Compose(c.role, claim.IsTreeRoot(c.issue, c.tree))
		if err != nil {
			t.Fatal(err)
		}
		paths = parts.RolePromptPaths
	}
	info, err := runtime.LookupBackend(c.backend)
	if err != nil {
		t.Fatal(err)
	}
	if info.PromptPart != "" {
		paths = append(slices.Clone(paths), composer.Part(info.PromptPart))
	}
	return paths
}

func (l *roleProfileLeg) addressingPrefix(c *roleProfileClaim) string {
	if c.role == claim.RoleController {
		return DesignGateFragment(l.cfg.Gates.Steps())
	}
	architect, err := claim.NewToken(l.ptoken, c.tree, claim.RoleArchitect)
	if err != nil {
		l.run.t.Fatal(err)
	}
	return addressingFragment(l.ptoken, supervise.Claim{Token: c.token, Tree: c.tree, Issue: c.issue, Role: c.role}, architect, ghrepo.Repository{}, "", nil, nil)
}

func (l *roleProfileLeg) composed(paths []string) string {
	text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
	if err != nil {
		l.run.t.Fatal(err)
	}
	return text
}

func (l *roleProfileLeg) checkPrompts(c *roleProfileCheck) {
	r := l.run
	for _, w := range l.claims {
		first := w.first()
		if first == nil {
			c.failFor(w, "no first request to read")
			continue
		}
		paths := l.launchPaths(w)
		rolePart := w.sent(l.composed(paths))
		blocks := first.req.systemBlocks()
		found, err := locateContribution(blocks, rolePart, w.sent(l.deployment), l.addressingPrefix(w))
		w.result.Prompt = map[string]any{"systemBlocks": len(blocks), "roleBytes": len(rolePart), "roleSHA256": textDigest(rolePart), "parts": paths}
		if err != nil {
			c.failFor(w, "%s's first request does not carry the rebuilt composition of the %s: %v", w.token, w.slug, err)
			switch daemon := l.composed(paths); {
			case w.promptFile == "":
				c.note("%s: the daemon's prompt file for this launch could not be read", w.slug)
			case strings.Contains(w.promptFile, daemon):
				c.note("%s: the daemon's prompt file holds the rebuilt composition; the harness's request does not", w.slug)
			default:
				c.note("%s: the daemon's prompt file holds no rebuilt composition either", w.slug)
			}
			continue
		}
		var repositoryRole string
		if body, held := l.roleFile(w.role); held {
			repositoryRole = body
		}
		composed, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths, RepositoryRole: repositoryRole, Addressing: found.addressing, DeploymentInstructionsPath: l.instructions})
		if err != nil {
			r.t.Fatal(err)
		}
		want := w.sent(composed)
		w.contribution = &found
		if want != found.text {
			c.failFor(w, "%s's prompt is not runtime.ComposePrompt of its parts, its repository role file, its addressing and the instructions: they part at byte %d", w.token, commonReach(found.text, want))
		}
		w.result.Prompt["block"], w.result.Prompt["at"], w.result.Prompt["contributionBytes"] = found.block, found.at, len(found.text)
		w.result.Prompt["contributionSHA256"], w.result.Prompt["addressing"] = textDigest(found.text), found.addressing
		w.result.Prompt["harnessBefore"], w.result.Prompt["harnessAfter"] = found.before, found.after
		c.note("%s: system block %d, bytes %d-%d are the daemon's (%s composition %s, addressing, instructions); the harness's own %d bytes before and %d after are compared with nothing",
			w.slug, found.block, found.at, found.at+len(found.text), runtime.RebuiltRoleProfile, textDigest(rolePart)[:12], found.before, found.after)
	}
}

func (l *roleProfileLeg) checkSkills(c *roleProfileCheck) {
	e := l.run.expect
	for _, w := range l.claims {
		first := w.first()
		if first == nil {
			continue
		}
		var listed, ours, want []string
		if w.backend == runtime.BackendClaude {
			var found bool
			if listed, found = claudeListedSkills(l.searchable(w, first)); !found {
				c.failFor(w, "%s's request holds no Claude Code skill listing", w.token)
				continue
			}
			ours, want = intersect(listed, e.claudeUniverse), e.claudeRow(w.role)
		} else {
			var found bool
			if listed, found = ompListedSkills(first.req.systemText()); !found {
				c.failFor(w, "%s's system prompt holds no <skills> block", w.token)
				continue
			}
			ours, want = intersect(listed, e.ours), e.ompRow(w.row)
		}
		others := subtract(listed, ours)
		repository := intersect(others, l.run.skillNames())
		w.result.Skills = map[string]any{"listed": listed, "selected": ours, "want": want, "repository": repository, "others": subtract(others, repository)}
		if !slices.Equal(ours, want) {
			c.failFor(w, "%s lists %v of Legion's and community skills, where the rebuilt %s row is %v", w.token, ours, w.row, want)
			continue
		}
		c.note("%s lists the rebuilt %s row %v, and %d skills of other sources", w.slug, w.row, ours, len(listed)-len(ours))
	}
}

func (l *roleProfileLeg) searchable(w *roleProfileClaim, first *roleProfileRequest) string {
	system := first.req.systemText()
	if found, err := locateContribution(first.req.systemBlocks(), l.composed(l.launchPaths(w)), l.deployment, l.addressingPrefix(w)); err == nil {
		system = strings.Replace(system, found.text, "", 1)
	}
	var text strings.Builder
	text.WriteString(system)
	text.WriteString("\n" + latestSessionText(first.req))
	for _, tool := range first.req.tools() {
		text.WriteString("\n" + tool.Name + "\n" + tool.Description + "\n" + string(tool.InputSchema))
	}
	return text.String()
}

func (l *roleProfileLeg) checkAgents(c *roleProfileCheck) {
	e := l.run.expect
	for _, w := range l.claims {
		first := w.first()
		if first == nil {
			continue
		}
		selected := e.canonicalAgents()
		catalog := ""
		if w.backend == runtime.BackendClaude {
			catalog = latestSessionText(first.req)
			for _, tool := range first.req.tools() {
				catalog += " " + tool.Description
			}
		} else {
			var err error
			catalog, err = first.req.ompTaskCatalog()
			if err != nil {
				c.failFor(w, "%s's first request offers no task tool: %v", w.token, err)
				continue
			}
		}
		catalog = foldSpace(catalog)
		var offered []map[string]string
		for _, agent := range selected {
			if !agent.namedIn(catalog) || !strings.Contains(catalog, agent.describes()) {
				c.failFor(w, "%s's task agents do not offer %s as %s defines it (%s)", w.token, agent.name, agent.path, promptShown(agent.describes()))
				continue
			}
			offered = append(offered, map[string]string{"name": agent.name, "path": agent.path, "descriptionPrefix": agent.describes()})
		}
		w.result.Agents = offered
		c.note("%s offers %d rebuilt task agents, each by its definition's own description", w.slug, len(offered))
	}
}

func (l *roleProfileLeg) checkTools(c *roleProfileCheck) {
	e := l.run.expect
	for _, w := range l.claims {
		first := w.first()
		if first == nil {
			continue
		}
		names := first.req.toolNames()
		body := string(first.body)
		ask := "ask"
		if w.backend == runtime.BackendClaude {
			ask = "AskUserQuestion"
		}
		startText, dispatchFirst := strings.Contains(body, e.superpowersMarker), strings.Contains(body, e.dispatchFirstMarker)
		w.result.Tools, w.result.StartText, w.result.DispatchFirst = names, startText, dispatchFirst
		if slices.Contains(names, ask) {
			c.failFor(w, "%s offers %s, which no role the daemon launches offers", w.token, ask)
		}
		if startText {
			c.failFor(w, "%s's first request holds superpowers' start text", w.token)
		}
		if !dispatchFirst {
			c.failFor(w, "%s's first request holds no dispatch-first text, which every profile keeps", w.token)
		}
		c.note("%s offers %d tools, %s among them: %t; start text: %t; dispatch-first: %t", w.slug, len(names), ask, slices.Contains(names, ask), startText, dispatchFirst)
	}
}

func (r *roleProfileRun) otherSkills(c *roleProfileCheck) {
	reference := map[string][]string{}
	for _, result := range r.results {
		others, ok := result.Skills["others"].([]string)
		if !ok {
			continue
		}
		seen, held := reference[result.Backend]
		if !held {
			reference[result.Backend] = others
			c.note("%s launches list %v from other sources", result.Backend, others)
			continue
		}
		if !slices.Equal(seen, others) {
			c.fail("%s %s (%s) lists %v from other sources, where the run's first %s launch listed %v", result.Leg, result.Slug, result.Claim, others, result.Backend, seen)
		}
	}
}

func (r *roleProfileRun) controls(c *roleProfileCheck) {
	t := r.t
	overlay := filepath.Join(r.work, "control.yml")
	writeProofFile(t, overlay, roleProfileOverlay(roleProfileControlModel))
	extension := filepath.Join(r.expect.superpowers, ".pi", "extensions", "superpowers.ts")
	environ := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile, "PI_CONFIG_FILES=" + overlay,
		"TMPDIR=" + r.work, "OMP_SKIP_SETUP=1", "TERM=xterm-256color",
	}

	r.setControl("superpowers-session")
	mark := r.standin.last()
	sessions := t.TempDir()
	cmd := exec.Command(r.omp, "--mode", "rpc", "--no-extensions", "-e", extension, "--no-title", "--no-lsp", "--cwd", sessions, "--session-dir", sessions)
	cmd.Env = environ
	log := evidenceFile(t, filepath.Join(r.evidence, "control-superpowers-session.log"))
	cmd.Stdout, cmd.Stderr = log, log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the superpowers control's Oh My Pi: %v", err)
	}
	_, _ = io.WriteString(stdin, `{"type":"prompt","message":"Role profile control: end your turn."}`+"\n")
	if request := r.awaitControl("superpowers-session", mark); request == nil {
		c.fail("the ordinary session with superpowers' extension sent no request within 3m; its output is %s", filepath.Join(r.evidence, "control-superpowers-session.log"))
	} else if !strings.Contains(string(request.body), r.expect.superpowersMarker) {
		c.fail("the ordinary session with superpowers' extension sent request #%d without that package's start text, so the read that finds none in a role's is blind", request.seq)
	} else {
		c.note("an ordinary session with superpowers' extension holds its start text in request #%d (%s)", request.seq, request.file)
	}
	_ = stdin.Close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	r.setControl("default-tools-session")
	mark = r.standin.last()
	script := filepath.Join(r.work, "control-terminal.sh")
	var line strings.Builder
	line.WriteString("exec env -i")
	for _, pair := range environ {
		line.WriteString(" " + strconv.Quote(pair))
	}
	fmt.Fprintf(&line, " %s --no-extensions --no-title --no-lsp --cwd %s --session-dir %s %s\n", strconv.Quote(r.omp), sessions, sessions,
		strconv.Quote("Role profile control: end your turn."))
	writeProofFile(t, script, line.String())
	start := r.tmuxCommand("rp-ctrl", "new-session", "-d", "-x", "200", "-y", "50", "sh "+script)
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("start the default-tools control in a terminal: %v\n%s", err, out)
	}
	defer r.killTmux("rp-ctrl")
	if request := r.awaitControl("default-tools-session", mark); request == nil {
		c.fail("the session with the default tools in a terminal sent no request within 3m")
	} else if !slices.Contains(request.req.toolNames(), "ask") {
		c.fail("the session with the default tools in a terminal offers %v, no ask, so the read that finds none in a role's is blind", request.req.toolNames())
	} else {
		c.note("a session with the default tools in a terminal offers ask in request #%d (%s)", request.seq, request.file)
	}
	r.setControl("")
}

func (r *roleProfileRun) packageRemoved(c *roleProfileCheck) {
	t := r.t
	const packageName = "@sjawhar/pi-legion"
	expected := r.expect.canonicalAgents()
	observation := map[string]any{"package": packageName, "profile": r.profile}
	defer func() {
		observation["failures"] = c.failed
		body, err := json.MarshalIndent(observation, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, "package-removal.json"), body, 0o644)
		}
		if err != nil {
			c.fail("write package-removal.json: %v", err)
		}
	}()
	var canonical []map[string]string
	for _, agent := range expected {
		canonical = append(canonical, map[string]string{"name": agent.name, "description": agent.description, "path": agent.path})
	}
	observation["expectedCanonicalAgents"] = canonical
	cwd, sessions := t.TempDir(), t.TempDir()
	entries, err := os.ReadDir(cwd)
	if err != nil || len(entries) != 0 {
		c.fail("the package-removal session has no empty scratch cwd: %v (%d entries)", err, len(entries))
		return
	}
	observation["cwd"], observation["cwdEntriesBefore"], observation["sessionDir"] = cwd, len(entries), sessions
	environ := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile}
	if mark := os.Getenv(rigRunEnv); mark != "" {
		environ = append(environ, rigRunEnv+"="+mark)
	}
	type plugin struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Enabled bool   `json:"enabled"`
	}
	list := func(stage string) (map[string]plugin, bool) {
		cmd := exec.Command(r.omp, "plugin", "list", "--json")
		cmd.Dir, cmd.Env = cwd, environ
		out, err := cmd.Output()
		if err != nil {
			c.fail("read the proof-owned profile's plugins %s removal: %v", stage, err)
			return nil, false
		}
		var listing struct {
			NPM []plugin `json:"npm"`
		}
		if err := json.Unmarshal(out, &listing); err != nil {
			c.fail("decode the native plugin listing %s removal: %v", stage, err)
			return nil, false
		}
		observation["plugins"+stage] = json.RawMessage(out)
		plugins := map[string]plugin{}
		for _, installed := range listing.NPM {
			plugins[installed.Name] = installed
		}
		return plugins, true
	}
	before, ok := list("Before")
	if !ok {
		return
	}
	legion, envoy := before[packageName], before["@sjawhar/pi-envoy"]
	unpacked := filepath.Join(r.work, "pi-legion")
	target, targetErr := filepath.EvalSymlinks(legion.Path)
	expectedTarget, expectedErr := filepath.EvalSymlinks(unpacked)
	home, homeErr := filepath.EvalSymlinks(r.home)
	installedDir, installedErr := filepath.EvalSymlinks(filepath.Dir(legion.Path))
	pathErr := errors.Join(targetErr, expectedErr, homeErr, installedErr)
	if pathErr != nil || !legion.Enabled || !strings.HasPrefix(installedDir+string(os.PathSeparator), home+string(os.PathSeparator)) || target != expectedTarget {
		c.fail("native pi-legion path %q resolves to %q (%v), not installProofPlugins' proof-owned %s", legion.Path, target, pathErr, unpacked)
		return
	}
	if !envoy.Enabled || envoy.Path == "" {
		c.fail("the proof-owned profile has no enabled pi-envoy to retain")
		return
	}
	observation["installedPath"], observation["unpackedPath"], observation["retainedEnvoyPath"] = legion.Path, unpacked, envoy.Path
	uninstall := exec.Command(r.omp, "plugin", "uninstall", packageName, "--json")
	uninstall.Dir, uninstall.Env = cwd, environ
	out, err := uninstall.CombinedOutput()
	observation["uninstallCommand"], observation["uninstallOutput"] = uninstall.Args, string(out)
	if err != nil {
		c.fail("native plugin uninstall of %s failed: %v: %s", packageName, err, out)
		return
	}
	if err := os.RemoveAll(unpacked); err != nil {
		c.fail("physically remove installProofPlugins' unpacked %s: %v", unpacked, err)
		return
	}
	absent := true
	for field, path := range map[string]string{"installedPathAbsent": legion.Path, "unpackedPathAbsent": unpacked} {
		_, err := os.Lstat(path)
		missing := errors.Is(err, fs.ErrNotExist)
		observation[field] = missing
		if !missing {
			c.fail("%s still exists or its absence cannot be read after native uninstall: %v", path, err)
			absent = false
		}
	}
	after, ok := list("After")
	if !ok {
		return
	}
	if _, retained := after[packageName]; retained {
		c.fail("the native plugin listing still contains %s after uninstall", packageName)
		return
	}
	kept := after["@sjawhar/pi-envoy"]
	if _, err := os.Stat(kept.Path); err != nil || !kept.Enabled || kept.Path != envoy.Path {
		c.fail("pi-envoy was not retained at its actual installed path %s: %v", envoy.Path, err)
		return
	}
	observation["envoyRetained"] = true
	if !absent {
		return
	}
	overlay := filepath.Join(r.work, "package-removal-model.yml")
	writeProofFile(t, overlay, roleProfileOverlay(roleProfileControlModel))
	r.setControl("pi-legion-package-removed")
	defer r.setControl("")
	mark := r.standin.last()
	cmd := exec.Command(r.omp, "--mode", "rpc", "--no-title", "--no-lsp", "--cwd", cwd, "--session-dir", sessions)
	cmd.Dir = cwd
	cmd.Env = append(environ, "PI_CONFIG_FILES="+overlay, "TMPDIR="+r.work, "OMP_SKIP_SETUP=1", "TERM=xterm-256color",
		"ENVOY_URL="+r.listener, "ENVOY_TOKEN_FILE="+r.envoyTokenFile, "ENVOY_NATS_URL="+r.natsURL)
	logPath := filepath.Join(r.evidence, "control-pi-legion-package-removed.log")
	log := evidenceFile(t, logPath)
	cmd.Stdout, cmd.Stderr = log, log
	stdin, err := cmd.StdinPipe()
	if err != nil {
		c.fail("open the package-removal session's input: %v", err)
		return
	}
	observation["argv"], observation["modelOverlay"], observation["log"] = cmd.Args, overlay, logPath
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		c.fail("start the actual package-removal session: %v", err)
		return
	}
	defer func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if _, err := io.WriteString(stdin, `{"type":"prompt","message":"Role profile package-removal control: end your turn."}`+"\n"); err != nil {
		c.fail("prompt the actual package-removal session: %v", err)
		return
	}
	request := r.awaitControl("pi-legion-package-removed", mark)
	if request == nil {
		c.fail("the actual package-removal session sent no request within 3m; absence is unproved; see %s", logPath)
		return
	}
	observation["request"], observation["tools"] = request.file, request.req.toolNames()
	_, taskOffered := request.req.tool("task")
	observation["taskToolOffered"] = taskOffered
	if err := request.req.withoutCanonicalAgents(expected); err != nil {
		c.fail("the actual package-removal request cannot prove agent absence: %v", err)
		return
	}
	observation["canonicalAgentsAbsent"] = true
	c.note("native uninstall removed %s at %s and %s, retaining pi-envoy; fresh ordinary request #%d offers task and none of the unchanged %d canonical IDs/descriptions (%s)",
		packageName, legion.Path, unpacked, request.seq, len(expected), request.file)
}

func (r *roleProfileRun) setControl(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.controlName = name
}

func (r *roleProfileRun) awaitControl(name string, mark int) *roleProfileRequest {
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		for _, request := range r.controlRequests[name] {
			if request.seq > mark {
				r.mu.Unlock()
				return request
			}
		}
		r.mu.Unlock()
		time.Sleep(time.Second)
	}
	return nil
}

func (r *roleProfileRun) attribute(request *roleProfileRequest) *anthropicBlock {
	r.mu.Lock()
	defer r.mu.Unlock()
	defer r.writeRequest(request)
	if request.kind == "count" || request.kind == "unreadable" {
		return nil
	}
	if request.req.Model == roleProfileControlModel {
		request.control = r.controlName
		if request.kind == "turn" && r.controlName != "" {
			r.controlRequests[r.controlName] = append(r.controlRequests[r.controlName], request)
		}
		return nil
	}
	if request.kind == "turn" && len(request.req.Tools) > 0 {
		user, parsed := "", false
		for _, parent := range r.registered {
			proof := parent.simplification
			if proof == nil {
				continue
			}
			if !parsed {
				user, parsed = request.req.userText(), true
			}
			if strings.Contains(user, proof.scope) {
				request.personaFor = parent
				if proof.child == nil {
					proof.child = request
				}
				return nil
			}
		}
	}
	system := request.req.systemText()
	if token := ownTopic(system, func(token string) bool { _, ok := r.registered[token]; return ok }); token != "" {
		request.claim = r.registered[token]
	} else if r.controller != nil && slices.ContainsFunc(r.controllerTexts, func(text string) bool { return strings.Contains(system, text) }) {
		request.claim = r.controller
	}
	c := request.claim
	if c == nil || request.kind != "turn" || len(request.req.Tools) == 0 {
		return nil
	}
	request.main = true
	c.requests = append(c.requests, request)
	return r.scripted(c, request)
}

func (r *roleProfileRun) scripted(c *roleProfileClaim, request *roleProfileRequest) *anthropicBlock {
	var path string
	switch n := len(c.requests); {
	case c.simplification != nil && n <= len(r.expect.simplificationReads):
		path = r.expect.simplificationReads[n-1].url
	case c.simplification != nil && n == len(r.expect.simplificationReads)+1:
		text, isError, found := request.req.toolResult(c.requests[n-2].toolUse)
		asset := r.expect.simplificationReads[n-2]
		catalog, err := request.req.ompTaskCatalog()
		generic := roleProfileAgent{name: "task", description: roleProfileGenericTaskDescription}
		if !found || isError || !strings.Contains(text, asset.text) || err != nil ||
			!generic.namedIn(catalog) || !strings.Contains(catalog, generic.describes()) {
			return nil
		}
		task, _ := request.req.tool("task")
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(task.InputSchema, &schema) != nil {
			return nil
		}
		c.simplification.brief = text + "\n\n" + c.simplification.scope
		item := map[string]any{"agent": "task", "name": "PackagePersona", "task": c.simplification.brief,
			"solutionSpace": "Read the supplied scratch diff using the complete package persona; no tools or edits are needed."}
		var input map[string]any
		if _, batch := schema.Properties["tasks"]; batch {
			input = map[string]any{"context": "Deterministic package-persona interface proof, pipeline mode.", "tasks": []map[string]any{item}}
		} else if _, single := schema.Properties["task"]; single {
			input = item
		} else {
			return nil
		}
		request.toolUse = "toolu_role_profile_" + strconv.Itoa(request.seq)
		c.simplification.call = request.toolUse
		block := anthropicToolUse(request.toolUse, "task", input)
		return &block
	case c.slug == "reviewer" && c.leg.spec.loadSkill && n == 1:
		path = "skill://" + roleProfileStructureAudit
	case c.slug == "controller" && c.leg.spec.readsSkills && n <= len(r.skills):
		path = r.skills[n-1].url()
	default:
		return nil
	}
	read, ok := request.req.tool("read")
	if !ok || !strings.Contains(string(read.InputSchema), `"path"`) {
		return nil
	}
	request.toolUse = "toolu_role_profile_" + strconv.Itoa(request.seq)
	block := anthropicToolUse(request.toolUse, "read", map[string]any{"path": path})
	return &block
}

func (r *roleProfileRun) writeRequest(request *roleProfileRequest) {
	who := "other"
	switch {
	case request.personaFor != nil:
		who = "simplification-" + request.personaFor.leg.spec.name + "-" + request.personaFor.slug
	case request.claim != nil:
		who = request.claim.leg.spec.name + "-" + request.claim.slug
	case request.control != "":
		who = "control-" + request.control
	}
	request.file = filepath.Join(r.evidence, "requests", fmt.Sprintf("%05d-%s-%s.json", request.seq, who, request.kind))
	_ = os.WriteFile(request.file, request.body, 0o644)
	line := fmt.Sprintf("%d\t%s\t%s\t%s\t%s\t%s\tmain=%t\n", request.seq, request.at.UTC().Format(time.RFC3339Nano), request.path, request.kind, request.req.Model, who, request.main)
	file, err := os.OpenFile(filepath.Join(r.evidence, "requests.tsv"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		_, _ = file.WriteString(line)
		_ = file.Close()
	}
}

type roleProfileResult struct {
	Runtime          string              `json:"runtime"`
	Leg              string              `json:"leg"`
	Profile          string              `json:"profile"`
	Simplification   map[string]any      `json:"simplificationPersona,omitempty"`
	Slug             string              `json:"launch"`
	Role             string              `json:"role"`
	Row              string              `json:"row"`
	Backend          string              `json:"backend"`
	Claim            string              `json:"claim"`
	Issue            string              `json:"issue,omitempty"`
	Request          string              `json:"firstRequest,omitempty"`
	Prompt           map[string]any      `json:"prompt,omitempty"`
	Skills           map[string]any      `json:"skills,omitempty"`
	Agents           []map[string]string `json:"agents,omitempty"`
	Tools            []string            `json:"tools,omitempty"`
	StartText        bool                `json:"superpowersStartText"`
	DispatchFirst    bool                `json:"dispatchFirstText"`
	SkillLoad        map[string]any      `json:"structureAuditLoad,omitempty"`
	RepositorySkills map[string]any      `json:"repositorySkills,omitempty"`
	Switch           map[string]any      `json:"switch,omitempty"`
	Main             map[string]any      `json:"main,omitempty"`
	Failures         []string            `json:"failures,omitempty"`
}

func (r *roleProfileRun) writeReport() {
	encoded, err := json.MarshalIndent(r.results, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.evidence, "report.json"), encoded, 0o644)
	}
	if err != nil {
		r.t.Errorf("write the report: %v", err)
	}
	failed := 0
	for _, result := range r.results {
		if len(result.Failures) > 0 {
			failed++
		}
	}
	fmt.Printf("   report: %d launches, %d with a failure: %s\n", len(r.results), failed, filepath.Join(r.evidence, "report.json"))
}

type roleProfileCheck struct {
	r      *roleProfileRun
	name   string
	failed int
}

func (r *roleProfileRun) check(name string, body func(c *roleProfileCheck)) {
	started := time.Now()
	fmt.Printf("== %s\n", name)
	c := &roleProfileCheck{r: r, name: name}
	body(c)
	if c.failed == 0 {
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
		return
	}
	fmt.Printf("FAIL %s: %d failures (%ds)\n", name, c.failed, int(time.Since(started).Seconds()))
}

func (c *roleProfileCheck) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

func (c *roleProfileCheck) fail(format string, args ...any) {
	c.failed++
	message := fmt.Sprintf(format, args...)
	fmt.Printf("   FAIL %s\n", message)
	c.r.t.Errorf("%s: %s", c.name, message)
}

func (c *roleProfileCheck) failFor(w *roleProfileClaim, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	w.result.Failures = append(w.result.Failures, c.name+": "+message)
	c.fail("%s: %s", w.name(), message)
}

func intersect(a, b []string) []string {
	var both []string
	for _, item := range a {
		if slices.Contains(b, item) {
			both = append(both, item)
		}
	}
	return both
}

func subtract(a, b []string) []string {
	var left []string
	for _, item := range a {
		if !slices.Contains(b, item) {
			left = append(left, item)
		}
	}
	return left
}

type roleProfileDispatch struct {
	url string
	log *os.File

	mu            sync.Mutex
	board         *liveDispatch
	project, repo string
}

func serveRoleProfileDispatch(t *testing.T, r *roleProfileRun) *roleProfileDispatch {
	t.Helper()
	d := &roleProfileDispatch{log: evidenceFile(t, filepath.Join(r.evidence, "dispatch-pane-calls.log")), repo: r.repo.String()}
	d.url = serveRoleProfileHTTP(t, r.bind, r.host, d)
	return d
}

func (d *roleProfileDispatch) use(board *liveDispatch, project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.board, d.project = board, project
}

func (d *roleProfileDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	d.mu.Lock()
	board, project := d.board, d.project
	d.mu.Unlock()
	daemon := strings.HasPrefix(req.UserAgent(), "legion-daemon/")
	if daemon && req.Method == http.MethodGet && req.URL.Path == "/api/v1/projects" && project != "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"key": project, "name": project, "default_repo": d.repo, "proven_sessions": false}})
		return
	}
	if daemon && board != nil {
		board.ServeHTTP(w, req)
		return
	}
	_, _ = fmt.Fprintf(d.log, "%s %s %s (%s)\n", time.Now().UTC().Format(time.RFC3339), req.Method, req.URL.RequestURI(), req.UserAgent())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"code":"NOT_FOUND","error":"the role-profile proof's Dispatch answers the daemon alone"}`)
}

type roleProfileExpectations struct {
	rows                                   map[string]map[string][]string
	ours                                   []string
	base                                   map[string]roleProfileAgent
	superpowers                            string
	superpowersMarker, dispatchFirstMarker string
	auditLines                             []string
	controllerTexts                        []string
	claudeUniverse                         []string
	simplificationReads                    []roleProfilePackageRead
	claudePlugins                          string
}

type roleProfilePackageRead struct {
	path, url, text string
}

func newRoleProfileExpectations(t *testing.T, root string) *roleProfileExpectations {
	t.Helper()
	e := &roleProfileExpectations{}
	e.rows = roleSkillRows(t, root)
	mark := func(source, name string) {
		if slices.Contains(e.ours, name) {
			return
		}
		if _, err := os.Stat(roleProfileSkillFile(root, source, name)); err != nil {
			t.Fatalf("find the %s skill %s (a community package's needs `bun install` at the checkout): %v", source, name, err)
		}
		e.ours = append(e.ours, name)
	}
	for _, sources := range e.rows {
		for source, names := range sources {
			for _, name := range names {
				mark(source, name)
			}
		}
	}
	slices.Sort(e.ours)
	agents := filepath.Join(root, "packages", "pi-legion")
	var err error
	if e.base, err = readAgents(filepath.Join(agents, "agents")); err != nil {
		t.Fatal(err)
	}
	if len(e.base) == 0 {
		t.Fatal("the unchanged checkout holds no canonical task agents")
	}
	for _, agent := range e.base {
		if agent.describes() == "" {
			t.Fatalf("canonical agent %s has no description in %s", agent.name, agent.path)
		}
	}
	for _, asset := range []string{"SKILL.md", "references/reviewer-dispatch.md", "references/personas/code-reuse-reviewer.md"} {
		path := filepath.Join(roleProfileSkillDir(root, "compound-engineering"), roleProfileSimplificationSkill, asset)
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the pinned simplification asset %s: %v", path, err)
		}
		if len(text) == 0 {
			t.Fatalf("the pinned simplification asset %s is empty", path)
		}
		e.simplificationReads = append(e.simplificationReads, roleProfilePackageRead{
			path: path, url: "skill://" + roleProfileSimplificationSkill + "/" + asset + ":raw", text: string(text),
		})
	}
	e.superpowers = filepath.Join(agents, "node_modules", "superpowers")
	if e.superpowersMarker, err = constString(filepath.Join(e.superpowers, ".pi", "extensions", "superpowers.ts"), "BOOTSTRAP_MARKER"); err != nil {
		t.Fatal(err)
	}
	if e.dispatchFirstMarker, err = constString(filepath.Join(root, "packages", "envoy-client", "src", "dispatch-first.ts"), "DISPATCH_FIRST_MARKER"); err != nil {
		t.Fatal(err)
	}
	_, body, err := frontmatter(filepath.Join(root, "skills", roleProfileStructureAudit, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			e.auditLines = append(e.auditLines, line)
		}
	}
	{
		paths, err := roleProfileComposer(t).ControllerPromptPaths(true)
		if err != nil {
			t.Fatal(err)
		}
		text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
		if err != nil {
			t.Fatal(err)
		}
		e.controllerTexts = append(e.controllerTexts, text, ompPromptForm(text))
		cut, err := workingWithLegionOf(text)
		if err != nil {
			t.Fatalf("the controller's composition: %v", err)
		}
		e.controllerTexts = append(e.controllerTexts, cut, ompPromptForm(cut))
	}
	return e
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, into)
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
}

func roleSkillRows(t *testing.T, root string) map[string]map[string][]string {
	t.Helper()
	var table map[string]json.RawMessage
	readJSON(t, filepath.Join(root, "packages", "pi-shared", "src", "role-skills.json"), &table)
	rows := map[string]map[string][]string{}
	for row, raw := range table {
		if row == "//" {
			continue
		}
		var sources map[string][]string
		if err := json.Unmarshal(raw, &sources); err != nil {
			t.Fatalf("the role skill table's row %s: %v", row, err)
		}
		rows[row] = sources
	}
	return rows
}

func roleProfileSkillDir(root, source string) string {
	if source == "legion" {
		return filepath.Join(root, "skills")
	}
	return filepath.Join(root, "packages", "pi-legion", "node_modules", source, "skills")
}

func roleProfileSkillFile(root, source, name string) string {
	return filepath.Join(roleProfileSkillDir(root, source), name, "SKILL.md")
}

func (e *roleProfileExpectations) ompRow(row string) []string {
	var names []string
	for _, skills := range e.rows[row] {
		names = append(names, skills...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (e *roleProfileExpectations) canonicalAgents() []roleProfileAgent {
	agents := make([]roleProfileAgent, 0, len(e.base))
	for _, name := range slices.Sorted(maps.Keys(e.base)) {
		agents = append(agents, e.base[name])
	}
	return agents
}

func (e *roleProfileExpectations) readClaude(t *testing.T, dir string) {
	t.Helper()
	e.claudePlugins = dir
	roots, err := filepath.Glob(filepath.Join(dir, "legion", "roles", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		skills, err := claudeSkills(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, skill := range skills {
			if !slices.Contains(e.claudeUniverse, skill.name) {
				e.claudeUniverse = append(e.claudeUniverse, skill.name)
			}
		}
	}
	slices.Sort(e.claudeUniverse)
	if len(e.claudeUniverse) == 0 {
		t.Fatalf("the claude-envoy build at %s holds no generated skill", dir)
	}
}

type roleProfileSkill struct {
	name   string
	hidden bool
}

func claudeSkills(root string) ([]roleProfileSkill, error) {
	var manifest struct {
		Name string `json:"name"`
	}
	raw, err := os.ReadFile(filepath.Join(root, ".claude-plugin", "plugin.json"))
	if err == nil {
		err = json.Unmarshal(raw, &manifest)
	}
	if err != nil {
		return nil, fmt.Errorf("the plugin manifest under %s: %w", root, err)
	}
	files, err := filepath.Glob(filepath.Join(root, "skills", "*", "SKILL.md"))
	if err != nil {
		return nil, err
	}
	var skills []roleProfileSkill
	for _, file := range files {
		hidden, err := skillHidden(file)
		if err != nil {
			return nil, err
		}
		skills = append(skills, roleProfileSkill{name: manifest.Name + ":" + filepath.Base(filepath.Dir(file)), hidden: hidden})
	}
	return skills, nil
}

func (e *roleProfileExpectations) claudeRow(role claim.Role) []string {
	var names []string
	for _, dir := range claudelaunch.RolePluginDirs(e.claudePlugins, role) {
		skills, _ := claudeSkills(dir)
		for _, skill := range skills {
			if !skill.hidden {
				names = append(names, skill.name)
			}
		}
	}
	slices.Sort(names)
	return names
}

func (c *roleProfileClaim) sent(text string) string {
	if c.backend == runtime.BackendOmp {
		return ompPromptForm(text)
	}
	return text
}

type roleProfileTokens struct{ *workflowTokenRecorder }

func (s roleProfileTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := s.workflowTokenRecorder.Token(ctx, role, owner)
	if err == nil && lease.Identity.Email == "" {
		lease.Identity.Email = "1+" + lease.Identity.Name + "@users.noreply.github.com"
	}
	return lease, err
}

func (l *roleProfileLeg) keepPanes(stop <-chan struct{}) {
	r := l.run
	dir := filepath.Join(r.evidence, "panes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmuxRun := func(args ...string) ([]byte, error) {
		cmd := r.tmuxCommand("legion-"+l.ptoken, args...)
		return cmd.Output()
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		listed, err := tmuxRun("list-panes", "-a", "-F", "#{pane_id}")
		if err != nil {
			continue
		}
		for _, pane := range strings.Fields(string(listed)) {
			if l.piped[pane] {
				continue
			}
			l.piped[pane] = true
			file := filepath.Join(dir, l.spec.name+"-"+strings.TrimPrefix(pane, "%")+".log")
			_, _ = tmuxRun("pipe-pane", "-t", pane, "cat >> '"+strings.ReplaceAll(file, "'", `'\''`)+"'")
		}
	}
}

func (l *roleProfileLeg) keepClaudeDir(c *roleProfileCheck, w *roleProfileClaim) {
	from := tmux.ClaudeConfigDir(l.stateDir, w.token)
	to := filepath.Join(l.run.evidence, "claims", l.spec.name+"-"+w.slug)
	kept := 0
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(to, rel)), 0o755); err != nil {
			return err
		}
		kept++
		return os.WriteFile(filepath.Join(to, rel), body, 0o644)
	})
	c.note("%s's Claude Code directory %s: %d files kept in %s (%v)", w.slug, from, kept, to, err)
}

func (l *roleProfileLeg) keepPromptFile(w *roleProfileClaim) string {
	text, err := os.ReadFile(runtime.SecretFilePath(l.stateDir, string(w.token)+"-"+runtime.SystemPromptFile))
	if err != nil {
		return ""
	}
	dir := filepath.Join(l.run.evidence, "claims", l.spec.name+"-"+w.slug)
	if err := os.MkdirAll(dir, 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "system-prompt.md"), text, 0o644)
	}
	return string(text)
}
