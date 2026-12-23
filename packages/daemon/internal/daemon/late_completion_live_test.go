//go:build e2e

// The live proof that a completion the `legion` tool sends after the issue moved on is answered
// for the phase the role left (dispatch://INFRA-3146): a finished implementer that completes
// again with its report while the issue is in testing, with the tester's commit as the commit the
// shared workspace stands on, is answered by the daemon and not by the tool's push checks, which a
// phase the role left runs none of: `409 HANDOFF_ALREADY_RECORDED`, the answer of every retry of
// a completion taken (contract 20261218082832), in one request, at the head its report names,
// with no second record written; a finished tester that completes again is answered the same in
// one request; and a reviewer whose own approval moved the issue to accepting before it
// completed has its completion taken, and the daemon writes its review record.
// scripts/e2e/late-completion.sh builds this driver with `-tags e2e`, starts the nats-server it
// runs against and takes the PostgreSQL its caller names (LEGION_TEST_PG_DSN); its `--claude`
// opt-in runs TestLateCompletionsThroughTheRealClaudeLegionToolLive the same way. The Bazel
// step-models chain runs the Claude Code test on the target's own NATS and PostgreSQL, with
// LEGION_E2E_NATS_URL unset.
//
// The unit tests already hold each half: pi-shared's handoff-record.test.ts the commit the tool
// sends for a phase its claim has left, and internal/api's handoff_test.go and
// internal/workflow's handoff_test.go what the route and the engine answer such a completion.
// None of them runs the tool a pane loads against the daemon a pane talks to, so none says that
// the call a real agent makes is answered so. This driver makes that call. Each pane is a real
// `omp --mode rpc` under the real `legion worker-shim`, started by localruntime_live_test.go's
// runtime with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi
// profile of the run's own, and the model stand-in that pane talks to (completionStandin)
// answers the turn a step arms with a `tool_use` block calling `legion` with
// `{op: "handoff_complete", ..., report}`, in the events the plugins' own pane harness scripts for
// one (packages/pi-shared/test/omp-harness.ts, messageStream). So the request the daemon answers
// is the one the shipped plugin builds: its grant and its post. The tool's answer comes back to
// the stand-in as the next request's tool_result, which is what the step records, and the
// stand-in answers that with a line of prose; the completion owes the claim nothing more, so the
// phase-stall reminder adds no turn.
//
// The Claude Code proof uses the shipped launcher, `legion claude-bridge` and the selected
// tree's claude-envoy MCP plugin. Only model endpoints are stood in for: the plugin must redeem
// the daemon's actual boot credentials.
// Claude Code may list its MCP tools as deferred, to be loaded through its ToolSearch tool; the
// stand-in then searches for `mcp__legion__legion` and calls it once a request offers it, as a
// model must.
//
// Dispatch is the real server this checkout builds, on a database of its own, as
// handoff_records_live_test.go runs it (startHandoffDispatch), and the daemon and every pane are
// pointed at it: the daemon through dispatch_url, each pane through DISPATCH_URL and
// DISPATCH_TOKEN_FILE, which the local runtime tells a pane as the tmux runtime does. Each
// completion carries its report, a body naming the pull request's head under `head`, and the
// daemon writes it to Dispatch as the handoff record under the session the claim registered;
// the proof reads that record back through Dispatch's `/handoffs/<word>/latest`.
//
// The daemon is the whole daemon (run, through startDaemonLogging). What the proof reads is the
// tool's answer, the daemon's own line for each completion it answers (api's handoffComplete,
// `api: handoff completion answered`, which names the record and the commit the call carried,
// the status and code it was answered with, its took and its started role), and GET /legion/v1/state.
// GitHub is the harness's REST stand-in for the one pull request (liveGitHub, in live_issue_proof_test.go),
// which this driver starts itself (serveGitHub): the pull request at its head, mergeable and clean, with no
// reviews, and listed open on the issue's branch, which the implementer's completion reads. The
// review that moves reviewing on is the reviewer's own: its turn calls the `legion` tool's
// submit_review, and the daemon posts it as the review App at the head its record holds, on the
// stand-in's reviews route (githubReviews), and records it as the reviewer's. The two Apps' tokens
// are workflowTokenRecorder's placeholders, and Envoy's listener is the package's noticeListener,
// with each pane registering at a listener of its own (newPaneListener).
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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	mergerCall      *paneCall
	unrelatedKey    string
	liveAgentProof
	dispatch                                                    *handoffDispatch
	tokens                                                      *workflowTokenRecorder
	key, title, head                                            string
	number                                                      int
	github                                                      *liveGitHub
	panes                                                       map[claim.Token]*completionStandin
	spare                                                       *paneStandin
	home, profile                                               string
	overlays                                                    map[claim.Token][]string
	spareOverlays                                               []string
	workspace, testerCommit                                     string
	run                                                         fixturegit.Runner
	implementerCall, testerCall, reviewerApproval, reviewerCall *paneCall
	implementRecord, testRecord, reviewRecord                   handoffRecord
	implementerRepeat, testerRepeat, late                       lateAnswer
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

//nolint:paralleltest // Only the Bazel parent can run in parallel; the subprocess and non-Bazel proof own their process environment.
func TestLateCompletionsThroughTheRealClaudeLegionToolLive(t *testing.T) {
	if os.Getenv("LEGION_E2E_STEP_MODELS_EVIDENCE") != "" && os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		t.Parallel()
	}
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") == "" {
		fixtureenv.Live(t)
	}
	runOwnedOmpProof(t, func(homeRoot string) {
		proveLateCompletionPairing(t, runtime.BackendClaude, homeRoot)
	})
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
	r.step("step1-the-implementer-pane-completes-implementing-through-the-real-tool-at-its-pushed-head", r.implementerCompletes)
	r.step("step2-the-finished-implementer-calls-handoff-complete-again-over-the-testers-commit-in-the-shared-workspace", r.finishedImplementerRepeats)
	r.step("step3-the-tester-pane-completes-testing-through-the-real-tool-naming-its-own-test-record", r.testerCompletes)
	r.step("step4-the-finished-tester-calls-handoff-complete-again-and-one-request-reaches-the-daemon", r.finishedTesterRepeats)
	r.step("step5-the-reviewer-pane-completes-after-its-own-approval-moved-the-issue-to-accepting", r.reviewerCompletesLate)
	r.step("step6-each-repeat-is-answered-already-recorded-in-one-request-and-the-late-completion-is-taken-naming-the-review-record", r.eachAnswerIsTheBranchs)
	r.step("step7-the-merger-completes-after-the-merge-in-verifying", r.mergerCompletesLate)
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
		proof = newLiveProofOn(t, workflowNATS(t))
	} else {
		proof = newLiveProof(t, "scripts/e2e/late-completion.sh")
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
	r.dispatch = startHandoffDispatch(t, root)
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
	if homeRoot == "" {
		r.home = filepath.Join(work, "omp-home")
		installProofPlugins(t, root, work, r.home, r.profile, omp)
	} else {
		r.home = filepath.Join(homeRoot, r.profile)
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
	r.rt.dispatchURL, r.rt.dispatchTokenFile = r.cfg.DispatchURL, r.cfg.DispatchTokenFile
	r.rt.overlays = func(token claim.Token) []string {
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
			return claudeEnvironments[token]
		}
	}
	if inputs == nil {
		r.initWorkspace(work)
	} else {
		r.initTwoTreeWorkspace(work)
		claude = r.twoTreeClaude(claude, work)
	}
	r.serveGitHub()

	r.implementerCall = r.panes[r.token(claim.RoleImplementer)].arm("Phase: implementing.",
		map[string]any{"op": "handoff_complete", "summary": "Implemented the change at the head the implement report names, pushed to the branch.",
			"report": r.report("implement")}, true)
	r.testerCall = r.panes[r.token(claim.RoleTester)].arm("Phase: testing.",
		map[string]any{"op": "handoff_complete", "summary": "Tested the head the test report names: it passes.", "verdict": "pass",
			"report": r.report("test")}, true)
	r.reviewerApproval = r.panes[r.token(claim.RoleReviewer)].arm("Phase: reviewing.",
		map[string]any{"op": "submit_review", "event": "approve", "body": "Approved: the head is the code this review read."}, true)
	r.reviewerCall = r.reviewerApproval.then(
		map[string]any{"op": "handoff_complete", "summary": "Reviewed the head the review report names and approved it.",
			"report": r.report("review")}, true)
	r.mergerCall = r.panes[r.token(claim.RoleMerger)].arm("Phase: merging.",
		map[string]any{"op": "handoff_complete", "summary": "Merged the reviewed head; reporting after the merge."}, true)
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
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Late completion live proof"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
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

func (r *lateCompletionLive) implementerCompletes() {
	t := r.t
	implementer := r.token(claim.RoleImplementer)
	held := r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	mark := time.Now()
	r.implementerCall.release()
	result := r.implementerCall.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.implementerCall), result.isError, result.text)
	line := r.settledAnswer("the implementer's completion", mark, implementer)
	r.note("daemon: %s", answeredLine(line))
	if result.isError || line.Attrs["status"] != float64(http.StatusOK) || line.Attrs["commit"] != r.head {
		t.Fatalf("the implementer's completion of implementing was answered %v %v at commit %v, and its tool answered %q; want 200 at its pushed head %s",
			line.Attrs["status"], line.Attrs["code"], line.Attrs["commit"], result.text, r.head)
	}
	r.implementRecord = r.recorded(held.Session, "implement", line)
	got := r.waitPhase(phase.Testing)
	r.note("read back: %s is in %s; the implementer's phases row holds record %s", r.key, got.Phase, heldRecord(got, claim.RoleImplementer))
}

func (r *lateCompletionLive) finishedImplementerRepeats() {
	t := r.t
	r.testerCommit = r.commitAsTester()
	result, mark := r.repeatCompletion(claim.RoleImplementer, lateImplementerRepeat,
		map[string]any{"op": "handoff_complete", "summary": "Implementing is done; reporting it again.", "report": r.report("implement")})
	implementer := r.token(claim.RoleImplementer)
	lines := r.answersAfterTurn(mark, implementer)
	for _, line := range lines {
		r.note("daemon: %s", answeredLine(line))
	}
	r.note("read back: requests the daemon answered for the implementer's claim in that turn: %d", len(lines))
	if after := r.issue(r.key); after.Phase != phase.Testing {
		t.Fatalf("%s is in %s after the finished implementer's repeat, want testing: a completion of a phase the issue left moves nothing", r.key, after.Phase)
	}
	r.oneRecord("implement", r.implementRecord)
	r.note("read back: %s is still in %s", r.key, phase.Testing)
	r.implementerRepeat = lateAnswer{result: result, lines: lines}
}

func (r *lateCompletionLive) testerCompletes() {
	t := r.t
	tester := r.token(claim.RoleTester)
	held := r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
	mark := time.Now()
	r.testerCall.release()
	result := r.testerCall.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.testerCall), result.isError, result.text)
	line := r.settledAnswer("the tester's completion", mark, tester)
	r.note("daemon: %s", answeredLine(line))
	if result.isError || line.Attrs["status"] != float64(http.StatusOK) {
		t.Fatalf("the tester's completion of testing was answered %v %v, and its tool answered %q; want 200",
			line.Attrs["status"], line.Attrs["code"], result.text)
	}
	r.testRecord = r.recorded(held.Session, "test", line)
	got := r.waitPhase(phase.Reviewing)
	r.note("read back: %s is in %s; the tester's phases row holds record %s", r.key, got.Phase, heldRecord(got, claim.RoleTester))
}

func (r *lateCompletionLive) finishedTesterRepeats() {
	result, mark := r.repeatCompletion(claim.RoleTester, lateTesterRepeat,
		map[string]any{"op": "handoff_complete", "summary": "Testing is done; reporting it again.", "verdict": "pass", "report": r.report("test")})
	line := r.settledAnswer("the finished tester's repeat", mark, r.token(claim.RoleTester))
	r.note("daemon: %s", answeredLine(line))
	r.note("read back: the daemon answered the tester's claim once in that turn")
	r.oneRecord("test", r.testRecord)
	r.testerRepeat = lateAnswer{result: result, lines: []loggedRecord{line}}
}

func (r *lateCompletionLive) reviewerCompletesLate() {
	t := r.t
	reviewer := r.token(claim.RoleReviewer)
	session := r.heldTurn(claim.RoleReviewer, phase.Reviewing, r.reviewerApproval).Session
	r.reviewerApproval.release()
	approved := r.reviewerApproval.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.reviewerApproval), approved.isError, approved.text)
	if approved.isError {
		t.Fatalf("the reviewer's submit_review was refused: %s", approved.text)
	}
	moved := r.waitPhase(phase.Accepting)
	r.note("read back: the reviewer's own approval moved %s to %s while its turn holds its completion; the reviewer's phases row holds record %s",
		r.key, moved.Phase, heldRecord(moved, claim.RoleReviewer))
	r.rollbackLatePaneAtSupport(claim.RoleReviewer)
	mark := time.Now()
	r.reviewerCall.release()
	result := r.reviewerCall.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.reviewerCall), result.isError, result.text)
	line := r.settledAnswer("the reviewer's late completion", mark, reviewer)
	r.note("daemon: %s", answeredLine(line))
	if after := r.issue(r.key); after.Phase != phase.Accepting {
		t.Fatalf("%s is in %s after the reviewer's late completion, want accepting: a completion of a phase the issue left moves nothing", r.key, after.Phase)
	}
	r.note("read back: %s is still in %s", r.key, phase.Accepting)
	r.reviewRecord = r.recorded(session, "review", line)
	r.late = lateAnswer{result: result, lines: []loggedRecord{line}}
}

func (r *lateCompletionLive) eachAnswerIsTheBranchs() {
	t := r.t
	var wrong []string
	if problem := answeredAsTaken("the finished implementer's repeat", r.implementerRepeat, r.head); problem != "" {
		wrong = append(wrong, problem)
	}
	if problem := answeredAsTaken("the finished tester's repeat", r.testerRepeat, r.head); problem != "" {
		wrong = append(wrong, problem)
	}
	late := r.late.lines[0].Attrs
	if late["status"] != float64(http.StatusOK) || late["handoffId"] != r.reviewRecord.ID ||
		late["handoffVersion"] != float64(r.reviewRecord.Version) || r.late.result.isError {
		wrong = append(wrong, fmt.Sprintf("the reviewer's late completion was answered %v %v naming record %q version %v, and its tool answered %q; want 200 naming its own review record %s version %d",
			late["status"], late["code"], late["handoffId"], late["handoffVersion"], r.late.result.text, r.reviewRecord.ID, r.reviewRecord.Version))
	}
	if r.panes[r.token(claim.RoleReviewer)].harness == runtime.BackendClaude && late["commit"] != r.head {
		wrong = append(wrong, fmt.Sprintf("the Claude reviewer's late completion named commit %q, want the review record's head %s", late["commit"], r.head))
	}
	held := r.issue(r.key).Workers[claim.RoleReviewer].HandoffRecord
	if held == nil || held.ID != r.reviewRecord.ID || held.Version != r.reviewRecord.Version {
		wrong = append(wrong, fmt.Sprintf("GET /legion/v1/state shows the reviewer's handoffRecord %+v, want %s version %d", held, r.reviewRecord.ID, r.reviewRecord.Version))
	}
	if len(wrong) > 0 {
		t.Fatal(strings.Join(wrong, "; "))
	}
	r.note("the finished implementer's repeat: 409 HANDOFF_ALREADY_RECORDED at its head %s, not the tester's commit %s its workspace stands on, in one request, no record written beside implement version %d",
		r.head, r.testerCommit, r.implementRecord.Version)
	r.note("the finished tester's repeat: 409 HANDOFF_ALREADY_RECORDED, in one request, no record written beside test version %d", r.testRecord.Version)
	r.note("the reviewer's late completion: 200, naming its own review record %s (version %d), in one request", r.reviewRecord.ID, r.reviewRecord.Version)
	r.note("read back: GET /legion/v1/state shows the reviewer's handoffRecord %s version %d", held.ID, held.Version)
}

func answeredAsTaken(what string, answer lateAnswer, head string) string {
	if len(answer.lines) != 1 {
		return fmt.Sprintf("%s made %d requests to the daemon, and its tool answered %q; want one request, answered 409 HANDOFF_ALREADY_RECORDED at commit %s",
			what, len(answer.lines), answer.result.text, head)
	}
	got := answer.lines[0].Attrs
	if got["status"] != float64(http.StatusConflict) || got["code"] != "HANDOFF_ALREADY_RECORDED" ||
		got["handoffId"] != "" || got["handoffVersion"] != float64(0) || got["commit"] != head ||
		!answer.result.isError || !strings.Contains(answer.result.text, "409 HANDOFF_ALREADY_RECORDED") {
		return fmt.Sprintf("%s was answered %v %v naming record %q version %v at commit %q, and its tool answered %q; want 409 HANDOFF_ALREADY_RECORDED naming no record at commit %s",
			what, got["status"], got["code"], got["handoffId"], got["handoffVersion"], got["commit"], answer.result.text, head)
	}
	return ""
}

func (r *lateCompletionLive) report(word string) string {
	return string(headBody(r.key, word, r.head))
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

func (r *lateCompletionLive) heldTurn(role claim.Role, p phase.Phase, call *paneCall) api.OperatorClaim {
	r.t.Helper()
	token := r.token(role)
	r.await("the daemon to start the "+string(role), 2*time.Minute, func() bool {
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
	if r.panes[token].harness == runtime.BackendClaude {
		session, isTranscript := claudelaunch.Transcript(held.SessionFile)
		if !claudelaunch.IsSessionID(held.Session) || !isTranscript || session != held.Session {
			r.t.Fatalf("%s registered session %q with file %q; want a real Claude Code session and its own transcript", token, held.Session, held.SessionFile)
		}
		if held.PluginContract != expectedContract {
			r.t.Fatalf("%s registered plugin contract %d, want declared client %d", token, held.PluginContract, expectedContract)
		}
		r.note("%s registered the Claude Code session %s, transcript %s", token, held.Session, held.SessionFile)
	}
	r.assertPaneBackend(role)
	r.note("%s is %s in session %s, plugin contract %d, process %s", token, held.State, held.Session, held.PluginContract, held.Locator.Label())
	r.note("the %s's pane is in the turn its %s task began, held at the stand-in: %q", role, p, task)
	return held
}

func (r *lateCompletionLive) repeatCompletion(role claim.Role, marker string, input map[string]any) (toolResult, time.Time) {
	t := r.t
	t.Helper()
	token := r.token(role)
	r.await(fmt.Sprintf("the %s's last turn to end", role), time.Minute, func() bool {
		held := r.claim(token)
		return twoTreeClaimHeldIn(held, supervise.StateIdle) || twoTreeClaimHeldIn(held, supervise.StateReady)
	})
	call := r.panes[token].arm(marker, input, false)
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
	r.testerCall.awaitReached(t, paneReady)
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

func (r *lateCompletionLive) answersAfterTurn(mark time.Time, token claim.Token) []loggedRecord {
	r.await(fmt.Sprintf("the turn of %s to end after the tool answered", token), time.Minute, func() bool {
		state := r.claim(token).State
		return state == string(supervise.StateIdle) || state == string(supervise.StateReady)
	})
	return r.answersSince(mark, token)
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
	release func()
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
	call := &paneCall{
		pane: s, marker: marker, input: input, id: fmt.Sprintf("toolu_%s_%d", s.name, s.calls),
		release: func() {}, reached: make(chan struct{}), result: make(chan toolResult, 1), refused: make(chan string, 1),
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
	close(next.reached)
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
		close(call.reached)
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
		s.armed = slices.Delete(s.armed, i, i+1)
		s.made = append(s.made, call)
		call.task = text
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
