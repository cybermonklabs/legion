//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const busyLateHold = 20 * time.Second

const busyRecallHold = 20 * time.Second

const busyRecallClientBound = 30 * time.Second

const busyConfirmedWithin = 10 * time.Second

const busyOwnJobSeconds = 20

const busyOwnTurnWatch = 2*localObserveInterval + liveSettle

const relaunchFirstTaskWithin = 90 * time.Second

const relaunchReportWithin = time.Minute

const (
	relaunchDiedWords         = "ended because the process died: "
	relaunchCatchUpOpens      = "Your previous process ended because the process died: "
	relaunchSubagentWords     = "Each subagent that you started stopped with that process."
	relaunchJobWords          = "Each background job that you started stopped with that process."
	relaunchCutTaskWords      = "Your previous turn on this task was interrupted."
	relaunchNoTurnReportWords = "The daemon has no report of the background work of that turn."
	relaunchTurnGoneWords     = "So the subagents and background jobs of that turn are gone."
	endedWorkDiedCause        = "the process died: "
)

const (
	busyLateProvider       = "latepane"
	busyOwnProvider        = "ownpane"
	relaunchWorkerProvider = "workerpane"
	relaunchRootProvider   = "architectpane"
	relaunchTaskProvider   = "taskpane"
)

type busyRelaunchLive struct {
	liveAgentProof
	panes                         []*busyPane
	late, own, worker, root, task string
	home, profile                 string
	overlays                      map[claim.Token][]string
	failedAt                      string
}

type busyPane struct {
	issue    string
	title    string
	at       phase.Phase
	role     claim.Role
	provider string
	token    claim.Token
	stand    *scriptedStandin
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newBusyRelaunchLive(t)
	r.run("busy-late-turn", r.busyLateTurn)
	r.run("busy-own-turn", r.busyOwnTurn)
	r.run("newer-task", r.newerTask)
	r.run("idle-control", r.idleControl)
	r.run("relaunch-subagent-worker", r.relaunchSubagentWorker)
	r.run("relaunch-subagent-architect", r.relaunchSubagentArchitect)
	r.run("relaunch-task", r.relaunchTask)
}

func newBusyRelaunchLive(t *testing.T) *busyRelaunchLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/busy-relaunch-delivery.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/busy-relaunch-delivery.sh")
	key := func(n int) string { return fmt.Sprintf("%s-%d", proof.cfg.Project, n) }
	r := &busyRelaunchLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		late:           key(1), own: key(2), worker: key(3), root: key(4), task: key(5),
	}
	r.panes = []*busyPane{
		{issue: r.late, title: "the issue whose implementer's turn runs past the worker RPC timeout", at: phase.Implementing,
			role: claim.RoleImplementer, provider: busyLateProvider},
		{issue: r.own, title: "the issue whose tester's background job starts a turn of its own", at: phase.Testing,
			role: claim.RoleTester, provider: busyOwnProvider},
		{issue: r.worker, title: "the issue whose planner is idle, then dies with a subagent running", at: phase.Planning,
			role: claim.RolePlanner, provider: relaunchWorkerProvider},
		{issue: r.root, title: "the issue whose root architect dies with a subagent running", at: phase.Accepting,
			role: claim.RoleArchitect, provider: relaunchRootProvider},
		{issue: r.task, title: "the issue whose implementer dies in its task's turn with a background job running", at: phase.Implementing,
			role: claim.RoleImplementer, provider: relaunchTaskProvider},
	}
	for _, pane := range r.panes {
		token, err := claim.NewToken(r.project, pane.issue, pane.role)
		if err != nil {
			t.Fatal(err)
		}
		pane.token = token
	}
	if busyLateHold <= r.cfg.WorkerRPCTimeout+localObserveInterval {
		t.Fatalf("the late turn's hold (%s) must outlast the worker RPC timeout (%s) and one observation (%s)",
			busyLateHold, r.cfg.WorkerRPCTimeout, localObserveInterval)
	}
	r.cfg.AdmissionCap = len(r.panes)
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s (the pod's build, which is the fleet's pin and not this branch's fetch)",
		strings.TrimSpace(string(version)), omp)

	root := proofCheckoutRoot(t)
	r.note("the daemon, legion and both plugins are this checkout's: %s", root)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-busy-relaunch-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	for _, pane := range r.panes {
		pane.stand = newScriptedStandin(t, pane.provider)
	}
	r.writeOmpProfile()
	r.overlays = r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL = r.cfg.DaemonURL
	r.usePaneEnvoy()
	r.rt.overlays = func(token claim.Token) []string { return r.overlays[token] }

	r.seed()
	r.daemon = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	for _, pane := range r.panes {
		r.awaitReady(pane.token)
	}
	for _, pane := range r.panes {
		r.awaitQuiet(pane.token, 4*time.Minute)
		if pane.role != claim.RoleArchitect && len(pane.stand.promptsCarrying(startTask(pane.role))) == 0 {
			t.Fatalf("%s's stand-in answered no turn carrying the task its start left pending, %q", pane.token, startTask(pane.role))
		}
	}
	r.note("every pane is ready and holds nothing: each phase worker answered the task its start left pending, and the root architect owes none")
	return r
}

func (r *busyRelaunchLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.workflowTokens = &workflowTokenRecorder{}
	return o
}

func (r *busyRelaunchLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	for _, pane := range r.panes {
		r.board.show(pane.issue, "in_progress")
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		keys := make([]string, 0, len(r.panes))
		for _, pane := range r.panes {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: pane.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: pane.issue,
				Project: r.cfg.Project, Title: pane.title, Phase: pane.at, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, pane.at); err != nil {
				return err
			}
			keys = append(keys, pane.issue)
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, pane := range r.panes {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, pane.issue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", pane.issue, err)
		}
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: pane.token, Project: r.project, Tree: pane.issue, Issue: pane.issue, Role: pane.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("seeded-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the claim %s: %v", pane.token, err)
		}
		if pane.role == claim.RoleArchitect {
			continue
		}
		if err := r.st.PutDelivery(ctx, pane.token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: startTask(pane.role), Generation: 1,
			Phase: pane.at, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", pane.token, err)
		}
	}
	for _, pane := range r.panes {
		r.note("seeded %s (%s, %s) with its claim %s mid-launch", pane.issue, pane.at, pane.role, pane.token)
	}
}

func (r *busyRelaunchLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.failedAt = t, ""
		started := time.Now()
		defer func() {
			r.t = parent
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

func (r *busyRelaunchLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

func (r *busyRelaunchLive) busyLateTurn() {
	pane := r.pane(r.late)
	r.awaitQuiet(pane.token, 3*time.Minute)
	marker := "LATE-" + randomSuffix(r.t)
	task := "Say the word " + marker + " and nothing else."
	late := pane.stand.hold(promptCarrying(marker))
	defer late.let()
	sent := time.Now()
	r.deliver(pane.token, task)
	arrived := late.await(r, "the late turn's model request", 2*time.Minute)
	view := r.awaitListedConfirmed(pane.token, marker)
	r.note("the task went at +0s; its turn's model request came at +%s, and while it was held `legion claims list --json` read the task %s",
		arrived.Sub(sent).Round(100*time.Millisecond), describePending(view.Pending, marker))
	if testwait.Holds(time.Until(arrived.Add(busyLateHold)), 50*time.Millisecond, func() bool {
		published, _ := r.publishesOf(pane.token, marker, sent)
		return len(published) > 1
	}) {
		r.fails("published-once", "the late turn's task was published again while its model request was held")
	}
	ended := r.daemon.count()
	late.let()
	turnEnd := r.awaitLogFrom("the late turn's end", ended, 2*time.Minute, streamTurnEnded(pane.token))
	quiet := r.quietWithin(pane.token, 3*time.Minute)

	published, stored := r.publishesOf(pane.token, marker, sent)
	turns := pane.stand.promptsCarrying(marker)
	r.note("the turn's model request was held %s, past the %s worker RPC timeout; the task was published %d times (%d stored); %d turns carried it, at %v; the late turn ended at +%s",
		busyLateHold, r.cfg.WorkerRPCTimeout, len(published), len(stored), len(turns), requestTimes(turns, sent),
		turnEnd.at.Sub(sent).Round(100*time.Millisecond))
	if view.Pending == nil || view.Pending.ConfirmedAt == nil || !strings.Contains(view.Pending.Task, marker) {
		r.fails("confirmed-in-turn", "while the late turn ran the claim listing read the task %s, and that turn is the task's own",
			describePending(view.Pending, marker))
	}
	if len(published) != 1 || len(stored) != 1 {
		r.fails("published-once", "the task was published %d times, %d of them stored for the session, want one publish: %+v",
			len(published), len(stored), published)
	}
	if len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the task, want the late one alone: %v", len(turns), requestTimes(turns, sent))
	}
	if !quiet {
		r.fails("retired", "within %s of the late turn's end the claim never stood ready or idle with no task for %s; it holds %s",
			3*time.Minute, liveSettle, describePending(r.claim(pane.token).Pending, marker))
	}
	r.note("one turn carried the task; it ended at +%s, the claim retired the task at that turn's end and has been published nothing since",
		turnEnd.at.Sub(sent).Round(100*time.Millisecond))
}

func (r *busyRelaunchLive) busyOwnTurn() {
	pane := r.pane(r.own)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)
	starts, done := "ASYNC-START-"+suffix, "OWN-TURN-"+suffix
	pane.stand.callTool(promptCarrying(starts), "bash", map[string]any{
		"command": fmt.Sprintf("sleep %d; echo %s", busyOwnJobSeconds, done), "async": true,
	})
	own := pane.stand.hold(promptCarrying(done))
	started := time.Now()
	r.deliver(pane.token, "Start the background job. "+starts)
	r.awaitQuiet(pane.token, 2*time.Minute)
	r.note("the task that starts `sleep %d` as an async bash job was answered and retired at +%s",
		busyOwnJobSeconds, time.Since(started).Round(100*time.Millisecond))
	arrived := own.await(r, "the turn the job's result starts", time.Duration(busyOwnJobSeconds)*time.Second+time.Minute)
	r.note("the job's result started a turn of Oh My Pi's own at +%s, held at its model request",
		arrived.Sub(started).Round(100*time.Millisecond))

	marker := "AFTER-OWN-" + suffix
	queued := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	time.Sleep(busyOwnTurnWatch)
	ended := r.daemon.count()
	released := time.Now()
	own.let()
	turnEnd := r.awaitLogFrom("the turn of the agent's own to end", ended, 2*time.Minute, streamTurnEnded(pane.token))
	quiet := r.quietWithin(pane.token, 3*time.Minute)

	published, stored := r.publishesOf(pane.token, marker, queued)
	turns := pane.stand.promptsCarrying(marker)
	r.note("the task queued in that turn was published %d times (%d stored) over the %s the turn was held; %d requests carried it, at %v, after the held request was let go at +%s; a turn ended at +%s",
		len(published), len(stored), busyOwnTurnWatch, len(turns), requestTimes(turns, queued),
		released.Sub(queued).Round(100*time.Millisecond), turnEnd.at.Sub(queued).Round(100*time.Millisecond))
	if len(published) != 1 || len(stored) != 1 {
		r.fails("published-once", "the task queued in the turn of the agent's own was published %d times, %d of them stored for the session, want one publish: %+v",
			len(published), len(stored), published)
	}
	if len(turns) != 1 {
		r.fails("one-turn", "%d requests carried the task, want one: %v", len(turns), requestTimes(turns, queued))
	}
	if !quiet {
		r.fails("retired", "within %s of the turn's end the claim never stood ready or idle with no task for %s; it holds %s",
			3*time.Minute, liveSettle, describePending(r.claim(pane.token).Pending, marker))
	}
}

func (r *busyRelaunchLive) newerTask() {
	pane := r.pane(r.late)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)
	marker, newer := "LATER-"+suffix, "NEWER-"+suffix
	late := pane.stand.hold(promptCarrying(marker))
	defer late.let()
	sent := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	arrived := late.await(r, "the late turn's model request", 2*time.Minute)
	taken := r.awaitListedConfirmed(pane.token, marker)
	out, err := r.legionClaimsTry("deliver", "--claim", string(pane.token), "--task", "Say the word "+newer+" and nothing else.")
	r.note("the late turn's model request came at +%s with its task %s; `legion claims deliver` of a newer task while it was held answered %v:\n%s",
		arrived.Sub(sent).Round(100*time.Millisecond), describePending(taken.Pending, marker), err, indentOutput(out))
	if err == nil && !strings.Contains(out, "already pending") {
		r.await("the newer task's stored Envoy publication while the late turn runs", busyLateHold, func() bool {
			_, stored := r.publishesOf(pane.token, newer, sent)
			return len(stored) > 0
		})
	}
	released := time.Now()
	late.let()

	if err != nil || strings.Contains(out, "already pending") {
		r.fails("accepted", "the newer task was refused while the late turn ran (%v): %s", err, out)
	}
	var turns []seenRequest
	r.await("the newer task's request", 2*time.Minute, func() bool {
		turns = pane.stand.promptsCarrying(newer)
		return len(turns) > 0
	})
	r.awaitQuiet(pane.token, 3*time.Minute)
	turns = pane.stand.promptsCarrying(newer)
	_, stored := r.publishesOf(pane.token, newer, sent)
	if taken.Pending == nil || len(stored) == 0 || stored[0].Replaces != taken.Pending.ID {
		r.fails("replaces", "the newer task's publishes %+v do not name the task the late turn took, %s, as the one it replaces",
			stored, describePending(taken.Pending, marker))
	}
	if len(turns) != 1 {
		r.fails("one-turn", "%d requests carried the newer task, want one: %v", len(turns), requestTimes(turns, sent))
	}
	if lates := pane.stand.promptsCarrying(marker); len(lates) != 1 {
		r.fails("one-turn", "%d requests carried the task the late turn took, want that turn's alone: %v", len(lates), requestTimes(lates, sent))
	}
	r.note("the newer task was published naming %s as the task it replaces, read once, at +%s, after the late turn's request was let go at +%s, and the claim holds nothing now",
		stored[0].Replaces, turns[0].at.Sub(sent).Round(100*time.Millisecond), released.Sub(sent).Round(100*time.Millisecond))
}

func (r *busyRelaunchLive) idleControl() {
	pane := r.pane(r.worker)
	r.awaitQuiet(pane.token, 3*time.Minute)
	marker := "IDLE-" + randomSuffix(r.t)
	sent := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	var turns []seenRequest
	r.await("the idle worker's turn of the task", time.Minute, func() bool {
		turns = pane.stand.promptsCarrying(marker)
		return len(turns) > 0
	})
	r.awaitQuiet(pane.token, 2*time.Minute)
	if waited := turns[0].at.Sub(sent); waited >= r.cfg.WorkerRPCTimeout {
		r.fails("at-once", "the idle worker's turn of the task began %s after the deliver, past the %s worker RPC timeout",
			waited.Round(100*time.Millisecond), r.cfg.WorkerRPCTimeout)
	}
	if published, stored := r.publishesOf(pane.token, marker, sent); len(published) != 1 || len(stored) != 1 {
		r.fails("published-once", "the task was published %d times, %d of them stored for the session, want one publish: %+v",
			len(published), len(stored), published)
	}
	if turns = pane.stand.promptsCarrying(marker); len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the task, want one: %v", len(turns), requestTimes(turns, sent))
	}
	r.note("the idle worker's turn of the task began %s after the deliver, inside the %s worker RPC timeout, with one publish",
		turns[0].at.Sub(sent).Round(10*time.Millisecond), r.cfg.WorkerRPCTimeout)
}

func (r *busyRelaunchLive) relaunchSubagentWorker() {
	pane := r.pane(r.worker)
	r.awaitQuiet(pane.token, 3*time.Minute)
	r.startsASubagent(pane, "SUBAGENT-WORKER-"+randomSuffix(r.t))
	killed, ready := r.killAndRelaunch(pane)
	taken := r.firstTaskAfter(pane, killed, ready)
	r.holdsTheSentence(taken, relaunchDiedWords, relaunchSubagentWords)
	r.note("the first task the relaunched process took, %s after the death, reads:\n%s",
		taken.at.Sub(killed).Round(100*time.Millisecond), indentOutput(strings.Join(taken.prompt, "\n\n")))
	ended := r.claimRowHolds(pane.token, func(e endedWorkRow) bool {
		return slices.Contains(e.Kinds, "subagent") && !e.Turn && e.Reported
	})
	r.note("the claim row records %s", ended.describe())
}

func (r *busyRelaunchLive) relaunchSubagentArchitect() {
	pane := r.pane(r.root)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)

	told := len(r.architectNotices(pane.issue, "catch-up"))
	r.startsASubagent(pane, "SUBAGENT-ROOT-"+suffix)
	killed, ready := r.killAndRelaunch(pane)
	taken := r.firstTaskAfter(pane, killed, ready)
	r.holdsTheSentence(taken, relaunchDiedWords, relaunchSubagentWords)
	r.note("holding no task: the first task the relaunched process took, %s after the death, reads:\n%s",
		taken.at.Sub(killed).Round(100*time.Millisecond), indentOutput(strings.Join(taken.prompt, "\n\n")))
	r.catchUpOpensWithTheSentence(pane, told)
	ended := r.claimRowHolds(pane.token, func(e endedWorkRow) bool {
		return slices.Contains(e.Kinds, "subagent") && !e.TaskTurn && e.Reported
	})
	r.note("the claim row records %s", ended.describe())

	r.awaitQuiet(pane.token, 3*time.Minute)
	r.startsASubagent(pane, "SUBAGENT-AGAIN-"+suffix)
	held := "HELD-TASK-" + suffix
	turn := pane.stand.hold(promptCarrying(held))
	r.deliver(pane.token, "Wait for the scratch check, then say the word "+held+".")
	turn.await(r, "the architect's turn of the task it holds", time.Minute)
	r.awaitReported(pane.token, "subagent")
	told = len(r.architectNotices(pane.issue, "catch-up"))
	killed, ready = r.killAndRelaunch(pane)
	taken = r.firstTaskAfter(pane, killed, ready)
	r.holdsTheSentence(taken, relaunchCutTaskWords, relaunchDiedWords, relaunchSubagentWords,
		relaunchNoTurnReportWords, relaunchTurnGoneWords, held)
	r.note("holding a task in its turn: the first task the relaunched process took, %s after the death, reads:\n%s",
		taken.at.Sub(killed).Round(100*time.Millisecond), indentOutput(strings.Join(taken.prompt, "\n\n")))
	r.catchUpOpensWithTheSentence(pane, told)
	ended = r.claimRowHolds(pane.token, func(e endedWorkRow) bool {
		return slices.Contains(e.Kinds, "subagent") && e.Turn && e.TaskTurn && !e.Reported
	})
	r.note("the claim row records %s", ended.describe())
}

func (r *busyRelaunchLive) relaunchTask() {
	pane := r.pane(r.task)
	r.awaitQuiet(pane.token, 3*time.Minute)
	marker := "ASYNC-TASK-" + randomSuffix(r.t)
	pane.stand.callTool(promptCarrying(marker), "bash", map[string]any{"command": "sleep 600", "async": true})
	turn := pane.stand.hold(turnContinuing(marker))
	r.deliver(pane.token, "Run the long check in the background, then report on it. "+marker)
	turn.await(r, "the task's turn after its job was backgrounded", 2*time.Minute)
	r.awaitReported(pane.token, "async-job")
	killed, ready := r.killAndRelaunch(pane)
	ended := r.claimRowHolds(pane.token, func(e endedWorkRow) bool {
		return slices.Contains(e.Kinds, "async-job") && e.Turn && e.TaskTurn && e.Reported
	})
	r.note("the claim row records %s", ended.describe())
	taken := r.firstTaskAfter(pane, killed, ready)
	r.holdsTheSentence(taken, relaunchCutTaskWords, relaunchDiedWords, relaunchJobWords, marker)
	r.note("the first task the relaunched process took, %s after the death, is the task behind the sentence:\n%s",
		taken.at.Sub(killed).Round(100*time.Millisecond), indentOutput(strings.Join(taken.prompt, "\n\n")))
}

func (r *busyRelaunchLive) pane(issue string) *busyPane {
	r.t.Helper()
	for _, pane := range r.panes {
		if pane.issue == issue {
			return pane
		}
	}
	r.t.Fatalf("this proof drives no pane for %s", issue)
	return nil
}

func (r *busyRelaunchLive) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		r.t.Fatalf("deliver %q to %s = %d %s, want 200", task, token, status, body)
	}
}

func (r *busyRelaunchLive) publishesOf(token claim.Token, marker string, since time.Time) (published, stored []paneTask) {
	r.t.Helper()
	session := r.claim(token).Session
	for _, task := range r.envoy.tasksTo(token) {
		if task.At.Before(since) || !strings.Contains(task.Message, marker) {
			continue
		}
		published = append(published, task)
		if task.Status == http.StatusOK && task.EventID != "" && task.Holder == session {
			stored = append(stored, task)
		}
	}
	return published, stored
}

func (r *busyRelaunchLive) awaitQuiet(token claim.Token, within time.Duration) {
	r.t.Helper()
	if !r.quietWithin(token, within) {
		r.t.Fatalf("timed out after %s waiting for %s to hold no task and run no turn", within, token)
	}
}

func (r *busyRelaunchLive) quietWithin(token claim.Token, within time.Duration) bool {
	r.t.Helper()
	deadline := time.Now().Add(within)
	var since time.Time
	for {
		held := r.claim(token)
		if claimHeldIn(held, supervise.StateFailed, nil) {
			r.t.Fatalf("%s failed; its workers' output is under %s", token, r.rt.paneLogs)
		}
		switch {
		case held.Pending != nil || !(claimHeldIn(held, supervise.StateReady, nil) || claimHeldIn(held, supervise.StateIdle, nil)):
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= liveSettle:
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *busyRelaunchLive) startsASubagent(pane *busyPane, marker string) {
	r.t.Helper()
	pane.stand.callTool(promptCarrying(marker), "task", subagentCall(marker))
	subagent := pane.stand.hold(func(seen seenRequest) bool { return seen.subagent })
	r.deliver(pane.token, "Start a subagent for the scratch check. "+marker)
	subagent.await(r, "the subagent's own model request", 2*time.Minute)
	r.awaitQuiet(pane.token, 2*time.Minute)
	r.awaitReported(pane.token, "subagent")
	r.note("%s's turn started a task subagent and ended; the claim holds no task, and the subagent's own model request is held",
		pane.token)
}

func (r *busyRelaunchLive) awaitReported(token claim.Token, kind string) {
	r.t.Helper()
	var kinds string
	r.await(fmt.Sprintf("%s's activity report to name %s", token, kind), relaunchReportWithin, func() bool {
		if err := r.st.Pool().QueryRow(context.Background(),
			"select activity_kinds from claims where token = $1", string(token)).Scan(&kinds); err != nil {
			r.t.Fatalf("read %s's activity report: %v", token, err)
		}
		return slices.Contains(strings.Split(kinds, ","), kind)
	})
	r.note("the claim row's activity report of this launch names %q", kinds)
}

func (r *busyRelaunchLive) killAndRelaunch(pane *busyPane) (killed, ready time.Time) {
	r.t.Helper()
	was := r.claim(pane.token)
	r.rt.mu.Lock()
	running, ok := r.rt.panes[pane.token]
	r.rt.mu.Unlock()
	if !ok {
		r.t.Fatalf("the runtime runs no process for %s", pane.token)
	}
	killed = time.Now()
	if err := syscall.Kill(-running.pid, syscall.SIGKILL); err != nil {
		r.t.Fatalf("kill %s's process group %d: %v", pane.token, running.pid, err)
	}
	if !waitGone(running, localStopGrace) {
		r.t.Fatalf("%s's process %d did not end after SIGKILL", pane.token, running.pid)
	}
	var now api.OperatorClaim
	r.await(string(pane.token)+" to be relaunched and report ready", paneReady, func() bool {
		now = r.claim(pane.token)
		if claimHeldIn(now, supervise.StateFailed, nil) {
			r.t.Fatalf("%s failed after its process was killed; its workers' output is under %s", pane.token, r.rt.paneLogs)
		}
		return now.Generation > was.Generation && (claimHeldIn(now, supervise.StateReady, nil) ||
			claimHeldIn(now, supervise.StateIdle, nil) || claimHeldIn(now, supervise.StateWorking, nil))
	})
	ready = time.Now()
	r.note("killed %s's process group %d (generation %d); the daemon relaunched it as generation %d, ready %s later",
		pane.token, running.pid, was.Generation, now.Generation, ready.Sub(killed).Round(100*time.Millisecond))
	return killed, ready
}

func (r *busyRelaunchLive) firstTaskAfter(pane *busyPane, killed, ready time.Time) seenRequest {
	r.t.Helper()
	deadline := ready.Add(relaunchFirstTaskWithin)
	for {
		if taken, ok := pane.stand.firstPromptAfter(killed); ok {
			return taken
		}
		if time.Now().After(deadline) {
			r.fails("sentence", "the relaunched process of %s took no task in the %s after its ready", pane.token, relaunchFirstTaskWithin)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *busyRelaunchLive) holdsTheSentence(taken seenRequest, words ...string) {
	r.t.Helper()
	for _, said := range words {
		if !taken.prompt.carries(said) {
			r.fails("sentence", "the first task the relaunched process took does not say %q; it reads:\n%s", said, indentOutput(strings.Join(taken.prompt, "\n\n")))
		}
	}
}

func (r *busyRelaunchLive) catchUpOpensWithTheSentence(pane *busyPane, told int) {
	r.t.Helper()
	var notices []listenerPublish
	r.await(pane.issue+"'s architect's catch-up for the relaunched process", time.Minute, func() bool {
		notices = r.architectNotices(pane.issue, "catch-up")
		return len(notices) > told
	})
	reason := notices[len(notices)-1].Payload
	if !strings.HasPrefix(reason, relaunchCatchUpOpens) || !strings.Contains(reason, relaunchSubagentWords) {
		r.fails("catch-up", "the catch-up published at the relaunched process's ready does not open with the sentence naming the subagent; it reads:\n%s",
			indentOutput(reason))
	}
	r.note("the catch-up published at the relaunched process's ready opens with the sentence:\n%s", indentOutput(firstParagraph(reason)))
}

func (r *busyRelaunchLive) claimRowHolds(token claim.Token, want func(endedWorkRow) bool) endedWorkRow {
	r.t.Helper()
	ended, err := readEndedWork(r.st, token)
	if err != nil {
		r.fails("claim-row", "read %s's ended_work: %v", token, err)
	}
	if !strings.HasPrefix(ended.Cause, endedWorkDiedCause) || !want(ended) {
		r.fails("claim-row", "%s's row records %s", token, ended.describe())
	}
	return ended
}

func (r *busyRelaunchLive) awaitListedConfirmed(token claim.Token, marker string) api.OperatorClaim {
	r.t.Helper()
	deadline := time.Now().Add(busyConfirmedWithin)
	for {
		var list api.OperatorClaims
		out := r.legionClaims("list", "--json")
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			r.t.Fatalf("decode `legion claims list --json` %s: %v", out, err)
		}
		var held api.OperatorClaim
		for _, listed := range list.Claims {
			if listed.Token == token {
				held = listed
			}
		}
		if p := held.Pending; (p != nil && p.ConfirmedAt != nil && strings.Contains(p.Task, marker)) || time.Now().After(deadline) {
			return held
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func streamTurnEnded(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		_, reported := record.Attrs["sequence"]
		return record.Message == "supervise: a turn ended" && record.Attrs["claim"] == string(token) && !reported
	}
}

func describePending(p *api.DeliveryView, marker string) string {
	switch {
	case p == nil:
		return "absent (the claim holds no task)"
	case !strings.Contains(p.Task, marker):
		return fmt.Sprintf("%s, another task than this step's (%q)", p.ID, p.Task)
	case p.ConfirmedAt == nil:
		return fmt.Sprintf("%s unconfirmed", p.ID)
	}
	return fmt.Sprintf("%s confirmed at %s", p.ID, p.ConfirmedAt.Format(time.RFC3339Nano))
}

func requestTimes(requests []seenRequest, start time.Time) []string {
	times := make([]string, 0, len(requests))
	for _, seen := range requests {
		times = append(times, "+"+seen.at.Sub(start).Round(100*time.Millisecond).String())
	}
	return times
}

func firstParagraph(text string) string {
	paragraph, _, _ := strings.Cut(text, "\n\n")
	return paragraph
}

type endedWorkRow struct {
	At         time.Time `json:"at"`
	Cause      string    `json:"cause"`
	Generation uint64    `json:"generation"`
	Turn       bool      `json:"turn"`
	TaskTurn   bool      `json:"taskTurn"`
	Background bool      `json:"background"`
	Kinds      []string  `json:"kinds"`
	Reported   bool      `json:"reported"`
	Told       bool      `json:"told"`
}

func (e endedWorkRow) describe() string {
	return fmt.Sprintf("cause %q, launch %d, turn %t, task's turn %t, background %t, kinds %v, reported %t, told %t",
		e.Cause, e.Generation, e.Turn, e.TaskTurn, e.Background, e.Kinds, e.Reported, e.Told)
}

func readEndedWork(st *store.Store, token claim.Token) (endedWorkRow, error) {
	var raw *string
	if err := st.Pool().QueryRow(context.Background(),
		"select ended_work::text from claims where token = $1", string(token)).Scan(&raw); err != nil {
		return endedWorkRow{}, err
	}
	var ended endedWorkRow
	if raw == nil {
		return ended, nil
	}
	if err := json.Unmarshal([]byte(*raw), &ended); err != nil {
		return endedWorkRow{}, fmt.Errorf("decode %s: %w", *raw, err)
	}
	return ended, nil
}

func (r *busyRelaunchLive) writeOmpProfile() {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/busy_relaunch_live_test.go.\nproviders:\n")
	for _, pane := range r.panes {
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			pane.provider, pane.stand.url, pane.provider+standinModelID, pane.provider)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(pane.provider))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/busy_relaunch_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			"startup:\n  setupWizard: false\n")
}

func (r *busyRelaunchLive) writeOverlays(work string) map[claim.Token][]string {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator,
		"# The operator's pane overlay (runtime.tmux.pi_config_files), which every pane names first.\nretry:\n  enabled: false\n")
	overlays := map[claim.Token][]string{}
	for _, pane := range r.panes {
		role := filepath.Join(dir, pane.provider+".yml")
		writeRoleOverlay(t, role, standinModel(pane.provider))
		overlays[pane.token] = []string{operator, role}
	}
	return overlays
}

func subagentCall(marker string) map[string]any {
	return map[string]any{
		"context": subagentContext(marker),
		"tasks": []map[string]any{{
			"name": "DeepWorker", "agent": "deep-worker",
			"task":          "Run the scratch check in the workspace and report what it printed.",
			"solutionSpace": "one check: the command is given",
		}},
	}
}

func subagentContext(marker string) string {
	return "The scratch check of this proof, " + marker + "."
}

type scriptedStandin struct {
	*paneStandin

	mu               sync.Mutex
	subagentContexts []string
	rules            []*standinRule
	seen             []seenRequest
	stopped          chan struct{}
}

type standinRule struct {
	match func(seenRequest) bool
	spent bool
	call  *toolCall
	hold  *heldRequest
}

type toolCall struct {
	name  string
	input map[string]any
}

func newScriptedStandin(t *testing.T, name string) *scriptedStandin {
	t.Helper()
	s := &scriptedStandin{paneStandin: &paneStandin{modelStandin: &modelStandin{name: name}}, stopped: make(chan struct{})}
	s.serve(t, s)
	t.Cleanup(func() { close(s.stopped) })
	return s
}

func (s *scriptedStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		s.paneStandin.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	at := time.Now()
	s.mu.Lock()
	seen := readStandinRequest(body, at, s.subagentContexts)
	rule := s.ruleFor(seen)
	seen.conversation = ""
	s.seen = append(s.seen, seen)
	id := fmt.Sprintf("toolu_%s_%d", s.name, len(s.seen))
	s.mu.Unlock()
	if rule != nil && rule.hold != nil && !rule.hold.take(req.Context(), s.stopped) {
		return
	}
	if rule != nil && rule.call != nil {
		streamAnthropicToolUse(w, s.name, id, rule.call.name, rule.call.input)
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	s.paneStandin.ServeHTTP(w, req)
}

func (s *scriptedStandin) ruleFor(seen seenRequest) *standinRule {
	if seen.side {
		return nil
	}
	for _, rule := range s.rules {
		if rule.spent || !rule.match(seen) {
			continue
		}
		rule.spent = true
		return rule
	}
	return nil
}

func (s *scriptedStandin) callTool(match func(seenRequest) bool, name string, input map[string]any) {
	called := map[string]any{"i": "Running the proof's step"}
	maps.Copy(called, input)
	s.mu.Lock()
	defer s.mu.Unlock()
	if context, ok := input["context"].(string); name == "task" && ok {
		s.subagentContexts = append(s.subagentContexts, context)
	}
	s.rules = append(s.rules, &standinRule{match: match, call: &toolCall{name: name, input: called}})
}

func (s *scriptedStandin) hold(match func(seenRequest) bool) *heldRequest {
	held := &heldRequest{arrived: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, &standinRule{match: match, hold: held})
	return held
}

func (s *scriptedStandin) promptsCarrying(marker string) []seenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var carrying []seenRequest
	matches := promptCarrying(marker)
	for _, seen := range s.seen {
		if matches(seen) {
			carrying = append(carrying, seen)
		}
	}
	return carrying
}

func (s *scriptedStandin) firstPromptAfter(at time.Time) (seenRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, seen := range s.seen {
		if seen.at.After(at) && len(seen.prompt) > 0 && !seen.side && !seen.subagent {
			return seen, true
		}
	}
	return seenRequest{}, false
}

type heldRequest struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
	at      time.Time
}

func (h *heldRequest) take(asked context.Context, stopped <-chan struct{}) bool {
	h.at = time.Now()
	close(h.arrived)
	select {
	case <-h.release:
		return true
	case <-stopped:
		return true
	case <-asked.Done():
		return false
	}
}

func (h *heldRequest) await(r *busyRelaunchLive, what string, within time.Duration) time.Time {
	r.t.Helper()
	select {
	case <-h.arrived:
		return h.at
	case <-time.After(within):
		r.t.Fatalf("timed out after %s waiting for %s", within, what)
		return time.Time{}
	}
}

func (h *heldRequest) let() {
	h.once.Do(func() { close(h.release) })
}

type standinIdentityCase struct {
	name     string
	system   json.RawMessage
	messages []map[string]any
	child    bool
}

const standinIdentityPhase = "Phase: implementing."

func standinIdentityCases(t *testing.T, marker string) []standinIdentityCase {
	t.Helper()
	context := subagentCall(marker)["context"].(string)
	parent := "⁂ Role\n## Principles\nWork on the assigned step.\n⁂ Tools\nUse the offered tools.\n"
	user := func(text string) map[string]any { return map[string]any{"role": "user", "content": text} }
	var cases []standinIdentityCase
	for _, shape := range []string{"string", "text-blocks"} {
		system := func(text string) json.RawMessage {
			t.Helper()
			var content any = text
			if shape == "text-blocks" {
				content = []map[string]any{
					{"type": "text", "text": "A preceding system block."},
					{"type": "text", "text": text},
					{"type": "text", "text": "A following system block."},
				}
			}
			encoded, err := json.Marshal(content)
			if err != nil {
				t.Fatal(err)
			}
			return bytes.ReplaceAll(encoded, []byte("T"), []byte(`\u0054`))
		}
		for _, row := range []struct {
			name     string
			system   string
			messages []map[string]any
			child    bool
		}{
			{name: "parent-principles", system: parent, messages: []map[string]any{user(standinIdentityPhase)}},
			{name: "parent-user-marker", system: parent, messages: []map[string]any{user(standinIdentityPhase + " " + marker)}},
			{name: "parent-user-context", system: parent, messages: []map[string]any{user(standinIdentityPhase + " " + context)}},
			{name: "parent-tool-history", system: parent, messages: []map[string]any{
				user(standinIdentityPhase),
				{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": "spawn", "name": "task", "input": subagentCall(marker)}}},
				{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": "spawn", "content": context}}},
				{"role": "assistant", "content": "The scratch check was reported."},
				user(standinIdentityPhase),
			}},
			{name: "system-marker-only", system: parent + marker, messages: []map[string]any{user(standinIdentityPhase)}},
			{name: "system-other-context", system: parent + subagentCall(marker + "-other")["context"].(string), messages: []map[string]any{user(standinIdentityPhase)}},
			{name: "child-context", system: parent + context + "\n\"quoted\" \\ path\n", messages: []map[string]any{user("Run the scratch check and report what it printed.")}, child: true},
		} {
			cases = append(cases, standinIdentityCase{
				name: shape + "/" + row.name, system: system(row.system), messages: row.messages, child: row.child,
			})
		}
	}
	return cases
}

func standinIdentityBody(t *testing.T, system any, messages []map[string]any) []byte {
	t.Helper()
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]any{
		"model": "identity-model", "system": system, "messages": messages, "stream": true, "max_tokens": 1024,
		"tools": []map[string]any{{"name": "bash"}, {"name": "task"}, {"name": "legion"}},
	}); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func TestScriptedStandinIdentifiesOnlyIssuedSystemContexts(t *testing.T) {
	t.Parallel()
	marker := `SUBAGENT-WORKER-"quoted"\path`
	for _, row := range standinIdentityCases(t, marker) {
		t.Run(row.name, func(t *testing.T) {
			stand := newScriptedStandin(t, "identity")
			stand.callTool(promptCarrying("IDENTITY-START"), "task", subagentCall(marker))
			stand.callTool(func(seen seenRequest) bool { return seen.subagent }, "child-check", map[string]any{"command": "true"})
			stand.callTool(promptCarrying(standinIdentityPhase), "bash", map[string]any{"command": "true"})
			response := httptest.NewRecorder()
			stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages",
				bytes.NewReader(standinIdentityBody(t, row.system, row.messages))))
			want := `"name":"bash"`
			if row.child {
				want = `"name":"child-check"`
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
				t.Fatalf("child %t: got HTTP %d %s, want %s", row.child, response.Code, response.Body.String(), want)
			}
		})
	}
}

func TestScriptedStandinRetainsEachIssuedSubagentContext(t *testing.T) {
	t.Parallel()
	stand := newScriptedStandin(t, "identity")
	markers := []string{"SUBAGENT-WORKER-one", "SUBAGENT-ROOT-two", "SUBAGENT-AGAIN-two"}
	for _, marker := range markers {
		stand.callTool(promptCarrying(marker), "task", subagentCall(marker))
		response := httptest.NewRecorder()
		stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(standinIdentityBody(t,
			"⁂ Role\n## Principles\nWork on the assigned step.", []map[string]any{{"role": "user", "content": marker}}))))
		if !strings.Contains(response.Body.String(), `"name":"task"`) {
			t.Fatalf("%s did not emit its task call: %s", marker, response.Body.String())
		}
	}
	for _, marker := range markers {
		stand.callTool(func(seen seenRequest) bool { return seen.subagent }, "child-check", map[string]any{"command": "true"})
		response := httptest.NewRecorder()
		stand.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(standinIdentityBody(t,
			subagentCall(marker)["context"], []map[string]any{{"role": "user", "content": "Run the scratch check."}}))))
		if !strings.Contains(response.Body.String(), `"name":"child-check"`) {
			t.Fatalf("%s lost its issued context: %s", marker, response.Body.String())
		}
	}
}

type hindsightStandin struct {
	url string

	mu      sync.Mutex
	hold    time.Duration
	holdFor string
	recalls []hindsightRecall
}

type hindsightRecall struct {
	query    string
	at       time.Time
	held     time.Duration
	answered time.Time
	ended    time.Time
}

func (h hindsightRecall) describe(asked bool) string {
	switch {
	case !asked:
		return "no recall carrying the task"
	case h.answered.IsZero() && h.ended.IsZero():
		return fmt.Sprintf("a recall armed to be held %s, still held", h.held)
	case h.answered.IsZero():
		return fmt.Sprintf("a recall armed to be held %s, which the client gave up on %s after it came, at %s",
			h.held, h.ended.Sub(h.at).Round(100*time.Millisecond), h.ended.Format(time.RFC3339Nano))
	}
	return fmt.Sprintf("a recall armed to be held %s, answered %s after it came, at %s",
		h.held, h.answered.Sub(h.at).Round(100*time.Millisecond), h.answered.Format(time.RFC3339Nano))
}

func newHindsightStandin(t *testing.T) *hindsightStandin {
	t.Helper()
	h := &hindsightStandin{}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	h.url = server.URL
	return h
}

func (h *hindsightStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/memories/recall") {
		_, _ = io.WriteString(w, `{"items":[],"results":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var asked struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(body, &asked)
	h.mu.Lock()
	var held time.Duration
	if h.holdFor != "" && strings.Contains(asked.Query, h.holdFor) {
		held, h.hold, h.holdFor = h.hold, 0, ""
	}
	index := len(h.recalls)
	h.recalls = append(h.recalls, hindsightRecall{query: asked.Query, at: time.Now(), held: held})
	h.mu.Unlock()
	if held > 0 {
		select {
		case <-time.After(held):
		case <-req.Context().Done():
			h.mu.Lock()
			h.recalls[index].ended = time.Now()
			h.mu.Unlock()
			return
		}
	}
	h.mu.Lock()
	h.recalls[index].answered = time.Now()
	h.recalls[index].ended = h.recalls[index].answered
	h.mu.Unlock()
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"detail":"this stand-in keeps no memories"}`)
}

func (h *hindsightStandin) holdNext(marker string, held time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hold, h.holdFor = held, marker
}

func (h *hindsightStandin) recallCarrying(marker string) (hindsightRecall, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, recall := range h.recalls {
		if strings.Contains(recall.query, marker) {
			return recall, true
		}
	}
	return hindsightRecall{}, false
}
