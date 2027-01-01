package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The letters of an order. Each is one event. P, W and S also let time pass and run one pass of the notices.
//
//	P  2 s pass, then a pass of the notices
//	W  30 s pass, then a pass
//	S  2 s pass, then a pass whose send stays out until E; Envoy decides when the send comes in
//	E  the answer of the send that is out
//	R  the agent's session registers: Envoy knows it, and the daemon hears of it
//	H  the daemon hears of the registration, and Envoy does not know the session yet
//	L  Envoy knows the session, and the daemon does not hear of it
//	O  the session of another claim registers
//	Q  the session of the launch before registers (only after N)
//	D  the daemon starts again
//	Z  a pause of the project starts, or ends
//	Y  Envoy reports delivery_ready for the agent's session
//	X  the agent stops: its launch ends
//	N  a new launch, with a new session that Envoy does not know, takes the place of the one before
const nrtAlphabet = "PWSERLHOQDZYXN"

const (
	nrtToldLine        = "taskway: told an agent that its task waits"
	nrtCauseStart      = "the daemon has not sent it since it started"
	nrtCauseFailed     = "the send before it failed"
	nrtCauseRegistered = "the session registered"
	nrtCauseResumed    = "the pause of the project ended"
	nrtCauseReached    = "messages reach the session again"
	nrtNoCause         = "nothing: no send was due"
)

type nrtSeq struct {
	mu sync.Mutex
	n  int
}

func (s *nrtSeq) next() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return s.n
}

type nrtClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *nrtClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *nrtClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type nrtLine struct {
	message string
	attrs   map[string]string
}

type nrtLog struct {
	mu    sync.Mutex
	lines []nrtLine
}

type nrtHandler struct{ log *nrtLog }

func (h nrtHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h nrtHandler) Handle(_ context.Context, r slog.Record) error {
	line := nrtLine{message: r.Message, attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool {
		line.attrs[a.Key] = a.Value.Resolve().String()
		return true
	})
	h.log.mu.Lock()
	defer h.log.mu.Unlock()
	h.log.lines = append(h.log.lines, line)
	return nil
}

func (h nrtHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h nrtHandler) WithGroup(string) slog.Handler { return h }

func (l *nrtLog) told() []nrtLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	var told []nrtLine
	for _, line := range l.lines {
		if line.message == nrtToldLine {
			told = append(told, line)
		}
	}
	return told
}

// nrtSend is one send that reached Envoy.
type nrtSend struct {
	daemon     int
	launch     uint64
	target     string
	key        string
	at         time.Time
	start, end int
	taken      bool
	// keptAt is the step at which Envoy kept the key before this send, 0 where it had not.
	keptAt int
}

// nrtEnvoy refuses a message to a session that it does not know and keeps nothing of it. It gives a message whose
// key it kept to nobody a second time, and answers such a send as taken, as Envoy returns the same event.
type nrtEnvoy struct {
	mu      sync.Mutex
	seq     *nrtSeq
	clock   *nrtClock
	knows   map[string]bool
	kept    map[string]int
	sends   []*nrtSend
	slow    bool
	entered chan struct{}
	release chan struct{}
}

func (e *nrtEnvoy) sender(daemon int) func(context.Context, notify.Message) error {
	return func(_ context.Context, m notify.Message) error {
		var payload taskWaitingNotice
		if err := json.Unmarshal([]byte(m.Payload), &payload); err != nil {
			return err
		}
		e.mu.Lock()
		s := &nrtSend{daemon: daemon, launch: payload.Launch, target: m.Target, key: m.IdempotencyKey, at: e.clock.now(), start: e.seq.next()}
		s.taken, s.keptAt = e.knows[m.Target], e.kept[m.IdempotencyKey]
		if s.taken && s.keptAt == 0 {
			e.kept[m.IdempotencyKey] = s.start
		}
		e.sends = append(e.sends, s)
		slow := e.slow
		e.slow = false
		e.mu.Unlock()
		if slow {
			e.entered <- struct{}{}
			<-e.release
		}
		e.mu.Lock()
		s.end = e.seq.next()
		e.mu.Unlock()
		if !s.taken {
			return errors.New("listener returned 404 Not Found: no live session " + m.Target)
		}
		return nil
	}
}

func (e *nrtEnvoy) learns(session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.knows[session] = true
}

func (e *nrtEnvoy) knowsOf(session string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.knows[session]
}

func (e *nrtEnvoy) arm(slow bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.slow = slow
}

func (e *nrtEnvoy) all() []*nrtSend {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.sends)
}

type nrtLaunch struct {
	row   store.SavedTaskLaunch
	ended int
}

type nrtEvent struct {
	seq     int
	kind    byte
	daemon  int
	token   claim.Token
	session string
	at      time.Time
}

type nrtPass struct {
	seq    int
	daemon int
	open   []uint64
}

type nrtFailure struct{ kind, detail string }

type nrtWorld struct {
	t         *testing.T
	seq       *nrtSeq
	clock     *nrtClock
	envoy     *nrtEnvoy
	log       *nrtLog
	token     claim.Token
	other     claim.Token
	authority *startTaskAuthority
	rows      sync.Mutex
	launches  []*nrtLaunch
	paused    atomic.Bool
	notices   *taskwayNotices
	daemon    int
	mu        sync.Mutex
	events    []nrtEvent
	passes    []nrtPass
	flying    chan struct{}
	failures  []nrtFailure
}

func nrtLaunchRow(token claim.Token, launch uint64) store.SavedTaskLaunch {
	row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	if launch > 1 {
		row.Launch, row.Session, row.BindingID = launch, fmt.Sprintf("%s.%d", startTaskSession, launch), fmt.Sprintf("binding-%d", launch)
	}
	return row
}

type nrtLaunches struct{ w *nrtWorld }

func (l nrtLaunches) TaskProcessLaunches(ctx context.Context, token claim.Token, generation uint64) ([]store.SavedTaskLaunch, error) {
	l.w.rows.Lock()
	rows := make([]store.SavedTaskLaunch, 0, len(l.w.launches))
	for _, launch := range l.w.launches {
		rows = append(rows, launch.row)
	}
	l.w.rows.Unlock()
	return startTaskLaunches{rows: rows}.TaskProcessLaunches(ctx, token, generation)
}

func newNrtWorld(t *testing.T) *nrtWorld {
	t.Helper()
	seq, clock := &nrtSeq{}, &nrtClock{at: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	w := &nrtWorld{t: t, seq: seq, clock: clock, log: &nrtLog{}, other: mustClaimToken(t, "S1-3", claim.RoleImplementer),
		envoy: &nrtEnvoy{seq: seq, clock: clock, knows: map[string]bool{}, kept: map[string]int{},
			entered: make(chan struct{}, 1), release: make(chan struct{})},
		authority: &startTaskAuthority{eligible: true}}
	for launch := uint64(1); launch <= 8; launch++ {
		w.authority.current = append(w.authority.current, nrtLaunchRow("", launch))
	}
	w.start()
	w.launches = []*nrtLaunch{{row: nrtLaunchRow(w.token, 1)}}
	return w
}

// start starts a daemon: notices with nothing in memory, over the same store, Dispatch, Envoy and log.
func (w *nrtWorld) start() {
	rig := newNoticeRigOf(w.t)
	w.daemon++
	n := rig.notices
	n.launches, n.authority = nrtLaunches{w}, w.authority
	n.hold = func(context.Context, string) (taskWorkHold, error) {
		if w.paused.Load() {
			return taskWorkPaused, nil
		}
		return taskWorkFree, nil
	}
	n.send, n.now, n.log = w.envoy.sender(w.daemon), w.clock.now, slog.New(nrtHandler{w.log})
	w.token, w.notices = rig.token, n
}

func (w *nrtWorld) event(kind byte, token claim.Token, session string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, nrtEvent{seq: w.seq.next(), kind: kind, daemon: w.daemon, token: token, session: session, at: w.clock.now()})
}

func (w *nrtWorld) eventsNow() []nrtEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.events)
}

func (w *nrtWorld) passesNow() []nrtPass {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.passes)
}

func (w *nrtWorld) open() []uint64 {
	w.rows.Lock()
	defer w.rows.Unlock()
	var open []uint64
	for _, launch := range w.launches {
		if launch.row.EndedAt == nil {
			open = append(open, launch.row.Launch)
		}
	}
	return open
}

func (w *nrtWorld) current() *nrtLaunch {
	w.rows.Lock()
	defer w.rows.Unlock()
	return w.launches[len(w.launches)-1]
}

func (w *nrtWorld) launchOf(launch uint64) *nrtLaunch {
	w.rows.Lock()
	defer w.rows.Unlock()
	for _, l := range w.launches {
		if l.row.Launch == launch {
			return l
		}
	}
	return &nrtLaunch{}
}

func (w *nrtWorld) end(l *nrtLaunch) {
	w.rows.Lock()
	defer w.rows.Unlock()
	if l.row.EndedAt != nil {
		return
	}
	at := w.clock.now()
	l.row.EndedAt, l.ended = &at, w.seq.next()
}

func (w *nrtWorld) recordPass() {
	open := w.open()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.passes = append(w.passes, nrtPass{seq: w.seq.next(), daemon: w.daemon, open: open})
}

func (w *nrtWorld) pass() {
	w.recordPass()
	w.notices.pass(context.Background())
}

// slowPass runs a pass whose send stays out until land.
func (w *nrtWorld) slowPass() {
	w.envoy.arm(true)
	w.recordPass()
	done, n := make(chan struct{}), w.notices
	go func() {
		defer close(done)
		n.pass(context.Background())
	}()
	select {
	case <-w.envoy.entered:
		w.flying = done
	case <-done:
		w.envoy.arm(false)
	}
}

func (w *nrtWorld) land() {
	if w.flying == nil {
		return
	}
	w.envoy.release <- struct{}{}
	<-w.flying
	w.flying = nil
}

func (w *nrtWorld) step(c byte) {
	cur := w.current()
	switch c {
	case 'P':
		w.clock.add(2 * time.Second)
		w.pass()
	case 'W':
		w.clock.add(taskNoticeRetry)
		w.pass()
	case 'S':
		w.clock.add(2 * time.Second)
		w.slowPass()
	case 'E':
		w.land()
	case 'R':
		w.envoy.learns(cur.row.Session)
		w.event('R', w.token, cur.row.Session)
		w.notices.registered(w.token)
	case 'H':
		w.event('H', w.token, cur.row.Session)
		w.notices.registered(w.token)
	case 'L':
		w.envoy.learns(cur.row.Session)
	case 'O':
		w.envoy.learns("ses-other")
		w.event('O', w.other, "ses-other")
		w.notices.registered(w.other)
	case 'Q':
		w.rows.Lock()
		if len(w.launches) < 2 {
			w.rows.Unlock()
			return
		}
		older := w.launches[len(w.launches)-2].row.Session
		w.rows.Unlock()
		w.envoy.learns(older)
		w.event('Q', w.token, older)
		w.notices.registered(w.token)
	case 'D':
		w.start()
	case 'Z':
		if !w.paused.Load() {
			w.paused.Store(true)
			w.event('z', "", "")
			return
		}
		w.paused.Store(false)
		w.event('Z', "", "")
		w.notices.resumed()
	case 'Y':
		w.event('Y', "", cur.row.Session)
		w.notices.reached(cur.row.Session, w.clock.now())
	case 'X':
		w.end(cur)
	case 'N':
		w.end(cur)
		w.rows.Lock()
		w.launches = append(w.launches, &nrtLaunch{row: nrtLaunchRow(w.token, cur.row.Launch+1)})
		w.rows.Unlock()
	}
}

func (w *nrtWorld) fail(kind, format string, args ...any) {
	w.failures = append(w.failures, nrtFailure{kind: kind, detail: fmt.Sprintf(format, args...)})
}

func nrtLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// nrtBefore answers the send of the same launch by the same daemon that came last before s.
func nrtBefore(sends []*nrtSend, s *nrtSend) *nrtSend {
	var prev *nrtSend
	for _, other := range sends {
		if other.start < s.start && other.daemon == s.daemon && other.launch == s.launch {
			prev = other
		}
	}
	return prev
}

func nrtLast(sends []*nrtSend, daemon int, launch uint64) *nrtSend {
	var last *nrtSend
	for _, s := range sends {
		if s.daemon == daemon && s.launch == launch {
			last = s
		}
	}
	return last
}

func nrtTakenSince(sends []*nrtSend, from int, launch uint64) bool {
	for _, s := range sends[from:] {
		if s.launch == launch && s.taken {
			return true
		}
	}
	return false
}

// causeOf answers what the event e makes of a notice whose last try was prev, from the request: a registration sends
// again only a notice that Envoy refused.
func (w *nrtWorld) causeOf(e nrtEvent, prev *nrtSend) string {
	switch {
	case e.daemon != prev.daemon || e.seq <= prev.start:
		return ""
	case (e.kind == 'R' || e.kind == 'H' || e.kind == 'Q') && e.token == w.token && !prev.taken:
		return nrtCauseRegistered
	case e.kind == 'Z':
		return nrtCauseResumed
	case e.kind == 'Y' && e.session == prev.target:
		return nrtCauseReached
	}
	return ""
}

// cause answers the cause that the log line of the send s should name.
func (w *nrtWorld) cause(sends []*nrtSend, events []nrtEvent, passes []nrtPass, s *nrtSend) string {
	prev := nrtBefore(sends, s)
	if prev == nil {
		seen := 0
		for _, p := range passes {
			if p.daemon == s.daemon && slices.Contains(p.open, s.launch) {
				seen = p.seq
				break
			}
		}
		for _, e := range events {
			if e.kind == 'Z' && e.daemon == s.daemon && seen != 0 && e.seq > seen && e.seq < s.start {
				return nrtCauseResumed
			}
		}
		return nrtCauseStart
	}
	cause := ""
	for _, e := range events {
		if e.seq < s.start {
			if c := w.causeOf(e, prev); c != "" {
				cause = c
			}
		}
	}
	switch {
	case cause != "":
		return cause
	case !prev.taken:
		return nrtCauseFailed
	}
	return nrtNoCause
}

// dueBy answers when the notice of the launch must go out at the latest, where Envoy knows its session.
func (w *nrtWorld) dueBy(cur *nrtLaunch) (time.Time, bool) {
	now := w.clock.now()
	sends, events := w.envoy.all(), w.eventsNow()
	last := nrtLast(sends, w.daemon, cur.row.Launch)
	if last == nil {
		return now, true
	}
	for _, e := range events {
		if w.causeOf(e, last) != "" {
			return nrtLater(now, last.at.Add(taskNoticePace)), true
		}
	}
	if !last.taken {
		return nrtLater(now, last.at.Add(taskNoticeRetry)), true
	}
	return time.Time{}, false
}

func (w *nrtWorld) passFor(seconds int) {
	for i := range seconds + 1 {
		if i > 0 {
			w.clock.add(time.Second)
		}
		w.pass()
	}
}

// settle answers the send that is out, checks when the notice goes out, registers the session, and lets six hours pass.
func (w *nrtWorld) settle() {
	w.land()
	cur := w.current()
	open := cur.row.EndedAt == nil
	if open && !w.paused.Load() && w.envoy.knowsOf(cur.row.Session) {
		dueBy, due := w.dueBy(cur)
		from, before := w.clock.now(), len(w.envoy.all())
		var heardAt time.Time
		for i := range 32 {
			if i > 0 {
				w.clock.add(time.Second)
			}
			w.pass()
			if heardAt.IsZero() && nrtTakenSince(w.envoy.all(), before, cur.row.Launch) {
				heardAt = w.clock.now()
			}
		}
		switch {
		case due && heardAt.IsZero():
			w.fail("late", "the notice was due %s after the order and did not go out in 31 s", dueBy.Sub(from))
		case due && heardAt.After(dueBy):
			w.fail("late", "the notice was due %s after the order and went out %s after it", dueBy.Sub(from), heardAt.Sub(from))
		case !due && !heardAt.IsZero():
			w.fail("again", "Envoy had taken the notice, nothing made it due, and it went out again %s after the order", heardAt.Sub(from))
		}
	}
	if w.paused.Load() {
		w.step('Z')
	}
	w.step('R')
	w.passFor(6)
	if open && !nrtTakenSince(w.envoy.all(), 0, cur.row.Launch) {
		w.fail("unheard", "the agent of launch %d never heard of its task, also after its session registered", cur.row.Launch)
	}
	before := len(w.envoy.all())
	for _, d := range []time.Duration{time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour} {
		w.clock.add(d)
		w.pass()
	}
	w.step('R')
	w.passFor(6)
	if more := len(w.envoy.all()) - before; more != 0 {
		w.fail("again", "after the agent heard of its task, six hours and one more registration brought %d more sends", more)
	}
}

func nrtKeyStands(events []nrtEvent, s *nrtSend) bool {
	base := fmt.Sprintf("legion-task-waiting/%s/%s/%d", startTaskIssue, startTaskAttempt, s.launch)
	if s.key == base {
		return true
	}
	for _, e := range events {
		if e.kind == 'Y' && e.session == s.target && s.key == fmt.Sprintf("%s/reached/%d", base, e.at.UnixMilli()) {
			return true
		}
	}
	return false
}

func nrtBetween(events []nrtEvent, prev, s *nrtSend, of func(nrtEvent) bool) string {
	var kinds []byte
	for _, e := range events {
		if e.seq > prev.start && e.seq < s.start && of(e) {
			kinds = append(kinds, e.kind)
		}
	}
	return string(kinds)
}

func (w *nrtWorld) check() {
	sends, events, passes := w.envoy.all(), w.eventsNow(), w.passesNow()
	var taken []*nrtSend
	for _, s := range sends {
		if s.taken {
			taken = append(taken, s)
		}
	}
	told := w.log.told()
	if len(told) != len(taken) {
		w.fail("log", "the log says %d times that an agent was told, and Envoy took %d sends", len(told), len(taken))
	}
	for i := range min(len(told), len(taken)) {
		line, s := told[i], taken[i]
		if line.attrs["session"] != s.target || line.attrs["launch"] != fmt.Sprint(s.launch) || line.attrs["claim"] != fmt.Sprint(w.token) ||
			line.attrs["issue"] != startTaskIssue || line.attrs["attempt"] != startTaskAttempt {
			w.fail("log", "line %d names %v, want session %s and launch %d", i, line.attrs, s.target, s.launch)
		}
		if want := w.cause(sends, events, passes, s); line.attrs["cause"] != want {
			w.fail("cause", "the taken send %d, of launch %d, names the cause %q, want %q", i, s.launch, line.attrs["cause"], want)
		}
	}
	paused := false
	next := 0
	for _, s := range sends {
		for ; next < len(events) && events[next].seq < s.start; next++ {
			switch events[next].kind {
			case 'z':
				paused = true
			case 'Z':
				paused = false
			}
		}
		if paused {
			w.fail("paused", "a send of launch %d went out in a pause", s.launch)
		}
		if !nrtKeyStands(events, s) {
			w.fail("key", "a send of launch %d carries the key %s", s.launch, s.key)
		}
		if l := w.launchOf(s.launch); l.ended != 0 && s.start > l.ended {
			w.fail("ended", "a send went to launch %d after it ended", s.launch)
		}
		prev := nrtBefore(sends, s)
		if prev == nil {
			continue
		}
		if gap := s.at.Sub(prev.at); gap < taskNoticePace {
			w.fail("pace", "two sends of launch %d went out %s apart", s.launch, gap)
		}
		reports := nrtBetween(events, prev, s, func(e nrtEvent) bool { return e.kind == 'Y' && e.session == s.target })
		if w.cause(sends, events, passes, s) == nrtCauseRegistered && prev.key != s.key && reports == "" {
			w.fail("key", "a registration sent launch %d again under %s, and the try before had %s", s.launch, s.key, prev.key)
		}
		resumes := nrtBetween(events, prev, s, func(e nrtEvent) bool { return e.kind == 'Z' && e.daemon == s.daemon })
		if prev.taken && s.key == prev.key && resumes == "" {
			between := nrtBetween(events, prev, s, func(e nrtEvent) bool { return e.daemon == s.daemon })
			w.fail("retaken", "Envoy took %s, and the same daemon sent it again under that key after the events %q", s.key, between)
		}
	}
}

// nrtOrders answers every order of 1 to most letters, the shorter first, where E answers a send that is out, no pass and
// no start of the daemon comes while a send is out, and Q comes after N.
func nrtOrders(most int) []string {
	var orders []string
	for n := 1; n <= most; n++ {
		var grow func(order []byte, flying, older bool)
		grow = func(order []byte, flying, older bool) {
			if len(order) == n {
				orders = append(orders, string(order))
				return
			}
			for i := range len(nrtAlphabet) {
				c := nrtAlphabet[i]
				f, o := flying, older
				switch c {
				case 'E':
					if !flying {
						continue
					}
					f = false
				case 'P', 'W', 'D':
					if flying {
						continue
					}
				case 'S':
					if flying {
						continue
					}
					f = true
				case 'Q':
					if !older {
						continue
					}
				case 'N':
					o = true
				}
				grow(append(order, c), f, o)
			}
		}
		grow(make([]byte, 0, n), false, false)
	}
	return orders
}

// TestNrtNoticeOrders runs every short order of the events around the notice of a waiting task, then registers the
// session and lets six hours pass, and checks each order: the agent hears of its launch, a registration sends again only
// a notice that Envoy refused, under the same key, and the log has one line for each send that Envoy took, with its
// session, its launch and its cause.
func TestNrtNoticeOrders(t *testing.T) {
	t.Parallel()
	most := 5
	if nrtRace {
		most = 4
	}
	orders := nrtOrders(most)
	type kind struct {
		count    int
		byLength [6]int
		detail   string
		shortest []string
	}
	kinds, names := map[string]*kind{}, []string{}
	for _, order := range orders {
		w := newNrtWorld(t)
		for i := range len(order) {
			w.step(order[i])
		}
		w.settle()
		w.check()
		seen := map[string]bool{}
		for _, f := range w.failures {
			seen[f.kind] = true
		}
		if seen["cause"] && !seen["retaken"] {
			w.fail("cause-without-retaken", "the cause is wrong, and no send repeated a taken key")
		}
		seen = map[string]bool{}
		for _, f := range w.failures {
			if seen[f.kind] {
				continue
			}
			seen[f.kind] = true
			k := kinds[f.kind]
			if k == nil {
				k = &kind{detail: f.detail}
				kinds[f.kind], names = k, append(names, f.kind)
			}
			k.count++
			k.byLength[len(order)]++
			if len(k.shortest) < 40 && (len(k.shortest) == 0 || len(k.shortest[0]) == len(order)) {
				k.shortest = append(k.shortest, order)
			}
		}
	}
	t.Logf("%d orders of 1 to %d events from %q", len(orders), most, nrtAlphabet)
	for _, name := range names {
		k := kinds[name]
		t.Errorf("%s: %d orders fail (by length %v); the first: %s; every failing order of the shortest length: %s",
			name, k.count, k.byLength[1:], k.detail, strings.Join(k.shortest, " "))
	}
}

// TestNrtARegistrationAtTheTimeOfASend runs the passes of the notices on one goroutine, and the registration of the
// session through taskwayRuns on another while the first send is out.
func TestNrtARegistrationAtTheTimeOfASend(t *testing.T) {
	t.Parallel()
	const rounds = 400
	again, refusedFirst := 0, 0
	for round := range rounds {
		w := newNrtWorld(t)
		runs := newTaskwayRuns()
		runs.registers(w.notices.registered)
		session := w.current().row.Session
		inSend := make(chan struct{})
		var once sync.Once
		send := w.notices.send
		w.notices.send = func(ctx context.Context, m notify.Message) error {
			once.Do(func() { close(inSend) })
			for range round % 5 {
				runtime.Gosched()
			}
			return send(ctx, m)
		}
		registered, passed := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(registered)
			<-inSend
			for range round % 3 {
				runtime.Gosched()
			}
			w.envoy.learns(session)
			w.event('R', w.token, session)
			runs.sessionRegistered(w.token)
		}()
		go func() {
			defer close(passed)
			for range 3 {
				w.clock.add(time.Second)
				w.pass()
			}
		}()
		<-passed
		<-registered
		w.passFor(40)
		sends := w.envoy.all()
		if len(sends) == 0 {
			t.Fatalf("round %d: UNKNOWN: no send at all", round)
		}
		if !sends[0].taken {
			refusedFirst++
		}
		taken := 0
		for _, s := range sends {
			if s.keptAt != 0 {
				again++
			}
			if s.taken {
				taken++
			}
		}
		if taken == 0 {
			t.Errorf("round %d: the agent never heard of its task: %d sends", round, len(sends))
		}
		told := w.log.told()
		if len(told) != taken {
			t.Errorf("round %d: %d lines say that an agent was told, and Envoy took %d sends", round, len(told), taken)
		}
		for _, line := range told {
			if c := line.attrs["cause"]; line.attrs["session"] != session || line.attrs["launch"] != "1" ||
				(c != nrtCauseStart && c != nrtCauseRegistered && c != nrtCauseFailed) {
				t.Errorf("round %d: the line %v", round, line.attrs)
			}
		}
	}
	t.Logf("%d rounds: Envoy refused the first send in %d; %d sends went out under a key that Envoy had taken", rounds, refusedFirst, again)
	if again != 0 {
		t.Errorf("a registration while the send was out brought %d sends under a key that Envoy had already taken", again)
	}
}

// TestNrtARegistrationInTheRunLoop: the session registers one second after a refused send, in the daemon's own loop and
// on the wall clock. The request says that the send goes out again 5 seconds after the refused one.
func TestNrtARegistrationInTheRunLoop(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	n := rig.notices
	var mu sync.Mutex
	knows := false
	var tries []time.Time
	tried := make(chan struct{}, 10)
	n.now = time.Now
	n.hold = func(context.Context, string) (taskWorkHold, error) {
		time.Sleep(200 * time.Millisecond) // Dispatch answers in some time.
		return taskWorkFree, nil
	}
	n.send = func(_ context.Context, m notify.Message) error {
		mu.Lock()
		tries = append(tries, time.Now())
		known := knows
		mu.Unlock()
		tried <- struct{}{}
		if !known {
			return errors.New("listener returned 404 Not Found: no live session " + m.Target)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go n.run(ctx)
	n.lookNow()
	select {
	case <-tried:
	case <-time.After(20 * time.Second):
		t.Fatal("UNKNOWN: no first send in 20 s")
	}
	time.Sleep(time.Second)
	mu.Lock()
	knows = true
	mu.Unlock()
	n.registered(rig.token)
	select {
	case <-tried:
	case <-time.After(taskNoticeRetry + 5*time.Second):
		t.Fatal("no second send")
	}
	mu.Lock()
	gap := tries[1].Sub(tries[0])
	mu.Unlock()
	t.Logf("the second send went out %s after the first", gap)
	if gap > taskNoticePace+time.Second {
		t.Errorf("the session registered 1 s after a refused send, and the send went out again %s after the refused one, want about %s", gap, taskNoticePace)
	}
}
