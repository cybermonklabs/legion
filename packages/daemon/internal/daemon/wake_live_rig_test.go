package daemon

// Harness for the booted pacing proofs (the kept-place proof, wake_kept_live_test.go, and the
// first-start proof, first_start_live_test.go), using newLiveProofOn, startDaemonLogging,
// the private PostgreSQL/JetStream services and waveRuntime. The independent ledger
// checks GET /legion/v1/state and the daemon's JSON log, never a production pacer.
// With noWakeJitter set, every estimate identifies the exact release turn until a
// join, leave or message mark moves the line. A machine's wake runs on the proof's
// clock, but a catch-up's work is its row's publish, which reads the outbox's wall
// clock, so the ledger holds that moment to wall-clock readings around its release.
// The ledger's turn model is the pacer's turn rule: the queue of first starts takes every
// turn while it holds a place, and otherwise First takes three turns in four while Second
// waits; a let-out of the queue of first starts counts in neither side of that share.

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The queues as a `supervise: wake ran` line names them: `new` for the queue of an agent's first
// start in its issue's run, `message` for the first queue, and `other` for the second.
const (
	pacingNew    = "new"
	pacingFirst  = "message"
	pacingSecond = "other"
)

// pacingRunRule is the number of First let-outs before Second's turn while both wait.
const pacingRunRule = 3

// pacingKey is one paced wake as GET /legion/v1/state names it in wakesWaiting: the claim it wakes
// and its kind. A catch-up names its issue's architect.
type pacingKey struct {
	claim claim.Token
	kind  supervise.WakeKind
}

func (k pacingKey) String() string { return string(k.claim) + " " + string(k.kind) }

// pacingWake records a wake's queue, original join, latest First entry for the bound,
// restored position, catch-up row and eventual let-out.
type pacingWake struct {
	key      pacingKey
	name     string
	issue    string
	queue    string
	waiting  bool
	joinedAt time.Time
	joinTurn int
	kept     bool
	entry    int
	row      int64
	out      *pacingTurn
}

// pacingTurn records the observed let-out and the independent turn-rule decision. released and
// seen bound, on the wall clock the outbox reads as a catch-up's row publishes, the moment the
// let-out's work started: released is read before the let-out could come (before the clock moves
// to the turn, or before the boot for the burst's), and seen once the work's line was first found.
type pacingTurn struct {
	index               int
	at                  time.Time
	wake                *pacingWake
	queue, wantQueue    string
	newQ, first, second int
	run                 int
	nth                 int
	line                map[string]any
	released, seen      time.Time
}

// pacingLive is one booted daemon of a proof and the rig's account of its pacing.
type pacingLive struct {
	liveProof
	// top is the top-level test, which every daemon the rig boots belongs to: a daemon a step
	// boots again outlives that step (startDaemonLoggingFor), while the step's own failures stay
	// the step's (liveProof.t).
	top    *testing.T
	logs   *syncBuffer
	clock  *waveClock
	rt     *waveRuntime
	o      overrides
	origin time.Time
	// booted is the wall clock's reading as the boot began: no publish of the outbox's starts
	// earlier.
	booted time.Time

	turn      int
	wakes     map[pacingKey]*pacingWake
	turns     []*pacingTurn
	run       int
	estimates map[pacingKey]time.Time
	// moveClock moves the clock to a turn's moment (turnOut); nil moves it on the calling goroutine
	// (waveClock.advanceTo). A turn's let-out runs its launch on the goroutine that moves the clock,
	// so a proof that holds that launch in the runtime moves the clock on a goroutine of its own.
	moveClock func(at time.Time)

	// lines is every `supervise: wake ran` line read so far, and parsed how many bytes of logs
	// they were read from.
	lines  []map[string]any
	parsed int

	mu    sync.Mutex
	sup   *supervisor
	apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
}

// newPacingLive readies a daemon over the package's broker whose clock starts at start and stands
// still, at the shipped pace with no jitter, whose Dispatch board lists every issue it holds — the
// boot lingers closed a recorded issue the listing does not name — and whose outbox sweeps its lanes
// every second, so a catch-up row the proof makes due runs within a second (makeDue). Nothing is
// seeded and nothing booted yet.
func newPacingLive(t *testing.T, start time.Time) *pacingLive {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.WorkerWakesPerMinute, proof.cfg.WorkerWakeBurst = testWakeRate, testWakeBurst
	// No boot timeout, probe or registration deadline comes due while a proof drives the clock,
	// as waveConfig has it: a launch the pacing let out waits for its agent as long as the proof
	// reads.
	proof.cfg.WorkerBootTimeout, proof.cfg.ProbeInterval = time.Hour, time.Hour
	// Every seeded root keeps its admission slot, and the cap starts or stops none of them.
	proof.cfg.AdmissionCap = 200
	proof.board.lists = true
	clock := &waveClock{now: start.UTC().Truncate(time.Millisecond)}
	r := &pacingLive{liveProof: proof, top: t, logs: &syncBuffer{}, clock: clock, rt: newWaveRuntime(clock), origin: clock.Now(),
		wakes: map[pacingKey]*pacingWake{}}
	// The runtime provisions each claim's workspace itself, so a launch reaches the fake without
	// the daemon cloning acme/widgets (fake.Runtime's InPod).
	r.rt.fake().InPod = true
	r.o = fakeRuntime(r.rt, &built{})
	r.o.clock = clock
	r.o.orphanSweep = time.Hour
	r.o.outboxSweep = time.Second
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.noWakeJitter = true
	r.o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sup, r.apply = sup, apply
	}
	return r
}

// key is the project's issue n.
func (r *pacingLive) key(n int) string { return fmt.Sprintf("%s-%d", r.cfg.Project, n) }

// token is role's claim of issue.
func (r *pacingLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// architectKey is the catch-up of issue as the state names it: its architect's wake.
func (r *pacingLive) architectKey(issue string) pacingKey {
	return pacingKey{claim: r.token(issue, claim.RoleArchitect), kind: supervise.WakeCatchUp}
}

// root seeds issue n as a root of its own tree in implementing, admitted with its lifecycle open
// and its claims bound to it (seedWorkflowTreeIn), handed to Legion on Dispatch's board under the
// issue it inherits its priority from (priority.from, "" for none) at priority, as Dispatch serves
// it at its first sequence: the record keeps the same own and resolved priority, so the boot's
// listing changes nothing of it. It answers the issue's key.
func (r *pacingLive) root(n int, priority liveDispatchPriority, claims ...supervise.Claim) string {
	r.t.Helper()
	return r.rootIn(n, priority, phase.Implementing, "in_progress", nil, claims...)
}

// rootIn is root in ph, on Dispatch's board and in the record at status; lingers, where set, is
// when the linger of a root a person parked runs out (record.Issue.Lingers).
func (r *pacingLive) rootIn(n int, priority liveDispatchPriority, ph phase.Phase, status string, lingers *time.Time,
	claims ...supervise.Claim) string {
	r.t.Helper()
	key := r.key(n)
	own, _ := record.DispatchPriority(priority.own)
	resolved, _ := record.DispatchPriority(priority.resolved)
	seedWorkflowTreeIn(r.t, r.st, r.project, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: r.cfg.Project, Tree: key, Title: key, Parent: record.ParentOf(priority.from), Phase: ph, Generation: 1,
		Status: status, DispatchStatus: status, HandedOver: true, Rank: "U", LastDispatchSeq: 1, LingerUntil: lingers,
		Priority: own, Resolved: record.Resolved{Known: true, Priority: resolved, From: priority.from}}, claims...)
	r.board.place(key, status, priority.from, true)
	r.board.prioritize(key, priority)
	for _, c := range claims {
		writePrompt(r.t, r.cfg, c.Token)
	}
	return key
}

// unfinished is the implementer of issue as a daemon stopped mid-launch left it (unfinishedLaunch):
// launching with no process, which the boot relaunches through the pacing, here with the session a
// resume reads and this daemon's plugin contract. It ran a process in its issue's run, the
// generation 1 root seeds (supervise.Claim.ProcessRun), so its relaunch is a restart, which waits
// in the queue its mark names rather than in the queue of first starts.
func (r *pacingLive) unfinished(n int, issue string) supervise.Claim {
	r.t.Helper()
	c := unfinishedLaunch(r.t, n)
	token := r.token(issue, claim.RoleImplementer)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, r.project, issue, issue, claim.RoleImplementer
	c.ServingGeneration, c.PluginContract, c.ProcessRun = 1, api.DaemonAPIVersion(), 1
	c.Session, c.SessionFile = "ses_"+string(token), "/sessions/"+string(token)+".jsonl"
	return c
}

// idle is the implementer of issue idle on a tmux pane of its own (idleRole), on contract: the
// daemon's own, or an older one, which the boot's stale-plugin pass refreshes through the pacing.
func (r *pacingLive) idle(n int, issue string, contract int) supervise.Claim {
	r.t.Helper()
	return r.idleRole(n, issue, issue, claim.RoleImplementer, contract)
}

// idleRole is role's claim of issue in tree, idle on a tmux pane of its own (liveClaim) on
// contract at serving generation 1, whose token is the one its session and locator name.
func (r *pacingLive) idleRole(n int, issue, tree string, role claim.Role, contract int) supervise.Claim {
	r.t.Helper()
	token := r.token(issue, role)
	c := liveClaim(n, token, contract)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, r.project, tree, issue, role
	c.State, c.ServingGeneration = supervise.StateIdle, 1
	return c
}

// stale is the implementer of issue idle on a plugin contract older than the daemon's, whose
// plugin refresh the boot's stale-plugin pass raises through the pacing.
func (r *pacingLive) stale(n int, issue string) supervise.Claim {
	r.t.Helper()
	return r.idle(n, issue, supervise.PodUpdateContract-1)
}

// owing is c holding a task of its phase that no turn has taken yet: work owed, so the death of
// its process is charged and relaunched.
func (r *pacingLive) owing(n int, c supervise.Claim) supervise.Claim {
	c.Pending = &supervise.Delivery{ID: "outbox:" + strconv.Itoa(n), Task: "Implement it.", Generation: 1,
		Phase: phase.Implementing, QueuedAt: r.origin.Add(-time.Minute)}
	return c
}

// marked is token's claim marked for an Envoy message before the boot, as a listener's report
// marked it under the daemon before (store.MarkClaimMessage): its paced wake waits in the first
// queue, unless it is a first start. A claim the store takes no mark for, as it takes none for a
// retired claim, fails the fixture, which would otherwise seed a mark that is not there.
func (r *pacingLive) marked(token claim.Token) {
	r.t.Helper()
	mark, err := store.MarkClaimMessage(context.Background(), r.st.Pool(), token, r.origin.Add(-time.Minute))
	if err != nil {
		r.t.Fatalf("mark %s for a waiting message: %v", token, err)
	}
	if mark.IsZero() {
		r.t.Fatalf("the store took no mark for %s, as it takes none for a retired claim", token)
	}
}

// catchUp writes issue's catch-up as a start's ready writes it while the pacing holds it
// (pacedCatchUp at record.CatchUpHeldAt), held since a minute before the boot, and answers its row.
// The boot restores every held row into the pacing in the order of their ids, before any relaunch.
func (r *pacingLive) catchUp(issue string) int64 {
	r.t.Helper()
	return pacedCatchUp(r.t, r.st.Pool(), r.records, issue, 1, r.origin.Add(-time.Minute), record.CatchUpHeldAt)
}

// expect adds a wake at the current clock moment and turn. A key whose earlier wake was let out
// may wake again, a relaunch after its launch: the new wake takes the key, and the earlier one
// keeps its let-out.
func (r *pacingLive) expect(name string, key pacingKey, issue, queue string, row int64) *pacingWake {
	r.t.Helper()
	if earlier, twice := r.wakes[key]; twice && earlier.waiting {
		r.t.Fatalf("the fixture raises %s twice while %s still waits", key, earlier.name)
	}
	w := &pacingWake{key: key, name: name, issue: issue, queue: queue, waiting: true,
		joinedAt: r.clock.Now(), joinTurn: r.turn, entry: r.turn, row: row}
	r.wakes[key] = w
	return w
}

// pacedWake seeds issue n as a root at priority (root) whose implementer claimOf builds, marked
// for a waiting message where first, and adds the boot's wake in First where marked
// and Second otherwise. Priority changes no part of the rig's turn model.
func (r *pacingLive) pacedWake(n int, name string, priority liveDispatchPriority, first bool, kind supervise.WakeKind,
	claimOf func(n int, issue string) supervise.Claim) *pacingWake {
	r.t.Helper()
	issue := r.key(n)
	c := claimOf(n, issue)
	r.root(n, priority, c)
	queue := pacingSecond
	if first {
		r.marked(c.Token)
		queue = pacingFirst
	}
	return r.expect(name, pacingKey{claim: c.Token, kind: kind}, issue, queue, 0)
}

// boot starts the daemon, its log written as JSON to logs beside the run's evidence file, and
// returns once it serves and has handed the proof its supervisor (overrides.supervising). booted
// is read right before the start. The daemon is the top-level test's, so one a step boots
// outlives that step, and a boot that fails fails the running test alone, as do the daemon's
// reads while that test runs.
func (r *pacingLive) boot() {
	r.t.Helper()
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.booted = time.Now()
	r.d = startDaemonLoggingFor(r.top, r.t, r.cfg, r.o, log)
	r.d.t = r.t
	testwait.Eventually(r.t, "run to hand the proof its supervisor", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.sup != nil
	})
}

// reboot stops the daemon and boots another over the same configuration, store, runtime and
// clock, as a deployment's restart does. The ledger starts an epoch of its own at the clock's
// moment: the new daemon's pacer has let out no turn yet, its log goes to a buffer of its own,
// and each wake it raises is a join of its own. seed runs while no daemon runs, after that
// epoch begins: a held catch-up it writes is restored before any relaunch, so the new bucket's
// burst lets it out (burstOut). Every launch that waited in the pacing when the daemon stopped
// waits again in the new daemon, in the queue it waited in: a restart keeps its class, and a
// first start stays one, as the claim's store record says (supervise.Claim.ProcessRun). It
// answers those launches, as the ledger now holds them, in the order of their keys.
func (r *pacingLive) reboot(seed func()) []*pacingWake {
	r.t.Helper()
	var carried []*pacingWake
	for _, key := range r.waitingKeys() {
		w := r.wakes[key]
		if w.key.kind == supervise.WakeCatchUp {
			r.t.Fatalf("catch-up %s still waits as the daemon stops; the rig carries launches alone across a boot", w.name)
		}
		carried = append(carried, w)
	}
	r.d.stop()
	// The stopped daemon's timers end with its process: none of them fires into the clock the
	// next daemon reads.
	r.clock.dropTimers()
	r.mu.Lock()
	r.sup, r.apply = nil, nil
	r.mu.Unlock()
	r.logs, r.lines, r.parsed = &syncBuffer{}, nil, 0
	r.origin, r.turn, r.turns, r.run, r.estimates = r.clock.Now(), 0, nil, 0, nil
	r.wakes = map[pacingKey]*pacingWake{}
	waiting := make([]*pacingWake, 0, len(carried))
	for _, w := range carried {
		waiting = append(waiting, r.expect(w.name, w.key, w.issue, w.queue, 0))
	}
	seed()
	// The port is held for the top-level test, which the daemon booted on it belongs to: a hold
	// ends with its test, and closes the listener whoever took it.
	rebindHeldPorts(r.top, &r.cfg)
	r.boot()
	return waiting
}

// supervisor is the booted daemon's supervisor.
func (r *pacingLive) supervisor() *supervisor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sup
}

// makeDue brings a released catch-up row due by the outbox's wall clock. Its recorded
// let-out stays on the proof's clock, which can stand ahead of that clock.
func (r *pacingLive) makeDue(row int64) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `update outbox set next_at = now() where id = $1 and next_at > now() and next_at < $2`,
		row, record.CatchUpHeldAt); err != nil {
		r.t.Fatalf("make catch-up row %d due: %v", row, err)
	}
}

// waitingNow is the wakes GET /legion/v1/state names in wakesWaiting, by key.
func (r *pacingLive) waitingNow() map[pacingKey]api.WakeWaiting {
	r.t.Helper()
	waiting := map[pacingKey]api.WakeWaiting{}
	for _, wake := range r.d.state().WakesWaiting {
		waiting[pacingKey{claim: wake.Claim, kind: wake.Kind}] = wake
	}
	return waiting
}

// waitingKeys is every wake the rig's account holds waiting, sorted.
func (r *pacingLive) waitingKeys() []pacingKey {
	var keys []pacingKey
	for key, w := range r.wakes {
		if w.waiting {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b pacingKey) int { return strings.Compare(a.String(), b.String()) })
	return keys
}

// differs is how waiting, a reading of the state, differs from the rig's account, "" for none.
func (r *pacingLive) differs(waiting map[pacingKey]api.WakeWaiting) string {
	var missing, extra []string
	for _, key := range r.waitingKeys() {
		if wake, ok := waiting[key]; !ok || wake.DueAt.IsZero() {
			missing = append(missing, r.wakes[key].name+" ("+key.String()+")")
		}
	}
	for key := range waiting {
		if w, ok := r.wakes[key]; !ok || !w.waiting {
			extra = append(extra, key.String())
		}
	}
	if len(missing) == 0 && len(extra) == 0 {
		return ""
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return fmt.Sprintf("the state does not name waiting, with an estimate, %v; it names waiting %v, which the proof holds no wait of", missing, extra)
}

// checkpoint waits for exactly the ledger's waiting wakes and two identical readings
// of their estimates. Each estimate must hold until a join, leave or mark moves the line.
func (r *pacingLive) checkpoint(what string) map[pacingKey]time.Time {
	r.t.Helper()
	type reading struct {
		Due        map[pacingKey]time.Time
		Difference string
	}
	var last map[pacingKey]time.Time
	observed := testwait.Until(r.t, what+": waiting wakes and exact estimates settle", func() (reading, bool) {
		waiting := r.waitingNow()
		if diff := r.differs(waiting); diff != "" {
			last = nil
			return reading{Difference: diff}, false
		}
		due := make(map[pacingKey]time.Time, len(waiting))
		for key, wake := range waiting {
			due[key] = wake.DueAt
		}
		stable := last != nil && maps.EqualFunc(last, due, time.Time.Equal)
		last = due
		return reading{Due: due}, stable
	})
	r.estimates = observed.Due
	return observed.Due
}

// queued counts the ledger's waiting places in each queue.
func (r *pacingLive) queued() (newQ, first, second int) {
	for _, w := range r.wakes {
		if !w.waiting {
			continue
		}
		switch w.queue {
		case pacingNew:
			newQ++
		case pacingFirst:
			first++
		default:
			second++
		}
	}
	return newQ, first, second
}

// pacingTurnTo is the queue the turn rule gives a turn: the queue of first starts while it holds a
// place, and otherwise the queue the share between First and Second gives it (pacingShare).
func pacingTurnTo(newQ, first, second, run int) string {
	if newQ > 0 {
		return pacingNew
	}
	return pacingShare(first, second, run)
}

// pacingShare gives First three turns in a row and Second the fourth while both wait.
func pacingShare(first, second, run int) string {
	if first > 0 && (second == 0 || run < pacingRunRule) {
		return pacingFirst
	}
	return pacingSecond
}

// pacingRunAfter is the share's run of First let-outs after a let-out of queue: one more after a
// First let-out, none after a Second one, and as it was after a let-out of the queue of first
// starts, which counts in neither side of the share.
func pacingRunAfter(queue string, run int) int {
	switch queue {
	case pacingFirst:
		return run + 1
	case pacingSecond:
		return 0
	}
	return run
}

// burstOut records turn 0: the boot's first join, w, which the fresh bucket's burst let out at the
// clock's moment of the boot, when it alone waited. Its work started after the boot began.
func (r *pacingLive) burstOut(w *pacingWake) *pacingTurn {
	r.t.Helper()
	turn := &pacingTurn{index: 0, at: r.origin, wake: w, queue: w.queue, released: r.booted}
	switch w.queue {
	case pacingNew:
		turn.newQ = 1
	case pacingFirst:
		turn.first = 1
	default:
		turn.second = 1
	}
	turn.wantQueue = pacingTurnTo(turn.newQ, turn.first, turn.second, 0)
	r.letOut(turn)
	return turn
}

// turnOut moves the clock to the pacing's next turn and answers the one wake that turn let out, as
// the state shows it: the one waiting wake that no longer waits. The rig's account of the waiting
// wakes is held to the state's before the turn, and what the turn rule gives the turn is computed
// from that account; judge holds the turn's line to it. These hold the rate too: each turn is one
// interval after the one before, it lets out exactly one place, and judge holds that place's
// letOutAt to the turn's moment, so no minute holds more than the rate plus the burst.
func (r *pacingLive) turnOut() *pacingTurn {
	t := r.t
	t.Helper()
	before := r.waitingNow()
	if diff := r.differs(before); diff != "" {
		t.Fatalf("before turn %d, %s", r.turn+1, diff)
	}
	newQ, first, second := r.queued()
	queue := pacingTurnTo(newQ, first, second, r.run)
	r.turn++
	at := r.origin.Add(time.Duration(r.turn) * testWakeInterval)
	released := time.Now()
	if r.moveClock != nil {
		r.moveClock(at)
	} else {
		r.clock.advanceTo(at)
	}
	key := testwait.Until(t, fmt.Sprintf("turn %d, at %s, to let exactly one waiting wake out", r.turn, at.Format(time.RFC3339Nano)),
		func() (pacingKey, bool) {
			now := r.waitingNow()
			var gone []pacingKey
			for key := range before {
				if _, still := now[key]; !still {
					gone = append(gone, key)
				}
			}
			for key := range now {
				if _, was := before[key]; !was {
					t.Fatalf("turn %d: %s began to wait, which nothing the proof did raised", r.turn, key)
				}
			}
			if len(gone) > 1 {
				t.Fatalf("turn %d let out %v, want one wake: one turn lets out one place", r.turn, gone)
			}
			if len(gone) == 0 {
				return pacingKey{}, false
			}
			return gone[0], true
		})
	w := r.wakes[key]
	turn := &pacingTurn{index: r.turn, at: at, wake: w, queue: w.queue, wantQueue: queue,
		newQ: newQ, first: first, second: second, run: r.run, released: released}
	r.letOut(turn)
	// Wait for the work's line before another clock move, without judging its fields yet. This
	// keeps ordering checks ahead of the log contract, fixes a machine's work at the turn's moment
	// on the proof's clock, and bounds a catch-up's publish on the wall clock (lineOf's seen).
	r.lineOf(turn)
	return turn
}

// letOut removes the wake, checks its last unchanged estimate, counts the share's run
// (pacingRunAfter), and makes a released catch-up row due for the outbox's wall clock.
func (r *pacingLive) letOut(turn *pacingTurn) {
	r.t.Helper()
	w := turn.wake
	w.waiting, w.out = false, turn
	for _, earlier := range r.turns {
		if earlier.wake.key == w.key {
			turn.nth++
		}
	}
	turn.nth++
	if due, estimated := r.estimates[w.key]; estimated && !due.Equal(turn.at) {
		r.t.Fatalf("turn %d let out %s (%s) at %s; the state's estimate for it, read while no place joined, left or was marked, named %s",
			turn.index, w.name, w.key, turn.at.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
	}
	delete(r.estimates, w.key)
	r.run = pacingRunAfter(turn.queue, r.run)
	r.turns = append(r.turns, turn)
	if w.row != 0 {
		r.makeDue(w.row)
	}
}

// wakeLinesNow is every `supervise: wake ran` line the daemon has written so far, each line of its
// log decoded once (wakeLines over what was not read before).
func (r *pacingLive) wakeLinesNow() []map[string]any {
	r.t.Helper()
	logged := r.logs.String()
	complete := strings.LastIndexByte(logged, '\n') + 1
	if complete > r.parsed {
		r.lines = append(r.lines, wakeLines(r.t, logged[r.parsed:complete])...)
		r.parsed = complete
	}
	return r.lines
}

// linesOf is every wake line of key's claim and kind whose `paced` is paced.
func (r *pacingLive) linesOf(key pacingKey, paced bool) []map[string]any {
	var lines []map[string]any
	for _, line := range r.wakeLinesNow() {
		if line["claim"] == string(key.claim) && line["kind"] == string(key.kind) && line["paced"] == paced {
			lines = append(lines, line)
		}
	}
	return lines
}

// lineOf waits for the line turn's let-out wrote: the nth paced line of its wake's claim and kind.
// A catch-up writes it where its row publishes. The first wait that finds the line reads seen,
// the wall-clock moment by which that line's work had started.
func (r *pacingLive) lineOf(turn *pacingTurn) map[string]any {
	r.t.Helper()
	w := turn.wake
	line := testwait.Until(r.t, fmt.Sprintf("the wake line of turn %d, %s (%s)", turn.index, w.name, w.key), func() (map[string]any, bool) {
		lines := r.linesOf(w.key, true)
		if len(lines) < turn.nth {
			return nil, false
		}
		return lines[turn.nth-1], true
	})
	if turn.seen.IsZero() {
		turn.seen = time.Now()
	}
	return line
}

// pacingTime is field of line as a moment, failing where it is no RFC 3339 time.
func pacingTime(t *testing.T, where string, line map[string]any, field string) time.Time {
	t.Helper()
	text, ok := line[field].(string)
	if !ok {
		t.Fatalf("%s names no %s: %v", where, field, line)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%s names %s %q, no moment: %v", where, field, text, err)
	}
	return at
}

// judge checks the queue share, original join diagnostics, restored-place marker and
// the fields of every paced let-out. Ordering and bound checks run before this. A machine's
// work runs at its turn on the proof's clock; a catch-up's publish reads the outbox's wall
// clock, so its line's moment is held to the turn's wall-clock bounds instead.
func (r *pacingLive) judge(turn *pacingTurn) map[string]any {
	t := r.t
	t.Helper()
	w := turn.wake
	line := r.lineOf(turn)
	turn.line = line
	where := fmt.Sprintf("the line of turn %d, %s (%s)", turn.index, w.name, w.key)
	for _, field := range []string{"class", "p0Waiting", "belowWaiting", "p0Run", "resolvedPriority", "prioritySeq", "legacyPacing"} {
		if _, named := line[field]; named {
			t.Fatalf("%s names removed field %s: %v", where, field, line)
		}
	}
	if turn.queue != turn.wantQueue {
		t.Fatalf("turn %d let out %s from %s; with %d first starts, %d First and %d Second waiting and %d First let-outs in a row, the turn rule gives the turn to %s",
			turn.index, w.name, turn.queue, turn.newQ, turn.first, turn.second, turn.run, turn.wantQueue)
	}
	// A reason says why a wake went ahead in the first queue (supervise.WakeRanFields): a let-out
	// of any other queue names none.
	if reason, named := line["reason"]; named && turn.queue != pacingFirst {
		t.Fatalf("%s names reason %v, which only a let-out of the first queue names: %v", where, reason, line)
	}
	waited := turn.index > w.joinTurn
	want := map[string]any{
		"queue": turn.queue, "turnsWaited": float64(turn.index - w.joinTurn), "paced": true, "waited": waited,
		"rate": float64(testWakeRate), "burst": float64(testWakeBurst),
	}
	for _, field := range slices.Sorted(maps.Keys(want)) {
		if got, named := line[field]; !named || got != want[field] {
			t.Fatalf("%s names %s %v, want %v: %v", where, field, got, want[field], line)
		}
	}
	if at := pacingTime(t, where, line, "letOutAt"); !at.Equal(turn.at) {
		t.Fatalf("%s names letOutAt %s, want the turn's moment %s: %v", where, at, turn.at, line)
	}
	if w.key.kind == supervise.WakeCatchUp {
		if _, named := line["joinedAt"]; named {
			t.Fatalf("%s invents a catch-up's unrecorded joinedAt: %v", where, line)
		}
	} else if joined := pacingTime(t, where, line, "joinedAt"); !joined.Equal(w.joinedAt) {
		t.Fatalf("%s names joinedAt %s, want its first join %s: %v", where, joined, w.joinedAt, line)
	}
	if kept, named := line["keptPlace"]; named != w.kept || (named && kept != true) {
		t.Fatalf("%s names keptPlace %v, want it named %t: %v", where, kept, w.kept, line)
	}
	var work time.Time
	if waited {
		if got := line["waitedFor"]; got != float64(turn.at.Sub(w.joinedAt)) {
			t.Fatalf("%s names waitedFor %v, want %v: %v", where, got, turn.at.Sub(w.joinedAt), line)
		}
		due := pacingTime(t, where, line, "dueAtJoin")
		for _, field := range []string{"passedBy", "leftAhead"} {
			if count, ok := line[field].(float64); !ok || count < 0 || count != float64(int(count)) {
				t.Fatalf("%s names no nonnegative count %s: %v", where, field, line)
			}
		}
		if w.key.kind != supervise.WakeCatchUp {
			if got := line["laterThanDue"]; got != float64(turn.at.Sub(due)) {
				t.Fatalf("%s names laterThanDue %v, want %v: %v", where, got, turn.at.Sub(due), line)
			}
		} else {
			later, ok := line["laterThanDue"].(float64)
			if !ok || later != float64(int64(later)) {
				t.Fatalf("%s names no laterThanDue duration: %v", where, line)
			}
			work = due.Add(time.Duration(later))
			r.publishedWithin(where, turn, line, work, "dueAtJoin plus laterThanDue")
		}
	} else {
		for _, field := range []string{"waitedFor", "dueAtJoin", "passedBy", "leftAhead", "laterThanDue"} {
			if _, named := line[field]; named {
				t.Fatalf("%s names %s although it waited nothing: %v", where, field, line)
			}
		}
	}
	if w.key.kind == supervise.WakeCatchUp {
		r.catchUpLate(where, turn, line, work)
	} else if _, late := line["turnLate"]; late {
		t.Fatalf("%s ran late although every turn and its work had an unmoving exact clock: %v", where, line)
	}
	return line
}

// publishedWithin fails unless work, the moment a catch-up's line puts its publish at (read from
// the fields from names), lies on the wall clock between turn.released and turn.seen.
func (r *pacingLive) publishedWithin(where string, turn *pacingTurn, line map[string]any, work time.Time, from string) {
	r.t.Helper()
	if work.Before(turn.released) || work.After(turn.seen) {
		r.t.Fatalf("%s puts its publish (%s) at %s, outside the wall clock's %s before its let-out and %s once its line was found: %v",
			where, from, work.Format(time.RFC3339Nano), turn.released.Format(time.RFC3339Nano), turn.seen.Format(time.RFC3339Nano), line)
	}
}

// catchUpLate holds a catch-up line's turnLate to the production rule (supervise.WakeWait's
// turnLate): the turn's own lateness, zero here because the pacer lets each place out at the very
// moment it reserved — the proof moves its clock to exactly that turn, and the burst's join
// reserves none — plus how long after the let-out at turn.at the publish started, named only past
// one interval of the rate. work is the publish's moment the line's laterThanDue fixes, zero for a
// catch-up that waited nothing: that line's turnLate, where named, is the one reading of the
// moment, and where unnamed says the publish started within an interval of the let-out.
func (r *pacingLive) catchUpLate(where string, turn *pacingTurn, line map[string]any, work time.Time) {
	t := r.t
	t.Helper()
	got, named := line["turnLate"]
	if work.IsZero() {
		if !named {
			if turn.released.Sub(turn.at) > testWakeInterval {
				t.Fatalf("%s names no turnLate, though its publish started no earlier than %s, more than %s after its let-out at %s: %v",
					where, turn.released.Format(time.RFC3339Nano), testWakeInterval, turn.at.Format(time.RFC3339Nano), line)
			}
			return
		}
		late, ok := got.(float64)
		if !ok || late != float64(int64(late)) {
			t.Fatalf("%s names no turnLate duration: %v", where, line)
		}
		work = turn.at.Add(time.Duration(late))
		r.publishedWithin(where, turn, line, work, "letOutAt plus turnLate")
	}
	want := max(work.Sub(turn.at), 0)
	if want <= testWakeInterval {
		if named {
			t.Fatalf("%s names turnLate %v, though its publish at %s started within %s of its let-out at %s: %v",
				where, got, work.Format(time.RFC3339Nano), testWakeInterval, turn.at.Format(time.RFC3339Nano), line)
		}
		return
	}
	if got != float64(want) {
		t.Fatalf("%s names turnLate %v, want %v, from its let-out at %s to its publish at %s: %v",
			where, got, want, turn.at.Format(time.RFC3339Nano), work.Format(time.RFC3339Nano), line)
	}
}

// pacingBound checks a First wake from its latest join, mark or kept-place return: it leaves
// within n+k+2+floor(k/3) turns of that entry, where k counts First let-outs since that entry,
// restored places included, and n the let-outs of the queue of first starts, which take every
// turn while they wait.
func (r *pacingLive) pacingBound(w *pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was never let out", w.name)
	}
	if w.out.queue != pacingFirst {
		r.t.Fatalf("%s was let out from %s, want First, which it entered at turn %d", w.name, w.out.queue, w.entry)
	}
	n, k := 0, 0
	for _, turn := range r.turns {
		if turn.index <= w.entry || turn.index >= w.out.index {
			continue
		}
		switch turn.queue {
		case pacingNew:
			n++
		case pacingFirst:
			k++
		}
	}
	bound := n + k + 2 + k/3
	waited := w.out.index - w.entry
	if waited > bound {
		r.t.Fatalf("%s entered First at turn %d and left at turn %d, %d turns later; with %d first-start and %d First let-outs between, the bound is %d",
			w.name, w.entry, w.out.index, waited, n, k, bound)
	}
	r.note("%s entered First at turn %d and left at turn %d: %d turns, within n+k+2+floor(k/3) = %d for n = %d, k = %d",
		w.name, w.entry, w.out.index, waited, bound, n, k)
}

// before says whether w was let out before every one of later, each let out or still waiting.
func (r *pacingLive) before(w *pacingWake, later ...*pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was not let out", w.name)
	}
	for _, other := range later {
		if other.out != nil && other.out.index < w.out.index {
			r.t.Fatalf("%s, which joined its queue after %s's place, was let out at turn %d, before %s at turn %d",
				other.name, w.name, other.out.index, w.name, w.out.index)
		}
	}
}

// deathWake uses the real fake-runtime observation stream. Waiting for the new wake after every
// Emit preserves join order without reaching into a machine or a production pacer.
func (r *pacingLive) deathWake(name string, c supervise.Claim, displaced bool) *pacingWake {
	r.t.Helper()
	r.rt.fake().Emit(runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(),
		Displaced: displaced, OutOfMemory: !displaced})
	key := pacingKey{claim: c.Token, kind: supervise.WakeLaunch}
	testwait.Eventually(r.t, "the runtime end to raise "+name+" in the booted daemon's state", func() bool {
		_, waiting := r.waitingNow()[key]
		return waiting
	})
	queue := pacingFirst
	if displaced {
		queue = pacingSecond
	}
	return r.expect(name, key, c.Issue, queue, 0)
}

// message applies the listener-report fact the daemon's consumer decodes for a waiting wake w
// (report). A mark moves a wake waiting in Second to the back of First, and leaves one waiting in
// the queue of first starts at its place there, which goes before every place of First.
func (r *pacingLive) message(w *pacingWake) {
	r.t.Helper()
	r.report(w.key.claim, w.name)
	if w.queue != pacingNew {
		w.queue, w.entry = pacingFirst, r.turn
	}
	r.checkpoint("after the committed listener mark of " + w.name)
}

// report applies the Envoy listener's report of a message for token's role, the fact the daemon's
// consumer decodes, as its event paced-message-<token>. Its commit posts MessageMarked; the
// inbox fence waits for that notification even if the mark is ignored.
func (r *pacingLive) report(token claim.Token, name string) {
	r.t.Helper()
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	_, err := apply(context.Background(), "listener", "paced-message-"+string(token), intake.ListenerWake{
		Kind: intake.ListenerWakeRole, Role: string(token), At: r.clock.Now(), Report: "paced-message-" + string(token),
	})
	if err != nil {
		r.t.Fatalf("apply the listener's message report for %s: %v", name, err)
	}
	fence := make(chan struct{})
	r.supervisor().drained(token, fence)
	testwait.Receive(r.t, "the message mark's machine inbox fence", fence)
}

// catchUpFamily seeds a live tree with a running child's architect and planner.
// Re-entering that child can run both start rows without launching another process.
func (r *pacingLive) catchUpFamily(parentN, childN int, priority liveDispatchPriority) string {
	r.t.Helper()
	parent, child := r.key(parentN), r.key(childN)
	r.root(parentN, priority, r.idleRole(parentN, parent, parent, claim.RoleArchitect, api.DaemonAPIVersion()),
		r.idleRole(parentN+2, parent, parent, claim.RoleImplementer, api.DaemonAPIVersion()))
	approved := 1
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: parent, ArtifactID: "spec-" + parent,
			LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		r.t.Fatalf("approve the live parent's design gate: %v", err)
	}
	level, _ := record.DispatchPriority(priority.own)
	putOutboxIssue(r.t, r.st.Pool(), r.records, record.Issue{Key: child, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: r.cfg.Project, Tree: parent, Parent: &parent, Title: child, Phase: phase.Planning, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1,
		Priority: level, Resolved: record.Resolved{Known: true, Priority: level}})
	holdSlot(r.t, r.st.Pool(), child)
	r.board.place(child, "in_progress", parent, false)
	r.board.prioritize(child, priority)
	for i, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		c := r.idleRole(childN+2*i, child, parent, role, api.DaemonAPIVersion())
		if _, err := r.st.AdmitClaim(context.Background(), c); err != nil {
			r.t.Fatalf("seed the running child's %s: %v", role, err)
		}
		writePrompt(r.t, r.cfg, c.Token)
	}
	return child
}

// laterCatchUp drives a person's todo through the booted daemon's intake handlers.
// Admission starts the child's next run; its architect is already running, so the
// outbox start applies the paced ready that writes and joins a held catch-up.
func (r *pacingLive) laterCatchUp(issue, parent string) *pacingWake {
	r.t.Helper()
	r.board.place(issue, "todo", parent, false)
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	_, err := apply(context.Background(), "dispatch", "paced-child-todo-"+issue, intake.DispatchIssue{
		Key: issue, ResolvedRepo: liveRepo, Seq: 2, Type: "issue.updated", Status: "todo",
		Title: issue, Parent: parent, Rank: "V",
	})
	if err != nil {
		r.t.Fatalf("apply the person's todo of the running child: %v", err)
	}
	key := r.architectKey(issue)
	testwait.Eventually(r.t, "the running architect's new catch-up to join after the boot", func() bool {
		_, waits := r.waitingNow()[key]
		return waits
	})
	// Only the row id is read: makeDue needs it to bridge the outbox's wall clock.
	// Join order, release order and every diagnostic are judged from the API and log.
	var row int64
	if err := r.st.Pool().QueryRow(context.Background(), `select id from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'catch-up'`, issue).Scan(&row); err != nil {
		r.t.Fatalf("locate the new catch-up for its wall-clock publication: %v", err)
	}
	w := r.expect("catch-up raised by the running child's next start", key, issue, pacingSecond, row)
	r.checkpoint("the child's new catch-up joined behind the old launch places")
	return w
}

// laterPluginRefresh ends a connected stale claim's held turn after the boot.
// Its refresh must join before any old launch place is replaced.
func (r *pacingLive) laterPluginRefresh(c supervise.Claim, turn *waveTurn) *pacingWake {
	r.t.Helper()
	turn.endTurn()
	key := pacingKey{claim: c.Token, kind: supervise.WakePluginRefresh}
	testwait.Eventually(r.t, "the held turn's plugin refresh to join after the boot", func() bool {
		_, waits := r.waitingNow()[key]
		return waits
	})
	w := r.expect("plugin refresh raised by the held turn's end", key, c.Issue, pacingSecond, 0)
	r.checkpoint("the held turn's refresh joined behind the old launch places")
	return w
}
