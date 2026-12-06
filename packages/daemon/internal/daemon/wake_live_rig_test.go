package daemon

// Shared harness for the booted class and kept-place proofs. Both use newLiveProofOn,
// startDaemonLogging, the real private PostgreSQL/JetStream services, and waveRuntime.
// The independent ledger below checks GET /legion/v1/state and the daemon's JSON log;
// it never calls a production pacer directly. With wakeJitter disabled, every estimate
// must identify the exact release turn until a join, leave, mark or priority move.
//
// Read new metadata only through JSON maps. These files must also compile on frozen
// main with the private jitter override and no class or kept-place implementation.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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

// The two classes and the two queues as a `supervise: wake ran` line names them: `class` is `p0`
// or `below`, and `queue` is `message` for the first queue and `other` for the second
// (wakepace.Queue's String).
const (
	pacingP0     = "p0"
	pacingBelow  = "below"
	pacingFirst  = "message"
	pacingSecond = "other"
)

// pacingRunRule is how many let-outs in a row both share rules give the class or the queue that
// goes first while the other holds a place: three P0 let-outs before one below P0, and three
// first-queue let-outs of a class before one of its second queue.
const pacingRunRule = 3

// pacingTurnFields is every field a paced let-out of this release names on its line, the counts
// of its turn and the moment of its place's first join among them.
var pacingTurnFields = []string{"queue", "turnsWaited", "class", "p0Waiting", "belowWaiting", "p0Run",
	"letOutAt", "resolvedPriority", "prioritySeq", "joinedAt"}

// pacingKey is one paced wake as GET /legion/v1/state names it in wakesWaiting: the claim it wakes
// and its kind. A catch-up names its issue's architect.
type pacingKey struct {
	claim claim.Token
	kind  supervise.WakeKind
}

func (k pacingKey) String() string { return string(k.claim) + " " + string(k.kind) }

// pacingObservation is an issue's resolved priority as the daemon last applied it, as a line names
// it: `resolvedPriority` and `prioritySeq`.
type pacingObservation struct {
	resolved string
	seq      int64
}

// pacingWake is the rig's account of one paced wake: the fixture's name for it, its issue, its
// class and queue now, whether it waits, when and at which turn its place first joined, whether it
// took a kept place, the turn its entry into the first queue below P0 came at (for the bound below
// P0), its catch-up row, and the turn that let it out.
type pacingWake struct {
	key       pacingKey
	name      string
	issue     string
	inherited bool
	class     string
	queue     string
	waiting   bool
	joinedAt  time.Time
	joinTurn  int
	kept      bool
	entry     int
	row       int64
	out       *pacingTurn
}

// pacingTurn is one turn of the pacing as the rig read it: its index and moment, the wake it let
// out with that wake's class and queue then, what the share rules give the turn, the counts and the
// P0 run before it, the observation of the wake's issue the daemon had applied, which paced
// let-out of the wake's key it is, and the line it wrote.
type pacingTurn struct {
	index                          int
	at                             time.Time
	wake                           *pacingWake
	class, queue                   string
	wantClass, wantQueue           string
	first, second                  int
	p0Waiting, belowWaiting, p0Run int
	run                            int
	observation                    pacingObservation
	nth                            int
	line                           map[string]any
}

// pacingLive is one booted daemon of a proof and the rig's account of its pacing.
type pacingLive struct {
	liveProof
	logs   *syncBuffer
	clock  *waveClock
	rt     *waveRuntime
	o      overrides
	origin time.Time

	turn      int
	wakes     map[pacingKey]*pacingWake
	issues    map[string]pacingObservation
	turns     []*pacingTurn
	p0Run     int
	runs      map[string]int
	estimates map[pacingKey]time.Time

	// lines is every `supervise: wake ran` line read so far, and parsed how many bytes of logs
	// they were read from.
	lines  []map[string]any
	parsed int

	mu       sync.Mutex
	sup      *supervisor
	apply    func(context.Context, string, string, intake.Fact) (intake.Result, error)
	heldRows map[int64]bool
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
	r := &pacingLive{liveProof: proof, logs: &syncBuffer{}, clock: clock, rt: newWaveRuntime(clock), origin: clock.Now(),
		wakes: map[pacingKey]*pacingWake{}, issues: map[string]pacingObservation{}, runs: map[string]int{},
		heldRows: map[int64]bool{}}
	// The runtime provisions each claim's workspace itself, so a launch reaches the fake without
	// the daemon cloning acme/widgets (fake.Runtime's InPod).
	r.rt.fake().InPod = true
	r.o = fakeRuntime(r.rt, &built{})
	r.o.clock = clock
	r.o.orphanSweep = time.Hour
	r.o.outboxSweep = time.Second
	r.o.wakeJitter = func(time.Duration) time.Duration { return 0 }
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.holdOutbox = r.holdsRow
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
	key := r.key(n)
	own, _ := record.DispatchPriority(priority.own)
	resolved, _ := record.DispatchPriority(priority.resolved)
	seedWorkflowTreeIn(r.t, r.st, r.project, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: r.cfg.Project, Tree: key, Title: key, Parent: record.ParentOf(priority.from), Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U", LastDispatchSeq: 1,
		Priority: own, Resolved: record.Resolved{Known: true, Priority: resolved, From: priority.from}}, claims...)
	r.board.place(key, "in_progress", priority.from, true)
	r.board.prioritize(key, priority)
	for _, c := range claims {
		writePrompt(r.t, r.cfg, c.Token)
	}
	r.issues[key] = pacingObservation{resolved: resolved.String(), seq: 1}
	return key
}

// unfinished is the implementer of issue as a daemon stopped mid-launch left it (unfinishedLaunch):
// launching with no process, which the boot relaunches through the pacing, here with the session a
// resume reads and this daemon's plugin contract.
func (r *pacingLive) unfinished(n int, issue string) supervise.Claim {
	r.t.Helper()
	c := unfinishedLaunch(r.t, n)
	token := r.token(issue, claim.RoleImplementer)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, r.project, issue, issue, claim.RoleImplementer
	c.ServingGeneration, c.PluginContract = 1, api.DaemonAPIVersion()
	c.Session, c.SessionFile = "ses_"+string(token), "/sessions/"+string(token)+".jsonl"
	return c
}

// idle is the implementer of issue idle on a tmux pane of its own (liveClaim), on contract: the
// daemon's own, or an older one, which the boot's stale-plugin pass refreshes through the pacing.
func (r *pacingLive) idle(n int, issue string, contract int) supervise.Claim {
	r.t.Helper()
	c := liveClaim(n, r.token(issue, claim.RoleImplementer), contract)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = r.token(issue, claim.RoleImplementer), r.project, issue, issue, claim.RoleImplementer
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
// queue.
func (r *pacingLive) marked(token claim.Token) {
	r.t.Helper()
	if _, err := store.MarkClaimMessage(context.Background(), r.st.Pool(), token, r.origin.Add(-time.Minute)); err != nil {
		r.t.Fatalf("mark %s for a waiting message: %v", token, err)
	}
}

// catchUp writes issue's catch-up as a start's ready writes it while the pacing holds it
// (pacedCatchUp at record.CatchUpHeldAt), held since a minute before the boot, and answers its row.
// The boot restores every held row into the pacing in the order of their ids, before any relaunch.
func (r *pacingLive) catchUp(issue string) int64 {
	r.t.Helper()
	return pacedCatchUp(r.t, r.st.Pool(), r.records, issue, 1, r.origin.Add(-time.Minute), record.CatchUpHeldAt)
}

// expect adds a wake the boot raises to the rig's account: it joins at the boot, at turn 0.
func (r *pacingLive) expect(name string, key pacingKey, issue, class, queue string, inherited bool, row int64) *pacingWake {
	r.t.Helper()
	if _, twice := r.wakes[key]; twice {
		r.t.Fatalf("the fixture raises %s twice", key)
	}
	w := &pacingWake{key: key, name: name, issue: issue, inherited: inherited, class: class, queue: queue, waiting: true,
		joinedAt: r.origin, row: row}
	r.wakes[key] = w
	return w
}

// pacedWake seeds issue n as a root at priority (root) whose implementer claimOf builds, marked
// for a waiting message where first, and adds to the rig's account the paced wake of kind the boot
// raises for that claim: in the class priority resolves to, in the first queue where marked and
// the second otherwise, inherited where priority comes from another issue.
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
	return r.expect(name, pacingKey{claim: c.Token, kind: kind}, issue, pacingClassOf(priority), queue, priority.from != "", 0)
}

// boot starts the daemon, its log written as JSON to logs beside the run's evidence file, and
// returns once it serves and has handed the proof its supervisor (overrides.supervising).
func (r *pacingLive) boot() {
	r.t.Helper()
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, r.o, log)
	testwait.Eventually(r.t, "run to hand the proof its supervisor", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.sup != nil
	})
}

// supervisor is the booted daemon's supervisor.
func (r *pacingLive) supervisor() *supervisor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sup
}

// holdRow holds row's publication (overrides.holdOutbox) until releaseRow: the outbox puts the row
// back each time it comes to run it.
func (r *pacingLive) holdRow(row int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heldRows[row] = true
}

func (r *pacingLive) releaseRow(row int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.heldRows, row)
}

func (r *pacingLive) holdsRow(row record.OutboxRow) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.heldRows[row.ID]
}

// makeDue brings a released catch-up's row due by the outbox's own clock and nothing else of it:
// the pacing let it out on the proof's clock, which runs ahead of the wall clock the outbox reads,
// and its payload's record of the turn (paced_at, paced_from, paced_turns and the turn itself)
// stays as the release wrote it. A held row, and one already due, is left as it is.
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

// checkpoint waits until the state names exactly the wakes the rig's account holds waiting, each
// with its estimate, alike in two readings in a row, and keeps those estimates: each let-out until
// the next join, leave, mark or change of class must come at the moment its estimate named
// (letOut). Every step of a proof that moves a place calls it before the next turn.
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

// queued is how many places of each class wait in each queue, by the rig's account.
func (r *pacingLive) queued() (first, second map[string]int) {
	first, second = map[string]int{}, map[string]int{}
	for _, w := range r.wakes {
		if !w.waiting {
			continue
		}
		if w.queue == pacingFirst {
			first[w.class]++
		} else {
			second[w.class]++
		}
	}
	return first, second
}

// pacingClassOf is the class of a wake whose issue Dispatch resolves at priority: P0 where the
// resolved priority is P0, whether the issue's own or inherited, and below P0 otherwise.
func pacingClassOf(priority liveDispatchPriority) string {
	if priority.resolved != nil && *priority.resolved == 0 {
		return pacingP0
	}
	return pacingBelow
}

// pacingClassShare is the class share rule: while both classes hold a place, P0 takes the turn
// until three P0 let-outs ran in a row, and the turn after them is below P0's; a class that holds
// no place gives its turn to the other.
func pacingClassShare(p0, below, run int) string {
	if p0 > 0 && (below == 0 || run < pacingRunRule) {
		return pacingP0
	}
	return pacingBelow
}

// pacingShare is the queue share rule inside the class that takes the turn, with that class's own
// run: the first queue takes the turn until three of its let-outs ran in a row while the second
// holds a place, and the turn after them is the second's.
func pacingShare(first, second, run int) string {
	if first > 0 && (second == 0 || run < pacingRunRule) {
		return pacingFirst
	}
	return pacingSecond
}

// burstOut records turn 0: the boot's first join, w, which the fresh bucket's burst let out at the
// clock's moment of the boot, when it alone waited.
func (r *pacingLive) burstOut(w *pacingWake) *pacingTurn {
	r.t.Helper()
	turn := &pacingTurn{index: 0, at: r.origin, wake: w, class: w.class, queue: w.queue, observation: r.issues[w.issue]}
	if w.queue == pacingFirst {
		turn.first = 1
	} else {
		turn.second = 1
	}
	if w.class == pacingP0 {
		turn.p0Waiting = 1
	} else {
		turn.belowWaiting = 1
	}
	turn.wantClass = pacingClassShare(turn.p0Waiting, turn.belowWaiting, 0)
	turn.wantQueue = pacingShare(turn.first, turn.second, 0)
	r.letOut(turn)
	return turn
}

// turnOut moves the clock to the pacing's next turn and answers the one wake that turn let out, as
// the state shows it: the one waiting wake that no longer waits. The rig's account of the waiting
// wakes is held to the state's before the turn, and what the share rules give the turn is computed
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
	first, second := r.queued()
	p0, below := first[pacingP0]+second[pacingP0], first[pacingBelow]+second[pacingBelow]
	class := pacingClassShare(p0, below, r.p0Run)
	queue := pacingShare(first[class], second[class], r.runs[class])
	r.turn++
	at := r.origin.Add(time.Duration(r.turn) * testWakeInterval)
	r.clock.advanceTo(at)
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
	turn := &pacingTurn{index: r.turn, at: at, wake: w, class: w.class, queue: w.queue, wantClass: class, wantQueue: queue,
		first: first[class], second: second[class], p0Waiting: p0, belowWaiting: below, p0Run: r.p0Run, run: r.runs[class],
		observation: r.issues[w.issue]}
	r.letOut(turn)
	return turn
}

// letOut takes turn's wake off the rig's account of the waiting wakes, holds the turn's moment to
// the estimate the state named for it at the last checkpoint, counts the turn in the runs, and
// brings a catch-up's row due unless the proof holds its publication.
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
	if turn.class == pacingP0 {
		r.p0Run++
	} else {
		r.p0Run = 0
	}
	if turn.queue == pacingFirst {
		r.runs[turn.class]++
	} else {
		r.runs[turn.class] = 0
	}
	r.turns = append(r.turns, turn)
	r.mu.Lock()
	held := r.heldRows[w.row]
	r.mu.Unlock()
	if w.row != 0 && !held {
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
// A catch-up writes it where its row publishes.
func (r *pacingLive) lineOf(turn *pacingTurn) map[string]any {
	r.t.Helper()
	w := turn.wake
	return testwait.Until(r.t, fmt.Sprintf("the wake line of turn %d, %s (%s)", turn.index, w.name, w.key), func() (map[string]any, bool) {
		lines := r.linesOf(w.key, true)
		if len(lines) < turn.nth {
			return nil, false
		}
		return lines[turn.nth-1], true
	})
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

// judge waits for turn's line and holds it to the turn: every field a paced let-out of this release
// names, the class and queue the share rules give the turn, the counts of each class's waiting
// places and the P0 run before it, the turns from the place's first join, the moment of that join,
// the let-out's moment, the observation of the issue the scheduler applied, a kept place where the
// wake took one, and the pace.
func (r *pacingLive) judge(turn *pacingTurn) map[string]any {
	t := r.t
	t.Helper()
	w := turn.wake
	line := r.lineOf(turn)
	turn.line = line
	where := fmt.Sprintf("the line of turn %d, %s (%s)", turn.index, w.name, w.key)
	for _, field := range pacingTurnFields {
		if _, named := line[field]; !named {
			t.Fatalf("%s names no %s, which every paced let-out of this release names: %v", where, field, line)
		}
	}
	if _, legacy := line["legacyPacing"]; legacy {
		t.Fatalf("%s marks legacyPacing, which only a catch-up the previous release let out marks: %v", where, line)
	}
	if turn.class != turn.wantClass || turn.queue != turn.wantQueue {
		t.Fatalf("turn %d let out %s from %s/%s; with %d P0 and %d below P0 waiting, %d P0 let-outs in a row, and %d first-queue let-outs "+
			"in a row of %s with %d in its first queue and %d in its second, the share rules give the turn to %s/%s",
			turn.index, w.name, turn.class, turn.queue, turn.p0Waiting, turn.belowWaiting, turn.p0Run, turn.run, turn.wantClass,
			turn.first, turn.second, turn.wantClass, turn.wantQueue)
	}
	want := map[string]any{
		"class": turn.class, "queue": turn.queue, "p0Waiting": float64(turn.p0Waiting), "belowWaiting": float64(turn.belowWaiting),
		"p0Run": float64(turn.p0Run), "turnsWaited": float64(turn.index - w.joinTurn), "paced": true, "waited": turn.index > w.joinTurn,
		"resolvedPriority": turn.observation.resolved, "prioritySeq": float64(turn.observation.seq),
		"rate": float64(testWakeRate), "burst": float64(testWakeBurst),
	}
	for _, field := range slices.Sorted(maps.Keys(want)) {
		if line[field] != want[field] {
			t.Fatalf("%s names %s %v, want %v: %v", where, field, line[field], want[field], line)
		}
	}
	if at := pacingTime(t, where, line, "letOutAt"); !at.Equal(turn.at) {
		t.Fatalf("%s names letOutAt %s, want the turn's moment %s: %v", where, at.Format(time.RFC3339Nano), turn.at.Format(time.RFC3339Nano), line)
	}
	if joined := pacingTime(t, where, line, "joinedAt"); !joined.Equal(w.joinedAt) {
		t.Fatalf("%s names joinedAt %s, want the moment its place first joined, %s: %v", where, joined.Format(time.RFC3339Nano),
			w.joinedAt.Format(time.RFC3339Nano), line)
	}
	if kept, named := line["keptPlace"]; w.kept != (named && kept == true) {
		t.Fatalf("%s names keptPlace %v, want it named %t: %v", where, kept, w.kept, line)
	}
	return line
}

// pacingBound holds the let-out of w to the bound below P0: within 4(k+2+⌊k/3⌋) turns of the turn
// its place entered the first queue below P0 (w.entry), k the first-queue let-outs below P0
// between that entry and its own.
func (r *pacingLive) pacingBound(w *pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was never let out", w.name)
	}
	if w.out.class != pacingBelow || w.out.queue != pacingFirst {
		r.t.Fatalf("%s was let out from %s/%s, want the first queue below P0, which it entered at turn %d", w.name, w.out.class, w.out.queue, w.entry)
	}
	k := 0
	for _, turn := range r.turns {
		if turn.index > w.entry && turn.index < w.out.index && turn.class == pacingBelow && turn.queue == pacingFirst {
			k++
		}
	}
	bound := 4 * (k + 2 + k/3)
	waited := w.out.index - w.entry
	if waited > bound {
		r.t.Fatalf("%s entered the first queue below P0 at turn %d and was let out at turn %d, %d turns later; with %d first-queue let-outs "+
			"below P0 between, the bound is %d", w.name, w.entry, w.out.index, waited, k, bound)
	}
	r.note("%s entered the first queue below P0 at turn %d and was let out at turn %d: %d turns, within 4(k+2+⌊k/3⌋) = %d for k = %d",
		w.name, w.entry, w.out.index, waited, bound, k)
}

// before says whether w was let out before every one of later, each let out or still waiting.
func (r *pacingLive) before(w *pacingWake, later ...*pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was not let out", w.name)
	}
	for _, other := range later {
		if other.out != nil && other.out.index < w.out.index {
			r.t.Fatalf("%s, which joined its class and queue after %s's place, was let out at turn %d, before %s at turn %d",
				other.name, w.name, other.out.index, w.name, w.out.index)
		}
	}
}

// pacedJSON is row's payload as the outbox holds it, decoded into a map, and its due moment.
func (r *pacingLive) pacedJSON(row int64) (map[string]any, time.Time) {
	r.t.Helper()
	var raw []byte
	var nextAt time.Time
	if err := r.st.Pool().QueryRow(context.Background(), `select payload, next_at from outbox where id = $1`, row).Scan(&raw, &nextAt); err != nil {
		r.t.Fatalf("read catch-up row %d: %v", row, err)
	}
	payload := map[string]any{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		r.t.Fatalf("decode catch-up row %d's payload %s: %v", row, raw, err)
	}
	return payload, nextAt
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
	w := r.expect(name, key, c.Issue, pacingBelow, queue, false, 0)
	w.joinedAt, w.joinTurn = r.clock.Now(), r.turn
	return w
}
