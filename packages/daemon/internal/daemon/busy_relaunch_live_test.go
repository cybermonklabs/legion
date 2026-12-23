//go:build e2e

// The live proof of the daemon's Envoy task carrier: a task
// given to a worker in a turn reaches it once, the turn that takes a task settles it, a newer task
// takes the place of one a turn took, and a relaunched process reads, in the first task it takes,
// what the relaunch ended of its subagents, its background jobs and its turn.
// nats-server and the PostgreSQL it runs against; with `--control` it applies the planted patches
// of scripts/e2e/controls/busy-relaunch-delivery/ to a copy of the tree and runs the same driver
// there, which is the proof's negative control.
//
// The daemon publishes each task to the role the claim holds over Envoy, and holds none while the
// agent is in a turn: Envoy hands the session the task as a card, at once to an idle session and
// at the next step of a running one, and the card's message_end on the worker stream is the
// agent's take of it (supervise's envoy_task.go). So a task given during a turn is read in that
// turn's run, at its next step.
// checkout, the real Envoy listener the panes take their tasks from (paneEnvoy), paneStandin
// (claim_compaction_live_test.go), which answers every turn alike and tells the plugin's side
// question and a compaction's summary apart, and the local runtime that starts a pane where there
// is no tmux (localruntime_live_test.go). The scripted answer in front of paneStandin is this
// file's (scriptedStandin): a `tool_use` answer, which the live proofs' shared
// streamAnthropicToolUse writes (live_agent_proof_test.go) as the plugins' own pane harness
// scripts one (packages/pi-shared/test/omp-harness.ts, messageStream), so a turn starts a `task`
// subagent or an `async` bash job, and a held answer, so a turn — the late turn, a turn of the
// agent's own, a subagent's own request — stays open until the step lets it go or the process that
// asked dies.
// What a step reads of the relaunch it reads as the agent and the store hold it: the words of the
// sentence as literals (relaunchDiedWords and its siblings), so a sentence whose words change fails
// here naming the words it looked for, and the claim row's `ended_work` through SQL
// (readEndedWork), as the store keeps it.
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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// busyLateHold is how long busy-late-turn and newer-task hold the model request of the late turn
// of the claim's task. It must outlast the daemon's bound for the take of a published task
// (`worker_rpc_timeout_seconds`, the machine's Timeouts.RPC: supervise's noTake) by more than one
// observation of the local runtime (localObserveInterval), whose sweep sends what a ready or idle
// claim holds: a take the daemon missed would then show as a charge and a publish again inside the
// hold. The setup refuses a configuration this no longer outlasts.
const busyLateHold = 20 * time.Second

// model request held, for the task confirmed: the card's message_end, which is the take, reaches
// the daemon before the turn's model request reaches the stand-in, and the confirmation is written
// as that take is handled.
const busyConfirmedWithin = 10 * time.Second

const busyOwnJobSeconds = 20

const busyOwnTurnWatch = 2*localObserveInterval + liveSettle

// relaunchFirstTaskWithin is how long a relaunch step waits, from the relaunched process's ready,
// for the first task that process takes. The daemon publishes it at the ready (supervise's
// queueRelaunch, or the held task itself); the bound is what lets a daemon that publishes the
// relaunched process no task fail the step at its sentence rather than the run.
const relaunchFirstTaskWithin = 90 * time.Second

const relaunchReportWithin = time.Minute

func deepWorkerSystemLine(t *testing.T, root string) string {
	t.Helper()
	file := filepath.Join(root, "packages", "pi-legion", "agents", "deep-worker.md")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	text := string(data)
	_, body, ok := strings.Cut(text, "\n---\n")
	if !ok || !strings.HasPrefix(text, "---\n") {
		t.Fatalf("%s has no frontmatter", file)
	}
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	t.Fatalf("%s has no body below its frontmatter", file)
	return ""
}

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

// busyRelaunchLive is one run of the proof: the booted daemon and its five panes.
type busyRelaunchLive struct {
	liveAgentProof
	panes                         []*busyPane
	late, own, worker, root, task string
	home, profile                 string
	overlays                      map[claim.Token][]string
	failedAt                      string
}

// the role that works it, and the stand-in its Oh My Pi talks to.
type busyPane struct {
	issue    string
	title    string
	at       phase.Phase
	role     claim.Role
	provider string
	token    claim.Token
	stand    *scriptedStandin
}

// claim of its own or on one an earlier step left holding nothing: the late turn of a task, a turn
// of the agent's own, a newer task in a late turn, a worker in no turn, and the three relaunches.
//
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
		{issue: r.late, title: "the issue whose implementer's turns run past the daemon's bound for a take", at: phase.Implementing,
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
		t.Fatalf("the late turn's hold (%s) must outlast the daemon's bound for a take (%s) and one observation (%s)",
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
	subagentMark := deepWorkerSystemLine(t, root)
	r.note("the daemon, legion and both plugins are this checkout's: %s", root)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-busy-relaunch-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	for _, pane := range r.panes {
		pane.stand = newScriptedStandin(t, pane.provider, subagentMark)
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

// the workflow's App tokens stood in for. The clock is the real one: the daemon's bound for a take
// is what a late turn outlasts, and it is measured where it is real.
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
		writePrompt(t, r.cfg, pane.token)
		if pane.role == claim.RoleArchitect {
			continue
		}
		// an agent, so the daemon publishes it to the relaunched pane once it reports ready.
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

// busyLateTurn is R4's long turn: a phase worker's task whose turn runs past the daemon's bound
// for the take of a published task (`worker_rpc_timeout_seconds`, supervise's noTake), its model
// request held for busyLateHold. The agent takes the card before that request is made, so the late
// turn is the task's own: the claim listing reads the task confirmed while the turn runs
// (confirmed-in-turn), the bound charges nothing (no-charge), the listener is published the task
// once (published-once), one turn carries it (one-turn), and that turn's end retires it (retired).
func (r *busyRelaunchLive) busyLateTurn() {
	pane := r.pane(r.late)
	r.awaitQuiet(pane.token, 3*time.Minute)
	marker := "LATE-" + randomSuffix(r.t)
	task := "Say the word " + marker + " and nothing else."
	late := pane.stand.hold(promptCarrying(marker))
	from := r.daemon.count()
	sent := time.Now()
	r.deliver(pane.token, task)
	arrived := late.await(r, "the late turn's model request", 2*time.Minute)
	view := r.awaitListedConfirmed(pane.token, marker)
	r.note("the task went at +0s; its turn's model request came at +%s, and while it was held `legion claims list --json` read the task %s",
		arrived.Sub(sent).Round(100*time.Millisecond), describePending(view.Pending, marker))
	time.Sleep(time.Until(arrived.Add(busyLateHold)))
	ended := r.daemon.count()
	late.let()
	turnEnd := r.awaitLogFrom("the late turn's end", ended, 2*time.Minute, streamTurnEnded(pane.token))
	quiet := r.quietWithin(pane.token, 3*time.Minute)

	// What the step read of the publishes and the turns is noted before any of it is judged, so a
	// run that fails at the first assertion below still prints the turn it measured.
	charged := r.daemon.firstAfter(from, promptCharged(pane.token))
	published, stored := r.publishesOf(pane.token, marker, sent)
	turns := pane.stand.promptsCarrying(marker)
	r.note("the turn's model request was held %s, past the daemon's %s bound for a take; the task was published %d times (%d stored); %d turns carried it, at %v; the late turn ended at +%s",
		busyLateHold, r.cfg.WorkerRPCTimeout, len(published), len(stored), len(turns), requestTimes(turns, sent),
		turnEnd.at.Sub(sent).Round(100*time.Millisecond))
	if view.Pending == nil || view.Pending.ConfirmedAt == nil || !strings.Contains(view.Pending.Task, marker) {
		r.fails("confirmed-in-turn", "while the late turn ran the claim listing read the task %s, and that turn is the task's own",
			describePending(view.Pending, marker))
	}
	if charged != nil {
		r.fails("no-charge", "the late turn's task was charged as a missed turn while its turn ran: %v", charged.Attrs)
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

// busyOwnTurn is a turn of the agent's own that took no task: the task before it starts an
// `async` bash job and its turn ends, and the job's result starts a turn of Oh My Pi's own, which
// the stand-in holds open at its model request. A task queued in that turn is published at once,
// and the agent reads its card at the next step of that turn, once the held request is answered:
// the task reaches the agent once (published-once, one-turn), and is taken and retired (retired).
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

// newerTask queues an operator's task (`legion claims deliver`) while the late turn of the claim's
// task runs — its model request held, on the pane busy-late-turn drove — and holds that it is
// taken (accepted) and takes the place of the task that turn took: the daemon publishes it naming
// that task as the one it replaces (replaces), and the agent reads its card once, at the step
// after the held request (one-turn). The late turn confirmed its task, so the newer task takes its
// place (supervise's queue, "the pending task was taken by a turn"); a daemon that holds a newer
// task behind a taken one refuses it `a delivery is already pending` (accepted).
func (r *busyRelaunchLive) newerTask() {
	pane := r.pane(r.late)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)
	marker, newer := "LATER-"+suffix, "NEWER-"+suffix
	late := pane.stand.hold(promptCarrying(marker))
	sent := time.Now()
	r.deliver(pane.token, "Say the word "+marker+" and nothing else.")
	arrived := late.await(r, "the late turn's model request", 2*time.Minute)
	taken := r.awaitListedConfirmed(pane.token, marker)
	out, err := r.legionClaimsTry("deliver", "--claim", string(pane.token), "--task", "Say the word "+newer+" and nothing else.")
	r.note("the late turn's model request came at +%s with its task %s; `legion claims deliver` of a newer task while it was held answered %v:\n%s",
		arrived.Sub(sent).Round(100*time.Millisecond), describePending(taken.Pending, marker), err, indentOutput(out))
	time.Sleep(time.Until(arrived.Add(busyLateHold)))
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

// idleControl is the control of the busy steps: a worker in no turn takes its task at once — its
// turn begins before the daemon's bound for the take runs out (at-once) — with nothing charged
// (no-charge), one publish (published-once) and one turn (one-turn).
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
		r.fails("at-once", "the idle worker's turn of the task began %s after the deliver, past the daemon's %s bound for its take",
			waited.Round(100*time.Millisecond), r.cfg.WorkerRPCTimeout)
	}
	if charged := r.daemon.firstAfter(from, promptCharged(pane.token)); charged != nil {
		r.fails("no-charge", "a worker in no turn was charged a missed turn: %v", charged.Attrs)
	}
	if published, stored := r.publishesOf(pane.token, marker, sent); len(published) != 1 || len(stored) != 1 {
		r.fails("published-once", "the task was published %d times, %d of them stored for the session, want one publish: %+v",
			len(published), len(stored), published)
	}
	if turns = pane.stand.promptsCarrying(marker); len(turns) != 1 {
		r.fails("one-turn", "%d turns carried the task, want one: %v", len(turns), requestTimes(turns, sent))
	}
	r.note("the idle worker's turn of the task began %s after the deliver, inside the daemon's %s bound for its take, with one publish and nothing charged",
		turns[0].at.Sub(sent).Round(10*time.Millisecond), r.cfg.WorkerRPCTimeout)
}

// subagent it started runs. The first task its relaunched process takes carries the sentence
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

// delivery, and once holding a task in its turn when the process dies. Each time the first task
// the relaunched process takes carries the sentence (sentence), the catch-up notice the daemon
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

// published again behind the sentence naming the turn, the job and the death (sentence).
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

// publishesOf is every publish to token's role, from since on, of a task whose message carries
// marker, as the listener answered it, and those of them the listener stored new for the claim's
// session: a repeat of a key the session holds stores nothing, and neither does a refusal.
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

// liveSettle: an Oh My Pi phase worker's turn can run on past its task's answer (the plugin's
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
		if held.State == string(supervise.StateFailed) {
			r.t.Fatalf("%s failed; its workers' output is under %s", token, r.rt.paneLogs)
		}
		switch {
		case held.Pending != nil || (held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)):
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
		if now.State == string(supervise.StateFailed) {
			r.t.Fatalf("%s failed after its process was killed; its workers' output is under %s", pane.token, r.rt.paneLogs)
		}
		return now.Generation > was.Generation && (now.State == string(supervise.StateReady) ||
			now.State == string(supervise.StateIdle) || now.State == string(supervise.StateWorking))
	})
	ready = time.Now()
	r.note("killed %s's process group %d (generation %d); the daemon relaunched it as generation %d, ready %s later",
		pane.token, running.pid, was.Generation, now.Generation, ready.Sub(killed).Round(100*time.Millisecond))
	return killed, ready
}

// firstTaskAfter reads the first role prompt the relaunched process sent to the stand-in after killed.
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

// holdsTheSentence holds that the task taken carries every one of words.
func (r *busyRelaunchLive) holdsTheSentence(taken seenRequest, words ...string) {
	r.t.Helper()
	for _, said := range words {
		if !taken.prompt.carries(said) {
			r.fails("sentence", "the first task the relaunched process took does not say %q; it reads:\n%s", said, indentOutput(strings.Join(taken.prompt, "\n\n")))
		}
	}
}

// the relaunched process's ready — read at the noticeListener the daemon's notices go to, which
// records every notice the daemon publishes — and holds that its reason opens with the sentence.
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

// holds of it, which says whether a report covers the process's last turn (Reported).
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

func promptCharged(token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return record.Message == "supervise: prompt failure" && record.Attrs["claim"] == string(token)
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

// EndedWork is stored as (supervise/endedwork.go), decoded here field by field, so the step reads
// the row as the store keeps it.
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

// `retry.enabled` off so the host walks no chain of its own; and the claim's own
// (writeRoleOverlay), the one model its stand-in serves for every model role, `deep` — the model
// of the deep-worker agent a step's subagent runs — among them.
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
		"context": "The scratch check of this proof, " + marker + ".",
		"tasks": []map[string]any{{
			"name": "DeepWorker", "agent": "deep-worker",
			"task":          "Run the scratch check in the workspace and report what it printed.",
			"solutionSpace": "one check: the command is given",
		}},
	}
}

type scriptedStandin struct {
	*paneStandin

	subagentMark string

	mu      sync.Mutex
	rules   []*standinRule
	seen    []seenRequest
	stopped chan struct{}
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

func newScriptedStandin(t *testing.T, name, subagentMark string) *scriptedStandin {
	t.Helper()
	s := &scriptedStandin{paneStandin: &paneStandin{modelStandin: &modelStandin{name: name}}, subagentMark: subagentMark, stopped: make(chan struct{})}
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
	seen := readStandinRequest(body, time.Now(), s.subagentMark)
	s.mu.Lock()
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
	s.rules = append(s.rules, &standinRule{match: match, call: &toolCall{name: name, input: called}})
}

func (s *scriptedStandin) hold(match func(seenRequest) bool) *heldRequest {
	held := &heldRequest{arrived: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, &standinRule{match: match, hold: held})
	return held
}

// promptsCarrying is every role turn whose prompt carries marker, excluding tool continuations.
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
