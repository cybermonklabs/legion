//go:build e2e

// The live proof that a phase task a claim's reported background work holds is named on the held
// claim's record, that the holder is told once for each hold, and that a stored report saying no
// background work runs makes each claim it held decide its task at once, on the daemon's rig
// (RIG.md). scripts/e2e/background-hold.sh builds this driver with `-tags e2e` and runs one test
// for each of its cases on lib/live-rig.sh's run, on the driver's scripted stand-in
// (rigModelStandin):
//
//   - hold-named, TestBackgroundHoldIsNamedLive: the held claim's pendingTask names the hold, its
//     holder's agent name, its kinds and the time of the report that opened it, as the plugin's own
//     daemon client reads read_state and read_record; the hold leaves it once the holder's report
//     says nothing runs, though another claim's turn still holds the task; and a client of the
//     contract before the hold's entry is served the task without it, and parses it.
//   - holder-told, TestBackgroundHoldHolderIsToldLive: the holder's role topic gets one plain
//     message for each hold, and none more for later decisions, a daemon restart or a refreshed
//     report; a replacement holder at unchanged kinds, new kinds at the same holder and a hold
//     that comes back each send one more; a claim's own work holding its own task says so; and a
//     turn's report still owed holds the task for its grace and sends nothing.
//   - clear-resends, TestBackgroundHoldClearDecidesLive: within 5 s of a clearing report's receipt
//     the daemon logs one decision line naming the holder, the receipt and each claim the report's
//     launch held, and each of those decides its task there: it is sent, or the gate that still
//     holds it is logged; a report of a claim that held nothing decides nothing.
//
// The proof's boundary: the daemon is `run`, the function `legion start` calls, inside this
// driver's process, among the real shims, Oh My Pi panes, listener and nats-server the rig runs,
// and the rig's runtime adopts no working copy (localRuntime.AdoptWorkingCopy is nothing to do). So
// the proof reads the hold, the holder's message and the clear's decision, and claims nothing
// about jj's adoption of the working copy the issue's roles share.
//
// Each held task is a real phase task (rig.queuePhaseTask), queued once the work that is to hold it
// is reported, so its send reaches the adoption gate and meets the hold. Each case's first step reads
// supervise's line that the task holds on background activity (holdGateWords) before its own
// assertion, so a task that never reached the hold fails at gate. The negative control runs this
// driver over the commit before the change (the script's --control-commit), whose daemon writes
// that line as well, and fails at the first step's next assertion: the record names no hold
// (pending-hold), no message comes (one-message), no decision line comes (decision-line).
//
// The driver reads the change only as wire JSON, the daemon's log records and the listener's stored
// messages, and names no Go symbol the change adds, so it builds over that commit, where the script
// lays it with the rig's own files. State and record are read through
// scripts/e2e/background-hold-client.ts, the plugin's own daemon client, so a field its parser drops
// is a field this proof does not see. A session's report is either its pane's own, of a real `async`
// bash job or a real `task` subagent the stand-in has the pane start, or, in clear-resends, posted by
// this driver as the claim's session through that client, with the registration answer the
// daemon's front keeps in memory (rigDaemonFront), which nothing prints.
//
// A hold's notice reaches the holder's session as a message, which can start a turn of the
// holder's own; a step waits that turn out before a window it reads. Each holder of clear-resends
// runs a real job for the whole run, so such a turn's own report says work runs, as the report
// the step posted said, and clears nothing the step did not clear itself.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// backgroundHoldScript is the proof's entry script, which a rig missing an input names.
	backgroundHoldScript = "scripts/e2e/background-hold.sh"
	// holdStartTask is each seeded claim's start task, a turn the stand-in answers at once.
	holdStartTask = "Reply with the one word READY and nothing else. Call no tool."
	// holdGateWords are supervise's words for a phase task that a claim's reported background
	// work, or a turn's report still owed, holds (its noteAdoptionBackgroundHold), at the base
	// commit and at this head alike, the reason one of the two below.
	holdGateWords      = "holds on background activity"
	holdRunningReason  = "background work reported running"
	holdAwaitingReason = "waiting for activity after a turn"
	// holdInTurnWords are supervise's words for a phase task another claim's turn or send holds
	// (its adoptionHeldByTurn).
	holdInTurnWords = "a claim of this issue is in a turn; the phase task waits"
	// holdClearedLine is the daemon's line for a stored report saying no background work runs that
	// ended holds its launch made (supervisor.go's backgroundHoldClearedLine), and holdMessageEnds
	// the sentence every holder's message ends with (daemon.go's backgroundHoldEnds). Each is a
	// literal: the base commit has neither, and the control's run of this driver reads its absence.
	holdClearedLine = "supervise: a report that no background work runs ended the background holds it made; each held claim decides its task again"
	holdMessageEnds = "The daemon sends that task once this work is finished or stopped and a turn of yours has ended."
	// holdOlderClientEnv names the tree whose client row (d) of hold-named reads with: a checkout
	// of the contract before the hold's entry, with its own `bun install --frozen-lockfile`, which
	// background-hold.sh makes and exports.
	holdOlderClientEnv = "BACKGROUND_HOLD_OLDER_CLIENT_ROOT"
	// holdReminderMs is each pane's LEGION_STALL_REMINDER_MS, 4 hours: the phase reminder's timer
	// would start a turn of each phase worker 5 minutes after its last while its phase is owed
	// (packages/pi-shared/src/stall-limits.ts, reminderMs), and no run of this proof lasts this
	// long, so no such turn falls inside a window a step reads.
	holdReminderMs = "14400000"
	// holdGateWithin bounds the wait for a held task's gate line: a start row written from outside
	// the daemon waits for the outbox's sweep (rig.queuePhaseTask).
	holdGateWithin = 2 * time.Minute
	// holdMessageWithin bounds the wait for a holder's message, and holdMessageSettle is how long a
	// step then waits before it counts the messages again, which is several of the runtime's
	// sweeps, each a decision of the held task.
	holdMessageWithin = 2 * time.Minute
	holdMessageSettle = 30 * time.Second
	// holdDecisionWithin is the bound clear-resends holds a clearing report's decision and send to,
	// from the report's receipt.
	holdDecisionWithin = 5 * time.Second
	// holdNoticeSettle is how long a step gives a hold's notice to reach its holder before it waits
	// out the turn the notice may start; a daemon that sends none (the control's) waits it out.
	holdNoticeSettle = 20 * time.Second
	// holdQuietPeriod is clear-resends' observation period and the daemon's probe interval: past
	// the whole run, so no sweep of either comes inside a window.
	holdQuietPeriod = 2 * time.Hour
	// holdLoggedTime is the layout a time attribute of the daemon's log reads in (decodeAttr, which
	// keeps a time as time.Time.String prints it).
	holdLoggedTime = "2006-01-02 15:04:05.999999999 -0700 MST"
)

// holdLive is one run of a background-hold proof: the rig, with its scripted stand-in
// (rig.scripted) and its front to the daemon (rig.daemonFront).
type holdLive struct {
	*rig
}

// startHoldRig starts the rig every case of this proof runs on: the scripted stand-in, the front
// to the daemon, and the runtime's observation period observeEvery (zero for its own), with each
// pane's phase reminder timer put past the run (holdReminderMs).
func startHoldRig(t *testing.T, observeEvery time.Duration) *holdLive {
	t.Helper()
	r := startRig(t, rigOptions{script: backgroundHoldScript, model: rigModelStandin, scripted: true, daemonFront: true,
		observeEvery: observeEvery})
	r.rt.environment = append(r.rt.environment, "LEGION_STALL_REMINDER_MS="+holdReminderMs)
	return &holdLive{rig: r}
}

// holdSeed is an issue in implementing whose implementer, and each of others beside it, is seeded
// mid-launch with the start task.
func holdSeed(issue string, others ...claim.Role) rigSeed {
	return rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: holdStartTask, others: others}
}

// TestBackgroundHoldIsNamedLive is hold-named: the implementer of an issue holds a phase task its
// tester's `async` bash job holds (a); the implementer of another holds one its own `task`
// subagent holds (b); the tester's job ends, its report says nothing runs while that job's result
// holds the task in a turn of its own (c); and a client of the contract before the hold's entry
// reads (b)'s hold (d).
func TestBackgroundHoldIsNamedLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	h := startHoldRig(t, 0)
	shared, own := h.cfg.Project+"-1", h.cfg.Project+"-2"
	h.seed(holdSeed(shared, claim.RoleTester), holdSeed(own))
	h.boot()
	h.started(h.token(shared, claim.RoleImplementer), h.token(shared, claim.RoleTester), h.token(own, claim.RoleImplementer))
	var job holdJob
	var subagent *heldRequest
	h.step("the-testers-async-job-is-named-on-the-implementers-task", func() { job = h.namedForAnotherClaim(shared) })
	h.step("the-implementers-own-subagent-is-named-on-its-own-task", func() { subagent = h.namedForItsOwnWork(own) })
	h.step("a-cleared-hold-leaves-the-task-to-another-turn", func() { h.clearedUnderATurn(shared, job) })
	h.step("an-older-client-is-served-the-task-without-the-hold", func() { h.olderClientReads(own, subagent) })
}

// TestBackgroundHoldHolderIsToldLive keeps holder replacement on a separate issue so it cannot
// change the holder or task used by the refresh, changed-kinds and re-entry rows.
func TestBackgroundHoldHolderIsToldLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	h := startHoldRig(t, 0)
	shared, own, owed, replacement := h.cfg.Project+"-1", h.cfg.Project+"-2", h.cfg.Project+"-3", h.cfg.Project+"-4"
	h.seed(holdSeed(shared, claim.RoleTester), holdSeed(own), holdSeed(owed, claim.RoleTester),
		holdSeed(replacement, claim.RoleTester, claim.RolePlanner))
	h.boot()
	h.started(h.token(shared, claim.RoleImplementer), h.token(shared, claim.RoleTester), h.token(own, claim.RoleImplementer),
		h.token(owed, claim.RoleImplementer), h.token(owed, claim.RoleTester), h.token(replacement, claim.RoleImplementer),
		h.token(replacement, claim.RoleTester), h.token(replacement, claim.RolePlanner))
	told := &holdTold{}
	h.step("the-testers-async-job-tells-the-tester-once", func() { *told = h.toldOnce(shared) })
	h.step("later-decisions-and-a-restart-tell-nothing-more", func() { h.toldNothingMoreForDecisions(told) })
	h.step("a-refreshed-report-tells-nothing-more", func() { h.toldNothingMoreForARefresh(told) })
	h.step("a-replacement-holder-at-the-same-kinds-is-told-once", func() { h.toldOnceMoreForAReplacementHolder(replacement) })
	h.step("new-kinds-tell-the-holder-once-more", func() { h.toldOnceMoreForNewKinds(told) })
	h.step("a-hold-that-clears-and-comes-back-tells-once-more", func() { h.toldOnceMoreWhenItComesBack(told) })
	h.step("the-implementers-own-subagent-tells-it-its-own-work-holds-its-own-task", func() { h.toldOfItsOwnWork(own) })
	h.step("a-turn-whose-report-is-owed-holds-for-the-grace-and-tells-nothing", func() { h.toldNothingWhileAReportIsOwed(owed) })
}

// TestBackgroundHoldClearDecidesLive is clear-resends. Every report that holds or clears is posted
// by this driver as the claim's session, while every worker is idle and past its last turn's
// report grace, with the runtime's observation period and the daemon's probe interval past the run
// (holdQuietPeriod), so what decides inside a window is the clearing report and nothing else, and
// each window is read for a turn, an observation, a probe or a pane's post (quietWindow). The first
// issue's tester holds its implementer's task in rows (a), (c) and (d), where its planner's turn
// is the other turn of (c); the second's implementer holds its own task and its tester's (b). The
// other turn is a planner's, not a reviewer's: a reviewer launches only at a recorded pull
// request's head (specs' reviewCommits), and the rig's issues record none.
func TestBackgroundHoldClearDecidesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	h := startHoldRig(t, holdQuietPeriod)
	h.cfg.ProbeInterval = holdQuietPeriod
	shared, both := h.cfg.Project+"-1", h.cfg.Project+"-2"
	h.seed(holdSeed(shared, claim.RoleTester, claim.RolePlanner), holdSeed(both, claim.RoleTester))
	h.boot()
	h.started(h.token(shared, claim.RoleImplementer), h.token(shared, claim.RoleTester), h.token(shared, claim.RolePlanner),
		h.token(both, claim.RoleImplementer), h.token(both, claim.RoleTester))
	// Each holder's real job runs to the end of the run: nothing writes the file it waits for.
	h.startsAJob(h.token(shared, claim.RoleTester), h.jobFile(shared, "tester"), "UNREACHED-"+randomSuffix(t))
	h.startsAJob(h.token(both, claim.RoleImplementer), h.jobFile(both, "implementer"), "UNREACHED-"+randomSuffix(t))
	h.step("a-clearing-report-sends-the-held-task", func() { h.clearSendsTheTask(shared) })
	h.step("one-clearing-report-decides-both-claims-it-held", func() { h.clearDecidesBoth(both) })
	h.step("a-clear-under-another-turn-decides-and-the-task-goes-at-its-end", func() { h.clearUnderAnotherTurn(shared) })
	h.step("a-report-of-a-claim-that-held-nothing-decides-nothing", func() { h.clearOfNoHold(shared) })
}

// ---- hold-named ---------------------------------------------------------------------------------

// holdJob is the `async` bash job a step started for a holder: the file whose existence ends it,
// the word its output echoes, which the turn of Oh My Pi's own its result starts carries, and the
// delivery of the phase task it held.
type holdJob struct {
	file, done, delivery string
}

// namedForAnotherClaim is row (a): the tester starts a job, its report of it reaches the store,
// and then the implementer is queued a phase task. The task reaches the hold (gate), and the
// implementer's pendingTask names the hold, the tester, the kind async-job and the report's time,
// through the client's read_state (pending-hold) and its read_record (record-hold).
func (h *holdLive) namedForAnotherClaim(issue string) holdJob {
	tester := h.token(issue, claim.RoleTester)
	suffix := randomSuffix(h.t)
	job := holdJob{file: h.jobFile(issue, suffix), done: "JOB-DONE-" + suffix}
	reported := h.startsAJob(tester, job.file, job.done)
	from := h.daemon.count()
	job.delivery = h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the checked change. NAMED-"+suffix)
	h.awaitGate("gate", from, job.delivery, tester, holdRunningReason)
	reports := []activityRow{reported, h.stored(tester)}
	state := h.pendingVia("", "state", issue, claim.RoleImplementer, "pending-hold")
	hold := h.holdNamed("pending-hold", "read_state", state.parsed, claim.RoleTester, []string{"async-job"}, reports)
	record := h.pendingVia("", "record", issue, claim.RoleImplementer, "record-hold")
	h.holdNamed("record-hold", "read_record", record.parsed, claim.RoleTester, []string{"async-job"}, reports)
	h.note("through the client, read_state and read_record name the implementer's held task's hold: role %s, kinds %v, since %s (the tester's report)",
		hold.Role, hold.Kinds, hold.Since)
	return job
}

// namedForItsOwnWork is row (b): the implementer starts a `task` subagent, whose own model request
// the stand-in holds, so it runs, and once its report of it reaches the store the implementer is
// queued a phase task. The task reaches the hold (gate), and its pendingTask names the implementer
// itself, the kind subagent and the report's time, through read_state and read_record (own-hold).
// The subagent runs on into row (d), which lets it go.
func (h *holdLive) namedForItsOwnWork(issue string) *heldRequest {
	implementer := h.token(issue, claim.RoleImplementer)
	suffix := randomSuffix(h.t)
	subagent := h.startsASubagent(implementer, "OWN-SUBAGENT-"+suffix)
	reported := h.stored(implementer)
	from := h.daemon.count()
	delivery := h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the checked change. OWN-"+suffix)
	h.awaitGate("gate", from, delivery, implementer, holdRunningReason)
	reports := []activityRow{reported, h.stored(implementer)}
	for _, read := range []string{"state", "record"} {
		pending := h.pendingVia("", read, issue, claim.RoleImplementer, "own-hold")
		hold := h.holdNamed("own-hold", "read_"+read, pending.parsed, claim.RoleImplementer, []string{"subagent"}, reports)
		h.note("through the client's read_%s, the implementer's own task is held by its own work: role %s, kinds %v, since %s",
			read, hold.Role, hold.Kinds, hold.Since)
	}
	return subagent
}

// clearedUnderATurn is row (c): the step ends row (a)'s job, whose result starts a turn of Oh My
// Pi's own that the stand-in holds open, and the tester's report that nothing runs reaches the
// store while that turn runs (cleared-report). The implementer still holds its task
// (still-pending), and the hold is gone from it (hold-gone), through read_state and read_record.
// Once the turn is let go, the task is sent after its end (sent-after-turn).
func (h *holdLive) clearedUnderATurn(issue string, job holdJob) {
	if job.delivery == "" {
		h.fails("premise", "row (a) left no held task on %s, so there is no hold to clear", issue)
	}
	implementer, tester := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester)
	own := h.scripted.hold(promptCarrying(job.done))
	defer own.let()
	reported := h.stored(tester)
	if err := os.WriteFile(job.file, nil, 0o600); err != nil {
		h.t.Fatalf("end the tester's job, writing %s: %v", job.file, err)
	}
	arrived := h.awaitHeld(own, "the turn of Oh My Pi's own the job's result starts", time.Minute)
	cleared, ok := h.awaitStored(tester, 30*time.Second, func(a activityRow) bool { return !a.running && a.at.After(reported.at) })
	if !ok {
		h.fails("cleared-report", "the tester's report that nothing runs did not reach the store within 30s of the job's end, while its own turn ran (last: %s)", cleared)
	}
	h.note("the job ended; its result started a turn of the tester's own at %s, held open, and the tester's report that nothing runs reached the store: %s",
		clockAt(arrived), cleared)
	for _, read := range []string{"state", "record"} {
		h.awaitPendingWithoutHold(read, issue, claim.RoleImplementer, 30*time.Second)
	}
	own.let()
	ended, ok := h.awaitTurnFrame(tester, shimwire.TypeAgentEnd, arrived, time.Minute)
	if !ok {
		h.t.Fatalf("the tester's turn of its own did not end within a minute of the stand-in letting it go")
	}
	sent, ok := h.awaitSent(implementer, job.delivery, arrived, ended.Add(time.Minute))
	if !ok || sent.Before(ended) {
		h.fails("sent-after-turn", "the implementer's task %s was sent at %s, want once the tester's turn ended at %s", job.delivery, clockAt(sent), clockAt(ended))
	}
	h.note("the tester's turn ended at %s and the implementer's task went at %s", clockAt(ended), clockAt(sent))
	h.quiet(implementer, 2*time.Minute)
}

// olderClientReads is row (d): with row (b)'s hold standing (hold-stands, as this checkout's
// client reads it), the client of the tree holdOlderClientEnv names, which states the contract
// before the hold's entry (older-contract), reads read_state and read_record. Each parse succeeds
// (older-parse), and the daemon served the implementer's pendingTask without the hold
// (older-served), as the body showed before that client's parser read it. It then lets row (b)'s
// subagent go.
func (h *holdLive) olderClientReads(issue string, subagent *heldRequest) {
	if subagent != nil {
		defer subagent.let()
	}
	tree := os.Getenv(holdOlderClientEnv)
	if tree == "" {
		h.fails("older-client", "%s is unset: %s sets it to a checkout of the contract before the hold's entry, with its own bun install", holdOlderClientEnv, backgroundHoldScript)
	}
	head := h.pendingVia("", "state", issue, claim.RoleImplementer, "hold-stands")
	if _, held := holdIn(head.parsed); !held {
		h.fails("hold-stands", "this checkout's client reads the implementer's pendingTask with no hold (%s), so an older client's read of it shows nothing", head.parsed)
	}
	for _, read := range []string{"state", "record"} {
		older := h.holdClient(tree, read, map[string]any{"issue": issue})
		if !older.OK {
			h.fails("older-parse", "the client of %s, at contract %d, threw %s on read_%s (status %v, code %v): %s",
				tree, older.Contract, older.Error, read, older.Status, older.Code, older.Message)
		}
		daemonContract, err := strconv.Atoi(older.DaemonContract)
		if err != nil || older.Contract >= daemonContract {
			h.fails("older-contract", "the client of %s states contract %d and the daemon's answer names %q: the client is not of a contract before this daemon's", tree, older.Contract, older.DaemonContract)
		}
		served, parsed := pendingIn(older.Served, claim.RoleImplementer), pendingIn(older.Answer, claim.RoleImplementer)
		if absent(served) || absent(parsed) {
			h.fails("older-served", "read_%s at contract %d served the implementer's pendingTask %s and its parser returned %s, want both present", read, older.Contract, served, parsed)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(served, &keys); err != nil {
			h.fails("older-served", "decode the served pendingTask %s: %v", served, err)
		}
		if _, held := keys["backgroundHold"]; held {
			h.fails("older-served", "read_%s served a caller at contract %d, below the hold's entry, the pendingTask %s, with the hold", read, older.Contract, served)
		}
		h.note("read_%s at contract %d (the daemon's %d): served the pendingTask %s, without the hold, and the client's parser read it",
			read, older.Contract, daemonContract, served)
	}
}

// holdNamed holds that pending, the held claim's pendingTask as the client's parser returned it
// from read, names a hold of holder (its `role`, the holder's agent name) and kinds, since the
// time of one of reports, and fails the step at assertion otherwise. It answers the hold.
func (h *holdLive) holdNamed(assertion, read string, pending json.RawMessage, holder claim.Role, kinds []string, reports []activityRow) wireHold {
	h.t.Helper()
	if absent(pending) {
		h.fails(assertion, "through the client's %s the held claim holds no pendingTask", read)
	}
	hold, held := holdIn(pending)
	if !held {
		h.fails(assertion, "through the client's %s the held claim's pendingTask names no hold: %s", read, pending)
	}
	if hold.Role != string(holder) || !slices.Equal(hold.Kinds, kinds) {
		h.fails(assertion, "through the client's %s the hold names role %q and kinds %v, want %s and %v", read, hold.Role, hold.Kinds, holder, kinds)
	}
	since, err := time.Parse(time.RFC3339Nano, hold.Since)
	if err != nil || !slices.ContainsFunc(reports, func(report activityRow) bool { return report.at.Equal(since) }) {
		h.fails(assertion, "through the client's %s the hold is since %q, want the time of the holder's report, one of %v", read, hold.Since, reports)
	}
	return hold
}

// awaitPendingWithoutHold waits, through the client's read (state or record), for role's claim of
// issue to hold its pendingTask with no hold in it, failing the step at still-pending where the
// task is gone and at hold-gone where the hold still stands after within.
func (h *holdLive) awaitPendingWithoutHold(read, issue string, role claim.Role, within time.Duration) {
	h.t.Helper()
	var last clientPending
	if !testwait.Holds(within, time.Second, func() bool {
		last = h.pendingVia("", read, issue, role, "still-pending")
		if absent(last.parsed) {
			h.fails("still-pending", "through the client's read_%s the held claim holds no pendingTask: its task went while another claim's turn held it", read)
		}
		_, held := holdIn(last.parsed)
		return !held
	}) {
		h.fails("hold-gone", "through the client's read_%s the pendingTask still names the hold %s after %s", read, last.parsed, within)
	}
	h.note("through the client's read_%s the implementer still holds its task, and the hold is gone from it: %s", read, last.parsed)
}

// ---- holder-told --------------------------------------------------------------------------------

// holdTold is what holder-told's rows on its first issue pass on: the issue, row (a)'s job and held
// task, and row (d2)'s subagent.
type holdTold struct {
	issue    string
	job      holdJob
	subagent *heldRequest
}

// rowALeftATask fails the step at premise where row (a) left no held task on c's issue: rows (b)
// to (d) read the hold that task met.
func (h *holdLive) rowALeftATask(c *holdTold) {
	h.t.Helper()
	if c.job.delivery == "" {
		h.fails("premise", "row (a) left no held task on %s", c.issue)
	}
}

// toldOnce is row (a): with the tester's role held by a live session (role-holder), its job holds
// the implementer's phase task (gate), and one message reaches the tester's role topic about it,
// and no second one in holdMessageSettle (one-message): one that names the implementer's task, the
// kind async-job, and that the task goes once the job is finished or stopped and a turn has ended
// (message-words). The stored message is kept in the evidence as
// stored-background-hold-message.json.
func (h *holdLive) toldOnce(issue string) holdTold {
	tester := h.token(issue, claim.RoleTester)
	session, told := h.toldSoFar(tester, issue)
	suffix := randomSuffix(h.t)
	c := holdTold{issue: issue, job: holdJob{file: h.jobFile(issue, suffix), done: "JOB-DONE-" + suffix}}
	h.startsAJob(tester, c.job.file, c.job.done)
	from := h.daemon.count()
	c.job.delivery = h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the told change. TOLD-"+suffix)
	h.awaitGate("gate", from, c.job.delivery, tester, holdRunningReason)
	messages := h.oneMoreMessage("one-message", session, tester, issue, told,
		"no message about %s's held task reached the role topic of %s's live holder, session %s, within %s of the hold",
		issue, tester, session, holdMessageWithin)
	if len(messages) != told+1 {
		h.fails("one-message", "%d messages about %s's held task reached the tester's role topic, want one: %v", len(messages)-told, issue, bodies(messages[told:]))
	}
	message := messages[told]
	words := fmt.Sprintf("Your background work (async-job) holds the %s's %s task of %s since ", claim.RoleImplementer, phase.Implementing, issue)
	if !strings.HasPrefix(message.body, words) || !strings.HasSuffix(message.body, holdMessageEnds) {
		h.fails("message-words", "the message reads %q, want it to open %q and end %q", message.body, words, holdMessageEnds)
	}
	writeProofFile(h.t, filepath.Join(h.evidence, "stored-background-hold-message.json"), string(message.data))
	h.note("one message reached %s's role topic, stored for session %s at sequence %d at %s, kept as stored-background-hold-message.json: %s",
		tester, session, message.seq, clockAt(message.at), message.body)
	return c
}

// toldNothingMoreForDecisions is row (b): the runtime hands the daemon three more observations of
// the implementer's process, each a decision of its held task (supervise's observe, decided-again);
// the daemon restarts and the new daemon decides the task again (decided-after-restart, its gate
// line); and no second message reaches the tester's role topic (no-second-message).
func (h *holdLive) toldNothingMoreForDecisions(c *holdTold) {
	h.rowALeftATask(c)
	implementer, tester := h.token(c.issue, claim.RoleImplementer), h.token(c.issue, claim.RoleTester)
	session, told := h.toldSoFar(tester, c.issue)
	was, _ := h.rt.observations(implementer)
	var now int
	if !testwait.Holds(time.Minute, 200*time.Millisecond, func() bool { now, _ = h.rt.observations(implementer); return now >= was+3 }) {
		h.fails("decided-again", "the runtime handed the daemon %d observations of %s's process in a minute, want 3 or more: each decides its held task", now-was, implementer)
	}
	from := h.daemon.count()
	stopped, serving := h.restartDaemon()
	h.note("the runtime handed the daemon %d more observations of the implementer's process; the daemon stopped at %s and served again at %s",
		now-was, clockAt(stopped), clockAt(serving))
	h.awaitGate("decided-after-restart", from, c.job.delivery, tester, holdRunningReason)
	session = h.liveHolder(tester)
	h.noMoreMessages("no-second-message", session, tester, c.issue, told,
		"%d more messages about the same hold reached the tester's role topic: %v")
	h.note("no second message about the hold reached the tester's role topic over the decisions and the restart")
}

// toldNothingMoreForARefresh is row (c): the tester's report is refreshed, a newer report of the
// same launch with the same kinds, which the store takes (refreshed); the implementer's held task
// is decided again after it, at two more of the runtime's observations (decided-again), and keeps
// its hold with the start of the report that opened it (same-episode); and no second message comes
// (no-second-message). The driver posts the refresh as the tester's session, as clear-resends posts
// its reports: the row opens no hold, it reads what the daemon does with a refreshed report, and a
// pane sends one between turns only when its content changed.
func (h *holdLive) toldNothingMoreForARefresh(c *holdTold) {
	h.rowALeftATask(c)
	implementer, tester := h.token(c.issue, claim.RoleImplementer), h.token(c.issue, claim.RoleTester)
	session, told := h.toldSoFar(tester, c.issue)
	opened, held := holdIn(h.pendingVia("", "state", c.issue, claim.RoleImplementer, "same-episode").parsed)
	if !held || opened.Role != string(claim.RoleTester) {
		h.fails("premise", "the implementer's task names no hold of the tester before the refresh: %+v", opened)
	}
	before := h.stored(tester)
	h.post(tester, true, "async-job")
	refreshed, ok := h.awaitStored(tester, time.Minute, func(a activityRow) bool {
		return a.at.After(before.at) && a.running && slices.Equal(a.kinds, []string{"async-job"})
	})
	if !ok {
		h.fails("refreshed", "no newer report naming the same kinds reached the store after the posted refresh: was %s, now %s", before, refreshed)
	}
	was, _ := h.rt.observations(implementer)
	var now int
	if !testwait.Holds(time.Minute, 200*time.Millisecond, func() bool { now, _ = h.rt.observations(implementer); return now >= was+2 }) {
		h.fails("decided-again", "the runtime handed the daemon %d observations of %s's process in a minute after the refresh, want 2 or more: each decides its held task", now-was, implementer)
	}
	kept, held := holdIn(h.pendingVia("", "state", c.issue, claim.RoleImplementer, "same-episode").parsed)
	if !held || kept.Role != opened.Role || kept.Since != opened.Since || !slices.Equal(kept.Kinds, opened.Kinds) {
		h.fails("same-episode", "after the refresh the implementer's task holds %+v, want the episode it held before, %+v", kept, opened)
	}
	h.noMoreMessages("no-second-message", session, tester, c.issue, told,
		"%d more messages reached the tester's role topic after its refreshed report: %v")
	h.note("the tester's report was refreshed, %s; %d observations decided the held task after it, its hold still started at %s, and no second message came",
		refreshed, now-was, kept.Since)
}

func (h *holdLive) toldOnceMoreForAReplacementHolder(issue string) {
	implementer, tester, planner := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester), h.token(issue, claim.RolePlanner)
	oldSession, oldTold := h.toldSoFar(tester, issue)
	newSession, newTold := h.toldSoFar(planner, issue)
	if oldSession == newSession {
		h.fails("different-sessions", "the tester and planner both hold their roles as session %s, want different live workers", oldSession)
	}
	suffix := randomSuffix(h.t)
	job := holdJob{file: h.jobFile(issue, "former-"+suffix), done: "FORMER-HOLDER-DONE-" + suffix}
	h.startsAJob(tester, job.file, job.done)
	queued := time.Now()
	from := h.daemon.count()
	delivery := h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the replacement change. REPLACEMENT-"+suffix)
	h.awaitGate("gate", from, delivery, tester, holdRunningReason)
	initial := h.oneMoreMessage("initial-message", oldSession, tester, issue, oldTold,
		"no message about the initial hold reached the tester's role topic within %s", holdMessageWithin)
	if len(initial) != oldTold+1 {
		h.fails("initial-message", "%d messages reached the tester's role topic, want one: %v", len(initial)-oldTold, bodies(initial[oldTold:]))
	}
	// Overlapping jobs keep the task held throughout the switch; starting the planner's second
	// leaves only the tester eligible when the task first meets the hold.
	h.startsAJob(planner, h.jobFile(issue, "replacement-"+suffix), "REPLACEMENT-HOLDER-DONE-"+suffix)
	h.pastGrace(implementer, tester, planner)
	reported := h.stored(tester)
	replacement := h.stored(planner)
	if !reported.running || !replacement.running || !slices.Equal(reported.kinds, []string{"async-job"}) ||
		!slices.Equal(replacement.kinds, reported.kinds) {
		h.fails("same-kinds", "before replacement the tester reports %s and the planner reports %s, want both running async-job alone", reported, replacement)
	}
	opening := h.pendingVia("", "state", issue, claim.RoleImplementer, "same-task").parsed
	queuedBefore := queuedAtOf(opening)
	first, held := holdIn(opening)
	if queuedBefore == "" || !held || first.Role != string(claim.RoleTester) || !slices.Equal(first.Kinds, reported.kinds) {
		h.fails("initial-holder", "with both jobs running the implementer's pendingTask is %s, want the original tester's async-job hold with a queuedAt", opening)
	}
	if pending := h.claim(implementer).Pending; pending == nil || pending.ID != delivery {
		h.fails("same-task", "before replacement the implementer holds %+v, want delivery %s", pending, delivery)
	}
	if messages := h.holdMessages(newSession, planner, issue); len(messages) != newTold {
		h.fails("initial-holder", "the planner received a hold message before replacing the tester: %v", bodies(messages[newTold:]))
	}
	holders := [...]struct {
		token   claim.Token
		session string
	}{{tester, oldSession}, {planner, newSession}}
	for _, holder := range holders {
		if live := h.liveHolder(holder.token); live != holder.session || h.claim(holder.token).Session != holder.session {
			h.fails("same-sessions", "%s's live role holder is %s, want its original worker session %s", holder.token, live, holder.session)
		}
	}
	from = h.daemon.count()
	switched := time.Now()
	if err := os.WriteFile(job.file, nil, 0o600); err != nil {
		h.t.Fatalf("end the former holder's job, writing %s: %v", job.file, err)
	}
	h.mustStored(tester, "its newer report that the former holder's job ended", func(a activityRow) bool {
		return !a.running && a.at.After(reported.at)
	})
	h.awaitGate("replacement-gate", from, delivery, planner, holdRunningReason)
	messages := h.oneMoreMessage("replacement-message", newSession, planner, issue, newTold,
		"no message about the replacement hold reached the planner's role topic within %s", holdMessageWithin)
	words := fmt.Sprintf("Your background work (async-job) holds the %s's %s task of %s since ", claim.RoleImplementer, phase.Implementing, issue)
	if len(messages) != newTold+1 || !strings.HasPrefix(messages[newTold].body, words) ||
		messages[newTold].seq <= initial[oldTold].seq || messages[newTold].at.Before(switched) {
		h.fails("replacement-message", "want one new async-job hold message to the planner after the switch at %s, following the tester's sequence %d; got %v",
			clockAt(switched), initial[oldTold].seq, bodies(messages[newTold:]))
	}
	if former := h.holdMessages(oldSession, tester, issue); len(former) != oldTold+1 {
		h.fails("former-holder-not-told", "%d new messages reached the former holder's role topic after its initial notice: %v",
			len(former)-oldTold-1, bodies(former[oldTold+1:]))
	}
	for _, holder := range holders {
		if live := h.liveHolder(holder.token); live != holder.session || h.claim(holder.token).Session != holder.session {
			h.fails("same-sessions", "after replacement %s's live role holder is %s, want its original worker session %s", holder.token, live, holder.session)
		}
	}
	if pending := h.claim(implementer).Pending; pending == nil || pending.ID != delivery {
		h.fails("same-task", "after replacement the implementer holds %+v, want the same delivery %s", pending, delivery)
	}
	for _, read := range []string{"state", "record"} {
		pending := h.pendingVia("", read, issue, claim.RoleImplementer, "same-task").parsed
		if absent(pending) || queuedAtOf(pending) != queuedBefore {
			h.fails("same-task", "after replacement read_%s names pendingTask %s, want the task queued at %s", read, pending, queuedBefore)
		}
		current, held := holdIn(pending)
		if !held || current.Role != string(claim.RolePlanner) || !slices.Equal(current.Kinds, first.Kinds) {
			h.fails("replacement-holder", "after replacement read_%s names hold %+v, want the planner with the original kinds %v", read, current, first.Kinds)
		}
	}
	if current := h.stored(planner); !current.running || !slices.Equal(current.kinds, replacement.kinds) {
		h.fails("same-kinds", "after replacement the planner reports %s, want its running report's unchanged kinds %v", current, replacement.kinds)
	}
	if sent, ok := h.sentAfter(implementer, delivery, queued); ok {
		h.fails("same-task", "delivery %s was sent at %s while its holder was replaced", delivery, clockAt(sent))
	}
	h.note("delivery %s stayed pending, queued at %s, as its holder changed from %s (live session %s) to %s (live session %s), both reporting async-job; no new message reached the tester, and the planner received %v",
		delivery, queuedBefore, tester, oldSession, planner, newSession, bodies(messages[newTold:]))
}

func (h *holdLive) toldOnceMoreForNewKinds(c *holdTold) {
	h.rowALeftATask(c)
	implementer, tester := h.token(c.issue, claim.RoleImplementer), h.token(c.issue, claim.RoleTester)
	session, told := h.toldSoFar(tester, c.issue)
	opening := h.pendingVia("", "state", c.issue, claim.RoleImplementer, "same-task").parsed
	queuedBefore := queuedAtOf(opening)
	first, held := holdIn(opening)
	if queuedBefore == "" || !held || first.Role != string(claim.RoleTester) || !slices.Equal(first.Kinds, []string{"async-job"}) {
		h.fails("premise", "before the kinds change the implementer's pendingTask is %s, want the tester's async-job hold with a queuedAt", opening)
	}
	if reported := h.stored(tester); !reported.running || !slices.Equal(reported.kinds, first.Kinds) {
		h.fails("premise", "before the kinds change the tester reports %s, want its running async-job report", reported)
	}
	if pending := h.claim(implementer).Pending; pending == nil || pending.ID != c.job.delivery {
		h.fails("same-task", "before the kinds change the implementer holds %+v, want delivery %s", pending, c.job.delivery)
	}
	if h.claim(tester).Session != session {
		h.fails("same-holder", "the tester's live role holder %s is not its current worker session", session)
	}
	changed := time.Now()
	c.subagent = h.startsASubagent(tester, "NEW-KINDS-"+randomSuffix(h.t))
	h.mustStored(tester, "its report to name both kinds", func(a activityRow) bool {
		return a.running && slices.Equal(a.kinds, []string{"async-job", "subagent"})
	})
	messages := h.oneMoreMessage("new-kinds-message", session, tester, c.issue, told,
		"no message about the hold's new kinds reached the tester's role topic within %s", holdMessageWithin)
	if len(messages) != told+1 || !strings.Contains(messages[len(messages)-1].body, "(async-job, subagent)") {
		h.fails("new-kinds-message", "%d messages reached the tester's role topic for the new kinds, want one naming both: %v", len(messages)-told, bodies(messages[told:]))
	}
	if live := h.liveHolder(tester); live != session || h.claim(tester).Session != session {
		h.fails("same-holder", "after the kinds change the tester's live role holder is %s, want its original worker session %s", live, session)
	}
	if pending := h.claim(implementer).Pending; pending == nil || pending.ID != c.job.delivery {
		h.fails("same-task", "after the kinds change the implementer holds %+v, want the same delivery %s", pending, c.job.delivery)
	}
	for _, read := range []string{"state", "record"} {
		pending := h.pendingVia("", read, c.issue, claim.RoleImplementer, "same-task").parsed
		if absent(pending) || queuedAtOf(pending) != queuedBefore {
			h.fails("same-task", "after the kinds change read_%s names pendingTask %s, want the task queued at %s", read, pending, queuedBefore)
		}
		current, held := holdIn(pending)
		if !held || current.Role != first.Role || !slices.Equal(current.Kinds, []string{"async-job", "subagent"}) {
			h.fails("same-holder", "after the kinds change read_%s names hold %+v, want the same tester with async-job and subagent", read, current)
		}
	}
	if sent, ok := h.sentAfter(implementer, c.job.delivery, changed); ok {
		h.fails("same-task", "delivery %s was sent at %s while its kinds changed", c.job.delivery, clockAt(sent))
	}
	h.note("delivery %s stayed pending, queued at %s, and the tester kept the hold as live session %s while its kinds changed from %v to [async-job subagent]; one more message reached its role topic: %v",
		c.job.delivery, queuedBefore, session, first.Kinds, bodies(messages[told:]))
}

// toldOnceMoreWhenItComesBack is row (e). Row (d2)'s subagent ends first, and its kinds leaving the
// report are new kinds again, whose message comes before the count this row reads. Then the job
// ends, its result starts a turn of Oh My Pi's own that the stand-in holds, and while it runs the
// report says nothing runs and the hold leaves the implementer's task (hold-gone). The stand-in
// then answers that turn with a second job, and holds the turn open until the job's report holds
// the task again (returned), so the turn's end meets that hold rather than a task with none; then
// one new message reaches the tester's role topic (one-new-message). The task that comes back
// under the hold is the one row (a) queued, never sent between and still queued at the same moment
// (same-task), and its hold starts at the second job's report, not at the first's (new-episode).
func (h *holdLive) toldOnceMoreWhenItComesBack(c *holdTold) {
	if c.job.delivery == "" || c.subagent == nil {
		h.fails("premise", "rows (a) and (d) left no held task and subagent on %s", c.issue)
	}
	implementer, tester := h.token(c.issue, claim.RoleImplementer), h.token(c.issue, claim.RoleTester)
	session := h.liveHolder(tester)
	c.subagent.let()
	h.mustStored(tester, "its report to name the job alone once the subagent ended", func(a activityRow) bool {
		return a.running && slices.Equal(a.kinds, []string{"async-job"})
	})
	h.quiet(tester, 2*time.Minute)
	time.Sleep(holdMessageSettle)
	told := len(h.holdMessages(session, tester, c.issue))
	opening := h.pendingVia("", "state", c.issue, claim.RoleImplementer, "same-task").parsed
	queuedBefore := queuedAtOf(opening)
	first, _ := holdIn(opening)
	suffix := randomSuffix(h.t)
	again := holdJob{file: h.jobFile(c.issue, suffix), done: "JOB-DONE-" + suffix}
	turn := h.holdThenCall(promptCarrying(c.job.done), "bash", map[string]any{"command": jobCommand(again), "async": true, "timeout": 0})
	defer turn.let()
	// The request that goes on with that turn once the second job has started: held until the
	// job's report is stored, so the turn does not end before the report that holds the task.
	started := h.scripted.hold(turnContinuing(c.job.done))
	defer started.let()
	reported := h.stored(tester)
	if err := os.WriteFile(c.job.file, nil, 0o600); err != nil {
		h.t.Fatalf("end the tester's job, writing %s: %v", c.job.file, err)
	}
	h.awaitHeld(turn, "the turn of Oh My Pi's own the job's result starts", time.Minute)
	if cleared, ok := h.awaitStored(tester, 30*time.Second, func(a activityRow) bool { return !a.running && a.at.After(reported.at) }); !ok {
		h.fails("hold-gone", "the tester's report that nothing runs did not reach the store within 30s of the job's end (last: %s)", cleared)
	}
	h.awaitPendingWithoutHold("state", c.issue, claim.RoleImplementer, 30*time.Second)
	turn.let()
	h.awaitHeld(started, "the request that goes on with the turn once the second job has started", time.Minute)
	back, ok := h.awaitStored(tester, time.Minute, func(a activityRow) bool { return a.running && slices.Contains(a.kinds, "async-job") })
	if !ok {
		h.fails("returned", "the tester's report of its second job did not reach the store within a minute (last: %s)", back)
	}
	started.let()
	messages := h.oneMoreMessage("one-new-message", session, tester, c.issue, told,
		"no new message reached the tester's role topic within %s of the hold coming back", holdMessageWithin)
	if len(messages) != told+1 {
		h.fails("one-new-message", "%d new messages reached the tester's role topic once the hold came back, want one: %v", len(messages)-told, bodies(messages[told:]))
	}
	if sent, ok := h.sentAfter(implementer, c.job.delivery, reported.at); ok {
		h.fails("same-task", "the implementer's task %s was sent at %s, between the clear and the hold's return", c.job.delivery, clockAt(sent))
	}
	pending := h.pendingVia("", "state", c.issue, claim.RoleImplementer, "same-task").parsed
	if queued := queuedAtOf(pending); absent(pending) || queued != queuedBefore {
		h.fails("same-task", "the implementer's pendingTask is %s, want the task queued at %s still held", pending, queuedBefore)
	}
	returned, held := holdIn(pending)
	if !held || returned.Role != string(claim.RoleTester) || returned.Since == first.Since {
		h.fails("new-episode", "the implementer's task holds %+v once the hold came back, want the tester's hold starting at its second job's report, not at %s", returned, first.Since)
	}
	h.note("the hold cleared under the tester's own turn and came back with its second job on the same task, queued at %s: its hold now starts at %s, and one new message came: %s",
		queuedBefore, returned.Since, messages[told].body)
}

// queuedAtOf is a pendingTask's `queuedAt` as the wire carries it, "" where it names none.
func queuedAtOf(pending json.RawMessage) string {
	var task struct {
		QueuedAt string `json:"queuedAt"`
	}
	if absent(pending) || json.Unmarshal(pending, &task) != nil {
		return ""
	}
	return task.QueuedAt
}

// toldOfItsOwnWork is row (f): the implementer's own subagent holds its own phase task (gate), and
// one message reaches the implementer's role topic, saying that its own work holds its own task
// (own-message).
func (h *holdLive) toldOfItsOwnWork(issue string) {
	implementer := h.token(issue, claim.RoleImplementer)
	session, told := h.toldSoFar(implementer, issue)
	suffix := randomSuffix(h.t)
	subagent := h.startsASubagent(implementer, "OWN-TOLD-"+suffix)
	defer subagent.let()
	from := h.daemon.count()
	delivery := h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the told change. OWN-TOLD-TASK-"+suffix)
	h.awaitGate("gate", from, delivery, implementer, holdRunningReason)
	messages := h.oneMoreMessage("own-message", session, implementer, issue, told,
		"no message reached the implementer's role topic within %s of its own work holding its own task", holdMessageWithin)
	words := fmt.Sprintf("Your own background work (subagent) holds your own %s task of %s since ", phase.Implementing, issue)
	if len(messages) != told+1 || !strings.HasPrefix(messages[told].body, words) || !strings.HasSuffix(messages[told].body, holdMessageEnds) {
		h.fails("own-message", "%d messages reached the implementer's role topic, want one opening %q: %v", len(messages)-told, words, bodies(messages[told:]))
	}
	h.note("one message reached the implementer's role topic: %s", messages[told].body)
}

// toldNothingWhileAReportIsOwed is row (g): the daemon's front leaves the tester's activity reports
// unanswered while a turn of the tester's runs, the implementer's phase task is queued and held by
// that turn, and the turn ends with its report owed. The task then holds for the turn's report
// grace (awaiting-gate, its gate line's reason), with no hold recorded on it (no-record), and goes
// once the grace has passed (sent-after-grace); no message reaches the tester's role topic
// (no-message).
func (h *holdLive) toldNothingWhileAReportIsOwed(issue string) {
	implementer, tester := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester)
	session, told := h.toldSoFar(tester, issue)
	suffix := randomSuffix(h.t)
	marker := "OWED-" + suffix
	h.daemonFront.blockActivity(tester)
	defer h.daemonFront.unblockActivity(tester)
	turn := h.scripted.hold(promptCarrying(marker))
	defer turn.let()
	h.deliver(tester, "Say the word "+marker+" and nothing else.")
	h.awaitHeld(turn, "the tester's turn", time.Minute)
	from := h.daemon.count()
	delivery := h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the owed change. OWED-TASK-"+suffix)
	h.awaitLogFrom("the implementer's task to wait for the tester's turn", from, holdGateWithin, func(rec loggedRecord) bool {
		return strings.Contains(rec.Message, holdInTurnWords) && rec.Attrs["delivery"] == delivery
	})
	ending := h.daemon.count()
	letGo := time.Now()
	turn.let()
	gate := h.awaitGate("awaiting-gate", ending, delivery, tester, holdAwaitingReason)
	ended := h.lastTurnFrameBefore(tester, shimwire.TypeAgentEnd, gate.at)
	if ended.IsZero() {
		h.t.Fatalf("the relay carried no end of the tester's turn before the daemon's line at %s", clockAt(gate.at))
	}
	pending := h.pendingVia("", "state", issue, claim.RoleImplementer, "no-record")
	if hold, held := holdIn(pending.parsed); absent(pending.parsed) || held {
		h.fails("no-record", "while the turn's report is owed the implementer's pendingTask is %s, want the task with no hold recorded (%+v)", pending.parsed, hold)
	}
	sent, ok := h.awaitSent(implementer, delivery, letGo, ended.Add(turnEndReportGrace+30*time.Second))
	if !ok || sent.Before(ended.Add(turnEndReportGrace-time.Second)) {
		h.fails("sent-after-grace", "the implementer's task was sent at %s, want once the grace of %s from the tester's turn's end at %s had passed",
			clockAt(sent), turnEndReportGrace, clockAt(ended))
	}
	time.Sleep(10 * time.Second)
	if messages := h.holdMessages(session, tester, issue); len(messages) != told {
		h.fails("no-message", "%d messages about the owed report's hold reached the tester's role topic, want none: %v", len(messages)-told, bodies(messages[told:]))
	}
	refused := 0
	for _, post := range h.daemonFront.posts() {
		if post.claim == tester && post.refused {
			refused++
		}
	}
	h.note("the tester's turn ended at %s with its report owed (the front left %d of its reports unanswered); the task held for the grace, with no hold recorded, went at %s, and no message came",
		clockAt(ended), refused, clockAt(sent))
}

// ---- clear-resends ------------------------------------------------------------------------------

// clearSendsTheTask is row (a): the tester's posted report of a running async job holds the
// implementer's phase task (gate), and the tester's next posted report says nothing runs. Within
// holdDecisionWithin of that report's receipt the daemon logs one decision line naming the tester,
// the receipt and the implementer (decision-line), the implementer's task is sent within the same
// bound of the receipt (sent-within), after the line (decision-before-send), and nothing else came
// between the report and the send (quiet-window).
func (h *holdLive) clearSendsTheTask(issue string) {
	implementer, tester, planner := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester), h.token(issue, claim.RolePlanner)
	delivery := h.holdByPostedReport(issue, tester, claim.RoleImplementer, "CLEAR-SENDS-")
	h.pastGrace(implementer, tester, planner)
	before := h.observed(implementer, tester, planner)
	mark := h.daemon.count()
	posted, answered := h.post(tester, false)
	line := h.awaitDecision(mark, tester, posted, answered, implementer)
	sent, ok := h.awaitSent(implementer, delivery, posted, line.received.Add(holdDecisionWithin))
	if !ok {
		h.fails("sent-within", "the implementer's task %s was not sent within %s of the report's receipt at %s", delivery, holdDecisionWithin, clockAt(line.received))
	}
	if line.at.After(sent) {
		h.fails("decision-before-send", "the task went at %s, before the decision line at %s", clockAt(sent), clockAt(line.at))
	}
	h.quietWindow(posted, sent, before, implementer, tester, planner)
	if lines := h.linesFrom(mark, isDecision); len(lines) != 1 {
		h.fails("decision-line", "the daemon logged %d decision lines for the one clearing report, want one: %v", len(lines), recordAttrs(lines))
	}
	h.note("the report was received at %s; the decision line came %s later and named %v; the implementer's task went %s after the receipt",
		clockAt(line.received), line.at.Sub(line.received).Round(time.Millisecond), line.decide, sent.Sub(line.received).Round(time.Millisecond))
	h.quiet(implementer, 2*time.Minute)
}

// clearDecidesBoth is row (b): the implementer's posted report of its running job holds its own
// phase task and its tester's (gate, each); one clearing report of the implementer's makes one
// decision line naming both (both-named), and each decides within holdDecisionWithin of the
// receipt: its task is sent, or the gate that still holds it, the other's turn or send, is logged
// (each-decided); nothing else came between (quiet-window).
func (h *holdLive) clearDecidesBoth(issue string) {
	implementer, tester := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester)
	h.pastGrace(implementer, tester)
	session, told := h.toldSoFar(implementer, issue)
	h.post(implementer, true, "async-job")
	h.mustStored(implementer, "its posted running report", func(a activityRow) bool { return a.running })
	suffix := randomSuffix(h.t)
	from := h.daemon.count()
	own := h.queuePhaseTask(issue, claim.RoleImplementer, "Implement the decided change. BOTH-OWN-"+suffix)
	other := h.queuePhaseTask(issue, claim.RoleTester, "Test the decided change. BOTH-OTHER-"+suffix)
	h.awaitGate("gate", from, own, implementer, holdRunningReason)
	h.awaitGate("gate", from, other, implementer, holdRunningReason)
	h.noticeSettled(session, implementer, issue, told+2)
	h.pastGrace(implementer, tester)
	before := h.observed(implementer, tester)
	mark := h.daemon.count()
	posted, answered := h.post(implementer, false)
	line := h.awaitDecision(mark, implementer, posted, answered)
	if !slices.Contains(line.decide, string(implementer)) || !slices.Contains(line.decide, string(tester)) {
		h.fails("both-named", "the decision line names %v, want both %s and %s", line.decide, implementer, tester)
	}
	deadline := line.received.Add(holdDecisionWithin)
	decided := map[claim.Token]string{}
	held := map[claim.Token]string{implementer: own, tester: other}
	testwait.Holds(time.Until(deadline)+time.Second, 100*time.Millisecond, func() bool {
		for token, delivery := range held {
			if _, done := decided[token]; done {
				continue
			}
			if sent, ok := h.sentAfter(token, delivery, posted); ok && !sent.After(deadline) {
				decided[token] = "sent at " + clockAt(sent)
			} else if gated := h.daemon.firstAfter(mark, func(rec loggedRecord) bool {
				return strings.Contains(rec.Message, holdInTurnWords) && rec.Attrs["delivery"] == delivery && !rec.at.After(deadline)
			}); gated != nil {
				decided[token] = fmt.Sprintf("held by the turn of %v, logged at %s", gated.Attrs["inTurn"], clockAt(gated.at))
			}
		}
		return len(decided) == len(held)
	})
	if len(decided) != len(held) {
		h.fails("each-decided", "within %s of the receipt at %s, of the two held claims these decided: %v", holdDecisionWithin, clockAt(line.received), decided)
	}
	// The window ends at the first send, whose turn then starts, or at the line where none went.
	var first time.Time
	for token, delivery := range held {
		if sent, ok := h.sentAfter(token, delivery, posted); ok && (first.IsZero() || sent.Before(first)) {
			first = sent
		}
	}
	end := line.at
	if first.After(end) {
		end = first
	}
	h.quietWindow(posted, end, before, implementer, tester)
	h.note("one decision line, %s after the receipt, named %v; the implementer %s, the tester %s",
		line.at.Sub(line.received).Round(time.Millisecond), line.decide, decided[implementer], decided[tester])
}

// clearUnderAnotherTurn is row (c): the tester's posted report holds the implementer's phase task
// (gate), and the planner's turn, held open, holds it too. The tester's clearing report makes one
// decision line naming the implementer (decision-line); the implementer's task is not sent, and
// supervise's line that the planner's turn holds it comes (not-sent), with nothing else between
// (quiet-window); and once the planner's turn ends the task goes (sent-at-turn-end).
func (h *holdLive) clearUnderAnotherTurn(issue string) {
	implementer, tester, planner := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester), h.token(issue, claim.RolePlanner)
	delivery := h.holdByPostedReport(issue, tester, claim.RoleImplementer, "CLEAR-UNDER-")
	h.pastGrace(implementer, tester, planner)
	marker := "PLANNER-TURN-" + randomSuffix(h.t)
	turn := h.scripted.hold(promptCarrying(marker))
	defer turn.let()
	h.deliver(planner, "Say the word "+marker+" and nothing else.")
	started := h.awaitHeld(turn, "the planner's turn", time.Minute)
	h.await("the daemon to read the planner working", time.Minute, func() bool { return h.claim(planner).State == string(supervise.StateWorking) })
	before := h.observed(implementer, tester, planner)
	mark := h.daemon.count()
	posted, answered := h.post(tester, false)
	line := h.awaitDecision(mark, tester, posted, answered, implementer)
	var gated *loggedRecord
	if !testwait.Holds(time.Until(line.received.Add(holdDecisionWithin))+time.Second, 100*time.Millisecond, func() bool {
		gated = h.daemon.firstAfter(mark, func(rec loggedRecord) bool {
			return strings.Contains(rec.Message, holdInTurnWords) && rec.Attrs["delivery"] == delivery
		})
		return gated != nil
	}) {
		h.fails("not-sent", "within %s of the receipt the daemon logged no line that another claim's turn holds the implementer's task %s", holdDecisionWithin, delivery)
	}
	if sent, ok := h.sentAfter(implementer, delivery, posted); ok {
		h.fails("not-sent", "the implementer's task went at %s, while the planner's turn begun at %s still ran", clockAt(sent), clockAt(started))
	}
	h.quietWindow(posted, gated.at, before, implementer, tester, planner)
	turn.let()
	ended, ok := h.awaitTurnFrame(planner, shimwire.TypeAgentEnd, started, time.Minute)
	if !ok {
		h.t.Fatalf("the planner's turn did not end within a minute of the stand-in letting it go")
	}
	sent, ok := h.awaitSent(implementer, delivery, posted, ended.Add(time.Minute))
	if !ok || sent.Before(ended) {
		h.fails("sent-at-turn-end", "the implementer's task was sent at %s, want once the planner's turn ended at %s", clockAt(sent), clockAt(ended))
	}
	h.note("the decision line named %v %s after the receipt; the planner's turn (%v) held the task; that turn ended at %s and the task went at %s",
		line.decide, line.at.Sub(line.received).Round(time.Millisecond), gated.Attrs["inTurn"], clockAt(ended), clockAt(sent))
	h.quiet(implementer, 2*time.Minute)
	h.quiet(planner, 2*time.Minute)
}

// clearOfNoHold is row (d): with the tester's posted report holding the implementer's phase task
// (gate), the implementer, which held nothing, posts a report that nothing runs. For
// holdDecisionWithin and a second more the daemon logs no decision line (no-decision), and no
// claim of the issue is sent anything and the held task keeps its hold (nothing-decided). The
// tester's clearing report then lets the task go.
func (h *holdLive) clearOfNoHold(issue string) {
	implementer, tester, planner := h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester), h.token(issue, claim.RolePlanner)
	delivery := h.holdByPostedReport(issue, tester, claim.RoleImplementer, "NO-HOLD-")
	h.pastGrace(implementer, tester, planner)
	before := h.observed(implementer, tester, planner)
	mark := h.daemon.count()
	posted, _ := h.post(implementer, false)
	time.Sleep(holdDecisionWithin + time.Second)
	if lines := h.linesFrom(mark, isDecision); len(lines) != 0 {
		h.fails("no-decision", "a report of a claim that held nothing logged %d decision lines: %v", len(lines), recordAttrs(lines))
	}
	waited := time.Now()
	for _, token := range []claim.Token{implementer, tester, planner} {
		for _, conn := range h.relay.connsOfClaim(token) {
			for _, frame := range conn.toShim {
				if frame.typ == shimwire.TypePrompt && frame.at.After(posted) {
					h.fails("nothing-decided", "%s was sent a prompt (delivery %s) at %s, after a report of a claim that held nothing", token, frame.delivery, clockAt(frame.at))
				}
			}
		}
	}
	h.quietWindow(posted, waited, before, implementer, tester, planner)
	pending := h.pendingVia("", "state", issue, claim.RoleImplementer, "nothing-decided")
	if hold, held := holdIn(pending.parsed); !held || hold.Role != string(claim.RoleTester) {
		h.fails("nothing-decided", "after a report of a claim that held nothing the implementer's pendingTask reads %s, want it still held by the tester", pending.parsed)
	}
	h.note("for %s after the implementer's report no decision line came, no claim was sent anything, and the implementer's task is still held by the tester: %s",
		holdDecisionWithin+time.Second, pending.parsed)
	h.post(tester, false)
	if _, ok := h.awaitSent(implementer, delivery, posted, time.Now().Add(time.Minute)); !ok {
		h.note("the implementer's task did not go within a minute of the tester's clearing report")
	}
	h.quiet(implementer, 2*time.Minute)
}

// holdByPostedReport posts holder's report of a running async job, once its claims are past the
// grace of their last turns, and queues role's claim of issue a phase task (marker names it), which
// reaches the hold (gate). It then waits out the hold's notice to holder and the turn it starts
// (noticeSettled), and that turn's report grace (pastGrace). It answers the task's delivery.
func (h *holdLive) holdByPostedReport(issue string, holder claim.Token, role claim.Role, marker string) string {
	h.t.Helper()
	tokens := []claim.Token{h.token(issue, claim.RoleImplementer), h.token(issue, claim.RoleTester), h.token(issue, claim.RolePlanner)}
	h.pastGrace(tokens...)
	session, told := h.toldSoFar(holder, issue)
	h.post(holder, true, "async-job")
	h.mustStored(holder, "its posted running report", func(a activityRow) bool { return a.running })
	from := h.daemon.count()
	delivery := h.queuePhaseTask(issue, role, "Implement the cleared change. "+marker+randomSuffix(h.t))
	h.awaitGate("gate", from, delivery, holder, holdRunningReason)
	h.noticeSettled(session, holder, issue, told+1)
	h.pastGrace(tokens...)
	return delivery
}

// noticeSettled waits within holdNoticeSettle for count hold messages about issue to reach holder's
// session and, where they came, for the end of the first turn on holder's session after the last
// of them was stored: a hold's notice reaches its holder as a message, which starts a turn of the
// holder's own, and that turn's end opens the wait for the turn's report (awaitsTurnReport), which
// the caller waits out with pastGrace before a window it reads. A clear posted before the last
// notice's turn ends meets that wait rather than the hold it clears; an earlier notice's turn can
// end before a later notice is queued. A daemon that sends no notice (the control's) waits
// holdNoticeSettle out.
func (h *holdLive) noticeSettled(session string, holder claim.Token, issue string, count int) {
	h.t.Helper()
	messages, ok := h.awaitMessages(session, holder, issue, count, holdNoticeSettle)
	if !ok {
		return
	}
	last := messages[count-1].at
	if ended, ok := h.awaitTurnFrame(holder, shimwire.TypeAgentEnd, last, holdNoticeSettle); ok {
		h.note("the hold's last notice reached %s at %s and the turn it started ended at %s", holder, clockAt(last), clockAt(ended))
	}
}

// holdDecision is the daemon's decision line for a clearing report (holdClearedLine), read back:
// when it was written, the holder it names, the report's receipt and each claim it decides.
type holdDecision struct {
	at       time.Time
	holder   string
	received time.Time
	decide   []string
}

// isDecision matches the daemon's decision line for a clearing report.
func isDecision(rec loggedRecord) bool { return rec.Message == holdClearedLine }

// awaitDecision reads the first decision line written from the mark from on, within
// holdDecisionWithin and a second more of the post, and holds that it names holder, a receipt
// between posted and answered, each of decide, and that it came within holdDecisionWithin of that
// receipt, failing the step at decision-line otherwise.
func (h *holdLive) awaitDecision(from int, holder claim.Token, posted, answered time.Time, decide ...claim.Token) holdDecision {
	h.t.Helper()
	var found *loggedRecord
	if !testwait.Holds(time.Until(posted.Add(holdDecisionWithin+time.Second)), 50*time.Millisecond, func() bool {
		found = h.daemon.firstAfter(from, isDecision)
		return found != nil
	}) {
		h.fails("decision-line", "no decision line came within %s of the clearing report posted at %s as %s", holdDecisionWithin, clockAt(posted), holder)
	}
	line := holdDecision{at: found.at}
	line.holder, _ = found.Attrs["holder"].(string)
	if text, ok := found.Attrs["received"].(string); ok {
		line.received, _ = time.Parse(holdLoggedTime, text)
	}
	if text, ok := found.Attrs["decide"].(string); ok {
		line.decide = strings.Fields(strings.Trim(text, "[]"))
	}
	if line.holder != string(holder) || line.received.Before(posted.Add(-time.Second)) || line.received.After(answered) {
		h.fails("decision-line", "the decision line names the holder %q and the receipt %s, want %s and a receipt between the post at %s and its answer at %s: %v",
			line.holder, clockAt(line.received), holder, clockAt(posted), clockAt(answered), found.Attrs)
	}
	if line.at.Sub(line.received) > holdDecisionWithin {
		h.fails("decision-line", "the decision line came %s after the report's receipt, want %s at most", line.at.Sub(line.received), holdDecisionWithin)
	}
	for _, token := range decide {
		if !slices.Contains(line.decide, string(token)) {
			h.fails("decision-line", "the decision line decides %v, want it to name %s", line.decide, token)
		}
	}
	return line
}

// ---- what a step drives ---------------------------------------------------------------------------

// started waits for each of tokens' panes to register and report ready, and then to have answered
// its start task and stood quiet: the state every case begins from.
func (h *holdLive) started(tokens ...claim.Token) {
	h.t.Helper()
	for _, token := range tokens {
		h.awaitReady(token)
	}
	for _, token := range tokens {
		h.quiet(token, paneReady)
	}
}

// deliver gives the claim one task of the operator's own, through the route `legion claims
// deliver` posts to. An operator's task names no phase, so it adopts nothing and no background
// hold holds it (supervise's adopts).
func (h *holdLive) deliver(token claim.Token, task string) {
	h.t.Helper()
	status, body := h.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		h.t.Fatalf("deliver %q to %s = %d %s, want 200", task, token, status, body)
	}
}

// jobFile is the file whose existence ends a job a step starts on issue, under the issue's working
// directory, which every pane of it works in (localRuntime.workDir).
func (h *holdLive) jobFile(issue, name string) string {
	return filepath.Join(h.rt.workDir(issue), ".background-hold-"+name)
}

// jobCommand is the `async` bash job's command: it runs until job's file exists and then echoes
// its word, which the result Oh My Pi hands the session carries.
func jobCommand(job holdJob) string {
	return fmt.Sprintf("until [ -e %s ]; do sleep 0.2; done; echo %s", shellprefix.Word(job.file), job.done)
}

// startsAJob gives token a task whose turn starts an `async` bash job (jobCommand) and ends, and
// answers once the claim stands quiet and its pane's report of the job has reached the store.
func (h *holdLive) startsAJob(token claim.Token, file, done string) activityRow {
	h.t.Helper()
	marker := "JOB-START-" + randomSuffix(h.t)
	// The marker owns the job's lifetime; a tool deadline can expire between the proof's rows.
	h.scripted.callTool(promptCarrying(marker), "bash", map[string]any{"command": jobCommand(holdJob{file: file, done: done}), "async": true, "timeout": 0})
	h.deliver(token, "Start the background check. "+marker)
	h.quiet(token, 2*time.Minute)
	reported := h.mustStored(token, "its report of the async job", func(a activityRow) bool {
		return a.running && slices.Contains(a.kinds, "async-job")
	})
	h.note("%s's turn started an async bash job, which runs until %s exists, and its report reached the store: %s", token, file, reported)
	return reported
}

// startsASubagent gives token a task whose turn starts a `task` subagent, whose own model request
// the stand-in holds until the step lets it go, so the subagent runs, and answers that request
// once the claim stands quiet and its pane's report of the subagent has reached the store. One
// subagent runs at a time on the rig: the hold takes the first subagent request it sees.
func (h *holdLive) startsASubagent(token claim.Token, marker string) *heldRequest {
	h.t.Helper()
	h.scripted.callTool(promptCarrying(marker), "task", subagentCall(marker))
	subagent := h.scripted.hold(func(seen seenRequest) bool { return seen.subagent })
	h.deliver(token, "Start a subagent for the scratch check. "+marker)
	h.awaitHeld(subagent, "the subagent's own model request", 2*time.Minute)
	h.quiet(token, 2*time.Minute)
	reported := h.mustStored(token, "its report of the subagent", func(a activityRow) bool { return slices.Contains(a.kinds, "subagent") })
	h.note("%s's turn started a task subagent, whose own model request is held, and its report reached the store: %s", token, reported)
	return subagent
}

// awaitHeld waits for the request held to reach the stand-in, failing the step with what it waited
// for, and answers when it came.
func (h *holdLive) awaitHeld(held *heldRequest, what string, within time.Duration) time.Time {
	h.t.Helper()
	select {
	case <-held.arrived:
		return held.at
	case <-time.After(within):
		h.t.Fatalf("timed out after %s waiting for %s", within, what)
		return time.Time{}
	}
}

// holdThenCall holds the first request match takes until the step lets it go, and then answers it
// with a call of the tool name, input with the one-line intent every Oh My Pi tool requires: a
// turn kept open, which goes on to start work of its own.
func (h *holdLive) holdThenCall(match func(seenRequest) bool, name string, input map[string]any) *heldRequest {
	called := map[string]any{"i": "Running the proof's step"}
	maps.Copy(called, input)
	held := &heldRequest{arrived: make(chan struct{}), release: make(chan struct{})}
	h.scripted.mu.Lock()
	defer h.scripted.mu.Unlock()
	h.scripted.rules = append(h.scripted.rules, &standinRule{match: match, call: &toolCall{name: name, input: called}, hold: held})
	return held
}

// settledWithin waits for token to be ready or idle, holding no task, and to have stood so for
// liveSettle: an Oh My Pi phase worker's turn can run on past its prompt's result (the plugin's
// phase reminder continues the run once), so a claim read idle once may be read working again.
func (h *holdLive) settledWithin(token claim.Token, within time.Duration) bool {
	h.t.Helper()
	deadline := time.Now().Add(within)
	var since time.Time
	for {
		held := h.claim(token)
		if held.State == string(supervise.StateFailed) {
			h.t.Fatalf("%s failed; its workers' output is under %s", token, h.rt.paneLogs)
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
		time.Sleep(100 * time.Millisecond)
	}
}

// quiet waits for token to hold no task and stand ready or idle (settledWithin).
func (h *holdLive) quiet(token claim.Token, within time.Duration) {
	h.t.Helper()
	if !h.settledWithin(token, within) {
		h.t.Fatalf("timed out after %s waiting for %s to hold no task and run no turn", within, token)
	}
}

// pastGrace waits until each of tokens stands ready or idle, a held task allowed, and the relay has
// carried no turn frame of it for turnEndReportGrace and a second more: a hold read after that is
// past the grace a turn's report has (awaitsTurnReport), so neither the wait for a missing report
// nor the timer at that grace's end (supervise's TimerAdoptionRetry) falls inside the window that
// follows.
func (h *holdLive) pastGrace(tokens ...claim.Token) {
	h.t.Helper()
	quietFor := turnEndReportGrace + time.Second
	deadline := time.Now().Add(3 * time.Minute)
	for {
		past := true
		for _, token := range tokens {
			held := h.claim(token)
			if (held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)) ||
				time.Since(h.lastTurnFrame(token)) < quietFor {
				past = false
				break
			}
		}
		if past {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after 3m waiting for %v to stand idle and past %s since their last turn frames", tokens, quietFor)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ---- what a step reads ------------------------------------------------------------------------------

// activityRow is the claim row's stored activity report, the one the store kept for the claim's
// current launch: the report's own time, whether it said work of the session's own runs, and the
// kinds it named, as the claims table holds them at the base commit and at this head alike.
type activityRow struct {
	at      time.Time
	running bool
	kinds   []string
}

func (a activityRow) String() string {
	return fmt.Sprintf("the report of %s, running %t, kinds %v", clockAt(a.at), a.running, a.kinds)
}

// stored is token's claim row's activity report now.
func (h *holdLive) stored(token claim.Token) activityRow {
	h.t.Helper()
	var at *time.Time
	var running bool
	var kinds string
	if err := h.st.Pool().QueryRow(context.Background(),
		"select activity_at, activity_background, activity_kinds from claims where token = $1", string(token)).Scan(&at, &running, &kinds); err != nil {
		h.t.Fatalf("read %s's activity report: %v", token, err)
	}
	row := activityRow{running: running}
	if at != nil {
		row.at = *at
	}
	if kinds != "" {
		row.kinds = strings.Split(kinds, ",")
	}
	return row
}

// awaitStored waits within for token's stored report to be one want takes, and answers the last
// one read and whether want took it.
func (h *holdLive) awaitStored(token claim.Token, within time.Duration, want func(activityRow) bool) (activityRow, bool) {
	h.t.Helper()
	var last activityRow
	ok := testwait.Holds(within, 200*time.Millisecond, func() bool {
		last = h.stored(token)
		return want(last)
	})
	return last, ok
}

// mustStored is awaitStored over a minute, the pane's reports being 5 s apart, for a report a step
// needs before it reads anything: one that does not come fails the step with what it waited for.
func (h *holdLive) mustStored(token claim.Token, what string, want func(activityRow) bool) activityRow {
	h.t.Helper()
	row, ok := h.awaitStored(token, time.Minute, want)
	if !ok {
		h.t.Fatalf("timed out after 1m waiting for %s's %s; the store holds %s", token, what, row)
	}
	return row
}

// linesFrom is every record the daemon wrote from the mark from on that want takes.
func (h *holdLive) linesFrom(from int, want func(loggedRecord) bool) []loggedRecord {
	h.daemon.mu.Lock()
	defer h.daemon.mu.Unlock()
	var lines []loggedRecord
	for i := from; i < len(h.daemon.records); i++ {
		if want(h.daemon.records[i]) {
			lines = append(lines, h.daemon.records[i])
		}
	}
	return lines
}

// awaitGate waits for supervise's line that delivery holds on background activity (holdGateWords),
// held by holder for reason, written from the mark from on, and fails the step at assertion where
// none comes within holdGateWithin: the task did not reach that hold. It answers the line.
func (h *holdLive) awaitGate(assertion string, from int, delivery string, holder claim.Token, reason string) loggedRecord {
	h.t.Helper()
	gate := func(rec loggedRecord) bool {
		return strings.Contains(rec.Message, holdGateWords) && rec.Attrs["delivery"] == delivery
	}
	var found *loggedRecord
	if !testwait.Holds(holdGateWithin, 100*time.Millisecond, func() bool {
		found = h.daemon.firstAfter(from, func(rec loggedRecord) bool {
			return gate(rec) && rec.Attrs["background"] == string(holder) && rec.Attrs["reason"] == reason
		})
		return found != nil
	}) {
		h.fails(assertion, "the daemon wrote no line within %s that the phase task %s holds on background activity, held by %s for %q: the task did not reach that hold; its lines of that kind: %v",
			holdGateWithin, delivery, holder, reason, recordAttrs(h.linesFrom(from, gate)))
	}
	h.note("the phase task %s holds on background activity, held by %s (%s), as the daemon wrote at %s", delivery, holder, reason, clockAt(found.at))
	return *found
}

// holdClientOutcome is what background-hold-client.ts printed: the issue as the client's own parser
// returned it (Answer) and as the daemon served it (Served), the contract the client stated and the
// one the daemon's answer named, or the class and words of what the call threw.
type holdClientOutcome struct {
	OK             bool            `json:"ok"`
	Answer         json.RawMessage `json:"answer"`
	Served         json.RawMessage `json:"served"`
	Contract       int             `json:"contract"`
	DaemonContract string          `json:"daemonContract"`
	Error          string          `json:"error"`
	Status         *int            `json:"status"`
	Code           *string         `json:"code"`
	Message        string          `json:"message"`
}

// holdClient runs scripts/e2e/background-hold-client.ts once, from the checkout this driver was
// built from, with the client of tree ("" for that checkout's own): call, with args, against the
// daemon's own address. An activity call's args carry a claim's secret, so nothing of the request
// is printed here, and the script prints none of it.
func (h *holdLive) holdClient(tree, call string, args map[string]any) holdClientOutcome {
	h.t.Helper()
	root := proofCheckoutRoot(h.t)
	request, err := json.Marshal(map[string]any{"daemon": h.d.base, "call": call, "args": args})
	if err != nil {
		h.t.Fatalf("encode the client's %s request: %v", call, err)
	}
	from := "this checkout"
	cmd := exec.Command("bun", filepath.Join(root, "scripts", "e2e", "background-hold-client.ts"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "BACKGROUND_HOLD_CLIENT_REQUEST="+string(request))
	if tree != "" {
		from = tree
		cmd.Env = append(cmd.Env, "BACKGROUND_HOLD_CLIENT_ROOT="+tree)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("bun background-hold-client.ts %s, the client of %s: %v; stdout %q; stderr %q", call, from, err, out, stderr.String())
	}
	var last string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome holdClientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		h.t.Fatalf("decode what background-hold-client.ts %s printed, %q: %v (stderr %q)", call, out, err, stderr.String())
	}
	return outcome
}

// clientPending is role's pendingTask in the issue the client read: as its parser returned it, and
// as the daemon served it.
type clientPending struct {
	parsed, served json.RawMessage
}

// pendingVia reads issue through the client of tree with read (state or record) and answers role's
// pendingTask, failing the step at assertion where the call threw: a parse this checkout's client
// refuses is a hold it cannot read.
func (h *holdLive) pendingVia(tree, read, issue string, role claim.Role, assertion string) clientPending {
	h.t.Helper()
	outcome := h.holdClient(tree, read, map[string]any{"issue": issue})
	if !outcome.OK {
		h.fails(assertion, "the client's read_%s of %s threw %s (status %v, code %v): %s", read, issue, outcome.Error, outcome.Status, outcome.Code, outcome.Message)
	}
	return clientPending{parsed: pendingIn(outcome.Answer, role), served: pendingIn(outcome.Served, role)}
}

// pendingIn is role's claim's pendingTask in an issue as the wire carries it (`workers.<role>.claim
// .pendingTask`), nil where the issue shows none.
func pendingIn(issue json.RawMessage, role claim.Role) json.RawMessage {
	var read struct {
		Workers map[string]struct {
			Claim *struct {
				PendingTask json.RawMessage `json:"pendingTask"`
			} `json:"claim"`
		} `json:"workers"`
	}
	if len(issue) == 0 || json.Unmarshal(issue, &read) != nil {
		return nil
	}
	worker, ok := read.Workers[string(role)]
	if !ok || worker.Claim == nil {
		return nil
	}
	return worker.Claim.PendingTask
}

// absent is whether a pendingTask read off the wire is none.
func absent(pending json.RawMessage) bool {
	return len(pending) == 0 || string(pending) == "null"
}

// wireHold is a pendingTask's `backgroundHold` as the wire carries it: `role`, the holder's
// agent name, the kinds and the time of the report that opened it.
type wireHold struct {
	Role  string   `json:"role"`
	Kinds []string `json:"kinds"`
	Since string   `json:"since"`
}

// holdIn is pending's hold, and whether it names one.
func holdIn(pending json.RawMessage) (wireHold, bool) {
	var read struct {
		BackgroundHold *wireHold `json:"backgroundHold"`
	}
	if absent(pending) || json.Unmarshal(pending, &read) != nil || read.BackgroundHold == nil {
		return wireHold{}, false
	}
	return *read.BackgroundHold, true
}

// liveHolder is the session the listener names the live holder of token's role, failing the step
// at role-holder where it names none, so no check reads an absence from a role nobody held.
func (h *holdLive) liveHolder(token claim.Token) string {
	h.t.Helper()
	holder, state, err := h.roleHolder(token)
	if err != nil || holder == "" || state != notify.StateLive {
		h.fails("role-holder", "the listener names no live holder of %s (holder %q, state %q, %v), so nothing it stored for the role can be read",
			token, holder, state, err)
	}
	return holder
}

// holdMessage is one hold message the listener stored for a role's holder, with the moment and the
// sequence the stream stored it at and the stored bytes.
type holdMessage struct {
	rigRoleMessage
	at   time.Time
	seq  uint64
	data []byte
}

// holdMessages is every hold message about issue the listener stored for session, the live holder
// of token's role, oldest first: each plain role message (roleMessageIn) published to token's role
// topic whose body names a task of issue and ends as every holder's message ends.
func (h *holdLive) holdMessages(session string, token claim.Token, issue string) []holdMessage {
	h.t.Helper()
	var messages []holdMessage
	for _, stored := range h.storedFor(session) {
		message, ok := roleMessageIn(stored.data)
		if !ok || message.topic != notify.RoleTopicPrefix+string(token) ||
			!strings.Contains(message.body, " task of "+issue+" since ") || !strings.HasSuffix(message.body, holdMessageEnds) {
			continue
		}
		messages = append(messages, holdMessage{rigRoleMessage: message, at: stored.at, seq: stored.seq, data: stored.data})
	}
	return messages
}

// awaitMessages waits within for count hold messages about issue for session (holdMessages), and
// answers the last read and whether there were that many.
func (h *holdLive) awaitMessages(session string, token claim.Token, issue string, count int, within time.Duration) ([]holdMessage, bool) {
	h.t.Helper()
	var messages []holdMessage
	ok := testwait.Holds(within, time.Second, func() bool {
		messages = h.holdMessages(session, token, issue)
		return len(messages) >= count
	})
	return messages, ok
}

// toldSoFar is the session the listener names the live holder of token's role (liveHolder) and
// how many hold messages about issue the listener has stored for that session so far
// (holdMessages): the count a step reads the messages that come later against.
func (h *holdLive) toldSoFar(token claim.Token, issue string) (session string, told int) {
	h.t.Helper()
	session = h.liveHolder(token)
	return session, len(h.holdMessages(session, token, issue))
}

// oneMoreMessage waits holdMessageWithin for a hold message about issue past the told ones to
// reach token's role topic for session (awaitMessages), failing the step at assertion with format
// and args where none comes. It then waits holdMessageSettle, so that a second message would come
// too, and answers every hold message about issue the listener then holds for session.
func (h *holdLive) oneMoreMessage(assertion, session string, token claim.Token, issue string, told int, format string, args ...any) []holdMessage {
	h.t.Helper()
	if _, ok := h.awaitMessages(session, token, issue, told+1, holdMessageWithin); !ok {
		h.fails(assertion, format, args...)
	}
	time.Sleep(holdMessageSettle)
	return h.holdMessages(session, token, issue)
}

// noMoreMessages waits holdMessageSettle and holds that no hold message about issue past the told
// ones reached token's role topic for session, failing the step at assertion otherwise with more:
// a format given how many more came and their bodies (bodies).
func (h *holdLive) noMoreMessages(assertion, session string, token claim.Token, issue string, told int, more string) {
	h.t.Helper()
	time.Sleep(holdMessageSettle)
	if messages := h.holdMessages(session, token, issue); len(messages) != told {
		h.fails(assertion, more, len(messages)-told, bodies(messages[told:]))
	}
}

// bodies is each message's body with its sequence and stored time, for a failure that names them.
func bodies(messages []holdMessage) []string {
	out := make([]string, 0, len(messages))
	for _, message := range messages {
		out = append(out, fmt.Sprintf("#%d at %s: %s", message.seq, clockAt(message.at), message.body))
	}
	return out
}

// post posts token's activity report as its session, through the client's own activity call to
// the daemon's own address, with the registration answer the daemon's front kept: the report of
// now, saying work of the session's own runs or not, with kinds, and no armed reminder. It answers
// the moments just before and just after the call; a refused post fails the step.
func (h *holdLive) post(token claim.Token, running bool, kinds ...string) (posted, answered time.Time) {
	h.t.Helper()
	registered, ok := h.daemonFront.registration(token)
	if !ok {
		h.t.Fatalf("the daemon's front kept no registration of %s, so nothing can be posted as its session", token)
	}
	if kinds == nil {
		kinds = []string{}
	}
	posted = time.Now()
	outcome := h.holdClient("", "activity", map[string]any{
		"claimToken": string(token), "sessionId": registered.session, "secret": registered.secret,
		"activity": map[string]any{
			"at":             posted.UTC().Format(time.RFC3339Nano),
			"backgroundWork": map[string]any{"running": running, "kinds": kinds},
			"phase":          map[string]any{"nextReminderAt": nil},
		},
	})
	answered = time.Now()
	if !outcome.OK {
		h.t.Fatalf("post a report as %s: the client threw %s (status %v, code %v): %s", registered, outcome.Error, outcome.Status, outcome.Code, outcome.Message)
	}
	h.note("posted %s's report as its session at %s: running %t, kinds %v; answered at %s", token, clockAt(posted), running, kinds, clockAt(answered))
	return posted, answered
}

// sentAfter is the first prompt the daemon sent token's shims for delivery after from, as the relay
// carried it, and whether there was one.
func (h *holdLive) sentAfter(token claim.Token, delivery string, from time.Time) (time.Time, bool) {
	var first time.Time
	for _, conn := range h.relay.connsOfClaim(token) {
		for _, frame := range conn.toShim {
			if frame.typ == shimwire.TypePrompt && frame.delivery == delivery && frame.at.After(from) && (first.IsZero() || frame.at.Before(first)) {
				first = frame.at
			}
		}
	}
	return first, !first.IsZero()
}

// awaitSent waits until deadline for sentAfter to find the prompt.
func (h *holdLive) awaitSent(token claim.Token, delivery string, from, deadline time.Time) (time.Time, bool) {
	var sent time.Time
	ok := testwait.Holds(time.Until(deadline), 50*time.Millisecond, func() bool {
		var found bool
		sent, found = h.sentAfter(token, delivery, from)
		return found
	})
	return sent, ok
}

// turnFrames is every turn frame token's shims sent, oldest first within each connection.
func (h *holdLive) turnFrames(token claim.Token) []relayFrame {
	var frames []relayFrame
	for _, conn := range h.relay.connsOfClaim(token) {
		frames = append(frames, conn.fromShim...)
	}
	return frames
}

// lastTurnFrame is when token's shims last sent a turn frame, zero for never.
func (h *holdLive) lastTurnFrame(token claim.Token) time.Time {
	var last time.Time
	for _, frame := range h.turnFrames(token) {
		if frame.at.After(last) {
			last = frame.at
		}
	}
	return last
}

// lastTurnFrameBefore is the last turn frame of typ token's shims sent before at, zero for none.
func (h *holdLive) lastTurnFrameBefore(token claim.Token, typ string, at time.Time) time.Time {
	var last time.Time
	for _, frame := range h.turnFrames(token) {
		if frame.typ == typ && frame.at.Before(at) && frame.at.After(last) {
			last = frame.at
		}
	}
	return last
}

// awaitTurnFrame waits within for token's shims to send a turn frame of typ after from, and
// answers the first.
func (h *holdLive) awaitTurnFrame(token claim.Token, typ string, from time.Time, within time.Duration) (time.Time, bool) {
	var first time.Time
	ok := testwait.Holds(within, 50*time.Millisecond, func() bool {
		for _, frame := range h.turnFrames(token) {
			if frame.typ == typ && frame.at.After(from) && (first.IsZero() || frame.at.Before(first)) {
				first = frame.at
			}
		}
		return !first.IsZero()
	})
	return first, ok
}

// holdObserved is how many observations of a claim's process the runtime has handed the daemon
// (reported) and how many probes of it the daemon has asked (probed), as localRuntime.observations
// counts them.
type holdObserved struct {
	reported, probed int
}

// observed is, for each of tokens, its holdObserved now.
func (h *holdLive) observed(tokens ...claim.Token) map[claim.Token]holdObserved {
	counts := map[claim.Token]holdObserved{}
	for _, token := range tokens {
		reported, probed := h.rt.observations(token)
		counts[token] = holdObserved{reported: reported, probed: probed}
	}
	return counts
}

// quietWindow holds that nothing but the step's own report came between from and to: no turn of
// any of tokens started or ended (the relay's record), no observation of their processes reached
// the daemon and it asked no probe of them (before against now), and none of their panes posted a
// claim route (the daemon's front). It fails the step at quiet-window naming each that did.
func (h *holdLive) quietWindow(from, to time.Time, before map[claim.Token]holdObserved, tokens ...claim.Token) {
	h.t.Helper()
	var came []string
	for _, token := range tokens {
		for _, frame := range h.turnFrames(token) {
			if frame.at.After(from) && !frame.at.After(to) {
				came = append(came, fmt.Sprintf("%s sent %s at %s", token, frame.typ, clockAt(frame.at)))
			}
		}
		reported, probed := h.rt.observations(token)
		if was := before[token]; reported != was.reported || probed != was.probed {
			came = append(came, fmt.Sprintf("%s: %d observations handed the daemon and %d probes asked, against %d and %d before", token, reported, probed, was.reported, was.probed))
		}
	}
	for _, post := range h.daemonFront.posts() {
		if post.at.After(from) && !post.at.After(to) && slices.Contains(tokens, post.claim) {
			came = append(came, fmt.Sprintf("%s's pane posted %s at %s", post.claim, post.path, clockAt(post.at)))
		}
	}
	if len(came) > 0 {
		h.fails("quiet-window", "between the report at %s and %s more came: %v", clockAt(from), clockAt(to), came)
	}
	h.note("between the report at %s and %s no turn started or ended, no observation or probe reached the claims, and no pane posted", clockAt(from), clockAt(to))
}
