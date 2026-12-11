//go:build e2e

// The live proof that a phase task waits for another claim of its issue only while a turn of that
// claim runs, driven against real Oh My Pi panes under the real daemon, each working a real jj
// workspace. scripts/e2e/turn-hold-delivery.sh builds this driver with `-tags e2e` and owns the
// nats-server and the PostgreSQL it runs against.
//
// The daemon, the panes, their workspaces and the adoption are those adoption_delivery_live_test.go
// describes, through the harness the two proofs share (adoptionProof, live_agent_proof_test.go):
// the whole daemon, run through startDaemonLogging over the live-proof fixture; each worker a real
// `omp --mode rpc` under the real `legion worker-shim`, started by localruntime_live_test.go with
// this checkout's two plugins in an Oh My Pi profile of the run's own; the roles of each issue
// sharing a jj workspace of a clone the driver makes; and each phase task's adoption made by the
// pane's own shim over its worker stream (localRuntime.adoptWithin). Each pane's operator overlay
// sets `retry.enabled: false`, so the host walks no fallback chain.
//
// A claim holds another claim's phase task back from the working copy they share (supervise's
// sendPending, the daemon's claimInTurn) only while a turn of it runs, one that started and has
// not ended, or while a send of it is on its way. The three checks each drive an issue of their
// own in testing and are each a subtest of their own, so a check that fails ends that check alone
// and the next one runs (step). In each, the issue's implementer answers a warm-up task and then
// runs the operator's task, whose request its stand-in holds; the tester's launch is held at its
// start until that turn runs (localRuntime.gate), so the tester reports ready while the turn runs,
// and the phase task its seed left pending is held: the daemon writes the hold record, naming the
// tester (`claim`) and the implementer (`inTurn`).
//
//   - refused-loop-holds: the stand-in answers the held request 529 with `retry-after: 1`, a delay
//     under the Oh My Pi client's own cap, which the client waits out and then sends the same
//     request again within the same run, whatever `retry.enabled` says; the stand-in keeps the
//     retried request open. While it is open the implementer is the same process at the same
//     generation, the store records no end of its turn, the daemon writes no `supervise: a turn
//     ended` for it (the current plugin reports no refusal its run goes on from), the tester's
//     task is still pending, unprompted and unadopted, and the hold record stands. The stand-in
//     then completes the retried request, and the tester's task is adopted and prompted at the
//     next sweep.
//   - legacy-refused-report-holds: while the stand-in keeps the implementer's request open, the
//     driver posts to the running daemon the report an older plugin made of a refused loop of a run
//     that goes on: claims/turn-outcome as the claim's boot-token caller, at the claim's
//     generation, with sequence 1000, outcome refused and status 429, and no unprompted. The daemon
//     logs it as a turn's outcome and answers it 200 with failed false, and the tester's task is
//     still held across the sweeps after it; the stand-in then completes the request, and the
//     tester's task is sent at the next sweep. The boot token is read from the file the runtime
//     writes for the pane and is never printed, and the check ends by reading every file of the
//     evidence for it.
//   - stale-plugin-wait-holds-nothing: the stand-in keeps the implementer's request open across a
//     restart of the daemon. With the daemon stopped, the implementer and the idle implementers of
//     three other issues (A, B and C) are written back to the plugin contract below this daemon's,
//     the state an upgrade leaves, and the daemon boots again with worker_wakes_per_minute and
//     worker_wake_burst 1, so its stale-plugin refresh gate holds one credit, and with its sweep
//     every 10 s. The implementer, in a turn, takes no credit and its relaunch waits for the turn;
//     the gate admits A, B and C one at a time, and a relaunch it admitted parks in the wake pacing
//     holding the one credit while the gate refuses the rest. Once the state lists that parked
//     wake due 40 s or more ahead, the stand-in completes the implementer's request: the
//     implementer's relaunch meets the full gate and waits for a later sweep, and the tester's task
//     is adopted and prompted at the next sweep, while that wake still waits and the implementer is
//     still on its process.
//
// A request the stand-in keeps open is a valid Anthropic stream (keepAnthropicStream):
// message_start, then a ping every 15 s, until the check ends the turn with the rest of a
// message. The pinned Oh My Pi gives up a stream that writes nothing for about 300 s, and with the
// pings it keeps the one request open with no retry (scripts/e2e/docs/turn-hold-delivery.md records
// that measurement and its command); no PI_STREAM_FIRST_EVENT_TIMEOUT_MS is set. Each read a check
// makes while it relies on that stream reads that the request is still open at the stand-in and
// the claim still working (streamOpen).
//
// What the daemon holds when it boots is what adoptionProof's seed says: six issues, each holding
// its tree's admission slot, so the proof's admission cap is six, and each claim mid-launch with a
// task pending: each tester its phase's task, each implementer a warm-up task of no phase.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The model stand-ins, by the provider name each is given in the run's models.yml: one per claim,
// so the endpoint a request reached says which pane sent it.
const (
	// holdLoopProvider is the refused-loop-holds implementer's, whose request is refused once and
	// sent again within the same run.
	holdLoopProvider = "loop"
	// holdLegacyProvider is the legacy-refused-report-holds implementer's.
	holdLegacyProvider = "legacy"
	// holdStaleProvider is the stale-plugin-wait-holds-nothing implementer's, whose turn outlives a
	// restart of the daemon.
	holdStaleProvider = "stale"
	// holdLoopTesterProvider, holdLegacyTesterProvider and holdStaleTesterProvider are the three
	// checks' testers', whose phase tasks wait.
	holdLoopTesterProvider   = "looptester"
	holdLegacyTesterProvider = "legacytester"
	holdStaleTesterProvider  = "staletester"
)

// holdOtherProviders are the stand-ins of A, B and C, the stale-plugin check's other implementers.
var holdOtherProviders = []string{"othera", "otherb", "otherc"}

// turnHoldAdmissionCap is the proof's admission_cap: the fixture admits four issues (testConfig),
// and each of the six issues the proof seeds holds a slot of its own.
const turnHoldAdmissionCap = 6

// turnHoldBootTimeout is the proof's worker_boot_timeout_seconds. Each tester's launch is held at
// its start until its check has the implementer in a turn, the last of them after the first two
// checks, and a launch whose shim has not said hello within the boot timeout is retired as one
// that failed; the whole run fits inside this bound with room.
const turnHoldBootTimeout = 25 * time.Minute

// turnHoldBootWakes and turnHoldBootBurst are the first boot's worker_wakes_per_minute and
// worker_wake_burst: the configuration's defaults (internal/config), where the fixture leaves the
// pacing off.
const turnHoldBootWakes, turnHoldBootBurst = 8, 1

// The stale-plugin check's second boot: worker_wakes_per_minute and worker_wake_burst 1, which
// make the refresh gate one credit (supervise.NewRefreshGate) and the launch pacer one wake a
// minute, and the daemon's sweep (overrides.orphanSweep) every turnHoldSweep, so the refresh
// lane's sweeps come faster than the pacer lets a wake out.
const (
	turnHoldStaleWakes, turnHoldStaleBurst = 1, 1
	turnHoldSweep                          = 10 * time.Second
)

// turnHoldRefreshWithin is how long after the second boot the stale-plugin check waits for a
// stale relaunch parked in the pacing, and turnHoldRefreshAhead how far after the read that lists
// it the wake must be due: far enough that the tester's send, at most adoptionNextSweep after the
// turn's end, comes while the wake still holds the gate's credit.
const (
	turnHoldRefreshWithin = 90 * time.Second
	turnHoldRefreshAhead  = 40 * time.Second
)

// turnHoldRetryAfter is the `retry-after`, in seconds, of the 529 the refused-loop-holds stand-in
// answers: under the Oh My Pi client's cap for a retry delay (maxRetryDelayMs, 60 s), unlike
// writeOverloaded's, so the client waits it out and sends the request again within the same run.
// turnHoldRetried bounds the wait for that request.
const (
	turnHoldRetryAfter = "1"
	turnHoldRetried    = time.Minute
)

// turnHoldLegacySequence is the sequence of the older plugin's report the
// legacy-refused-report-holds check posts: beyond what the real plugin counts in the check
// (packages/pi-legion/src/turn-outcome.ts counts 1, 2, … within a generation), so no report of
// the real plugin's shares its key.
const turnHoldLegacySequence = 1000

// The daemon's own lines the stale-plugin check reads, beside adoptionHeldMessage and
// idleRigAdoptedLine.
const (
	// holdRelaunchWaitsMessage is a stale claim in a turn whose relaunch waits for that turn's end
	// (supervise's holdStaleRelaunch).
	holdRelaunchWaitsMessage = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"
	// holdGateRefusedMessage is that relaunch meeting the refresh gate at the turn's end with no
	// credit free (supervise's refreshPlugin).
	holdGateRefusedMessage = "supervise: this claim's stale-plugin relaunch reached the refresh gate with no credit of its own and the gate is full; its relaunch waits for the next sweep"
	// holdGateFullMessage is a pass's refusals of the stale claims the gate had no credit for
	// (refreshStalePlugins).
	holdGateFullMessage = "supervise: the stale-plugin refresh gate is full; these claims are left to a later sweep"
)

// turnHoldDeliveryLive is one run of the proof: the run every adoption proof is (adoptionProof),
// the three checks' issues, the stale-plugin check's three other issues, and the file each
// tester's launch waits for.
type turnHoldDeliveryLive struct {
	adoptionProof
	// loop, legacy and stale are the three checks' issues, and others are A's, B's and C's.
	loop, legacy, stale string
	others              []string
	// gates is the file each tester's launch waits for (localRuntime.gate), by the tester's claim.
	gates map[claim.Token]string
}

// TestATaskIsHeldOnlyByATurnThatRunsLive drives the three checks in turn: a refused request Oh My
// Pi sends again within its run holds the tester's task until the turn ends; an older plugin's
// report of such a refusal, which the running daemon receives, holds it too; and a turn that has
// ended holds nothing, though the implementer's stale-plugin relaunch still waits for the gate.
func TestATaskIsHeldOnlyByATurnThatRunsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newTurnHoldDeliveryLive(t)
	r.step("refused-loop-holds", r.refusedLoopHolds)
	r.step("legacy-refused-report-holds", r.legacyRefusedReportHolds)
	r.step("stale-plugin-wait-holds-nothing", r.stalePluginWaitHoldsNothing)
}

// newTurnHoldDeliveryLive readies everything a pane needs before the daemon boots: the `legion`
// binary and the two plugins built from this checkout, an Oh My Pi profile of the run's own routed
// to a stand-in per claim, a clone and a workspace per issue, the six issues seeded with their
// claims mid-launch, the API port held for every boot, and the daemon booted over the local
// runtime with the proof's own admission cap, boot timeout and wake pace.
func newTurnHoldDeliveryLive(t *testing.T) *turnHoldDeliveryLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/turn-hold-delivery.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/turn-hold-delivery.sh")
	proof.cfg.AdmissionCap = turnHoldAdmissionCap
	proof.cfg.WorkerBootTimeout = turnHoldBootTimeout
	proof.cfg.WorkerWakesPerMinute, proof.cfg.WorkerWakeBurst = turnHoldBootWakes, turnHoldBootBurst
	issue := func(n int) string { return proof.cfg.Project + "-" + strconv.Itoa(n) }
	r := &turnHoldDeliveryLive{
		adoptionProof: newAdoptionProof(t, proof, omp),
		loop:          issue(1), legacy: issue(2), stale: issue(3), others: []string{issue(4), issue(5), issue(6)},
		gates: map[claim.Token]string{},
	}
	r.claims = []adoptionClaim{
		{issue: r.loop, role: claim.RoleImplementer, provider: holdLoopProvider, marker: "WARM-LOOP-" + randomSuffix(t)},
		{issue: r.loop, role: claim.RoleTester, phase: phase.Testing, provider: holdLoopTesterProvider, marker: "TESTED-LOOP-" + randomSuffix(t)},
		{issue: r.legacy, role: claim.RoleImplementer, provider: holdLegacyProvider, marker: "WARM-LEGACY-" + randomSuffix(t)},
		{issue: r.legacy, role: claim.RoleTester, phase: phase.Testing, provider: holdLegacyTesterProvider, marker: "TESTED-LEGACY-" + randomSuffix(t)},
		{issue: r.stale, role: claim.RoleImplementer, provider: holdStaleProvider, marker: "WARM-STALE-" + randomSuffix(t)},
		{issue: r.stale, role: claim.RoleTester, phase: phase.Testing, provider: holdStaleTesterProvider, marker: "TESTED-STALE-" + randomSuffix(t)},
	}
	for i, other := range r.others {
		r.claims = append(r.claims, adoptionClaim{issue: other, role: claim.RoleImplementer, provider: holdOtherProviders[i], marker: "WARM-OTHER-" + randomSuffix(t)})
	}
	for i, seeded := range r.claims {
		r.claims[i].task = "Say the word " + seeded.marker + " and nothing else."
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s, the build %s names", strings.TrimSpace(string(version)), omp, liveOmpPathEnv)
	r.note("admission_cap %d, a slot for each of the six issues the proof seeds; worker_boot_timeout_seconds %s; "+
		"the first boot at worker_wakes_per_minute %d and worker_wake_burst %d, the configuration's defaults",
		r.cfg.AdmissionCap, r.cfg.WorkerBootTimeout, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst)

	root := proofCheckoutRoot(t)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-turn-hold-delivery-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	for _, seeded := range r.claims {
		r.stands[r.token(seeded.issue, seeded.role)] = newAdoptionStandin(t, seeded.provider)
	}
	r.writeOmpProfile()
	overlays := r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.overlays = func(token claim.Token) []string { return overlays[token] }
	// The adoption's bound is the one the tmux runtime takes (slow_command_timeout_seconds).
	r.rt.adoptWithin = r.cfg.SlowCommandTimeout
	for _, held := range []string{r.loop, r.legacy, r.stale} {
		r.gates[r.token(held, claim.RoleTester)] = filepath.Join(work, strings.ToLower(held)+"-tester-launch-gate")
	}
	r.rt.gate = func(token claim.Token) string { return r.gates[token] }

	r.makeWorkspaces(work, append([]string{r.loop, r.legacy, r.stale}, r.others...)...)
	r.seed()
	r.apiSocket = takeHeldSocket(t, net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port)))
	r.daemon = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	return r
}

// seed records the six issues through adoptionProof's seed: the three checks' issues in testing,
// each with its tester mid-launch holding that phase's task, its launch held at its start, and its
// implementer mid-launch holding a warm-up task of no phase; and A's, B's and C's issues in
// implementing, each with its implementer mid-launch holding a warm-up task of no phase.
func (r *turnHoldDeliveryLive) seed() {
	r.t.Helper()
	issues := []record.Issue{
		{Key: r.loop, Title: "the issue whose tester's phase task waits while Oh My Pi retries the implementer's refused request", Phase: phase.Testing},
		{Key: r.legacy, Title: "the issue whose tester's phase task waits across an older plugin's report of a refused loop", Phase: phase.Testing},
		{Key: r.stale, Title: "the issue whose tester's phase task goes once the implementer's turn ends, its stale-plugin relaunch still waiting", Phase: phase.Testing},
	}
	for i, other := range r.others {
		issues = append(issues, record.Issue{Key: other, Title: fmt.Sprintf("the stale-plugin check's other issue %c", 'A'+i), Phase: phase.Implementing})
	}
	r.seedIssues(issues)
	r.note("seeded %s, %s and %s in %s, each with its tester mid-launch holding that phase's task, its launch held at its start, and its implementer "+
		"mid-launch holding a warm-up task of no phase, and %s in %s, each with its implementer mid-launch holding a warm-up task of no phase",
		r.loop, r.legacy, r.stale, phase.Testing, strings.Join(r.others, ", "), phase.Implementing)
}

// ---- the checks --------------------------------------------------------------------------------

// refusedLoopHolds is a refused request of a run that goes on: the implementer's request is held
// until the tester is ready and its task held, then answered 529 with `retry-after: 1`, which the
// Oh My Pi client waits out and sends again within the same run; the retried request is kept open
// while the check reads that the turn still runs and still holds the tester's task, and once it is
// completed the tester's task is sent at the next sweep.
func (r *turnHoldDeliveryLive) refusedLoopHolds() {
	t := r.t
	implementer, tester := r.token(r.loop, claim.RoleImplementer), r.token(r.loop, claim.RoleTester)
	looping := r.stands[implementer]
	r.warmUp(r.loop)

	marker := "LOOP-" + randomSuffix(t)
	looping.holdTurnAfter(marker, turnHoldRetryAfter)
	turned := r.daemon.count()
	r.deliver(implementer, marker)
	var began time.Time
	r.await(string(implementer)+"'s turn to run with its request held at its stand-in", 2*time.Minute, func() bool {
		var open bool
		began, open = r.storedTurn(implementer)
		return open && looping.heldTurns() > 0 && r.claim(implementer).State == string(supervise.StateWorking)
	})
	before, launches := r.claim(implementer), len(r.rt.LaunchesOf(implementer))
	r.note("%s is in a turn the store dates %s, at generation %d in process %s, and its stand-in holds the turn's request",
		implementer, began.Format(time.RFC3339Nano), before.Generation, before.Locator.Label())
	from := r.daemon.count()
	pending := r.heldBehind("sent-in-turn", r.loop)

	// The retried request is streamed: the stand-in decides the hold first, so the held request is
	// answered 529 and the one Oh My Pi sends after it is kept open.
	looping.streamTurn(marker)
	refused := time.Now()
	looping.releaseTurn()
	if !within(turnHoldRetried, func() bool { return looping.streamedTurns() > 0 && looping.openStreams() > 0 }) {
		r.fails("retried", "no retried request of %s's turn reached its stand-in within %s of the 529 with retry-after %s; it received %d requests carrying %s",
			implementer, turnHoldRetried, turnHoldRetryAfter, looping.requestsHolding(marker), marker)
	}
	retried := r.daemon.count()
	r.note("the stand-in answered the held request 529 with retry-after %s, and Oh My Pi sent it again %s later within the same run; the stand-in keeps the retried request open",
		turnHoldRetryAfter, time.Since(refused).Round(time.Millisecond))

	r.stillPending("sent-in-turn", r.loop, pending, from)
	after := r.claim(implementer)
	if after.Generation != before.Generation || after.Locator.Label() != before.Locator.Label() || len(r.rt.LaunchesOf(implementer)) != launches {
		r.fails("same-process", "%s is at generation %d in process %s after %d launches while its retried request is open, want generation %d in process %s after %d",
			implementer, after.Generation, after.Locator.Label(), len(r.rt.LaunchesOf(implementer)), before.Generation, before.Locator.Label(), launches)
	}
	if start, open := r.storedTurn(implementer); !open || !start.Equal(began) {
		r.fails("no-turn-end", "the store's last turn of %s started %s and is open %t while its retried request is open, want the turn it started %s, with no end after its start",
			implementer, start.Format(time.RFC3339Nano), open, began.Format(time.RFC3339Nano))
	}
	if ended := r.daemon.firstAfter(turned, logOf(adoptionTurnEndedMessage, implementer)); ended != nil {
		r.fails("no-turn-end", "the daemon wrote %q for %s (%v) while its retried request is open, want none", adoptionTurnEndedMessage, implementer, ended.Attrs)
	}
	if !within(adoptionNextSweep, func() bool { return r.daemon.firstAfter(retried, holdOf(tester, implementer)) != nil }) {
		r.fails("hold-record", "the daemon wrote no hold record of %s behind %s within %s of the retried request", tester, implementer, adoptionNextSweep)
	}
	r.stillPending("sent-in-turn", r.loop, pending, from)
	r.streamOpen(r.loop, 1, "the reads of the retried request")
	r.note("while the retried request is open: %s is the same process at generation %d, the store records no end of its turn, the daemon wrote no %q for it, "+
		"%s's task %s is still pending, unprompted and unadopted, and the hold record stands", implementer, after.Generation, adoptionTurnEndedMessage, tester, pending.ID)

	ended := r.daemon.count()
	completed := time.Now()
	looping.endStream()
	adopted, prompted := r.sentAfter("sent-after-end", r.loop, ended, completed, "its turn's end did not let it go")
	r.note("the stand-in completed the retried request; %s's task was adopted %s and prompted %s after that, at the next sweep",
		tester, adopted.Round(time.Millisecond), prompted.Round(time.Millisecond))
}

// legacyRefusedReportHolds is an older plugin's report of a refused loop of a run that goes on,
// received by the running daemon while the turn runs: the implementer's request is kept open, the
// tester's task is held, and the driver posts the report as the claim's boot-token caller. The
// daemon logs it as a turn's outcome and answers it, and the tester's task is still held across
// the sweeps after it; once the stand-in completes the request, the tester's task is sent at the
// next sweep.
//
// The report's answer is read after the watch of the sweeps, not before it: a daemon that took
// the report for the turn's end moves the claim out of working in a decision whose row ends in
// failed alone, so the route answers that decision's error, and the check must still read that it
// sent the tester's task before the turn's actual end, which is what such a daemon does wrong.
func (r *turnHoldDeliveryLive) legacyRefusedReportHolds() {
	t := r.t
	implementer, tester := r.token(r.legacy, claim.RoleImplementer), r.token(r.legacy, claim.RoleTester)
	reporting := r.stands[implementer]
	r.warmUp(r.legacy)

	marker := "LEGACY-" + randomSuffix(t)
	reporting.streamTurn(marker)
	r.deliver(implementer, marker)
	r.await(string(implementer)+"'s turn to run with its request kept open at its stand-in", 2*time.Minute, func() bool {
		return reporting.openStreams() > 0 && r.claim(implementer).State == string(supervise.StateWorking)
	})
	from := r.daemon.count()
	pending := r.heldBehind("sent-in-turn", r.legacy)

	generation := r.claim(implementer).Generation
	tokenFile := runtime.SecretFilePath(r.cfg.StateDir, string(implementer))
	bootToken, err := os.ReadFile(tokenFile)
	if err != nil || len(bootToken) == 0 {
		t.Fatalf("read %s's boot token from %s: %v (%d bytes)", implementer, tokenFile, err, len(bootToken))
	}
	defer r.tokenNowhere(implementer, string(bootToken))
	reported, posted := r.daemon.count(), time.Now()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/turn-outcome", claim.TurnOutcomeRequest{
		BootCaller: claim.BootCaller{BootToken: string(bootToken)}, Generation: generation,
		Sequence: turnHoldLegacySequence, Outcome: claim.TurnRefused, HTTPStatus: http.StatusTooManyRequests,
	}, false)
	r.note("posted to POST /legion/v1/claims/turn-outcome an older plugin's report of a refused loop of %s, as its boot-token caller (the token read from %s, never printed): "+
		"generation %d, sequence %d, outcome %s, httpStatus %d, no unprompted; the daemon answered %d %s",
		implementer, tokenFile, generation, turnHoldLegacySequence, claim.TurnRefused, http.StatusTooManyRequests, status, strings.TrimSpace(string(body)))
	var received *loggedRecord
	if !within(adoptionNextSweep, func() bool {
		received = r.daemon.firstAfter(reported, func(record loggedRecord) bool {
			return logOf(adoptionTurnEndedMessage, implementer)(record) && record.Attrs["refused"] == true &&
				record.Attrs["sequence"] == float64(turnHoldLegacySequence)
		})
		return received != nil
	}) {
		r.fails("receipt", "the daemon wrote no %q for %s with refused true and sequence %d within %s of the report", adoptionTurnEndedMessage, implementer, turnHoldLegacySequence, adoptionNextSweep)
	}
	r.note("the daemon received the report: %q for %s with %v", received.Message, implementer, received.Attrs)

	// A report taken for the turn's end would have the task sent at the next sweep, or once the
	// grace for that turn's activity report runs out (turnEndReportGrace) and at the sweep after.
	watch := turnEndReportGrace + adoptionNextSweep
	if within(watch, func() bool { return r.sentTo(r.legacy, from) != "" }) {
		r.fails("sent-on-report", "%s's phase task was sent on the report, before %s's turn's actual stream end: %s", tester, implementer, r.sentTo(r.legacy, from))
	}
	holds := r.logs(func(record loggedRecord) bool { return holdOf(tester, implementer)(record) && record.at.After(posted) })
	if len(holds) < 2 {
		r.fails("hold-stands", "the daemon wrote %d hold records of %s behind %s in the %s after the report, want at least two sweeps' worth", len(holds), tester, implementer, watch)
	}
	var answer claim.TurnOutcomeResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Failed {
		r.fails("receipt", "the daemon answered the report %d %s, want 200 with failed false", status, strings.TrimSpace(string(body)))
	}
	r.stillPending("sent-on-report", r.legacy, pending, from)
	r.streamOpen(r.legacy, 0, "the end of the watch after the report")
	r.note("for %s after the report the daemon wrote %d hold records of %s behind %s, and %s's task %s is still pending, unprompted and unadopted; the report was answered 200 with failed %t and refusedRun %d",
		watch, len(holds), tester, implementer, tester, pending.ID, answer.Failed, answer.RefusedRun)

	ended := r.daemon.count()
	completed := time.Now()
	reporting.endStream()
	adopted, prompted := r.sentAfter("sent-after-end", r.legacy, ended, completed, "its turn's end did not let it go")
	r.note("the stand-in completed the request; %s's task was adopted %s and prompted %s after that, at the next sweep",
		tester, adopted.Round(time.Millisecond), prompted.Round(time.Millisecond))
}

// stalePluginWaitHoldsNothing is a turn that has ended while its claim's stale-plugin relaunch
// waits for the refresh gate: the implementer's request is kept open across a restart of the
// daemon that leaves the implementer, A, B and C on an older plugin contract and the gate one
// credit, which a relaunch of A, B or C parked in the pacing holds; the stand-in then completes
// the request, and the tester's task is sent at the next sweep while that relaunch still waits.
//
// No hook, override or fault holds the gate: a real stale claim's parked wake holds it, and the
// timing setting beyond the configuration's keys is the sweep interval the daemon already gives
// its rigs (overrides.orphanSweep). The implementer's own activity report is refused for its
// contract, so the tester's adoption waits out the grace for that report (turnEndReportGrace)
// before the sweep that sends it, inside adoptionNextSweep.
func (r *turnHoldDeliveryLive) stalePluginWaitHoldsNothing() {
	t := r.t
	ctx := context.Background()
	implementer, tester := r.token(r.stale, claim.RoleImplementer), r.token(r.stale, claim.RoleTester)
	staling := r.stands[implementer]
	r.warmUp(r.stale)
	others := make([]claim.Token, 0, len(r.others))
	for _, other := range r.others {
		token := r.token(other, claim.RoleImplementer)
		r.awaitReady(token)
		r.await(string(token)+" to answer its warm-up task", paneReady, func() bool {
			held := r.claim(token)
			return held.Pending == nil && held.State != string(supervise.StateWorking)
		})
		others = append(others, token)
	}
	r.note("A, B and C (%s) answered their warm-up tasks and hold nothing", others)

	marker := "STALE-" + randomSuffix(t)
	staling.streamTurn(marker)
	r.deliver(implementer, marker)
	r.await(string(implementer)+"'s turn to run with its request kept open at its stand-in", 2*time.Minute, func() bool {
		return staling.openStreams() > 0 && r.claim(implementer).State == string(supervise.StateWorking)
	})
	from := r.daemon.count()
	pending := r.heldBehind("sent-in-turn", r.stale)
	before, launches := r.claim(implementer), len(r.rt.LaunchesOf(implementer))
	if before.PluginContract != api.DaemonAPIVersion() {
		t.Fatalf("%s registered plugin contract %d, want this daemon's %d, on which its turn starts", implementer, before.PluginContract, api.DaemonAPIVersion())
	}
	older := api.DaemonAPIVersion() - 1
	if older < api.DaemonAPIFloor() {
		t.Fatalf("the contract below this daemon's, %d, is below its floor %d, so no older plugin it relaunches is at it", older, api.DaemonAPIFloor())
	}

	r.d.stop()
	for _, token := range append([]claim.Token{implementer}, others...) {
		c, found, err := r.st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read %s while the daemon is stopped: found %t, %v", token, found, err)
		}
		c.PluginContract = older
		if err := r.st.PutClaim(ctx, c); err != nil {
			t.Fatalf("write %s's plugin contract %d while the daemon is stopped: %v", token, older, err)
		}
	}
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = turnHoldStaleWakes, turnHoldStaleBurst
	o := r.overrides()
	o.orphanSweep = turnHoldSweep
	booted, booting := r.daemon.count(), time.Now()
	r.d = startDaemonLoggingFor(r.root, r.t, r.cfg, o, slog.New(r.daemon))
	r.d.t = r.t
	r.note("stopped the daemon with every pane running and %s's request open; wrote the recorded plugin contract of %s and of A, B and C to %d, "+
		"below this daemon's %d and at or above its floor %d, through the store's PutClaim, leaving %s on %d; booted the daemon again over the same store, "+
		"API port and worker-stream socket with worker_wakes_per_minute %d, worker_wake_burst %d and its sweep every %s",
		implementer, implementer, older, api.DaemonAPIVersion(), api.DaemonAPIFloor(), tester, api.DaemonAPIVersion(),
		r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst, turnHoldSweep)

	var waits *loggedRecord
	if !within(adoptionNextSweep, func() bool {
		waits = r.daemon.firstAfter(booted, logOf(holdRelaunchWaitsMessage, implementer))
		return waits != nil
	}) {
		r.fails("relaunch-waits", "the daemon wrote no %q for %s within %s of the second boot", holdRelaunchWaitsMessage, implementer, adoptionNextSweep)
	}
	r.note("the second boot's pass found %s stale in its turn: %q, %v", implementer, waits.Message, waits.Attrs)

	parked, read, listed := r.parkedRefresh(booting, others)
	gateFull := r.logs(func(record loggedRecord) bool {
		return record.Message == holdGateFullMessage && record.at.After(booting)
	})
	if len(gateFull) == 0 {
		r.fails("gate-full", "the daemon wrote no %q since the second boot, though %s's wake holds the gate's credit", holdGateFullMessage, parked.Claim)
	}
	full := gateFull[len(gateFull)-1]
	r.note("GET /legion/v1/state's wakesWaiting at %s: %s; it lists %s's %s wake due at %s, %s after the read; the daemon's newest refusal of the second boot: %q, %v",
		read.Format(time.RFC3339Nano), describeWakes(listed), parked.Claim, parked.Kind, parked.DueAt.Format(time.RFC3339Nano),
		parked.DueAt.Sub(read).Round(time.Millisecond), full.Message, full.Attrs)
	if sent := r.sentTo(r.stale, from); sent != "" {
		r.fails("sent-in-turn", "%s's phase task was sent while %s's turn ran across the second boot: %s", tester, implementer, sent)
	}
	r.streamOpen(r.stale, 0, "the read of the parked relaunch")

	ended := r.daemon.count()
	completed := time.Now()
	staling.endStream()
	var refused *loggedRecord
	if !within(adoptionNextSweep, func() bool {
		refused = r.daemon.firstAfter(ended, logOf(holdGateRefusedMessage, implementer))
		return refused != nil
	}) {
		r.fails("gate-refuses", "the daemon wrote no %q for %s within %s of its turn's end", holdGateRefusedMessage, implementer, adoptionNextSweep)
	}
	r.note("the stand-in completed the request; at the turn's end %s's relaunch met the full gate: %q, %v", implementer, refused.Message, refused.Attrs)
	adopted := r.adoptedAfter("sent-after-end", r.stale, ended, completed, "it waits for the implementer's stale relaunch instead of being sent")
	state, now := r.d.state(), time.Now()
	var still *api.WakeWaiting
	for i, wake := range state.WakesWaiting {
		if wake.Claim == parked.Claim && wake.Kind == supervise.WakePluginRefresh {
			still = &state.WakesWaiting[i]
		}
	}
	if still == nil || !still.DueAt.After(now) {
		r.fails("wake-waits", "at %s's adoption wakesWaiting holds %s, want %s's %s wake still listed and due after %s", tester, describeWakes(state.WakesWaiting), parked.Claim, supervise.WakePluginRefresh, now.Format(time.RFC3339Nano))
	}
	if after := r.claim(implementer); after.Generation != before.Generation || len(r.rt.LaunchesOf(implementer)) != launches {
		r.fails("wake-waits", "at %s's adoption %s is at generation %d after %d launches, want generation %d after %d: its relaunch has run",
			tester, implementer, after.Generation, len(r.rt.LaunchesOf(implementer)), before.Generation, launches)
	}
	prompted := r.prompted("sent-after-end", r.stale, completed, "it waits for the implementer's stale relaunch instead of being sent")
	r.note("%s's task %s was adopted %s and prompted %s after the turn's end, at the next sweep; at the adoption %s's %s wake was still due at %s and %s still at generation %d",
		tester, pending.ID, adopted.at.Sub(completed).Round(time.Millisecond), prompted.Round(time.Millisecond), still.Claim, still.Kind,
		still.DueAt.Format(time.RFC3339Nano), implementer, before.Generation)
}

// parkedRefresh polls GET /legion/v1/state's wakesWaiting from the second boot, at booting, until
// it lists a stale-plugin relaunch (supervise.WakePluginRefresh) of A, B or C due
// turnHoldRefreshAhead or more after the read, and answers that wake, the moment of the read and
// what the read listed. With none listed within turnHoldRefreshWithin of the boot it fails the
// check at gate-full, naming what the last read held: the check never ends the turn without one.
func (r *turnHoldDeliveryLive) parkedRefresh(booting time.Time, others []claim.Token) (api.WakeWaiting, time.Time, []api.WakeWaiting) {
	r.t.Helper()
	for {
		listed := r.d.state().WakesWaiting
		read := time.Now()
		for _, wake := range listed {
			if wake.Kind == supervise.WakePluginRefresh && wake.DueAt.Sub(read) >= turnHoldRefreshAhead {
				for _, other := range others {
					if wake.Claim == other {
						return wake, read, listed
					}
				}
			}
		}
		if read.Sub(booting) > turnHoldRefreshWithin {
			r.fails("gate-full", "no %s wake of A, B or C due %s or more after the read was listed within %s of the second boot; wakesWaiting held %s",
				supervise.WakePluginRefresh, turnHoldRefreshAhead, turnHoldRefreshWithin, describeWakes(listed))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// describeWakes is wakes as a note names them: each wake's claim, kind and due moment.
func describeWakes(wakes []api.WakeWaiting) string {
	if len(wakes) == 0 {
		return "no wake"
	}
	named := make([]string, 0, len(wakes))
	for _, wake := range wakes {
		named = append(named, fmt.Sprintf("%s %s due %s", wake.Claim, wake.Kind, wake.DueAt.Format(time.RFC3339Nano)))
	}
	return strings.Join(named, "; ")
}

// ---- the reads the checks share ----------------------------------------------------------------

// logOf matches the daemon's records of message about token's claim.
func logOf(message string, token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return record.Message == message && record.Attrs["claim"] == string(token)
	}
}

// holdOf matches the hold record of tester's phase task held behind implementer's turn.
func holdOf(tester, implementer claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return logOf(adoptionHeldMessage, tester)(record) && record.Attrs["inTurn"] == string(implementer)
	}
}

// warmUp waits for the implementer of issue to report ready and answer the warm-up task its seed
// left pending, and reads that the tester's launch is still held at its start.
func (r *turnHoldDeliveryLive) warmUp(issue string) {
	t := r.t
	t.Helper()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	warm := r.seededFor(issue, claim.RoleImplementer)
	r.awaitReady(implementer)
	r.await(string(implementer)+" to answer its warm-up task", paneReady, func() bool {
		held := r.claim(implementer)
		return held.Pending == nil && held.State != string(supervise.StateWorking)
	})
	if got := r.stands[implementer].requestsHolding(warm.marker); got == 0 {
		t.Fatalf("the %s stand-in answered no request carrying %s's warm-up task", warm.provider, implementer)
	}
	if state := r.claim(tester).State; state != string(supervise.StateQueued) && state != string(supervise.StateLaunching) {
		t.Fatalf("%s is %s while its launch is held at its start, want it %s or %s", tester, state, supervise.StateQueued, supervise.StateLaunching)
	}
	r.note("%s answered its warm-up task and holds nothing; %s's launch is held at its start", implementer, tester)
}

// deliver gives token the operator's task that asks for marker, whose request its stand-in then
// answers as the check set it to.
func (r *turnHoldDeliveryLive) deliver(token claim.Token, marker string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: "Say the word " + marker + " and nothing else."}, true)
	if status != http.StatusOK {
		r.t.Fatalf("deliver %s's task = %d %s, want 200", token, status, body)
	}
}

// storedTurn is token's last turn as the store holds it: its start, and whether it is open, with
// no end recorded after that start (supervise.Claim.OpenTurn).
func (r *turnHoldDeliveryLive) storedTurn(token claim.Token) (time.Time, bool) {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		r.t.Fatalf("read %s from the store: found %t, %v", token, found, err)
	}
	return c.OpenTurn()
}

// heldBehind lets the launch of issue's tester go (its gate) and waits for the tester's phase task
// to be held behind the implementer's turn: the hold record. A send of the task first fails the
// check at assertion, since the implementer's turn still runs. It answers the tester's pending
// task as the hold leaves it.
func (r *turnHoldDeliveryLive) heldBehind(assertion, issue string) api.DeliveryView {
	t := r.t
	t.Helper()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	waiting := r.seededFor(issue, claim.RoleTester)
	from := r.daemon.count()
	writeProofFile(t, r.gates[tester], "")
	var hold *loggedRecord
	var state string
	r.await(string(tester)+"'s phase task held behind "+string(implementer)+"'s turn, or sent", paneReady, func() bool {
		hold = r.daemon.firstAfter(from, holdOf(tester, implementer))
		state = r.claim(tester).State
		return hold != nil || r.sentTo(issue, from) != "" || state == string(supervise.StateFailed)
	})
	if sent := r.sentTo(issue, from); sent != "" {
		r.fails(assertion, "%s's phase task was sent while %s's turn ran: %s", tester, implementer, sent)
	}
	if hold == nil {
		t.Fatalf("%s is %s before its phase task was held; its workers' output is under %s", tester, state, r.rt.paneLogs)
	}
	held := r.claim(tester)
	if held.Pending == nil || !strings.Contains(held.Pending.Task, waiting.marker) || held.Pending.DeliveredAt != nil {
		t.Fatalf("%s holds pending %+v once held, want the phase task its seed left, undelivered", tester, held.Pending)
	}
	r.note("%s reported ready (%s, session %s, plugin contract %d), and its phase task %s waits behind %s's turn: %q, %v",
		tester, held.State, held.Session, held.PluginContract, held.Pending.ID, implementer, hold.Message, hold.Attrs)
	return *held.Pending
}

// sentTo names what shows the phase task of issue's tester sent since the mark from: an adoption
// of the working copy for it, or a request carrying it at its stand-in. It is "" while neither
// does.
func (r *turnHoldDeliveryLive) sentTo(issue string, from int) string {
	tester, waiting := r.token(issue, claim.RoleTester), r.seededFor(issue, claim.RoleTester)
	var sent []string
	if adopted := r.daemon.firstAfter(from, logOf(idleRigAdoptedLine, tester)); adopted != nil {
		sent = append(sent, fmt.Sprintf("the daemon adopted the working copy for it (%v)", adopted.Attrs))
	}
	if got := r.stands[tester].requestsHolding(waiting.marker); got > 0 {
		sent = append(sent, fmt.Sprintf("its stand-in received %d requests carrying it", got))
	}
	return strings.Join(sent, ", and ")
}

// stillPending fails the check at assertion unless issue's tester still holds pending, the task its
// hold left, undelivered, with no request carrying it at its stand-in and no adoption for it since
// the mark from.
func (r *turnHoldDeliveryLive) stillPending(assertion, issue string, pending api.DeliveryView, from int) {
	r.t.Helper()
	tester := r.token(issue, claim.RoleTester)
	if sent := r.sentTo(issue, from); sent != "" {
		r.fails(assertion, "%s's phase task was sent while the implementer's turn runs: %s", tester, sent)
	}
	if held := r.claim(tester).Pending; held == nil || held.ID != pending.ID || held.DeliveredAt != nil {
		r.fails(assertion, "%s holds pending %+v while the implementer's turn runs, want %s still undelivered", tester, held, pending.ID)
	}
}

// streamOpen fails the check at stream-open unless the implementer of issue is still working and
// the one request of its turn its stand-in keeps open is still open, with no other request of the
// turn kept or held at the stand-in but the refused ones the check refused before it: what a check
// reads at each read that relies on the kept stream (at). A request Oh My Pi sent again after the
// first stalled would be a second one kept.
func (r *turnHoldDeliveryLive) streamOpen(issue string, refused int, at string) {
	r.t.Helper()
	implementer := r.token(issue, claim.RoleImplementer)
	stand := r.stands[implementer]
	state := r.claim(implementer).State
	if open, kept, held := stand.openStreams(), stand.streamedTurns(), stand.heldTurns(); open != 1 || kept != 1 || held != refused || state != string(supervise.StateWorking) {
		r.fails("stream-open", "at %s, %s's stand-in has %d streams open of the %d it kept and held %d requests, and the claim is %s; "+
			"want its one kept request still open, %d held, and the claim %s", at, implementer, open, kept, held, state, refused, supervise.StateWorking)
	}
	r.note("at %s, %s's stand-in still holds open the one request of its turn it kept (after %d refused), and the claim is %s", at, implementer, refused, state)
}

// adoptedAfter waits for the working copy to be adopted for the phase task of issue's tester once
// the implementer's turn has ended: the mark from was taken, and the moment completed read, just
// before the stand-in completed the turn's request. With no adoption within adoptionNextSweep of
// completed it fails the check at assertion, saying why the task stayed. It answers the adoption.
func (r *turnHoldDeliveryLive) adoptedAfter(assertion, issue string, from int, completed time.Time, why string) *loggedRecord {
	r.t.Helper()
	tester := r.token(issue, claim.RoleTester)
	var adopted *loggedRecord
	deadline := completed.Add(adoptionNextSweep)
	for adopted == nil && time.Now().Before(deadline) {
		if adopted = r.daemon.firstAfter(from, logOf(idleRigAdoptedLine, tester)); adopted == nil {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if adopted == nil || adopted.at.Sub(completed) > adoptionNextSweep {
		r.fails(assertion, "the working copy was not adopted for %s's phase task within %s of the implementer's turn's end, at the next sweep: %s", tester, adoptionNextSweep, why)
	}
	return adopted
}

// prompted waits for the phase task of issue's tester to reach its stand-in within
// adoptionNextSweep of completed, the moment the implementer's turn was completed, and answers how
// long after it the task arrived. Too late, it fails the check at assertion, saying why (why).
func (r *turnHoldDeliveryLive) prompted(assertion, issue string, completed time.Time, why string) time.Duration {
	r.t.Helper()
	tester, waiting := r.token(issue, claim.RoleTester), r.seededFor(issue, claim.RoleTester)
	if !within(time.Until(completed.Add(adoptionNextSweep)), func() bool { return r.stands[tester].requestsHolding(waiting.marker) > 0 }) {
		r.fails(assertion, "%s's phase task did not reach its stand-in within %s of the implementer's turn's end: %s", tester, adoptionNextSweep, why)
	}
	return time.Since(completed)
}

// sentAfter is adoptedAfter and then prompted: the tester's phase task adopted and at its
// stand-in, each within adoptionNextSweep of completed. It answers how long after completed each
// came.
func (r *turnHoldDeliveryLive) sentAfter(assertion, issue string, from int, completed time.Time, why string) (time.Duration, time.Duration) {
	r.t.Helper()
	adopted := r.adoptedAfter(assertion, issue, from, completed, why)
	return adopted.at.Sub(completed), r.prompted(assertion, issue, completed, why)
}

// tokenNowhere reads every file of the run's evidence for secret, token's boot token: the
// directory the daemon's own log is written to (liveDaemonLogEnv), which holds the transcript,
// the driver's output and each pane's, or the pane logs alone where the run names none. A file
// that holds it fails the check at token-leak, naming the file and nothing of the token. It runs
// as the check ends, whether the check got that far or failed before, so it reports with Errorf.
func (r *turnHoldDeliveryLive) tokenNowhere(token claim.Token, secret string) {
	dir := r.rt.paneLogs
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		dir = filepath.Dir(daemonLog)
	}
	var holding []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(body, []byte(secret)) {
			holding = append(holding, path)
		}
		return nil
	})
	switch {
	case err != nil:
		r.t.Errorf("read the evidence under %s for %s's boot token: %v", dir, token, err)
	case len(holding) > 0:
		if r.failedAt == "" {
			r.failedAt = "token-leak"
		}
		r.t.Errorf("token-leak: %s's boot token is in the evidence, in %s", token, strings.Join(holding, ", "))
	default:
		r.note("no file under %s, the run's evidence, holds %s's boot token", dir, token)
	}
}
