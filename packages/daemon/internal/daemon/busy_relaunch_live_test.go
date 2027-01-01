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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

const busyRecallHold = 20 * time.Second

const busyRecallClientBound = 30 * time.Second

const busyConfirmedWithin = 10 * time.Second

const busyOwnJobSeconds = 20

const busyOwnTurnWatch = 2*localObserveInterval + liveSettle

const relaunchFirstPromptWithin = 90 * time.Second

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
	home, profile, held           string
	overlays                      map[claim.Token][]string
	hindsight                     *hindsightStandin
	failedAt                      string
}

const promptFilter = `import os, sys, threading, time
held, out, lock, aborts = sys.argv[1], sys.stdout.buffer, threading.Lock(), None
def path(name):
    return os.path.join(held, name)
def take(name):
    while not os.path.exists(path(name)):
        time.sleep(0.02)
    os.remove(path(name))
def write(line):
    with lock:
        out.write(line)
        out.flush()
def relay_aborts():
    while True:
        take("abort")
        write(b'{"id":"a-person","type":"abort"}\n')
for line in sys.stdin.buffer:
    if b'"type":"prompt"' in line and os.path.exists(path("armed")):
        os.rename(path("armed"), path("held"))
        take("let")
        os.remove(path("held"))
        if aborts is None:
            aborts = threading.Thread(target=relay_aborts, daemon=True)
            aborts.start()
    write(line)
`

func writePromptFilter(t *testing.T, work, held, omp string) string {
	t.Helper()
	if err := os.MkdirAll(held, 0o700); err != nil {
		t.Fatal(err)
	}
	filter, wrapper := filepath.Join(work, "prompt-filter.py"), filepath.Join(work, "omp-behind-filter")
	writeProofFile(t, filter, promptFilter)
	writeProofFile(t, wrapper, fmt.Sprintf("#!/usr/bin/env bash\nexec 3<&0\nexec %q \"$@\" < <(exec python3 -I %q %q <&3)\n", omp, filter, held))
	if err := os.Chmod(wrapper, 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

type busyPane struct {
	issue    string
	title    string
	at       phase.Phase
	role     claim.Role
	provider string
	recalls  bool
	token    claim.Token
	stand    *scriptedStandin
}

// A whole run took 235 s in a Legion worker pod (omp/19.4.8) with a warm Go build cache, the
// steps 222 s of them, and the first build of the driver 135 s: five panes start Oh My Pi and four
// relaunches start it again, and the waits are two held recalls of 20 s, a 20 s background job,
// two prompts held 12 s each and those four relaunches of about five seconds each.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newBusyRelaunchLive(t)
	r.run("busy-late-turn", r.busyLateTurn)
	r.run("busy-own-turn", r.busyOwnTurn)
	r.run("prompt-in-own-run", func() { r.promptInOwnRun(false) })
	r.run("abort-drops-prompt", func() { r.promptInOwnRun(true) })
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
		{issue: r.late, title: "the issue whose implementer's turns wait on a held memory recall", at: phase.Implementing,
			role: claim.RoleImplementer, provider: busyLateProvider, recalls: true},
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
	if busyRecallHold <= r.cfg.WorkerRPCTimeout+localObserveInterval || busyRecallHold >= busyRecallClientBound {
		t.Fatalf("the held recall (%s) must outlast the daemon's wait for a turn (%s) and one observation (%s), and stay under Oh My Pi's own bound on a recall (%s)",
			busyRecallHold, r.cfg.WorkerRPCTimeout, localObserveInterval, busyRecallClientBound)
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
	r.hindsight = newHindsightStandin(t)
	for _, pane := range r.panes {
		pane.stand = newScriptedStandin(t, pane.provider)
	}
	r.writeOmpProfile()
	r.overlays = r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.overlays = func(token claim.Token) []string { return r.overlays[token] }
	r.held = filepath.Join(work, "held")
	r.rt.omp = writePromptFilter(t, work, r.held, omp)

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
	r.hindsight.holdNext(marker, busyRecallHold)
	late := pane.stand.hold(promptCarrying(marker))
	from := r.daemon.count()
	sent := time.Now()
	r.deliver(pane.token, task)
	arrived := late.await(r, "the late turn's model request", busyRecallHold+2*time.Minute)
	view := r.awaitListedConfirmed(pane.token, marker)
	r.note("the task went at +0s; its turn's model request came at +%s, and while it was held `legion claims list --json` read the task %s",
		arrived.Sub(sent).Round(100*time.Millisecond), describePending(view.Pending, marker))
	ended := r.daemon.count()
	late.let()
	turnEnd := r.awaitLogFrom("the late turn's end", ended, 2*time.Minute, streamTurnEnded(pane.token))
	quiet := r.quietWithin(pane.token, 3*time.Minute)

	recall, held := r.hindsight.recallCarrying(marker)
	if !held || recall.answered.IsZero() || recall.answered.Sub(recall.at) < busyRecallHold || arrived.Before(recall.answered) {
		r.fails("recall-held", "the task's prompt was to wait %s on its memory recall before its turn, and the stand-in read %s",
			busyRecallHold, recall.describe(held))
	}
	r.note("Oh My Pi recalled for the prompt at +%s and the stand-in answered 503 after %s, at +%s",
		recall.at.Sub(sent).Round(100*time.Millisecond), recall.answered.Sub(recall.at).Round(100*time.Millisecond),
		recall.answered.Sub(sent).Round(100*time.Millisecond))
	waited := r.daemon.firstAfter(from, promptWaitRanOut(pane.token))
	if waited == nil || waited.at.After(recall.answered) {
		r.fails("wait-ran-out", "the daemon's %s wait for the prompt's turn did not run out inside the recall: %v", r.cfg.WorkerRPCTimeout, waited)
	}
	r.note("the daemon's own wait for the turn ran out at +%s and charged the prompt: %q",
		waited.at.Sub(sent).Round(100*time.Millisecond), waited.Attrs["why"])
	busy := r.busyDeliveries(pane.token, from)
	turns := pane.stand.promptsCarrying(marker)
	r.note("the agent answered %d sends of the task busy; %d turns carried the task, at %v; the late turn ended at +%s",
		len(busy), len(turns), requestTimes(turns, sent), turnEnd.at.Sub(sent).Round(100*time.Millisecond))
	if stale := r.logsFrom(from, staleResult(pane.token)); len(stale) > 0 {
		r.fails("stale-result", "the daemon dropped %d prompt results of %s at the fence, results of deliveries it no longer held, the first at +%s: %v",
			len(stale), pane.token, stale[0].at.Sub(sent).Round(100*time.Millisecond), recordAttrs(stale))
	}
	r.note("no prompt result of the claim was dropped as stale")
	if len(busy) > 1 {
		r.fails("busy-answers", "the agent answered %d sends of the task busy (%v), and a send after the first busy answer goes into a turn the daemon has been told is running",
			len(busy), busy)
	}
	if view.Pending == nil || view.Pending.ConfirmedAt == nil || !strings.Contains(view.Pending.Task, marker) {
		r.fails("confirmed-in-turn", "while the late turn ran the claim listing read the task %s, and that turn is the task's own",
			describePending(view.Pending, marker))
	}
	if len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the task, want the late one alone: %v", len(turns), requestTimes(turns, sent))
	}
	if !quiet {
		r.fails("retired", "within %s of the late turn's end the claim never stood ready or idle with no task for %s; it holds %s",
			3*time.Minute, liveSettle, describePending(r.claim(pane.token).Pending, marker))
	}
	r.note("one turn carried the task; it ended at +%s, the claim retired the task by that turn's result and has been sent nothing since",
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
	from := r.daemon.count()
	queued := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	early := testwait.Holds(busyOwnTurnWatch, 100*time.Millisecond, func() bool {
		return len(r.busyDeliveries(pane.token, from)) > 1 || len(pane.stand.promptsCarrying(marker)) > 0
	})
	ended := r.daemon.count()
	own.let()
	turnEnd := r.awaitLogFrom("the turn of the agent's own to end", ended, 2*time.Minute, streamTurnEnded(pane.token))
	r.awaitQuiet(pane.token, 3*time.Minute)

	busy := r.busyDeliveries(pane.token, from)
	if len(busy) > 1 {
		r.fails("busy-once", "the agent answered %d sends of the task busy during its own turn (%v), want one at most", len(busy), busy)
	}
	turns := pane.stand.promptsCarrying(marker)
	for _, turn := range turns {
		if early || !turn.at.After(turnEnd.at) {
			r.fails("sent-after-turn", "the task queued at +0s was put in front of the agent at +%s, inside the turn of its own that ended at +%s",
				turn.at.Sub(queued).Round(100*time.Millisecond), turnEnd.at.Sub(queued).Round(100*time.Millisecond))
		}
	}
	if len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the task, want one after the agent's own turn: %v", len(turns), requestTimes(turns, queued))
	}
	r.note("the task queued in that turn was answered busy %d times (%v) over %s, and went once, at +%s, after the turn ended at +%s",
		len(busy), busy, busyOwnTurnWatch, turns[0].at.Sub(queued).Round(100*time.Millisecond), turnEnd.at.Sub(queued).Round(100*time.Millisecond))
}

func (r *busyRelaunchLive) promptInOwnRun(abort bool) {
	pane := r.pane(r.own)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)
	starts, done, marker := "ASYNC-WAIT-"+suffix, "OWN-RUN-"+suffix, "IN-OWN-RUN-"+suffix
	finish := filepath.Join(r.held, "finish-"+suffix)
	pane.stand.callTool(promptCarrying(starts), "bash", map[string]any{
		"command": fmt.Sprintf("until [ -e %s ]; do sleep 0.1; done; echo %s", finish, done), "async": true,
	})
	own := pane.stand.hold(promptCarrying(done))
	defer own.let()
	r.deliver(pane.token, "Start the background job. "+starts)
	r.awaitQuiet(pane.token, 2*time.Minute)

	before := r.claim(pane.token)
	from, sent := r.daemon.count(), time.Now()
	since := func(at time.Time) time.Duration { return at.Sub(sent).Round(100 * time.Millisecond) }
	writeProofFile(r.t, filepath.Join(r.held, "armed"), "")
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	r.await("the task's prompt to leave the shim", time.Minute, func() bool {
		_, err := os.Stat(filepath.Join(r.held, "held"))
		return err == nil
	})
	writeProofFile(r.t, finish, "")
	arrived := own.await(r, "the run that the job's result starts", time.Minute)
	writeProofFile(r.t, filepath.Join(r.held, "let"), "")
	r.note("the prompt left the shim, the agent's own run asked the model at +%s, and then the prompt reached Oh My Pi at +%s",
		since(arrived), since(time.Now()))
	testwait.Holds(r.cfg.WorkerRPCTimeout+busyOwnTurnWatch, 100*time.Millisecond, func() bool {
		return len(pane.stand.promptsCarrying(marker)) > 0
	})

	ended, released := r.daemon.count(), time.Now()
	if abort {
		writeProofFile(r.t, filepath.Join(r.held, "abort"), "")
	} else {
		own.let()
	}
	r.awaitLogFrom("the agent's own run to end", ended, 2*time.Minute, streamTurnEnded(pane.token))
	quiet := r.quietWithin(pane.token, 3*time.Minute)
	after, turns := r.claim(pane.token), pane.stand.promptsCarrying(marker)
	var said []string
	for _, kept := range r.logsFrom(from, func(record loggedRecord) bool { return record.Attrs["claim"] == string(pane.token) }) {
		said = append(said, fmt.Sprintf("+%s %s", since(kept.at), kept.Message))
	}
	r.note("the own run was ended at +%s; %d turns carried the task, at %v; the daemon wrote of the claim:\n%s",
		since(released), len(turns), requestTimes(turns, sent), indentOutput(strings.Join(said, "\n")))
	if len(turns) != 1 || !turns[0].at.After(released) {
		r.fails("one-turn", "%d turns carried the task, at %v; want one, after the agent's own run was ended at +%s",
			len(turns), requestTimes(turns, sent), since(released))
	}
	if stale := r.logsFrom(from, staleResult(pane.token)); len(stale) > 0 {
		r.fails("stale-result", "the daemon dropped %d prompt results of %s at the fence: %v", len(stale), pane.token, recordAttrs(stale))
	}
	if !quiet {
		r.fails("retired", "the claim never stood ready or idle with no task for %s; it holds %s", liveSettle, describePending(after.Pending, marker))
	}
	if charged := r.daemon.firstAfter(from, promptCharged(pane.token)); charged != nil || after.Budgets != before.Budgets || after.Generation != before.Generation {
		r.fails("no-charge", "charged %v; budgets %+v and generation %d after the step, %+v and %d before it",
			charged, after.Budgets, after.Generation, before.Budgets, before.Generation)
	}
	r.note("the task went to the model once, at +%s, and nothing was charged: budgets %+v, generation %d",
		since(turns[0].at), after.Budgets, after.Generation)
}

func (r *busyRelaunchLive) newerTask() {
	pane := r.pane(r.late)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)
	marker, newer := "LATER-"+suffix, "NEWER-"+suffix
	r.hindsight.holdNext(marker, busyRecallHold)
	late := pane.stand.hold(promptCarrying(marker))
	sent := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	arrived := late.await(r, "the late turn's model request", busyRecallHold+2*time.Minute)
	out, err := r.legionClaimsTry("deliver", "--claim", string(pane.token), "--task", "Say the word "+newer+" and nothing else.")
	r.note("the late turn's model request came at +%s; `legion claims deliver` of a newer task while it was held answered %v:\n%s",
		arrived.Sub(sent).Round(100*time.Millisecond), err, indentOutput(out))
	ended := r.daemon.count()
	late.let()
	turnEnd := r.awaitLogFrom("the late turn's end", ended, 2*time.Minute, streamTurnEnded(pane.token))

	if err != nil || strings.Contains(out, "already pending") {
		r.fails("accepted", "the newer task was refused while the late turn ran (%v): %s", err, out)
	}
	var turns []seenRequest
	r.await("the newer task's turn", 2*time.Minute, func() bool {
		turns = pane.stand.promptsCarrying(newer)
		return len(turns) > 0
	})
	r.awaitQuiet(pane.token, 3*time.Minute)
	turns = pane.stand.promptsCarrying(newer)
	if !turns[0].at.After(turnEnd.at) {
		r.fails("sent-after", "the newer task was put in front of the agent at +%s, inside the late turn that ended at +%s",
			turns[0].at.Sub(sent).Round(100*time.Millisecond), turnEnd.at.Sub(sent).Round(100*time.Millisecond))
	}
	if len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the newer task, want one: %v", len(turns), requestTimes(turns, sent))
	}
	if lates := pane.stand.promptsCarrying(marker); len(lates) != 1 {
		r.fails("one-turn", "%d turns carried the task the late turn served, want that turn alone: %v", len(lates), requestTimes(lates, sent))
	}
	r.note("the late turn ended at +%s; the newer task went once, at +%s, and the claim holds nothing now",
		turnEnd.at.Sub(sent).Round(100*time.Millisecond), turns[0].at.Sub(sent).Round(100*time.Millisecond))
}

func (r *busyRelaunchLive) idleControl() {
	pane := r.pane(r.worker)
	r.awaitQuiet(pane.token, 3*time.Minute)
	marker := "IDLE-" + randomSuffix(r.t)
	from := r.daemon.count()
	sent := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	var turns []seenRequest
	r.await("the idle worker's turn of the task", time.Minute, func() bool {
		turns = pane.stand.promptsCarrying(marker)
		return len(turns) > 0
	})
	r.awaitQuiet(pane.token, 2*time.Minute)
	if waited := turns[0].at.Sub(sent); waited >= r.cfg.WorkerRPCTimeout {
		r.fails("at-once", "the idle worker's turn of the task began %s after the deliver, past the daemon's own %s wait for it",
			waited.Round(100*time.Millisecond), r.cfg.WorkerRPCTimeout)
	}
	if busy := r.busyDeliveries(pane.token, from); len(busy) > 0 {
		r.fails("no-busy", "a worker in no turn answered %d sends busy: %v", len(busy), busy)
	}
	if charged := r.daemon.firstAfter(from, promptCharged(pane.token)); charged != nil {
		r.fails("no-charge", "a worker in no turn was charged a prompt failure: %v", charged.Attrs)
	}
	if turns = pane.stand.promptsCarrying(marker); len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the task, want one: %v", len(turns), requestTimes(turns, sent))
	}
	r.note("the idle worker's turn of the task began %s after the deliver, inside the daemon's %s wait, with no busy answer and nothing charged",
		turns[0].at.Sub(sent).Round(10*time.Millisecond), r.cfg.WorkerRPCTimeout)
}

func (r *busyRelaunchLive) relaunchSubagentWorker() {
	pane := r.pane(r.worker)
	r.awaitQuiet(pane.token, 3*time.Minute)
	r.startsASubagent(pane, "SUBAGENT-WORKER-"+randomSuffix(r.t))
	killed, ready := r.killAndRelaunch(pane)
	prompt := r.firstPromptAfter(pane, killed, ready)
	r.holdsTheSentence(prompt, relaunchDiedWords, relaunchSubagentWords)
	r.note("the first prompt the relaunched process was sent, %s after the death, reads:\n%s",
		prompt.at.Sub(killed).Round(100*time.Millisecond), indentOutput(prompt.last))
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
	prompt := r.firstPromptAfter(pane, killed, ready)
	r.holdsTheSentence(prompt, relaunchDiedWords, relaunchSubagentWords)
	r.note("holding no task: the first prompt the relaunched process was sent, %s after the death, reads:\n%s",
		prompt.at.Sub(killed).Round(100*time.Millisecond), indentOutput(prompt.last))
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
	prompt = r.firstPromptAfter(pane, killed, ready)
	r.holdsTheSentence(prompt, relaunchCutTaskWords, relaunchDiedWords, relaunchSubagentWords,
		relaunchNoTurnReportWords, relaunchTurnGoneWords, held)
	r.note("holding a task in its turn: the first prompt the relaunched process was sent, %s after the death, reads:\n%s",
		prompt.at.Sub(killed).Round(100*time.Millisecond), indentOutput(prompt.last))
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
	prompt := r.firstPromptAfter(pane, killed, ready)
	r.holdsTheSentence(prompt, relaunchCutTaskWords, relaunchDiedWords, relaunchJobWords, marker)
	r.note("the first prompt the relaunched process was sent, %s after the death, is the task behind the sentence:\n%s",
		prompt.at.Sub(killed).Round(100*time.Millisecond), indentOutput(prompt.last))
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

func (r *busyRelaunchLive) awaitQuiet(token claim.Token, within time.Duration) {
	r.t.Helper()
	if !r.quietWithin(token, within) {
		r.t.Fatalf("timed out after %s waiting for %s to hold no task and run no turn", within, token)
	}
}

func (r *busyRelaunchLive) quietWithin(token claim.Token, within time.Duration) bool {
	r.t.Helper()
	var since time.Time
	return testwait.Holds(within, 50*time.Millisecond, func() bool {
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
		return false
	})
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

func (r *busyRelaunchLive) firstPromptAfter(pane *busyPane, killed, ready time.Time) seenRequest {
	r.t.Helper()
	var prompt seenRequest
	if !testwait.Holds(time.Until(ready.Add(relaunchFirstPromptWithin)), 50*time.Millisecond, func() bool {
		var sent bool
		prompt, sent = pane.stand.firstPromptAfter(killed)
		return sent
	}) {
		r.fails("sentence", "the relaunched process of %s was sent no prompt in the %s after its ready", pane.token, relaunchFirstPromptWithin)
	}
	return prompt
}

func (r *busyRelaunchLive) holdsTheSentence(prompt seenRequest, words ...string) {
	r.t.Helper()
	for _, said := range words {
		if !strings.Contains(prompt.last, said) {
			r.fails("sentence", "the first prompt the relaunched process was sent does not say %q; it reads:\n%s", said, indentOutput(prompt.last))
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
	var held api.OperatorClaim
	testwait.Holds(busyConfirmedWithin, 500*time.Millisecond, func() bool {
		var list api.OperatorClaims
		out := r.legionClaims("list", "--json")
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			r.t.Fatalf("decode `legion claims list --json` %s: %v", out, err)
		}
		held = api.OperatorClaim{}
		for _, listed := range list.Claims {
			if listed.Token == token {
				held = listed
			}
		}
		p := held.Pending
		return p != nil && p.ConfirmedAt != nil && strings.Contains(p.Task, marker)
	})
	return held
}

func (r *busyRelaunchLive) logsFrom(from int, want func(loggedRecord) bool) []loggedRecord {
	r.daemon.mu.Lock()
	defer r.daemon.mu.Unlock()
	var matched []loggedRecord
	for _, kept := range r.daemon.records[from:] {
		if want(kept) {
			matched = append(matched, kept)
		}
	}
	return matched
}

func (r *busyRelaunchLive) busyDeliveries(token claim.Token, from int) []string {
	var deliveries []string
	for _, busy := range r.logsFrom(from, busyRefusal(token)) {
		if id := fmt.Sprint(busy.Attrs["delivery"]); !slices.Contains(deliveries, id) {
			deliveries = append(deliveries, id)
		}
	}
	return deliveries
}

func busyRefusal(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		if record.Attrs["claim"] != string(token) || !strings.HasPrefix(record.Message, "supervise: ") {
			return false
		}
		return strings.Contains(record.Message, "it is in a turn of its own") ||
			strings.Contains(record.Message, "it is busy with the turn of an earlier prompt of this task") ||
			(strings.HasPrefix(record.Message, "supervise: a prompt whose wait for its turn ran out was answered with no turn") &&
				loggedOutcome(record, "agent_busy", "Agent is already processing"))
	}
}

func staleResult(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return record.Message == "supervise: dropped a stale event" && record.Attrs["claim"] == string(token) &&
			record.Attrs["event"] == "StreamPromptResult"
	}
}

func streamTurnEnded(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		_, reported := record.Attrs["sequence"]
		return record.Message == "supervise: a turn ended" && record.Attrs["claim"] == string(token) && !reported
	}
}

func promptCharged(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return record.Message == "supervise: prompt failure" && record.Attrs["claim"] == string(token)
	}
}

func promptWaitRanOut(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return promptCharged(token)(record) && loggedOutcome(record, "no_turn_started", "acknowledged, and no turn started within")
	}
}

func loggedOutcome(record loggedRecord, outcome, oldReason string) bool {
	if got, present := record.Attrs["outcome"]; present {
		return got == outcome
	}
	return strings.Contains(fmt.Sprint(record.Attrs["why"]), oldReason)
}

func recordAttrs(records []loggedRecord) []map[string]any {
	attrs := make([]map[string]any, 0, len(records))
	for _, kept := range records {
		attrs = append(attrs, kept.Attrs)
	}
	return attrs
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
		if !pane.recalls {
			continue
		}
		memory := filepath.Join(dir, pane.provider+"-memory.yml")
		writeProofFile(t, memory, fmt.Sprintf("# The pane's memory overlay: Hindsight, at the run's own stand-in.\n"+
			"memory:\n  backend: hindsight\nhindsight:\n  apiUrl: %s\n  mentalModelsEnabled: false\n  autoRetain: false\n  recallCooldownMs: 0\n", r.hindsight.url))
		overlays[pane.token] = append(overlays[pane.token], memory)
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

type seenRequest struct {
	at             time.Time
	last           string
	prompt         bool
	conversation   string
	side, subagent bool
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
	for _, seen := range s.seen {
		if promptCarrying(marker)(seen) {
			carrying = append(carrying, seen)
		}
	}
	return carrying
}

func (s *scriptedStandin) firstPromptAfter(at time.Time) (seenRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, seen := range s.seen {
		if seen.at.After(at) && seen.prompt && !seen.side && !seen.subagent {
			return seen, true
		}
	}
	return seenRequest{}, false
}

func promptCarrying(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return seen.prompt && !seen.side && !seen.subagent && strings.Contains(seen.last, marker)
	}
}

func turnContinuing(marker string) func(seenRequest) bool {
	return func(seen seenRequest) bool {
		return !seen.prompt && !seen.side && !seen.subagent && strings.Contains(seen.conversation, marker)
	}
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

func readStandinRequest(body []byte, at time.Time, subagentContexts []string) seenRequest {
	seen := seenRequest{at: at, side: isSideQuestion(string(body))}
	var request struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil || len(request.Messages) == 0 {
		return seen
	}
	system, _ := contentText(request.System)
	seen.subagent = slices.ContainsFunc(subagentContexts, func(context string) bool { return strings.Contains(system, context) })
	var conversation strings.Builder
	for _, message := range request.Messages {
		text, _ := contentText(message.Content)
		conversation.WriteString(text)
	}
	seen.conversation = conversation.String()
	newest := len(request.Messages) - 1
	for newest > 0 && isDateCwdReminder(request.Messages[newest].Content) {
		newest--
	}
	last := request.Messages[newest]
	text, prompted := contentText(last.Content)
	seen.last, seen.prompt = text, prompted && last.Role == "user"
	return seen
}

func contentText(content json.RawMessage) (string, bool) {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain, true
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return "", false
	}
	var text strings.Builder
	prompted := false
	for _, block := range blocks {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
			prompted = true
		case "tool_result":
			result, _ := contentText(block.Content)
			text.WriteString(result)
		}
		text.WriteString("\n")
	}
	return text.String(), prompted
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
