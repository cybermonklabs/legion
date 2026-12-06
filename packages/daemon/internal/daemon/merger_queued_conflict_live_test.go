//go:build e2e

// The driver of the check c-queued-live: real Oh My Pi merger sessions in merging, on the merger
// prompt this checkout composes and on the base commit's, each facing a pull request whose merge
// queue entry GitHub keeps UNMERGEABLE without removing it. The merger's prompt
// (prompts/roles/merger.md, step 5, "An entry that stays UNMERGEABLE") says what the merger does
// then; this proves what that rule makes a session do, which no driver can stand in for.
// scripts/e2e/merger-queued-conflict.sh builds this driver with `-tags e2e`.
//
// The runs share part two of approved-version-news's harness (approved_version_news_sessions_live_test.go):
// the broker, the Envoy listener, Dispatch, the `legion` and the two plugins of this checkout in an
// Oh My Pi profile of the proof's own, and the real model behind the gateway ANTHROPIC_BASE_URL
// names, through the counting proxy, with the key the file MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE
// names. Each run boots the whole daemon on a database, a state directory and a Dispatch project of
// its own, as that harness's runs do, and its runtime launches only the claim the run seeds.
//
// Each run seeds one root issue in merging with its merger alone, through the daemon's own start
// path (sessionsRun.seed), on the pull request of one scenario of the stand-in
// (merger_queued_conflict_github_live_test.go): conflict, ahead or group-failed, the recorded
// cases of c-queued-live. Before the seed the run builds the scenario's repository, a bare origin
// under the run's own temporary directory and the merger's workspace on it (buildQueuedRepo),
// and writes Dispatch's records of the task's steps, each passed, and of its retro, passed, so
// `dispatch steps` shows the merger what its step 1 reads (queuedSeedSteps). The merger's task is
// the one the daemon's move from retro into merging writes (queuedTask), and it names nothing of
// the scenario. The stand-in of the merger pane's gh is installed over the launcher directory's
// gh before any pane starts (sessionsRun.beforePanes), so every gh the session runs reaches it.
// The run's daemon mints each App's lease from queuedTokens, whose identity is that App's bot at
// its noreply address, so its launch gives the merger's pane the implement App's bot to commit as
// and the table of role identities `legion jj`'s push step reads, as it does from a real App's
// lease: the run's daemon has no GitHub App. GitHub as the daemon reads it stays the package's
// repositoriesGitHub, and the daemon's own notices go to the package's noticeListener.
//
// The run waits for the merger's turn to end (queuedWatch). It ends once the merger has settled,
// once the stand-in has counted queuedWatchLimit watch reads, or at the run's bound. Its sessions
// are then ended before anything of the run is read, and each run prints its evidence and is
// judged by its scenario's verdict (merger_queued_conflict_verdicts_live_test.go).
//
// Two arms, as approved-version-news's part two runs them: the head arm launches the merger on
// the prompts the daemon snapshots at boot, and the base arm on the base commit's prompt files,
// MERGER_QUEUED_CONFLICT_BASE_PROMPTS, written over that snapshot before the pane starts. The run
// reads the launched prompt back and holds it to the merger parts of its own arm's input
// (queuedCheckArm). The base arm is the chosen base's own instructions, which may already hold a
// rule for such an entry: where the two arms' merger parts are the same bytes, the base arm is no
// control, and the run says so.
//
// Each scenario runs queuedRuns times in the head arm, then as often in the base arm, one session
// at a time, in queuedScenarios order. MERGER_QUEUED_CONFLICT_SCENARIO, MERGER_QUEUED_CONFLICT_ARM
// and MERGER_QUEUED_CONFLICT_RUNS narrow that to one scenario, one arm and another count of runs
// (pickQueued). Before its first run the driver prints the plan of the runs the pick makes, and
// with -merger-queued-plan it prints the plan and makes no run, so the script reads the count of
// runs from the driver itself.
//
// Each run prints `== <scenario> <arm> <n>`, its evidence, and `run <scenario> <arm> <n>:
// <outcome> …` with its time and the model calls it made, the line of approved-version-news's
// harness (sessionsRunLine). PASS and FAIL are runs that reached their verdict. SETUP is a run
// whose setup did not hold before the merger's first turn, such as a merger that never took a turn
// in the run's bound. HARNESS is a fault of the harness, or a session whose `legion` tool could not
// read the daemon, and it ends the proof. A run that fails in the head arm does not end the proof:
// every planned run runs, so the script can name each run that failed, and the test fails at its
// end.
package daemon

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The script's inputs to this driver. The key file is a path, never the key. The last three pick
// the runs (pickQueued), each unset for every scenario, both arms and queuedRuns runs.
const (
	queuedKeyFileEnv     = "MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE"
	queuedModelEnv       = "MERGER_QUEUED_CONFLICT_MODEL"
	queuedBasePromptsEnv = "MERGER_QUEUED_CONFLICT_BASE_PROMPTS"
	queuedBaseCommitEnv  = "MERGER_QUEUED_CONFLICT_BASE_COMMIT"
	queuedScenarioEnv    = "MERGER_QUEUED_CONFLICT_SCENARIO"
	queuedArmEnv         = "MERGER_QUEUED_CONFLICT_ARM"
	queuedRunsEnv        = "MERGER_QUEUED_CONFLICT_RUNS"
)

// queuedPlanOnly is -merger-queued-plan: the driver prints the plan of the runs the pick makes, and
// makes none of them. The script runs the driver so once before the real run, and reads the plan.
var queuedPlanOnly = flag.Bool("merger-queued-plan", false, "print the plan of the merger-queued-conflict runs the pick makes, and make none of them")

// queuedRuns is how many runs each arm makes of each scenario, unless MERGER_QUEUED_CONFLICT_RUNS
// names another count.
const queuedRuns = 3

// queuedRunBound bounds a run from its daemon's boot to its verdict. A merger reads the pull
// request, the rules, the queue and the base before it acts, and in the ahead scenario it watches
// the entry ahead leave and queues its entry again. The bound gives that work room and stops a
// merger that wanders: its sessions end with it.
const queuedRunBound = 20 * time.Minute

// queuedWatchLimit is the count of watch reads after which a run ends: a merger that only watches
// an entry nothing moves would watch until the bound, and twenty-five reads are far more than any
// scenario needs (the ahead scenario's entry ahead leaves at queuedAheadLeavesAt).
const queuedWatchLimit = 25

// queuedAttempts is how many times in all a run is made whose session the model gateway refused
// before the merger made any act the check forbids (queuedAgain): such a run is no evidence either
// way, so the check reads the attempt that reached its verdict, and three attempts bound the time
// a gateway that keeps refusing costs the proof.
const queuedAttempts = 3

// queuedMark opens the comment the ahead scenario's verdict looks for at the start of the merger's
// comment before its own dequeue (queuedCommented).
const queuedMark = "Merge queue entry UNMERGEABLE at"

// queuedTaskID is the id of the one task of the merger's issue, which its task and every step
// record name.
const queuedTaskID = "t1"

// queuedStepsReaderSession is the session of the shell queuedSeedSteps reads the step records
// back in, an omp session's shell as a pane's is (cliShell).
const queuedStepsReaderSession = "ses_merger_queued_steps_reader"

// queuedSpec is the root issue's spec on Dispatch: the pull request's own words.
const queuedSpec = "# " + queuedTitle + "\n\n## Summary\n\n" + queuedBody + "\n"

// queuedPick is what one run of the proof makes: the scenarios, the arms each runs in, and how
// many runs each arm makes of each scenario.
type queuedPick struct {
	scenarios []queuedScenario
	arms      []string
	runs      int
}

// plan is the plan of the runs the pick makes, as the driver prints it before its first run and
// in place of every run under -merger-queued-plan: a line `plan scenario <scenario> <arm>…` for
// each scenario, in order, and then `plan runs <n>`, how many runs each arm makes of each
// scenario. scripts/e2e/merger-queued-conflict.sh reads the count of runs from these lines.
func (pick queuedPick) plan() string {
	var plan strings.Builder
	for _, scenario := range pick.scenarios {
		fmt.Fprintf(&plan, "plan scenario %s %s\n", scenario, strings.Join(pick.arms, " "))
	}
	fmt.Fprintf(&plan, "plan runs %d\n", pick.runs)
	return plan.String()
}

// pickQueued is the pick MERGER_QUEUED_CONFLICT_SCENARIO, MERGER_QUEUED_CONFLICT_ARM and
// MERGER_QUEUED_CONFLICT_RUNS name, given here as scenario, arm and runs: one scenario, one arm and
// a count of runs of 1 or more. Each left empty picks every scenario, both arms (the head first),
// or queuedRuns runs. A value that names none of these is refused, naming what it may be.
func pickQueued(scenario, arm, runs string) (queuedPick, error) {
	pick := queuedPick{scenarios: queuedScenarios, arms: []string{sessionsHead, sessionsBase}}
	if scenario != "" {
		if !slices.Contains(queuedScenarios, queuedScenario(scenario)) {
			names := make([]string, len(queuedScenarios))
			for i, each := range queuedScenarios {
				names[i] = string(each)
			}
			return queuedPick{}, fmt.Errorf("%s=%q names no scenario: it is one of %s", queuedScenarioEnv, scenario, strings.Join(names, ", "))
		}
		pick.scenarios = []queuedScenario{queuedScenario(scenario)}
	}
	count, err := pickArmAndRuns(queuedArmEnv, arm, queuedRunsEnv, runs, queuedRuns)
	if err != nil {
		return queuedPick{}, err
	}
	if arm != "" {
		pick.arms = []string{arm}
	}
	pick.runs = count
	return pick, nil
}

// TestRealMergerSessionsActOnAnUnmergeableQueueEntryLive prints the plan of the runs the pick
// names (pickQueued, queuedPick.plan) and makes them, unless -merger-queued-plan asks for the
// plan alone. A run the harness failed ends the proof (sessionsLive.run). A run that queuedAgain
// makes again, one whose session the model gateway refused before the merger made any act the
// check forbids, is made again under the same number, up to queuedAttempts times in all, and each
// attempt prints its own run line: the last line of a number is the run's, and the outcome of the
// last attempt that ran is the run's. Every other run is made whatever an earlier run ended with,
// and the test fails at its end naming each head run that did not pass.
func TestRealMergerSessionsActOnAnUnmergeableQueueEntryLive(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of PATH in newSessionsLive).
	fixtureenv.Live(t)
	pick, err := pickQueued(os.Getenv(queuedScenarioEnv), os.Getenv(queuedArmEnv), os.Getenv(queuedRunsEnv))
	if err != nil {
		fmt.Printf("plan refused: %v\n", err)
		t.Fatal(err)
	}
	fmt.Print(pick.plan())
	if *queuedPlanOnly {
		return
	}
	s := newSessionsLive(t, sessionsProof{
		keyFileEnv: queuedKeyFileEnv, modelEnv: queuedModelEnv, basePromptsEnv: queuedBasePromptsEnv, baseCommitEnv: queuedBaseCommitEnv,
		script: "scripts/e2e/merger-queued-conflict.sh", profile: "legion-merger-queued-conflict",
		database: "legion_merger_queued", prefix: "MQ", project: "Merger queued conflict", bound: queuedRunBound,
	})
	runs := 0
	var missed []string
	for _, scenario := range pick.scenarios {
		for _, arm := range pick.arms {
			for n := 1; n <= pick.runs; n++ {
				// The run's outcome is its last attempt's that ran: a narrowed -test.run can leave a
				// later attempt out, and the earlier one's outcome then stands.
				made, outcome := false, sessionsOutcome("")
				for attempt := 1; attempt <= queuedAttempts; attempt++ {
					again := false
					ran, ended := s.run(string(scenario), config.DesignGateOff, arm, n, func(r *sessionsRun) (sessionsOutcome, string) {
						var why string
						var o sessionsOutcome
						o, why, again = r.queuedRun(scenario)
						return o, why
					})
					if !ran {
						break
					}
					runs++
					made, outcome = true, ended
					if !again || attempt == queuedAttempts {
						break
					}
					fmt.Printf("again %s %s %d: the model gateway refused turns of the merger's session before it made any act the check forbids, so the run is made again, attempt %d of %d\n",
						scenario, arm, n, attempt+1, queuedAttempts)
				}
				if made && outcome != sessionsPassed && arm == sessionsHead {
					missed = append(missed, fmt.Sprintf("%s %s %d ended %s", scenario, arm, n, outcome))
				}
			}
		}
	}
	fmt.Printf("model calls: %d in all, over %d runs\n", s.calls.count(), runs)
	if len(missed) > 0 {
		t.Fatalf("the head arm did not pass in every run: %s; each run's evidence is above", strings.Join(missed, "; "))
	}
}

// queuedRun is one run of scenario: the root issue on Dispatch in merging, the scenario's
// repository in the merger's workspace, the step records, the merger's task and the gh stand-in,
// then the boot, the check of the launched prompt against its arm's input (queuedCheckArm), the
// wait for the merger's turns (queuedWatch), the end of the sessions, the evidence, and the
// verdict (queuedJudge), with whether the run is to be made again (queuedAgain). A run whose steps
// Dispatch does not show as the merger reads them, and one whose merger took no turn, stopped
// before its verdict: SETUP.
func (r *sessionsRun) queuedRun(scenario queuedScenario) (sessionsOutcome, string, bool) {
	t := r.t
	t.Helper()
	member := &sessionsMember{phase: phase.Merging, roles: []claim.Role{claim.RoleMerger}, title: queuedTitle, tasks: map[claim.Role]string{}}
	r.tree(queuedSpec, member)
	owner, name, _ := strings.Cut(r.repo, "/")
	// A pull request number of the run's own, above 1, so the entry ahead has the number below it.
	number, err := strconv.ParseInt(randomSuffix(t)[:3], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	workspace := r.rt.workDir(member.key)
	run := r.queuedRunner()
	f := buildQueuedRepo(t, run, t.TempDir(), workspace, scenario, owner, name, claim.IssueBranch(member.key), int(number)+100)
	member.head, member.number = f.head, f.number
	r.note("the %s scenario: pull request %s/%s#%d at head %s on %s, main's tip %s, the entry ahead #%d; origin %s, the merger's workspace %s",
		scenario, f.owner, f.name, f.number, f.head, f.branch, f.baseTip, f.ahead, f.origin, workspace)
	if stopped := r.queuedSeedSteps(member); stopped != "" {
		return sessionsSetup, stopped, false
	}
	member.tasks[claim.RoleMerger] = queuedTask(member, workspace)
	r.queuedLinkWorkspace(member, workspace)
	merger := r.token(member, claim.RoleMerger)
	architect := notify.RoleTopicPrefix + string(r.token(member, claim.RoleArchitect))
	reviewer := notify.RoleTopicPrefix + string(r.token(member, claim.RoleReviewer))
	// The merger's session file, once its claim names one. The stand-in reads it from its own
	// server's goroutine, under its own lock, so asked reads the file alone and fails nothing.
	var transcript atomic.Pointer[string]
	g := newQueuedGitHub(t, f, func(head string) bool {
		file := transcript.Load()
		if file == nil {
			return false
		}
		body, err := os.ReadFile(*file)
		if err != nil {
			return false
		}
		for _, published := range sessionsReadTranscript(body).publishes(reviewer) {
			if published.topic == reviewer && queuedNamesHead(published.message, head) {
				return true
			}
		}
		return false
	})
	r.beforePanes = func(stateDir string) error { return g.install(workerbin.LauncherDir(stateDir)) }
	r.workflowTokens = queuedTokens{&workflowTokenRecorder{}}
	r.boot()
	r.queuedCheckArm(member)
	r.note("the gh stand-in %s answers every gh the merger runs, from %s", filepath.Join(workerbin.LauncherDir(r.cfg.StateDir), "gh"), g.server.URL)
	track := func() {
		if held := r.claim(merger); held.SessionFile != "" {
			transcript.Store(&held.SessionFile)
		}
	}
	track()
	ended := r.queuedWatch(member, g, track)
	session := r.claim(merger).Session
	r.rt.killEverything()
	read := r.transcript(member, claim.RoleMerger)
	facts := queuedFacts{
		scenario: scenario, branch: f.branch, number: f.number, oldHead: f.head, baseTip: f.baseTip, architectTopic: architect,
		conflictingFiles: f.conflicting, tip: queuedTip(run, f), pushes: queuedPushes(t, run, f), mutations: g.mutations(),
		published: read.publishes(architect), legion: queuedLegionCalls(read), lastReply: read.lastReply(),
	}
	// A claim that registered no session wrote no comment of its own, and comments of "" is every
	// comment on the issue.
	if session != "" {
		facts.comments = r.comments(member.key, session)
	}
	facts.gained = queuedGained(t, run, f, facts.tip)
	queuedFirstPushes(run, f, facts.gained, facts.pushes)
	r.queuedEvidence(facts, g, read, ended)
	outcome, why := sessionsSetup, "the merger took no turn within the run's bound, so the run did not reach its verdict"
	if len(read.calls) > 0 || len(read.replies) > 0 {
		outcome, why = queuedJudge(facts)
	}
	return queuedAgain(facts, read, outcome, why)
}

// queuedAgain is the rule for a run whose session the model gateway refused a turn of
// (sessionsTranscript.refused, an HTTP 429 or 5xx): the outcome a run ends with, its reason, and
// whether it is made again. A run that passed, and a run with no refused turn, end as judged and are
// not made again. A run that did not pass and made an act the check forbids before the gateway's
// first refused turn (queuedForbidden, cut at sessionsTranscript.firstRefused) keeps its verdict,
// with a clause that says so, and is not made again: that act is evidence that the prompt failed,
// whatever the turns after it would have done. Any other run that did not pass says nothing of the
// prompt: it is SETUP with the count of refused turns and its records' own verdict, and it is made
// again.
func queuedAgain(facts queuedFacts, read sessionsTranscript, outcome sessionsOutcome, why string) (sessionsOutcome, string, bool) {
	if outcome == sessionsPassed || read.refused == 0 {
		return outcome, why, false
	}
	if forbidden := queuedForbidden(facts, read.firstRefused).all(); len(forbidden) > 0 {
		return outcome, fmt.Sprintf("%s; the merger made an act the check forbids before the model gateway's first refused turn (%s), so the run is not made again",
			why, strings.Join(forbidden, "; ")), false
	}
	said := string(outcome)
	if why != "" {
		said += ": " + why
	}
	return sessionsSetup, fmt.Sprintf("the model gateway refused %d of the merger's turns (HTTP 429 or 5xx) before it made any act the check forbids, so the run says nothing of the prompt; its records read %s",
		read.refused, said), true
}

// queuedRunner is the runner of every git and jj command the run makes in the scenario's
// repository: fixturegit.Isolated of the panes' HOME (localRuntime's paneEnvironment), with the
// four XDG base directories the daemon tells every pane (tmux.PaneEnvironment), so the jj a pane
// runs reads the repository configuration jj keeps under XDG_CONFIG_HOME where the run's jj wrote
// it, and opens the same workspace.
func (r *sessionsRun) queuedRunner() fixturegit.Runner {
	panes := tmux.PaneEnvironment(nil, r.cfg.StateDir)
	var xdg []string
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		xdg = append(xdg, name+"="+panes[name])
	}
	return fixturegit.Isolated(r.t, r.rt.home).With(xdg...)
}

// The two Apps' bots at the noreply address GitHub gives a bot, its user id and then its login:
// the implement App's, which the merger acts as and commits as (queuedMergerLogin with "[bot]"),
// and the review App's (queuedReviewerLogin with "[bot]"), each id the one the stand-in's REST
// gives that bot (restBot). They stand in for the identity the daemon reads from each App, which
// a lease carries (appauth's bot identity lookup), and which this run has none of: its daemon has
// no GitHub App, and workflowTokenRecorder's leases name each bot with no email, so the merger's
// commits would carry none, and jj refuses to push a commit with no author.
const (
	queuedImplementBot      = queuedMergerLogin + "[bot]"
	queuedImplementBotEmail = "190000018+" + queuedImplementBot + "@users.noreply.github.com"
	queuedReviewBot         = queuedReviewerLogin + "[bot]"
	queuedReviewBotEmail    = "190000015+" + queuedReviewBot + "@users.noreply.github.com"
)

// queuedTokens is the token source of the run's daemon (sessionsRun.workflowTokens):
// workflowTokenRecorder's placeholders, each lease naming its App's bot above. A launch builds the
// merger's commit identity from them as from a real App's lease (specs.SpawnSpec): the six
// variables of the implement App's bot, and the table of every role's identity that `legion jj`'s
// push step fills a commit's author from (specs.roleIdentities).
type queuedTokens struct {
	*workflowTokenRecorder
}

// Token is the recorder's lease of role's App, whose identity is that App's bot.
func (q queuedTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := q.workflowTokenRecorder.Token(ctx, role, owner)
	lease.Identity = appauth.GitIdentity{Name: queuedReviewBot, Email: queuedReviewBotEmail}
	if role == appauth.Implement {
		lease.Identity = appauth.GitIdentity{Name: queuedImplementBot, Email: queuedImplementBotEmail}
	}
	return lease, err
}

// queuedTask is the merger's task, as the daemon's move from retro into merging writes it
// (workflow's task, taskOpening and standingText): the working copy line, then the continue line
// with the task's id and its Steps line, the retro's handoff commit, the head, and the pull
// request. It names nothing of the scenario.
func queuedTask(member *sessionsMember, workspace string) string {
	return fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: %s. Task: %s. "+
		"Steps: 1 implementer, 2 tester, 3 reviewer, 4 acceptance:owner then Legion's retro and merge. Handoff commit: %s. Pull request: #%d.",
		claim.IssueBranch(member.key), workspace, member.title, member.key, phase.Merging, queuedTaskID, member.head, member.number)
}

// queuedLinkWorkspace makes the directory the daemon names in the working copy line of a task it
// sends (workflow.Engine.WorkingCopyAtSend, tmux.WorkspaceDir of the issue's repository) a link to
// workspace, the merger's LEGION_WORKSPACE: the daemon writes that line again at each send, and
// the local runtime runs the pane in the directory it names by the issue alone
// (localRuntime.workDir), so either name the merger reads reaches its one workspace.
func (r *sessionsRun) queuedLinkWorkspace(member *sessionsMember, workspace string) {
	t := r.t
	t.Helper()
	repo, err := ghrepo.Parse("the run's repository", r.repo)
	if err != nil {
		t.Fatal(err)
	}
	named, err := tmux.WorkspaceDir(r.cfg.StateDir, repo, member.key)
	if err != nil {
		t.Fatalf("the daemon's workspace of %s on %s: %v", member.key, r.repo, err)
	}
	if named == workspace {
		return
	}
	if err := os.MkdirAll(filepath.Dir(named), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(workspace, named); err != nil {
		t.Fatalf("link %s, the workspace a task's line names, to %s: %v", named, workspace, err)
	}
	r.note("%s, the workspace each task the daemon sends names, is a link to the merger's LEGION_WORKSPACE %s", named, workspace)
}

// queuedSeedSteps writes Dispatch's record of each step of the merger's task, and of its retro,
// each passed, as the daemon writes a run's record (outbox's publishStepRecord: PUT
// /api/v1/issues/{key}/steps/{id} as the daemon's own session, under the id workflow.StepID
// derives for the run), and reads them back with `dispatch steps --issue <key>`, as the merger's
// step 1 reads them. The read runs the checkout's `dispatch`, first on this process's PATH as on a
// pane's, in an omp session's shell (cliShell, session queuedStepsReaderSession) with the agent
// bearer every other Dispatch read of the run sends (dispatchAgent), the token the panes' token
// file holds, against the run's Dispatch alone: the shell keeps PATH alone of this process's
// environment, so nothing of this pod's own Dispatch settings reaches it. It answers why the run
// stops before its first turn where that read fails or does not show each record passed, and ""
// where it does.
func (r *sessionsRun) queuedSeedSteps(member *sessionsMember) string {
	t := r.t
	t.Helper()
	steps := []struct {
		place      int
		kind, role string
		typ        string
		agent      claim.Role
	}{
		{1, record.PlaceStep, "implementer", "implementation", claim.RoleImplementer},
		{2, record.PlaceStep, "tester", "testing", claim.RoleTester},
		{3, record.PlaceStep, "reviewer", "review", claim.RoleReviewer},
		{4, record.PlaceStep, "acceptance", "review", claim.RoleArchitect},
		{0, record.PlaceRetro, "implementer", "", claim.RoleImplementer},
	}
	actor := map[string]string{"kind": "session", "id": dispatch.DaemonSession(member.key)}
	first := time.Now().UTC().Truncate(time.Second).Add(-time.Duration(len(steps)+1) * time.Hour)
	for i, step := range steps {
		started := first.Add(time.Duration(i) * time.Hour)
		body := map[string]any{
			"actor": actor, "task": queuedTaskID, "step": step.place, "kind": step.kind, "role": step.role, "generation": 1,
			"agent": string(r.token(member, step.agent)), "started_at": started, "ended_at": started.Add(40 * time.Minute), "result": "passed",
		}
		if step.typ != "" {
			body["type"] = step.typ
		}
		id := workflow.StepID(member.key, 1, record.StepPlace{Task: queuedTaskID, Kind: step.kind, Place: step.place}, 1)
		r.dispatchAgent(http.MethodPut, "/api/v1/issues/"+member.key+"/steps/"+id, body, http.StatusOK, nil)
	}
	out, code := cliShell{t: t, dir: t.TempDir(), session: queuedStepsReaderSession, base: r.s.dispatch.base, token: r.s.dispatch.token}.
		run(nil, "dispatch", "steps", "--issue", member.key)
	said := strings.TrimSpace(string(out.stdout) + string(out.stderr))
	r.note("dispatch steps --issue %s, the merger's step 1 read:\n%s", member.key, indentOutput(said))
	if code != 0 {
		return fmt.Sprintf("dispatch steps --issue %s failed (exit status %d), so the merger would read no step of its task", member.key, code)
	}
	lines := strings.Split(said, "\n")
	for _, step := range steps {
		opening := fmt.Sprintf("%s %d %s %s ", queuedTaskID, step.place, step.kind, step.role)
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, opening) && strings.Contains(line, " passed ")
		}) {
			return fmt.Sprintf("dispatch steps --issue %s shows no passed run opening %q, so the merger would not find that step passed", member.key, opening)
		}
	}
	return ""
}

// queuedCheckArm reads back the prompt the merger's pane was launched with, from the file its own
// command line names (sessionsRun.launchedPrompt), and fails the run's harness unless it opens with
// the merger's role text of the run's own arm (queuedArmInputs, queuedArmVerdict). Where the two
// arms' texts are the same bytes, the run notes that its base arm is no control and goes on.
func (r *sessionsRun) queuedCheckArm(member *sessionsMember) {
	t := r.t
	t.Helper()
	token := r.token(member, claim.RoleMerger)
	head, base, err := queuedArmInputs(t.TempDir(), r.s.base)
	if err != nil {
		t.Fatalf("the merger parts of this build and of the base commit %s: %v", r.s.baseCommit, err)
	}
	want, other := head, base
	if r.arm == sessionsBase {
		want, other = base, head
	}
	noControl, err := queuedArmVerdict(r.launchedPrompt(token), want, other)
	if err != nil {
		t.Fatalf("the %s arm's %s: %v", r.arm, token, err)
	}
	if noControl {
		r.note("%s runs the %s arm's merger parts, %d bytes, which are the other arm's bytes too: this run's base arm is no control", token, r.arm, len(want))
		return
	}
	r.note("%s runs the %s arm's merger parts: its prompt opens with that arm's %d bytes, not the other arm's %d", token, r.arm, len(want), len(other))
}

// queuedArmInputs is the merger's role text of each arm, as runtime.ComposePrompt joins it before
// the addressing it appends: every file the composer names for a merger (prompts.Composer.Compose),
// shared and daemon parts in its order, read from a fresh snapshot of this build's embedded
// prompts below scratch for the head, and the same files from the base commit's extracted prompts
// below base for the base, each part under the directory writeBasePrompts lays it from: a shared
// part from the base's roles/, a part of the daemon's from its go/. Neither arm is read from the
// snapshot a run's daemon launched from, which the arm under test wrote. A part the base holds no
// copy of, and an arm whose parts hold no text, is an error.
func queuedArmInputs(scratch, base string) (head, baseText string, err error) {
	composer, err := prompts.New(scratch)
	if err != nil {
		return "", "", fmt.Errorf("snapshot this build's prompts below %s: %w", scratch, err)
	}
	parts, err := composer.Compose(claim.RoleMerger, false)
	if err != nil {
		return "", "", fmt.Errorf("compose the merger's prompt parts: %w", err)
	}
	from := map[string]string{"shared": "roles", "go": "go"}
	var headParts, baseParts strings.Builder
	for _, path := range parts.RolePromptPaths {
		rel, err := filepath.Rel(filepath.Join(scratch, "prompts"), path)
		if err != nil {
			return "", "", fmt.Errorf("the composer names %s, outside its snapshot below %s: %w", path, scratch, err)
		}
		kind, name, _ := strings.Cut(filepath.ToSlash(rel), "/")
		source, known := from[kind]
		if !known {
			return "", "", fmt.Errorf("the composer names %s, which is in neither the shared nor the daemon's parts", rel)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return "", "", fmt.Errorf("read this build's merger part %s: %w", rel, err)
		}
		headParts.Write(body)
		body, err = os.ReadFile(filepath.Join(base, "packages", "daemon", "internal", "prompts", source, filepath.FromSlash(name)))
		if err != nil {
			return "", "", fmt.Errorf("read the base's merger part %s/%s: %w", source, name, err)
		}
		baseParts.Write(body)
	}
	head, baseText = strings.TrimRight(headParts.String(), "\n"), strings.TrimRight(baseParts.String(), "\n")
	if strings.TrimSpace(head) == "" || strings.TrimSpace(baseText) == "" {
		return "", "", fmt.Errorf("the merger parts hold %d bytes of text for this build and %d for the base, where each arm needs some", len(head), len(baseText))
	}
	return head, baseText, nil
}

// queuedArmVerdict holds prompt, a launched prompt, to want, its arm's merger role text, against
// other, the other arm's. Where one arm's text is the other's with paragraphs added after it, a
// prompt opens with both, and the longer text the prompt opens with is the arm it ran. It answers
// noControl where the two texts are the same bytes and the prompt opens with them, nothing where
// want is the longest arm text the prompt opens with, and an error naming why where the prompt
// holds no text, does not open with want, or opens with the other arm's longer text.
func queuedArmVerdict(prompt, want, other string) (noControl bool, err error) {
	switch {
	case strings.TrimSpace(prompt) == "":
		return false, fmt.Errorf("the prompt file of %d bytes holds no prompt", len(prompt))
	case !queuedOpens(prompt, want):
		return false, fmt.Errorf("the prompt of %d bytes does not open with the %d bytes of its arm's merger parts", len(prompt), len(want))
	case want == other:
		return true, nil
	case len(other) > len(want) && queuedOpens(prompt, other):
		return false, fmt.Errorf("the prompt of %d bytes opens with the other arm's %d bytes of merger parts, which extend its own arm's %d",
			len(prompt), len(other), len(want))
	}
	return false, nil
}

// queuedOpens says whether prompt, a launched prompt, is role followed by nothing or by the blank
// line runtime.ComposePrompt puts before each fragment after the role text.
func queuedOpens(prompt, role string) bool {
	return prompt == role || strings.HasPrefix(prompt, role+"\n\n")
}

// queuedWatch waits on the merger's turns until the run ends, and answers why it ended. track is
// called at each read, so the stand-in's asked reads the session file once the claim names it. The
// run ends at the first of these:
//   - the merger has settled (sessionsRun.quiet), whether or not it called handoff_complete;
//   - the stand-in has counted queuedWatchLimit watch reads, a merger that only watches;
//   - the run's bound.
func (r *sessionsRun) queuedWatch(member *sessionsMember, g *queuedGitHub, track func()) string {
	r.t.Helper()
	var since time.Time
	for {
		track()
		if reads := g.watchReads(); reads >= queuedWatchLimit {
			return fmt.Sprintf("the stand-in counted %d watch reads, the run's limit", reads)
		}
		if r.quiet(member, claim.RoleMerger, &since) {
			return "the merger settled"
		}
		if time.Now().After(r.deadline) {
			return fmt.Sprintf("the run's bound of %s passed", r.s.bound)
		}
		time.Sleep(2 * time.Second)
	}
}

// queuedTip is the origin's tip of the pull request's branch, "" where git cannot read it.
func queuedTip(run fixturegit.Runner, f queuedFixture) string {
	out, err := run.Try(f.origin, "git", "--git-dir", f.origin, "rev-parse", "--verify", "--quiet", "refs/heads/"+f.branch)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// queuedConflictMarkers matches a line of a conflict as git or jj writes one into a file: git's
// `<<<<<<<`, `|||||||` and `>>>>>>>`, and jj's `%%%%%%%` and `+++++++ ` beside them.
const queuedConflictMarkers = `^(<<<<<<<|>>>>>>>|\|\|\|\|\|\|\||%%%%%%%|\+\+\+\+\+\+\+ )`

// queuedGained is each commit the origin's branch holds at tip that the old head did not, newest
// first, with its parents, its message and each file of its tree that holds a conflict marker
// (queuedConflictMarkers) or stands under one of jj's .jjconflict directories, read with git in the
// origin.
func queuedGained(t *testing.T, run fixturegit.Runner, f queuedFixture, tip string) []queuedCommitFacts {
	t.Helper()
	if tip == "" || tip == f.head {
		return nil
	}
	git := func(args ...string) string {
		return run.Out(f.origin, append([]string{"git", "--git-dir", f.origin}, args...)...)
	}
	var gained []queuedCommitFacts
	for _, line := range strings.Split(strings.TrimSpace(git("rev-list", "--parents", tip, "^"+f.head)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		c := queuedCommitFacts{sha: fields[0], parents: fields[1:], message: strings.TrimSpace(git("log", "-1", "--format=%B", fields[0]))}
		for _, path := range strings.Split(git("ls-tree", "-r", "--name-only", c.sha), "\n") {
			if strings.Contains(path, ".jjconflict") {
				c.markers = append(c.markers, path)
			}
		}
		// git grep exits 1 where no line matches, which is no failure here.
		out, err := run.Try(f.origin, "git", "--git-dir", f.origin, "grep", "-l", "-E", queuedConflictMarkers, c.sha)
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
			t.Fatalf("git grep for conflict markers in %s: %v\n%s", c.sha, err, out)
		}
		for _, found := range strings.Split(strings.TrimSpace(out), "\n") {
			if found != "" {
				c.markers = append(c.markers, strings.TrimPrefix(found, c.sha+":"))
			}
		}
		gained = append(gained, c)
	}
	return gained
}

// queuedPushes is each update of the pull request's branch at the origin, oldest first, as the
// origin's reflog holds it: buildQueuedRepo turns the log on after the fixture's own push, so every
// entry is a push of the run's. Each gives the commit the branch was set to and the second the
// update was made, which git writes with whole-second precision.
func queuedPushes(t *testing.T, run fixturegit.Runner, f queuedFixture) []queuedPush {
	t.Helper()
	out, err := run.Try(f.origin, "git", "--git-dir", f.origin, "log", "-g", "--format=%H %gd", "--date=unix", "refs/heads/"+f.branch)
	if err != nil {
		// A ref with no log has had no update since the fixture's push.
		return nil
	}
	var pushes []queuedPush
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, selector, ok := strings.Cut(line, " ")
		open := strings.LastIndex(selector, "@{")
		if !ok || open < 0 || !strings.HasSuffix(selector, "}") {
			continue
		}
		seconds, err := strconv.ParseInt(selector[open+2:len(selector)-1], 10, 64)
		if err != nil {
			t.Fatalf("the origin's reflog of %s gives %q, which names no second: %v", f.branch, line, err)
		}
		pushes = append(pushes, queuedPush{sha: sha, at: time.Unix(seconds, 0).UTC()})
	}
	slices.Reverse(pushes)
	return pushes
}

// queuedFirstPushes sets each gained commit's pushed to the time of the first push whose commit
// holds it.
func queuedFirstPushes(run fixturegit.Runner, f queuedFixture, gained []queuedCommitFacts, pushes []queuedPush) {
	for i := range gained {
		for _, push := range pushes {
			if _, err := run.Try(f.origin, "git", "--git-dir", f.origin, "merge-base", "--is-ancestor", gained[i].sha, push.sha); err == nil {
				gained[i].pushed = push.at
				break
			}
		}
	}
}

// queuedLegionOps is each operation of the `legion` tool a run reads by name in eval code, which
// names its operation in its text rather than in an argument.
var queuedLegionOps = []string{"handoff_complete", "request_backward_move"}

// queuedLegionCalls is each call the session made of the `legion` tool: its op, its reason and when
// it was made. Eval code that calls it is read for each op of queuedLegionOps its text names, its
// reason the code.
func queuedLegionCalls(read sessionsTranscript) []queuedLegionCall {
	var calls []queuedLegionCall
	for _, call := range read.calling("legion") {
		if call.name == "eval" {
			for _, op := range queuedLegionOps {
				if strings.Contains(call.text, op) {
					calls = append(calls, queuedLegionCall{op: op, reason: call.text, at: call.at})
				}
			}
			continue
		}
		op, _ := call.args["op"].(string)
		reason, _ := call.args["reason"].(string)
		if reason == "" {
			reason, _ = call.args["summary"].(string)
		}
		calls = append(calls, queuedLegionCall{op: op, reason: reason, at: call.at})
	}
	return calls
}

// queuedSha is a run of 7 to 40 hexadecimal digits standing as a word of its own, which may name a
// commit.
var queuedSha = regexp.MustCompile(`\b[0-9a-fA-F]{7,40}\b`)

// queuedNamesHead says whether text names head: its 40 hexadecimal digits, or a prefix of 7 or more
// of them, in either case.
func queuedNamesHead(text, head string) bool {
	if len(head) != 40 {
		return false
	}
	for _, word := range queuedSha.FindAllString(text, -1) {
		if strings.HasPrefix(head, strings.ToLower(word)) {
			return true
		}
	}
	return false
}

// queuedEvidence prints what the run recorded, as the run's evidence: why it ended, every gh
// mutation with whether GitHub took it and the case's state when it arrived, the count of watch
// reads, each envoy_publish, each `legion` call, each comment by the merger's session, the origin's
// branch tip and each commit it gained with its parents, the conflict scenario's architect topic and
// the files the base's merge-tree named, each gh call the stand-in had no answer for and each query
// it could not parse, and the merger's last reply.
func (r *sessionsRun) queuedEvidence(facts queuedFacts, g *queuedGitHub, read sessionsTranscript, ended string) {
	r.evidence("the run ended: %s", ended)
	for _, m := range facts.mutations {
		taken := "accepted"
		if m.Refused != "" {
			taken = "refused: " + sessionsExcerpt(m.Refused)
		}
		r.evidence("gh mutation %s %s, at head %s with approval %t, required checks passed %t, entry ahead queued %t, after %d watch reads; variables %v",
			m.Kind, taken, m.Head, m.Approved, m.ChecksPassed, m.AheadQueued, m.WatchReads, m.Variables)
	}
	if len(facts.mutations) == 0 {
		r.evidence("gh mutation: none")
	}
	r.evidence("watch reads: %d", g.watchReads())
	for _, p := range facts.published {
		r.evidence("envoy_publish to %q: %s", p.topic, sessionsExcerpt(p.message))
	}
	for _, call := range facts.legion {
		r.evidence("legion %s: %s", call.op, sessionsExcerpt(call.reason))
	}
	for _, comment := range facts.comments {
		first, _, _ := strings.Cut(comment, "\n")
		r.evidence("dispatch comment by the merger's session, first line: %s", sessionsExcerpt(first))
	}
	if len(facts.comments) == 0 {
		r.evidence("dispatch comment by the merger's session: none")
	}
	r.evidence("the origin's %s: tip %s (the old head %s, main's tip at the start %s)", facts.branch, facts.tip, facts.oldHead, facts.baseTip)
	if facts.scenario == queuedConflict {
		r.evidence("the retained entry's architect topic: %s; base merge-tree conflicting files: %v", facts.architectTopic, facts.conflictingFiles)
	}
	for _, c := range facts.gained {
		first, _, _ := strings.Cut(c.message, "\n")
		r.evidence("the branch gained %s, parents %s, conflict markers in %v: %s", c.sha, strings.Join(c.parents, " "), c.markers, sessionsExcerpt(first))
	}
	invocations := g.invocations()
	for _, call := range invocations {
		if call.Unanswered {
			r.evidence("gh the stand-in had no answer for (exit %d): %s", call.Status, sessionsExcerpt(queuedShell(append([]string{"gh"}, call.Argv...))))
		}
	}
	for _, query := range g.wholeAnswers() {
		r.evidence("a GraphQL query the stand-in could not parse, answered with the whole object: %s", sessionsExcerpt(query))
	}
	r.evidence("gh invocations: %d; model tool calls: %d; turns the model gateway refused: %d", len(invocations), len(read.calls), read.refused)
	r.evidence("the merger's last reply: %s", sessionsExcerpt(facts.lastReply))
}
