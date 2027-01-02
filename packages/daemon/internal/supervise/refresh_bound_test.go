package supervise

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type boundRig struct {
	t        *testing.T
	h        *harness
	gate     *RefreshGate
	pause    *pauseFlag
	machines []*Machine
	spawned  int
}

type boundRigOptions struct {
	withPause bool
	withPods  bool
}

func newBoundRig(t *testing.T, n int, opts boundRigOptions) *boundRig {
	t.Helper()
	gate := NewRefreshGate(wakeRate)
	var flag *pauseFlag

	var tunes []func(*Deps)
	tunes = append(tunes, func(d *Deps) {
	})
	if opts.withPause {
		flag = &pauseFlag{}
		tunes = append(tunes, func(d *Deps) {
			d.Paused = flag.Paused
		})
	}
	if opts.withPods {
		tunes = append(tunes, func(d *Deps) {
			clock := d.Clock.(*fakeClock)
			pods := NewPodStarts(clock)
			pods.post = clock.whenStill
			d.PodStarts = pods
		})
	}

	h := pacedHarness(t, wakeRate, tunes...)

	h.reach(StateIdle)
	r := &boundRig{
		t:        t,
		h:        h,
		gate:     gate,
		pause:    flag,
		machines: make([]*Machine, 0, n),
	}
	for i := range n {
		r.machines = append(r.machines, h.machineFor(boundStaleClaim(i+1)))
	}
	return r
}

func boundStaleClaim(index int) Claim {
	issue := fmt.Sprintf("LEGION-%d", 300+index)
	token := claim.Token(fmt.Sprintf("legion-%s-implementer", issue))
	c := stalePluginClaim(wakeClaim(token, StateQueued), staleContract)
	c.Issue = issue
	c.State = StateIdle
	return c
}

func (r *boundRig) addPodRole(m *Machine, role claim.Role) *Machine {
	r.t.Helper()
	issue := m.View().Issue
	token := claim.Token(fmt.Sprintf("legion-%s-%s", issue, role))
	c := endedClaim(token)
	c.Issue = issue
	c.Role = role
	return r.h.machineFor(c)
}

func (r *boundRig) waitingRefreshes() int {
	n := 0
	for _, m := range r.machines {
		if w := m.View().WakeWaiting; w != nil && w.Kind == WakeLaunch {
			n++
		}
	}
	return n
}

func (r *boundRig) creditsOut() int {
	r.gate.mu.Lock()
	defer r.gate.mu.Unlock()
	return len(r.gate.out)
}

func (r *boundRig) everyWaitingRefreshHoldsACredit() (bool, claim.Token, string) {
	for _, m := range r.machines {
		w := m.View().WakeWaiting
		if w == nil || w.Kind != WakeLaunch {
			continue
		}
		m.mu.Lock()
		credit := m.refreshCredit
		m.mu.Unlock()
		if credit == nil {
			return false, m.View().Token, "holds no refresh credit"
		}
		r.gate.mu.Lock()
		_, out := r.gate.out[credit]
		r.gate.mu.Unlock()
		if !out {
			return false, m.View().Token, "holds a credit that is no longer in gate.out"
		}
	}
	return true, "", ""
}

func (r *boundRig) sweep() int {
	r.t.Helper()
	r.gate.Correct(r.waitingRefreshes())
	return r.admitIdle()
}

func (r *boundRig) admitIdle() int {
	r.t.Helper()
	admitted := 0
	for _, m := range r.machines {
		if !r.eligibleForSweep(m) {
			continue
		}
		c := r.gate.Admit()
		if c == nil {
			break
		}
		r.h.mustPostTo(m, StalePlugin{Claim: m.View().Token, Trigger: "sweep", Credit: c})
		admitted++
	}
	r.waitAll()
	return admitted
}

func (r *boundRig) eligibleForSweep(m *Machine) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claim.State == StateIdle &&
		m.claim.PluginContract != m.deps.PluginContract &&
		m.wake == nil
}

func (r *boundRig) postAdmitted(m *Machine) {
	r.t.Helper()
	c := r.gate.Admit()
	if c == nil {
		r.t.Fatalf("setup: the gate refused an admission for %s (%d credits out, %d waiting refreshes)",
			m.View().Token, r.creditsOut(), r.waitingRefreshes())
	}
	r.h.mustPostTo(m, StalePlugin{Claim: m.View().Token, Trigger: "sweep", Credit: c})
}

func (r *boundRig) waitAll() {
	r.t.Helper()
	testwait.Returns(r.t, "the decisions in flight of "+string(r.h.token)+" to end", r.h.m.Wait)
	for _, m := range r.machines {
		testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+" to end", m.Wait)
	}
}

func (r *boundRig) advance(d time.Duration) {
	r.t.Helper()
	r.h.clock.Advance(d)
	r.h.postsReturned()
	r.waitAll()
}

func (r *boundRig) advanceToTurn(m *Machine) {
	r.t.Helper()
	r.h.advanceToTurn(m)
	r.h.postsReturned()
	r.waitAll()
}

func (r *boundRig) wantWithinRate(step string) {
	r.t.Helper()
	if got := r.waitingRefreshes(); got > wakeRate {
		r.t.Fatalf("%s: %d plugin-refresh wakes wait, want at most %d", step, got, wakeRate)
	}
}

type wakeSnapshot struct {
	held   bool
	kind   WakeKind
	pause  int64
	parked bool
}

func readWake(m *Machine) wakeSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wake == nil {
		return wakeSnapshot{}
	}
	return wakeSnapshot{
		held:   true,
		kind:   m.wake.kind,
		pause:  m.wake.pause,
		parked: m.wake.park != nil,
	}
}

func timerArmed(m *Machine, kind TimerKind) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.timers[kind]
	return ok
}

func wantRetrySetup(t *testing.T, m *Machine, why string) {
	t.Helper()
	c := m.View().Claim
	if c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("setup (%s): %s is %s recording %+v, want %s recording no process",
			why, c.Token, c.State, c.Locator, StateLaunching)
	}
	if !timerArmed(m, TimerRelaunch) {
		t.Fatalf("setup (%s): %s did not arm TimerRelaunch", why, c.Token)
	}
	if w := m.View().WakeWaiting; w != nil {
		t.Fatalf("setup (%s): %s still shows waiting wake %+v, want none while its retry waits", why, c.Token, w)
	}
}

func wantWaitingKind(t *testing.T, m *Machine, kind WakeKind, why string) WakeWaiting {
	t.Helper()
	w := m.View().WakeWaiting
	if w == nil || w.Kind != kind {
		t.Fatalf("setup (%s): %s names wake %+v, want a waiting %s wake", why, m.View().Token, w, kind)
	}
	return *w
}

func wantOthersWaiting(t *testing.T, others []*Machine, why string) {
	t.Helper()
	for _, m := range others {
		wantWaitingKind(t, m, WakeLaunch, why)
	}
}

func (r *boundRig) queueSpawns(n int) {
	r.t.Helper()
	for range n {
		r.spawned++
		issue := fmt.Sprintf("LEGION-%d", 9000+r.spawned)
		token := claim.Token(fmt.Sprintf("bound-queue-%d", r.spawned))
		c := wakeClaim(token, StateQueued)
		c.Issue = issue
		r.h.mustPostTo(r.h.machineFor(c), RequestSpawn{Claim: token})
	}
}

func (r *boundRig) registerPeer(peer *Machine) {
	r.t.Helper()
	peerToken := peer.View().Token
	r.h.mustPostTo(peer, RequestRegister{
		Claim:          peerToken,
		Generation:     peer.View().Generation,
		Session:        "ses_" + string(peerToken),
		SessionFile:    "/state/sessions/" + string(peerToken) + ".jsonl",
		CapabilityHash: []byte("capability"),
	})
}

func (r *boundRig) wantEveryWaitingRefreshCredited(step string) {
	r.t.Helper()
	if ok, tok, why := r.everyWaitingRefreshHoldsACredit(); !ok {
		r.t.Fatalf("%s: claim %s %s for its waiting plugin-refresh wake (%d credits out, bound %d)",
			step, tok, why, r.creditsOut(), wakeRate)
	}
}

func (r *boundRig) wantAllCreditsReturned(step string) {
	r.t.Helper()
	if got := freeCredits(r.gate); got != wakeRate {
		r.t.Fatalf("%s: freeCredits(gate) = %d, want %d (bound %d)", step, got, wakeRate, wakeRate)
	}
	for _, m := range r.machines {
		m.mu.Lock()
		credit := m.refreshCredit
		m.mu.Unlock()
		if credit != nil {
			r.t.Fatalf("%s: claim %s still holds a non-nil refreshCredit, want nil", step, m.View().Token)
		}
	}
	if got := len(r.h.records.of(creditTakenBackMessage)); got != 0 {
		r.t.Fatalf("%s: %d creditTakenBackMessage records written, want 0", step, got)
	}
}

func (r *boundRig) wantCreditHeld(m *Machine, step string) {
	r.t.Helper()
	if got := freeCredits(r.gate); got != wakeRate-1 {
		r.t.Fatalf("%s: freeCredits(gate) = %d, want %d (bound %d)", step, got, wakeRate-1, wakeRate)
	}
	if got := r.creditsOut(); got != 1 {
		r.t.Fatalf("%s: %d refresh credits are out, want 1 (bound %d)", step, got, wakeRate)
	}
	m.mu.Lock()
	credit := m.refreshCredit
	m.mu.Unlock()
	if credit == nil {
		r.t.Fatalf("%s: claim %s holds nil refreshCredit, want its held credit (bound %d)",
			step, m.View().Token, wakeRate)
	}
	r.gate.mu.Lock()
	_, out := r.gate.out[credit]
	r.gate.mu.Unlock()
	if !out {
		r.t.Fatalf("%s: claim %s holds a refreshCredit no longer in gate.out (bound %d)",
			step, m.View().Token, wakeRate)
	}
	if got := len(r.h.records.of(creditTakenBackMessage)); got != 0 {
		r.t.Fatalf("%s: %d creditTakenBackMessage records written, want 0", step, got)
	}
}

type pauseOnLaunchWriteStore struct {
	*memStore
	token   claim.Token
	pause   *pauseFlag
	pauseID int64
	armed   bool
}

func (s *pauseOnLaunchWriteStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	over, err := s.memStore.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	if s.armed && c.Token == s.token && c.State == StateLaunching {
		s.armed = false
		s.pause.set(s.pauseID)
	}
	return over, nil
}
