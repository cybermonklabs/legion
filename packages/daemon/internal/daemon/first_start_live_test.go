package daemon

// The booted-daemon proof that the wake pacing lets an agent's first start in its issue's run out
// before every restart and plugin refresh, in the pacing's queue `new` (supervise.WakeQueue). It
// runs on the pacing rig of wake_live_rig_test.go: the whole daemon (startDaemonLoggingFor, which
// calls run as `legion start` does) over the package's PostgreSQL and JetStream, at the shipped
// pace with no jitter on the proof's own clock, with the package's fake runtime underneath
// (waveRuntime), which records every launch and refuses the one a step names. The daemon boots
// three times over one store.
//
// Each first start reaches the daemon by the path that raises it in production: Dispatch's
// issue.updated of a person handing a root to Legion, which admission admits or re-admits and
// whose architect it starts; the start row the workflow writes for a phase worker's start
// (workflow.StartOrOwe), which the outbox runs; the controller's resume of a claim it suspended
// while its launch waited; and the owner's sign-off and the retro's completion, applied as the API
// applies them, which start the merger. The backlog is a restart's: the launches the daemon before
// left unfinished, which the boot relaunches; the stale-plugin lane's refreshes; the resumes of
// claims the idle release suspended, raised by a listener's report of a message and by a wake's
// start row; and the relaunches the runtime's ends raise. The controller's actions go through the
// daemon's routes under a registered controller's grant.
//
// Every assertion reads what production serves: GET /legion/v1/state's wakesWaiting and their
// estimates, the daemon's JSON log lines of a join (`supervise: this launch waits for its turn in
// the wake pacing`, with the three queues' lengths), of a let-out (`supervise: wake ran`, with its
// queue) and of a refused start, and the runtime's launches. The rig's ledger holds each turn to
// the pacer's turn rule (pacingTurnTo) and each let-out's line to the ledger (judge).

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The proof's issues, by number, each a root of its own tree.
const (
	// The unfinished launches the first boot relaunches as restarts: firstStartMarkedCount of them
	// from firstStartMarkedFrom, each marked for a waiting message, in the first queue, and
	// firstStartUnmarkedCount from firstStartUnmarkedFrom in the second. They are the backlog every
	// later step lets turns go to.
	firstStartMarkedFrom    = 101
	firstStartMarkedCount   = 8
	firstStartUnmarkedFrom  = 201
	firstStartUnmarkedCount = 44
	// The stale claims the first boot's stale-plugin pass refreshes: 301 and 302 in the second
	// queue, and 303, marked for a message, in the first.
	firstStartStale       = 301
	firstStartStaleMarked = 303
	// The claims the idle release suspended, which wakes resume after the first boot: 401 by a
	// listener's report of a message, 402 by a wake's start row that carries none.
	firstStartReleasedMessage = 401
	firstStartReleasedNone    = 402
	// A live claim whose process the runtime displaces after the first boot.
	firstStartDisplaced = 501
	// The first starts of step 2: 600, a new root a person hands to Legion; 601, a running issue
	// with no claim, whose implementer and second implementer start; 602, a parked root whose
	// architect ran a process in its run before, which a person hands back; 603, a running issue
	// whose implementer the controller suspended while its launch waited, before any process
	// started, marked for a message, which the controller resumes; and 604, a root at its owner's
	// acceptance, whose merger starts after the sign-off.
	firstStartAdmitted   = 600
	firstStartWorkers    = 601
	firstStartReadmitted = 602
	firstStartMarkedNew  = 603
	firstStartSignedOff  = 604
	// From 701: running issues with no claim, each the first start of an implementer a later step
	// raises.
	firstStartLater = 701
	// 801: a running issue whose implementer ran a process in the run and was retired; 802: a
	// parked root whose architect's process still runs.
	firstStartRetired     = 801
	firstStartAliveParked = 802
	// The roots whose held catch-ups the second and third boots let out by their burst: two of the
	// unmarked restarts' roots (from firstStartUnmarkedFrom), reused for their architects' catch-ups.
	firstStartSecondBurst = 202
	firstStartThirdBurst  = 203
)

// firstStartPriority is every root's own and resolved priority; no rank orders the pacing.
var firstStartPriority = liveDispatchPriority{own: new(2), resolved: new(2)}

// pacingJoinLine is the line a launch writes as it begins to wait in the wake pacing (supervise's
// wakeQueued); podRoundWaitLine the one a start the runtime refused for its pod's update round
// writes (supervise's startWaitsForPodRound); and givenUpLine the one a first start's gate writes
// as it gives up a place its caller took outside the queue new (supervise's placeFor).
const (
	pacingJoinLine   = "supervise: this launch waits for its turn in the wake pacing"
	podRoundWaitLine = "supervise: this start waits for its pod's update round"
	givenUpLine      = "supervise: the place this first start's caller took waits outside the new queue"
)

// firstStartProof is one run of the proof: the rig, and what its steps hand each other.
type firstStartProof struct {
	r *pacingLive
	// failed is the first step that failed, "" while none has: each later step then finds the
	// daemon in no state it is written for, and fails at once naming it.
	failed string
	// judged is how many of the epoch's turns have been held to their lines (judgeTurns).
	judged int
	// The claims seeded for the wakes step 1 raises after the boot.
	withMessage, withNone, displaced, aliveArchitect supervise.Claim
	// firsts is step 2's first starts in the order they joined, and backlog every other wake
	// waiting as they joined.
	firsts, backlog []*pacingWake
}

// TestABootedDaemonLetsAnAgentsFirstStartOutBeforeEveryRestartAndPluginRefresh is check
// c-first-start: each of its seven steps is a subtest, in order, on one booted daemon, which step
// 5 and step 7 boot again over the same store.
func TestABootedDaemonLetsAnAgentsFirstStartOutBeforeEveryRestartAndPluginRefresh(t *testing.T) {
	t.Parallel()
	p := &firstStartProof{r: newPacingLive(t, time.Now())}
	p.step("1-the-boot-leaves-a-backlog-in-both-queues", p.bootLeavesABacklog)
	p.step("2-first-starts-join-in-order", p.firstStartsJoin)
	p.step("3-first-starts-go-out-first-in-their-order", p.firstStartsGoOutFirst)
	p.step("4-a-kept-place-returns-to-its-queue", p.keptPlacesReturn)
	p.step("5-a-second-boot-lets-the-first-start-out-first", p.secondBoot)
	p.step("6-a-relaunch-is-a-restart", p.relaunchesAreRestarts)
	p.step("7-a-refused-launch-keeps-its-class", p.refusedLaunchesKeepTheirClass)
}

// step runs body as the subtest name, with the rig's and the daemon's failures that subtest's: a
// daemon the step boots is still the top-level test's (pacingLive.boot). A step after one that
// failed fails at once.
func (p *firstStartProof) step(name string, body func()) {
	r := p.r
	top := r.top
	if p.failed != "" {
		top.Run(name, func(t *testing.T) {
			t.Fatalf("step %s failed, so the daemon is not in the state this step is written for", p.failed)
		})
		return
	}
	if !top.Run(name, func(t *testing.T) {
		r.t = t
		if r.d != nil {
			r.d.t = t
		}
		defer func() {
			r.t = top
			if r.d != nil {
				r.d.t = top
			}
		}()
		body()
	}) {
		p.failed = name
	}
}

// Step 1. The boot leaves a backlog in both queues: relaunches of unfinished claims that ran a
// process in their issue's run, marked and not; plugin refreshes of stale claims, one of them
// marked; and, raised after the boot, a displaced relaunch and the resumes of two claims the idle
// release suspended, one with a message waiting and one with none. Each joins the queue its class
// names, none the queue new, and two turns let out two first-queue wakes, so the share's run
// stands at two as the first starts join.
func (p *firstStartProof) bootLeavesABacklog() {
	r := p.r
	t := r.t
	var waits []*pacingWake
	for i := range firstStartMarkedCount {
		n := firstStartMarkedFrom + i
		waits = append(waits, r.pacedWake(n, fmt.Sprintf("marked restart %d", n), firstStartPriority, true, supervise.WakeLaunch, r.unfinished))
	}
	for i := range firstStartUnmarkedCount {
		n := firstStartUnmarkedFrom + i
		waits = append(waits, r.pacedWake(n, fmt.Sprintf("restart %d", n), firstStartPriority, false, supervise.WakeLaunch, r.unfinished))
	}
	for n := firstStartStale; n <= firstStartStaleMarked; n++ {
		waits = append(waits, r.pacedWake(n, fmt.Sprintf("plugin refresh %d", n), firstStartPriority, n == firstStartStaleMarked,
			supervise.WakePluginRefresh, r.stale))
	}
	p.withMessage, p.withNone = p.released(firstStartReleasedMessage), p.released(firstStartReleasedNone)
	p.displaced = r.owing(firstStartDisplaced, r.idle(firstStartDisplaced, r.key(firstStartDisplaced), api.DaemonAPIVersion()))
	r.root(firstStartDisplaced, firstStartPriority, p.displaced)
	p.seedFirstStartIssues()
	last := r.key(firstStartUnmarkedFrom + firstStartUnmarkedCount - 1)
	burst := r.expect("the burst's catch-up", r.architectKey(last), last, pacingSecond, r.catchUp(last))

	r.boot()
	r.lineOf(r.burstOut(burst))
	r.checkpoint("the boot's backlog")
	waits = append(waits, r.deathWake("displaced relaunch", p.displaced, true))
	r.report(p.withMessage.Token, "the released claim with a message waiting")
	waits = append(waits, p.joined("resume of a released claim with a message waiting",
		pacingKey{claim: p.withMessage.Token, kind: supervise.WakeLaunch}, p.withMessage.Issue, pacingFirst))
	p.wakeStart(p.withNone, pods.WakeChecks)
	waits = append(waits, p.joined("resume of a released claim with no message",
		pacingKey{claim: p.withNone.Token, kind: supervise.WakeLaunch}, p.withNone.Issue, pacingSecond))
	r.checkpoint("the backlog the boot and the wakes after it raised")
	for _, w := range waits {
		p.joinedIn(w)
	}
	newQ, first, second := r.queued()
	if newQ != 0 || first == 0 || second == 0 {
		t.Fatalf("the backlog holds %d first starts, %d first-queue and %d second-queue wakes; want none, and some of each", newQ, first, second)
	}
	r.note("the backlog: %d wakes in the first queue and %d in the second, none in the queue new", first, second)
	for range 2 {
		if turn := r.turnOut(); turn.queue != pacingFirst {
			t.Fatalf("turn %d let out %s from %s, want the first queue, which takes three turns in four", turn.index, turn.wake.name, turn.queue)
		}
	}
	p.judgeTurns()
}

// Step 2. The first starts join, in this order: the architect of a root admission admits; the
// first start of a phase worker's claim of a running issue that has run no process in the run; a
// second claim of that same role; the architect of a re-admitted root, which ran a process in an
// earlier run; the controller's resume of a first start it suspended while its launch waited,
// whose claim has a message waiting as it joins; and the merger's first start after the owner's
// sign-off, which carries the sign-off's mark. Each joins the queue new, its line naming the three
// queues as they stood, and the state puts each at the next turns, in that order, ahead of every
// wake of the backlog.
func (p *firstStartProof) firstStartsJoin() {
	r := p.r
	t := r.t
	for _, key := range r.waitingKeys() {
		p.backlog = append(p.backlog, r.wakes[key])
	}
	issue := p.handOver(firstStartAdmitted)
	p.firstJoined("the architect of a root admission admits",
		pacingKey{claim: r.token(issue, claim.RoleArchitect), kind: supervise.WakeLaunch}, issue)

	issue = r.key(firstStartWorkers)
	p.phaseStart(issue, claim.RoleImplementer, "", phase.Implementing)
	p.firstJoined("the first start of a phase worker", pacingKey{claim: r.token(issue, claim.RoleImplementer), kind: supervise.WakeLaunch}, issue)
	second, err := claim.AgentToken(r.project, issue, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	p.phaseStart(issue, claim.RoleImplementer, second, phase.Implementing)
	p.firstJoined("the first start of a second agent of that role", pacingKey{claim: second, kind: supervise.WakeLaunch}, issue)

	issue = p.handOver(firstStartReadmitted)
	p.firstJoined("the architect of a re-admitted root", pacingKey{claim: r.token(issue, claim.RoleArchitect), kind: supervise.WakeLaunch}, issue)

	issue = r.key(firstStartMarkedNew)
	name := "the controller's resume of a first start marked for a message as it joins"
	r.controllerAction(p.registerController(), "/legion/v1/agents/resume", &pacingWake{issue: issue, name: name})
	p.firstJoined(name, pacingKey{claim: r.token(issue, claim.RoleImplementer), kind: supervise.WakeLaunch}, issue)

	issue = p.signOffIntoMerging(firstStartSignedOff)
	p.firstJoined("the merger's first start after the sign-off", pacingKey{claim: r.token(issue, claim.RoleMerger), kind: supervise.WakeLaunch}, issue)

	due := r.checkpoint("six first starts joined")
	for i, w := range p.firsts {
		if want := r.origin.Add(time.Duration(r.turn+1+i) * testWakeInterval); !due[w.key].Equal(want) {
			t.Fatalf("the state puts %s, first start %d, at %s, want the turn %d after the last, %s",
				w.name, i+1, due[w.key].Format(time.RFC3339Nano), i+1, want.Format(time.RFC3339Nano))
		}
	}
	last := due[p.firsts[len(p.firsts)-1].key]
	for _, w := range p.backlog {
		if !due[w.key].After(last) {
			t.Fatalf("the state puts %s of the backlog at %s, no later than the last first start at %s",
				w.name, due[w.key].Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
		}
	}
	r.note("six first starts joined the queue new, due at the next six turns, ahead of %d waiting wakes", len(p.backlog))
}

// Step 3. Each turn lets out one wake. A message that comes for a waiting first start leaves it in
// the queue new at its place: no estimate moves. The first starts go out at the next six turns, in
// the order they joined, before every wake of the backlog, each line naming the queue new. The
// backlog then goes out by the share, unchanged: the share's run stood at two before the first
// starts went out and stands at two after them, so the next turn is the first queue's and the one
// after it the second's.
func (p *firstStartProof) firstStartsGoOutFirst() {
	r := p.r
	t := r.t
	before := r.checkpoint("before the message for a waiting first start")
	marked := p.firsts[1]
	r.message(marked)
	if marked.queue != pacingNew {
		t.Fatalf("the ledger moved %s to %s at its mark", marked.name, marked.queue)
	}
	for key, due := range r.estimates {
		if !due.Equal(before[key]) {
			t.Fatalf("the message for %s moved %s from %s to %s: a mark leaves a first start where it is",
				marked.name, r.wakes[key].name, before[key].Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
		}
	}
	for i, w := range p.firsts {
		if turn := r.turnOut(); turn.wake != w {
			t.Fatalf("turn %d let out %s from %s, want first start %d, %s", turn.index, turn.wake.name, turn.queue, i+1, w.name)
		}
	}
	if r.run != 2 {
		t.Fatalf("the share's run stands at %d after the first starts went out, want the 2 it stood at before them", r.run)
	}
	for range 6 {
		r.turnOut()
	}
	p.judgeTurns()
	for _, w := range p.firsts {
		r.before(w, p.backlog...)
		if w.out.line["queue"] != pacingNew {
			t.Fatalf("%s went out naming the queue %v, want new", w.name, w.out.line["queue"])
		}
	}
	shared := r.turns[len(r.turns)-6:]
	if shared[0].queue != pacingFirst || shared[1].queue != pacingSecond {
		t.Fatalf("the two turns after the first starts went to %s and %s, want the first queue's third turn in a row and then the second's",
			shared[0].queue, shared[1].queue)
	}
}

// Step 4. The controller suspends a waiting first start and resumes it: it goes out at its old place
// in the queue new, before a first start that joined after it. The controller suspends a waiting
// restart of the second queue, a message comes for its claim, and the controller resumes it: it
// returns in the first queue, as the kept-place rule gives a claim the first queue's rule names.
func (p *firstStartProof) keptPlacesReturn() {
	r := p.r
	t := r.t
	controller := p.registerController()
	kept := p.firstStart("first start the controller suspends and resumes", firstStartLater)
	later := p.firstStart("first start that joins after it", firstStartLater+1)
	r.checkpoint("two first starts waiting")
	r.controllerAction(controller, "/legion/v1/agents/suspend", kept)
	r.suspended(kept)
	r.checkpoint("the first start suspended")
	r.controllerAction(controller, "/legion/v1/agents/resume", kept)
	kept.waiting, kept.kept = true, true
	due := r.checkpoint("the first start resumed")
	if !due[kept.key].Before(due[later.key]) {
		t.Fatalf("the resumed %s is due at %s, after %s at %s, which joined after it",
			kept.name, due[kept.key].Format(time.RFC3339Nano), later.name, due[later.key].Format(time.RFC3339Nano))
	}

	var restart *pacingWake
	for _, key := range r.waitingKeys() {
		if w := r.wakes[key]; w.queue == pacingSecond && w.key.kind == supervise.WakeLaunch && w.key.claim != p.displaced.Token &&
			(restart == nil || due[key].After(due[restart.key])) {
			restart = w
		}
	}
	if restart == nil {
		t.Fatal("no restart waits in the second queue")
	}
	restart.name = "second-queue restart the controller suspends, marked while suspended, and resumes"
	r.controllerAction(controller, "/legion/v1/agents/suspend", restart)
	r.suspended(restart)
	r.checkpoint("the restart suspended")
	r.report(restart.key.claim, restart.name)
	r.controllerAction(controller, "/legion/v1/agents/resume", restart)
	restart.waiting, restart.kept, restart.queue, restart.entry = true, true, pacingFirst, r.turn
	r.checkpoint("the restart resumed in the first queue")

	for _, w := range []*pacingWake{kept, later} {
		if turn := r.turnOut(); turn.wake != w {
			t.Fatalf("turn %d let out %s from %s, want %s", turn.index, turn.wake.name, turn.queue, w.name)
		}
	}
	for restart.out == nil {
		r.turnOut()
	}
	p.judgeTurns()
	if restart.out.line["queue"] != pacingFirst || restart.out.line["keptPlace"] != true {
		t.Fatalf("%s went out naming the queue %v and keptPlace %v, want the first queue and its kept place",
			restart.name, restart.out.line["queue"], restart.out.line["keptPlace"])
	}
}

// Step 5. A second boot of the same store, while a first start waits behind the backlog, places it
// in the queue new again, and lets it out before every relaunch: the boot's held catch-up takes
// the new bucket's burst, and the first start the next turn.
func (p *firstStartProof) secondBoot() {
	r := p.r
	t := r.t
	waiting := p.firstStart("first start waiting as the daemon stops", firstStartLater+2)
	r.checkpoint("a first start waits behind the backlog")
	p.judgeTurns()
	carried, burst := p.reboot(firstStartSecondBurst, nil)
	p.judged = 0
	r.lineOf(r.burstOut(burst))
	p.displacedAgain(carried)
	r.checkpoint("the second boot's backlog")
	var relaunched *pacingWake
	for _, w := range carried {
		if w.key.kind == supervise.WakeCatchUp {
			continue
		}
		p.joinedIn(w)
		if w.key == waiting.key {
			relaunched = w
		}
	}
	if relaunched == nil {
		t.Fatalf("the ledger carried no wait of %s across the boot", waiting.name)
	}
	p.placedByTheBoot(relaunched)
	if turn := r.turnOut(); turn.wake != relaunched {
		t.Fatalf("the second boot's first turn let out %s from %s, want %s", turn.wake.name, turn.queue, relaunched.name)
	}
	for range 3 {
		r.turnOut()
	}
	p.judgeTurns()
	r.before(relaunched, carried...)
}

// Step 6. A first start whose process dies before it registers is relaunched as a restart: in the
// first queue, where its charged death puts it, behind the first starts that wait and behind the
// first-queue wakes that joined before it, here two restarts a message moved there. A claim that
// ran a process in the run and is started for a later step is a restart, and so is the later
// relaunch of a claim whose process was alive when its issue was re-admitted: the re-admission's
// start finds that process running and writes the architect's catch-up, which waits in the second
// queue (readmitted), and the process dies after it.
func (p *firstStartProof) relaunchesAreRestarts() {
	r := p.r
	t := r.t
	dies := p.firstStart("first start whose process dies before it registers", firstStartLater+3)
	r.checkpoint("the first start that will die waits")
	if turn := r.turnOut(); turn.wake != dies {
		t.Fatalf("turn %d let out %s, want %s", turn.index, turn.wake.name, dies.name)
	}
	process := p.process(dies)
	waiting := []*pacingWake{
		p.firstStart("first start waiting as the process dies", firstStartLater+4),
		p.firstStart("second first start waiting as the process dies", firstStartLater+5),
	}
	r.checkpoint("two first starts wait")
	var older []*pacingWake
	for _, key := range r.waitingKeys() {
		if w := r.wakes[key]; w.queue == pacingSecond && w.key.kind == supervise.WakeLaunch && w.key.claim != p.displaced.Token && len(older) < 2 {
			older = append(older, w)
		}
	}
	if len(older) < 2 {
		t.Fatalf("%d restarts wait in the second queue, want two for a message to move to the first", len(older))
	}
	for _, w := range older {
		r.message(w)
	}
	died := r.deathWake("relaunch of the first start whose process died", process, false)
	r.checkpoint("the relaunch joined")
	p.joinedIn(died)

	issue := r.key(firstStartRetired)
	p.phaseStart(issue, claim.RoleImplementer, "", phase.Implementing)
	laterStep := p.joined("start of a claim that ran a process in the run, for a later step",
		pacingKey{claim: r.token(issue, claim.RoleImplementer), kind: supervise.WakeLaunch}, issue, pacingSecond)
	r.checkpoint("the later step's start joined")
	p.joinedIn(laterStep)

	issue = p.handOver(firstStartAliveParked)
	p.readmitted(issue)
	alive := r.deathWake("relaunch of the architect whose process was alive at the re-admission",
		p.process(&pacingWake{key: pacingKey{claim: p.aliveArchitect.Token}, issue: issue, name: "the re-admitted root's running architect"}), false)
	r.checkpoint("the re-admitted architect's relaunch joined")
	p.joinedIn(alive)

	for _, w := range waiting {
		if turn := r.turnOut(); turn.wake != w {
			t.Fatalf("turn %d let out %s from %s, want %s", turn.index, turn.wake.name, turn.queue, w.name)
		}
	}
	for died.out == nil || alive.out == nil {
		r.turnOut()
	}
	p.judgeTurns()
	for _, w := range older {
		r.before(w, died)
	}
	r.before(died, alive)
}

// Step 7. The runtime refuses a first start's launch before it starts any process, as a launch
// that waits for its pod's update round: the machine tries it again a minute later. Its retry is
// still a first start and goes out at the next turn, before the backlog. The runtime refuses a
// restart's launch the same way: its retry is still a restart, and waits behind a first start
// that joins after it. A daemon boot while a first start's retry waits relaunches it as a first
// start, and lets it out before every relaunch.
func (p *firstStartProof) refusedLaunchesKeepTheirClass() {
	r := p.r
	t := r.t
	refused := p.firstStart("first start the runtime refuses", firstStartLater+6)
	r.checkpoint("the first start the runtime will refuse waits")
	retryAt := p.refuse(refused)
	p.turnsBefore(retryAt)
	r.clock.advanceTo(retryAt)
	retry := p.joined("retry of the refused first start", refused.key, refused.issue, pacingNew)
	due := r.checkpoint("the refused first start's retry joined")
	p.joinedIn(retry)
	for _, key := range r.waitingKeys() {
		if key != retry.key && !due[key].After(due[retry.key]) {
			t.Fatalf("the state puts %s at %s, no later than the retried first start at %s",
				r.wakes[key].name, due[key].Format(time.RFC3339Nano), due[retry.key].Format(time.RFC3339Nano))
		}
	}
	if turn := r.turnOut(); turn.wake != retry {
		t.Fatalf("turn %d let out %s from %s, want %s", turn.index, turn.wake.name, turn.queue, retry.name)
	}

	var restart *pacingWake
	for _, key := range r.waitingKeys() {
		if w := r.wakes[key]; w.queue == pacingSecond && w.key.kind == supervise.WakeLaunch && w.key.claim != p.displaced.Token &&
			(restart == nil || due[key].Before(due[restart.key])) {
			restart = w
		}
	}
	if restart == nil {
		t.Fatal("no restart waits in the second queue")
	}
	restart.name = "second-queue restart the runtime refuses"
	p.turnsBefore(due[restart.key])
	retryAt = p.refuse(restart)
	p.turnsBefore(retryAt)
	r.clock.advanceTo(retryAt)
	restartRetry := p.joined("retry of the refused restart", restart.key, restart.issue, pacingSecond)
	r.checkpoint("the refused restart's retry joined")
	p.joinedIn(restartRetry)
	after := p.firstStart("first start that joins after the restart's retry", firstStartLater+7)
	due = r.checkpoint("a first start joined after the restart's retry")
	if !due[after.key].Before(due[restartRetry.key]) {
		t.Fatalf("the state puts %s at %s, no earlier than %s at %s, which joined before it",
			after.name, due[after.key].Format(time.RFC3339Nano), restartRetry.name, due[restartRetry.key].Format(time.RFC3339Nano))
	}
	if turn := r.turnOut(); turn.wake != after {
		t.Fatalf("turn %d let out %s from %s, want %s", turn.index, turn.wake.name, turn.queue, after.name)
	}

	stopped := p.firstStart("first start refused just before the daemon stops", firstStartLater+8)
	r.checkpoint("the first start refused before the stop waits")
	p.refuse(stopped)
	p.judgeTurns()
	var relaunched *pacingWake
	carried, burst := p.reboot(firstStartThirdBurst, func() {
		relaunched = r.expect("the boot's relaunch of the refused first start", stopped.key, stopped.issue, pacingNew, 0)
	})
	p.judged = 0
	r.lineOf(r.burstOut(burst))
	p.displacedAgain(carried)
	r.checkpoint("the third boot's backlog")
	p.placedByTheBoot(relaunched)
	if turn := r.turnOut(); turn.wake != relaunched {
		t.Fatalf("the third boot's first turn let out %s from %s, want %s", turn.wake.name, turn.queue, relaunched.name)
	}
	p.judgeTurns()
}

// seedFirstStartIssues records, before the first boot, the issues whose first starts and restarts
// steps 2, 4, 6 and 7 raise.
func (p *firstStartProof) seedFirstStartIssues() {
	r := p.r
	project, current := r.project, api.DaemonAPIVersion()
	lingers := r.origin.Add(24 * time.Hour)

	r.root(firstStartWorkers, firstStartPriority)
	for i := range 9 {
		r.root(firstStartLater+i, firstStartPriority)
	}

	key := r.key(firstStartReadmitted)
	architect := r.token(key, claim.RoleArchitect)
	r.rootIn(firstStartReadmitted, firstStartPriority, phase.Admitted, "backlog", &lingers, supervise.Claim{Token: architect,
		Project: project, Tree: key, Issue: key, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByDaemon, Session: "ses_" + string(architect), SessionFile: "/sessions/" + string(architect) + ".jsonl",
		ServingGeneration: 1, PluginContract: current, ProcessRun: 1, BootTokenHash: supervise.HashBootToken("seeded-" + string(architect))})

	// The controller suspended the implementer of 603 while its first launch waited, before any
	// process started, so it ran none in the run; a message for it comes before the boot, which the
	// store marks a suspended claim for.
	key = r.key(firstStartMarkedNew)
	suspended := r.token(key, claim.RoleImplementer)
	r.root(firstStartMarkedNew, firstStartPriority, supervise.Claim{Token: suspended, Project: project, Tree: key, Issue: key,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByController,
		Session: "ses_" + string(suspended), SessionFile: "/sessions/" + string(suspended) + ".jsonl", PluginContract: current,
		BootTokenHash: supervise.HashBootToken("seeded-" + string(suspended))})
	r.marked(suspended)

	key = r.key(firstStartSignedOff)
	owner := r.idleRole(firstStartSignedOff, key, key, claim.RoleArchitect, current)
	r.rootIn(firstStartSignedOff, firstStartPriority, phase.Accepting, workflow.PhaseStatus(phase.Accepting), nil, owner,
		r.idleRole(1000+firstStartSignedOff, key, key, claim.RoleImplementer, current))
	seedAcceptanceRun(r.t, r.st.Pool(), key, "default", 1, owner.Token, record.RunOpen, r.origin)

	key = r.key(firstStartRetired)
	retired := r.token(key, claim.RoleImplementer)
	r.root(firstStartRetired, firstStartPriority, supervise.Claim{Token: retired, Project: project, Tree: key, Issue: key,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateRetired, Session: "ses_" + string(retired),
		SessionFile: "/sessions/" + string(retired) + ".jsonl", ServingGeneration: 1, PluginContract: current, ProcessRun: 1,
		BootTokenHash: supervise.HashBootToken("seeded-" + string(retired))})

	key = r.key(firstStartAliveParked)
	p.aliveArchitect = r.idleRole(firstStartAliveParked, key, key, claim.RoleArchitect, current)
	p.aliveArchitect.ProcessRun = 1
	r.rootIn(firstStartAliveParked, firstStartPriority, phase.Admitted, "backlog", &lingers, p.aliveArchitect)
}

// released seeds issue n as a running root whose implementer the idle release suspended: its
// process ended with its session kept, after it ran in the issue's run (supervise.Claim.ProcessRun).
func (p *firstStartProof) released(n int) supervise.Claim {
	r := p.r
	issue := r.key(n)
	token := r.token(issue, claim.RoleImplementer)
	c := supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses_" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl", ServingGeneration: 1,
		PluginContract: api.DaemonAPIVersion(), ProcessRun: 1, BootTokenHash: supervise.HashBootToken("seeded-" + string(token))}
	r.root(n, firstStartPriority, c)
	return c
}

// wakeStart writes the start a wake of kind writes for c's released role (workflow's wakeRow),
// which the outbox runs as a resume by rule, due on the outbox's wall clock.
func (p *firstStartProof) wakeStart(c supervise.Claim, kind string) {
	r := p.r
	enqueueOutbox(r.t, r.st.Pool(), r.records, mustOutboxRow(r.t, c.Issue, record.SuperviseRequest{Op: "start", Tree: c.Tree,
		Role: c.Role, Generation: 1, WakeKind: kind}, time.Now()))
}

// phaseStart writes the start of role's worker on issue for ph at generation 1, the row the
// workflow writes for a phase worker's start (workflow.StartOrOwe), naming agent where it is not
// the role's own claim, due on the outbox's wall clock.
func (p *firstStartProof) phaseStart(issue string, role claim.Role, agent claim.Token, ph phase.Phase) {
	r := p.r
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return workflow.StartOrOwe(ctx, tx, r.records, issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: role, Claim: agent,
			Task: fmt.Sprintf("Work the %s phase of %s.", ph, issue), Phase: ph, Generation: 1}, time.Now())
	}); err != nil {
		r.t.Fatalf("write the start of %s's %s: %v", issue, role, err)
	}
}

// firstStart is the first start of the implementer of issue n, which has no claim yet: the
// workflow's start of its phase (phaseStart), whose launch joins the queue new.
func (p *firstStartProof) firstStart(name string, n int) *pacingWake {
	r := p.r
	issue := r.key(n)
	p.phaseStart(issue, claim.RoleImplementer, "", phase.Implementing)
	return p.joined(name, pacingKey{claim: r.token(issue, claim.RoleImplementer), kind: supervise.WakeLaunch}, issue, pacingNew)
}

// firstJoined is the next first start of step 2 joining the queue new: its line names the queue
// new, the first starts ahead of it as its turns ahead, and each queue's length with it.
func (p *firstStartProof) firstJoined(name string, key pacingKey, issue string) {
	r := p.r
	t := r.t
	w := p.joined(name, key, issue, pacingNew)
	p.firsts = append(p.firsts, w)
	newQ, first, second := r.queued()
	line := p.joinedIn(w)
	want := map[string]any{"turnsAhead": float64(len(p.firsts) - 1), "newQueue": float64(newQ),
		"messageQueue": float64(first), "otherQueue": float64(second)}
	for _, field := range slices.Sorted(maps.Keys(want)) {
		if line[field] != want[field] {
			t.Fatalf("%s's join names %s %v, want %v: %v", name, field, line[field], want[field], line)
		}
	}
}

// joined waits for key's wake to wait in the pacing, as the state names it, and adds it to the
// ledger in queue. Each read first brings issue's supervise rows due by the outbox's wall clock
// (dueNow).
func (p *firstStartProof) joined(name string, key pacingKey, issue, queue string) *pacingWake {
	r := p.r
	testwait.Eventually(r.t, name+" to wait in the pacing", func() bool {
		p.dueNow(issue)
		_, waiting := r.waitingNow()[key]
		return waiting
	})
	return r.expect(name, key, issue, queue, 0)
}

// dueNow brings issue's outbox rows due by the outbox's wall clock, but for a catch-up the pacing
// holds (record.CatchUpHeldAt). The workflow writes a row due at its own clock, the proof's, which
// stands ahead of the wall clock the outbox reads by the turns the proof has moved it: a start of
// the issue's role, and the issue_branch row a start waits behind (record's outboxInOrder), would
// otherwise run once that wall clock caught up, minutes into the steps after. This moves when a
// row falls due and nothing of what it does, as makeDue does for a released catch-up's row.
func (p *firstStartProof) dueNow(issue string) {
	r := p.r
	if _, err := r.st.Pool().Exec(context.Background(), `update outbox set next_at = now()
		where issue = $1 and next_at > now() and next_at < $2`, issue, record.CatchUpHeldAt); err != nil {
		r.t.Fatalf("bring the outbox rows of %s due: %v", issue, err)
	}
}

// joinLine waits for the line w's join wrote (supervise's wakeQueued): the line of its claim and
// kind that follows one for each earlier let-out of that key in the epoch.
func (p *firstStartProof) joinLine(w *pacingWake) map[string]any {
	r := p.r
	nth := 1
	for _, turn := range r.turns {
		if turn.wake.key == w.key {
			nth++
		}
	}
	return testwait.Until(r.t, fmt.Sprintf("join line %d of %s (%s)", nth, w.name, w.key), func() (map[string]any, bool) {
		var lines []map[string]any
		for _, line := range loggedMessages(r.t, r.logs.String(), pacingJoinLine) {
			if line["claim"] == string(w.key.claim) && line["kind"] == string(w.key.kind) {
				lines = append(lines, line)
			}
		}
		if len(lines) < nth {
			return nil, false
		}
		return lines[nth-1], true
	})
}

// joinedIn holds w's join line to the queue the ledger holds w in.
func (p *firstStartProof) joinedIn(w *pacingWake) map[string]any {
	line := p.joinLine(w)
	if line["queue"] != w.queue {
		p.r.t.Fatalf("%s (%s) joined the queue %v, want %s: %v", w.name, w.key, line["queue"], w.queue, line)
	}
	return line
}

// placedByTheBoot holds w, a first start the boot relaunched, to the place the boot's own pass
// handed it (placeRelaunches): in the queue new, so no gate gave up a place outside it.
func (p *firstStartProof) placedByTheBoot(w *pacingWake) {
	r := p.r
	p.joinedIn(w)
	for _, line := range loggedMessages(r.t, r.logs.String(), givenUpLine) {
		if line["claim"] == string(w.key.claim) {
			r.t.Fatalf("the boot placed %s outside the queue new, and its gate gave that place up: %v", w.name, line)
		}
	}
}

// judgeTurns holds every turn of the epoch not judged yet to its line (judge), and every
// first-queue let-out among them to the bound (pacingBound).
func (p *firstStartProof) judgeTurns() {
	r := p.r
	for _, turn := range r.turns[p.judged:] {
		r.judge(turn)
	}
	for _, turn := range r.turns[p.judged:] {
		if turn.queue == pacingFirst {
			r.pacingBound(turn.wake)
		}
	}
	p.judged = len(r.turns)
}

// turnsBefore lets out every turn due before at.
func (p *firstStartProof) turnsBefore(at time.Time) {
	r := p.r
	for r.origin.Add(time.Duration(r.turn+1) * testWakeInterval).Before(at) {
		r.turnOut()
	}
}

// refuse has the runtime refuse w's launch at the next turn, which lets it out, as a launch that
// waits for its pod's update round (runtime.ErrAwaitingPodRound): nothing starts, and the machine
// tries it again after the wait its line names (supervise's startWaitsForPodRound). The runtime
// holds the launch while the clock moves half an interval on, so the retry falls between two turns
// of the pacing and the proof's clock reaches it alone; the turn's clock moves on a goroutine of
// its own, which the held launch holds (pacingLive.moveClock). It answers when the retry is due.
func (p *firstStartProof) refuse(w *pacingWake) time.Time {
	r := p.r
	t := r.t
	asked := r.rt.launchesOf(w.key.claim)
	release := r.rt.holdLaunches()
	moved := make(chan struct{})
	r.moveClock = func(at time.Time) {
		go func() {
			defer close(moved)
			r.clock.advanceTo(at)
		}()
	}
	defer func() {
		r.moveClock = nil
		release()
	}()
	if turn := r.turnOut(); turn.wake != w {
		t.Fatalf("turn %d let out %s from %s, want %s, whose launch the runtime refuses", turn.index, turn.wake.name, turn.queue, w.name)
	}
	testwait.Eventually(t, "the runtime to be asked for "+w.name+"'s launch", func() bool {
		return r.rt.launchesOf(w.key.claim) == asked+1
	})
	var launch waveLaunch
	for _, l := range r.rt.launches() {
		if l.claim == w.key.claim {
			launch = l
		}
	}
	r.clock.advance(testWakeInterval / 2)
	refusal := fake.SpawnResult{Err: fmt.Errorf("the pod of %s cannot run it before its update round: %w", w.key.claim, runtime.ErrAwaitingPodRound)}
	if launch.resumed {
		r.rt.fake().ScriptResume(refusal)
	} else {
		r.rt.fake().ScriptSpawn(refusal)
	}
	refusedAt := r.clock.Now()
	release()
	testwait.Receive(t, "the refused turn's clock move to end", moved)
	line := testwait.Until(t, "the refusal line of "+w.name, func() (map[string]any, bool) {
		for _, line := range loggedMessages(t, r.logs.String(), podRoundWaitLine) {
			if line["claim"] == string(w.key.claim) {
				return line, true
			}
		}
		return nil, false
	})
	retry, ok := line["retry"].(float64)
	if !ok || retry <= 0 {
		t.Fatalf("the refusal of %s names no retry: %v", w.name, line)
	}
	r.note("the runtime refused the launch of %s at %s; its retry is due %s later", w.name, refusedAt.Format(time.RFC3339Nano), time.Duration(retry))
	return refusedAt.Add(time.Duration(retry))
}

// process waits for the process w's launch started, as the operator's claim listing shows it, and
// answers the claim of that process for the runtime to end (deathWake).
func (p *firstStartProof) process(w *pacingWake) supervise.Claim {
	r := p.r
	var located *runtime.Locator
	testwait.Eventually(r.t, "the process of "+w.name, func() bool {
		for _, c := range r.d.claims() {
			if c.Token == w.key.claim && c.Locator != nil {
				located = c.Locator
				return true
			}
		}
		return false
	})
	return supervise.Claim{Token: w.key.claim, Issue: w.issue, Locator: located}
}

// reboot boots the daemon again over the same store (pacingLive.reboot) and answers the wakes the
// boot carries and the one the new bucket's burst lets out: the held catch-up of the lowest row,
// which the boot restores first. Where no catch-up waited as the daemon stopped, the proof writes
// one for issue n's architect while no daemon runs, so the burst goes to a wake no relaunch is. also,
// where set, runs then too.
func (p *firstStartProof) reboot(n int, also func()) (carried []*pacingWake, burst *pacingWake) {
	r := p.r
	carried = r.reboot(func() {
		for _, key := range r.waitingKeys() {
			if w := r.wakes[key]; w.key.kind == supervise.WakeCatchUp && (burst == nil || w.row < burst.row) {
				burst = w
			}
		}
		if burst == nil {
			issue := r.key(n)
			burst = r.expect("the boot's burst catch-up", r.architectKey(issue), issue, pacingSecond, r.catchUp(issue))
		}
		if also != nil {
			also()
		}
	})
	return carried, burst
}

// displacedAgain reports again, to the daemon booted now, the end of the displaced process whose
// relaunch waited as the daemon before it stopped, where the boot carried that relaunch
// (pacingLive.reboot). A runtime reports a process that ended gone to the daemon that boots after
// the end; the fake runtime keeps no account of an end it reported once and answers the boot's
// reads of that process as alive, so the proof reports the end again, at the boot's moment, as the
// end the carried relaunch is of.
func (p *firstStartProof) displacedAgain(carried []*pacingWake) {
	r := p.r
	key := pacingKey{claim: p.displaced.Token, kind: supervise.WakeLaunch}
	if !slices.ContainsFunc(carried, func(w *pacingWake) bool { return w.key == key }) {
		return
	}
	r.rt.fake().Emit(runtime.Observation{Locator: *p.displaced.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true})
	testwait.Eventually(r.t, "the displaced process's end to raise its relaunch in the booted daemon", func() bool {
		_, waiting := r.waitingNow()[key]
		return waiting
	})
}

// handOver is a person handing root n to Legion in Dispatch (p0StartLive.handOver): a new root,
// which admission admits, or a parked one, which it re-admits at its next generation.
func (p *firstStartProof) handOver(n int) string {
	return (&p0StartLive{liveProof: p.r.liveProof}).handOver(n, "", firstStartPriority)
}

// readmitted waits for admission to re-admit issue at generation 2 and for the outbox to run the
// architect's start that re-admission wrote, behind the issue's branch row (dueNow). The architect's
// process runs, so the start writes the architect's catch-up in place of a launch, held in the
// pacing's second queue (workflow's claimReady, the catch-up lane), which it answers as the ledger
// holds it, with its row for the outbox's wall clock (makeDue).
func (p *firstStartProof) readmitted(issue string) *pacingWake {
	r := p.r
	key := r.architectKey(issue)
	testwait.Eventually(r.t, issue+"'s re-admission and its architect's catch-up", func() bool {
		p.dueNow(issue)
		if r.d.state().Issues[issue].Generation != 2 {
			return false
		}
		_, waits := r.waitingNow()[key]
		return waits
	})
	// Only the row id is read: makeDue needs it to bridge the outbox's wall clock, as laterCatchUp's.
	var row int64
	if err := r.st.Pool().QueryRow(context.Background(), `select id from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'catch-up'`, issue).Scan(&row); err != nil {
		r.t.Fatalf("locate the re-admitted architect's catch-up for its wall-clock publication: %v", err)
	}
	w := r.expect("catch-up of the architect running as its root was re-admitted", key, issue, pacingSecond, row)
	r.checkpoint("the re-admitted architect's catch-up joined")
	return w
}

// signOffIntoMerging moves issue n, which stands at its owner's acceptance, into merging as the
// API applies its facts: the root architect's sign_off of the acceptance's open run moves it into
// the retro, and the implementer's completion of the retro into merging, which starts the merger.
func (p *firstStartProof) signOffIntoMerging(n int) string {
	r := p.r
	key := r.key(n)
	var entry record.StepEntry
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = r.records.OpenStep(ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the open run of %s's acceptance: %v", key, err)
	}
	p.apply("api", "sign-off-"+key, intake.SignOff{Issue: key, By: r.token(key, claim.RoleArchitect), Generation: 1, Entry: entry})
	p.inPhase(key, phase.Retro)
	p.apply("api", "retro-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
		Claim: r.token(key, claim.RoleImplementer), Summary: "retro done", Commit: "sha-" + key})
	p.inPhase(key, phase.Merging)
	return key
}

// apply applies fact as the daemon's intake applies one from source under its event id.
func (p *firstStartProof) apply(source, id string, fact intake.Fact) {
	r := p.r
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	if _, err := apply(context.Background(), source, id, fact); err != nil {
		r.t.Fatalf("apply %s: %v", id, err)
	}
}

// inPhase waits for the state to show issue in want.
func (p *firstStartProof) inPhase(issue string, want phase.Phase) {
	r := p.r
	testwait.Eventually(r.t, fmt.Sprintf("%s to stand in %s", issue, want), func() bool {
		return r.d.state().Issues[issue].Phase == want
	})
}

// registerController registers the project's controller with the daemon now booted and answers
// it, whose grants the controller's actions carry (p0StartLive.registerController).
func (p *firstStartProof) registerController() *p0StartLive {
	controller := &p0StartLive{liveProof: p.r.liveProof}
	controller.registerController()
	return controller
}
