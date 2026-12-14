//go:build e2e

// Every role whose composition packages/daemon/internal/prompts/size_test.go's ceilings names runs
// a real Oh My Pi process. Check each process's prompt file for its own guidance, read the size of
// its composed role text from that file against its ceiling, and send each workflow role a task
// and check its address in the model request. scripts/e2e/role-prompt-rule.sh builds this driver
// with `-tags e2e`.
//
// Where this proof reads the prompt, and why it reads it there. It reads the prompt from what the
// process itself was started with: the Oh My Pi process's own command line, /proc/<pid>/cmdline,
// and the file its one `--append-system-prompt` word names. The pid the claim's locator carries is
// the `legion worker-shim`'s (parseLocalIncarnation, over the incarnation
// localruntime_live_test.go's launch mints), and the shim starts Oh My Pi as a child rather than
// exec'ing into it (internal/shim/shim.go's exec.Command), so the proof walks /proc for the child
// of that shim whose argv[0] is LEGION_OMP_PATH and reads that child. Reading the shim's own argv
// would pass a shim that dropped or rewrote the prompt, which is not what this proof claims. The
// argv is NUL-separated, and the word after `--append-system-prompt` is the path of the file that
// holds the whole prompt the agent runs under: Oh My Pi reads a value with no newline as a path
// and appends the file's contents, and the launch writes that file before the process starts and
// never while it runs (runtime.WriteSystemPrompt).
//
// A separate snapshot from the driver's embedded prompts identifies each role's guidance: the
// current catalog, independent of project configuration. This checks which artifact
// reaches the real process without pinning its words or filenames. The composed size of a role is
// the bytes of its process's prompt file before the parts the launch puts after the role text
// (runtime.ComposePrompt: the repository's role file, the addressing and the deployment's
// instructions), which the identity check holds to the launch's own spec; the ceiling is the
// number the size test records for that composition, read from size_test.go in the checkout.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// own whole-daemon harness (startDaemonLogging) over the live-proof fixture (live_proof_test.go).
// Each pane is a real `omp --mode rpc` under the real `legion worker-shim`, started by
// localruntime_live_test.go, since a Legion pod on a worker image from before
// dispatch://INFRA-3257 carries no tmux, with this checkout's `@sjawhar/pi-envoy` and
// `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own. What stands in is the model
// endpoint, the daemon's GitHub, which holds no role file of the issues' repository, and the
// project listing of the daemon's Dispatch board, which names no default repository: each pane
// talks to one HTTP stand-in of the driver's own (newPaneStandin, claim_compaction_live_test.go),
// which answers every turn with one short message.
//
// The seed is one tree, so that the daemon starts seven panes of seven compositions: the tree's
// root architect and the planner of the same issue, which stands in planning; the architect of a
// child, which stands in planning too; and the implementer, the tester, the reviewer and the merger
// of four more children, each in its role's phase. The daemon launches the project's controller
// itself (`controller: daemon`), the eighth. Each architect's claim is seeded with no task (a
// child's architect's start carries none, and this seed gives the root's none); each other worker's
// carries the task its phase's start left pending, because a start writes the relaunch and the task
// together (workflow's StartOrOwe) and a slotted worker holding no task at all is the state
// admission repairs (internal/admit/admit.go's resumeSlottedWorkers), which would deliver a task of
// its own instead. No child has a planner's claim or a phases row, so that repair starts no other
// pane.
//
// The other six compositions have no launch of the daemon's. The controller an operator starts in
// a terminal is `legion controller start`'s (ControllerPromptPaths(false)): the daemon boots again
// under `controller: operator`, and the checkout's `legion controller start` runs at a
// pseudo-terminal of the proof's own, as an operator runs it, and the proof reads the Oh My Pi it
// starts. The sub-owner of each of the five roles a task's `owner` can name has no launch path at
// this head (prompts.Composer.ComposeSubOwner, which no launch path calls; claim.RoleSubOwner builds
// no claim token): for each the proof starts an Oh My Pi process the way the launches start one,
// `omp --mode rpc --append-system-prompt <file>`, with the file holding the composition the
// composer gives, reads it back from that process alike, and the last step names that departure.
//
// This proof writes no role prompt file of its own. An operator's prompt file below the state
// directory is a launch's whole role prompt (specs.rolePromptPaths), so a seed that wrote one would
// launch every pane on that literal and the composed prompts would reach no process at all.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// promptWord is the Oh My Pi flag a role's whole system prompt rides in, in the argv a pane is
// started with (omplaunch.SystemPromptArgument, and the argv localruntime_live_test.go's launch
// builds). Oh My Pi applies the last occurrence alone, so a launch carries exactly one.
const promptWord = "--append-system-prompt"

// argvWordShown is how much of one argv word, or of a prompt, a failure prints before it cuts it. A
// role prompt is tens of kilobytes, and a failure that printed it whole would bury the words around
// it.
const argvWordShown = 80

// ruleControllerProvider is the stand-in provider of the controller the daemon launches.
const ruleControllerProvider = "controllerpane"

// architectAboveYou is the clause a sub-architect's addressing names the architect above it with,
// which the proof reads followed by that architect's role topic. It is the daemon's own Go text
// (addressingFragment, in specs.go) and no prompt part's, so holding it tests the code that
// writes it.
const architectAboveYou = "the architect above you is `"

// rolePromptRuleLive is one run of the proof: the booted daemon, the one tree it seeds, the claims
// whose own command lines it reads, and the processes it starts for the compositions no launch of
// the daemon's starts.
type rolePromptRuleLive struct {
	liveAgentProof
	// issue is the tree's root: its own root architect works it, and it stands in planning, so
	// its planner works it too.
	issue string
	// panes is each live claim's own model stand-in, the one thing its pane talks to.
	panes    map[claim.Token]*paneStandin
	composer *prompts.Composer
	// home and profile are the Oh My Pi home and profile every pane runs under.
	home, profile string
	// overlays is each claim's PI_CONFIG_FILES, in order.
	overlays map[claim.Token][]string
	// launched is what step 1 read out of each claim's own Oh My Pi: its pid, the pid of the
	// shim that started it, and the prompt in the file its one `--append-system-prompt` word names.
	launched map[claim.Token]launchedPrompt
	// controller is the project controller's claim, which the daemon launches itself.
	controller claim.Token
	// ceilings is size_test.go's ceilings, and sizes each composition's size as its process's
	// prompt file gives it, by the composition's name there.
	ceilings map[string]int
	sizes    map[string]composedSize
	// github is the GitHub stand-in every boot of the daemon reads the repository's role files
	// from (serveRoleFileGitHub).
	github string
	// failedAt is the assertion the running step failed at (fails), which step prints.
	failedAt string
}

// ruleRole is one of the proof's seeded claims as the seed and the profile name it: the issue it
// is on and that issue's phase, the role, the provider name of its stand-in, the name a step gives
// it, and the name of its composition in size_test.go's ceilings.
type ruleRole struct {
	issue       string
	phase       phase.Phase
	role        claim.Role
	provider    string
	name        string
	composition string
}

// launchedPrompt is one agent process's own system prompt, with the pid it was read from and the
// pid of the shim that started it (0 for a process the proof started itself).
type launchedPrompt struct {
	pid    int
	shim   int
	prompt string
}

// composedSize is one composition's size as its process's prompt file gives it: the process, the
// prompt file's bytes, the bytes of the composed role text in it, and what started the process.
type composedSize struct {
	pid      int
	file     int
	composed int
	by       string
}

// What started a composition's process (composedSize.by): the daemon's own launch, the operator's
// `legion controller start`, or this proof, for a composition nothing launches at this head.
const (
	startedByDaemon     = "the daemon's launch"
	startedByController = "legion controller start"
	startedByProof      = "this proof (no launch path at this head)"
)

// TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive checks each process's prompt file
// for its role guidance and address, and its composed size against its ceiling. A workflow role's
// model request must carry its address. The child architect's address names the architect of the
// root.
func TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newRolePromptRuleLive(t)
	r.step("step1-every-role-of-the-tree-runs-a-pane-whose-own-argv-carries-a-system-prompt", r.everyPaneIsReady)
	r.step("step2-the-planner-was-launched-with-the-prompt-composed-for-the-planner", r.plannerCarriesItsComposition)
	r.step("step3-the-root-architect-was-launched-with-the-prompt-composed-for-a-root-architect", r.rootArchitectCarriesItsComposition)
	r.step("step4-the-childs-architect-was-launched-with-the-prompt-composed-for-a-sub-architect-under-the-root-architect", r.subArchitectCarriesItsComposition)
	r.step("step5-each-phase-worker-was-launched-with-the-prompt-composed-for-its-role", r.workersCarryTheirCompositions)
	r.step("step6-the-controller-the-daemon-launches-was-launched-with-the-prompt-composed-for-it", r.controllerCarriesItsComposition)
	r.step("step7-the-controller-an-operator-starts-runs-legion-controller-start-with-the-prompt-composed-for-it", r.operatorControllerRuns)
	r.step("step8-each-sub-owner-composition-runs-in-a-process-with-its-composition", r.unlaunchedCompositionsRun)
	r.step("step9-every-composed-prompt-is-within-its-ceiling", r.everyCompositionWithinItsCeiling)
}

// step runs one of the proof's steps between its `== name` line and its `ok name (<s>s)` line, or,
// where the step fails, its `FAIL name at <assertion> (<s>s)` line, naming the assertion it failed
// at (fails), which the script's controls read back.
func (r *rolePromptRuleLive) step(name string, body func()) {
	started, done := time.Now(), false
	r.failedAt = ""
	fmt.Printf("== %s\n", name)
	defer func() {
		if !done {
			at := r.failedAt
			if at == "" {
				at = "none of its named assertions (a wait or a read of its own)"
			}
			fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
		}
	}()
	body()
	done = true
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

// fails ends the running step, and the run, at its named assertion.
func (r *rolePromptRuleLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// newRolePromptRuleLive readies everything a pane needs before the daemon boots: the `legion`
// binary and the two plugins built from this checkout, an Oh My Pi profile of the run's own routed
// to the stand-ins, the one tree seeded with its claims mid-launch, the ceilings, and the daemon
// booted over the local runtime, launching its own controller.
func newRolePromptRuleLive(t *testing.T) *rolePromptRuleLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/role-prompt-rule.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/role-prompt-rule.sh")
	r := &rolePromptRuleLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		issue:          proof.cfg.Project + "-1",
		panes:          map[claim.Token]*paneStandin{},
		composer:       roleProfileComposer(t),
		launched:       map[claim.Token]launchedPrompt{},
		sizes:          map[string]composedSize{},
	}
	r.controller = claim.ControllerToken(r.project)
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s, the build %s names", strings.TrimSpace(string(version)), omp, liveOmpPathEnv)

	root := proofCheckoutRoot(t)
	r.ceilings = readCeilings(t, filepath.Join(root, "packages", "daemon", "internal", "prompts", "size_test.go"))
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-role-prompt-rule-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	for _, seeded := range r.seededRoles() {
		r.panes[r.token(seeded.issue, seeded.role)] = newPaneStandin(t, seeded.provider)
	}
	r.panes[r.controller] = newPaneStandin(t, ruleControllerProvider)
	r.writeOmpProfile()
	r.overlays = r.writeOverlays(work)

	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerWakeInterval = 12 * time.Hour
	r.cfg.DispatchURL = frontProjectListing(t, r.cfg.DispatchURL, r.cfg.Project)
	r.github = serveRoleFileGitHub(t, r.seededRoles())

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.overlays = func(token claim.Token) []string { return r.overlays[token] }

	r.seed()
	r.daemon = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	return r
}

// seededRoles is the root's architect and planner, the architect of a child, and a worker of each
// later phase on a child of its own.
func (r *rolePromptRuleLive) seededRoles() []ruleRole {
	child := func(n int) string { return r.cfg.Project + "-" + strconv.Itoa(n) }
	return []ruleRole{
		{issue: r.issue, phase: phase.Planning, role: claim.RoleArchitect, provider: "architectpane", name: "root architect", composition: "architect of a root"},
		{issue: r.issue, phase: phase.Planning, role: claim.RolePlanner, provider: "plannerpane", name: "planner", composition: "planner"},
		{issue: child(2), phase: phase.Planning, role: claim.RoleArchitect, provider: "subarchitectpane", name: "sub-architect", composition: "architect of a child"},
		{issue: child(3), phase: phase.Implementing, role: claim.RoleImplementer, provider: "implementerpane", name: "implementer", composition: "implementer"},
		{issue: child(4), phase: phase.Testing, role: claim.RoleTester, provider: "testerpane", name: "tester", composition: "tester"},
		{issue: child(5), phase: phase.Reviewing, role: claim.RoleReviewer, provider: "reviewerpane", name: "reviewer", composition: "reviewer"},
		{issue: child(6), phase: phase.Merging, role: claim.RoleMerger, provider: "mergerpane", name: "merger", composition: "merger"},
	}
}

// seeded is the seeded role of role on issue.
func (r *rolePromptRuleLive) seeded(issue string, role claim.Role) ruleRole {
	r.t.Helper()
	for _, seeded := range r.seededRoles() {
		if seeded.issue == issue && seeded.role == role {
			return seeded
		}
	}
	r.t.Fatalf("the proof seeds no %s on %s", role, issue)
	return ruleRole{}
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *rolePromptRuleLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// overrides is the daemon this proof boots: the local runtime's own wiring (daemonOverrides), the
// workflow's App tokens stood in for, the GitHub stand-in the launches read the repository's role
// files from, and the controller's first wake past the run's end. The clock is the real one, since
// nothing here is measured against a wait.
func (r *rolePromptRuleLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github
	o.controllerFirstWake = 12 * time.Hour
	return o
}

// seed records the tree as the daemon would hold it at the moment its roles began: a root handed
// to Legion, in planning, holding its admission slot with its tree's lifecycle open, and its
// children, each in its seeded role's phase on a slot of its own as a started child holds one, the
// reviewer's on an open pull request (ruleReviewPull) at ruleReviewHead on main, which the stand-in
// GitHub answers too, since a reviewer's launch reads the base it reviews against from GitHub's
// answer for its issue's recorded pull request (reviewCommits, readReviewBase); and the seeded
// claims mid-launch, which this boot relaunches. Each claim but an architect's also holds the task
// its phase's start left pending, which is the state admission's repair of a slotted worker passes
// over (workflow.StartFor, the delivery's StillWorked); neither architect's holds one: the repair
// weighs a root's architect claim (admit's owedEntryRoles) but never a child's. No child has a
// planner's claim or a phases row, so that repair owes it nothing.
//
// No role prompt file is written below the state directory. Such a file is an operator's own
// prompt, and a launch that finds one gives the pane that file and nothing else
// (specs.rolePromptPaths), so writing one would leave the composed role prompts out of every
// process this proof reads.
func (r *rolePromptRuleLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.board.show(r.issue, "in_progress")
	keys := []string{r.issue}
	for _, seeded := range r.seededRoles() {
		if seeded.issue != r.issue && !slices.Contains(keys, seeded.issue) {
			r.board.place(seeded.issue, "in_progress", r.issue, false)
			keys = append(keys, seeded.issue)
		}
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.issue,
			Project: r.cfg.Project, Title: "the issue whose architect and planner this proof reads the command line of",
			Phase: phase.Planning, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}, phase.Planning); err != nil {
			return err
		}
		for i, seeded := range r.seededRoles() {
			if seeded.issue == r.issue {
				continue
			}
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: seeded.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.issue, Parent: &r.issue,
				Project: r.cfg.Project, Title: "the child whose " + seeded.name + " this proof reads the command line of",
				Phase: seeded.phase, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "V" + strconv.Itoa(i), LastDispatchSeq: 1,
			}, seeded.phase); err != nil {
				return err
			}
			if seeded.role == claim.RoleReviewer {
				if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
					State: record.PullRequestOpen, Issue: seeded.issue, Repo: liveRepo, Number: ruleReviewPull, Branch: "legion/" + seeded.issue,
					HeadSHA: ruleReviewHead, Base: "main", Failing: []string{},
				}); err != nil {
					return err
				}
			}
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed %s and its children: %v", r.issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.issue, err)
	}
	for _, seeded := range r.seededRoles() {
		token := r.token(seeded.issue, seeded.role)
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: r.issue, Issue: seeded.issue, Role: seeded.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		if seeded.role == claim.RoleArchitect {
			continue
		}
		// Unconfirmed and unread: the launch this seed interrupts never put the task in front of
		// an agent, so the relaunched pane is sent it once it reports ready.
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: startTask(seeded.role), Generation: 1,
			Phase: seeded.phase, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
	}
	var seededNames []string
	for _, seeded := range r.seededRoles() {
		seededNames = append(seededNames, fmt.Sprintf("%s on %s in %s", seeded.name, seeded.issue, seeded.phase))
	}
	r.note("seeded %s, each claim mid-launch, with no configured role prompt file; each pane uses the daemon's composition, and the daemon launches the controller",
		strings.Join(seededNames, ", "))
}

// ---- the steps -----------------------------------------------------------------------------------

// everyPaneIsReady waits for each claim's real pane to start Oh My Pi, register and report ready,
// the controller's among them once the daemon has made its claim, and then reads the prompt file
// that Oh My Pi's own command line names, which is what the later steps hold each role's
// composition against.
func (r *rolePromptRuleLive) everyPaneIsReady() {
	tokens := make([]claim.Token, 0, len(r.seededRoles())+1)
	for _, seeded := range r.seededRoles() {
		tokens = append(tokens, r.token(seeded.issue, seeded.role))
	}
	r.await(string(r.controller)+"'s claim, which the daemon makes at its keeper's first launch", paneReady, func() bool {
		return slices.ContainsFunc(r.d.claims(), func(held api.OperatorClaim) bool { return held.Token == r.controller })
	})
	tokens = append(tokens, r.controller)
	for _, token := range tokens {
		r.awaitReady(token)
		read := r.launchedPromptOf(token)
		r.launched[token] = read
		r.note("%s runs Oh My Pi as pid %d, the child of its shim %d, whose own /proc/%d/cmdline carries one %s word, the path of a prompt file of %d bytes",
			token, read.pid, read.shim, read.pid, promptWord, len(read.prompt))
	}
}

// plannerCarriesItsComposition holds the planner's composition in the prompt the planner's own Oh
// My Pi was launched with.
func (r *rolePromptRuleLive) plannerCarriesItsComposition() {
	r.carriesItsComposition(r.seeded(r.issue, claim.RolePlanner))
}

// rootArchitectCarriesItsComposition holds the root architect's composition in the prompt the root
// architect's own Oh My Pi was launched with.
func (r *rolePromptRuleLive) rootArchitectCarriesItsComposition() {
	r.carriesItsComposition(r.seeded(r.issue, claim.RoleArchitect))
}

// subArchitectCarriesItsComposition holds the sub-architect's composition in the prompt the
// child's architect's own Oh My Pi was launched with, and in that prompt's addressing the clause
// that names the root's architect, by its role topic, as the architect above it.
func (r *rolePromptRuleLive) subArchitectCarriesItsComposition() {
	t := r.t
	t.Helper()
	var child ruleRole
	for _, seeded := range r.seededRoles() {
		if seeded.role == claim.RoleArchitect && seeded.issue != r.issue {
			child = seeded
			break
		}
	}
	at := r.carriesItsComposition(child)
	sub, root := r.token(child.issue, claim.RoleArchitect), r.token(r.issue, claim.RoleArchitect)
	read := r.launched[sub]
	above := architectAboveYou + notify.RoleTopicPrefix + string(root) + "`"
	found := strings.Index(read.prompt[at:], above)
	if found < 0 {
		t.Fatalf("the %s %s ran Oh My Pi as pid %d, launched with a prompt whose addressing, from byte %d, does not name the root's architect as the architect above it: %q",
			child.name, sub, read.pid, at, above)
	}
	r.note("the %s's addressing names the root's architect as the architect above it at byte %d: %q", child.name, at+found, above)
}

// workersCarryTheirCompositions holds the implementer's, the tester's, the reviewer's and the
// merger's compositions in the prompts their own Oh My Pi processes were launched with.
func (r *rolePromptRuleLive) workersCarryTheirCompositions() {
	for _, seeded := range r.seededRoles() {
		if seeded.phase != phase.Planning {
			r.carriesItsComposition(seeded)
		}
	}
}

// controllerCarriesItsComposition holds the composition of the controller the daemon launches in
// the prompt its own Oh My Pi was launched with.
func (r *rolePromptRuleLive) controllerCarriesItsComposition() {
	t := r.t
	t.Helper()
	paths, err := r.composer.ControllerPromptPaths(true)
	if err != nil {
		t.Fatalf("compose the controller the daemon launches: %v", err)
	}
	r.holdsComposition(r.controller, "controller launched by the daemon", paths)
}

// carriesItsComposition identifies the guidance in the real process's prompt, records its composed
// size, and sends the role a task through the daemon, whose model request must carry the role's
// address. It answers the byte the addressing begins at.
func (r *rolePromptRuleLive) carriesItsComposition(seeded ruleRole) int {
	t := r.t
	t.Helper()
	token := r.token(seeded.issue, seeded.role)
	root := claim.IsTreeArchitect(seeded.role, seeded.issue, r.issue)
	parts, err := r.composer.Compose(seeded.role, root)
	if err != nil {
		t.Fatalf("compose guidance for %s (root %t): %v", seeded.role, root, err)
	}
	at := r.holdsComposition(token, seeded.composition, parts.RolePromptPaths)
	addressing := r.launchOf(token).Prompt.Addressing
	// A worker's launch leaves the task its phase's start wrote pending, which the daemon delivers
	// once the pane is ready, and the operator's deliver is refused while a delivery is pending
	// ("deliver refused: a delivery is already pending"): the stand-in ends that turn, and the
	// proof's own task goes once it has.
	r.await(string(token)+"'s pending delivery, the task its launch carried, to be delivered", paneReady, func() bool {
		for _, held := range r.d.claims() {
			if held.Token == token {
				return held.Pending == nil
			}
		}
		return false
	})
	task := "Reply ready for the role guidance check: " + string(token)
	status, _ := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver a task to %s: HTTP %d", token, status)
	}
	pane := r.panes[token]
	testwait.Eventually(t, string(token)+" to send its task to the model", func() bool {
		return pane.turnsHolding(task) > 0
	})
	pane.mu.Lock()
	var body string
	for _, turn := range pane.turnBodies {
		if strings.Contains(turn, task) {
			body = turn
			break
		}
	}
	pane.mu.Unlock()
	var request struct {
		System []struct{ Text string } `json:"system"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("decode the request of %s: %v", token, err)
	}
	for _, block := range request.System {
		if strings.Contains(block.Text, addressing) {
			r.note("%s sent its address with a task to the model", token)
			return at
		}
	}
	t.Fatalf("%s (pid %d) sent a task without its assigned address in the model request", token, r.launched[token].pid)
	return 0
}

// holdsComposition holds the prompt token's own Oh My Pi was launched with to the composition of
// paths (the driver's own snapshot) followed by the parts the claim's latest launch put after the
// role text, as runtime.ComposePrompt joins them, and records the composition's size as that
// prompt file gives it: the file's bytes before those parts. It answers the byte the addressing
// begins at.
func (r *rolePromptRuleLive) holdsComposition(token claim.Token, composition string, paths []string) int {
	t := r.t
	t.Helper()
	read, ok := r.launched[token]
	if !ok {
		t.Fatalf("no Oh My Pi process was read for %s", token)
	}
	spec := r.launchOf(token).Prompt
	guidance, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
	if err != nil || strings.TrimSpace(guidance) == "" {
		t.Fatalf("read the embedded guidance of %s: %v", composition, err)
	}
	want, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths, RepositoryRole: spec.RepositoryRole, Addressing: spec.Addressing,
		DeploymentInstructionsPath: spec.DeploymentInstructionsPath, VariantInstructionsPaths: spec.VariantInstructionsPaths})
	if err != nil {
		t.Fatalf("compose the prompt %s's launch would carry: %v", token, err)
	}
	if read.prompt != want {
		t.Fatalf("%s (pid %d) started with the wrong role guidance or address: a prompt of %d bytes, where the %s composition and the launch's own parts after it are %d",
			token, read.pid, len(read.prompt), composition, len(want))
	}
	r.sizes[composition] = composedSize{pid: read.pid, file: len(read.prompt), composed: len(guidance), by: startedByDaemon}
	r.note("%s received its %s composition: a prompt file of %d bytes, %d of them the composed role text before the parts its launch puts after it",
		token, composition, len(read.prompt), len(guidance))
	return len(guidance) + len("\n\n")
}

// operatorControllerRuns starts the controller an operator starts in a terminal through its own
// path: the daemon boots again on a fresh port under `controller: operator`, which stops the
// controller it launched, and the checkout's `legion controller start` runs at a pseudo-terminal of
// the proof's own, with LEGION_OMP_PATH, this run's profile and its plugins, as an operator runs it.
// It probes Oh My Pi, mints the capability, writes the composed prompt and starts Oh My Pi
// interactive. The proof reads the prompt back from that Oh My Pi's own command line, holds it to
// begin with the composition of ControllerPromptPaths(false) (the driver's own snapshot), followed
// by nothing or by the parts the command puts after the role text, and records the composition's
// size as those bytes.
func (r *rolePromptRuleLive) operatorControllerRuns() {
	t := r.t
	t.Helper()
	const composition = "controller in the operator's terminal"
	paths, err := r.composer.ControllerPromptPaths(false)
	if err != nil {
		t.Fatalf("compose the %s: %v", composition, err)
	}
	guidance, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
	if err != nil {
		t.Fatalf("compose the %s: %v", composition, err)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.cfg.ControllerLaunch = config.ControllerLaunchOperator
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	r.note("the daemon serves again at %s under controller: operator", r.cfg.DaemonURL)
	work := t.TempDir()
	file := filepath.Join(work, "controller.yaml")
	writeProofFile(t, file, fmt.Sprintf("project: %s\ndaemon_url: %s\noperator_token_file: %s\n"+
		"envoy_url: %s\nnats_urls: [%s]\ndispatch_url: %s\ndispatch_token_file: %s\nstate_dir: %s\n",
		r.cfg.Project, r.cfg.DaemonURL, r.cfg.OperatorTokenFile, r.rt.envoyURL, strings.Join(r.cfg.NatsURLs, ", "),
		r.cfg.DispatchURL, r.cfg.DispatchTokenFile, filepath.Join(work, "state")))
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile, "LEGION_OMP_PATH=" + r.omp,
		"LANG=C.UTF-8", "TERM=xterm-256color", "TMPDIR=" + t.TempDir(), "PI_CONFIG_FILES=" + strings.Join(r.overlays[r.controller], ":")}
	if gh, ok := os.LookupEnv("LEGION_GH_PATH"); ok {
		env = append(env, "LEGION_GH_PATH="+gh)
	}
	if run := os.Getenv(rigRunEnv); run != "" {
		env = append(env, rigRunEnv+"="+run)
	}
	terminal := filepath.Join(r.rt.paneLogs, "legion-controller-start.terminal.log")
	start, ended := startInTerminal(t, []string{r.legion, "controller", "start", "--config", file}, env, work, terminal)
	var pid int
	r.await("the Oh My Pi `legion controller start` runs to carry a system prompt", paneReady, func() bool {
		select {
		case <-ended:
			terminalOut, _ := os.ReadFile(terminal)
			r.fails("controller-start", "legion controller start exited before its Oh My Pi ran; its terminal shows:\n%s", terminalOut)
		default:
		}
		pid = descendantCarrying(start.Process.Pid, promptWord)
		return pid != 0
	})
	read := r.promptOf(pid, start.Process.Pid, "the Oh My Pi of legion controller start")
	if read.prompt != guidance && !strings.HasPrefix(read.prompt, guidance+"\n\n") {
		r.fails("controller-composition", "the Oh My Pi of legion controller start (pid %d) runs a prompt of %d bytes that does not begin with the %s composition of %d bytes",
			pid, len(read.prompt), composition, len(guidance))
	}
	r.sizes[composition] = composedSize{pid: pid, file: len(read.prompt), composed: len(guidance), by: startedByController}
	r.note("legion controller start (pid %d) runs Oh My Pi as pid %d, whose own /proc/%d/cmdline names a prompt file of %d bytes, beginning with the %s composition of %d bytes",
		start.Process.Pid, pid, pid, len(read.prompt), composition, len(guidance))
}

// unlaunchedCompositionsRun starts an Oh My Pi process for each composition no launch starts at
// this head, the sub-owner of each role a task's owner can name, with the composition the composer
// gives in the file its one `--append-system-prompt` word names, reads that file back from the
// process's own command line, and records its size.
func (r *rolePromptRuleLive) unlaunchedCompositionsRun() {
	t := r.t
	t.Helper()
	type unlaunched struct {
		composition string
		paths       func() ([]string, error)
	}
	subOwner := func(role claim.Role) func() ([]string, error) {
		return func() ([]string, error) {
			parts, err := r.composer.ComposeSubOwner(role)
			return parts.RolePromptPaths, err
		}
	}
	compositions := []unlaunched{
		{"sub-owner of an architect's task", subOwner(claim.RoleArchitect)},
		{"sub-owner of a planner's task", subOwner(claim.RolePlanner)},
		{"sub-owner of an implementer's task", subOwner(claim.RoleImplementer)},
		{"sub-owner of a tester's task", subOwner(claim.RoleTester)},
		{"sub-owner of a reviewer's task", subOwner(claim.RoleReviewer)},
	}
	home := r.bareHome()
	dir := t.TempDir()
	for i, c := range compositions {
		paths, err := c.paths()
		if err != nil {
			t.Fatalf("compose the %s: %v", c.composition, err)
		}
		text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
		if err != nil {
			t.Fatalf("compose the %s: %v", c.composition, err)
		}
		file, err := runtime.WriteSystemPrompt(dir, "unlaunched-"+strconv.Itoa(i), text, paneuser.Modes{})
		if err != nil {
			t.Fatalf("write the %s's prompt file: %v", c.composition, err)
		}
		read := r.startComposition(home, file)
		if read.prompt != text {
			t.Fatalf("the %s's Oh My Pi (pid %d) read a prompt of %d bytes from its file, where the composition is %d", c.composition, read.pid, len(read.prompt), len(text))
		}
		r.sizes[c.composition] = composedSize{pid: read.pid, file: len(read.prompt), composed: len(read.prompt), by: startedByProof}
		r.note("the %s runs as Oh My Pi pid %d, whose own /proc/%d/cmdline names a prompt file of %d bytes, the composition whole",
			c.composition, read.pid, read.pid, len(read.prompt))
	}
}

// bareHome is an Oh My Pi home of its own for the processes the proof starts itself, with a
// profile that loads no plugin and whose one model is a stand-in, so a process starts with no
// daemon, listener or Dispatch to reach and reads only its prompt.
func (r *rolePromptRuleLive) bareHome() string {
	t := r.t
	t.Helper()
	home := filepath.Join(t.TempDir(), "omp-bare")
	agent := filepath.Join(home, ".omp", "profiles", "legion-bare", "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	stand := newPaneStandin(t, "barepane")
	writeProofFile(t, filepath.Join(agent, "models.yml"), "# Written by role_prompt_rule_live_test.go.\nproviders:\n"+
		standinProviderEntry("barepane", stand.url, false))
	writeProofFile(t, filepath.Join(agent, "config.yml"), "# Written by role_prompt_rule_live_test.go.\nenabledModels:\n  - "+
		standinModel("barepane")+"\nstartup:\n  setupWizard: false\n")
	return home
}

// startComposition starts `omp --mode rpc --append-system-prompt <file>` under home, its standard
// input held open so it runs until the test ends. It waits for a readable, nonempty command line
// and reads the prompt from those process bytes (promptFromCmdline), failing on an early exit.
func (r *rolePromptRuleLive) startComposition(home, file string) launchedPrompt {
	t := r.t
	t.Helper()
	cmd := exec.Command(r.omp, "--mode", "rpc", promptWord, file)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OMP_PROFILE=legion-bare", "LANG=C.UTF-8", "TMPDIR=" + t.TempDir()}
	if run := os.Getenv(rigRunEnv); run != "" {
		cmd.Env = append(cmd.Env, rigRunEnv+"="+run)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	logPath := file + ".log"
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		_ = stdin.Close()
		t.Fatalf("open Oh My Pi's output for %s: %v", file, err)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = logFile.Close()
		t.Fatalf("start Oh My Pi for %s: %v", file, err)
	}
	ended := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		_ = logFile.Close()
		close(ended)
	}()
	failExit := func() {
		output, readErr := os.ReadFile(logPath)
		r.fails("composition-process", "Oh My Pi for %s (pid %d) exited before the proof stopped it: %s (Wait: %v); output from %s (read error: %v):\n%s",
			file, cmd.Process.Pid, cmd.ProcessState, waitErr, logPath, readErr, output)
	}
	checkExit := func() {
		select {
		case <-ended:
			failExit()
		default:
		}
	}
	t.Cleanup(func() {
		defer stdin.Close()
		checkExit()
		killErr := cmd.Process.Kill()
		<-ended
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if killErr != nil || !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			failExit()
		}
	})
	pid := cmd.Process.Pid
	path := "/proc/" + strconv.Itoa(pid) + "/cmdline"
	var read launchedPrompt
	r.await("a readable, nonempty "+path+" carrying the prompt for "+file+" (output: "+logPath+")",
		testwait.Bounded(t, paneReady, 30*time.Second), func() bool {
			checkExit()
			raw, err := os.ReadFile(path)
			checkExit()
			if err != nil || len(raw) == 0 || raw[0] == 0 {
				return false
			}
			// Only an unavailable command line is retried. Missing arguments and unreadable
			// prompt files fail in the same parser every other process uses.
			read = r.promptFromCmdline(pid, 0, "the process started for "+file, raw)
			checkExit()
			return true
		})
	return read
}

// descendantCarrying is the pid of a live process below root, its child or a child of those, whose
// own command line holds word, 0 for none: the first such in /proc's order. It reads every
// process's parent first, and the command line of root's descendants alone.
func descendantCarrying(root int, word string) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	parents := map[int]int{}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		status, err := os.ReadFile("/proc/" + entry.Name() + "/status")
		if err != nil {
			continue
		}
		parents[pid] = parentOf(string(status))
		pids = append(pids, pid)
	}
	below := func(pid int) bool {
		for at, depth := parents[pid], 0; at > 1 && depth < 16; at, depth = parents[at], depth+1 {
			if at == root {
				return true
			}
		}
		return false
	}
	for _, pid := range pids {
		if !below(pid) {
			continue
		}
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err == nil && slices.Contains(strings.Split(string(raw), "\x00"), word) {
			return pid
		}
	}
	return 0
}

// everyCompositionWithinItsCeiling prints, for every composition size_test.go's ceilings names, the
// process it ran in, its prompt file's bytes, its composed size read from that file and its
// ceiling, and fails where a composition ran in no process or is over its ceiling.
func (r *rolePromptRuleLive) everyCompositionWithinItsCeiling() {
	t := r.t
	t.Helper()
	names := slices.Sorted(maps.Keys(r.ceilings))
	var missing, over []string
	for _, name := range names {
		size, ok := r.sizes[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		ceiling := r.ceilings[name]
		r.note("composed size: %-40s process %-7d prompt file %6d bytes, composed %6d bytes, ceiling %6d, %+d, started by %s",
			strconv.Quote(name), size.pid, size.file, size.composed, ceiling, size.composed-ceiling, size.by)
		if size.by == startedByProof {
			r.note("departure: the %s has no launch path at this head (prompts.Composer.ComposeSubOwner has no caller outside tests, and claim.RoleSubOwner builds no claim token), so this proof started its Oh My Pi itself", name)
		}
		if size.composed > ceiling {
			over = append(over, fmt.Sprintf("%s (%d bytes, ceiling %d)", name, size.composed, ceiling))
		}
	}
	if len(missing) > 0 {
		r.fails("every-composition", "no process ran the compositions %v that size_test.go's ceilings name", missing)
	}
	if len(over) > 0 {
		r.fails("within-ceiling", "the composed size read from the process is over its ceiling for %v", over)
	}
	r.note("all %d compositions size_test.go names ran in a process of their own, each within its ceiling", len(names))
}

// readCeilings is size_test.go's ceilings: the composite literal the package-level `ceilings`
// holds, each key its composition's name and each value its ceiling in bytes, read from the file
// itself, so the proof holds each process to the number the size test records.
func readCeilings(t *testing.T, path string) map[string]int {
	t.Helper()
	file, err := parser.ParseFile(gotoken.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	ceilings := map[string]int{}
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "ceilings" || len(spec.Values) != 1 {
			return true
		}
		literal, ok := spec.Values[0].(*ast.CompositeLit)
		if !ok {
			return false
		}
		for _, element := range literal.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, keyOK := pair.Key.(*ast.BasicLit)
			value, valueOK := pair.Value.(*ast.BasicLit)
			if !keyOK || !valueOK || key.Kind != gotoken.STRING || value.Kind != gotoken.INT {
				continue
			}
			name, err := strconv.Unquote(key.Value)
			bytes, convErr := strconv.Atoi(value.Value)
			if err == nil && convErr == nil {
				ceilings[name] = bytes
			}
		}
		return false
	})
	if len(ceilings) == 0 {
		t.Fatalf("%s holds no `ceilings` map of composition names to bytes", path)
	}
	return ceilings
}

func roleProofComposer(t *testing.T) *prompts.Composer {
	t.Helper()
	return roleProfileComposer(t)
}

func roleProofText(t *testing.T, c *prompts.Composer, role claim.Role, root bool) string {
	t.Helper()
	parts, err := c.Compose(role, root)
	if err != nil {
		t.Fatalf("compose guidance for %s (root %t): %v", role, root, err)
	}
	text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: parts.RolePromptPaths})
	if err != nil || strings.TrimSpace(text) == "" {
		t.Fatalf("read embedded guidance for %s (root %t): %v", role, root, err)
	}
	return text
}

// launchOf reads the address the daemon assigned to the claim's latest launch.
func (r *rolePromptRuleLive) launchOf(token claim.Token) runtime.SpawnSpec {
	r.t.Helper()
	launches := r.rt.LaunchesOf(token)
	if len(launches) == 0 {
		r.t.Fatalf("the proof's runtime records no launch of %s", token)
	}
	return launches[len(launches)-1]
}

// launchedPromptOf is the prompt the claim's own Oh My Pi was launched with: the contents of the
// file the `--append-system-prompt` word of that process's /proc/<pid>/cmdline names, the
// kernel's own copy of its argv, one word per NUL-separated field.
//
// The pid the claim's locator carries is the shim's, not the agent's: localruntime_live_test.go
// launches `legion worker-shim … -- omp --mode rpc --append-system-prompt <prompt file>` and
// records that process's pid, and the shim starts Oh My Pi as a child (internal/shim/shim.go's
// exec.Command) rather than exec'ing into it. So this walks /proc for the shim's own child whose
// argv[0] is the Oh My Pi this run launches, and reads that child. A shim that dropped or
// rewrote the prompt fails here, where a read of the shim's own argv would pass it.
func (r *rolePromptRuleLive) launchedPromptOf(token claim.Token) launchedPrompt {
	t := r.t
	t.Helper()
	held := r.claim(token)
	if held.Locator == nil {
		t.Fatalf("%s is %s and the daemon's claim listing gives it no locator, so it names no process to read", token, held.State)
	}
	shim, _, err := parseLocalIncarnation(held.Locator.Incarnation)
	if err != nil {
		t.Fatalf("the locator of %s names no pid: %v", token, err)
	}
	return r.promptOf(r.ompChildOf(token, shim), shim, string(token)+"'s Oh My Pi")
}

// promptOf is the prompt the Oh My Pi process pid runs under: the contents of the file the last
// `--append-system-prompt` word of its own /proc/<pid>/cmdline names. A command line it cannot
// read, an argv with no prompt word, and a prompt file that cannot be read — which Oh My Pi would
// have taken as the prompt's text — each end the proof naming what it found. shim is the pid of
// the shim that started it, 0 for one the proof started itself, and what names the process.
func (r *rolePromptRuleLive) promptOf(pid, shim int, what string) launchedPrompt {
	t := r.t
	t.Helper()
	path := "/proc/" + strconv.Itoa(pid) + "/cmdline"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s, the command line %s was launched with: %v; the panes' own output is under %s",
			path, what, err, r.rt.paneLogs)
	}
	return r.promptFromCmdline(pid, shim, what, raw)
}

// promptFromCmdline reads the prompt named by one actual /proc/<pid>/cmdline snapshot, so a
// readiness read and the prompt read use the same process bytes.
func (r *rolePromptRuleLive) promptFromCmdline(pid, shim int, what string, raw []byte) launchedPrompt {
	t := r.t
	t.Helper()
	argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	// From the end, because Oh My Pi applies the last such word. A launch builds exactly one, so
	// the two readings agree today; this one is the word the process runs under whatever the argv
	// carries.
	for i := len(argv) - 1; i >= 0; i-- {
		if argv[i] != promptWord {
			continue
		}
		if i+1 == len(argv) {
			t.Fatalf("%s (pid %d, under shim %d) was launched with %s as the last word of its argv, so it carries no prompt: %s",
				what, pid, shim, promptWord, argvSummary(argv))
		}
		file := argv[i+1]
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s (pid %d, under shim %d) was launched with %s %s, which could not be read, so it ran under that path's own text: %v",
				what, pid, shim, promptWord, file, err)
		}
		return launchedPrompt{pid: pid, shim: shim, prompt: string(text)}
	}
	t.Fatalf("%s (pid %d, under shim %d) was launched with no %s word at all; its argv is %s",
		what, pid, shim, promptWord, argvSummary(argv))
	return launchedPrompt{}
}

// ompChildOf is the pid of the Oh My Pi the shim at pid shim started: the live process whose
// PPid is that shim and whose argv[0] is the binary LEGION_OMP_PATH names. /proc is walked
// rather than /proc/<pid>/task/<tid>/children read, because that file lists only the children
// one thread of the process forked, and the Go shim forks from whichever of its threads runs
// exec.Command: measured in a gVisor pod, the shim's main thread listed no child while another
// of its threads listed its Oh My Pi. A process that ends between the two reads is passed over,
// as a walk of /proc must do.
func (r *rolePromptRuleLive) ompChildOf(token claim.Token, shim int) int {
	t := r.t
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("read /proc to find the Oh My Pi %s's shim (pid %d) started: %v", token, shim, err)
	}
	var ofTheShim []string
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == shim {
			continue
		}
		status, err := os.ReadFile("/proc/" + entry.Name() + "/status")
		if err != nil || parentOf(string(status)) != shim {
			continue
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		if len(argv) == 0 {
			continue
		}
		if argv[0] == r.omp {
			return pid
		}
		ofTheShim = append(ofTheShim, fmt.Sprintf("%d %s", pid, argv[0]))
	}
	t.Fatalf("the shim of %s (pid %d) has no live child whose argv[0] is %s, the Oh My Pi this run launches; its children are %v, and that pane's own output is under %s",
		token, shim, r.omp, ofTheShim, r.rt.paneLogs)
	return 0
}

// parentOf is the PPid a /proc/<pid>/status holds, or 0 when it holds none.
func parentOf(status string) int {
	for _, line := range strings.Split(status, "\n") {
		rest, found := strings.CutPrefix(line, "PPid:")
		if !found {
			continue
		}
		parent, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0
		}
		return parent
	}
	return 0
}

// argvSummary is an argv as a failure names it: every word, each quoted and cut (promptShown).
func argvSummary(argv []string) string {
	words := make([]string, 0, len(argv))
	for _, word := range argv {
		words = append(words, promptShown(word))
	}
	return "[" + strings.Join(words, " ") + "]"
}

// promptShown is a word or a prompt as a failure prints it: quoted, and when it is longer than
// argvWordShown, cut to its first runes with its length given. The cut is of runes rather than
// bytes, since a role prompt carries `—` and `…` and half a rune reads as an escape.
func promptShown(text string) string {
	if runes := []rune(text); len(runes) > argvWordShown {
		text = fmt.Sprintf("%s… (%d bytes)", string(runes[:argvWordShown]), len(text))
	}
	return strconv.Quote(text)
}

// ---- the stand-ins of the daemon's GitHub and of its Dispatch board's project listing ---------------

// The issues' repository as the GitHub stand-in holds it (serveRoleFileGitHub): every branch, main
// among them, at ruleMainHead, and the pull request the seed records open for the reviewer's issue,
// ruleReviewPull, at ruleReviewHead on main.
const (
	ruleMainHead   = "0000000000000000000000000000000000000001"
	ruleReviewPull = 41
	ruleReviewHead = "0000000000000000000000000000000000000002"
)

// serveRoleFileGitHub is GitHub's REST root as each launch reads the
// issues' repository (liveRepo) for its role file (repositoryRoles.fetch): its default branch's
// head at a commit of its own, and no role file at it (404), so each launch carries none, as a
// repository with no `.legion/roles/` composes; the pull request of the issue of the reviewer
// among roles, ruleReviewPull, open on its issue's branch at ruleReviewHead and on main at its
// head, mergeable and clean, which the reviewer's launch reads the base it reviews against from
// (readReviewBase), while the GraphQL root knows no pull request; and a branch the workflow makes
// taken. Nothing else is answered.
func serveRoleFileGitHub(t *testing.T, roles []ruleRole) string {
	t.Helper()
	repo := "/repos/" + liveRepo
	var reviewed string
	for _, seeded := range roles {
		if seeded.role == claim.RoleReviewer {
			reviewed = seeded.issue
		}
	}
	if reviewed == "" {
		t.Fatal("the proof seeds no reviewer, whose pull request the GitHub stand-in answers")
	}
	pull := repo + "/pulls/" + strconv.Itoa(ruleReviewPull)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case req.Method == http.MethodPost && path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case req.Method == http.MethodGet && path == repo:
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","private":false}`, liveRepo)
		case req.Method == http.MethodGet && path == pull:
			_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z","mergeable":true,"mergeable_state":"clean"}`,
				ruleReviewPull, "legion/"+reviewed, ruleReviewHead, liveRepo, ruleMainHead, liveRepo)
		case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/git/ref/heads/"):
			_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+strings.TrimPrefix(path, repo+"/git/ref/heads/"), ruleMainHead)
		case req.Method == http.MethodPost && path == repo+"/git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

// frontProjectListing is board's address behind a front that answers Dispatch's project listing,
// GET /api/v1/projects, which the live proofs' board does not model, with project and no default
// repository: the controller's launch reads its project's default
// repository's role file (repositoryRoles.controller), and a project with none reads nothing of
// GitHub. Every other request goes to the board.
func frontProjectListing(t *testing.T, board, project string) string {
	t.Helper()
	target, err := url.Parse(board)
	if err != nil {
		t.Fatalf("the board's address %q: %v", board, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/projects" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"key":%q,"name":%q}]`, project, "The live proof's project "+project)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	return front.URL
}

// ---- the Oh My Pi profile and the overlays -----------------------------------------------------------

// writeOmpProfile writes the profile every pane shares: one stand-in provider for each pane, one
// model each, and the settings a pane needs to run unattended. The context window is declared
// because a composed role prompt is tens of kilobytes, which is a session Oh My Pi would otherwise
// compact before its first turn.
func (r *rolePromptRuleLive) writeOmpProfile() {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/role_prompt_rule_live_test.go.\nproviders:\n")
	for _, provider := range r.paneProviders() {
		models.WriteString(standinProviderEntry(provider.name, provider.url, false))
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(provider.name))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/role_prompt_rule_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			// A fresh profile opens Oh My Pi's setup wizard, and a pane waiting on it never starts.
			"startup:\n  setupWizard: false\n")
}

// paneProviders is each pane's stand-in, named as its provider: every seeded role's, in the seed's
// order, then the controller's.
func (r *rolePromptRuleLive) paneProviders() []*paneStandin {
	providers := make([]*paneStandin, 0, len(r.seededRoles())+1)
	for _, seeded := range r.seededRoles() {
		providers = append(providers, r.panes[r.token(seeded.issue, seeded.role)])
	}
	return append(providers, r.panes[r.controller])
}

// writeOverlays writes the Oh My Pi overlays each pane is told through PI_CONFIG_FILES: the
// operator's own, which every pane names first and which turns `retry.enabled` off so the host
// walks no fallback chain of its own, and one per claim naming the single model that claim's
// stand-in serves (writeRoleOverlay), so each claim's chain has no fallback below it.
func (r *rolePromptRuleLive) writeOverlays(work string) map[claim.Token][]string {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	overlays := map[claim.Token][]string{}
	for _, seeded := range r.seededRoles() {
		path := filepath.Join(dir, seeded.issue+"-"+string(seeded.role)+".yml")
		writeRoleOverlay(t, path, standinModel(seeded.provider))
		overlays[r.token(seeded.issue, seeded.role)] = []string{operator, path}
	}
	controller := filepath.Join(dir, "controller.yml")
	writeRoleOverlay(t, controller, standinModel(ruleControllerProvider))
	overlays[r.controller] = []string{operator, controller}
	return overlays
}
