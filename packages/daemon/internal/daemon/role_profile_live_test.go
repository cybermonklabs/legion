//go:build e2e

// The driver of the two role-profile live proofs: scripts/e2e/role-profile-tmux.sh runs it in a
// Legion pod under the tmux runtime, with the implementer on Claude Code through worker_backends;
// scripts/e2e/role-profile-kind.sh runs it in a container on a throwaway kind cluster's network,
// under the Agent Sandbox runtime and gVisor, on the worker image of the checkout's own commit.
// Each script builds it with `-tags e2e` and names its runtime in LEGION_E2E_ROLE_RUNTIME.
//
// What it proves, for every role the daemon starts: the first main model request each role sends
// carries the prompt, the skills, the task agents and the tools its project's role_profile selects.
// It boots the whole daemon (run, the function `legion start` calls, startDaemonLoggingFor) seven
// times, eight under tmux, each on a legion.yaml the loader `legion start` runs reads
// (role_profile_config_test.go), while the stand-in GitHub serves the issues' repository as the leg
// names one copy of the scratch repository (role_profile_repository_live_test.go):
//
//   - `omitted`: a project whose file sets no role_profile;
//   - `main` (tmux alone): a second project whose file sets no role_profile, its panes on main's
//     plugins, the launches compareWithMain holds `omitted`'s to (role_profile_compare_live_test.go);
//   - `rebuilt`: a project whose file sets `role_profile: rebuilt`, its repository's role files
//     with no front matter;
//   - `legacy-after-rebuilt`: the rebuilt project's own state directory and claims, booted again on
//     a file that now sets `role_profile: legacy`, each claim relaunched: the switch back, named
//     explicitly;
//   - `rebuilt-replace` and `rebuilt-overlay`: a project each, whose file sets
//     `role_profile: rebuilt`, its repository's role files under front matter that says
//     `mode: replace`, and `mode: overlay`;
//   - `rebuilt-no-role-files`: a project whose file sets `role_profile: rebuilt`, its repository
//     holding no role file and no skill, which reads only the two launches its boot starts, the
//     controller and the sub-architect;
//   - `rebuilt-legion-role-files`: a project whose file sets `role_profile: rebuilt`, its
//     repository holding this checkout's own `.legion/roles/*.md`, which reads the controller,
//     the two architects, the planner, the implementer and the reviewer, and holds each one's
//     author-verification, CI-lane and architecture-record guidance to the file's part of its
//     request.
//
// Each fresh leg seeds one tree through the daemon's own start path (startRoles, the
// workflow engine's StartArchitect and StartPromotedWorker, as admission's promotion starts them):
// its root's architect and its planner, the architect of a child (a sub-architect, whose claim a
// previous daemon began launching), and on five more children in their phases the implementer, the
// tester, the reviewer, the merger and the implementer's retro; the daemon launches its controller
// itself (`controller: daemon`). The proof holds each start row the outbox would run
// (overrides.holdOutbox) and lets one through at a time, suspending each role through the
// operator's API once its first request is read, so at most three agents run at once on the
// pod or the node: the controller, the role under read, and for a moment the one before it.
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
//   - its system prompt holds runtime.ComposePrompt of the selected composer's parts for the role
//     (prompts.New on the leg's profile), the backend's part after them, the launch's addressing
//     and the deployment's instructions, byte for byte, and does not hold the other profile's
//     composition; the harness's own text around it is reported and compared with nothing;
//   - under rebuilt it holds its repository's .legion/roles/<role>.md, which the stand-in GitHub
//     serves for every role but the merger, after Legion's role text and before its addressing,
//     under a line that says the file applies except for the task, the handoff and the `legion`
//     operations, and under legacy no part of any; a file that says `mode: replace` stands in
//     place of all of Legion's role text but its Working with Legion section, and one that says
//     `mode: overlay` gives the launch the file with no front matter gives
//     (role_profile_repository_live_test.go);
//   - the skills it lists that are Legion's or a community package's are exactly the role's row
//     (rebuilt) or the legacy catalog (legacy), less each skill whose SKILL.md hides it; each other
//     skill but the controller's repository skills is the same across the run's launches of one
//     harness;
//   - its task tool offers each agent definition the profile selects, known by the description of
//     the file it is read from, and no definition the profile leaves out;
//   - it offers no `ask` (Oh My Pi) or `AskUserQuestion` (Claude Code), holds no superpowers start
//     text, and holds the dispatch-first text under each profile.
//
// And beyond those: the reviewer loads thermonuclear-code-quality through its own `read` tool in
// its launched session, the stand-in answering its first turn with that call; the rebuilt
// controller is offered its default repository's skills from `.omp/skills/` and `.claude/skills/`
// and reads each one's reference file through its own `read` tool, the stand-in answering its first
// turns with those calls; a peer message sent through the real listener from another role's
// session to the controller reaches a legacy controller's model and is dropped by a rebuilt one,
// which a person's message sent after it on the same route does reach; legacy and rebuilt offer
// each role the same tools; no file or setting of the run's deployment names `.legion/roles`;
// each of Legion's own `.legion/roles/*.md` maps kinds of issue to workflow skills; and, under
// tmux, two controls show the reads are not blind: an ordinary session with superpowers' own
// extension holds its start text, and a session with the default tools in a terminal offers `ask`.
package daemon

//ci:reads packages/pi-shared/src/role-skills.json roleSkillRows reads each role's row of the skill table
//ci:reads packages/pi-shared/src/legacy-skills.json newRoleProfileExpectations reads the legacy Legion skill catalog
//ci:reads packages/pi-shared/src/role-profile.ts newRoleProfileExpectations reads LEGACY_ONLY_AGENTS
//ci:reads skills/** newRoleProfileExpectations reads each Legion skill's front matter and the reviewer's structure audit
//ci:reads packages/pi-legion/agents/** newRoleProfileExpectations reads each task agent definition
//ci:reads packages/pi-legion/profiles/rebuilt/agents/** newRoleProfileExpectations reads the rebuilt profile's task agents
//ci:reads packages/envoy-client/src/dispatch-first.ts newRoleProfileExpectations reads the dispatch-first marker

import (
	"bytes"
	"context"
	"encoding/json"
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
	"k8s.io/client-go/kubernetes"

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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The variables the scripts hand the driver beyond the live proofs' own (LEGION_E2E_NATS_URL,
// LEGION_E2E_DAEMON_LOG, LEGION_OMP_PATH, LEGION_TEST_PG_DSN). README.md beside the scripts says
// what each script sets.
const (
	roleProfileRuntimeEnv  = "LEGION_E2E_ROLE_RUNTIME"
	roleProfileControlEnv  = "LEGION_E2E_ROLE_PROFILE_CONTROL"
	roleProfileListenerEnv = "LEGION_E2E_LISTENER_BIN"
)

// roleProfileStructureAudit is the skill the reviewer loads by name, its list not showing it.
const roleProfileStructureAudit = "thermonuclear-code-quality"

// Each launch's wait for its first request: a pane's start (paneReady) under tmux, and a pod's
// creation, its workspace-init and its launcher's start of the role on a kind node.
var roleProfileFirstRequest = map[string]time.Duration{"tmux": 6 * time.Minute, "kubernetes": 15 * time.Minute}

// roleProfileLegSpec is one boot of the daemon: the setting its file names ("" leaves the key
// out), the catalog that setting selects, and, for the switch back, the leg whose project, state
// and claims it boots again.
type roleProfileLegSpec struct {
	name                   string
	setting                string
	profile                config.RoleProfile
	after                  string
	switchCheck, loadSkill bool
	// main runs the leg's launches on main's plugins rather than this checkout's (tmux alone): the
	// launches compareWithMain reads as main's.
	main bool
	// copy is the copy of the scratch repository the stand-in GitHub serves the leg's daemon
	// (role_profile_repository_live_test.go).
	copy roleProfileCopy
	// readsSkills has the stand-in answer the controller's first turns with its reads of its
	// repository skills' reference files (controllerSkills).
	readsSkills bool
	// launches names the launches the leg reads, nil for every one of roleProfileRoles; every
	// other start stays held. The controller and the sub-architect start at the boot, so a list
	// names both.
	launches []string
}

var roleProfileLegs = []roleProfileLegSpec{
	{name: "omitted", profile: config.RoleProfileLegacy, switchCheck: true, loadSkill: true, copy: roleProfileCopyPlain},
	{name: "main", profile: config.RoleProfileLegacy, main: true, copy: roleProfileCopyPlain},
	{name: "rebuilt", setting: "rebuilt", profile: config.RoleProfileRebuilt, switchCheck: true, loadSkill: true, copy: roleProfileCopyPlain, readsSkills: true},
	{name: "legacy-after-rebuilt", setting: "legacy", profile: config.RoleProfileLegacy, after: "rebuilt", copy: roleProfileCopyPlain},
	{name: "rebuilt-replace", setting: "rebuilt", profile: config.RoleProfileRebuilt, copy: roleProfileCopyReplace},
	{name: "rebuilt-overlay", setting: "rebuilt", profile: config.RoleProfileRebuilt, copy: roleProfileCopyOverlay},
	{name: "rebuilt-no-role-files", setting: "rebuilt", profile: config.RoleProfileRebuilt, copy: roleProfileCopyNoFiles,
		launches: []string{"controller", "sub-architect"}},
	{name: "rebuilt-legion-role-files", setting: "rebuilt", profile: config.RoleProfileRebuilt, copy: roleProfileCopyLegion,
		launches: []string{"controller", "sub-architect", "root-architect", "planner", "implementer", "reviewer"}},
}

// roleProfileRole is one launch of a leg: its name in the report, the issue it is on (1 is the
// tree's root, 0 is none), its role, the row of the skill table it takes, and its issue's phase.
type roleProfileRole struct {
	slug  string
	issue int
	role  claim.Role
	row   string
	phase phase.Phase
}

// roleProfileRoles is every launch of a leg, in the order the proof reads them.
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
func TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newRoleProfileRun(t)
	defer r.writeReport()
	legs := map[string]*roleProfileLeg{}
	var booted []*roleProfileLeg
	for _, spec := range roleProfileLegs {
		if spec.main && !r.tmux {
			continue
		}
		leg := r.newLeg(spec, legs[spec.after])
		legs[spec.name] = leg
		booted = append(booted, leg)
		leg.drive()
	}
	if main := legs["main"]; main != nil {
		r.check("omitted-launch-inputs-are-main-but-the-changed-part-lines", func(c *roleProfileCheck) { r.compareWithMain(c, legs["omitted"], main) })
	}
	r.check("legacy-and-rebuilt-offer-each-role-the-same-tools", func(c *roleProfileCheck) { r.toolParity(c, legs["omitted"], legs["rebuilt"]) })
	r.check("rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text", func(c *roleProfileCheck) {
		r.replaceHoldsItsFile(c, legs["rebuilt-replace"], legs["rebuilt"])
	})
	r.check("rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter", func(c *roleProfileCheck) {
		r.overlayIsPlain(c, legs["rebuilt-overlay"], legs["rebuilt"])
	})
	r.check("every-other-source-gives-each-launch-the-same-skills", r.otherSkills)
	r.check("no-deployment-file-or-setting-names-the-repository-role-files", func(c *roleProfileCheck) { r.noDeploymentPointer(c, booted) })
	r.check("legions-own-role-files-map-kinds-of-issue-to-skills-and-send-to-no-other-file", r.legionRoleFiles)
	if r.tmux {
		r.check("the-start-text-and-ask-reads-see-what-a-control-holds", r.controls)
	}
}

// ---- the run ----------------------------------------------------------------------------------------

// roleProfileRun is one run of the proof: what every leg shares — the store, the run's services
// and the expectations read from the checkout — and what the stand-in attributes requests by.
type roleProfileRun struct {
	t        *testing.T
	runtime  string
	tmux     bool
	root     string
	evidence string
	work     string
	control  string
	// host is the address every launch reaches the run's services at, and bind the one they
	// listen on: loopback under tmux, the driver container's own address on the kind network
	// (with every interface bound) under kubernetes.
	host, bind string
	dsn        string
	st         *store.Store
	natsURL    string
	listener   string
	envoyToken string
	standin    *roleProfileStandin
	front      *roleProfileDispatch
	github     string
	repo       ghrepo.Repository
	branch     string
	head       string
	// repoSuffix tells this run's repository role files (repoRole) and skills from any other
	// run's; repoReads is each read of a role file the daemon made, and treeReads each of a tree
	// or a blob, under mu.
	repoSuffix string
	repoReads  []string
	treeReads  []string
	// The scratch repository (role_profile_repository_live_test.go): its skills, its objects, each
	// copy of it, and the copy the stand-in GitHub serves now, under mu.
	skills  []roleProfileRepoSkill
	scratch *roleProfileScratch
	copies  map[roleProfileCopy]roleProfileCopyTree
	serving roleProfileCopy
	// instructions is the deployment's instructions file every leg's legion.yaml names.
	instructions      string
	operatorTokenFile string
	envoyTokenFile    string
	dispatchTokenFile string
	expect            *roleProfileExpectations

	// Under tmux: the Oh My Pi and the `legion` panes run, the run's Oh My Pi home and profile,
	// Claude Code and what a Claude Code pane needs, and the tmux socket directory.
	omp, legion, home, profile            string
	claude, bun, claudePlugins, claudeKey string
	claudeModel                           string
	tmuxDir                               string
	// paneTmp is the TMPDIR every pane is told: a directory short enough for the unix socket a
	// Claude Code pane's `legion claude-bridge` binds below it (legion-claude-<n>/inbox.sock),
	// which the run's own work directory, deep under the test's temporary directory, is not.
	paneTmp string
	// main's launches (tmux alone): the tree of this checkout's fork point from main, a work
	// directory of their own, the Oh My Pi home holding main's two plugins, and main's
	// claude-envoy plugins.
	mainTree, mainWork, mainHome, mainClaudePlugins string
	// Under kubernetes: the cluster and the head's worker image, and the session database's URL
	// every pod's Oh My Pi opens.
	kubeconfig, kubeContext, image, sessionDSN string
	kube                                       kubernetes.Interface

	mu sync.Mutex
	// registered is each claim the leg running now holds, by token, and controller its
	// controller: what the stand-in attributes a request to. controllerTexts is the controller's
	// composition under each profile, and the rebuilt one's cut for a repository file that says
	// `mode: replace`, which tells its request from a host's side request.
	registered      map[string]*roleProfileClaim
	controller      *roleProfileClaim
	controllerTexts []string
	// controlName is the control running now ("" for none), and controlRequests each control's
	// turns.
	controlName     string
	controlRequests map[string][]*roleProfileRequest
	results         []*roleProfileResult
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
		fmt.Printf("   negative control %q: this run must fail where that control says (scripts/e2e/README.md)\n", r.control)
	}

	r.dsn = testDSN(t)
	ctx := context.Background()
	var err error
	if r.st, err = store.Open(ctx, r.dsn); err != nil {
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
	// The deployment's instructions: the proof's own text, which every launch's prompt ends with
	// (runtime.ComposePrompt), so the read knows where the daemon's contribution stops.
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

// roleProfileEnv is the variable name, which the run's script sets.
func roleProfileEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is unset; the proof's script sets it (scripts/e2e/README.md, the role-profile proofs)", name)
	}
	return value
}

// secretFile writes body into a 0600 file of the run's own named name, and answers its path.
func (r *roleProfileRun) secretFile(name, body string) string {
	path := filepath.Join(r.work, name)
	writeProofFile(r.t, path, body+"\n")
	return path
}

// heldPort holds a free TCP port on the IPv4 address bind and answers it with its listener.
func heldPort(t *testing.T, bind string) (*net.TCPListener, int) {
	t.Helper()
	listener, err := net.Listen("tcp4", net.JoinHostPort(bind, "0"))
	if err != nil {
		t.Fatalf("hold a port on %s: %v", bind, err)
	}
	return listener.(*net.TCPListener), listener.Addr().(*net.TCPAddr).Port
}

// startNATS runs the nats-server LEGION_E2E_NATS_BIN names, with JetStream, on every interface,
// for the pods to reach at host, and answers its URL. Under tmux the run's script starts one
// (scripts/e2e/lib/live-daemon-proof.sh) and this is not called.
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
	return "nats://" + address
}

// roleProfileDialable is whether a TCP connection to address opens within the bound.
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

// startListener runs the Envoy listener this checkout builds (LEGION_E2E_LISTENER_BIN), the one
// every launch registers with and the switch's message travels through, on a port held for it and
// handed over as its descriptor (ENVOY_LISTEN_FD), as testenvoy.Start does, bound where the
// launches reach it, with the run's bearer.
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
		// Under Kubernetes NATS_URLS names the nats-server this run started (startNATS) at r.host,
		// the bridge address the pods dial, which the listener's connect reads as another machine's
		// and refuses without the opt-in (packages/envoy/internal/bus/reach.go). Under tmux it is the
		// script's loopback server, and the guard stays on.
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
	t.Cleanup(func() { _ = cmd.Process.Signal(os.Interrupt); _ = cmd.Wait() })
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

// serveGitHub is GitHub's REST root as the daemon reads it: the issues' one repository, at its
// default branch's head, holding the files, trees and blobs of the copy of the scratch repository
// the running leg is served (serveRepoRole, serveTree, serveBlob); each issue branch the workflow
// creates there is taken; the GraphQL root knows no pull request; and, under kubernetes, the shared
// leak check's tarball every pod's launcher installs (liveLeakCheckMembers). Nothing else is
// answered, and nothing reaches github.com through it: the workspaces' clones are git's own, of
// the public repository.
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
		switch {
		case req.Method == http.MethodPost && path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/contents/.legion/roles/"):
			r.serveRepoRole(w, req, strings.TrimPrefix(path, repo+"/contents/.legion/roles/"))
		case req.Method == http.MethodGet && path == repo:
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q,"private":false}`, r.repo.String(), r.branch)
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

// prepareTmux builds what a pane runs: this checkout's `legion`, its two Oh My Pi plugins in a
// profile of the run's own routed to the stand-in, and the key command Claude Code's settings name.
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
	r.paneTmp = testtmp.Dir(t, "legion-claude-4294967295/inbox.sock")
	r.expect.readClaude(t, r.claudePlugins)
	fmt.Printf("   Oh My Pi %s with this checkout's plugins in profile %s; Claude Code %s, its plugins %s, model %s\n",
		r.omp, r.profile, r.claude, r.claudePlugins, r.claudeModel)
	// main's launches: main's pi-envoy and pi-legion, packed from main's tree as this checkout's
	// are, in a home of their own under the same profile name, and main's claude-envoy build.
	r.mainTree, r.mainClaudePlugins = roleProfileEnv(t, "LEGION_E2E_MAIN_TREE"), roleProfileEnv(t, "LEGION_E2E_MAIN_CLAUDE_PLUGIN_DIR")
	r.mainWork = filepath.Join(r.work, "main")
	r.mainHome = filepath.Join(r.mainWork, "omp-home")
	if err := os.MkdirAll(r.mainWork, 0o700); err != nil {
		t.Fatal(err)
	}
	installProofPlugins(t, r.mainTree, r.mainWork, r.mainHome, r.profile, r.omp)
	r.writeProfile(r.mainHome)
	fmt.Printf("   main's tree %s: its plugins in %s, its claude-envoy plugins %s\n", r.mainTree, r.mainHome, r.mainClaudePlugins)
}

// writeProfile writes the run's Oh My Pi profile files into home: the stand-in's providers and
// the overlay that routes every model role to it. An Oh My Pi build's `plugin install` need not
// make the profile's agent directory (the worker image's 18.18.6 does not), so it is made first.
func (r *roleProfileRun) writeProfile(home string) {
	t := r.t
	agent := filepath.Join(home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), roleProfileModels(r.standin.url))
	writeProofFile(t, filepath.Join(agent, "config.yml"), roleProfileOverlay(roleProfileModel)+"startup:\n  setupWizard: false\n")
}

// roleProfileModels is the Oh My Pi providers file every launch's Oh My Pi reads: Anthropic's
// provider on the stand-in, serving the roles' model and the controls' model.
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

// roleProfileOverlay is the settings every launch runs under: each model role on model, no
// provider the stand-in does not serve, and no retry onto another model.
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

// prepareKubernetes reads the cluster the script made and puts the pods' model route in it: the
// ConfigMap the run's legion.yaml mounts in every pod (roleProfileFile.Kubernetes).
func (r *roleProfileRun) prepareKubernetes() {
	t := r.t
	r.kubeconfig, r.kubeContext = roleProfileEnv(t, "LEGION_E2E_KUBECONFIG"), roleProfileEnv(t, "LEGION_E2E_KUBE_CONTEXT")
	r.image, r.sessionDSN = roleProfileEnv(t, "LEGION_E2E_IMAGE"), roleProfileEnv(t, "LEGION_E2E_SESSION_DSN")
	// The proof creates Sandboxes, so it runs only on the kind cluster its script made.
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
	r.apply(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: roleProfileRouteConfigMap, Namespace: roleProfileNamespace},
		Data:       map[string]string{"models.yml": roleProfileModels(r.standin.url), "overlay.yml": roleProfileOverlay(roleProfileModel)},
	})
	fmt.Printf("   cluster %s; worker image %s; the pods' model route is ConfigMap %s/%s, their sessions in the run's database\n",
		r.kubeContext, r.image, roleProfileNamespace, roleProfileRouteConfigMap)
}

// roleProfileRouteConfigMap is the ConfigMap holding the kind proof's model route.
const roleProfileRouteConfigMap = "role-profile-route"

// apply creates object in the cluster, or replaces the one there.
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

// hideStructureAudit is the negative control `hidden-skill`: the run's installed pi-envoy loses
// its thermonuclear-code-quality skill before any role starts, so the reviewer's load of it must
// fail. A run of this control fails at the reviewer's check, and nowhere it does not say.
func (r *roleProfileRun) hideStructureAudit() {
	t := r.t
	if !r.tmux {
		t.Fatalf("the hidden-skill control removes the skill from the run's own Oh My Pi profile, which only the tmux proof installs")
	}
	// Oh My Pi installs a plugin as a link into the profile's node_modules, to the directory the
	// install named (installProofPlugins' unpacked pack), so the skill is looked for below each
	// installed pi-envoy's real directory.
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

// ---- a leg --------------------------------------------------------------------------------------

// roleProfileLeg is one boot of the daemon on one setting.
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
	// expected is the composer of the leg's profile, other the other profile's.
	expected, other *prompts.Composer

	mu       sync.Mutex
	released map[string]bool
	// piped is each pane of the leg's tmux server whose output keepPanes writes.
	piped map[string]bool
	// misses counts the launches in a row that sent no first request, so a leg whose launches all
	// fail stops waiting for each in turn.
	misses int
	// home is the Oh My Pi home the leg's panes run in and claudePlugins its claude-envoy
	// plugins: this checkout's, or main's for the main leg.
	home, claudePlugins string
	// instructions is the deployment's instructions as the daemon copies them for the leg's
	// project (config.WriteDeploymentInstructions: a heading naming the project, a blank line and
	// the file), which every launch's prompt ends with, and deployment that copy's text.
	instructions, deployment string
	// configPath is the leg's legion.yaml.
	configPath string
}

// roleProfileClaim is one launch of a leg.
type roleProfileClaim struct {
	leg *roleProfileLeg
	roleProfileRole
	token   claim.Token
	issue   string
	tree    string
	backend runtime.Backend
	// requests is every main request of the launch, in order; result what the report says of it.
	requests []*roleProfileRequest
	result   *roleProfileResult
	// contribution is where checkPrompts found the daemon's text in the first request.
	contribution *roleProfileContribution
	// promptFile is the text of the prompt file the daemon wrote for the launch whose first
	// request the driver read (runtime.WriteSystemPrompt), "" where none could be read.
	promptFile string
}

func (c *roleProfileClaim) name() string { return c.leg.spec.name + " " + c.slug }

// first is the launch's first main request, nil while it has sent none.
func (c *roleProfileClaim) first() *roleProfileRequest {
	c.leg.run.mu.Lock()
	defer c.leg.run.mu.Unlock()
	if len(c.requests) == 0 {
		return nil
	}
	return c.requests[0]
}

// count is how many main requests the launch has sent.
func (c *roleProfileClaim) count() int {
	c.leg.run.mu.Lock()
	defer c.leg.run.mu.Unlock()
	return len(c.requests)
}

func (r *roleProfileRun) newLeg(spec roleProfileLegSpec, before *roleProfileLeg) *roleProfileLeg {
	t := r.t
	l := &roleProfileLeg{run: r, spec: spec, released: map[string]bool{}, piped: map[string]bool{}, dir: filepath.Join(r.evidence, "legs", spec.name)}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if before == nil {
		l.project = "R" + randomSuffix(t)[:8]
		l.stateDir = shortTempDir(t)
		l.board = newLiveDispatch(t, l.project)
	} else {
		l.project, l.stateDir, l.board = before.project, before.stateDir, before.board
	}
	l.home, l.claudePlugins = r.home, r.claudePlugins
	if spec.main {
		l.home, l.claudePlugins = r.mainHome, r.mainClaudePlugins
	}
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
	l.expected, l.other = roleProfileComposer(t, spec.profile), roleProfileComposer(t, otherProfile(spec.profile))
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
			Leg: spec.name, Setting: spec.setting, Profile: spec.profile.Word(), Slug: role.slug, Role: string(role.role),
			Row: role.row, Backend: string(c.backend), Claim: string(c.token), Issue: c.issue, Runtime: r.runtime,
		}
		r.results = append(r.results, c.result)
		l.claims = append(l.claims, c)
	}
	return l
}

// roleProfileComposer is the composer of profile over a snapshot directory of its own: the same
// embedded parts the daemon's boot snapshots (prompts.New), read apart from the daemon's.
func roleProfileComposer(t *testing.T, profile config.RoleProfile) *prompts.Composer {
	t.Helper()
	c, err := prompts.New(t.TempDir(), profile)
	if err != nil {
		t.Fatalf("snapshot the %s catalog: %v", profile.Word(), err)
	}
	return c
}

// issue is the key of the leg's issue numbered n.
func (l *roleProfileLeg) issue(n int) string { return l.project + "-" + strconv.Itoa(n) }

// claim is the leg's launch named slug.
func (l *roleProfileLeg) claim(slug string) *roleProfileClaim {
	for _, c := range l.claims {
		if c.slug == slug {
			return c
		}
	}
	l.run.t.Fatalf("the proof has no launch %s", slug)
	return nil
}

// reads is whether the leg reads its launch named slug (roleProfileLegSpec.launches).
func (l *roleProfileLeg) reads(slug string) bool {
	return slices.ContainsFunc(l.claims, func(c *roleProfileClaim) bool { return c.slug == slug })
}

// drive is the leg, check by check.
func (l *roleProfileLeg) drive() {
	r := l.run
	name := l.spec.name
	r.check(name+"-boot", l.boot)
	if l.spec.main {
		// main's launches are read against this checkout's by compareWithMain alone.
		l.captureFresh()
		l.stop()
		return
	}
	if l.spec.after == "" {
		l.captureFresh()
	} else {
		r.check(name+"-each-relaunched-role-sends-its-first-request", l.captureRelaunched)
	}
	r.check(name+"-each-prompt-is-the-selected-composition", l.checkPrompts)
	r.check(name+"-each-role-holds-its-repository-role-file-as-its-setting-says", l.checkRepositoryRoles)
	if l.spec.profile == config.RoleProfileRebuilt && l.spec.copy != roleProfileCopyNoFiles {
		r.check(name+"-each-repository-role-file-follows-the-precedence-line", l.checkPrecedence)
	}
	if l.spec.copy == roleProfileCopyLegion {
		r.check(name+"-each-role-takes-its-repository-guidance-from-its-legion-file", l.checkLegionGuidance)
	}
	r.check(name+"-each-role-lists-its-selected-skills", l.checkSkills)
	r.check(name+"-each-role-offers-its-selected-task-agents", l.checkAgents)
	r.check(name+"-no-role-offers-ask-or-holds-a-start-text-its-profile-drops", l.checkTools)
	l.stop()
}

// boot writes the leg's file, loads it as `legion start` does, seeds a fresh leg, registers the
// leg's launches with the stand-in and boots the daemon.
func (l *roleProfileLeg) boot(c *roleProfileCheck) {
	r := l.run
	t := r.t
	port := holdPortOn(t, r.bindAll())
	f := roleProfileFile{
		Dir: l.dir, Project: l.project, Setting: l.spec.setting, StateDir: l.stateDir, DSN: r.dsn,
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
		}
	}
	path := writeRoleProfileConfig(t, f)
	l.configPath = path
	l.cfg = loadRoleProfileConfig(t, path)
	if got := l.cfg.Projects[l.cfg.Project].RoleProfile.Word(); got != l.spec.profile.Word() {
		c.fail("%s loads the %s catalog, where its role_profile %q names %s", path, got, l.spec.setting, l.spec.profile.Word())
	}
	c.note("project %s, role_profile %q in %s, which the loader reads as the %s catalog; state %s",
		l.project, l.spec.setting, path, l.cfg.Projects[l.cfg.Project].RoleProfile.Word(), l.stateDir)
	c.note("the stand-in GitHub serves %s as the scratch repository's %s copy, root tree %s", r.repo, l.spec.copy, r.serve(l.spec.copy))
	r.front.use(l.board, l.project)
	if l.spec.after == "" {
		l.seed(c)
	}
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

// bindAll is the address the daemon's API is bound at: loopback under tmux, every interface
// under kubernetes, where the pods reach it at host (daemon_url) and the driver at loopback.
func (r *roleProfileRun) bindAll() string {
	if r.tmux {
		return "127.0.0.1"
	}
	return "0.0.0.0"
}

// daemonEnviron is the daemon's own environment under tmux, which every pane is told the
// allow-listed part of (tmux.PaneEnvironment): the run's Oh My Pi home and profile, the tmux
// socket directory, and what boot resolves Oh My Pi and Claude Code from.
func (l *roleProfileLeg) daemonEnviron() []string {
	r := l.run
	environ := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + l.home, "OMP_PROFILE=" + r.profile, "TMUX_TMPDIR=" + r.tmuxDir,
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

// tmuxRuntime is the tmux runtime boot's factory (tmuxRuntime, daemon.go) builds, from the same
// options (tmuxOptions) and launchers (resolveLaunchers, Oh My Pi's included), with the pane's
// `legion` this checkout's rather than this test binary. It hands no gh bundle source: the panes
// of this proof push nothing, as a daemon with no GitHub Apps hands none.
func (l *roleProfileLeg) tmuxRuntime(environ []string, lookup func(string) (string, bool), getenv func(string) string, log *slog.Logger) runtimeFactory {
	r := l.run
	return func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source,
		_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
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
		dispatchFile, err := runtime.WriteDispatchTokenFile(l.cfg.StateDir, strings.TrimSpace(string(token)))
		if err != nil {
			return nil, err
		}
		opts := tmuxOptions(l.cfg, l.ptoken, launchers, "", dispatchFile, log)
		opts.StreamAddress, opts.Conns, opts.Environ = address, listener, environ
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

// claudeSettings writes each Claude Code launch's settings before its claim exists, as an
// operator's route does (scripts/e2e/clean-session-stop-tmux.sh): the daemon makes a claim's
// Claude Code directory only where it is missing, and Claude Code reads its model and its key
// command there.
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

// seed records the leg's tree as the daemon's start path leaves it, in one transaction whose
// commit runs its hooks (seedTransact): the root in planning holding its slot, with its spec's
// gate approved (as Dispatch shows it too), its architect started as a queued root's promotion
// starts one and its planner as a mid-phase member's; each worker's child in its own phase on an
// open pull request at the repository's head, holding a slot, its worker started the same way;
// and the sub-architect's child in planning, whose architect's claim a previous daemon began
// launching, which this boot relaunches (role_prompt_rule_live_test.go seeds one alike). No role
// prompt file is written below the state directory, so every launch runs the composed prompts.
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
	engine := workflow.New(records, engineConfig(l.cfg, "", nil), quietLogger())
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
		if err := records.PutIssue(ctx, tx, rootIssue); err != nil {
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
		if err := records.PutIssue(ctx, tx, issue(sub, phase.Planning, "B")); err != nil {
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
			member := issue(key, role.phase, string(rune('A'+role.issue)))
			if err := records.PutIssue(ctx, tx, member); err != nil {
				return err
			}
			number++
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: key, Repo: r.repo.String(), Number: number, Branch: "legion/" + key,
				HeadSHA: r.head, Base: r.branch, Failing: []string{},
			}); err != nil {
				return err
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

// hold is the leg's outbox hold (overrides.holdOutbox): a start row of a role the proof has not
// let through yet is put back, so the leg runs one launch at a time.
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

// release lets c's start row through the outbox's hold.
func (l *roleProfileLeg) release(c *roleProfileClaim) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released[c.issue+"/"+string(c.role)] = true
}

// register makes l the leg the stand-in attributes requests to.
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

// ---- reading each launch ------------------------------------------------------------------------

// captureFresh reads each launch of a seeded leg in turn: the controller and the sub-architect,
// which start at the boot, the controller's reads of its repository skills, then each held start
// let through alone, the switch while the root's architect runs, and the reviewer's load. A leg
// reads only the launches it names (roleProfileLegSpec.launches); one that names no root architect
// stops after the first two.
func (l *roleProfileLeg) captureFresh() {
	r := l.run
	name := l.spec.name
	controller, sub := l.claim("controller"), l.claim("sub-architect")
	r.check(name+"-the-controller-and-the-sub-architect-send-their-first-requests", func(c *roleProfileCheck) {
		l.awaitFirst(c, controller, 0)
		if l.awaitState(c, sub, "ready", "idle") {
			mark := r.standin.last()
			l.deliver(c, sub)
			l.awaitFirst(c, sub, mark)
		}
		l.suspend(c, sub)
		if !l.reads("root-architect") {
			l.suspend(c, controller)
		}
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
	if l.spec.switchCheck {
		r.check(name+"-the-controller-hears-another-session-as-its-profile-says", func(c *roleProfileCheck) { l.switchMessage(c, controller, root) })
	}
	r.check(name+"-each-phase-worker-sends-its-first-request", func(c *roleProfileCheck) {
		l.suspend(c, root)
		for _, slug := range []string{"planner", "implementer", "tester", "reviewer", "merger", "retro"} {
			if !l.reads(slug) {
				continue
			}
			w := l.claim(slug)
			l.release(w)
			l.awaitFirst(c, w, 0)
			if slug == "reviewer" && l.spec.loadSkill && w.first() != nil && w.first().toolUse != "" {
				l.awaitCount(c, w, 2)
			}
			l.suspend(c, w)
		}
		l.suspend(c, controller)
	})
	if l.spec.loadSkill {
		r.check(name+"-the-reviewer-loads-the-structure-audit-through-its-own-tool", l.reviewerLoad)
	}
}

// captureRelaunched reads each launch of the switch back: every claim of the earlier leg stands
// suspended, so each is relaunched on the new setting alone, the controller by the operator's
// resume (which its keeper hands the start message at its ready) and every other by a task
// delivered to it, which revives it.
func (l *roleProfileLeg) captureRelaunched(c *roleProfileCheck) {
	for _, w := range l.claims {
		mark := l.run.standin.last()
		if w.role == claim.RoleController {
			l.operator(c, w, "resume", nil)
		} else {
			l.deliver(c, w)
		}
		l.awaitFirst(c, w, mark)
		l.suspend(c, w)
	}
}

// awaitFirst waits for c's first main request, sent after the stand-in's request numbered mark,
// within the runtime's bound; a launch that fails meanwhile ends the wait naming its claim as the
// daemon lists it. Two launches in a row that send none stop the leg's waiting: what failed them
// is the evidence's to show, and each later wait would spend its whole bound on the same cause.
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
		defer func() { close(stop); <-done }()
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
		if held = l.listed(w.token); held != nil && held["state"] == string(supervise.StateFailed) {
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

// awaitCount waits for c's main requests to number n.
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

// awaitState waits for the daemon to list c in one of states, and answers whether it did.
func (l *roleProfileLeg) awaitState(c *roleProfileCheck, w *roleProfileClaim, states ...string) bool {
	bound := roleProfileFirstRequest[l.run.runtime]
	deadline := time.Now().Add(bound)
	var held map[string]any
	for time.Now().Before(deadline) {
		held = l.listed(w.token)
		state, _ := held["state"].(string)
		if slices.Contains(states, state) {
			return true
		}
		if state == string(supervise.StateFailed) {
			break
		}
		time.Sleep(time.Second)
	}
	shown, _ := json.Marshal(held)
	c.failFor(w, "%s did not reach %s within %s; the daemon lists it %s", w.token, strings.Join(states, " or "), bound, shown)
	return false
}

// listed is token as the operator's claim listing shows it now, nil where it shows none.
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

// checkLaunchProfile reads the actual launch's immutable row and the operator's listing.
// Root architects also have a state-route answer; controllers have only the operator answer.
// It runs after the launch's first real model request, not against a constructed response.
func (l *roleProfileLeg) checkLaunchProfile(c *roleProfileCheck, w *roleProfileClaim) {
	held := l.listed(w.token)
	want := l.spec.profile.Word()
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
		status, body := l.d.request(http.MethodGet, "/legion/v1/state", nil, false)
		var state api.State
		if status != http.StatusOK || json.Unmarshal(body, &state) != nil || state.Issues[w.issue].Architect == nil ||
			state.Issues[w.issue].Architect.LaunchProfile != want {
			c.failFor(w, "the root architect's state answer does not name its actual %s launch (HTTP %d)", want, status)
			return
		}
	}
	c.note("%s actual launch %d: operator and immutable row name profile %s", w.slug, generation, profile)
}

// session is the session the daemon lists for token, "" for none.
func (l *roleProfileLeg) session(token claim.Token) string {
	session, _ := l.listed(token)["session"].(string)
	return session
}

// deliver gives c a task of the proof's own through the operator's API, the route that revives a
// suspended claim (supervise's deliverResuming).
func (l *roleProfileLeg) deliver(c *roleProfileCheck, w *roleProfileClaim) {
	l.operator(c, w, "deliver", api.DeliverRequest{Task: "Role profile proof " + randomSuffix(l.run.t) + ": end your turn."})
}

// suspend ends c's process through the operator's API and waits, bounded, for the daemon to list
// it suspended, so the next launch runs alone.
func (l *roleProfileLeg) suspend(c *roleProfileCheck, w *roleProfileClaim) {
	if !l.operator(c, w, "suspend", nil) {
		return
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		state, _ := l.listed(w.token)["state"].(string)
		if state == string(supervise.StateSuspended) || state == string(supervise.StateFailed) || state == "" {
			return
		}
		time.Sleep(time.Second)
	}
	c.note("%s was not listed suspended within 3m of the operator's suspend; the next launch runs beside it", w.token)
}

// operator posts op on c's claim through the operator's API and answers whether the daemon took
// it (200, 201 or 202).
func (l *roleProfileLeg) operator(c *roleProfileCheck, w *roleProfileClaim, op string, body any) bool {
	status, answer := l.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(w.token)+"/"+op, body, true)
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusCreated {
		c.failFor(w, "the operator's %s of %s answered %d %s", op, w.token, status, answer)
		return false
	}
	return true
}

// stop suspends what still runs, stops the daemon and, under tmux, ends the project's private
// server.
func (l *roleProfileLeg) stop() {
	r := l.run
	if l.d != nil {
		l.d.stop()
	}
	if r.tmux {
		r.killTmux("legion-" + l.ptoken)
	}
}

// killTmux ends the private tmux server named socket under the run's socket directory.
func (r *roleProfileRun) killTmux(socket string) {
	cmd := r.tmuxCommand(socket, "kill-server")
	_ = cmd.Run()
}

func (r *roleProfileRun) tmuxCommand(socket string, args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", append([]string{"-L", socket}, args...)...)
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+r.tmuxDir)
	return cmd
}

// ---- the switch -------------------------------------------------------------------------------

// switchMessage sends the controller one peer message through the real listener, from the root
// architect's own session, then, on the same route and after it, a person's message, which the
// controller's inbound filter keeps under either profile. The person's message reaching the
// controller's model is the ordered probe: a legacy controller's model must have been shown the
// peer message too, and a rebuilt one's must not, up to and including the request that shows it
// the person's.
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
	for time.Now().Before(deadline) && (shownPerson == nil || (l.spec.profile == config.RoleProfileLegacy && shownPeer == nil)) {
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
		c.failFor(controller, "no request of the controller's model showed the person's message %s within 4m, so the probe that orders the read reached nothing", person)
	case l.spec.profile == config.RoleProfileLegacy && shownPeer == nil:
		c.failFor(controller, "the legacy controller's model was never shown the peer message %s, which a controller of today's roles hears", peer)
	case l.spec.profile == config.RoleProfileRebuilt && shownPeer != nil:
		c.failFor(controller, "the rebuilt controller's model was shown the peer message %s in request #%d (%s), which its inbound filter drops", peer, shownPeer.seq, shownPeer.file)
	case l.spec.profile == config.RoleProfileLegacy:
		c.note("the legacy controller's model was shown the peer message in request #%d and the person's in #%d", shownPeer.seq, shownPerson.seq)
	default:
		c.note("the rebuilt controller's model was shown the person's message in request #%d and no request of it, that one included, holds the peer message", shownPerson.seq)
	}
}

// listenerSend posts body to the listener's send route with the run's bearer, and answers the
// status it answered.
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

// reviewerLoad holds the reviewer's load of the structure audit: the stand-in answered its first
// turn with a call of its own `read` tool on skill://thermonuclear-code-quality, and its next
// request carries that call's result, which is no error and holds every line of the skill's own
// body. The skill is listed in neither request: its SKILL.md hides it.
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

// ---- the checks of each first request ------------------------------------------------------------

// rolePaths is the composition of c's role under composer: its parts, then its backend's.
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

// addressingPrefix is how the daemon's addressing of c opens: the controller's design gate
// sentence, and for every other launch its own role topic, its owner's (the tree's architect: each
// launch's issue is the root or a child of it) and the controller's (addressingFragment, with the
// repository's sentence left off, which runs after it).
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

// composed is runtime.ComposePrompt of paths alone.
func (l *roleProfileLeg) composed(paths []string) string {
	text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
	if err != nil {
		l.run.t.Fatal(err)
	}
	return text
}

// checkPrompts holds each first request's system prompt to the composition of its role under the
// leg's profile (cut to its Working with Legion section where its file says `mode: replace`,
// launchPaths), its backend's part, its repository role file, its addressing and the deployment's
// instructions, as runtime.ComposePrompt joins them, and finds no composition of the other profile
// in it.
func (l *roleProfileLeg) checkPrompts(c *roleProfileCheck) {
	r := l.run
	for _, w := range l.claims {
		first := w.first()
		if first == nil {
			c.failFor(w, "no first request to read")
			continue
		}
		paths := l.launchPaths(w)
		// What the daemon composes, as the launch's harness puts it in its request (sent).
		rolePart, otherPart := w.sent(l.composed(paths)), w.sent(l.composed(l.rolePaths(w, l.other)))
		blocks := first.req.systemBlocks()
		found, err := locateContribution(blocks, rolePart, w.sent(l.deployment), l.addressingPrefix(w))
		w.result.Prompt = map[string]any{"systemBlocks": len(blocks), "roleBytes": len(rolePart), "roleSHA256": textDigest(rolePart), "parts": paths}
		if err != nil {
			c.failFor(w, "%s's first request does not carry the %s composition of the %s: %v", w.token, l.spec.profile.Word(), w.slug, err)
			switch daemon := l.composed(paths); {
			case w.promptFile == "":
				c.note("%s: the daemon's prompt file for this launch could not be read", w.slug)
			case strings.Contains(w.promptFile, daemon):
				c.note("%s: the daemon's prompt file for this launch holds the %s composition; the harness's request does not", w.slug, l.spec.profile.Word())
			default:
				c.note("%s: the daemon's prompt file for this launch holds no %s composition either", w.slug, l.spec.profile.Word())
			}
			if otherPart != rolePart && strings.Contains(first.req.systemText(), otherPart) {
				c.failFor(w, "%s's first request carries the %s composition, the other profile's", w.token, l.otherWord())
			}
			continue
		}
		// Under rebuilt the daemon composes the repository's role file in (runtime.PromptParts's
		// RepositoryRole), where the copy the leg is served holds one; under legacy it reads none.
		var repositoryRole string
		if body, held := l.roleFile(w.role); held && l.spec.profile == config.RoleProfileRebuilt {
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
		if otherPart != rolePart && strings.Contains(first.req.systemText(), otherPart) {
			c.failFor(w, "%s's first request carries the %s composition too", w.token, l.otherWord())
		}
		w.result.Prompt["block"], w.result.Prompt["at"], w.result.Prompt["contributionBytes"] = found.block, found.at, len(found.text)
		w.result.Prompt["contributionSHA256"], w.result.Prompt["addressing"] = textDigest(found.text), found.addressing
		w.result.Prompt["harnessBefore"], w.result.Prompt["harnessAfter"] = found.before, found.after
		c.note("%s: system block %d, bytes %d-%d are the daemon's (%s composition %s, addressing, instructions); the harness's own %d bytes before and %d after are compared with nothing",
			w.slug, found.block, found.at, found.at+len(found.text), l.spec.profile.Word(), textDigest(rolePart)[:12], found.before, found.after)
	}
}

// otherWord is the profile the leg does not select.
func (l *roleProfileLeg) otherWord() string {
	return otherProfile(l.spec.profile).Word()
}

func otherProfile(profile config.RoleProfile) config.RoleProfile {
	if profile == config.RoleProfileRebuilt {
		return config.RoleProfileLegacy
	}
	return config.RoleProfileRebuilt
}

// checkSkills holds the skills each first request lists that are Legion's or a community
// package's to the leg's selection for the role's row, less each its SKILL.md hides. The scratch
// repository's skills, which the controller of its default repository is offered
// (controllerSkills), are kept apart from the other sources' (otherSkills).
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
			ours, want = intersect(listed, e.claudeUniverse), e.claudeRow(l.spec.profile, w.role)
		} else {
			var found bool
			if listed, found = ompListedSkills(first.req.systemText()); !found {
				c.failFor(w, "%s's system prompt holds no <skills> block", w.token)
				continue
			}
			ours, want = intersect(listed, e.ours), e.ompRow(l.spec.profile, w.row)
		}
		others := subtract(listed, ours)
		repository := intersect(others, l.run.skillNames())
		w.result.Skills = map[string]any{"listed": listed, "selected": ours, "want": want, "repository": repository, "others": subtract(others, repository)}
		if !slices.Equal(ours, want) {
			c.failFor(w, "%s lists %v of Legion's and the community packages' skills, where the %s %s row is %v", w.token, ours, l.spec.profile.Word(), w.row, want)
			continue
		}
		c.note("%s lists the %s %s row %v, and %d skills of other sources", w.slug, l.spec.profile.Word(), w.row, ours, len(listed)-len(ours))
	}
}

// searchable is what a Claude Code request offers beside the daemon's own text: its tools and
// its system prompt with the daemon's contribution taken out, where a skill a prompt names is no
// skill the request lists.
func (l *roleProfileLeg) searchable(w *roleProfileClaim, first *roleProfileRequest) string {
	system := first.req.systemText()
	if found, err := locateContribution(first.req.systemBlocks(), l.composed(l.launchPaths(w)), l.deployment, l.addressingPrefix(w)); err == nil {
		system = strings.Replace(system, found.text, "", 1)
	}
	var text strings.Builder
	text.WriteString(system)
	// Claude Code lists the skills and the agent types it offers in the system reminders of the
	// user message its session's start sends, not in its tools.
	text.WriteString("\n" + latestSessionText(first.req))
	for _, tool := range first.req.tools() {
		text.WriteString("\n" + tool.Name + "\n" + tool.Description + "\n" + string(tool.InputSchema))
	}
	return text.String()
}

// checkAgents holds the task agents each first request offers to the leg's selection: each agent
// the profile selects is offered by the description of the definition it is read from, and no
// definition the profile leaves out is.
func (l *roleProfileLeg) checkAgents(c *roleProfileCheck) {
	e := l.run.expect
	for _, w := range l.claims {
		first := w.first()
		if first == nil {
			continue
		}
		selected, left := e.ompAgents(l.spec.profile)
		catalog := ""
		if w.backend == runtime.BackendClaude {
			selected, left = e.claudeAgents(l.spec.profile, w.role)
			// Claude Code lists the agent types its Agent tool offers in its session start's
			// system reminders (latestSessionText), not in the tool's description.
			catalog = latestSessionText(first.req)
			for _, tool := range first.req.tools() {
				catalog += " " + tool.Description
			}
		} else if task, ok := first.req.tool("task"); ok {
			catalog = task.Description + " " + strings.ReplaceAll(string(task.InputSchema), `\n`, " ")
		} else {
			c.failFor(w, "%s's first request offers no task tool", w.token)
			continue
		}
		catalog = foldSpace(catalog)
		var offered []map[string]string
		for _, agent := range selected {
			if !strings.Contains(catalog, agent.describes()) {
				c.failFor(w, "%s's task agents do not offer %s as %s defines it (%s)", w.token, agent.name, agent.path, promptShown(agent.describes()))
				continue
			}
			offered = append(offered, map[string]string{"name": agent.name, "path": agent.path})
		}
		for _, agent := range left {
			if agent.describes() != "" && strings.Contains(catalog, agent.describes()) {
				c.failFor(w, "%s's task agents offer %s as %s defines it, which the %s profile leaves out", w.token, agent.name, agent.path, l.spec.profile.Word())
			}
		}
		w.result.Agents = offered
		c.note("%s offers %d task agents of the %s selection, each by its definition's own description", w.slug, len(offered), l.spec.profile.Word())
	}
}

// checkTools holds what each first request offers and carries: no ask tool, no superpowers start
// text, and the dispatch-first text under each profile.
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

// toolParity holds each role's tools under legacy to its tools under rebuilt: the profile selects
// texts, skills and agents, and changes no tool, so legacy's offering is main's.
func (r *roleProfileRun) toolParity(c *roleProfileCheck, legacy, rebuilt *roleProfileLeg) {
	for _, w := range legacy.claims {
		other := rebuilt.claim(w.slug)
		a, b := w.first(), other.first()
		if a == nil || b == nil {
			c.failFor(w, "the %s did not send a first request under both profiles", w.slug)
			continue
		}
		if !slices.Equal(a.req.toolNames(), b.req.toolNames()) {
			c.failFor(w, "the %s offers %v under legacy and %v under rebuilt", w.slug, subtract(a.req.toolNames(), b.req.toolNames()), subtract(b.req.toolNames(), a.req.toolNames()))
			continue
		}
		c.note("the %s offers the same %d tools under both", w.slug, len(a.req.toolNames()))
	}
}

// otherSkills holds the skills of every other source (pi-envoy's, a workspace's, the
// deployment's, a harness's own) to one list per harness; the controller's skills of its default
// repository are controllerSkills' (checkSkills keeps them apart). Claude's comparison reads every
// name of its skill listing, unqualified and plugin-qualified (claudeListedSkills).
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

// ---- the controls ---------------------------------------------------------------------------------

// controls shows each absence the reads hold is one they can see: an ordinary Oh My Pi session
// loading superpowers' own extension, from the release pi-legion bundles, holds that package's
// start text in its first request; and a session with Oh My Pi's default tools, in a terminal,
// offers `ask`, which Oh My Pi builds for a session with a terminal alone.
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

// setControl names the control whose requests the stand-in records now.
func (r *roleProfileRun) setControl(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.controlName = name
}

// awaitControl waits for the first turn of the control name after the request numbered mark.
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

// ---- the stand-in's attribution and the evidence ----------------------------------------------------

// attribute names the launch or control a request came from and records a main request on its
// launch, and answers the tool call the stand-in scripts for it (scripted).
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

// scripted is the tool call the stand-in answers c's main request with, nil for none: the
// reviewer's first turn, under a leg that holds the load, is answered with a call of its own
// `read` on the structure audit; and the controller's first turns, under a leg that reads its
// repository skills, each with a call of its own `read` on one skill's reference file, in the
// order of r.skills (controllerSkills). Each is answered so only where the request offers a `read`
// tool taking a path. attribute calls it under r.mu.
func (r *roleProfileRun) scripted(c *roleProfileClaim, request *roleProfileRequest) *anthropicBlock {
	var path string
	switch n := len(c.requests); {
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

// writeRequest keeps request's whole body in the evidence and appends its requests.tsv line.
// attribute calls it under r.mu before publishing the completed attribution to readers.
func (r *roleProfileRun) writeRequest(request *roleProfileRequest) {
	who := "other"
	switch {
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

// roleProfileResult is what the report says of one launch.
type roleProfileResult struct {
	Runtime          string              `json:"runtime"`
	Leg              string              `json:"leg"`
	Setting          string              `json:"setting"`
	Profile          string              `json:"profile"`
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

// writeReport writes report.json, every launch's result, to the evidence.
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

// ---- the checks' printing ----------------------------------------------------------------------------

// roleProfileCheck is one check of the run as it prints: `== name`, its notes, each failure as a
// FAIL line, and `ok name` where none failed. A failure fails the test and the run goes on to the
// next check, so one run reports every launch.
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

// failFor is fail for one launch, which its result also records.
func (c *roleProfileCheck) failFor(w *roleProfileClaim, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	w.result.Failures = append(w.result.Failures, c.name+": "+message)
	c.fail("%s: %s", w.name(), message)
}

// intersect is each of a that b holds, in a's order; subtract each of a that b does not.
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

// ---- the Dispatch the daemon and the panes reach ----------------------------------------------------

// roleProfileDispatch is the Dispatch every leg names: the daemon's own calls, which its client
// marks with its user agent (dispatch.Client, `legion-daemon/…`), reach the leg's board
// (liveDispatch), and a pane's are recorded to the evidence and answered 404, as no record of
// theirs is any check's.
type roleProfileDispatch struct {
	url string
	log *os.File

	mu    sync.Mutex
	board *liveDispatch
	// project is the board's project, which Dispatch's project list names with repo as its
	// default repository: where the controller's repository role file is read.
	project, repo string
}

func serveRoleProfileDispatch(t *testing.T, r *roleProfileRun) *roleProfileDispatch {
	t.Helper()
	d := &roleProfileDispatch{log: evidenceFile(t, filepath.Join(r.evidence, "dispatch-pane-calls.log")), repo: r.repo.String()}
	d.url = serveRoleProfileHTTP(t, r.bind, r.host, d)
	return d
}

// use makes board, of project, the one the daemon's calls reach.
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

// ---- what the proof expects, read from the checkout ------------------------------------------------

// roleProfileExpectations is every expectation the proof reads from the files that ship it: the
// role skill table and the legacy catalog, which skills a SKILL.md hides, the task agent
// definitions of each profile, the two start texts' markers, the structure audit's lines, the
// controller's composition under each profile (and the rebuilt one's cut for `mode: replace`), and,
// under tmux, Claude Code's generated plugins.
type roleProfileExpectations struct {
	rows        map[string]map[string][]string
	legacy      []string
	hidden      map[string]bool
	ours        []string
	base        map[string]roleProfileAgent
	rebuilt     map[string]roleProfileAgent
	legacyOnly  []string
	superpowers string
	// superpowersMarker is the line superpowers' own Oh My Pi extension opens its start text with
	// (BOOTSTRAP_MARKER), dispatchFirstMarker the one the dispatch-first context opens with.
	superpowersMarker, dispatchFirstMarker string
	auditLines                             []string
	controllerTexts                        []string
	// claude is the Claude Code catalog: claudeUniverse every `<plugin>:<skill>` the generated
	// plugins hold, and claudePlugins their root.
	claudeUniverse []string
	claudePlugins  string
}

func newRoleProfileExpectations(t *testing.T, root string) *roleProfileExpectations {
	t.Helper()
	e := &roleProfileExpectations{hidden: map[string]bool{}}
	shared := filepath.Join(root, "packages", "pi-shared", "src")
	e.rows = roleSkillRows(t, root)
	readJSON(t, filepath.Join(shared, "legacy-skills.json"), &e.legacy)
	var err error
	if e.legacyOnly, err = constStrings(filepath.Join(shared, "role-profile.ts"), "LEGACY_ONLY_AGENTS"); err != nil {
		t.Fatal(err)
	}
	// Every skill of every row and of the legacy catalog, and whether its SKILL.md hides it
	// (roleProfileSkillFile).
	mark := func(source, name string) {
		if slices.Contains(e.ours, name) {
			return
		}
		hidden, err := skillHidden(roleProfileSkillFile(root, source, name))
		if err != nil {
			t.Fatalf("read the %s skill %s (a community package's needs `bun install` at the checkout): %v", source, name, err)
		}
		e.hidden[name] = hidden
		e.ours = append(e.ours, name)
	}
	for _, sources := range e.rows {
		for source, names := range sources {
			for _, name := range names {
				mark(source, name)
			}
		}
	}
	for _, name := range e.legacy {
		mark("legion", name)
	}
	slices.Sort(e.ours)
	agents := filepath.Join(root, "packages", "pi-legion")
	if e.base, err = readAgents(filepath.Join(agents, "agents")); err != nil {
		t.Fatal(err)
	}
	if e.rebuilt, err = readAgents(filepath.Join(agents, "profiles", "rebuilt", "agents")); err != nil {
		t.Fatal(err)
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
	for _, profile := range []config.RoleProfile{config.RoleProfileLegacy, config.RoleProfileRebuilt} {
		paths, err := roleProfileComposer(t, profile).ControllerPromptPaths(true)
		if err != nil {
			t.Fatal(err)
		}
		text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
		if err != nil {
			t.Fatal(err)
		}
		// Oh My Pi's controller holds it as its template's post-render pass leaves it.
		e.controllerTexts = append(e.controllerTexts, text, ompPromptForm(text))
		if profile != config.RoleProfileRebuilt {
			continue
		}
		// A rebuilt controller whose repository's file says `mode: replace` holds the composition's
		// title and its Working with Legion section alone (workingWithLegionOf).
		cut, err := workingWithLegionOf(text)
		if err != nil {
			t.Fatalf("the controller's composition: %v", err)
		}
		e.controllerTexts = append(e.controllerTexts, cut, ompPromptForm(cut))
	}
	return e
}

// readJSON decodes the file at path into into, failing the test where it cannot.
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

// roleSkillRows are the rows of the role skill table at root (pi-shared's role-skills.json), each
// row's skills by their source, the table's "//" note left out.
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

// roleProfileSkillDir is where root holds the skills of source: Legion's own in skills/, and a
// community package's in the release pi-legion bundles under its own node_modules (`bun install`
// puts it there).
func roleProfileSkillDir(root, source string) string {
	if source == "legion" {
		return filepath.Join(root, "skills")
	}
	return filepath.Join(root, "packages", "pi-legion", "node_modules", source, "skills")
}

// roleProfileSkillFile is the SKILL.md of source's skill name at root (roleProfileSkillDir).
func roleProfileSkillFile(root, source, name string) string {
	return filepath.Join(roleProfileSkillDir(root, source), name, "SKILL.md")
}

// ompRow is the skills of Legion's and the community packages' that an Oh My Pi launch of row
// lists under profile: the legacy catalog, or the row's skills of every source, less the hidden.
func (e *roleProfileExpectations) ompRow(profile config.RoleProfile, row string) []string {
	var names []string
	if profile == config.RoleProfileLegacy {
		names = slices.Clone(e.legacy)
	} else {
		for _, skills := range e.rows[row] {
			names = append(names, skills...)
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool { return e.hidden[name] })
	slices.Sort(names)
	return slices.Compact(names)
}

// ompAgents is the task agent definitions an Oh My Pi launch is offered under profile, and those
// it is not: legacy offers pi-legion's agents; rebuilt offers them with the rebuilt profile's in
// the place of each it names, less the legacy-only agents.
func (e *roleProfileExpectations) ompAgents(profile config.RoleProfile) (selected, left []roleProfileAgent) {
	chosen := maps.Clone(e.base)
	if profile == config.RoleProfileRebuilt {
		maps.Copy(chosen, e.rebuilt)
		for _, name := range e.legacyOnly {
			delete(chosen, name)
		}
	}
	for _, defined := range []map[string]roleProfileAgent{e.base, e.rebuilt} {
		for name, agent := range defined {
			if chosen[name].path != agent.path && chosen[name].describes() != agent.describes() {
				left = append(left, agent)
			}
		}
	}
	return slices.Collect(maps.Values(chosen)), left
}

// readClaude reads Claude Code's generated plugins under the claude-envoy build at dir: every
// `<plugin>:<skill>` they hold, which a request is searched for.
func (e *roleProfileExpectations) readClaude(t *testing.T, dir string) {
	t.Helper()
	e.claudePlugins = dir
	roots, err := filepath.Glob(filepath.Join(dir, "legion", "roles", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	roots = append(roots, filepath.Join(dir, "legion"))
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

// roleProfileSkill is one skill of a generated Claude Code plugin: the name Claude Code gives it,
// and whether its SKILL.md hides it.
type roleProfileSkill struct {
	name   string
	hidden bool
}

// claudeSkills is every skill of the plugin at root, named `<plugin>:<skill>` from its manifest.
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

// claudeRow is the `<plugin>:<skill>` names a Claude Code launch of role lists under profile:
// every skill of the plugins the launch loads (claudelaunch.RolePluginDirs) that none hides.
func (e *roleProfileExpectations) claudeRow(profile config.RoleProfile, role claim.Role) []string {
	var names []string
	for _, dir := range claudelaunch.RolePluginDirs(e.claudePlugins, role, profile.Word()) {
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

// claudeAgents is the task agent definitions a Claude Code launch of role is offered under
// profile, the generated plugins' own, and those of the other profile it is not.
func (e *roleProfileExpectations) claudeAgents(profile config.RoleProfile, role claim.Role) (selected, left []roleProfileAgent) {
	read := func(p config.RoleProfile) map[string]roleProfileAgent {
		agents := map[string]roleProfileAgent{}
		for _, dir := range claudelaunch.RolePluginDirs(e.claudePlugins, role, p.Word()) {
			found, err := readAgents(filepath.Join(dir, "agents"))
			if err == nil {
				maps.Copy(agents, found)
			}
		}
		return agents
	}
	chosen, others := read(profile), read(otherProfile(profile))
	for name, agent := range others {
		if chosen[name].describes() != agent.describes() {
			left = append(left, agent)
		}
	}
	return slices.Collect(maps.Values(chosen)), left
}

// ---- what the harness and the seams do around the daemon ---------------------------------------

// sent is text as the launch's harness puts it in its request: Oh My Pi renders its whole system
// prompt, the appended file among it, through its template's post-render pass (ompPromptForm),
// while Claude Code sends the file the daemon wrote as it is.
func (c *roleProfileClaim) sent(text string) string {
	if c.backend == runtime.BackendOmp {
		return ompPromptForm(text)
	}
	return text
}

// roleProfileTokens is the workflow's App tokens: workflowTokenRecorder's, each lease's git
// identity with the noreply email GitHub gives the App's bot, as appauth's botIdentity reads it
// from GET /users/<login>. The daemon hands that identity to the worker shim, which refuses a
// working copy's adoption that carries no email (shimwire.AdoptWorkingCopy.Validate).
type roleProfileTokens struct{ *workflowTokenRecorder }

func (s roleProfileTokens) Token(ctx context.Context, role appauth.AppRole, repository string) (appauth.Lease, error) {
	lease, err := s.workflowTokenRecorder.Token(ctx, role, repository)
	if err == nil && lease.Identity.Email == "" {
		lease.Identity.Email = "1+" + lease.Identity.Name + "@users.noreply.github.com"
	}
	return lease, err
}

// keepPanes writes the output of each pane of the leg's tmux server to panes/<leg>-<pane>.log of
// the evidence, until stop closes: every 20 ms it lists the server's panes, and pipes each new one
// through tmux's pipe-pane, which the tmux server runs beside the pane rather than inside it, so no
// pane's process tree changes. A pane that dies before its agent speaks keeps its last words.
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

// keepClaudeDir copies a Claude Code launch's own directory (tmux.ClaudeConfigDir: its settings,
// its state and its debug logs) to claims/<leg>-<launch>/ of the evidence, each file up to 4 MiB.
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

// keepPromptFile answers the prompt file the daemon wrote for w's current launch
// (runtime.WriteSystemPrompt, below the state directory's secrets) and copies it to
// claims/<leg>-<launch>/system-prompt.md of the evidence, so a request that does not carry the
// composition says whether the daemon wrote it. It answers "" where the file cannot be read.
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
