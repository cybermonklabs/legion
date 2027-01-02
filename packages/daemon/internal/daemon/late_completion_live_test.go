//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/hosttool"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudebridge"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/sqlcheck"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	lateImplementerProvider = "implementerpane"
	lateTesterProvider      = "testerpane"
	lateReviewerProvider    = "reviewerpane"
	lateSpareProvider       = "sparepane"
	lateMergerProvider      = "mergerpane"
	lateArchitectProvider   = "architectpane"
)

const lateCompletionAnswered = "api: handoff completion answered"

const lateReply = "Standing by for the daemon's next task: the legion tool has answered."

const (
	lateImplementerEntry  = "take up the implementing work the release before left"
	lateImplementerRepeat = "report the implementing completion again"
	lateTesterRepeat      = "report the testing completion again"
)

func lateRepeatTask(marker string) string {
	return "LATE-COMPLETION: " + marker + " with the legion tool."
}

type lateCompletionLive struct {
	twoTree         *twoTreeHarness
	twoTreeInputs   *twoTreeInputs
	oldSubcase      oldSubcase
	rollbackSubcase string
	retainedTurns   map[claim.Token]int
	unrelatedKey    string
	liveAgentProof
	dispatch                                       *handoffDispatch
	tokens                                         *workflowTokenRecorder
	key, title, head                               string
	number                                         int
	github                                         *liveGitHub
	panes                                          map[claim.Token]*completionStandin
	spare                                          *paneStandin
	home, profile                                  string
	overlays                                       map[claim.Token][]string
	spareOverlays                                  []string
	workspace, testerCommit                        string
	run                                            fixturegit.Runner
	implementerCall, implementerRepeatCall         *paneCall
	testerCall, testerReportCall, testerRepeatCall *paneCall
	testerChangedCall                              *paneCall
	taskClient                                     *dispatch.HTTPClient
	retained, testerRetained                       retainedLaunch
	implementRecord, testRecord                    handoffRecord
	implementReceipt, testReceipt                  report.Receipt
	implementMark                                  time.Time
	arrivalsMu                                     sync.Mutex
	arrivals                                       []lateArrival
	testerRefusal                                  lateAnswer
	implementerRepeat, testerRepeat                lateAnswer
}

type lateAnswer struct {
	result toolResult
	lines  []loggedRecord
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestLateCompletionsThroughTheRealLegionToolLive(t *testing.T) {
	fixtureenv.Live(t)
	proveLateCompletionPairing(t, runtime.BackendOmp, "")
}

const (
	lateCompletionDaemonClone    = "LEGION_TEST_LATE_COMPLETION_DAEMON_CLONE"
	lateCompletionDispatchClone  = "LEGION_TEST_LATE_COMPLETION_DISPATCH_CLONE"
	lateCompletionDispatchBinary = "LEGION_TEST_LATE_COMPLETION_DISPATCH_BINARY"
)

//nolint:paralleltest // Only the Bazel parent can run in parallel; the subprocess and non-Bazel proof own their process environment.
func TestLateCompletionsThroughTheRealClaudeLegionToolLive(t *testing.T) {
	var env []string
	if os.Getenv("LEGION_E2E_STEP_MODELS_EVIDENCE") != "" && os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		t.Parallel()
		// The child owns its detached processes; this parent owns both database
		// clones and can reuse the templates that the other chain case uses.
		binary, dsn := scratchDispatchClone(t, proofCheckoutRoot(t))
		env = []string{
			lateCompletionDaemonClone + "=" + testDSN(t),
			lateCompletionDispatchClone + "=" + dsn,
			lateCompletionDispatchBinary + "=" + binary,
		}
	}
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") == "" {
		fixtureenv.Live(t)
	}
	runOwnedOmpProof(t, func(homeRoot string) {
		proveLateCompletionPairing(t, runtime.BackendClaude, homeRoot)
	}, env...)
}

func proveLateCompletionPairing(t *testing.T, backend runtime.Backend, homeRoot string) {
	inputs := loadTwoTreeInputs(t)
	if inputs == nil || inputs.Old == nil {
		r := newLateCompletionLive(t, backend, inputs, "", homeRoot)
		r.proveLateCompletions()
		r.recordTwoTreePairing()
		return
	}
	subcases := []oldSubcase{oldEarlyRetro, oldHeldMerger}
	if inputs.ViaSupport && inputs.Old.Contract < 312 {
		subcases[0] = oldRetroBeforeMerge
	}
	var runs []twoTreeRun
	for i, subcase := range subcases {
		t.Run(string(subcase), func(t *testing.T) {
			if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
				evidence := filepath.Join(filepath.Dir(daemonLog), string(subcase))
				if err := os.MkdirAll(evidence, 0o700); err != nil {
					t.Fatalf("make the %s evidence directory: %v", subcase, err)
				}
				t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
			}
			if i > 0 {
				testnats.Empty(t, os.Getenv(liveNATSURLEnv))
			}
			fmt.Printf("== subcase %s\n", subcase)
			r := newLateCompletionLive(t, backend, inputs, string(subcase), homeRoot)
			r.proveLateCompletions()
			runs = append(runs, r.twoTreeRun())
		})
	}
	if len(runs) != len(subcases) {
		t.Skipf("%d of the %d OLD runs ran, so the row writes no receipt", len(runs), len(subcases))
	}
	writeTwoTreePairing(t, inputs, runs...)
}

func (r *lateCompletionLive) proveLateCompletions() {
	r.step("step1-the-implementer-whose-retained-launch-the-upgrade-imported-completes-implementing-through-the-real-tool-at-its-pushed-head", r.implementerCompletes)
	r.step("step2-the-finished-implementer-calls-handoff-complete-again-over-the-testers-commit-in-the-shared-workspace", r.finishedImplementerRepeats)
	if r.twoTreeInputs == nil {
		r.step("step3-the-testers-completion-is-refused-while-no-imported-launch-serves-its-claim", r.unimportedClaimIsRefused)
	}
	r.step("step4-the-tester-the-task-engine-launched-completes-testing-through-the-real-tool-naming-its-own-test-report", r.testerCompletes)
	r.step("step5-the-finished-tester-calls-handoff-complete-again-and-writes-no-second-report", r.finishedTesterRepeats)
	r.step("step6-each-answer-is-the-branchs-head-in-one-request", r.eachAnswerIsTheBranchs)
	if r.twoTreeInputs == nil {
		r.step("step7-the-daemon-itself-refuses-the-completion-of-a-claim-no-imported-launch-serves", r.daemonRefusesAnUnimportedClaim)
	}
}

func newLateCompletionLive(t *testing.T, backend runtime.Backend, inputs *twoTreeInputs, subcase, homeRoot string) *lateCompletionLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		if backend != runtime.BackendClaude {
			t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/late-completion.sh requires it", liveOmpPathEnv)
		}
		omp = testbin.OMP(t)
	}
	var claude tmux.ClaudeLaunch
	if backend == runtime.BackendClaude {
		claude.Binary = testbin.Claude(t)
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	claude.Bun = bun
	for _, tool := range []string{"jj", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal(err)
		}
	}
	var proof liveProof
	if inputs != nil {
		proof = newLiveProofWith(t, os.Getenv(liveNATSURLEnv), true, false)
	} else if backend == runtime.BackendClaude && os.Getenv(liveNATSURLEnv) == "" {
		if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
			evidence := filepath.Join(filepath.Dir(daemonLog), "late-completion")
			if err := os.MkdirAll(evidence, 0o700); err != nil {
				t.Fatalf("make the late-completion evidence directory: %v", err)
			}
			t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
		}
		natsURL := testnats.InProcessURL(t)
		if dsn := os.Getenv(lateCompletionDaemonClone); dsn != "" {
			cfg := workflowConfigWith(t, testConfigOn(t, dsn), natsURL, workflowDispatch)
			proof = newLiveProofWithConfig(t, cfg, true, false)
		} else {
			proof = newLiveProofOn(t, natsURL)
		}
	} else {
		proof = newLiveProof(t, "scripts/e2e/late-completion.sh")
	}
	if inputs == nil {
		if err := sqlcheck.Load(t.Context(), proof.st.Pool()); err != nil {
			t.Fatalf("load the current SQL fences before booting the retained database: %v", err)
		}
		st, dsn := storeOfTheReleaseBefore(t)
		proof.st, proof.cfg.PostgresDSN = st, dsn
	}
	proof.cfg.Project = "LC" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	if backend == runtime.BackendClaude {
		proof.cfg.WorkerBackends = map[claim.Role]runtime.Backend{
			claim.RoleImplementer: backend, claim.RoleTester: backend, claim.RoleReviewer: backend, claim.RoleMerger: backend,
		}
	}
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &lateCompletionLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		tokens:         &workflowTokenRecorder{},
		title:          "a role completes a phase the issue has left",
		number:         int(number) + 1,
		panes:          map[claim.Token]*completionStandin{},
		twoTreeInputs:  inputs,
	}
	if inputs != nil && inputs.Old != nil {
		r.oldSubcase = oldSubcase(subcase)
	} else if os.Getenv("LEGION_E2E_TWO_TREE_MODE") == "rollback" {
		r.rollbackSubcase = subcase
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	if backend == runtime.BackendClaude {
		r.note("Oh My Pi %s at %s", strings.TrimSpace(string(version)), omp)
		version, err := exec.Command(claude.Binary, "--version").Output()
		if err != nil {
			t.Fatalf("read the Claude Code version of %s: %v", claude.Binary, err)
		}
		r.note("Claude Code %s at %s", strings.TrimSpace(string(version)), claude.Binary)
	} else {
		r.note("Oh My Pi %s at %s (the pod's build, which is the fleet's pin and not this branch's fetch)",
			strings.TrimSpace(string(version)), omp)
	}

	root := proofCheckoutRoot(t)
	r.dispatch = startHandoffDispatchOn(t, scratchDispatchOptions{
		root:     root,
		binary:   os.Getenv(lateCompletionDispatchBinary),
		database: os.Getenv(lateCompletionDispatchClone),
	})
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.setUpDispatch()

	work := t.TempDir()
	if inputs != nil {
		r.legion = inputs.Client.Legion
	} else {
		r.legion = buildProofLegion(t, root, work)
	}
	r.profile = "legion-late-completion-" + strings.ToLower(r.cfg.Project)
	r.home = filepath.Join(work, "omp-home")
	if homeRoot != "" {
		r.home = filepath.Join(homeRoot, r.profile)
	} else {
		t.Cleanup(func() { takeDownOmpHome(t, r.home) })
	}
	if inputs != nil && r.initialTwoTreeServer().Commit != inputs.Client.Commit {
		// Each release gets a profile with its own plugins, and nothing starts Oh My Pi in this one.
		makeProofHome(t, r.home, omp)
	} else {
		packProofPlugins(t, root, work, r.home, r.profile, omp)
	}
	if backend == runtime.BackendClaude {
		claude.PluginDir = buildClaudeEnvoy(t, root, work, claude.Bun)
		r.note("built the claude-envoy plugin this checkout ships into %s", claude.PluginDir)
	}
	r.panes[r.token(claim.RoleImplementer)] = newCompletionStandin(t, lateImplementerProvider, backend)
	r.panes[r.token(claim.RoleTester)] = newCompletionStandin(t, lateTesterProvider, backend)
	r.panes[r.token(claim.RoleReviewer)] = newCompletionStandin(t, lateReviewerProvider, backend)
	r.spare = newPaneStandin(t, lateSpareProvider)
	r.panes[r.token(claim.RoleMerger)] = newCompletionStandin(t, lateMergerProvider, backend)
	r.panes[r.token(claim.RoleArchitect)] = newCompletionStandin(t, lateArchitectProvider, runtime.BackendOmp)
	r.writeOmpProfile()
	r.writeOverlays(work)

	var claudeEnvironments map[claim.Token][]string
	if backend == runtime.BackendClaude {
		claudeEnvironments = make(map[claim.Token][]string, len(r.panes))
		for token, pane := range r.panes {
			if pane.harness != runtime.BackendClaude {
				continue
			}
			tmp := testtmp.Dir(t, claudebridge.InboxLongestPath)
			claudeEnvironments[token] = append(claudeStandinEnvironment(pane.url), "TMPDIR="+tmp)
		}
	}

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	if inputs == nil {
		r.rt.daemonURL = r.countCompletionArrivals(r.cfg.DaemonURL)
	}
	r.rt.dispatchURL, r.rt.dispatchTokenFile = r.cfg.DispatchURL, ""
	r.rt.environment = append(r.rt.environment, sharedScratchBroker().withDaemonIdentity([]string{"DISPATCH_TOKEN_BROKER=1"})...)
	r.rt.overlays = func(token claim.Token) []string {
		token = r.drivenToken(token)
		if pane := r.panes[token]; pane != nil && pane.harness == runtime.BackendClaude {
			return nil
		}
		if overlays, driven := r.overlays[token]; driven {
			return overlays
		}
		return r.spareOverlays
	}
	if backend == runtime.BackendClaude {
		r.rt.claude = claude
		r.rt.claimEnvironment = func(token claim.Token) []string {
			return claudeEnvironments[r.drivenToken(token)]
		}
	}
	if inputs == nil {
		r.initWorkspace(work)
	} else {
		r.initTwoTreeWorkspace(work)
		claude = r.twoTreeClaude(claude, work)
	}
	r.serveGitHub()

	implementerMarker := "Phase: implementing."
	if inputs == nil {
		implementerMarker = handoffReportMarker
	}
	r.implementerCall = r.panes[r.token(claim.RoleImplementer)].arm(implementerMarker, r.implementation(), true)
	testerMarker := handoffReportMarker
	if inputs != nil {
		testerMarker = "Phase: testing."
	}
	r.testerCall = r.panes[r.token(claim.RoleTester)].arm(testerMarker, r.testing(), true)
	if inputs == nil {
		r.implementerRepeatCall = r.implementerCall.then(map[string]any{"op": "handoff_complete",
			"summary": "Implementing is done; reporting it again.", "report": r.report("implement")}, true)
		r.testerReportCall = r.testerCall.then(r.testing(), true)
		r.testerRepeatCall = r.testerReportCall.then(map[string]any{"op": "handoff_complete",
			"summary": "Testing is done; reporting it again.", "verdict": "pass", "report": r.report("test")}, true)
		r.testerChangedCall = r.testerRepeatCall.then(map[string]any{"op": "handoff_complete",
			"summary": "Testing is done; reporting it changed.", "verdict": "pass", "report": r.changedReport()}, true)
	}
	r.seedLateCompletionFixture()
	r.daemon = newRecordingLog(r.log())
	if inputs == nil {
		r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	} else {
		r.bootTwoTree(work, backend, claude)
	}
	r.note("Dispatch %s (database of its own, NATS off), project %s with default repository %s, issue %s; daemon at dispatch_url %s, each pane told it as DISPATCH_URL",
		r.dispatch.base, r.cfg.Project, liveRepo, r.key, r.cfg.DispatchURL)
	return r
}

func (r *lateCompletionLive) setUpDispatch() {
	t := r.t
	t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v2/projects", map[string]string{"key": r.cfg.Project, "name": "Late completion live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
	var created struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": r.title}, http.StatusCreated, &created)
	if created.Key == "" {
		t.Fatalf("Dispatch created the issue %q with no key", r.title)
	}
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
	r.key = created.Key
}

func (r *lateCompletionLive) token(role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, r.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *lateCompletionLive) initWorkspace(work string) {
	t := r.t
	t.Helper()
	r.run = fixturegit.Isolated(t, r.home)
	r.workspace = r.rt.workDir(liveRepo, r.key)
	if err := os.MkdirAll(r.workspace, 0o700); err != nil {
		t.Fatalf("make the panes' working directory %s: %v", r.workspace, err)
	}
	origin := filepath.Join(work, "origin.git")
	branch := "legion/" + r.key
	r.run.Run(r.workspace, fixturegit.JJInit("", true)...)
	writeProofFile(t, filepath.Join(r.workspace, "implementation.txt"), "The change "+r.key+" asks for.\n")
	r.workspaceJJ("commit", "-m", "implement "+r.key, "implementation.txt")
	r.workspaceJJ("bookmark", "set", branch, "-r", "@-")
	r.head = r.workspaceJJ("log", "-r", "@-", "--no-graph", "-T", "commit_id")
	ref := "refs/heads/" + branch
	r.run.Run(work, fixturegit.InitBare(origin, "")...)
	r.run.Run(work, "git", "--git-dir", origin, "fetch", "--quiet", r.workspaceJJ("git", "root"), ref+":"+ref)
	r.workspaceJJ("git", "remote", "add", "origin", origin)
	r.workspaceJJ("git", "fetch", "--remote", "origin")
	if pushed := r.pushedHead(); pushed != r.head {
		t.Fatalf("%s@origin is %q, want the implementer's commit %s", branch, pushed, r.head)
	}
	r.note("the panes' workspace %s stands on the implementer's commit %s, which %s@origin is (%s)", r.workspace, r.head, branch, origin)
}

func (r *lateCompletionLive) workspaceJJ(args ...string) string {
	r.t.Helper()
	return strings.TrimSpace(r.run.Out(r.workspace, append([]string{"jj"}, args...)...))
}

func (r *lateCompletionLive) pushedHead() string {
	r.t.Helper()
	return r.workspaceJJ("log", "-r", fmt.Sprintf("remote_bookmarks(exact:%q, exact:\"origin\")", "legion/"+r.key), "--no-graph", "-T", "commit_id")
}

func (r *lateCompletionLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens, o.githubAPI = r.tokens, r.github.url
	if launch := r.rt.claude; launch.Binary != "" {
		o.environ = append(os.Environ(), tmuxBootEnviron(r.cfg.StateDir,
			toolEnv("claude")+"="+launch.Binary, toolEnv("bun")+"="+launch.Bun, claudePluginDirEnv+"="+launch.PluginDir)...)
	}
	return o
}

func (r *lateCompletionLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	listed := r.dispatch.issue(r.key)
	engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	if err := store.TransactScoped(ctx, r.st.Pool(), "the late completion's seed", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: listed.Title, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
		}, phase.Implementing)
		if err != nil {
			return err
		}
		if err := r.records.MarkRunStarted(ctx, tx, r.key, issue.Generation, r.key, time.Now().UTC(), true); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: r.key, Repo: liveRepo, Number: r.number, Branch: "legion/" + r.key,
			HeadSHA: r.head, Base: "main", Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		}); err != nil {
			return err
		}
		if err := r.admit(ctx, tx, r.key); err != nil {
			return err
		}
		return startRoles(ctx, tx, r.records, engine, issue, []claim.Role{claim.RoleArchitect, claim.RoleImplementer})
	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.key, err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect} {
		writePrompt(t, r.cfg, r.token(role))
	}
	r.note("seeded %s in %s on pull request #%d at head %s (mergeable, clean); architect and implementer queued through the workflow start path, with no seeded boot credentials",
		r.key, phase.Implementing, r.number, r.head)
}

const lateImplementSummary = "Implemented the change at the head the implement report names, pushed to the branch."

const lateTestSummary = "Tested the head the test report names: it passes."

const lateNoCompletionPhase = "names no completionPhase for this claim"

const lateQuietWatch = 3 * time.Second

const lateArrivalSettle = 5 * time.Second

const lateNoImportedLaunch = "does not serve an imported launch"

const lateAcceptedReport = "accepted"

func (r *lateCompletionLive) implementation() map[string]any {
	return map[string]any{"op": "handoff_complete", "summary": lateImplementSummary, "report": r.report("implement")}
}

func (r *lateCompletionLive) implementFacts() report.Facts {
	return report.Facts{Summary: lateImplementSummary, Commit: r.head, Body: r.report("implement")}
}

func (r *lateCompletionLive) testFacts() report.Facts {
	return report.Facts{Summary: lateTestSummary, Verdict: "pass", Commit: r.head, Body: r.report("test")}
}

func (r *lateCompletionLive) testing() map[string]any {
	return map[string]any{"op": "handoff_complete", "summary": lateTestSummary, "verdict": "pass", "report": r.report("test")}
}

const handoffReportMarker = "Task report identity: "

type handoffReportIdentity struct {
	Run          string `json:"run"`
	Launch       int    `json:"launch"`
	BindingID    string `json:"binding_id"`
	AfterReceipt string `json:"after_receipt,omitempty"`
	Phase        string `json:"phase"`
	Branch       string `json:"branch,omitempty"`
}

func taskReportIdentity(t *testing.T, task string) (*handoffReportIdentity, string) {
	t.Helper()
	var binding *handoffReportIdentity
	var carried string
	for line := range strings.SplitSeq(task, "\n") {
		if text, ok := strings.CutPrefix(strings.TrimSpace(line), handoffReportMarker); ok {
			if binding != nil {
				t.Fatal("one task contained multiple report identities")
			}
			var got handoffReportIdentity
			if err := json.Unmarshal([]byte(text), &got); err != nil || got.Run == "" || got.Launch <= 0 || got.BindingID == "" || got.Phase == "" {
				t.Fatalf("the delivered task did not carry a complete report identity: %v", err)
			}
			binding, carried = &got, text
		}
	}
	return binding, carried
}

func handoffTaskReport(t *testing.T, call *paneCall) *handoffReportIdentity {
	t.Helper()
	binding, carried := taskReportIdentity(t, call.task)
	if binding != nil {
		call.input["task_report"] = json.RawMessage(carried)
	}
	return binding
}

func requireHandoffReportInputs(t *testing.T, setup string, names ...string) {
	t.Helper()
	for _, name := range names {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is unset; see %s", name, setup)
		}
	}
}

func (r *lateCompletionLive) unimportedClaimIsRefused() {
	t := r.t
	r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
	tester := r.workerToken(claim.RoleTester)
	binding, _ := taskReportIdentity(t, r.testerCall.task)
	if binding == nil {
		t.Fatalf("the task the engine gave the tester of %s carried no report identity: %q", r.key, r.testerCall.task)
	}
	if _, carries := r.testerCall.input["task_report"]; carries {
		t.Fatalf("the tester's first call carries a report identity: %v; want the completion the legacy route takes, with none", r.testerCall.input)
	}
	stood := r.reportInventory()
	mark := time.Now()
	r.testerCall.release()
	result := r.testerCall.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.testerCall), result.isError, result.text)
	if testwait.Holds(lateQuietWatch, 100*time.Millisecond, func() bool {
		return len(r.completionsSince(mark)) > 0 || len(r.arrivalsSince(mark)) > 0
	}) {
		if arrived := r.arrivalsSince(mark); len(arrived) > 0 {
			t.Fatalf("%d completion requests reached the daemon's address in the %s the proof watched after the refusal, the first from %s at %s; want none carried to it",
				len(arrived), lateQuietWatch, arrived[0].from, arrived[0].at.Format(time.RFC3339Nano))
		}
		t.Fatalf("the daemon answered %v in the %s the proof watched after the refusal; want no completion of any claim of %s carried to it",
			answeredLine(r.completionsSince(mark)[0]), lateQuietWatch, r.key)
	}
	r.note("read back: no completion request of any claim of %s arrived at the daemon's address in that window, counted where they arrive rather than where they are answered", r.key)
	for _, line := range r.completionsSince(time.Time{}) {
		r.note("daemon: %s", answeredLine(line))
	}
	if !result.isError || !strings.Contains(result.text, lateNoCompletionPhase) {
		t.Fatalf("the completion a claim no imported launch serves sent over the legacy route was answered %q; want a refusal naming that the daemon %s",
			result.text, lateNoCompletionPhase)
	}
	lines := r.answersSince(time.Time{}, tester)
	if len(lines) != 0 {
		t.Fatalf("the daemon answered %d completions of the tester's claim, first %v; want a refusal no request of the daemon carried",
			len(lines), answeredLine(lines[0]))
	}
	if kept := r.keptReports(); kept != 1 {
		t.Fatalf("the refused completion of %s left %d staged reports, want only the implementer's", r.key, kept)
	}
	if held := r.reportOfAttempt(binding.Run); held != nil {
		t.Fatalf("Dispatch holds %+v for the tester's step of %s, want no report of a completion the daemon refused", *held, r.key)
	}
	r.sameInventory("the refused completion of the tester's claim", stood)
	r.testerRefusal = lateAnswer{result: result, lines: lines}
	r.note("read back: the refusal wrote no report of %s: no staged report beside the implementer's, and Dispatch holds none for the tester's step %s, which still stands in %s",
		r.key, binding.Run, r.issue(r.key).Phase)
}

func (r *lateCompletionLive) implementerCompletes() {
	t := r.t
	implementer := r.token(claim.RoleImplementer)
	call := r.implementerCall
	if r.twoTreeInputs == nil {
		r.turnReaches(implementer, call, 35*time.Second)
	}
	held := r.heldTurn(claim.RoleImplementer, phase.Implementing, call)
	if r.twoTreeInputs == nil {
		r.retained = r.retainedLaunchOf(held)
	}
	mark := time.Now()
	call.release()
	result := call.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
	var line loggedRecord
	if r.twoTreeInputs != nil {
		line = r.settledAnswer("the implementer's completion", mark, implementer)
	} else {
		r.implementMark = mark
		r.noOperatorDeliveryReached(implementer)
		line = r.oneAnsweredInTheTurn("the implementer's completion", mark, implementer)
		r.everyArrivalWasAnswered("step 1's completion of implementing", mark, r.answersSince(mark, implementer))
	}
	r.note("daemon: %s", answeredLine(line))
	if result.isError || line.Attrs["status"] != float64(http.StatusOK) || line.Attrs["commit"] != r.head {
		t.Fatalf("the implementer's completion of implementing was answered %v %v at commit %v, and its tool answered %q; want 200 at its pushed head %s",
			line.Attrs["status"], line.Attrs["code"], line.Attrs["commit"], result.text, r.head)
	}
	if r.twoTreeInputs != nil {
		r.implementRecord = r.recorded(held.Session, "implement", line)
		legacy := r.waitPhase(phase.Testing)
		r.note("read back: %s is in %s; the implementer's phases row holds record %s", r.key, legacy.Phase, heldRecord(legacy, claim.RoleImplementer))
		return
	}
	r.implementReceipt = r.awaitReport("the implementer's report", r.retained, r.implementFacts())
	tester := r.stepWorker(claim.RoleTester, 45*time.Second)
	r.note("read back: the engine started the tester's step of %s as claim %s; Dispatch holds the implement report as receipt %s of the imported launch",
		r.key, tester, r.implementReceipt.ID)
}

func (r *lateCompletionLive) finishedImplementerRepeats() {
	t := r.t
	r.testerCommit = r.commitAsTester()
	stood := r.issue(r.key).Phase
	implementer := r.token(claim.RoleImplementer)
	var result toolResult
	var mark time.Time
	if r.twoTreeInputs != nil {
		result, mark = r.repeatCompletion(claim.RoleImplementer, lateImplementerRepeat,
			map[string]any{"op": "handoff_complete", "summary": "Implementing is done; reporting it again.", "report": r.report("implement")})
	} else {
		call := r.implementerRepeatCall
		r.note("the implementer's pane went on, in the turn the engine's own task began, to its second legion call: %q", call.awaitReached(t, 2*time.Minute))
		mark = time.Now()
		call.release()
		result = call.awaitResult(t, 2*time.Minute)
		r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
	}
	lines := r.answersAfterTurn(mark, implementer)
	for _, line := range lines {
		r.note("daemon: %s", answeredLine(line))
	}
	if r.twoTreeInputs == nil {
		whole := r.answersSince(r.implementMark, implementer)
		if len(whole) != 1 {
			described := make([]string, 0, len(whole))
			for _, line := range whole {
				described = append(described, answeredLine(line))
			}
			t.Fatalf("the daemon answered %d requests for the implementer's claim over the whole turn the engine's task began, want the one its completion carried:\n%s",
				len(described), strings.Join(described, "\n"))
		}
		r.note("read back: the turn the engine's task began has ended, and the daemon answered one request in it, the completion of step 1: %s", answeredLine(whole[0]))
		r.everyArrivalWasAnswered("the whole turn the engine's task began", r.implementMark, whole)
	}
	r.note("read back: requests the daemon answered for the implementer's claim in that turn: %d", len(lines))
	if r.twoTreeInputs == nil {
		branch := claim.IssueBranch(r.key)
		if !result.isError || !strings.Contains(result.text, r.testerCommit) || !strings.Contains(result.text, branch) {
			t.Fatalf("the finished implementer's repeat was answered %q; want the tool's own refusal, which names the tester's commit %s its workspace stands on and the branch %s",
				result.text, r.testerCommit, branch)
		}
	}
	want := phase.Testing
	if r.twoTreeInputs == nil {
		want = stood
	}
	if after := r.issue(r.key); after.Phase != want {
		t.Fatalf("%s is in %s after the finished implementer's repeat, want %s: a completion of work the issue left behind moves nothing", r.key, after.Phase, want)
	}
	if r.twoTreeInputs != nil {
		r.oneRecord("implement", r.implementRecord)
	} else {
		r.sameReport("the implementer's", r.retained, r.implementReceipt)
	}
	r.note("read back: %s still stands in %s", r.key, want)
	r.implementerRepeat = lateAnswer{result: result, lines: lines}
}

func (r *lateCompletionLive) testerCompletes() {
	t := r.t
	held := r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
	tester := r.workerToken(claim.RoleTester)
	if r.twoTreeInputs != nil {
		r.legacyTesterCompletes(held)
		return
	}
	call := r.testerReportCall
	r.note("the pane's turn went on to its second legion call: %q", call.awaitReached(t, 2*time.Minute))
	binding := handoffTaskReport(t, call)
	if binding == nil {
		t.Fatalf("the task the engine gave the tester of %s carried no report identity: %q", r.key, call.task)
	}
	mark := time.Now()
	call.release()
	result := call.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
	if result.isError {
		t.Fatalf("the tester's completion of testing on launch %d of attempt %s answered %q; want the receipt Dispatch wrote",
			binding.Launch, binding.Run, result.text)
	}
	r.testerRetained = retainedLaunch{attempt: binding.Run, launch: uint64(binding.Launch), session: held.Session}
	r.testReceipt = r.awaitReport("the tester's report", r.testerRetained, r.testFacts())
	for _, line := range r.answersSince(mark, tester) {
		r.note("daemon: %s", answeredLine(line))
	}
	if r.testReceipt.Status != lateAcceptedReport {
		t.Fatalf("Dispatch holds the tester's report as %s, want %s: the engine's own route took it", r.testReceipt.Status, lateAcceptedReport)
	}
	r.note("read back: the tester the engine launched reported the task it gave it, which Dispatch holds as receipt %s (%s) of launch %d of attempt %s in the tester's own session, with nothing left staged",
		r.testReceipt.ID, r.testReceipt.Status, r.testerRetained.launch, r.testerRetained.attempt)
}

func (r *lateCompletionLive) finishedTesterRepeats() {
	t := r.t
	stood := r.issue(r.key).Phase
	tester := r.workerToken(claim.RoleTester)
	var result toolResult
	var mark time.Time
	if r.twoTreeInputs == nil {
		call := r.testerRepeatCall
		r.note("the same turn went on to its third legion call, the repeat of a report its launch already wrote: %q", call.awaitReached(t, 2*time.Minute))
		if handoffTaskReport(t, call) == nil {
			t.Fatalf("the task the engine gave the tester of %s carried no report identity for the repeat: %q", r.key, call.task)
		}
		stood := r.reportInventory()
		mark = time.Now()
		call.release()
		result = call.awaitResult(t, 2*time.Minute)
		r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
		if result.isError || strings.Contains(result.text, lateNoCompletionPhase) {
			t.Fatalf("the finished tester's repeat, which carried the report identity its task named, was answered %q; want the receipt its launch already holds, answered again by the route that identity names, not the phase a legacy claim is looked up by",
				result.text)
		}
		var replayed struct {
			ID    string `json:"id"`
			Issue string `json:"issue"`
			Run   string `json:"run"`
		}
		if err := json.Unmarshal([]byte(result.text), &replayed); err != nil ||
			replayed.ID != r.testReceipt.ID || replayed.Issue != r.key || replayed.Run != r.testerRetained.attempt {
			t.Fatalf("the finished tester's repeat was answered %q (%v); want receipt %s of attempt %s of %s again, with no second report written",
				result.text, err, r.testReceipt.ID, r.testerRetained.attempt, r.key)
		}
		r.sameInventory("the finished tester's repeat", stood)
		r.changedRepeatWritesNothing()
	} else {
		repeat := map[string]any{"op": "handoff_complete", "summary": "Testing is done; reporting it again.", "verdict": "pass",
			"report": r.report("test")}
		result, mark = r.repeatCompletion(claim.RoleTester, lateTesterRepeat, repeat)
		tester = r.workerToken(claim.RoleTester)
	}
	lines := r.answersAfterTurn(mark, tester)
	for _, line := range lines {
		r.note("daemon: %s", answeredLine(line))
	}
	r.note("read back: requests the daemon answered for the tester's claim in that turn: %d", len(lines))
	if r.twoTreeInputs != nil {
		r.oneRecord("test", r.testRecord)
	} else {
		r.sameReport("the tester's", r.testerRetained, r.testReceipt)
	}
	want := phase.Reviewing
	if r.twoTreeInputs == nil {
		want = stood
	}
	if after := r.issue(r.key); after.Phase != want {
		t.Fatalf("%s is in %s after the finished tester's repeat, want %s: a report its launch already wrote moves nothing", r.key, after.Phase, want)
	}
	r.testerRepeat = lateAnswer{result: result, lines: lines}
}

func (r *lateCompletionLive) changedRepeatWritesNothing() {
	t := r.t
	t.Helper()
	call := r.testerChangedCall
	r.note("the same turn went on to a fourth legion call, the same launch's report with a changed body: %q", call.awaitReached(t, 2*time.Minute))
	if handoffTaskReport(t, call) == nil {
		t.Fatalf("the task the engine gave the tester of %s carried no report identity for the changed repeat: %q", r.key, call.task)
	}
	stood := r.reportInventory()
	call.release()
	result := call.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
	var answered struct {
		ID    string `json:"id"`
		Issue string `json:"issue"`
		Run   string `json:"run"`
	}
	if result.isError || strings.Contains(result.text, lateNoCompletionPhase) {
		t.Fatalf("the changed repeat of the tester's report was answered %q; want the receipt that stands, from the route its identity names, not the phase a legacy claim is looked up by", result.text)
	}
	if err := json.Unmarshal([]byte(result.text), &answered); err != nil ||
		answered.ID != r.testReceipt.ID || answered.Issue != r.key || answered.Run != r.testerRetained.attempt {
		t.Fatalf("the changed repeat was answered %q (%v); want receipt %s of attempt %s of %s, the one that already stands",
			result.text, err, r.testReceipt.ID, r.testerRetained.attempt, r.key)
	}
	r.sameInventory("the tester's changed repeat", stood)
	r.sameReport("the tester's", r.testerRetained, r.testReceipt)
	r.note("read back: the changed repeat of the same launch's report wrote nothing: receipt %s still holds the facts step 4 read back", r.testReceipt.ID)
}

func (r *lateCompletionLive) eachAnswerIsTheBranchs() {
	t := r.t
	var wrong []string
	if r.twoTreeInputs == nil {
		if problem := refusedBeforeTheDaemon("the tester's completion, whose claim serves no imported launch", r.testerRefusal); problem != "" {
			wrong = append(wrong, problem)
		}
		if problem := refusedBeforeTheDaemon("the finished implementer's repeat", r.implementerRepeat); problem != "" {
			wrong = append(wrong, problem)
		}
	} else if problem := answeredAsRefused("the finished implementer's repeat", r.implementerRepeat, r.head, "HANDOFF_ALREADY_RECORDED"); problem != "" {
		wrong = append(wrong, problem)
	}
	switch {
	case r.twoTreeInputs != nil:
		if problem := answeredAsRefused("the finished tester's repeat", r.testerRepeat, r.head, "HANDOFF_ALREADY_RECORDED"); problem != "" {
			wrong = append(wrong, problem)
		}
	case r.testerRepeat.result.isError || !strings.Contains(r.testerRepeat.result.text, r.testReceipt.ID):
		wrong = append(wrong, fmt.Sprintf("the finished tester's repeat answered %q, want receipt %s again from the route its report identity names",
			r.testerRepeat.result.text, r.testReceipt.ID))
	}
	if len(wrong) > 0 {
		t.Fatal(strings.Join(wrong, "; "))
	}
	if r.twoTreeInputs != nil {
		r.note("the finished implementer's repeat: %v at its head %s, not the tester's commit %s its workspace stands on, in one request, record %s unchanged",
			r.implementerRepeat.lines[0].Attrs["code"], r.head, r.testerCommit, r.implementRecord.ID)
		r.note("the finished tester's repeat: refused, record %s unchanged", r.testRecord.ID)
		return
	}
	r.note("the tester's completion over the route the legacy claims use, while no imported launch served its claim: refused before the daemon, no report written")
	r.note("the finished implementer's repeat: refused, no request the daemon answered, no report written beside receipt %s", r.implementReceipt.ID)
	r.note("the finished tester's repeat: answered receipt %s again by the route its task named, with no second report written", r.testReceipt.ID)
}

func refusedBeforeTheDaemon(what string, answer lateAnswer) string {
	if !answer.result.isError {
		return fmt.Sprintf("%s was answered %q, want the refusal of a completion the engine's plan does not serve", what, answer.result.text)
	}
	if len(answer.lines) != 0 {
		return fmt.Sprintf("%s reached the daemon %d times, first %v, and its tool answered %q; want a refusal no request of the daemon answered",
			what, len(answer.lines), answer.lines[0].Attrs, answer.result.text)
	}
	return ""
}

func answeredAsRefused(what string, answer lateAnswer, head string, codes ...string) string {
	if len(answer.lines) != 1 {
		return fmt.Sprintf("%s made %d requests to the daemon, and its tool answered %q; want one request, refused %v at commit %s",
			what, len(answer.lines), answer.result.text, codes, head)
	}
	got := answer.lines[0].Attrs
	code, _ := got["code"].(string)
	if got["status"] != float64(http.StatusConflict) || !slices.Contains(codes, code) || got["commit"] != head ||
		!answer.result.isError || !strings.Contains(answer.result.text, code) {
		return fmt.Sprintf("%s was answered %v %v at commit %q, and its tool answered %q; want 409 %v at commit %s",
			what, got["status"], got["code"], got["commit"], answer.result.text, codes, head)
	}
	return ""
}

func (r *lateCompletionLive) report(word string) string {
	return string(headBody(r.key, word, r.head))
}

func (r *lateCompletionLive) changedReport() string {
	body := r.report("test")
	changed := strings.Replace(body, "worked against", "worked again, later, against", 1)
	if changed == body {
		r.t.Fatalf("the test report of %s carries no summary to change: %s", r.key, body)
	}
	return changed
}

func (r *lateCompletionLive) recorded(session, word string, line loggedRecord) handoffRecord {
	t := r.t
	t.Helper()
	written := r.dispatch.latest(r.key, word)
	if !writtenForStep(written.Author.Kind, written.Author.ID, written.StepSession, r.key, session) || written.Body != r.report(word) {
		t.Fatalf("the newest %s record of %s = %+v, want the %s report the completion carried, written by %s for session %s",
			word, r.key, written, word, dispatch.DaemonSession(r.key), session)
	}
	if line.Attrs["handoffId"] != written.ID || line.Attrs["handoffVersion"] != float64(written.Version) {
		t.Fatalf("the daemon's line names record %v version %v, want the %s record it wrote, %s version %d",
			line.Attrs["handoffId"], line.Attrs["handoffVersion"], word, written.ID, written.Version)
	}
	r.note("read back %s's %s record, written by the daemon for session %s: version %d (id %s), its body the report the completion carried",
		r.key, word, session, written.Version, written.ID)
	return written
}

func (r *lateCompletionLive) oneRecord(word string, want handoffRecord) {
	r.t.Helper()
	if got := r.dispatch.latest(r.key, word); got.ID != want.ID || got.Version != want.Version {
		r.t.Fatalf("the newest %s record of %s is %s version %d, want %s version %d: a refused completion writes no record",
			word, r.key, got.ID, got.Version, want.ID, want.Version)
	}
}

func recordHeadOf(body string) string {
	var named struct {
		Head string `json:"head"`
	}
	_ = json.Unmarshal([]byte(body), &named)
	return named.Head
}

func (r *lateCompletionLive) waitPhase(want phase.Phase) api.Issue {
	r.t.Helper()
	var got api.Issue
	r.await(fmt.Sprintf("%s in %s", r.key, want), time.Minute, func() bool {
		got = r.issue(r.key)
		return got.Phase == want
	})
	return got
}

func (r *lateCompletionLive) stepWorker(role claim.Role, bound time.Duration) claim.Token {
	r.t.Helper()
	var found claim.Token
	r.await(fmt.Sprintf("the engine to start the %s's step of %s", role, r.key), bound, func() bool {
		found = r.workerToken(role)
		return found != r.token(role)
	})
	return found
}

func (r *lateCompletionLive) drivenToken(token claim.Token) claim.Token {
	if _, agent, ok := token.Cut(); ok && strings.HasPrefix(string(agent), "task-") {
		return r.token(claim.RoleTester)
	}
	return token
}

func (r *lateCompletionLive) workerToken(role claim.Role) claim.Token {
	own := r.token(role)
	for _, c := range r.d.claims() {
		if c.Role == role && c.Issue == r.key && c.Token != own {
			return c.Token
		}
	}
	return own
}

func (r *lateCompletionLive) heldTurn(role claim.Role, p phase.Phase, call *paneCall) api.OperatorClaim {
	r.t.Helper()
	token := r.token(role)
	r.await("the daemon to start the "+string(role), 2*time.Minute, func() bool {
		token = r.workerToken(role)
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == token })
	})
	expectedContract := api.DaemonAPIVersion()
	if r.twoTree != nil {
		expectedContract = r.twoTree.helper.Contract
	}
	if retained, ok := r.retainedTurns[token]; ok {
		expectedContract = retained
	}
	if r.twoTree != nil {
		r.twoTree.observeRegistration(token, expectedContract)
	}
	task := call.awaitReached(r.t, paneReady)
	held := r.claim(token)
	if r.panes[r.drivenToken(token)].harness == runtime.BackendClaude {
		session, isTranscript := claudelaunch.Transcript(held.SessionFile)
		if !claudelaunch.IsSessionID(held.Session) || !isTranscript || session != held.Session {
			r.t.Fatalf("%s registered session %q with file %q; want a real Claude Code session and its own transcript", token, held.Session, held.SessionFile)
		}
		if held.PluginContract != expectedContract {
			r.t.Fatalf("%s registered plugin contract %d, want declared client %d", token, held.PluginContract, expectedContract)
		}
		r.note("%s registered the Claude Code session %s, transcript %s", token, held.Session, held.SessionFile)
	}
	r.assertPaneBackend(role, token)
	r.note("%s is %s in session %s, plugin contract %d, process %s", token, held.State, held.Session, held.PluginContract, held.Locator.Label())
	r.note("the %s's pane is in the turn its %s task began, held at the stand-in: %q", role, p, task)
	return held
}

func (r *lateCompletionLive) repeatCompletion(role claim.Role, marker string, input map[string]any) (toolResult, time.Time) {
	t := r.t
	t.Helper()
	token := r.workerToken(role)
	r.await(fmt.Sprintf("the %s to stand between turns holding no task its agent has not taken", role), time.Minute, func() bool {
		return freeForAnOperatorTask(r.claim(token))
	})
	call := r.panes[r.drivenToken(token)].arm(marker, input, false)
	task := lateRepeatTask(marker)
	mark := time.Now()
	r.note("legion claims deliver --claim %s --task %q:\n%s", token, task,
		indentOutput(r.legionClaims("deliver", "--claim", string(token), "--task", task)))
	r.note("the %s's pane is in the turn the operator's task began: %q", role, call.awaitReached(t, 2*time.Minute))
	result := call.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
	return result, mark
}

func (r *lateCompletionLive) commitAsTester() string {
	t := r.t
	t.Helper()
	if r.twoTreeInputs != nil {
		r.testerCall.awaitReached(t, paneReady)
	}
	writeProofFile(t, filepath.Join(r.workspace, "test-notes.txt"), "The tester's notes on "+r.head+".\n")
	r.workspaceJJ("commit", "-m", "test "+r.key+": notes on the head under test", "test-notes.txt")
	commit := r.workspaceJJ("log", "-r", "@-", "--no-graph", "-T", "commit_id")
	parent := r.workspaceJJ("log", "-r", "@--", "--no-graph", "-T", "commit_id")
	pushed := r.pushedHead()
	if commit == r.head || parent != r.head || pushed != r.head {
		t.Fatalf("the shared workspace stands on %s, whose parent is %s, with legion/%s@origin at %s; want the tester's commit on top of the implementer's head %s, which the branch at origin still is",
			commit, parent, r.key, pushed, r.head)
	}
	r.note("read back: the shared workspace stands on the tester's commit %s, on top of the implementer's head %s; legion/%s@origin is still %s, so it does not carry the tester's commit",
		commit, parent, r.key, pushed)
	return commit
}

func (r *lateCompletionLive) answersSince(mark time.Time, token claim.Token) []loggedRecord {
	if r.twoTree != nil {
		return r.twoTree.completionLogs(func(l loggedRecord) bool {
			return l.Message == lateCompletionAnswered && l.Attrs["claim"] == string(token) && l.at.After(mark)
		})
	}
	return r.logs(func(l loggedRecord) bool {
		return l.Message == lateCompletionAnswered && l.Attrs["claim"] == string(token) && l.at.After(mark)
	})
}

func (r *lateCompletionLive) completionsSince(mark time.Time) []loggedRecord {
	if r.twoTree != nil {
		return r.twoTree.completionLogs(func(l loggedRecord) bool {
			return l.Message == lateCompletionAnswered && l.at.After(mark)
		})
	}
	return r.logs(func(l loggedRecord) bool {
		return l.Message == lateCompletionAnswered && l.at.After(mark)
	})
}

func (r *lateCompletionLive) reportInventory() []string {
	r.t.Helper()
	return r.dispatchReports()
}

func (r *lateCompletionLive) sameInventory(what string, stood []string) {
	r.t.Helper()
	held := r.reportInventory()
	if !slices.Equal(held, stood) {
		r.t.Fatalf("Dispatch held the report rows %v of %s before %s and %v after; want every row of the issue unchanged, returned and historical rows included",
			stood, r.key, what, held)
	}
	r.note("read back: Dispatch's own rows for %s are the same %d after %s: %v", r.key, len(held), what, held)
}

func (r *lateCompletionLive) answersAfterTurn(mark time.Time, token claim.Token) []loggedRecord {
	r.await(fmt.Sprintf("the turn of %s to end after the tool answered", token), time.Minute, func() bool {
		held := r.claim(token)
		return twoTreeClaimHeldIn(held, supervise.StateIdle) || twoTreeClaimHeldIn(held, supervise.StateReady)
	})
	return r.answersSince(mark, token)
}

func (r *lateCompletionLive) oneAnsweredInTheTurn(what string, mark time.Time, token claim.Token) loggedRecord {
	r.t.Helper()
	r.await("the daemon's line for "+what, time.Minute, func() bool { return len(r.answersSince(mark, token)) > 0 })
	if testwait.Holds(lateQuietWatch, 100*time.Millisecond, func() bool { return len(r.answersSince(mark, token)) > 1 }) {
		described := make([]string, 0, len(r.answersSince(mark, token)))
		for _, line := range r.answersSince(mark, token) {
			described = append(described, answeredLine(line))
		}
		r.t.Fatalf("the daemon answered %d requests for %s in the %s the proof watched, want one:\n%s",
			len(described), what, lateQuietWatch, strings.Join(described, "\n"))
	}
	return r.answersSince(mark, token)[0]
}

func (r *lateCompletionLive) settledAnswer(what string, mark time.Time, token claim.Token) loggedRecord {
	r.t.Helper()
	r.await("the daemon's line for "+what, time.Minute, func() bool { return len(r.answersSince(mark, token)) > 0 })
	lines := r.answersAfterTurn(mark, token)
	if len(lines) != 1 {
		described := make([]string, 0, len(lines))
		for _, line := range lines {
			described = append(described, answeredLine(line))
		}
		r.t.Fatalf("the daemon answered %d requests for %s, want one:\n%s", len(lines), what, strings.Join(described, "\n"))
	}
	return lines[0]
}

func answeredLine(l loggedRecord) string {
	return fmt.Sprintf("%s issue=%v role=%v handoffId=%q handoffVersion=%v commit=%q status=%v code=%q took=%v started=%q",
		l.Message, l.Attrs["issue"], l.Attrs["role"], l.Attrs["handoffId"], l.Attrs["handoffVersion"], l.Attrs["commit"],
		l.Attrs["status"], l.Attrs["code"], l.Attrs["took"], l.Attrs["started"])
}

func heldRecord(issue api.Issue, role claim.Role) string {
	held := issue.Workers[role].HandoffRecord
	if held == nil {
		return "none"
	}
	return fmt.Sprintf("%s (version %d)", held.ID, held.Version)
}

func inputOf(call *paneCall) string {
	encoded, _ := json.Marshal(call.input)
	return string(encoded)
}

func (r *lateCompletionLive) serveGitHub() {
	branch := "legion/" + r.key
	r.github = &liveGitHub{
		t: r.t, key: r.key, number: r.number, base: "main", sha: r.head, mergeState: "clean",
		also: map[string]any{
			"/pulls": []any{map[string]any{
				"number": r.number, "state": "open",
				"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": liveRepo}},
				"head": map[string]any{"ref": branch, "sha": r.head, "repo": map[string]string{"full_name": liveRepo}},
			}},
			"/git/ref/heads/main": map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": "1a7e000000000000000000000000000000000000"}},
		},
	}
	r.github.url = githubtest.Server(r.t, githubtest.Spec{Handle: r.serveLateGitHub})
}

func (r *lateCompletionLive) writeOmpProfile() {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/late_completion_live_test.go.\nproviders:\n")
	for _, stand := range []*modelStandin{
		r.panes[r.token(claim.RoleImplementer)].modelStandin, r.panes[r.token(claim.RoleTester)].modelStandin,
		r.panes[r.token(claim.RoleReviewer)].modelStandin, r.panes[r.token(claim.RoleMerger)].modelStandin,
		r.panes[r.token(claim.RoleArchitect)].modelStandin, r.spare.modelStandin,
	} {
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			stand.name, stand.url, stand.name+standinModelID, stand.name)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(stand.name))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/late_completion_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			"startup:\n  setupWizard: false\n")
}

func (r *lateCompletionLive) writeOverlays(work string) {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	r.overlays = map[claim.Token][]string{}
	for role, provider := range map[claim.Role]string{
		claim.RoleImplementer: lateImplementerProvider, claim.RoleTester: lateTesterProvider, claim.RoleReviewer: lateReviewerProvider, claim.RoleMerger: lateMergerProvider, claim.RoleArchitect: lateArchitectProvider,
	} {
		if r.panes[r.token(role)].harness != runtime.BackendOmp {
			continue
		}
		path := filepath.Join(dir, string(role)+".yml")
		writeRoleOverlay(t, path, standinModel(provider))
		r.overlays[r.token(role)] = []string{operator, path}
	}
	spare := filepath.Join(dir, "spare.yml")
	writeRoleOverlay(t, spare, standinModel(lateSpareProvider))
	r.spareOverlays = []string{operator, spare}
}

type completionStandin struct {
	*modelStandin
	harness runtime.Backend

	mu          sync.Mutex
	armed, made []*paneCall
	calls       int
}

type paneCall struct {
	pane    *completionStandin
	marker  string
	input   map[string]any
	id      string
	tool    string
	search  string
	refused chan string
	held    chan struct{}
	again   bool
	release func()
	reach   func()
	reached chan struct{}
	task    string
	result  chan toolResult
	next    *paneCall
}

type toolResult struct {
	text    string
	isError bool
}

func newCompletionStandin(t *testing.T, name string, harness runtime.Backend) *completionStandin {
	t.Helper()
	s := &completionStandin{modelStandin: &modelStandin{name: name}, harness: harness}
	s.serve(t, s)
	return s
}

func (s *completionStandin) arm(marker string, input map[string]any, held bool) *paneCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.newCall(marker, input, held)
	s.armed = append(s.armed, call)
	return call
}

func (c *paneCall) then(input map[string]any, held bool) *paneCall {
	s := c.pane
	s.mu.Lock()
	defer s.mu.Unlock()
	c.next = s.newCall(c.marker, input, held)
	return c.next
}

func (s *completionStandin) newCall(marker string, input map[string]any, held bool) *paneCall {
	s.calls++
	reached := make(chan struct{})
	call := &paneCall{
		pane: s, marker: marker, input: input, id: fmt.Sprintf("toolu_%s_%d", s.name, s.calls),
		release: func() {}, reach: sync.OnceFunc(func() { close(reached) }), reached: reached, result: make(chan toolResult, 1), refused: make(chan string, 1),
	}
	if held {
		hold := make(chan struct{})
		var once sync.Once
		call.held, call.release = hold, func() { once.Do(func() { close(hold) }) }
	}
	return call
}

func (s *completionStandin) goOn(call *paneCall) *paneCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := call.next
	if next == nil || slices.Contains(s.made, next) {
		return nil
	}
	next.tool, next.task = call.tool, call.task
	s.made = append(s.made, next)
	next.reach()
	return next
}

func (c *paneCall) awaitReached(t *testing.T, within time.Duration) string {
	t.Helper()
	select {
	case <-c.reached:
		for line := range strings.SplitSeq(c.task, "\n") {
			if strings.Contains(line, c.marker) {
				return line
			}
		}
		return c.task
	case <-time.After(within):
		t.Fatalf("no turn whose task carries %q reached the stand-in %s within %s; %s", c.marker, c.pane.name, within, c.pane.lastRequest())
		return ""
	}
}

func (s *completionStandin) lastRequest() string {
	s.modelStandin.mu.Lock()
	defer s.modelStandin.mu.Unlock()
	if len(s.requests) == 0 {
		return "it was asked nothing"
	}
	var request messagesRequest
	if err := json.Unmarshal([]byte(s.requests[len(s.requests)-1]), &request); err != nil {
		return fmt.Sprintf("it answered %d requests, the last of them no Messages request (%v)", len(s.requests), err)
	}
	tools := offeredNames(request.Tools)
	turn := turnOf(request)
	types := make([]string, 0, len(turn))
	for _, block := range turn {
		types = append(types, block.Type)
	}
	return fmt.Sprintf("it answered %d requests, the last offering tools %v with %d messages, whose turn holds blocks %v and the text %q",
		len(s.requests), tools, len(request.Messages), types, blocksText(turn))
}

func (c *paneCall) awaitResult(t *testing.T, within time.Duration) toolResult {
	t.Helper()
	select {
	case result := <-c.result:
		return result
	case refused := <-c.refused:
		t.Fatalf("the pane's turn could not make its legion call %s: %s", c.id, refused)
		return toolResult{}
	case <-time.After(within):
		t.Fatalf("the pane sent no result of its legion call %s within %s", c.id, within)
		return toolResult{}
	}
}

func (s *completionStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, ok := s.take(w, req)
	if !ok {
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	if isSideQuestion(body) {
		streamAnthropicText(w, s.name, "PROCEEDING")
		return
	}
	var request messagesRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil || len(request.Messages) == 0 {
		streamAnthropicText(w, s.name, lateReply)
		return
	}
	turn := turnOf(request)
	if call, result, answered := s.resultIn(turn); answered {
		select {
		case call.result <- result:
		default:
		}
		if next := s.goOn(call); next != nil {
			s.makeCall(w, req, next)
			return
		}
		streamAnthropicText(w, s.name, lateReply)
		return
	}
	if call, search, searched := s.searchedIn(request, turn); searched {
		if call.tool == "" {
			select {
			case call.refused <- fmt.Sprintf("its ToolSearch call %s was answered (error %t) %s, and the next request still offers only tools %v",
				call.search, search.IsError, search.Content, offeredNames(request.Tools)):
			default:
			}
			streamAnthropicText(w, s.name, lateReply)
			return
		}
		s.makeCall(w, req, call)
		return
	}
	if call, deferred := s.callFor(request, turn); call != nil {
		call.reach()
		if deferred != "" {
			streamAnthropicToolUse(w, s.name, call.search, claudeToolSearch, map[string]any{"query": "select:" + deferred})
			return
		}
		s.makeCall(w, req, call)
		return
	}
	streamAnthropicText(w, s.name, lateReply)
}

func (s *completionStandin) makeCall(w http.ResponseWriter, req *http.Request, call *paneCall) {
	if call.held != nil {
		select {
		case <-call.held:
		case <-req.Context().Done():
			return
		}
	}
	if call.again {
		s.mu.Lock()
		s.armed = slices.DeleteFunc(s.armed, func(armed *paneCall) bool { return armed == call })
		s.mu.Unlock()
	}
	streamAnthropicToolUse(w, s.name, call.id, call.tool, call.input)
}

func (s *completionStandin) resultIn(turn []requestBlock) (*paneCall, toolResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, block := range turn {
		if block.Type != "tool_result" {
			continue
		}
		for _, call := range s.made {
			if call.id == block.ToolUseID {
				return call, toolResult{text: blocksText(contentBlocks(block.Content)), isError: block.IsError}, true
			}
		}
	}
	return nil, toolResult{}, false
}

func (s *completionStandin) searchedIn(request messagesRequest, turn []requestBlock) (*paneCall, requestBlock, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, block := range turn {
		if block.Type != "tool_result" {
			continue
		}
		for _, call := range s.made {
			if call.search != "" && call.search == block.ToolUseID {
				if at := s.legionAt(request); at >= 0 {
					call.tool = request.Tools[at].Name
				}
				return call, block, true
			}
		}
	}
	return nil, requestBlock{}, false
}

const (
	claudeToolSearch    = "ToolSearch"
	claudeDeferredTools = "The following deferred tools are now available via ToolSearch."
)

func (s *completionStandin) callFor(request messagesRequest, turn []requestBlock) (*paneCall, string) {
	if slices.ContainsFunc(turn, func(block requestBlock) bool { return block.Type == "tool_result" }) {
		return nil, ""
	}
	at := s.legionAt(request)
	if at < 0 && s.harness != runtime.BackendClaude {
		return nil, ""
	}
	text := blocksText(turn)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, call := range s.armed {
		if !strings.Contains(text, call.marker) {
			continue
		}
		deferred := ""
		if at < 0 {
			if deferred = deferredLegion(request); deferred == "" {
				return nil, ""
			}
		}
		if !call.again {
			s.armed = slices.Delete(s.armed, i, i+1)
		}
		if !slices.Contains(s.made, call) {
			s.made = append(s.made, call)
			call.task = text
		}
		if at >= 0 {
			call.tool = request.Tools[at].Name
		} else {
			call.search = call.id + "_search"
		}
		return call, deferred
	}
	return nil, ""
}

func (s *completionStandin) legionAt(request messagesRequest) int {
	names := ompTools[2]
	if s.harness == runtime.BackendClaude {
		names = claudeTools[2]
	}
	return slices.IndexFunc(request.Tools, func(tool offeredTool) bool {
		return slices.Contains(names, strings.TrimLeft(tool.Name, "_"))
	})
}

func deferredLegion(request messagesRequest) string {
	if !slices.ContainsFunc(request.Tools, func(tool offeredTool) bool { return tool.Name == claudeToolSearch }) {
		return ""
	}
	var blocks []requestBlock
	for _, message := range request.Messages {
		blocks = append(blocks, contentBlocks(message.Content)...)
	}
	_, listed, found := strings.Cut(blocksText(blocks), claudeDeferredTools)
	if !found {
		return ""
	}
	_, listed, _ = strings.Cut(listed, "\n")
	for line := range strings.SplitSeq(listed, "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			break
		}
		if slices.Contains(claudeTools[2], name) {
			return name
		}
	}
	return ""
}

type messagesRequest struct {
	Tools    []offeredTool `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

type offeredTool struct {
	Name string `json:"name"`
}

func offeredNames(tools []offeredTool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func turnOf(request messagesRequest) []requestBlock {
	start := 0
	for i, message := range request.Messages {
		if message.Role == "assistant" {
			start = i + 1
		}
	}
	var turn []requestBlock
	for _, message := range request.Messages[start:] {
		turn = append(turn, contentBlocks(message.Content)...)
	}
	return turn
}

type requestBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func contentBlocks(raw json.RawMessage) []requestBlock {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []requestBlock{{Type: "text", Text: text}}
	}
	var blocks []requestBlock
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}

func blocksText(blocks []requestBlock) string {
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}
