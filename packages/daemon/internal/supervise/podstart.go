package supervise

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const podLoadBound = 2 * time.Minute

const podLoadSettle = 30 * time.Second

const (
	podStartedLine   = "supervise: started a role's process in its issue pod"
	podLoadEndedLine = "supervise: a role's session load in its issue pod ended"
)

const podLaunchCutShortLine = "supervise: launch cut short while it waited for its issue pod's start; its start left the gate"

type podHoldEnd string

const (
	podLoadEnded    podHoldEnd = "load end"
	podFailedLaunch podHoldEnd = "failed launch"
	podProcessEnded podHoldEnd = "process end"
	podSuspension   podHoldEnd = "suspension"
	podRetirement   podHoldEnd = "retirement"
	podBound        podHoldEnd = "bound"
)

func (e podHoldEnd) loadEnd() string {
	if e == podLoadEnded {
		return "registration"
	}
	return string(e)
}

// PodStarts is the gate itself (the gate's own file says what it holds to, and why): for each
// issue pod, the one start it holds, and the starts waiting for it.
type PodStarts struct {
	clock      Clock
	loadSettle time.Duration
	post       func(notify func())

	mu   sync.Mutex
	pods map[string]*podQueue
}

type podQueue struct {
	pod        string
	holder     *podHold
	waiting    []*podHold
	lastEnd    podEnd
	requestLed bool
}

type podEnd struct {
	token claim.Token
	why   podHoldEnd
}

type podHold struct {
	podAsk
	asked  time.Time
	notify func()

	grantedAt time.Time
	waited    bool
	waitedFor podEnd

	loadStart       time.Time
	line            podLoadLine
	bound           Cancel
	releasedByBound bool
	registeredAt    time.Time
	settle          Cancel
	ended           bool
}

type podLoadLine struct {
	log        *slog.Logger
	pod        string
	generation uint64
}

func (q *podQueue) next() (int, bool) {
	if q.requestLed {
		return 0, false
	}
	if i := slices.IndexFunc(q.waiting, func(h *podHold) bool { return h.requested }); i >= 0 {
		return i, true
	}
	first := 0
	for i, h := range q.waiting {
		o := q.waiting[first]
		if h.phaseWorker != o.phaseWorker {
			if h.phaseWorker {
				first = i
			}
			continue
		}
		if roleRank(h.role) < roleRank(o.role) {
			first = i
		}
	}
	return first, false
}

func roleRank(role claim.Role) int {
	if i := slices.Index(claim.Roles, role); i >= 0 {
		return i
	}
	return len(claim.Roles)
}

type podAsk struct {
	pod                    string
	token                  claim.Token
	role                   claim.Role
	generation             uint64
	requested, phaseWorker bool
}

// NewPodStarts builds the gate of a daemon whose roles run in issue pods, on clock, the machines'
// own in a deployment (internal/daemon's openSupervision, under the Kubernetes runtime alone).
func NewPodStarts(clock Clock) *PodStarts {
	return NewPodStartsSettling(clock, podLoadSettle)
}

// NewPodStartsSettling is NewPodStarts whose loads end settle after their agents' registrations,
// in place of podLoadSettle. It is for a daemon whose role processes are stand-ins that load no
// session (internal/daemon's tests of whole walks under the Kubernetes runtime), whose starts
// would otherwise each wait podLoadSettle of their clock for a load that never comes.
func NewPodStartsSettling(clock Clock, settle time.Duration) *PodStarts {
	return &PodStarts{clock: clock, loadSettle: settle, post: func(notify func()) { go notify() }, pods: map[string]*podQueue{}}
}

func (g *PodStarts) ask(ask podAsk, notify func()) (*podHold, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if held := g.pods[ask.pod]; held != nil && held.holder != nil && held.holder.token == ask.token {
		g.finish(held.holder, podProcessEnded)
	}
	q := g.queue(ask.pod)
	h := &podHold{podAsk: ask, asked: g.clock.Now()}
	q.waiting = append(q.waiting, h)
	g.grant(q, false)
	if q.holder == h {
		return h, true
	}
	h.notify = notify
	return h, false
}

func (g *PodStarts) cancel(h *podHold, why podHoldEnd) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.ended || !h.loadStart.IsZero() {
		return false
	}
	q := g.pods[h.pod]
	if q == nil {
		return false
	}
	if q.holder == h {
		g.finish(h, why)
		return true
	}
	i := slices.Index(q.waiting, h)
	if i < 0 {
		return false
	}
	h.ended = true
	q.waiting = slices.Delete(q.waiting, i, i+1)
	g.tidy(q)
	return true
}

func (g *PodStarts) started(h *podHold, line podLoadLine) {
	g.mu.Lock()
	defer g.mu.Unlock()
	h.loadStart, h.line = g.clock.Now(), line
	if q := g.pods[h.pod]; q != nil && q.holder == h {
		h.bound = g.clock.AfterFunc(podLoadBound, func() { g.boundReached(h) })
	}
}

func (g *PodStarts) settle(h *podHold) (ended bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.ended {
		return true
	}
	if h.settle == nil {
		h.registeredAt = g.clock.Now()
		h.settle = g.clock.AfterFunc(g.loadSettle, func() { g.settled(h) })
		if h.bound != nil {
			h.bound.Stop()
		}
	}
	return false
}

func (g *PodStarts) settled(h *podHold) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.finish(h, podLoadEnded)
}

func (g *PodStarts) end(h *podHold, why podHoldEnd) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.finish(h, why)
}

func (g *PodStarts) finish(h *podHold, why podHoldEnd) {
	if h.ended {
		return
	}
	h.ended = true
	if h.settle != nil {
		h.settle.Stop()
	}
	if q := g.pods[h.pod]; q != nil && q.holder == h {
		g.release(q, why)
	}
	if h.line.log == nil {
		return
	}
	fields := []any{"pod", h.line.pod, "generation", h.line.generation, "loaded", g.clock.Now().Sub(h.loadStart),
		"endedBy", why.loadEnd()}
	if !h.registeredAt.IsZero() {
		fields = append(fields, "registered", h.registeredAt.Sub(h.loadStart))
	}
	if h.releasedByBound {
		fields = append(fields, "releasedByBound", true)
	}
	h.line.log.Info(podLoadEndedLine, fields...)
}

func (g *PodStarts) adopt(pod string, token claim.Token, line podLoadLine) (*podHold, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	q := g.queue(pod)
	if old := q.holder; old != nil {
		if old.token != token {
			return nil, false
		}
		old.ended = true
		for _, timer := range []Cancel{old.bound, old.settle} {
			if timer != nil {
				timer.Stop()
			}
		}
	}
	h := &podHold{podAsk: podAsk{pod: pod, token: token}, loadStart: g.clock.Now(), line: line}
	h.bound = g.clock.AfterFunc(podLoadBound, func() { g.boundReached(h) })
	q.holder = h
	return h, true
}

func (g *PodStarts) boundReached(h *podHold) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if q := g.pods[h.pod]; q != nil && q.holder == h && h.registeredAt.IsZero() {
		h.releasedByBound = true
		g.release(q, podBound)
	}
}

func (g *PodStarts) release(q *podQueue, why podHoldEnd) {
	h := q.holder
	if h.bound != nil {
		h.bound.Stop()
	}
	q.holder, q.lastEnd = nil, podEnd{token: h.token, why: why}
	g.grant(q, true)
}

func (g *PodStarts) grant(q *podQueue, after bool) {
	if q.holder != nil {
		return
	}
	if len(q.waiting) == 0 {
		g.tidy(q)
		return
	}
	first, byRequest := q.next()
	q.requestLed = q.requestLed || byRequest && after
	h := q.waiting[first]
	q.waiting = slices.Delete(q.waiting, first, first+1)
	q.holder = h
	h.grantedAt, h.waited = g.clock.Now(), after
	if after {
		h.waitedFor = q.lastEnd
	}
	if h.notify != nil {
		g.post(h.notify)
	}
}

func (g *PodStarts) queue(pod string) *podQueue {
	q := g.pods[pod]
	if q == nil {
		q = &podQueue{pod: pod}
		g.pods[pod] = q
	}
	return q
}

func (g *PodStarts) tidy(q *podQueue) {
	if q.holder != nil || len(q.waiting) > 0 {
		return
	}
	if g.pods[q.pod] == q {
		delete(g.pods, q.pod)
	}
}

func (m *Machine) gated() bool {
	return m.deps.PodStarts != nil && !claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree)
}

func podName(issue string, loc runtime.Locator) string {
	if loc.Sandbox != nil && loc.Sandbox.Name != "" {
		return loc.Sandbox.Name
	}
	return issue
}

func (m *Machine) adoptPodLoad() {
	c := &m.claim
	if !m.gated() || !slices.Contains(booting, c.State) || c.Locator == nil {
		return
	}
	line := podLoadLine{log: m.log, pod: podName(c.Issue, *c.Locator), generation: c.Generation}
	if hold, ok := m.deps.PodStarts.adopt(c.Issue, c.Token, line); ok {
		m.podLoad = hold
	}
}

func (m *Machine) askPod(ctx context.Context, l launchTry, token string) (*podHold, bool) {
	if !m.gated() {
		return nil, false
	}
	if m.podLoad != nil {
		m.endLoad(podProcessEnded)
	}
	m.endPodPark()
	ask := podAsk{pod: m.claim.Issue, token: m.claim.Token, role: m.claim.Role, generation: m.claim.Generation,
		requested: l.requested, phaseWorker: !l.requested && m.phaseWorker(ctx)}
	m.seq++
	granted := Timer{Claim: m.claim.Token, Kind: TimerPodStart, Generation: m.claim.Generation, Seq: m.seq}
	hold, now := m.deps.PodStarts.ask(ask, func() { m.fire(granted) })
	if now {
		return hold, false
	}
	m.timers[TimerPodStart] = armed{seq: granted.Seq}
	parked := m.heldTryWake(l, token)
	parked.park = hold
	m.wake, m.podPark = parked, hold
	m.log.Info("supervise: the launch waits for its issue pod's start while another role of the pod starts or loads its session",
		"generation", m.claim.Generation, "pod", m.claim.Issue)
	m.stopLetGo(ctx, "its issue pod's start")
	return hold, true
}

func (m *Machine) endPodPark() {
	park := m.podPark
	if park == nil || m.wake != nil && m.wake.park == park {
		return
	}
	m.podPark = nil
	m.disarm(TimerPodStart)
	why := podEndFor(m.claim.State, podFailedLaunch)
	if m.deps.PodStarts.cancel(park, why) {
		m.log.Info(podLaunchCutShortLine, "generation", park.generation, "by", string(why))
	}
}

func podEndFor(state ClaimState, live podHoldEnd) podHoldEnd {
	switch state {
	case StateSuspended:
		return podSuspension
	case StateRetired:
		return podRetirement
	case StateFailed:
		return podProcessEnded
	}
	return live
}

func podStartDue(m *Machine, ctx context.Context, _ Event) error {
	waiting := m.wake
	if waiting == nil || waiting.park == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		m.wake = nil
		return err
	}
	if pause, holds := m.pauseHolds(); holds {
		waiting.park = nil
		return m.pauseGate(ctx, waiting, pause)
	}
	m.wake = nil
	if left, err := m.startLeftWhileParked(ctx, waiting.kind, waiting.again); left {
		return err
	}
	m.podPark = nil
	return waiting.run(ctx)
}

func (m *Machine) phaseWorker(ctx context.Context) bool {
	if m.deps.PhaseRole == nil {
		return false
	}
	reading, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	role, err := m.deps.PhaseRole(reading, m.claim.Issue)
	if err != nil {
		m.log.Warn("supervise: could not read the role of the issue's current phase; this start waits as no phase's worker", "error", err)
		return false
	}
	return role == m.claim.Role
}

func (m *Machine) podStarted(hold *podHold, loc runtime.Locator) {
	if hold == nil {
		return
	}
	m.deps.PodStarts.started(hold, podLoadLine{log: m.log, pod: podName(m.claim.Issue, loc), generation: m.claim.Generation})
	m.podLoad = hold
	fields := []any{"pod", hold.line.pod, "generation", m.claim.Generation}
	if hold.waited {
		fields = append(fields, "waitedFor", string(hold.waitedFor.token), "waited", hold.grantedAt.Sub(hold.asked),
			"waitEndedBy", string(hold.waitedFor.why))
	}
	m.log.Info(podStartedLine, fields...)
}

func (m *Machine) podStartFailed(hold *podHold) {
	if hold == nil {
		return
	}
	why := podFailedLaunch
	if m.startCutShort() {
		why = podSuspension
	}
	m.deps.PodStarts.end(hold, why)
}

func (m *Machine) endPodLoad() {
	hold := m.podLoad
	if hold == nil {
		return
	}
	c := &m.claim
	if c.Locator != nil && c.Generation == hold.line.generation && !m.processGone {
		switch {
		case slices.Contains(booting, c.State):
			return
		case HoldsCapability(c.State):
			if m.deps.PodStarts.settle(hold) {
				m.podLoad = nil
			}
			return
		}
	}
	m.endLoad(podEndFor(c.State, podProcessEnded))
}

func (m *Machine) endLoad(why podHoldEnd) {
	hold := m.podLoad
	m.podLoad = nil
	m.deps.PodStarts.end(hold, why)
}
