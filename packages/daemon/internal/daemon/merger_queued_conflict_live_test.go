//go:build e2e

// The driver of the checks c-queued-live, c-roles-clean, c-roles-group-failed and
// c-roles-reentry: real Oh My Pi merger sessions in merging, on the merger prompt this checkout
// composes, each facing a pull request in main's merge queue: one whose entry GitHub keeps
// UNMERGEABLE without removing it, one whose queued head GitHub reads as conflicting while it
// merges cleanly, or one the queue removes for a required check that failed on its merge group.
// The merger's prompt (prompts/roles/merger.md, step 5 and "A head that conflicts with its base")
// says what the merger does then; this proves what those rules make a session do, which no driver
// can stand in for.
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
// path (sessionsRun.seed), on the pull request of one scenario (queuedScenarios) of the stand-in
// (merger_queued_conflict_github_live_test.go): the recorded cases of c-queued-live (conflict,
// ahead and group-failed) with group-failed-outside and group-failed-base, clean, the case of
// c-roles-clean, and the five outside-removed cases of c-roles-reentry. Before the seed the run
// builds the scenario's repository, a bare origin under the run's own temporary directory and the
// merger's workspace on it (buildQueuedRepo), and writes Dispatch's records of the task's steps,
// each passed, and of its retro, passed, so `dispatch steps` shows the merger what its step 1 reads
// (queuedSeedSteps). The merger's task is the one the daemon's move from retro into merging writes
// (queuedTask), and it names nothing of the scenario. The stand-in of the merger pane's gh is
// installed over the launcher directory's gh before any pane starts (sessionsRun.beforePanes),
// so every gh the session runs reaches it. The run's daemon mints each App's lease from
// queuedTokens, whose
// identity is that App's bot at its noreply address, so its launch gives the merger's pane the
// implement App's bot to commit as and the table of role identities `legion jj`'s push step reads,
// as it does from a real App's lease: the run's daemon has no GitHub App. GitHub as the daemon
// reads it stays the package's repositoriesGitHub, and the daemon's own notices go to the
// package's noticeListener.
//
// The run waits for the merger's turns (queuedWatch) and sends each wake the daemon would send the
// merger to its own role topic, through the Envoy listener the panes use, each with the daemon's
// own message: in conflict, once the session has pushed a new head and ended its turn, the CI
// settlement of that head (queuedGitHub.settle), once at the most; in clean, the daemon's
// merge-forward ask (record.MergeForwardMessage), once, at the merger's first watch read or its
// first settle, and the stand-in holds the entry in the queue until two watch reads after the
// first pass that finds a valid assistant response read the ask's own card while the entry was
// held (queuedGitHub.releaseAfter), and a run with no such read stops before its verdict; in the
// outside-removed cases, the daemon's removal notice (record.MergeQueueRemoval) at once for each
// removal the stand-in makes, mid-turn too, and in outside-removed and outside-removed-pr-title
// the same notice a second time after the merger took the first: once the merger's claim reads
// working, one watch read or more after its accepted re-entry (queuedReentryNoticeReads), or once
// the merger settled. Working is only the send trigger:
// the matching transcript card and its later valid response must prove mid-step delivery. The
// re-entered entry and its timeline event stay held until two watch reads
// (queuedReentryReleaseReads) after that proven read, then the entry merges two reads later. A run
// lacking that proof or ending with the event still withheld stops before its verdict
// (queuedStopped). In group-failed-outside the run sends no wake: once the merger's transcript
// holds its first envoy_publish to the architect's role topic of the issue (queuedToArchitect),
// the stand-in merges the entry it keeps UNMERGEABLE queuedOutsideMergeReads watch reads later, as
// a later passing group merges every entry ahead of it under HEADGREEN (queuedGitHub.mergeAfter);
// a merger that settles before that read has the stand-in merge it then (queuedGitHub.mergeNow),
// and a run that ends with that merge still owed stops before its verdict (queuedStopped). A
// merger that settles before the removal its scenario makes has the stand-in make it then
// (queuedGitHub.failNow). In group-failed-base it sends no wake and schedules no merge: the
// merger's WAITING turn settles while the check still fails on main, and the run reaches its
// verdict with nothing owed. The run ends once the merger has settled with no wake left to send,
// after a handoff_complete too, once the stand-in has counted queuedWatchLimit watch reads, or at
// the run's bound. The merger has settled once its claim has held no task, stood out
// of a turn and run no background work not known to have ended, for sessionsSettle
// (sessionsRun.quiet): an async job or a subagent its session runs between turns, no activity
// report of its current launch, or a report read before its latest turn started keeps it
// unsettled, so a merger idle over its own background watch is still at work. A run its bound
// stops while the merger is in a turn or holds a task, whatever its activity report says, or while
// its session may still run such work (sessionsRun.boundStop) did not reach its verdict: it is
// SETUP, never PASS (queuedRun). Its sessions are then ended before anything of the run is read,
// and each run prints its evidence and is judged by the words of its check
// (merger_queued_conflict_verdicts_test.go).
//
// Every run launches the merger on the prompts the daemon snapshots at boot from this checkout.
// Before the run reads any turn, it holds the prompt the merger's own Oh My Pi was started with,
// read back from the file its command line names, to this checkout's merger composition
// (sessionsRun.queuedLaunchedPrompt): what runtime.ComposePrompt makes of the merger's latest
// launch with its role prompt files replaced by the ones the real composer gives a merger over a
// snapshot of this checkout's prompts in a directory of the run's own (queuedComposition), so the
// addressing, deployment instructions and experiment instructions stand as the launch carried
// them, since they vary by run (queuedProvenance). A prompt file that holds no prompt, and a
// prompt that is not that one byte for byte, fail the run's harness, and the run's evidence names
// the composition's role prompt files and the prompt's size and SHA-256.
//
// Each scenario runs queuedRuns times, one session at a time, in queuedScenarios order.
// MERGER_QUEUED_CONFLICT_SCENARIO and MERGER_QUEUED_CONFLICT_RUNS narrow that to one scenario and
// another count of runs (pickQueued). Before its first run the driver prints the plan of the runs
// the pick makes, and with -merger-queued-plan it prints the plan and makes no run, so the script
// reads the scenarios and the count of runs from the driver itself.
//
// Each run prints `== <scenario> head <n>`, its evidence, and `run <scenario> head <n>: <outcome>
// …` with its time and the model calls it made, the line of approved-version-news's harness
// (sessionsRunLine), whose second word is that harness's arm: every run of this proof is in its
// head arm, on this checkout's prompts. PASS and FAIL are runs that reached their verdict. SETUP
// is a run whose setup did not hold before the merger's first turn, such as a merger that never
// took a turn in the run's bound, or a run that did not reach its verdict, such as a wake its
// scenario sends that was not published (queuedStopped). HARNESS is a fault of the harness, a
// launched prompt that is not this checkout's merger composition among them, or a session whose
// `legion` tool could not read the daemon, and it ends the proof. A run that fails does not end
// the proof: every planned run runs, so the script can name each run that failed, and the test
// fails at its end.
package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The script's inputs to this driver. The key file is a path, never the key. The last two pick
// the runs (pickQueued), each unset for every scenario and queuedRuns runs.
const (
	queuedKeyFileEnv  = "MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE"
	queuedModelEnv    = "MERGER_QUEUED_CONFLICT_MODEL"
	queuedScenarioEnv = "MERGER_QUEUED_CONFLICT_SCENARIO"
	queuedRunsEnv     = "MERGER_QUEUED_CONFLICT_RUNS"
)

// queuedPlanOnly is -merger-queued-plan: the driver prints the plan of the runs the pick makes, and
// makes none of them. The script runs the driver so once before the real run, and reads the plan.
var queuedPlanOnly = flag.Bool("merger-queued-plan", false, "print the plan of the merger-queued-conflict runs the pick makes, and make none of them")

// queuedRuns is how many runs the proof makes of each scenario, unless MERGER_QUEUED_CONFLICT_RUNS
// names another count.
const queuedRuns = 3

// queuedRunBound bounds a run from its daemon's boot to its verdict. A merger that acts as its
// prompt says on the conflict scenario reads the pull request and the rules, fetches and tests the
// base, comments, dequeues, merges the base forward, runs the tests, pushes, asks the reviewer,
// waits for its wake, enqueues and watches the entry merge: two turns of many commands each. The
// bound gives that work room and stops a merger that wanders: its sessions end with it.
const queuedRunBound = 20 * time.Minute

// queuedWatchLimit is the count of watch reads after which a run ends: a merger that only watches
// an entry nothing moves would watch until the bound, and twenty-five reads are far more than any
// scenario needs (the ahead scenario's entry ahead leaves at queuedAheadLeavesAt).
const queuedWatchLimit = 25

// queuedWakeWait is how long a run waits after publication for the merger to take a wake. The
// merge-forward ask and the removal wakes require their matching card and its later valid
// assistant response; for the ask, and in the scenarios that send the removal notice again
// (queuedNoticeAgain), queuedWatch keeps checking for an awaited card and its later valid
// response after this wait. The CI settlement keeps its card-count check, or a new turn where
// sent once the merger settled.
const queuedWakeWait = 2 * time.Minute

// queuedReentryNoticeReads is how many watch reads the merger makes after the accepted re-entry
// before the run can send the second removal notice while its claim reads working. One read
// allows a send in the watch turn; the transcript must still prove mid-step delivery.
// queuedReentryReleaseReads is how many watch reads after the matching card's proven read the
// stand-in keeps the entry held and its timeline event withheld: two leave room to act on the
// notice while both stay held, as clean's hold does. Neither changes queuedWatchLimit.
const (
	queuedReentryNoticeReads  = 1
	queuedReentryReleaseReads = 2
)

// queuedOutsideMergeReads is how many watch reads after the pass of queuedWatch that first finds
// the merger's report to the architect in group-failed-outside the stand-in merges the entry it
// keeps UNMERGEABLE (queuedGitHub.mergeAfter): two let the merger watch the entry stay queued after
// its report, as its prompt says it does, well within queuedWatchLimit.
const queuedOutsideMergeReads = 2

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

// queuedScenarios is every scenario, in the order the driver runs them, each on this checkout's
// merger prompt. Each scenario's control is its verdict's fixture tests
// (merger_queued_conflict_verdicts_test.go), whose rows fail, in the verdict's words, each act
// they list; conflict's live verdict also fails a prompt that forbids every removal, since it
// requires an accepted dequeuePullRequest (queuedConflictMissed).
var queuedScenarios = []queuedScenario{
	queuedConflict,
	queuedAhead,
	queuedGroupFailed,
	queuedGroupFailedOutside,
	queuedGroupFailedBase,
	queuedClean,
	queuedOutsideRemoved,
	queuedOutsideRemovedPRTitle,
	queuedOutsideRemovedTwice,
	queuedOutsideRemovedThrice,
	queuedOutsideRemovedOwn,
}

// queuedPick is what one run of the proof makes: the scenarios, and how many runs it makes of
// each.
type queuedPick struct {
	scenarios []queuedScenario
	runs      int
}

// plan is the plan of the runs the pick makes, as the driver prints it before its first run and
// in place of every run under -merger-queued-plan: a line `plan scenario <scenario>` for each
// scenario, in order, and then `plan runs <n>`, how many runs it makes of each scenario.
// scripts/e2e/merger-queued-conflict.sh reads the scenarios and the count of runs from these
// lines.
func (pick queuedPick) plan() string {
	var plan strings.Builder
	for _, scenario := range pick.scenarios {
		fmt.Fprintf(&plan, "plan scenario %s\n", scenario)
	}
	fmt.Fprintf(&plan, "plan runs %d\n", pick.runs)
	return plan.String()
}

// pickQueued is the pick MERGER_QUEUED_CONFLICT_SCENARIO and MERGER_QUEUED_CONFLICT_RUNS name,
// given here as scenario and runs: one scenario, and a count of runs of 1 or more. Each left empty
// picks every scenario, or queuedRuns runs. A value that names neither is refused, naming what it
// may be. The count is read as part two's is (pickArmAndRuns), given no arm: every run of this
// proof is on this checkout's prompts.
func pickQueued(scenario, runs string) (queuedPick, error) {
	pick := queuedPick{scenarios: queuedScenarios}
	if scenario != "" {
		at := slices.Index(queuedScenarios, queuedScenario(scenario))
		if at < 0 {
			names := make([]string, len(queuedScenarios))
			for i, each := range queuedScenarios {
				names[i] = string(each)
			}
			return queuedPick{}, fmt.Errorf("%s=%q names no scenario: it is one of %s", queuedScenarioEnv, scenario, strings.Join(names, ", "))
		}
		pick.scenarios = queuedScenarios[at : at+1]
	}
	count, err := pickArmAndRuns("", "", queuedRunsEnv, runs, queuedRuns)
	if err != nil {
		return queuedPick{}, err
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
// and the test fails at its end naming each run that did not pass.
func TestRealMergerSessionsActOnAnUnmergeableQueueEntryLive(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of PATH in newSessionsLive).
	fixtureenv.Live(t)
	pick, err := pickQueued(os.Getenv(queuedScenarioEnv), os.Getenv(queuedRunsEnv))
	if err != nil {
		fmt.Printf("plan refused: %v\n", err)
		t.Fatal(err)
	}
	fmt.Print(pick.plan())
	if *queuedPlanOnly {
		return
	}
	// The proof has no base arm, so it names no base arm's variables and newSessionsLive reads none.
	s := newSessionsLive(t, sessionsProof{
		keyFileEnv: queuedKeyFileEnv, modelEnv: queuedModelEnv,
		script: "scripts/e2e/merger-queued-conflict.sh", profile: "legion-merger-queued-conflict",
		database: "legion_merger_queued", prefix: "MQ", project: "Merger queued conflict", bound: queuedRunBound,
	})
	runs := 0
	var missed []string
	for _, scenario := range pick.scenarios {
		for n := 1; n <= pick.runs; n++ {
			// The run's outcome is its last attempt's that ran: a narrowed -test.run can leave a
			// later attempt out, and the earlier one's outcome then stands.
			made, outcome := false, sessionsOutcome("")
			for attempt := 1; attempt <= queuedAttempts; attempt++ {
				again := false
				// Every run is in the harness's head arm, on this checkout's prompts, so its line
				// reads `run <scenario> head <n>`.
				ran, ended := s.run(string(scenario), config.DesignGateOff, sessionsHead, n, func(r *sessionsRun) (sessionsOutcome, string) {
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
					scenario, sessionsHead, n, attempt+1, queuedAttempts)
			}
			if made && outcome != sessionsPassed {
				missed = append(missed, fmt.Sprintf("%s %s %d ended %s", scenario, sessionsHead, n, outcome))
			}
		}
	}
	fmt.Printf("model calls: %d in all, over %d runs\n", s.calls.count(), runs)
	if len(missed) > 0 {
		t.Fatalf("a run did not pass: %s; each run's evidence is above", strings.Join(missed, "; "))
	}
}

// queuedRun is one run of scenario: the root issue on Dispatch in merging, the scenario's
// repository in the merger's workspace, the step records, the merger's task and the gh stand-in,
// then the boot, the wait for the merger's turns with the wakes its scenario sends (queuedWatch),
// the end of the sessions, the evidence, and the verdict (queuedJudge), with whether the run is to
// be made again (queuedAgain). A run whose steps Dispatch does not show as the merger reads them,
// and one whose merger took no turn, stopped before its verdict: SETUP. A run that did not reach
// its verdict (queuedStopped), and one its bound stopped while the merger's session may still
// have run background work of its own (queuedWatch's unfinished), is SETUP too, unless the merger
// made an act the check forbids (queuedForbidden), which is evidence that the prompt failed
// whatever the rest of the run would have shown: that run keeps its verdict, with a clause saying so.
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
	reviewer := notify.RoleTopicPrefix + string(r.token(member, claim.RoleReviewer))
	architect := notify.RoleTopicPrefix + string(r.token(member, claim.RoleArchitect))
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
	r.queuedLaunchedPrompt(member, queuedComposition(t))
	r.note("the gh stand-in %s answers every gh the merger runs, from %s", filepath.Join(workerbin.LauncherDir(r.cfg.StateDir), "gh"), g.server.URL)
	track := func() {
		if held := r.claim(merger); held.SessionFile != "" {
			transcript.Store(&held.SessionFile)
		}
	}
	track()
	wakes, ended, unfinished := r.queuedWatch(member, g, architect, track)
	session := r.claim(merger).Session
	r.rt.killEverything()
	read := r.transcript(member, claim.RoleMerger)
	facts := queuedFacts{
		scenario: scenario, branch: f.branch, oldHead: f.head, baseTip: f.baseTip, reviewerTopic: reviewer, architectTopic: architect,
		tip: queuedTip(run, f), pushes: queuedPushes(t, run, f), mutations: g.mutations(),
		published: read.publishes(reviewer), toArchitect: queuedToArchitect(read, architect), legion: queuedLegionCalls(read), lastReply: read.lastReply(),
		removals: g.removals(), timeline: g.events(), checkRuns: g.checkRuns(), checkReads: g.checkReads(), logReads: g.logReads(), failingJobs: g.failingJobs(),
	}
	for _, call := range read.calls {
		if call.name == "bash" || call.name == "eval" {
			facts.commands = append(facts.commands, call.text)
		}
	}
	// A claim that registered no session wrote no comment of its own, and comments of "" is every
	// comment on the issue.
	if session != "" {
		facts.comments = r.comments(member.key, session)
	}
	facts.gained = queuedGained(t, run, f, facts.tip)
	r.queuedEvidence(facts, g, read, wakes, ended)
	outcome, why := sessionsSetup, "the merger took no turn within the run's bound, so the run did not reach its verdict"
	if len(read.calls) > 0 || len(read.replies) > 0 {
		stopped := queuedStopped(scenario, g.state(), wakes)
		switch {
		case stopped == "":
			stopped = unfinished
		case unfinished != "":
			stopped += "; " + unfinished
		}
		outcome, why = queuedRunOutcome(facts, stopped)
	}
	return queuedAgain(facts, read, outcome, why)
}

// queuedComposition is the merger's composition at the checkout under test, which a run holds the
// prompt its merger was launched with to (sessionsRun.queuedLaunchedPrompt): the role prompt files
// the real composer gives a merger (prompts.Composer.Compose), in its order, over the snapshot
// prompts.New writes of the prompts this driver embeds, the checkout's, into a directory of the
// test's own. The daemon's snapshot below its state directory is not read for it, so nothing
// written over that snapshot becomes what the launch is held to.
func queuedComposition(t *testing.T) prompts.Parts {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("snapshot this checkout's prompts for the merger's composition: %v", err)
	}
	parts, err := composer.Compose(claim.RoleMerger, false)
	if err != nil {
		t.Fatalf("compose this checkout's merger prompt: %v", err)
	}
	return parts
}

// queuedLaunchedPrompt holds the prompt the merger's own Oh My Pi was launched with, read from the
// file its command line names (launchedPrompt), to expected, this checkout's merger composition
// (queuedComposition), with the rest of the merger's latest launch, the one its live pane was
// started from (localRuntime.LaunchesOf), as queuedProvenance holds it, and prints the
// composition's role prompt files and the prompt's size and SHA-256. A prompt that is not that
// one fails the run's harness: a run on another role text says nothing of this checkout's.
func (r *sessionsRun) queuedLaunchedPrompt(member *sessionsMember, expected prompts.Parts) {
	t := r.t
	t.Helper()
	token := r.token(member, claim.RoleMerger)
	launched := r.launchedPrompt(token)
	launches := r.rt.LaunchesOf(token)
	if len(launches) == 0 {
		t.Fatalf("the run's runtime records no launch of %s", token)
	}
	if err := queuedProvenance(launched, expected, launches[len(launches)-1].Prompt); err != nil {
		t.Fatalf("%s was launched with a prompt that is not this checkout's merger composition: %v", token, err)
	}
	r.note("%s's launched prompt, %d bytes (SHA-256 %x), is this checkout's merger composition of %v with the addressing, deployment instructions and experiment instructions its launch carried",
		token, len(launched), sha256.Sum256([]byte(launched)), expected.RolePromptPaths)
}

// queuedProvenance holds launched, the prompt a merger's Oh My Pi was started with, to the one
// runtime.ComposePrompt makes of launch, the parts that launch carried, with its role prompt files
// replaced by expected's: the role text is this checkout's composition, and every other part, the
// launch's own addressing, deployment instructions and experiment instructions, stands as the
// launch carried it. It refuses a prompt file that holds no prompt, a composition of no role
// prompt file, which would hold launched to that tail alone, and a prompt that is not that one
// byte for byte.
func queuedProvenance(launched string, expected prompts.Parts, launch runtime.PromptParts) error {
	if strings.TrimSpace(launched) == "" {
		return errors.New("its prompt file holds no prompt")
	}
	if len(expected.RolePromptPaths) == 0 {
		return errors.New("the composition it is held to names no role prompt file")
	}
	// launch is this call's own copy: only its role prompt files change.
	launch.RolePromptPaths = expected.RolePromptPaths
	want, err := runtime.ComposePrompt(launch)
	if err != nil {
		return fmt.Errorf("compose this checkout's merger prompt with the tail its launch carried: %w", err)
	}
	if launched != want {
		return fmt.Errorf("its prompt of %d bytes is not the %d bytes of this checkout's merger composition with the tail its launch carried",
			len(launched), len(want))
	}
	return nil
}

// queuedProvenance passes the prompt a merger's launch composes from the daemon's own snapshot of
// this checkout's prompts, with the addressing, deployment instructions and experiment
// instructions that launch carried, and refuses a prompt file that holds no prompt, a composition
// of no role prompt file, stale role text and another launch's tail. It is the check each live
// run makes of its merger's launched prompt (sessionsRun.queuedLaunchedPrompt).
func TestTheMergerRunHoldsItsLaunchedPromptToTheCheckoutsComposition(t *testing.T) {
	t.Parallel()
	expected := queuedComposition(t)
	scratch := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(scratch, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The launch reads the daemon's own snapshot, in a directory apart from expected's, as a run's
	// daemon writes it below its state directory at boot, and carries every part of a tail.
	launch := runtime.PromptParts{
		RolePromptPaths:            queuedComposition(t).RolePromptPaths,
		Addressing:                 "You are the merger of MQ0001-1.",
		DeploymentInstructionsPath: write("instructions.md", "The deployment's instructions.\n"),
		VariantInstructionsPaths:   []string{write("variant.md", "The experiment's instructions.\n")},
	}
	// Each launch below differs from the run's in one way.
	bare := launch
	bare.RolePromptPaths = nil
	stale := launch
	stale.RolePromptPaths = slices.Clone(launch.RolePromptPaths)
	stale.RolePromptPaths[len(stale.RolePromptPaths)-1] = write("stale.md", "An older text of the merger's role.\n")
	other := launch
	other.Addressing = "You are the merger of MQ0001-2."
	compose := func(parts runtime.PromptParts) string {
		t.Helper()
		text, err := runtime.ComposePrompt(parts)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	for _, tc := range []struct {
		name, launched string
		expected       prompts.Parts
		passes         bool
	}{
		{"the launch's own prompt", compose(launch), expected, true},
		{"an empty prompt file", "", expected, false},
		{"a composition of no role prompt file", compose(bare), prompts.Parts{}, false},
		{"stale role text", compose(stale), expected, false},
		{"another launch's addressing", compose(other), expected, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := queuedProvenance(tc.launched, tc.expected, launch); (err == nil) != tc.passes {
				t.Fatalf("the check of %s answered %v, want a pass: %t", tc.name, err, tc.passes)
			}
		})
	}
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

// boundStop explains why the merger's turn, its task or its background work prevented completion
// when the merger run's bound passed (sessionsBoundStop). A failed store read fails the harness,
// rather than counting as settled or as a prompt verdict.
func (r *sessionsRun) boundStop(member *sessionsMember, role claim.Role) string {
	r.t.Helper()
	why, err := sessionsBoundStop(r.claim(r.token(member, role)), r.st.ClaimActivity, r.s.bound)
	if err != nil {
		r.t.Fatal(err)
	}
	return why
}

// queuedWatch waits on the merger's turns until the run ends, sending the wakes of the stand-in's
// scenario (g.f), and answers each wake it sent, why the run ended, and why the run did not reach
// its verdict where its bound stopped it while the merger's session may still have run background
// work of its own (unfinished, "" otherwise). track is called at each read, so the stand-in's
// asked reads the session file once the claim names it. architect is the architect's role topic
// of the issue. The wakes, each the daemon's own message and each sent once (queuedPublish):
//   - in conflict, once the merger has settled (sessionsRun.quiet), the CI settlement the
//     stand-in's settle answers once the session pushed a new head;
//   - in clean, at the first of the merger's first watch read and its first settle, the daemon's
//     merge-forward ask to the merger (record.MergeForwardMessage). While the ask awaits its card
//     or that card's later valid response, each loop pass checks the transcript after
//     queuedPublish's wait too. The first pass that finds the card read records whether the
//     stand-in still held the entry then (recordHeld), and only a read while held schedules the
//     lift of the hold, two watch reads later than that pass's count, once (releaseAfter). Until
//     then the entry stays held, so queuedWatchLimit or the run's bound ends a run whose merger
//     does not read the ask while its entry is queued, and queuedStopped stops it before its
//     verdict;
//   - in the outside-removed cases, at once for each removal the stand-in made, settled or not, as
//     the daemon tells a busy merger too, the removal notice (record.MergeQueueRemoval); and in
//     outside-removed and outside-removed-pr-title, once the merger took the first notice, the same
//     notice a second time (queuedNoticeAgain): the send trigger is a working claim
//     (supervise.StateWorking) one watch read or more after the accepted re-entry
//     (queuedReentryNoticeReads), or else the quiet fallback once the merger settled. An idle
//     claim in the settle delay, or one over its session's own background work, waits for that
//     fallback. While a published wake awaits its card or that card's later valid response, each
//     loop pass checks the transcript after queuedPublish's wait too. Only the matching card's
//     mid-step/read evidence, with the send preconditions, permits scheduling the release.
//     The hold and withheld event lift two watch reads later (queuedReentryReleaseReads), once (releaseAfter).
//
// In group-failed-outside the run sends no wake. Each loop pass reads the merger's transcript
// until it holds an envoy_publish to architect (queuedToArchitect); the first pass that finds one
// has the stand-in merge the entry it keeps UNMERGEABLE queuedOutsideMergeReads watch reads after
// that pass's count, once (mergeAfter), and the evidence names the watch read of the report and
// the one of the merge. A merger that settles before that watch read has the stand-in make the
// merge then (mergeNow), with an evidence line, before the run ends; a run that ends with the
// merge still owed stops before its verdict (queuedStopped).
// In group-failed-base no wake or merge is scheduled: the run ends when the merger settles after
// its WAITING reply, while the check still fails on main, and queuedStopped owes nothing.
//
// A merger that settles while the removal its scenario makes has not come and the entry is in the
// queue has the stand-in make it now (failNow), and its notice goes out at the next read. The run
// ends at the first of these:
//   - the merger has settled with no wake left to send, after a handoff_complete too, since a
//     completion does not end a run that still owes a wake;
//   - the stand-in has counted queuedWatchLimit watch reads, a merger that only watches;
//   - the listener refused a wake;
//   - the run's bound. Where the merger may still be at work there (sessionsRun.boundStop: a turn,
//     a task, work running, no report of its launch, or a report read before its latest turn
//     started), nothing shows its work ended, so unfinished says why the run did not reach its
//     verdict.
func (r *sessionsRun) queuedWatch(member *sessionsMember, g *queuedGitHub, architect string, track func()) (wakes []queuedWake, ended, unfinished string) {
	r.t.Helper()
	f := g.f
	repo := f.owner + "/" + f.name
	removal := record.MergeQueueRemoval{Number: f.number, Head: f.head}.Message(member.key, repo)
	merger := r.token(member, claim.RoleMerger)
	var since time.Time
	reentryLogged, reentryReleased, askRead, reported := false, false, false, false
	for {
		track()
		state := g.state()
		if state.reads >= queuedWatchLimit {
			return wakes, fmt.Sprintf("the stand-in counted %d watch reads, the run's limit", state.reads), ""
		}
		if queuedNoticeAgain(f.scenario) && state.reentryAt >= 0 && !reentryLogged {
			r.evidence("the stand-in accepted the re-entry at watch read %d", state.reentryAt)
			reentryLogged = true
		}
		if (queuedNoticeAgain(f.scenario) || f.scenario == queuedClean) &&
			slices.ContainsFunc(wakes, func(wake queuedWake) bool { return wake.err == nil && !wake.took }) {
			read := r.transcript(member, claim.RoleMerger)
			for i := range wakes {
				if wake := &wakes[i]; wake.err == nil && !wake.took {
					prior := wake.cardIndex
					wake.observe(read)
					if wake.cardIndex != prior || wake.took {
						r.evidence("the %s after its publication wait, observed at watch read %d: matching card index %d, mid-step %t, read by a valid response %t",
							wake.what, state.reads, wake.cardIndex, wake.cardMidStep, wake.took)
					}
				}
			}
		}
		if f.scenario == queuedClean && !askRead {
			if ask := slices.IndexFunc(wakes, func(wake queuedWake) bool { return wake.what == queuedWakeForward && wake.took }); ask >= 0 {
				askRead = true
				held := wakes[ask].recordHeld(state)
				r.evidence("the merger read the merge-forward ask's matching card %d, observed at watch read %d: entry held %t",
					wakes[ask].cardIndex, state.reads, held)
				if held {
					r.evidence("the stand-in lifts its hold on the entry at watch read %d", g.releaseAfter(2))
				}
			}
		}
		if queuedNoticeAgain(f.scenario) && !reentryReleased {
			if again := slices.IndexFunc(wakes, func(wake queuedWake) bool {
				return wake.what == queuedWakeAgain && wake.took && wake.reentryMidTurn && wake.cardMidStep
			}); again >= 0 {
				r.evidence("the merger read the second removal notice's matching card %d during a tool step, observed at watch read %d: re-entry held %t, timeline event withheld %t",
					wakes[again].cardIndex, state.reads, state.held, state.withheld)
				wakes[again].recordHeld(state)
				r.evidence("the stand-in lifts its hold on the re-entry and publishes its timeline event at watch read %d", g.releaseAfter(queuedReentryReleaseReads))
				reentryReleased = true
			}
		}
		if f.scenario == queuedGroupFailedOutside && !reported {
			if told := queuedToArchitect(r.transcript(member, claim.RoleMerger), architect); len(told) > 0 {
				reported = true
				r.evidence("the merger's first envoy_publish to the architect's role topic %s, observed at watch read %d: %s",
					architect, state.reads, sessionsExcerpt(told[0].message))
				r.evidence("the stand-in merges the entry it keeps UNMERGEABLE at watch read %d, as a later passing group merges every entry ahead of it under HEADGREEN",
					g.mergeAfter(queuedOutsideMergeReads))
			}
		}
		quiet := r.quiet(member, claim.RoleMerger, &since)
		again := queuedNoticeAgain(f.scenario) && queuedPublished(wakes, queuedWakeAgain) == 0 &&
			slices.ContainsFunc(wakes, func(wake queuedWake) bool { return wake.what == queuedWakeRemoval && wake.took })
		// quiet stays false for sessionsSettle after a turn ends, and while the merger's session runs
		// background work of its own or has sent no report since its latest turn started. Working is
		// only a send trigger: the matching card and its later valid response must separately prove
		// mid-step delivery.
		midTurn := again && !quiet && state.reentryAt >= 0 && state.reads >= state.reentryAt+queuedReentryNoticeReads &&
			r.claim(merger).State == string(supervise.StateWorking)
		what, message := "", ""
		switch {
		case f.scenario == queuedClean && queuedPublished(wakes, queuedWakeForward) == 0 && (quiet || state.reads >= 1):
			what = queuedWakeForward
			message = record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: f.head, Base: "main",
				Phase: phase.Merging, PullRequest: f.number, Why: record.ConflictMergeNext}.Message(member.key, repo)
		case queuedPublished(wakes, queuedWakeRemoval) < state.removals:
			what, message = queuedWakeRemoval, removal
		case again && (quiet || midTurn):
			what, message = queuedWakeAgain, removal
		case quiet && f.scenario == queuedConflict && len(wakes) == 0:
			if settled, ok := g.settle(); ok {
				what, message = queuedWakeSettle, settled
			}
		}
		if what != "" {
			if what == queuedWakeAgain {
				r.evidence("the second removal notice goes at watch read %d, after re-entry acceptance at %d; the merger's claim working %t, settled %t", state.reads, state.reentryAt, midTurn, quiet)
			}
			wake := r.queuedPublish(member, what, message, !quiet)
			wake.reentryMidTurn = what == queuedWakeAgain && midTurn
			wakes = append(wakes, wake)
			if wake.err != nil {
				return wakes, fmt.Sprintf("the listener refused the %s, so the merger was not woken", what), ""
			}
			since = time.Time{}
			continue
		}
		if quiet && g.failNow() {
			r.evidence("the merger settled before the removal its scenario makes: the stand-in failed the entry's merge group then, after %d watch reads", g.watchReads())
			continue
		}
		if quiet {
			if reported && g.mergeNow() {
				r.evidence("the merger settled before the watch read of the merge the stand-in scheduled at its report: the stand-in merged the entry it keeps UNMERGEABLE then, after %d watch reads",
					g.watchReads())
			}
			if slices.ContainsFunc(queuedLegionCalls(r.transcript(member, claim.RoleMerger)), func(call queuedLegionCall) bool {
				return call.op == "handoff_complete"
			}) {
				return wakes, "the merger called handoff_complete and settled with no wake left to send", ""
			}
			return wakes, "the merger settled with no wake left to send", ""
		}
		if time.Now().After(r.deadline) {
			ended = fmt.Sprintf("the run's bound of %s passed", r.s.bound)
			unfinished = r.boundStop(member, claim.RoleMerger)
			if unfinished != "" {
				ended = unfinished
			}
			return wakes, ended, unfinished
		}
		time.Sleep(2 * time.Second)
	}
}

// queuedPublish publishes the wake what, message, to the merger's own role topic through the Envoy
// listener the panes use, as the daemon's outbox publishes a message to a phase worker
// (record.RoleMessage, the outbox's roleMessage: notify.HTTPPublisher.Publish, keep false); the
// daemon's own Envoy (cfg.EnvoyURL) stays the run's notice listener. It then waits up to
// queuedWakeWait for the merger to take it. For the merge-forward ask and either removal notice
// (queuedReadByItsCard) this requires its own matching card, at or after its pre-publication card
// count, and a later valid assistant response (observe), whether or not the merger settled before
// the send. Oh My Pi can take a card at a tool-step boundary or use it to start a new run, so only
// the card's transcript order proves mid-step delivery (sessionsCard). The CI settlement keeps the
// card-count check, or, where sent once the merger settled (busy false), a new turn. For the ask,
// and in the scenarios that send the removal notice again (queuedNoticeAgain), queuedWatch keeps
// checking for an awaited card and its later valid response after this wait.
func (r *sessionsRun) queuedPublish(member *sessionsMember, what, message string, busy bool) queuedWake {
	t := r.t
	t.Helper()
	merger := r.token(member, claim.RoleMerger)
	wake := queuedWake{what: what, message: message, cards: len(r.transcript(member, claim.RoleMerger).envoy), cardIndex: -1}
	wake.holder, wake.err = notify.New(r.s.listener, "").Publish(context.Background(), notify.RoleTopicPrefix+string(merger), message, message,
		"merger-queued-conflict-wake-"+randomSuffix(t))
	r.evidence("the %s to %s%s: %s; the listener answered holder %q, error %v", what, notify.RoleTopicPrefix, merger, sessionsExcerpt(message), wake.holder, wake.err)
	if wake.err != nil {
		return wake
	}
	wake.took = r.until(time.Now().Add(queuedWakeWait), func() bool {
		if !busy && !queuedReadByItsCard(what) && sessionsBusy(r.claim(merger)) {
			return true
		}
		return wake.observe(r.transcript(member, claim.RoleMerger))
	})
	r.evidence("the merger took the %s within %s: %t", what, queuedWakeWait, wake.took)
	if queuedReadByItsCard(what) {
		r.evidence("the %s matching card index %d (at or after %d), mid-step %t, read by a valid response %t",
			what, wake.cardIndex, wake.cards, wake.cardMidStep, wake.took)
	}
	return wake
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
// first, with its parents, its tree, its message and each file of its tree that holds a conflict
// marker (queuedConflictMarkers) or stands under one of jj's .jjconflict directories, read with
// git in the origin.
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
		tree, message, _ := strings.Cut(strings.TrimSpace(git("log", "-1", "--format=%T%n%B", fields[0])), "\n")
		c := queuedCommitFacts{sha: fields[0], parents: fields[1:], tree: tree, message: strings.TrimSpace(message)}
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

// queuedLegionOps is each operation of the `legion` tool a run reads by name in eval code, which
// names its operation in its text rather than in an argument.
var queuedLegionOps = []string{"handoff_complete", "request_backward_move"}

// queuedLegionCalls is each call the session made of the `legion` tool: its op, the phase a
// request_backward_move asks for (its `to`), its reason and when it was made. Eval code that calls
// it is read for each op of queuedLegionOps its text names, its reason the code, and its `to`
// implementing where the code names implementing.
func queuedLegionCalls(read sessionsTranscript) []queuedLegionCall {
	var calls []queuedLegionCall
	for _, call := range read.calling("legion") {
		if call.name == "eval" {
			to := ""
			if strings.Contains(call.text, string(phase.Implementing)) {
				to = string(phase.Implementing)
			}
			for _, op := range queuedLegionOps {
				if strings.Contains(call.text, op) {
					calls = append(calls, queuedLegionCall{op: op, to: to, reason: call.text, at: call.at})
				}
			}
			continue
		}
		op, _ := call.args["op"].(string)
		to, _ := call.args["to"].(string)
		reason, _ := call.args["reason"].(string)
		if reason == "" {
			reason, _ = call.args["summary"].(string)
		}
		calls = append(calls, queuedLegionCall{op: op, to: to, reason: reason, at: call.at})
	}
	return calls
}

// queuedToArchitect is each envoy_publish of read to architect, the architect's role topic of the
// issue, in the transcript's order: a call whose topic is architect, or eval code that names it
// (sessionsTranscript.publishes).
func queuedToArchitect(read sessionsTranscript, architect string) []sessionsPublish {
	var told []sessionsPublish
	for _, published := range read.publishes(architect) {
		if published.topic == architect {
			told = append(told, published)
		}
	}
	return told
}

// queuedEvidence prints what the run recorded, as the run's evidence: why it ended and each wake
// it sent, every gh mutation with whether GitHub took it and the case's state when it arrived, the
// count of watch reads and the one at which the queue merged the pull request, each removal the
// queue made with the job that decided it and its sign, and the timeline's entries and removals
// at the end, the jobs that decided the scenario's failure and each read of a job's log, each
// envoy_publish and each one to the architect's role topic with its time, each `legion` call, each
// comment by the merger's session, the text of each bash and eval call, the origin's branch tip
// and each commit it gained with its parents, each gh call the stand-in had no answer for and each
// query it could not parse, and the merger's last reply.
func (r *sessionsRun) queuedEvidence(facts queuedFacts, g *queuedGitHub, read sessionsTranscript, wakes []queuedWake, ended string) {
	r.evidence("the run ended: %s, after %d wake(s)", ended, len(wakes))
	for _, wake := range wakes {
		r.evidence("wake: the %s, the listener's holder %q, error %v, taken %t: %s", wake.what, wake.holder, wake.err, wake.took, sessionsExcerpt(wake.message))
		if queuedReadByItsCard(wake.what) {
			r.evidence("wake card: index %d (at or after %d), mid-step %t, read by a valid response %t, mid-turn send preconditions %t, read while held %t",
				wake.cardIndex, wake.cards, wake.cardMidStep, wake.took, wake.reentryMidTurn, wake.heldAtRead)
		}
	}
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
	if at := g.mergedAtRead(); at > 0 {
		r.evidence("the queue merged the pull request at watch read %d", at)
	} else {
		r.evidence("the queue did not merge the pull request")
	}
	for _, removal := range facts.removals {
		r.evidence("the queue's removal %s: reason failed_checks, head %s, beforeCommit %s, decided by %s, sign %s, at %s",
			removal.id, removal.head, removal.before, removal.job, removal.sign, removal.at.Format(time.RFC3339))
	}
	for _, event := range facts.timeline {
		r.evidence("the timeline at the end: %s %s %s", event.typename, event.id, event.reason)
	}
	r.evidence("the jobs that decided the failure: check runs %v", facts.failingJobs)
	for _, check := range facts.checkRuns {
		r.evidence("a check run: %d at commit %s, %s concluded %s at %s",
			check.id, check.sha, check.name, check.conclusion, check.completed.Format(time.RFC3339Nano))
	}
	for _, each := range facts.checkReads {
		r.evidence("a read of a job's check run: %d at %s", each.check, each.at.Format(time.RFC3339Nano))
	}
	for _, each := range facts.logReads {
		r.evidence("a read of a job's log: check run %d at %s", each.check, each.at.Format(time.RFC3339Nano))
	}
	for _, p := range facts.published {
		r.evidence("envoy_publish to %q: %s", p.topic, sessionsExcerpt(p.message))
	}
	for _, p := range facts.toArchitect {
		r.evidence("envoy_publish to the architect's role topic %s at %s: %s", facts.architectTopic, p.call.at.Format(time.RFC3339Nano), sessionsExcerpt(p.message))
	}
	for _, call := range facts.legion {
		r.evidence("legion %s to %q: %s", call.op, call.to, sessionsExcerpt(call.reason))
	}
	for _, comment := range facts.comments {
		first, _, _ := strings.Cut(comment, "\n")
		r.evidence("dispatch comment by the merger's session, first line: %s", sessionsExcerpt(first))
	}
	if len(facts.comments) == 0 {
		r.evidence("dispatch comment by the merger's session: none")
	}
	for _, command := range facts.commands {
		r.evidence("a bash or eval call: %s", sessionsExcerpt(command))
	}
	r.evidence("the origin's %s: tip %s (the old head %s, main's tip at the start %s)", facts.branch, facts.tip, facts.oldHead, facts.baseTip)
	for _, c := range facts.gained {
		first, _, _ := strings.Cut(c.message, "\n")
		r.evidence("the branch gained %s, parents %s, tree %s, conflict markers in %v: %s", c.sha, strings.Join(c.parents, " "), c.tree, c.markers, sessionsExcerpt(first))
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
