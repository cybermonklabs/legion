package daemon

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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	pacingFirst  = "message"
	pacingSecond = "other"
)

const pacingRunRule = 3

type pacingKey struct {
	claim claim.Token
	kind  supervise.WakeKind
}

func (k pacingKey) String() string { return string(k.claim) + " " + string(k.kind) }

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

type pacingLive struct {
	liveProof
	logs   *syncBuffer
	clock  *waveClock
	rt     *waveRuntime
	o      overrides
	origin time.Time
	booted time.Time

	turn      int
	wakes     map[pacingKey]*pacingWake
	turns     []*pacingTurn
	run       int
	estimates map[pacingKey]time.Time

	lines  []map[string]any
	parsed int

	mu    sync.Mutex
	sup   *supervisor
	apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
}

func newPacingLive(t *testing.T, start time.Time) *pacingLive {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.WorkerWakesPerMinute, proof.cfg.WorkerWakeBurst = testWakeRate, testWakeBurst
	proof.cfg.WorkerBootTimeout, proof.cfg.ProbeInterval = time.Hour, time.Hour
	proof.cfg.AdmissionCap = 200
	proof.board.lists = true
	clock := &waveClock{now: start.UTC().Truncate(time.Millisecond)}
	r := &pacingLive{liveProof: proof, logs: &syncBuffer{}, clock: clock, rt: newWaveRuntime(clock), origin: clock.Now(),
		wakes: map[pacingKey]*pacingWake{}}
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

func (r *pacingLive) key(n int) string { return fmt.Sprintf("%s-%d", r.cfg.Project, n) }

func (r *pacingLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *pacingLive) architectKey(issue string) pacingKey {
	return pacingKey{claim: r.token(issue, claim.RoleArchitect), kind: supervise.WakeCatchUp}
}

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
	return key
}

func (r *pacingLive) unfinished(n int, issue string) supervise.Claim {
	r.t.Helper()
	c := unfinishedLaunch(r.t, n)
	token := r.token(issue, claim.RoleImplementer)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, r.project, issue, issue, claim.RoleImplementer
	c.ServingGeneration, c.PluginContract = 1, api.DaemonAPIVersion()
	c.Session, c.SessionFile = "ses_"+string(token), "/sessions/"+string(token)+".jsonl"
	return c
}

func (r *pacingLive) idle(n int, issue string, contract int) supervise.Claim {
	r.t.Helper()
	return r.idleRole(n, issue, issue, claim.RoleImplementer, contract)
}

func (r *pacingLive) idleRole(n int, issue, tree string, role claim.Role, contract int) supervise.Claim {
	r.t.Helper()
	token := r.token(issue, role)
	c := liveClaim(n, token, contract)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, r.project, tree, issue, role
	c.State, c.ServingGeneration = supervise.StateIdle, 1
	return c
}

// stale is a claim on an older plugin that owes a task its process has not taken: an older plugin
// alone moves no process, so only owed work gives the claim a plugin refresh.
func (r *pacingLive) stale(n int, issue string) supervise.Claim {
	r.t.Helper()
	return r.owing(n, r.idle(n, issue, podUpdateContract-1))
}

func (r *pacingLive) owing(n int, c supervise.Claim) supervise.Claim {
	c.Pending = &supervise.Delivery{ID: "outbox:" + strconv.Itoa(n), Task: "Implement it.", Generation: 1,
		Phase: phase.Implementing, QueuedAt: r.origin.Add(-time.Minute)}
	return c
}

func (r *pacingLive) marked(token claim.Token) {
	r.t.Helper()
	if _, err := store.MarkClaimMessage(context.Background(), r.st.Pool(), token, r.origin.Add(-time.Minute)); err != nil {
		r.t.Fatalf("mark %s for a waiting message: %v", token, err)
	}
}

func (r *pacingLive) catchUp(issue string) int64 {
	r.t.Helper()
	return pacedCatchUp(r.t, r.st.Pool(), r.records, issue, 1, r.origin.Add(-time.Minute), record.CatchUpHeldAt)
}

func (r *pacingLive) expect(name string, key pacingKey, issue, queue string, row int64) *pacingWake {
	r.t.Helper()
	if _, twice := r.wakes[key]; twice {
		r.t.Fatalf("the fixture raises %s twice", key)
	}
	w := &pacingWake{key: key, name: name, issue: issue, queue: queue, waiting: true,
		joinedAt: r.clock.Now(), joinTurn: r.turn, entry: r.turn, row: row}
	r.wakes[key] = w
	return w
}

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

func (r *pacingLive) supervisor() *supervisor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sup
}

func (r *pacingLive) makeDue(row int64) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `update outbox set next_at = now() where id = $1 and next_at > now() and next_at < $2`,
		row, record.CatchUpHeldAt); err != nil {
		r.t.Fatalf("make catch-up row %d due: %v", row, err)
	}
}

func (r *pacingLive) waitingNow() map[pacingKey]api.WakeWaiting {
	r.t.Helper()
	waiting := map[pacingKey]api.WakeWaiting{}
	for _, wake := range r.d.state().WakesWaiting {
		waiting[pacingKey{claim: wake.Claim, kind: wake.Kind}] = wake
	}
	return waiting
}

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

func pacingShare(first, second, run int) string {
	if first > 0 && (second == 0 || run < pacingRunRule) {
		return pacingFirst
	}
	return pacingSecond
}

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
	r.lineOf(turn)
	return turn
}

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

func (r *pacingLive) linesOf(key pacingKey, paced bool) []map[string]any {
	var lines []map[string]any
	for _, line := range r.wakeLinesNow() {
		if line["claim"] == string(key.claim) && line["kind"] == string(key.kind) && line["paced"] == paced {
			lines = append(lines, line)
		}
	}
	return lines
}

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
			if !work.Equal(turn.at) {
				t.Fatalf("%s puts its publish (dueAtJoin plus laterThanDue) at %s on the daemon clock, want the turn's moment %s: %v",
					where, work.Format(time.RFC3339Nano), turn.at.Format(time.RFC3339Nano), line)
			}
			published := slices.DeleteFunc(linesOf(t, r.logs, "outbox notice published"), func(sent map[string]any) bool {
				return sent["row"] != float64(w.row) || sent["kind"] != "catch-up" || sent["architect"] != string(w.key.claim)
			})
			if len(published) != 1 {
				t.Fatalf("%s has %d publication lines for catch-up row %d, want one", where, len(published), w.row)
			}
			r.publishedWithin(where, turn, published[0], pacingTime(t, where, published[0], "time"), "the outbox publication line")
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

func (r *pacingLive) publishedWithin(where string, turn *pacingTurn, line map[string]any, work time.Time, from string) {
	r.t.Helper()
	if work.Before(turn.released) || work.After(turn.seen) {
		r.t.Fatalf("%s puts its publish (%s) at %s, outside the wall clock's %s before its let-out and %s once its line was found: %v",
			where, from, work.Format(time.RFC3339Nano), turn.released.Format(time.RFC3339Nano), turn.seen.Format(time.RFC3339Nano), line)
	}
}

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

func (r *pacingLive) laterCatchUp(issue, parent string) *pacingWake {
	r.t.Helper()
	const seq = 2
	r.board.feed(issue, seq-1)
	r.board.place(issue, "todo", parent, true)
	r.board.mu.Lock()
	payload := r.board.issueBody(issue)
	r.board.mu.Unlock()
	payload["rank"] = "V"
	at := time.Now().UTC().Format(time.RFC3339Nano)
	stored, eventID := r.board.storeNext(issueUpdatedEvent(r.cfg.Project, issue, seq,
		priorityBody(payload, seq, at, "status", "labels"), at))
	r.board.sequence(issue, "V", seq)
	r.publishEnvelope(dispatchSubject(issue, "issue.updated"), "dispatch", eventID, string(stored))
	key := r.architectKey(issue)
	testwait.Eventually(r.t, "the running architect's new catch-up to join after the boot", func() bool {
		_, waits := r.waitingNow()[key]
		return waits
	})
	var row int64
	if err := r.st.Pool().QueryRow(context.Background(), `select id from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'catch-up'`, issue).Scan(&row); err != nil {
		r.t.Fatalf("locate the new catch-up for its wall-clock publication: %v", err)
	}
	w := r.expect("catch-up raised by the running child's next start", key, issue, pacingSecond, row)
	r.checkpoint("the child's new catch-up joined behind the old launch places")
	return w
}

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
