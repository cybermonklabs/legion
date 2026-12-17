package daemon

// Harness for the booted kept-place proof, using newLiveProofOn, startDaemonLogging,
// the private PostgreSQL/JetStream services and waveRuntime. The independent ledger
// checks GET /legion/v1/state and the daemon's JSON log, never a production pacer.
// With noWakeJitter set, every estimate identifies the exact release turn until a
// join, leave or message mark moves the line. A machine's wake runs on the proof's
// clock, but a catch-up's work is its row's publish, which reads the outbox's wall
// clock, so the ledger holds that moment to wall-clock readings around its release.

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

// The queues as a `supervise: wake ran` line names them: `message` for the first queue,
// and `other` for the second.
const (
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
// restored position, catch-up row, the rank of its issue and eventual let-out.
type pacingWake struct {
	key      pacingKey
	name     string
	issue    string
	rank     pacingRank
	queue    string
	waiting  bool
	joinedAt time.Time
	joinTurn int
	kept     bool
	entry    int
	row      int64
	out      *pacingTurn
}

// pacingRank is the rank admission reads of a wake's issue, which orders the wake's place in its
// queue (wakepace.Rank, the workflow's issueRank): the band of the priority Dispatch resolves for
// the issue, the lower first and an issue of none after P3, then the issue's board rank. The rig
// keeps its own account of it from what it seeded, as it does of every other part of the line.
type pacingRank struct {
	band  int
	board string
}

// pacingRankOf is the rank of an issue the rig seeded at priority with board rank board.
func pacingRankOf(priority liveDispatchPriority, board string) pacingRank {
	band := 4
	if priority.resolved != nil {
		band = *priority.resolved
	}
	return pacingRank{band: band, board: board}
}

// above says whether a place of rank r goes before one of rank o in a queue, whatever their joins.
func (r pacingRank) above(o pacingRank) bool {
	return r.band < o.band || r.band == o.band && r.board < o.board
}

// pacingTurn records the observed let-out and the independent queue-share decision. released and
// seen bound, on the wall clock, the moment the let-out's work started (publishedWithin): released
// is read before the let-out could come (before the clock moves to the turn, or before the boot for
// the burst's), and seen once the work's line was first found. The daemon's own clock (clockNow,
// which the outbox reads as a catch-up publishes) is the proof's waveClock, held at the turn's at
// until the next move, so released is no reading of the lag turnLate measures.
type pacingTurn struct {
	index            int
	at               time.Time
	wake             *pacingWake
	queue, wantQueue string
	first, second    int
	run              int
	nth              int
	line             map[string]any
	released, seen   time.Time
}

// pacingLive is one booted daemon of a proof and the rig's account of its pacing.
type pacingLive struct {
	liveProof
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
	// ranks is the rank of each issue the rig seeded (pacingRank), by key.
	ranks map[string]pacingRank

	// lines is every `supervise: wake ran` line read so far, and parsed how many bytes of logs
	// they were read from.
	lines  []map[string]any
	parsed int

	mu    sync.Mutex
	sup   *supervisor
	apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
}

// newPacingLive readies a daemon over the package's broker whose clock starts at start and stands
// still, at the pace these tests chose with no jitter, whose Dispatch board lists every issue it
// holds — the boot lingers closed a recorded issue the listing does not name — and whose outbox
// sweeps its lanes every second, so a catch-up row the proof makes due runs within a second
// (makeDue). Nothing is seeded and nothing booted yet.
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
		wakes: map[pacingKey]*pacingWake{}, ranks: map[string]pacingRank{}}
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

// pacingRootRank is the board rank of every root the rig seeds, so a root's rank is its band alone.
const pacingRootRank = "U"

// root seeds issue n as a root of its own tree in implementing, admitted with its lifecycle open
// and its claims bound to it (seedWorkflowTreeIn), handed to Legion on Dispatch's board under the
// issue it inherits its priority from (priority.from, "" for none) at priority, as Dispatch serves
// it at its first sequence: the record keeps the same own and resolved priority, so the boot's
// listing changes nothing of it. It answers the issue's key, and keeps the issue's rank.
func (r *pacingLive) root(n int, priority liveDispatchPriority, claims ...supervise.Claim) string {
	r.t.Helper()
	key := r.key(n)
	own, _ := record.DispatchPriority(priority.own)
	resolved, _ := record.DispatchPriority(priority.resolved)
	seedWorkflowTreeIn(r.t, r.st, r.project, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: r.cfg.Project, Tree: key, Title: key, Parent: record.ParentOf(priority.from), Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: pacingRootRank, LastDispatchSeq: 1,
		Priority: own, Resolved: record.Resolved{Known: true, Priority: resolved, From: priority.from}}, claims...)
	r.ranks[key] = pacingRankOf(priority, pacingRootRank)
	r.board.place(key, "in_progress", priority.from, true)
	r.board.prioritize(key, priority)
	for _, c := range claims {
		writePrompt(r.t, r.cfg, c.Token)
	}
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

// idle is the implementer of issue idle on a tmux pane of its own (idleRole), on contract: the
// daemon's own, or an older one.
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

// stale is the implementer of issue idle on a plugin contract older than the daemon's, which the
// boot's stale-plugin pass posts nothing for while it is idle (staleInATurn seeds one in a turn).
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

// expect adds a wake at the current clock moment and turn, at the rank of its issue, which the
// rig seeded.
func (r *pacingLive) expect(name string, key pacingKey, issue, queue string, row int64) *pacingWake {
	r.t.Helper()
	if _, twice := r.wakes[key]; twice {
		r.t.Fatalf("the fixture raises %s twice", key)
	}
	rank, seeded := r.ranks[issue]
	if !seeded {
		r.t.Fatalf("the fixture raises %s for %s, an issue it seeded no rank of", key, issue)
	}
	w := &pacingWake{key: key, name: name, issue: issue, rank: rank, queue: queue, waiting: true,
		joinedAt: r.clock.Now(), joinTurn: r.turn, entry: r.turn, row: row}
	r.wakes[key] = w
	return w
}

// pacedWake seeds issue n as a root at priority (root) whose implementer claimOf builds, marked
// for a waiting message where first, and adds the boot's wake in First where marked
// and Second otherwise. Priority orders the wake's place in its queue through its issue's rank
// (pacingRank); the share between the queues reads no rank.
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
// is read right before the start.
func (r *pacingLive) boot() {
	r.t.Helper()
	log := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.booted = time.Now()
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
func (r *pacingLive) queued() (first, second int) {
	for _, w := range r.wakes {
		if !w.waiting {
			continue
		}
		if w.queue == pacingFirst {
			first++
		} else {
			second++
		}
	}
	return first, second
}

// pacingShare gives First three turns in a row and Second the fourth while both wait.
func pacingShare(first, second, run int) string {
	if first > 0 && (second == 0 || run < pacingRunRule) {
		return pacingFirst
	}
	return pacingSecond
}

// burstOut records turn 0: the boot's first join, w, which the fresh bucket's burst let out at the
// clock's moment of the boot, when it alone waited. Its work started after the boot began.
func (r *pacingLive) burstOut(w *pacingWake) *pacingTurn {
	r.t.Helper()
	turn := &pacingTurn{index: 0, at: r.origin, wake: w, queue: w.queue, released: r.booted}
	if w.queue == pacingFirst {
		turn.first = 1
	} else {
		turn.second = 1
	}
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
	queue := pacingShare(first, second, r.run)
	r.turn++
	at := r.origin.Add(time.Duration(r.turn) * testWakeInterval)
	released := time.Now()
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
	turn := &pacingTurn{index: r.turn, at: at, wake: w, queue: w.queue, wantQueue: queue,
		first: first, second: second, run: r.run, released: released}
	r.letOut(turn)
	// Wait for the work's line before another clock move, without judging its fields yet. This
	// keeps ordering checks ahead of the log contract, fixes a machine's work at the turn's moment
	// on the proof's clock, and bounds a catch-up's publish on the wall clock (lineOf's seen).
	r.lineOf(turn)
	return turn
}

// letOut removes the wake, checks its last unchanged estimate, counts the queue run,
// and makes a released catch-up row due for the outbox's wall clock.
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
	if turn.queue == pacingFirst {
		r.run++
	} else {
		r.run = 0
	}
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
// work runs at its turn on the proof's clock, and so does a catch-up's publish (the outbox reads
// the daemon's clockNow); its line's moment is also held to the turn's wall-clock bounds.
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
		t.Fatalf("turn %d let out %s from %s; with %d First and %d Second waiting and %d First let-outs in a row, the share gives the turn to %s",
			turn.index, w.name, turn.queue, turn.first, turn.second, turn.run, turn.wantQueue)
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
// reserves none — plus how long after the let-out at turn.at the publish started on the daemon's
// clock, named only past one interval of the rate. That clock is the proof's waveClock, held at
// turn.at until the next move, so a catch-up that waited nothing (work zero) published at its
// let-out on it and names no turnLate; where it names one, that is the one reading of the moment.
// work is the publish's moment the line's laterThanDue fixes, zero for a catch-up that waited
// nothing.
func (r *pacingLive) catchUpLate(where string, turn *pacingTurn, line map[string]any, work time.Time) {
	t := r.t
	t.Helper()
	got, named := line["turnLate"]
	if work.IsZero() {
		if !named {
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

// pacingBound checks a First wake from its latest join, mark or kept-place return.
// k counts First let-outs since that entry, restored places included.
func (r *pacingLive) pacingBound(w *pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was never let out", w.name)
	}
	if w.out.queue != pacingFirst {
		r.t.Fatalf("%s was let out from %s, want First, which it entered at turn %d", w.name, w.out.queue, w.entry)
	}
	k := 0
	for _, turn := range r.turns {
		if turn.index > w.entry && turn.index < w.out.index && turn.queue == pacingFirst {
			k++
		}
	}
	bound := k + 2 + k/3
	waited := w.out.index - w.entry
	if waited > bound {
		r.t.Fatalf("%s entered First at turn %d and left at turn %d, %d turns later; with %d First let-outs between, the bound is %d",
			w.name, w.entry, w.out.index, waited, k, bound)
	}
	r.note("%s entered First at turn %d and left at turn %d: %d turns, within k+2+floor(k/3) = %d for k = %d",
		w.name, w.entry, w.out.index, waited, bound, k)
}

// before says whether w was let out before every one of later, each let out or still waiting. Each
// of later stands behind w's place in its queue: its issue ranks below w's, or with w's and it
// joined after w's place, a returned kept place standing at its original join's. A wake whose issue
// ranks above w's goes ahead of w whatever their joins (wakepace.Pacer), so before refuses one, and
// ahead holds it.
func (r *pacingLive) before(w *pacingWake, later ...*pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was not let out", w.name)
	}
	for _, other := range later {
		if other.rank.above(w.rank) {
			r.t.Fatalf("the proof names %s as behind %s, but its issue ranks %+v, above %s's %+v", other.name, w.name, other.rank, w.name, w.rank)
		}
		if other.out != nil && other.out.index < w.out.index {
			r.t.Fatalf("%s, which stands behind %s's place in its queue, was let out at turn %d, before %s at turn %d",
				other.name, w.name, other.out.index, w.name, w.out.index)
		}
	}
}

// ahead says whether every one of higher, each of a rank above w's that waited in w's queue while w
// waited, was let out before w: a place goes ahead of every place of a lower rank in its queue,
// whatever their joins (wakepace.Pacer).
func (r *pacingLive) ahead(w *pacingWake, higher ...*pacingWake) {
	r.t.Helper()
	if w.out == nil {
		r.t.Fatalf("%s was not let out", w.name)
	}
	for _, other := range higher {
		if !other.rank.above(w.rank) {
			r.t.Fatalf("the proof names %s as ahead of %s by rank, but its issue ranks %+v, not above %s's %+v", other.name, w.name, other.rank, w.name, w.rank)
		}
		if other.out == nil || other.out.index > w.out.index {
			r.t.Fatalf("%s, whose issue ranks above %s's and which waited in its queue with it, was let out after %s at turn %d (%+v)",
				other.name, w.name, w.name, w.out.index, other.out)
		}
	}
}

// byRank splits wakes, in their order, into those whose issue ranks above w's and the rest.
func byRank(w *pacingWake, wakes []*pacingWake) (higher, rest []*pacingWake) {
	for _, other := range wakes {
		if other.rank.above(w.rank) {
			higher = append(higher, other)
		} else {
			rest = append(rest, other)
		}
	}
	return higher, rest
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

// message applies the listener-report fact the daemon's consumer decodes. Its commit posts
// MessageMarked; the inbox fence waits for that notification even if the mark is ignored.
func (r *pacingLive) message(w *pacingWake) {
	r.t.Helper()
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	_, err := apply(context.Background(), "listener", "paced-message-"+string(w.key.claim), intake.ListenerWake{
		Kind: intake.ListenerWakeRole, Role: string(w.key.claim), At: r.clock.Now(), Report: "paced-message-" + string(w.key.claim),
	})
	if err != nil {
		r.t.Fatalf("apply the listener's message report for %s: %v", w.name, err)
	}
	fence := make(chan struct{})
	r.supervisor().drained(w.key.claim, fence)
	testwait.Receive(r.t, "the message mark's machine inbox fence", fence)
	w.queue, w.entry = pacingFirst, r.turn
	r.checkpoint("after the committed listener mark of " + w.name)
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
	const childRank = "V"
	putOutboxIssue(r.t, r.st.Pool(), r.records, record.Issue{Key: child, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: r.cfg.Project, Tree: parent, Parent: &parent, Title: child, Phase: phase.Planning, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: childRank, LastDispatchSeq: 1,
		Priority: level, Resolved: record.Resolved{Known: true, Priority: level}})
	r.ranks[child] = pacingRankOf(liveDispatchPriority{resolved: priority.own}, childRank)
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

// staleTurn is a stale claim in a turn that began before the boot, so the boot's pass holds its
// relaunch for that turn's end (supervise's holdStaleRelaunch), and the agent that runs the turn
// once dial connects it (waveTurn). name is the name of the refresh the turn's end raises.
type staleTurn struct {
	name      string
	claim     supervise.Claim
	bootToken string
	turn      *waveTurn
}

// staleInATurn seeds n's implementer as a root of its own at priority, on a plugin contract older
// than the daemon's (stale), working in a turn that began a minute before the boot.
func (r *pacingLive) staleInATurn(n int, priority liveDispatchPriority, name string) *staleTurn {
	r.t.Helper()
	c := r.stale(n, r.key(n))
	c.State, c.LastTurnStart = supervise.StateWorking, r.origin.Add(-time.Minute)
	held := &staleTurn{name: name, claim: c, bootToken: "the-turn-of-" + string(c.Token)}
	held.claim.BootTokenHash = supervise.HashBootToken(held.bootToken)
	r.root(n, priority, held.claim)
	return held
}

// dial connects the turn's agent to the booted daemon at address, and waits for the claim to stay
// working on the agent's answer that the turn still runs.
func (h *staleTurn) dial(t *testing.T, r *pacingLive, address string) {
	t.Helper()
	h.turn = dialWaveTurn(t, address, h.bootToken, h.claim.Token)
	r.awaitClaimState(h.claim.Token, supervise.StateWorking)
}

// laterPluginRefresh ends a connected stale claim's held turn after the boot.
// Its refresh must join before any old launch place is replaced.
func (r *pacingLive) laterPluginRefresh(held *staleTurn) *pacingWake {
	r.t.Helper()
	held.turn.endTurn()
	key := pacingKey{claim: held.claim.Token, kind: supervise.WakePluginRefresh}
	testwait.Eventually(r.t, "the turn's end to raise "+held.name, func() bool {
		_, waits := r.waitingNow()[key]
		return waits
	})
	w := r.expect(held.name, key, held.claim.Issue, pacingSecond, 0)
	r.checkpoint(held.name + " joined behind the old launch places")
	return w
}
