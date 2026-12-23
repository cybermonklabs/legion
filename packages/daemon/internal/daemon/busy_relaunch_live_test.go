//go:build e2e

// The live proof of dispatch://INFRA-3276 R4 and R3 on the binary that has them: a worker in a
// turn is sent its task once and again only after that turn, the turn that serves a task settles
// it, a newer task takes its place, and a relaunched process reads, in the first prompt it is
// sent, what the relaunch ended of its subagents, its background jobs and its turn.
// scripts/e2e/busy-relaunch-delivery.sh builds this driver with `-tags e2e` and owns the
// nats-server and the PostgreSQL it runs against; with `--base-commit` it lays this one file over
// a `git archive` of that commit and runs it there, which is the proof's negative control.
//
// It is a sibling of claim_compaction_live_test.go and provider_error_retry_live_test.go, and it
// takes what they share as it is: liveAgentProof's reads of a claim and of the daemon's own log
// (live_agent_proof_test.go), the run's own database, `legion` and the two plugins built from the
// checkout, paneStandin (claim_compaction_live_test.go), which answers every turn alike and tells
// the plugin's side question and a compaction's summary apart, and the local runtime that starts a
// pane where there is no tmux (localruntime_live_test.go). Every stand-in this proof adds is in
// this file, so the file compiles over the base commit, where none of the shared files has it.
// The list below names those stand-ins and the two shared helpers the proof calls besides, which
// the negative control's base commit must hold, as 7df0a64c does:
//
//   - a Hindsight stand-in (hindsightStandin). One pane's overlay turns Oh My Pi's memory backend
//     on at it, and a step arms it to hold the recall of the next prompt. At the pin Oh My Pi
//     acknowledges a prompt at its admission and then waits on that recall before the turn's
//     agent_start (session/agent-session.ts, #promptWithMessage then #prepareAgentStart), and the
//     session counts as streaming the whole time, so a held recall is the measured wait between
//     the acknowledgement and the turn (dispatch://INFRA-3276/artifact/r4-repeat-source-md). The
//     stand-in answers every recall 503, held or not: a recall that succeeds is committed to the
//     session and the next prompt recalls nothing, and one that fails is not, which a run made for
//     this proof on 18.16.0-sami.20261105-032528, the pin then, read (a recall answered 200 made
//     the next prompt start its turn at once; one answered 503 made the next prompt recall again).
//     The pinned build pauses automatic recall after a failed one, for hindsight.recallCooldownMs
//     (60,000 ms by default, doubled for each further failure in a row up to 30 minutes, and kept
//     in the process's memory: hindsight/recall-wait.ts and hindsight/settings.ts at the pinned
//     tag), and 0 turns the pause off. The memory overlay sets it to 0 (writeOverlays), so each
//     prompt after a 503 recalls again, as on the pin that read was made on.
//   - a scripted answer in front of paneStandin (scriptedStandin): a `tool_use` answer, which the
//     live proofs' shared streamAnthropicToolUse writes (live_agent_proof_test.go; at 7df0a64c,
//     late_completion_live_test.go) as the plugins' own pane harness scripts one
//     (packages/pi-shared/test/omp-harness.ts, messageStream), so a turn starts a `task` subagent
//     or an `async` bash job, and a held answer, so a turn — the late turn, a turn of the agent's
//     own, a subagent's own request — stays open until the step lets it go or the process that
//     asked dies.
//   - the Envoy listener a pane registers with: the live proofs' shared newPaneListener
//     (live_agent_proof_test.go), which answers that registration with a consumer of the
//     session's own, as a session has needed since cybermonklabs/legion#2603.
//
// Each step runs as a subtest of its own (run), so a step that fails ends there and the next
// step still runs: the negative control's one run shows every step's own failure, each at the
// assertion the step names (fails). Each step drives a claim no earlier step left in a state of
// its own, and waits for it to hold no task and run no turn before it drives it (awaitQuiet), so
// a step that failed leaves the next one a claim it can read.
//
// What a step reads of the relaunch it reads where no new Go symbol is needed: the words of the
// sentence as literals (relaunchDiedWords and its siblings), and the claim row's `ended_work`
// through SQL (readEndedWork), so over the base commit, whose schema has no such column, the read
// itself is the failure of the assertion that reads it rather than a driver that does not build.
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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const busyRecallHold = 20 * time.Second

const busyRecallClientBound = 30 * time.Second

const busyConfirmedWithin = 10 * time.Second

const busyOwnJobSeconds = 20

const busyOwnTurnWatch = 2*localObserveInterval + liveSettle

const relaunchFirstPromptWithin = 90 * time.Second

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

type busyRelaunchLive struct {
	liveAgentProof
	panes                         []*busyPane
	late, own, worker, root, task string
	home, profile                 string
	overlays                      map[claim.Token][]string
	hindsight                     *hindsightStandin
	failedAt                      string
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

// TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive drives the seven steps, each on a
// claim of its own or on one an earlier step left holding nothing: the late turn of a held
// recall, a turn of the agent's own, a newer task in a late turn, a worker in no turn, and the
// three relaunches.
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
	subagentMark := deepWorkerSystemLine(t, root)
	r.note("the daemon, legion and both plugins are this checkout's: %s", root)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-busy-relaunch-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	r.hindsight = newHindsightStandin(t)
	for _, pane := range r.panes {
		pane.stand = newScriptedStandin(t, pane.provider, subagentMark)
	}
	r.writeOmpProfile()
	r.overlays = r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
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
		writePrompt(t, r.cfg, pane.token)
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
	r.hindsight.holdNext(busyRecallHold)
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
	time.Sleep(busyOwnTurnWatch)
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
		if !turn.at.After(turnEnd.at) {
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

func (r *busyRelaunchLive) newerTask() {
	pane := r.pane(r.late)
	r.awaitQuiet(pane.token, 3*time.Minute)
	suffix := randomSuffix(r.t)
	marker, newer := "LATER-"+suffix, "NEWER-"+suffix
	r.hindsight.holdNext(busyRecallHold)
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

func (r *busyRelaunchLive) firstPromptAfter(pane *busyPane, killed, ready time.Time) seenRequest {
	r.t.Helper()
	deadline := ready.Add(relaunchFirstPromptWithin)
	for {
		if prompt, ok := pane.stand.firstPromptAfter(killed); ok {
			return prompt
		}
		if time.Now().After(deadline) {
			r.fails("sentence", "the relaunched process of %s was sent no prompt in the %s after its ready", pane.token, relaunchFirstPromptWithin)
		}
		time.Sleep(50 * time.Millisecond)
	}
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

type seenRequest struct {
	at             time.Time
	last           string
	prompt         bool
	conversation   string
	side, subagent bool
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

func readStandinRequest(body []byte, at time.Time, subagentMark string) seenRequest {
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
	seen.subagent = strings.Contains(system, subagentMark)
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

type hindsightStandin struct {
	url string

	mu      sync.Mutex
	hold    time.Duration
	recalls []hindsightRecall
}

type hindsightRecall struct {
	query    string
	at       time.Time
	held     time.Duration
	answered time.Time
}

func (h hindsightRecall) describe(asked bool) string {
	if !asked {
		return "no recall carrying the task"
	}
	if h.answered.IsZero() {
		return fmt.Sprintf("a recall armed to be held %s, which the client gave up on before its answer", h.held)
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
	held := h.hold
	h.hold = 0
	index := len(h.recalls)
	h.recalls = append(h.recalls, hindsightRecall{query: asked.Query, at: time.Now(), held: held})
	h.mu.Unlock()
	if held > 0 {
		select {
		case <-time.After(held):
		case <-req.Context().Done():
			return
		}
	}
	h.mu.Lock()
	h.recalls[index].answered = time.Now()
	h.mu.Unlock()
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"detail":"this stand-in keeps no memories"}`)
}

func (h *hindsightStandin) holdNext(held time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hold = held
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
