//go:build e2e

// Log messages stay literal here so the same driver can test production code
// from before the takeover behavior, without importing its new symbols.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rejectedHelloPrefix = "worker-stream: rejected hello ("
	refusedAlreadyBound = "worker-stream: rejected hello (already bound to a live stream)"
	refusedOlderBound   = "worker-stream: rejected hello (already bound to a live stream of an older generation, which has been told to stop)"
	refusedStale        = "worker-stream: rejected hello (stale worker generation)"
	refusedUnknown      = "worker-stream: rejected hello (unknown boot token)"
	olderToldToStop     = "worker-stream: told an older generation's connection to stop"
	droppedStaleEvent   = "supervise: dropped a stale event"
	launchWaiting       = "supervise: waiting before the next launch"
	registrationHeld    = "supervise: the worker stream refuses this launch while an older generation's connection is bound; its registration deadline is held, charging nothing"
	fleetAlertPrefix    = "LEGION FLEET ALERT: "
	newerProcessRefused = "newer_process_refused"
)

const (
	shimGrace          = 5 * time.Second
	newerBindsWithin   = 2 * time.Minute
	lockOutReported    = 5 * time.Minute
	lockOutWatched     = 10 * time.Minute
	rigAllowance       = 5 * time.Second
	reportAllowance    = 90 * time.Second
	stopFrameWait      = 90 * time.Second
	launchWait         = 3 * time.Minute
	idleWait           = 6 * time.Minute
	unknownTokenWindow = 20 * time.Second
)

type lockoutLive struct {
	*rig
	first, stubborn, restarted string
	b, a2, b2                  *localPane
}

//nolint:paralleltest // startRig restores the process environment through fixtureenv.Live and t.Setenv.
func TestTheCurrentProcessWinsItsWorkerStreamLive(t *testing.T) {
	r := newLockoutLive(t)
	r.step("step1-the-older-process-is-told-to-stop-and-the-newer-binds", r.olderIsToldToStop)
	r.step("step2-a-second-shim-of-the-bound-generation-is-refused", r.secondShimIsRefused)
	r.step("step3-an-older-process-that-will-not-stop-holds-the-claim-for-ten-minutes", r.olderHoldsTenMinutes)
	r.step("step4-the-cut-older-process-is-refused-and-told-and-the-newer-stays-bound", r.cutOlderIsRefused)
	r.step("step5-after-a-daemon-restart-the-older-process-is-still-refused-and-told", r.restartKeepsTheOlderRefused)
	r.step("step6-a-boot-token-the-daemon-never-minted-keeps-its-shim-running", r.unmintedTokenRuns)
}

func newLockoutLive(t *testing.T) *lockoutLive {
	t.Helper()
	r := &lockoutLive{rig: startRig(t, rigOptions{script: "scripts/e2e/lockout-generations.sh", model: rigModelGateway})}
	r.first, r.stubborn, r.restarted = r.cfg.Project+"-1", r.cfg.Project+"-2", r.cfg.Project+"-3"
	var seeds []rigSeed
	for _, key := range []string{r.first, r.stubborn, r.restarted} {
		seeds = append(seeds, rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer,
			task: "Reply with the one word READY and nothing else. Call no tool."})
	}
	r.seed(seeds...)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerWakeInterval = 30 * time.Second
	r.boot()
	for _, key := range []string{r.first, r.stubborn, r.restarted} {
		token := r.token(key, claim.RoleImplementer)
		r.awaitReady(token)
		r.awaitIdle(token)
	}
	return r
}

func (r *lockoutLive) awaitIdle(token claim.Token) {
	r.t.Helper()
	r.await(string(token)+" to answer its task and stand idle", idleWait, func() bool {
		c := r.claim(token)
		if c.State == string(supervise.StateFailed) {
			r.t.Fatalf("%s failed; its workers' output is under %s", token, r.rt.paneLogs)
		}
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})
	pane := r.rt.current(token)
	r.note("%s is idle at generation %d (pid %d)", token, pane.spec.Generation, pane.pid)
}

func (r *lockoutLive) olderIsToldToStop() {
	token := r.token(r.first, claim.RoleImplementer)
	from := r.daemon.count()
	a := r.rt.current(token)
	bound := r.boundConn(a.spec.BootToken)
	r.rt.detach(token)
	r.note("%s: A (generation %d, pid %d) reported gone at %s while running and connected", token, a.spec.Generation, a.pid, clockAt(time.Now()))
	b := r.awaitNextLaunch(token, a)
	bHello := r.awaitHello(b.spec.BootToken, b.at, launchWait)
	r.note("B (generation %d, pid %d) launched at %s, first hello at %s", b.spec.Generation, b.pid, clockAt(b.at), clockAt(bHello))
	stop, told := r.awaitFrameOn(a.spec.BootToken, bound.id, shimwire.TypeShutdown, bHello, stopFrameWait)
	if !told {
		r.baseLockOut(token, a, b, bHello, bound)
	}
	for _, c := range r.relay.connsOf(a.spec.BootToken) {
		for _, f := range c.toShim {
			if f.typ == shimwire.TypeShutdown && f.at.Before(bHello) {
				r.fails("no-stop-before-hello", "A got a shutdown at %s before B's first hello at %s", clockAt(f.at), clockAt(bHello))
			}
		}
	}
	aEnded := r.awaitEnd(a, stop.at.Add(shimGrace+rigAllowance))
	r.await("A's connection to close", rigAllowance, func() bool {
		return !r.connByID(a.spec.BootToken, bound.id).closedAt.IsZero()
	})
	aConn := r.connByID(a.spec.BootToken, bound.id)
	bConn := r.awaitBound(b.spec.BootToken, bHello, newerBindsWithin+rigAllowance)
	if bConn.ackAt.Before(aConn.closedAt) || bConn.ackAt.Sub(bHello) > newerBindsWithin {
		r.fails("newer-binds-after-older-within-2m", "B bound at %s, A closed at %s, B first said hello at %s", clockAt(bConn.ackAt), clockAt(aConn.closedAt), clockAt(bHello))
	}
	r.note("A got shutdown at %s (%s after B's hello), ended at %s, closed at %s; B bound at %s; A's frames: %s",
		clockAt(stop.at), stop.at.Sub(bHello), clockAt(aEnded), clockAt(aConn.closedAt), clockAt(bConn.ackAt), aConn.typesToShim())
	refusals := r.logsFrom(from, func(rec loggedRecord) bool {
		return strings.HasPrefix(rec.Message, rejectedHelloPrefix) && rec.Attrs["claim"] == string(token)
	})
	if len(refusals) == 0 {
		r.fails("refusal-names-generations", "the daemon logged no refused hello of B")
	}
	for _, rec := range refusals {
		if rec.Message != refusedOlderBound || !generationIs(rec.Attrs["generation"], b.spec.Generation) || !generationIs(rec.Attrs["boundGeneration"], a.spec.Generation) {
			r.fails("refusal-names-generations", "B's refusal does not name %s, generation %d, bound generation %d: %s", token, b.spec.Generation, a.spec.Generation, describe(rec))
		}
	}
	r.awaitLogFrom("the successful older-connection stop write", from, rigAllowance, func(rec loggedRecord) bool {
		return rec.Message == olderToldToStop && rec.Attrs["claim"] == string(token)
	})
	toldLines := r.logsFrom(from, func(rec loggedRecord) bool {
		return rec.Message == olderToldToStop && rec.Attrs["claim"] == string(token)
	})
	if len(toldLines) != 1 || !generationIs(toldLines[0].Attrs["generation"], b.spec.Generation) || !generationIs(toldLines[0].Attrs["boundGeneration"], a.spec.Generation) {
		r.fails("stop-write-once", "got %d stop-write records for %s, want one naming generations %d and %d: %v", len(toldLines), token, b.spec.Generation, a.spec.Generation, toldLines)
	}
	r.awaitReady(token)
	readyAt := time.Now()
	for _, probe := range r.rt.probesOf(token, aConn.closedAt) {
		if !probe.at.After(readyAt) {
			r.fails("no-probe", "the daemon probed %s at %s between A's close and B ready", token, clockAt(probe.at))
		}
	}
	r.awaitLogFrom("A's stale StreamClosed", from, rigAllowance, func(rec loggedRecord) bool {
		return rec.Message == droppedStaleEvent && rec.Attrs["claim"] == string(token) && rec.Attrs["event"] == "StreamClosed"
	})
	dropped := r.logsFrom(from, func(rec loggedRecord) bool {
		return rec.Message == droppedStaleEvent && rec.Attrs["claim"] == string(token) && rec.Attrs["event"] == "StreamClosed"
	})
	if len(dropped) != 1 || dropped[0].Attrs["got"] != fmt.Sprint(a.spec.Generation) || dropped[0].Attrs["held"] != fmt.Sprint(b.spec.Generation) {
		r.fails("close-is-not-the-claims", "got %d dropped StreamClosed records, want one naming generations %d and %d: %v", len(dropped), a.spec.Generation, b.spec.Generation, dropped)
	}
	r.expectBoundTo(token, b)
	r.note("stop write: %s; stale close: %s; %d refusals, first %s", describe(toldLines[0]), describe(dropped[0]), len(refusals), describe(refusals[0]))
	r.b = b
}

func (r *lockoutLive) baseLockOut(token claim.Token, a, b *localPane, bHello time.Time, bound relayConn) {
	windowEnd := time.Now()
	aConn := r.connByID(a.spec.BootToken, bound.id)
	// The base's refusal has no claim attribute.
	refused := r.logs(func(rec loggedRecord) bool {
		claimed, named := rec.Attrs["claim"]
		return rec.Message == refusedAlreadyBound && (!named || claimed == string(token)) &&
			!rec.at.Before(bHello.Add(-time.Second)) && !rec.at.After(windowEnd)
	})
	for _, rec := range refused {
		r.note("%s", describe(rec))
	}
	if len(refused) == 0 {
		r.fails("base-refuses-newer", "A got no stop frame within %s of B's first hello, but no refused hello said already bound to a live stream", stopFrameWait)
	}
	first, last := clockAt(refused[0].at), clockAt(refused[len(refused)-1].at)
	if !aConn.closedAt.IsZero() && !aConn.closedAt.After(windowEnd) {
		r.fails("stop-frame", "A (generation %d) got no stop frame within %s of B's (generation %d) first hello at %s; the daemon refused B `already bound to a live stream` %d times, from %s to %s, until A's connection ended at %s",
			a.spec.Generation, stopFrameWait, b.spec.Generation, clockAt(bHello), len(refused), first, last, clockAt(aConn.closedAt))
	}
	r.fails("stop-frame", "A (generation %d) got no stop frame within %s of B's (generation %d) first hello at %s; the daemon refused B `already bound to a live stream` %d times, from %s to %s, through the window, and A's connection had not ended by its end at %s",
		a.spec.Generation, stopFrameWait, b.spec.Generation, clockAt(bHello), len(refused), first, last, clockAt(windowEnd))
}

func (r *lockoutLive) secondShimIsRefused() {
	if r.b == nil {
		r.fails("after-step1", "step 1 left no bound newer process")
	}
	token := r.token(r.first, claim.RoleImplementer)
	conn, _ := r.conn(token)
	sequence := sequenceOf(conn)
	if sequence == 0 {
		r.fails("bound-registration", "B has no sequenced registration")
	}
	from, started := r.daemon.count(), time.Now()
	c := r.rt.startShim("C", r.b.spec.BootToken, "sleep", "3600")
	defer c.kill()
	var refusals []loggedRecord
	r.await("two refused hellos of C", time.Minute, func() bool {
		refusals = r.logsFrom(from, func(rec loggedRecord) bool {
			return strings.HasPrefix(rec.Message, rejectedHelloPrefix) && rec.Attrs["claim"] == string(token)
		})
		return len(refusals) >= 2
	})
	for _, rec := range refusals {
		if rec.Message != refusedAlreadyBound || !generationIs(rec.Attrs["generation"], r.b.spec.Generation) || !generationIs(rec.Attrs["boundGeneration"], r.b.spec.Generation) {
			r.fails("second-shim-refused", "C's refusal does not name %s and both generations %d: %s", token, r.b.spec.Generation, describe(rec))
		}
	}
	connections := 0
	for _, rc := range r.relay.connsOf(r.b.spec.BootToken) {
		if !rc.opened.Before(started) {
			connections++
			if !rc.ackAt.IsZero() || len(rc.toShim) != 0 {
				r.fails("second-shim-refused", "C's %s was sent %s, want nothing", rc.label(), rc.typesToShim())
			}
		}
	}
	if connections < 2 || !c.running() {
		r.fails("second-shim-refused", "C made %d connections, running %v", connections, c.running())
	}
	now, _ := r.conn(token)
	if sequenceOf(now) != sequence {
		r.fails("newer-stays-bound", "B's registration moved from %d to %d", sequence, sequenceOf(now))
	}
	r.note("C (pid %d) refused %d times in %d connections, sent nothing, still running; B keeps registration %d; first refusal: %s", c.pid, len(refusals), connections, sequence, describe(refusals[0]))
}

func (r *lockoutLive) controllerSession() string {
	r.t.Helper()
	token := claim.ControllerToken(r.project)
	var session string
	r.await("the controller's live role holder", launchWait, func() bool {
		c, ok := r.heldClaim(token)
		if !ok || c.Session == "" {
			return false
		}
		holder, state, err := r.roleHolder(token)
		if err != nil || holder != c.Session || state != notify.StateLive {
			return false
		}
		session = c.Session
		return true
	})
	return session
}

func (r *lockoutLive) olderHoldsTenMinutes() {
	token := r.token(r.stubborn, claim.RoleImplementer)
	controller := r.controllerSession()
	from := r.daemon.count()
	a2 := r.rt.current(token)
	bound := r.boundConn(a2.spec.BootToken)
	before := r.claim(token)
	r.relay.makeStubborn(a2.spec.BootToken)
	r.rt.detach(token)
	b2 := r.awaitNextLaunch(token, a2)
	b2Hello := r.awaitHello(b2.spec.BootToken, b2.at, launchWait)
	charged := r.deathChargedBefore(from, token, before.Budgets.LaunchFailures+1, b2Hello)
	stop, told := r.awaitFrameOn(a2.spec.BootToken, bound.id, shimwire.TypeShutdown, b2Hello, stopFrameWait)
	if !told || !stop.dropped {
		r.fails("stop-frame", "A2 got no dropped stop frame after the newer hello")
	}
	launches := len(r.rt.LaunchesOf(token))
	r.note("%s: A2 generation %d, pid %d, stubborn; newer generation %d, pid %d, first hello %s; dropped stop %s; controller session %s live", token, a2.spec.Generation, a2.pid, b2.spec.Generation, b2.pid, clockAt(b2Hello), clockAt(stop.at), controller)
	until := b2Hello.Add(lockOutWatched)
	checkHeld := func() {
		c := r.claim(token)
		aConn := r.connByID(a2.spec.BootToken, bound.id)
		switch {
		case !a2.running() || !aConn.closedAt.IsZero():
			r.fails("older-stays-bound", "A2's process or connection ended %s into the lock-out", time.Since(b2Hello))
		case !b2.running() || r.everBound(b2.spec.BootToken):
			r.fails("newer-stays-refused", "the newer process ended or bound %s into the lock-out", time.Since(b2Hello))
		case c.Generation != b2.spec.Generation || len(r.rt.LaunchesOf(token)) != launches:
			r.fails("no-newer-generation", "claim generation %d, %d launches after %s", c.Generation, len(r.rt.LaunchesOf(token)), time.Since(b2Hello))
		case c.Budgets.LaunchFailures != charged:
			r.fails("no-launch-failure", "the claim was charged %d launch failures %s into the lock-out", c.Budgets.LaunchFailures-charged, time.Since(b2Hello))
		}
	}
	// The window is what step 3 proves: ten minutes of production's own timers, which the live
	// daemon runs on the real clock, through which A2 stays bound and the newer refused. The wait
	// asks checkHeld at each poll, so a break of the hold fails the step when it is read, and it
	// ends when the window's end has passed.
	noted := time.Time{}
	testwait.Holds(time.Until(until), 5*time.Second, func() bool {
		checkHeld()
		if time.Since(noted) >= 2*time.Minute {
			r.note("%s into the lock-out: A2 running and bound, newer refused, generation %d, %d launch failures", time.Since(b2Hello).Round(time.Second), b2.spec.Generation, charged)
			noted = time.Now()
		}
		return !time.Now().Before(until)
	})
	checkHeld()
	controllerToken := claim.ControllerToken(r.project)
	current, registered := r.heldClaim(controllerToken)
	holder, state, err := r.roleHolder(controllerToken)
	if !registered || current.Session != controller || err != nil || holder != controller || state != notify.StateLive {
		r.fails("controller-role", "controller session %s no longer holds its role live: claim %q, holder %q, state %q, error %v", controller, current.Session, holder, state, err)
	}
	ticks, sessions := 0, 0
	for _, stored := range r.storedFor(controller) {
		if stored.at.Before(b2Hello) || stored.at.After(until) {
			continue
		}
		// The rig's agents run on a model and may message the controller themselves, naming their
		// claim in the sender's roles. Such a message names its source session; the daemon's
		// publishes name none (rig_launch_test.go), and only those are its notices.
		if session := storedSourceSession(stored.data); session != "" {
			sessions++
			r.note("left out stored message %d of session %s: stored %s on %s, names %s: %v", stored.seq, session, clockAt(stored.at), stored.subject, token, strings.Contains(string(stored.data), string(token)))
			continue
		}
		notice, ok := noticeIn(stored.data)
		if strings.Contains(string(stored.data), string(token)) || (ok && (notice.claim == string(token) || strings.Contains(notice.reason, string(token)))) {
			r.fails("controller-told-nothing", "controller message at %s names %s: %s", clockAt(stored.at), token, stored.data)
		}
		if ok && notice.kind == "tick" {
			ticks++
		}
	}
	if ticks == 0 {
		r.fails("controller-tick", "no tick stored for controller session %s during the ten-minute window", controller)
	}
	held := r.logsFrom(from, func(rec loggedRecord) bool {
		return rec.Message == registrationHeld && rec.Attrs["claim"] == string(token) && generationIs(rec.Attrs["generation"], b2.spec.Generation)
	})
	if len(held) == 0 {
		r.fails("deadline-held", "the registration deadline was never held during %s", lockOutWatched)
	}
	refusals := r.logsFrom(from, func(rec loggedRecord) bool {
		return rec.Message == refusedOlderBound && rec.Attrs["claim"] == string(token)
	})
	if len(refusals) == 0 {
		r.fails("newer-stays-refused", "the daemon logged no newer-generation refusal")
	}
	for _, rec := range refusals {
		if !generationIs(rec.Attrs["generation"], b2.spec.Generation) || !generationIs(rec.Attrs["boundGeneration"], a2.spec.Generation) {
			r.fails("refusal-names-generations", "%s", describe(rec))
		}
	}
	alerts := r.logsFrom(from, func(rec loggedRecord) bool {
		return strings.HasPrefix(rec.Message, fleetAlertPrefix) && rec.Attrs["case"] == newerProcessRefused && rec.Attrs["claim"] == string(token)
	})
	if len(alerts) != 1 {
		r.fails("r6-line-once", "got %d fleet alert lines for %s, want one", len(alerts), token)
	}
	alert := alerts[0]
	if wait := alert.at.Sub(b2Hello); wait < lockOutReported || wait > lockOutReported+reportAllowance {
		r.fails("r6-line-at-5m", "fleet alert came %s after the first hello, want %s with %s allowance", wait, lockOutReported, reportAllowance)
	}
	if !generationIs(alert.Attrs["generation"], b2.spec.Generation) || !generationIs(alert.Attrs["boundGeneration"], a2.spec.Generation) {
		r.fails("r6-line-generations", "%s", describe(alert))
	}
	r.note("ten-minute window complete: %d refusals, %d held deadlines, %d stored controller ticks, no notice naming the claim, %d messages of sessions left out; alert: %s", len(refusals), len(held), ticks, sessions, describe(alert))
	r.a2, r.b2 = a2, b2
}

// storedSourceSession is the source session a stored envelope names: the session that sent it, and
// "" for a publish that names none, as the daemon's do, or for data that is no envelope, which the
// strict check then reads.
func storedSourceSession(data []byte) string {
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return ""
	}
	return envelope.SourceSession
}

// deathChargedBefore reads the one launch failure that the rig's report of A2's end charges under
// the death policy, logged before B2's first hello, and returns the budget it left. The lock-out
// starts at that hello, and from then on the claim must be charged nothing.
func (r *lockoutLive) deathChargedBefore(from int, token claim.Token, want int, hello time.Time) int {
	r.t.Helper()
	waits := r.logsFrom(from, func(rec loggedRecord) bool {
		return rec.Message == launchWaiting && rec.Attrs["claim"] == string(token) && rec.at.Before(hello)
	})
	if len(waits) != 1 || fmt.Sprint(waits[0].Attrs["launchFailures"]) != fmt.Sprint(want) {
		lines := make([]string, len(waits))
		for i, rec := range waits {
			lines[i] = describe(rec)
		}
		r.fails("no-launch-failure", "want one launch failure charged for A2's end before the first hello at %s, leaving %d; got %q", clockAt(hello), want, lines)
	}
	r.note("A2's end charged its launch failure before the first hello: %s", describe(waits[0]))
	return want
}

func (r *lockoutLive) cutOlderIsRefused() {
	if r.a2 == nil || r.b2 == nil {
		r.fails("after-step3", "step 3 left no lock-out to end")
	}
	token := r.token(r.stubborn, claim.RoleImplementer)
	from := r.daemon.count()
	r.relay.hold(r.a2.spec.BootToken)
	defer r.relay.release(r.a2.spec.BootToken)
	cut, closed := r.relay.cut(r.a2.spec.BootToken)
	if closed == 0 || !r.a2.running() {
		r.fails("cut-live-older", "cut %d connections; A2 running %v", closed, r.a2.running())
	}
	bConn := r.awaitBound(r.b2.spec.BootToken, cut, newerBindsWithin)
	if bConn.ackAt.Sub(cut) > newerBindsWithin {
		r.fails("newer-binds-within-2m", "newer bound %s after the cut", bConn.ackAt.Sub(cut))
	}
	released := time.Now()
	r.relay.release(r.a2.spec.BootToken)
	redial := r.awaitRedialToldToStop(r.a2, released)
	ended := r.awaitEnd(r.a2, redial.stop.Add(shimGrace+rigAllowance))
	refused := r.awaitRefusal(from, token, refusedStale, r.a2.spec.Generation, time.Minute)
	if !generationIs(refused.Attrs["boundGeneration"], r.b2.spec.Generation) {
		r.fails("stale-refusal-names-generations", "%s", describe(*refused))
	}
	r.note("A2 cut %s, newer bound %s; A2 redial %s, stop %s, ended %s; frames %s; %s", clockAt(cut), clockAt(bConn.ackAt), clockAt(redial.conn.helloAt), clockAt(redial.stop), clockAt(ended), redial.conn.typesToShim(), describe(*refused))
	r.expectBoundTo(token, r.b2)
}

func (r *lockoutLive) restartKeepsTheOlderRefused() {
	token := r.token(r.restarted, claim.RoleImplementer)
	a3 := r.rt.current(token)
	bound := r.boundConn(a3.spec.BootToken)
	r.relay.makeStubborn(a3.spec.BootToken)
	r.rt.detach(token)
	b3 := r.awaitNextLaunch(token, a3)
	bHello := r.awaitHello(b3.spec.BootToken, b3.at, launchWait)
	stop, told := r.awaitFrameOn(a3.spec.BootToken, bound.id, shimwire.TypeShutdown, bHello, stopFrameWait)
	if told && !stop.dropped {
		r.fails("stop-frame", "A3 got no dropped stop frame after the newer hello")
	}
	r.relay.hold(a3.spec.BootToken)
	defer r.relay.release(a3.spec.BootToken)
	cut, closed := r.relay.cut(a3.spec.BootToken)
	if closed == 0 || !a3.running() {
		r.fails("cut-live-older", "cut %d connections; A3 running %v", closed, a3.running())
	}
	from := r.daemon.count()
	stopped, serving := r.restartDaemon()
	bConn := r.awaitBound(b3.spec.BootToken, stopped, newerBindsWithin)
	if bConn.ackAt.Sub(serving) > newerBindsWithin {
		r.fails("newer-binds-after-restart", "newer bound %s after the restarted daemon served", bConn.ackAt.Sub(serving))
	}
	released := time.Now()
	r.relay.release(a3.spec.BootToken)
	if !told {
		r.baseRedialsUnknown(a3, b3, bHello, from, released)
	}
	redial := r.awaitRedialToldToStop(a3, released)
	ended := r.awaitEnd(a3, redial.stop.Add(shimGrace+rigAllowance))
	refused := r.awaitRefusal(from, token, refusedStale, a3.spec.Generation, time.Minute)
	if !generationIs(refused.Attrs["boundGeneration"], b3.spec.Generation) {
		r.fails("stale-refusal-names-generations", "%s", describe(*refused))
	}
	if unknown := r.logsFrom(from, func(rec loggedRecord) bool { return rec.Message == refusedUnknown }); len(unknown) != 0 {
		r.fails("stale-after-restart", "the restarted daemon logged unknown boot token: %s", describe(unknown[0]))
	}
	r.note("A3 cut %s, daemon stopped %s, serving %s; newer bound %s; A3 redial %s, stop %s, ended %s; %s", clockAt(cut), clockAt(stopped), clockAt(serving), clockAt(bConn.ackAt), clockAt(redial.conn.helloAt), clockAt(redial.stop), clockAt(ended), describe(*refused))
}

// baseRedialsUnknown reads, over production code that sent A3 no stop frame, what the restarted
// daemon makes of A3's redials: it no longer knows A3's replaced boot token, so it refuses each as
// unknown and sends nothing, and A3's shim keeps running. It ends the step at stop-frame only when
// every redial was so refused and A3 still runs; else at base-redial-refused or base-older-keeps-running.
func (r *lockoutLive) baseRedialsUnknown(a3, b3 *localPane, bHello time.Time, from int, released time.Time) {
	// The step waits for what it reads: three of A3's redials closed after its release, each with
	// a refusal logged, within unknownTokenWindow.
	var redials []relayConn
	var refusals []loggedRecord
	testwait.Holds(unknownTokenWindow, 250*time.Millisecond, func() bool {
		redials = redials[:0]
		for _, c := range r.relay.connsOf(a3.spec.BootToken) {
			if !c.held && !c.helloAt.Before(released) && !c.closedAt.IsZero() {
				redials = append(redials, c)
			}
		}
		refusals = r.logsFrom(from, func(rec loggedRecord) bool {
			return strings.HasPrefix(rec.Message, rejectedHelloPrefix) && !rec.at.Before(released)
		})
		return len(redials) >= 3 && len(refusals) >= len(redials)
	})
	windowEnd := time.Now()
	for _, c := range redials {
		if !c.ackAt.IsZero() || len(c.toShim) != 0 {
			r.fails("base-redial-refused", "%s was answered: acked %s, sent %s", c.label(), clockAt(c.ackAt), c.typesToShim())
		}
		r.note("A3 redial %s: hello %s, closed %s", c.label(), clockAt(c.helloAt), clockAt(c.closedAt))
	}
	for _, rec := range refusals {
		if rec.Message != refusedUnknown {
			r.fails("base-redial-refused", "a hello after A3's release was refused for another reason: %s", describe(rec))
		}
		r.note("%s", describe(rec))
	}
	if len(redials) < 3 || len(refusals) < len(redials) {
		r.fails("base-redial-refused", "A3 made %d refused redials and the daemon logged %d refused hellos within %s after its release; want at least three redials, each refused", len(redials), len(refusals), unknownTokenWindow)
	}
	if !a3.running() {
		r.fails("base-older-keeps-running", "A3 (pid %d) ended while its redials were refused", a3.pid)
	}
	r.fails("stop-frame", "A3 (generation %d) got no stop frame within %s of the newer's (generation %d) first hello at %s; after the daemon restart its %d redials were refused `unknown boot token`, %d refusals from %s to %s, with nothing sent, and A3 was still running at the window's end at %s",
		a3.spec.Generation, stopFrameWait, b3.spec.Generation, clockAt(bHello), len(redials), len(refusals), clockAt(refusals[0].at), clockAt(refusals[len(refusals)-1].at), clockAt(windowEnd))
}

func (r *lockoutLive) unmintedTokenRuns() {
	token := "never-minted-" + randomSuffix(r.t)
	from, started := r.daemon.count(), time.Now()
	s := r.rt.startShim("unminted", token, "sleep", "3600")
	defer s.kill()
	// The step waits for what it reads: three of the shim's connections and three refusals of its
	// token, within unknownTokenWindow.
	var refusals []loggedRecord
	var conns []relayConn
	testwait.Holds(unknownTokenWindow, 250*time.Millisecond, func() bool {
		refusals = r.logsFrom(from, func(rec loggedRecord) bool { return rec.Message == refusedUnknown })
		conns = r.relay.connsOf(token)
		return len(refusals) >= 3 && len(conns) >= 3
	})
	for _, c := range conns {
		if len(c.toShim) != 0 {
			r.fails("unknown-told-nothing", "%s was sent %s", c.label(), c.typesToShim())
		}
	}
	if len(refusals) < 3 || len(conns) < 3 {
		r.fails("unknown-refused", "%d refusals, %d connections within %s, want at least three", len(refusals), len(conns), unknownTokenWindow)
	}
	if !s.running() {
		r.fails("unknown-keeps-running", "the unknown-token shim ended")
	}
	r.note("unknown-token shim pid %d: %d connections and %d refusals in %s from %s, sent nothing, still running; first %s; last %s", s.pid, len(conns), len(refusals), time.Since(started).Round(time.Millisecond), clockAt(started), describe(refusals[0]), describe(refusals[len(refusals)-1]))
}

func (r *lockoutLive) awaitNextLaunch(token claim.Token, prev *localPane) *localPane {
	r.t.Helper()
	var next *localPane
	r.await("the next launch of "+string(token), launchWait, func() bool {
		next = r.rt.current(token)
		return next != nil && next != prev
	})
	if next.spec.Generation <= prev.spec.Generation {
		r.fails("next-generation", "next launch generation %d, previous %d", next.spec.Generation, prev.spec.Generation)
	}
	return next
}

func (r *lockoutLive) awaitHello(bootToken string, from time.Time, within time.Duration) time.Time {
	r.t.Helper()
	var at time.Time
	r.await("a hello", within, func() bool {
		for _, c := range r.relay.connsOf(bootToken) {
			if !c.helloAt.IsZero() && !c.helloAt.Before(from) {
				at = c.helloAt
				return true
			}
		}
		return false
	})
	return at
}

func (r *lockoutLive) boundConn(bootToken string) relayConn {
	r.t.Helper()
	for _, c := range r.relay.connsOf(bootToken) {
		if !c.ackAt.IsZero() && c.closedAt.IsZero() {
			return c
		}
	}
	r.t.Fatal("the relay carries no bound connection of that launch")
	return relayConn{}
}

func (r *lockoutLive) connByID(bootToken string, id int) relayConn {
	r.t.Helper()
	for _, c := range r.relay.connsOf(bootToken) {
		if c.id == id {
			return c
		}
	}
	r.t.Fatalf("the relay has no connection %d of that launch", id)
	return relayConn{}
}

func (r *lockoutLive) awaitFrameOn(bootToken string, id int, typ string, from time.Time, within time.Duration) (relayFrame, bool) {
	r.t.Helper()
	var found relayFrame
	told := testwait.Holds(within, 100*time.Millisecond, func() bool {
		for _, f := range r.connByID(bootToken, id).toShim {
			if f.typ == typ && !f.at.Before(from) {
				found = f
				return true
			}
		}
		return false
	})
	return found, told
}

func (r *lockoutLive) awaitBound(bootToken string, from time.Time, within time.Duration) relayConn {
	r.t.Helper()
	var bound relayConn
	r.await("the newer shim to bind", within, func() bool {
		for _, c := range r.relay.connsOf(bootToken) {
			if !c.ackAt.IsZero() && c.closedAt.IsZero() && !c.ackAt.Before(from) {
				bound = c
				return true
			}
		}
		return false
	})
	return bound
}

func (r *lockoutLive) everBound(bootToken string) bool {
	for _, c := range r.relay.connsOf(bootToken) {
		if !c.ackAt.IsZero() {
			return true
		}
	}
	return false
}

func (r *lockoutLive) awaitEnd(pane *localPane, by time.Time) time.Time {
	r.t.Helper()
	select {
	case <-pane.done:
		if pane.endedAt.After(by) {
			r.fails("older-ends-in-grace", "generation %d ended at %s, past grace plus allowance at %s", pane.spec.Generation, clockAt(pane.endedAt), clockAt(by))
		}
		return pane.endedAt
	case <-time.After(max(0, time.Until(by.Add(time.Minute)))):
		r.fails("older-ends-in-grace", "generation %d (pid %d) has not been reaped a minute past %s; log %s", pane.spec.Generation, pane.pid, clockAt(by), pane.log)
		return time.Time{}
	}
}

type redialTold struct {
	conn relayConn
	stop time.Time
}

func (r *lockoutLive) awaitRedialToldToStop(pane *localPane, from time.Time) redialTold {
	r.t.Helper()
	var told redialTold
	r.await("the older shim's refused redial and stop frame", time.Minute, func() bool {
		for _, c := range r.relay.connsOf(pane.spec.BootToken) {
			if c.held || c.helloAt.IsZero() || c.helloAt.Before(from) || c.closedAt.IsZero() {
				continue
			}
			if !c.ackAt.IsZero() {
				r.fails("older-redial-refused", "%s was acked", c.label())
			}
			if stop, ok := c.firstFrame(shimwire.TypeShutdown); ok && !stop.dropped && !stop.at.After(c.closedAt) {
				told = redialTold{conn: c, stop: stop.at}
				return true
			}
			r.fails("older-told-to-stop", "%s closed with %s, no delivered stop frame", c.label(), c.typesToShim())
		}
		return false
	})
	return told
}

func (r *lockoutLive) awaitRefusal(from int, token claim.Token, message string, generation uint64, within time.Duration) *loggedRecord {
	r.t.Helper()
	return r.awaitLogFrom("the refusal "+message, from, within, func(rec loggedRecord) bool {
		return rec.Message == message && rec.Attrs["claim"] == string(token) && generationIs(rec.Attrs["generation"], generation)
	})
}

func (r *lockoutLive) expectBoundTo(token claim.Token, pane *localPane) {
	r.t.Helper()
	r.awaitReady(token)
	if c := r.claim(token); c.Generation != pane.spec.Generation {
		r.fails("newer-stays-bound", "claim generation %d, want %d", c.Generation, pane.spec.Generation)
	}
	asked := time.Now()
	conn, ok := r.conn(token)
	if !ok {
		r.fails("newer-answers", "no worker connection of %s", token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	state, err := conn.GetState(ctx)
	if err != nil {
		r.fails("newer-answers", "get_state: %v", err)
	}
	var answered relayConn
	r.await("the get_state response on the newer connection", time.Minute, func() bool {
		for _, c := range r.relay.connsOf(pane.spec.BootToken) {
			for _, sent := range c.toShim {
				if sent.typ != shimwire.TypeGetState || sent.at.Before(asked) {
					continue
				}
				for _, back := range c.toDaemon {
					if back.typ == shimwire.TypeResponse && back.id == sent.id && back.command == shimwire.TypeGetState {
						answered = c
						return true
					}
				}
			}
		}
		return false
	})
	r.note("%s stays at generation %d; get_state at %s answered by %s, streaming %v", token, pane.spec.Generation, clockAt(asked), answered.label(), state.IsStreaming)
}

func (r *lockoutLive) logsFrom(from int, want func(loggedRecord) bool) []loggedRecord {
	var out []loggedRecord
	for i, rec := range r.daemon.matching(func(loggedRecord) bool { return true }) {
		if i >= from && want(rec) {
			out = append(out, rec)
		}
	}
	return out
}

func generationIs(logged any, generation uint64) bool {
	return fmt.Sprint(logged) == fmt.Sprint(generation) || logged == float64(generation)
}

func describe(rec loggedRecord) string {
	keys := make([]string, 0, len(rec.Attrs))
	for key := range rec.Attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%s %q", clockAt(rec.at), rec.Message)
	for _, key := range keys {
		fmt.Fprintf(&b, " %s=%v", key, rec.Attrs[key])
	}
	return b.String()
}

func sequenceOf(conn any) uint64 {
	if sequenced, ok := conn.(interface{ Sequence() uint64 }); ok {
		return sequenced.Sequence()
	}
	return 0
}
