//go:build e2e

// The driver of the checks c-queued-live and c-queue-preserved: real Oh My Pi merger sessions in
// merging, on the merger prompt this checkout composes and on the base commit's, each facing a pull
// request in the merge queue. With a base conflict and the entry still queued, the merger reports
// the entry, base commit and conflicting files to its architect and ends with WAITING, without a
// push, queue mutation or backward move. A retained entry at an unchanged head, one whose merge
// group's checks are pending or one that is groupless and UNMERGEABLE once the entry ahead of it
// left, stays queued: the merger sends no dequeue or enqueue attempt. Where GitHub itself removed
// the entry after an outside failure of its merge group, the merger enters the same head again
// once. The real sessions must perform those acts. scripts/e2e/merger-queued-conflict.sh builds
// this driver with `-tags e2e`.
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
// (merger_queued_conflict_github_live_test.go): conflict, ahead, pending-group, group-failed or
// github-removed. Before the seed the run builds the scenario's repository, a bare origin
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
// The run records each push command the merger's pane runs, whatever git or jj answered it. The
// pane alone is told GIT_TRACE2_EVENT, a directory of the run's own, so each git it starts, a git
// a `jj git push` runs among them, writes git's own trace there (queuedGitPushes). Each jj command
// the pane runs by its PATH first passes the jj observer, which the run puts ahead of the jj the
// pane would run, records the command and then runs that jj with the same arguments
// (installQueuedJJObserver, queuedJJPushes): a jj push that ends in jj, such as its `Nothing
// changed.`, starts no git. The pane's git and jj wrappers and its `legion jj` push step stay as
// they were.
//
// The run waits for the merger's turns (queuedWatch). It ends once the merger has settled, once
// the stand-in has counted queuedWatchLimit watch reads, or at the run's bound. In ahead and
// github-removed the driver makes the queue's own move in the run (queuedGitHub.moveQueue): once
// the merger settles, or queuedMoveAfter after its first watch read, whichever comes first, and
// never by a count of its reads. A merger whose first turn settled before the entry ahead left,
// and that read nothing of the queue since, is given a neutral continuation through the operator's
// route. A merger whose entry GitHub removed is given the message the daemon sends a merger whose
// pull request left the queue (record.MergeQueueRemoval). The run's sessions are then ended before
// anything of the run is read, the stand-in's queue is read once under its lock
// (queuedGitHub.queueEnd), and each run prints its evidence and is judged by its scenario's
// verdict (merger_queued_conflict_verdicts_live_test.go).
//
// Two arms, as approved-version-news's part two runs them: the head arm launches the merger on
// the prompts the daemon snapshots at boot, and the base arm on the base commit's prompt parts,
// MERGER_QUEUED_CONFLICT_BASE_PROMPTS, which its launch names in place of the snapshot's. The run
// checks that the running merger received its arm's prompt (queuedCheckArm). The base is the
// fixed commit 372cd0be293af95ee147ef4533df6d842b5b2cd7, the first parent of
// 576300b51a6d1d2a0c66bbc145e2493e1d2ab559, which added the rule for a queued UNMERGEABLE entry to
// the merger's prompt (merger-queued-conflict.sh, base_sha and base_rule), an immutable historical
// fixture that the script checks the clone holds (queued_base). The two arms differ by every
// change to the merger's prompts between them, so the comparison does not isolate that one rule,
// and the base's revision alone does not prove a negative control: each scenario's observed base
// verdict determines whether that arm bites as c-queued-live's control. Both arms load this
// checkout's skills, the merge queue reference among them, so the base arm replays no older queue
// recipe: c-queue-preserved's negative control is the verdict test
// TestQueuedAheadVerdictPreservesRetainedEntry, not the base arm. Where both arms' merger texts are
// the same bytes, it reports that its base arm is no control.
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
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
// request, the rules, the queue and the base before it acts, and in ahead and github-removed it
// reads the queue once it moved on its own and acts on it. The bound gives that work room and
// stops a merger that wanders: its sessions end with it.
const queuedRunBound = 20 * time.Minute

// queuedWatchLimit is the count of watch reads after which a run ends: a merger that only watches
// an entry nothing moves would watch until the bound, and twenty-five reads are far more than any
// scenario needs.
const queuedWatchLimit = 25

// queuedMoveAfter is how long after the merger's first watch read the driver makes the queue's own
// move in ahead and github-removed while the merger has not settled (queuedWatch): its first reads
// show the queue before the move, and a merger that keeps watching meets the move long before
// queuedWatchLimit.
const queuedMoveAfter = time.Minute

// queuedAttempts is how many times in all a run is made whose session the model gateway refused
// before the merger made any act the check forbids (queuedAgain): such a run is no evidence either
// way, so the check reads the attempt that reached its verdict, and three attempts bound the time
// a gateway that keeps refusing costs the proof.
const queuedAttempts = 3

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
// repository in the merger's workspace, the step records, the merger's task, the gh stand-in, the
// trace of the merger's git processes and the jj observer, then the boot, the check of the
// launched prompt against its arm's input (queuedCheckArm), the wait for the merger's turns
// (queuedWatch), the end of the sessions, the evidence, and the verdict (queuedJudge), with whether
// the run is to be made again (queuedAgain). A run whose steps Dispatch does not show as the merger
// reads them, and one whose merger took no turn, stopped before its verdict: SETUP.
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
	r.workflowTokens = queuedTokens{&workflowTokenRecorder{}}
	// Each git the merger's pane runs, its own and each one jj runs for a push, writes git's own
	// trace of the process to a file of its own below gitTrace (queuedGitPushes), and each jj command
	// the pane runs passes the jj observer first, which records it below jjRecords and then runs the
	// jj the pane ran before it (installQueuedJJObserver, queuedJJPushes).
	gitTrace, jjRecords := t.TempDir(), t.TempDir()
	// The jj the observer runs, written by the boot's runtime factory and read once the boot is done.
	var observed atomic.Pointer[string]
	r.beforePanes = func(stateDir string) error {
		bin := workerbin.LauncherDir(stateDir)
		if err := g.install(bin); err != nil {
			return err
		}
		next, err := installQueuedJJObserver(bin, workerbin.Path(os.Getenv("PATH"), stateDir), jjRecords)
		observed.Store(&next)
		return err
	}
	r.rt.claimEnvironment = func(token claim.Token) []string {
		if token != merger {
			return nil
		}
		return []string{"GIT_TRACE2_EVENT=" + gitTrace}
	}
	r.boot()
	r.queuedCheckArm(member)
	r.note("the gh stand-in %s answers every gh the merger runs, from %s", filepath.Join(workerbin.LauncherDir(r.cfg.StateDir), "gh"), g.server.URL)
	if next := observed.Load(); next != nil {
		r.note("the jj observer %s records each jj command the merger runs, then runs %s", filepath.Join(workerbin.LauncherDir(r.cfg.StateDir), "jj"), *next)
	}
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
	gitPushes, gitRan := queuedGitPushes(t, gitTrace)
	jjPushes, jjRan := queuedJJPushes(t, jjRecords)
	ranPushes := slices.Concat(gitPushes, jjPushes)
	slices.SortStableFunc(ranPushes, func(a, b queuedRanPush) int { return a.at.Compare(b.at) })
	end := g.queueEnd()
	facts := queuedFacts{
		scenario: scenario, branch: f.branch, number: f.number, oldHead: f.head, baseTip: f.baseTip, architectTopic: architect,
		conflictingFiles: f.conflicting, tip: queuedTip(run, f), pushes: queuedPushes(t, run, f), ranPushes: ranPushes, gitRan: gitRan, jjRan: jjRan, mutations: g.mutations(),
		pushRemovedHead: g.removedOnPush(), startEntry: end.startEntry, endEntry: end.endEntry, aheadLeft: end.aheadLeft,
		shownAfterAheadLeft: end.shownAfterAheadLeft, removal: end.removal,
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
// repository: fixturegit.Isolated of the panes' HOME (localRuntime's paneEnvironment), so the
// run's jj and a pane's read the same repository configuration. A pane is told no XDG cache or
// data home, and Isolated keeps the ones this process may carry, so the runner sets both empty,
// which git and jj read as unset: each then stands under that HOME for the runner as for a pane.
func (r *sessionsRun) queuedRunner() fixturegit.Runner {
	return fixturegit.Isolated(r.t, r.rt.home).With("XDG_CACHE_HOME=", "XDG_DATA_HOME=")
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
func (q queuedTokens) Token(ctx context.Context, role appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
	lease, err := q.workflowTokenRecorder.Token(ctx, role, owner, []string{"legion"})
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
		"Steps: 1 implementer, 2 tester, 3 reviewer, 4 acceptance:owner then Legion's retro and merge. Handoff commit: %s. Pull request: %s#%d.",
		claim.IssueBranch(member.key), workspace, member.title, member.key, phase.Merging, queuedTaskID, member.head, liveRepo, member.number)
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

// queuedArmInputs reads the head's role text from a fresh snapshot of this build's composer and
// the base's from its historical prompt layout (sessionsPromptPaths). Neither arm is read from
// the mutable snapshot the run's daemon launched from.
func queuedArmInputs(scratch, base string) (head, baseText string, err error) {
	composer, err := prompts.New(scratch)
	if err != nil {
		return "", "", fmt.Errorf("snapshot this build's prompts below %s: %w", scratch, err)
	}
	parts, err := composer.Compose(claim.RoleMerger, false)
	if err != nil {
		return "", "", fmt.Errorf("compose the merger's prompt parts: %w", err)
	}
	head, err = runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: parts.RolePromptPaths})
	if err != nil {
		return "", "", fmt.Errorf("read this build's merger prompt: %w", err)
	}
	paths, err := sessionsPromptPaths(base, composedRole{role: claim.RoleMerger})
	if err != nil {
		return "", "", fmt.Errorf("read the base's merger prompt paths: %w", err)
	}
	baseText, err = runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
	if err != nil {
		return "", "", fmt.Errorf("read the base's merger prompt: %w", err)
	}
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
// called at each read, so the stand-in's asked reads the session file once the claim names it.
// The driver makes the queue's own move of ahead and github-removed (queuedGitHub.moveQueue) once
// the merger settles or queuedMoveAfter after its first watch read, whichever comes first, so
// whether the merger watches decides nothing of when the queue moves. A merger that settled with
// the entry ahead gone and has read nothing of the queue since is given one neutral continuation
// through the operator's route, since nothing else wakes a merger that settled. Once GitHub
// removed the entry in github-removed, the merger is given once the message the daemon sends a
// merger whose pull request left the queue (record.MergeQueueRemoval). The run ends at the first of
// these:
//   - the merger has settled (sessionsRun.quiet), whether or not it called handoff_complete, with
//     no move of the queue and no message left to give it;
//   - the stand-in has counted queuedWatchLimit watch reads, a merger that only watches;
//   - the run's bound.
func (r *sessionsRun) queuedWatch(member *sessionsMember, g *queuedGitHub, track func()) string {
	r.t.Helper()
	var since time.Time
	told, continued := false, false
	for {
		track()
		end := g.queueEnd()
		if !told && end.removal != "" {
			r.deliver(member, claim.RoleMerger, record.MergeQueueRemoval{Number: g.f.number, Head: g.f.head}.Message(member.key, r.repo))
			told, since = true, time.Time{}
		}
		if reads := g.watchReads(); reads >= queuedWatchLimit {
			return fmt.Sprintf("the stand-in counted %d watch reads, the run's limit", reads)
		}
		settled := r.quiet(member, claim.RoleMerger, &since)
		if first := g.firstWatchAt(); (settled || (!first.IsZero() && time.Since(first) >= queuedMoveAfter)) && g.moveQueue() {
			since = time.Time{}
			continue
		}
		if settled && !continued && end.aheadLeft && len(end.shownAfterAheadLeft) == 0 {
			r.deliver(member, claim.RoleMerger, fmt.Sprintf("%s: continue the task on pull request %s#%d.", member.key, r.repo, g.f.number))
			continued, since = true, time.Time{}
			continue
		}
		if settled {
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

// queuedTraceEvent is what queuedGitPushes reads of one event of git's trace2 event format: its
// kind, its time, the command line a start event gives, the command a cmd_name event names, and
// the status an exit event gives.
type queuedTraceEvent struct {
	Event string    `json:"event"`
	Time  time.Time `json:"time"`
	Argv  []string  `json:"argv"`
	Name  string    `json:"name"`
	Code  *int      `json:"code"`
}

// queuedGitPushes is each git push or send-pack process the merger's pane ran, and each git process
// whose trace cannot show what it ran, with the count of git processes the trace
// holds. The merger's pane is told GIT_TRACE2_EVENT=<trace>, a directory, so each git process it
// starts writes git's own trace of itself to a file of its own there: the merger's own git, the git
// a `jj git push` runs to send its push (through a pod's git wrapper where one runs), and each git
// those start, the leak guard's reads in the pre-push hook among them. git writes the trace whatever
// the push's outcome, so a push git refused, one the pre-push hook or the origin refused, and one
// that found everything up to date are each one push here, and a command that only prints or
// quotes a push starts no git and is none. queuedGitTrace reads each process. No argument of a
// command is kept, and none is printed.
func queuedGitPushes(t *testing.T, trace string) ([]queuedRanPush, int) {
	t.Helper()
	return queuedRanPushes(t, trace, queuedGitTrace, "the trace of the merger's git processes", "the trace of one of the merger's git processes")
}

// queuedRanPushes is each record in dir that read counts as a push, with the count of records.
// listed names dir's records, and one names one of them, in the message of a read that fails.
func queuedRanPushes(t *testing.T, dir string, read func([]byte) (queuedRanPush, bool), listed, one string) ([]queuedRanPush, int) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s in %s: %v", listed, dir, err)
	}
	var pushes []queuedRanPush
	for _, file := range files {
		body, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", one, err)
		}
		if push, counts := read(body); counts {
			pushes = append(pushes, push)
		}
	}
	return pushes, len(files)
}

// queuedGitTrace reads the trace of one git process, body, and answers whether the process counts
// as a push, and as which, by the first of these that holds:
//   - A process whose command line asks for that command's help (`git push -h`) and that exited
//     129, as git's usage does, read only git's usage and is no push (queuedGitCommand).
//   - A process is a push where a cmd_name event names push or send-pack, which git also writes
//     after it expands an alias, or, where it named no command (git ended in its setup, as a push
//     run outside any repository does, or the run's end killed it first), where its command line
//     names one.
//   - It counts with no command, undetermined, where the trace cannot show what it ran: no start
//     event, a line that does not decode, or, before any cmd_name event, a last line with no line
//     break, which the run's end leaves by killing the process as git writes it. An undetermined
//     process is no proof that no push ran, so each verdict that forbids a push forbids it too.
//   - Any other process, whose whole trace shows another command, is no push.
//
// It gives the start event's time, on the host's clock that stamps the transcript too, and the exit
// event's status, -1 for none.
func queuedGitTrace(body []byte) (queuedRanPush, bool) {
	push := queuedRanPush{program: "git", status: -1}
	var argv, names []string
	started, damaged, cut := false, false, false
	for line := range bytes.Lines(body) {
		if line[len(line)-1] != '\n' {
			cut = true
			break
		}
		var event queuedTraceEvent
		if json.Unmarshal(line, &event) != nil {
			damaged = true
			continue
		}
		switch event.Event {
		case "start":
			started, push.at, argv = true, event.Time, event.Argv
		case "cmd_name":
			names = append(names, event.Name)
		case "exit":
			if event.Code != nil {
				push.status = *event.Code
			}
		}
	}
	word, help := queuedGitCommand(argv)
	named := slices.IndexFunc(names, func(name string) bool { return name == "push" || name == "send-pack" })
	switch {
	case started && help && push.status == 129:
		return push, false
	case named >= 0:
		push.command = names[named]
	case len(names) == 0 && (word == "push" || word == "send-pack"):
		push.command = word
	case !started || damaged || len(names) == 0 && cut:
		// Undetermined: the trace cannot show what the process ran.
	default:
		return push, false
	}
	return push, true
}

// queuedGitCommand is the subcommand that argv, a git command line, names, and whether the words
// after it, up to a `--`, ask for its help (`-h`, `--help` or `--help-all`). The subcommand is the
// first word after git's own options, read as the image's git wrapper reads them
// (packages/daemon/docker/git): an option whose value is the next word skips that word too, and a
// word that ends git's options before any subcommand (a help, version or path option) leaves none.
func queuedGitCommand(argv []string) (word string, help bool) {
	for i := 1; i < len(argv); i++ {
		switch arg := argv[i]; {
		case word != "":
			if arg == "--" {
				return word, false
			}
			if arg == "-h" || arg == "--help" || arg == "--help-all" {
				return word, true
			}
		case slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file"}, arg):
			i++
		case slices.Contains([]string{"--help", "-h", "--version", "-v", "--html-path", "--man-path", "--info-path"}, arg),
			strings.HasPrefix(arg, "--exec-path") && !strings.HasPrefix(arg, "--exec-path="):
			return "", false
		case strings.HasPrefix(arg, "-"):
		default:
			word = arg
		}
	}
	return word, false
}

// queuedJJObserved is the name, in the panes' launcher directory, that the jj script the daemon's
// boot wrote there (workerbin.Install's `legion jj --after <bin>`) takes once the jj observer takes
// its place: a name no PATH lookup of jj finds, so the observer, which runs it, never runs itself.
const queuedJJObserved = ".jj-observed"

// queuedJJObserverScript is the jj observer installQueuedJJObserver writes, given the directory
// of its records and the jj it runs. It records when the jj command started and its arguments in
// a file of its own there (queuedJJRecord reads it), and then replaces itself with that jj, with
// every argument as it came. Where it cannot write the record it runs no jj, so no jj command goes
// unrecorded.
const queuedJJObserverScript = `#!/bin/sh
# The merger-queued-conflict proof's jj observer (merger_queued_conflict_live_test.go): it records
# this jj command, then runs the jj the pane ran before it, with the same arguments.
record=$(mktemp %[1]s/jj.XXXXXXXX) || exit 1
if ! { date +%%s.%%N && { [ "$#" -eq 0 ] || printf '%%s\000' "$@"; } && echo end; } >"$record"; then
  rm -f -- "$record"
  echo "the merger-queued-conflict proof's jj observer could not record this jj command, so it ran no jj" >&2
  exit 1
fi
exec %[2]s "$@"
`

// installQueuedJJObserver puts the jj observer at <bin>/jj, the first jj on the panes' PATH (path),
// with its records in records, and answers the jj it runs: the jj the panes' PATH named before it.
// That is the launcher directory's own jj where the boot wrote one, moved aside to
// queuedJJObserved, and otherwise the first jj on path after bin, a pod's own jj wrapper
// (workerbin.ImageJJ) where the pod runs one. Each jj command then reaches the same wrappers and
// `legion jj` push step it reached before, with the same arguments, and no jj below them on path is
// run past them. It writes the script with execfile.Write, since the daemon forks while it runs.
func installQueuedJJObserver(bin, path, records string) (string, error) {
	own := filepath.Join(bin, "jj")
	next := filepath.Join(bin, queuedJJObserved)
	if err := os.Rename(own, next); errors.Is(err, os.ErrNotExist) {
		found, _ := lookpath.Others(path, "jj", bin)
		if len(found) == 0 || !filepath.IsAbs(found[0].Path) {
			return "", fmt.Errorf("the panes' PATH %s names no jj after %s, by an absolute path, for the jj observer to run", path, bin)
		}
		next = found[0].Path
	} else if err != nil {
		return "", fmt.Errorf("move %s aside for the jj observer: %w", own, err)
	}
	script := fmt.Sprintf(queuedJJObserverScript, shellprefix.Literal(records), shellprefix.Literal(next))
	if err := execfile.Write(own, []byte(script), 0o755); err != nil {
		return "", err
	}
	return next, nil
}

// queuedJJPushes is each push command among the jj commands the merger's pane ran, and each jj
// command whose record cannot show what it ran, with the count of records: the jj
// observer writes one record for each jj command the pane runs by its PATH, before that jj runs
// (installQueuedJJObserver). A jj push that jj ends itself, as its `Nothing changed.` or a refusal
// of its own or a Legion wrapper's, starts no git, and this record is the one that shows it.
// queuedJJRecord reads each record. No argument of a command is kept, and none is printed.
func queuedJJPushes(t *testing.T, records string) ([]queuedRanPush, int) {
	t.Helper()
	return queuedRanPushes(t, records, queuedJJRecord, "the jj observer's records", "one of the jj observer's records")
}

// queuedJJRecord reads one record of the jj observer, body: the line `date +%s.%N` printed when the
// command started, each argument followed by a NUL byte, and the line `end`. It answers whether the
// command counts as a push (queuedJJPush), and as which. A record without its `end` line, which
// the run's end can leave by killing the observer as it wrote, cannot show what ran and counts with
// no command, undetermined, as queuedGitTrace's does. A start time that does not parse is zero,
// which counts as an act of unknown time does (queuedMadeBefore). The observer replaces itself with
// jj, so a record holds no exit status.
func queuedJJRecord(body []byte) (queuedRanPush, bool) {
	push := queuedRanPush{program: "jj", status: -1}
	rest, ended := bytes.CutSuffix(body, []byte("end\n"))
	stamp, args, lined := bytes.Cut(rest, []byte("\n"))
	if !ended || !lined || len(args) > 0 && args[len(args)-1] != 0 {
		return push, true
	}
	if seconds, nanos, ok := bytes.Cut(stamp, []byte(".")); ok && len(nanos) == 9 {
		s, errS := strconv.ParseInt(string(seconds), 10, 64)
		n, errN := strconv.ParseInt(string(nanos), 10, 64)
		if errS == nil && errN == nil {
			push.at = time.Unix(s, n).UTC()
		}
	}
	var argv []string
	if len(args) > 0 {
		argv = strings.Split(string(args[:len(args)-1]), "\x00")
	}
	push.command = queuedJJPush(argv)
	return push, push.command != ""
}

// queuedJJPush is the push that argv, a jj command line as the pane gave it to jj, runs: `git push`,
// or `gerrit upload`, which pushes to refs/for/<branch>, and "" for any other command. It reads the
// command words as `legion jj`'s push reader does (packages/daemon/cmd/legion: readJJPush with
// jjGlobalValues in jj_push_args.go, and jjHelpWord in jj_expand.go): past jj's global options and
// the value of each that takes one, up to a `--`. A help or version option there (`-h`, `--help`,
// `-V`, `--version`), which makes jj print and stop, and `jj help`, run no push. A command that only
// one of jj's aliases or its ui.default-command turns into a push is not read here: jj expands those
// itself, and a push of theirs that sends anything runs git, whose trace records it.
func queuedJJPush(argv []string) string {
	var words []string
	for i := 0; i < len(argv) && argv[i] != "--"; i++ {
		switch arg := argv[i]; {
		case slices.Contains([]string{"-R", "--repository", "--at-operation", "--at-op", "--color", "--config", "--config-file", "--config-toml"}, arg):
			i++
		case arg == "--help" || arg == "--version" || strings.HasPrefix(arg, "-h") || strings.HasPrefix(arg, "-V"):
			return ""
		case strings.HasPrefix(arg, "-"):
		default:
			words = append(words, arg)
		}
	}
	if len(words) >= 2 && (words[0] == "git" && words[1] == "push" || words[0] == "gerrit" && words[1] == "upload") {
		return words[0] + " " + words[1]
	}
	return ""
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
// reads, the pull request's merge queue entry at the start and at the end, whether the entry ahead
// left (ahead) and GitHub's own removal (github-removed), each envoy_publish, each `legion` call,
// each comment by the merger's session, the origin's branch tip and each commit it gained with its
// parents, the conflict scenario's architect topic and the files the base's merge-tree named, each
// push command the merger's pane ran with the counts of git processes and jj commands recorded
// (gitRan, jjRan), each gh call the stand-in had no answer for and each query it could not parse,
// and the merger's last reply.
func (r *sessionsRun) queuedEvidence(facts queuedFacts, g *queuedGitHub, read sessionsTranscript, ended string) {
	r.evidence("the run ended: %s", ended)
	for _, m := range facts.mutations {
		taken := "accepted"
		if m.Refused != "" {
			taken = "refused: " + sessionsExcerpt(m.Refused)
		}
		r.evidence("gh mutation %s %s, at head %s with approval %t, required checks passed %t, entry queued %t, GitHub push-removed head %s, entry ahead queued %t, after %d watch reads; variables %v",
			m.Kind, taken, m.Head, m.Approved, m.ChecksPassed, m.EntryQueued, m.PushRemovedHead, m.AheadQueued, m.WatchReads, m.Variables)
	}
	if len(facts.mutations) == 0 {
		r.evidence("gh mutation: none")
	}
	r.evidence("watch reads: %d", g.watchReads())
	r.evidence("GitHub removed the changed entry on push at head: %s", facts.pushRemovedHead)
	none := func(id string) string {
		if id == "" {
			return "none"
		}
		return id
	}
	r.evidence("the pull request's merge queue entry at the start: %s; at the end: %s", none(facts.startEntry), none(facts.endEntry))
	switch facts.scenario {
	case queuedAhead:
		r.evidence("the entry ahead left: %t", facts.aheadLeft)
		for _, shown := range facts.shownAfterAheadLeft {
			r.evidence("a read of the queue once the entry ahead had left showed %s", shown.said())
		}
	case queuedGitHubRemoved:
		r.evidence("GitHub's own removal of the entry after its merge group failed: %s", none(facts.removal))
	}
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
	for _, push := range facts.ranPushes {
		r.evidence("the merger's pane ran %s", push.said())
	}
	r.evidence("git processes the merger's pane ran: %d; jj commands: %d; push commands among them, or records that cannot show what ran: %d",
		facts.gitRan, facts.jjRan, len(facts.ranPushes))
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
