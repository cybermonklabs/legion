package supervise

import "sync"

// RefreshAdmitter is the gate as everything that holds one reaches it: these two methods and
// nothing else, so a machine's Deps and the daemon's pass can be handed a fake that records what
// was asked of it instead of a gate with a rate (Deps.RefreshGate). RefreshGate below is the one
// implementation a daemon builds, shared by every machine of that daemon, which is why every
// method of it is safe for use from several goroutines.
type RefreshAdmitter interface {
	Admit() *RefreshCredit
	Correct(waiting int)
}

// RefreshCredit is one admission of the refresh gate, held by whoever has to give it back: the
// daemon's pass until the post that carries it is delivered, the post until the claim's machine
// decides it, then the machine if it takes it. Release gives it back once; later calls do nothing,
// so every path that ends the credit's life can release it without knowing whether another
// already has. A nil *RefreshCredit is a credit never granted, and its Release does nothing.
type RefreshCredit struct {
	mu        sync.Mutex
	released  bool
	holder    *Machine
	doRelease func()
}

// Release gives this credit back to the gate that granted it. Idempotent.
func (c *RefreshCredit) Release() {
	c.giveBack()
}

func (c *RefreshCredit) giveBack() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.released {
		return false
	}
	c.released = true
	if c.doRelease != nil {
		c.doRelease()
	}
	return true
}

func (c *RefreshCredit) heldBy(m *Machine) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holder = m
}

func (c *RefreshCredit) holderNow() *Machine {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.holder
}

// RefreshGate is the gate itself: K credits, one held by each stale-plugin relaunch from its post
// until no launch of it is owed, in the pacing or outside it (the package doc's rule of return),
// so the lane's WakePluginRefresh wakes in the daemon's wake pacing are never more than K. The
// project controller's relaunch and a stale registration's are the two outside the gate.
//
// A rate of zero or less is the pacing off: the gate grants every request and corrects nothing.
type RefreshGate struct {
	credits int

	mu     sync.Mutex
	out    map[*RefreshCredit]uint64
	held   int
	window uint64
}

// NewRefreshGate builds the gate of a daemon whose pacing is rate wakes a minute: K is the rate,
// so the lane holds one minute of the pacing and the sweep a minute later admits the next
// minute's worth. The daemon builds one, beside the limiter itself and from the same setting
// (internal/daemon's run, wakepace.New).
//
// A rate of zero or less is the pacing off: the gate grants every request, counts nothing and
// corrects nothing. One is still built at that rate rather than left nil, so that every caller
// has a gate to ask and the reading of "the pacing is off" is made in one place — here — rather
// than at each asker.
func NewRefreshGate(rate int) *RefreshGate {
	g := &RefreshGate{out: map[*RefreshCredit]uint64{}}
	if rate > 0 {
		g.credits = rate
	}
	return g
}

var _ RefreshAdmitter = (*RefreshGate)(nil)

// Admit grants a credit while fewer than K are held, and answers nil once K are held, which is
// the caller's refresh waiting for a later sweep. A gate with the pacing off grants every request
// and counts nothing.
func (g *RefreshGate) Admit() *RefreshCredit {
	if g.credits == 0 {
		return &RefreshCredit{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held >= g.credits {
		return nil
	}
	c := &RefreshCredit{}
	c.doRelease = func() { g.release(c) }
	g.out[c] = g.window
	g.held++
	return c
}

func (g *RefreshGate) release(c *RefreshCredit) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.out, c)
	if g.held > 0 {
		g.held--
	}
}

// Correct is the sweep's correction. It first asks the machine that holds each credit granted
// before the previous correction whether it still holds it, and takes back each one its machine
// no longer holds (Machine.reclaimCredit, the package doc): a credit granted since the previous
// correction, and one still in its post, are kept. It then sets the held count to waiting, the
// refresh wakes the sweep has just re-read in the pacing, or to the credits still out, whichever
// is more. The re-read never lowers the count below those credits: it misses the refresh posted a
// moment before it, the one whose turn is running and every launch of the lane that waits outside
// the pacing, and the credits of all of them are out. Every refresh wake in the pacing holds a
// credit, so the lane's wakes there are never more than K, and a reading above the credits out is
// only the lag of a view: a wake whose credit came back a moment before its machine stored the
// view without it, which admits one fewer until the next sweep. A reading above K, which only that
// lag can make, is kept as it is rather than capped, and the gate admits nothing until a later
// correction reads fewer.
//
// The machines are asked with the gate's lock released, since a machine gives a credit back under
// its own lock and the credit's, and the gate's lock is the last of those.
//
// A gate with the pacing off corrects nothing: it holds no count to put right.
func (g *RefreshGate) Correct(waiting int) {
	if g.credits == 0 {
		return
	}
	g.mu.Lock()
	var earlier []*RefreshCredit
	for c, window := range g.out {
		if window != g.window {
			earlier = append(earlier, c)
		}
	}
	g.window++
	g.mu.Unlock()
	for _, c := range earlier {
		if m := c.holderNow(); m != nil {
			m.reclaimCredit(c)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = max(waiting, len(g.out))
}

func (m *Machine) admitRefresh() *RefreshCredit {
	return m.deps.RefreshGate.Admit()
}

func (m *Machine) holdCredit(credit *RefreshCredit) {
	m.refreshCredit = credit
	credit.heldBy(m)
}

func (m *Machine) releaseRefresh() {
	if m.refreshCredit == nil {
		return
	}
	m.refreshCredit.Release()
	m.refreshCredit = nil
}

func (m *Machine) settleUntakenCredit(credit *RefreshCredit) {
	if m.refreshCredit != credit {
		credit.Release()
	}
}

func (m *Machine) laneLaunchOwed() bool {
	return m.wake != nil && m.wake.kind == WakePluginRefresh ||
		m.relaunch != nil && m.relaunch.kind == WakePluginRefresh
}

const creditTakenBackMessage = "supervise: the refresh gate's correction took back a credit this claim's machine no longer held for a refresh wake; a path gave it up without giving it back"

func (m *Machine) reclaimCredit(credit *RefreshCredit) {
	if !m.mu.TryLock() {
		return
	}
	defer m.unlock()
	if m.evicted.Load() {
		credit.giveBack()
		return
	}
	m.section = "reclaimCredit"
	if m.refreshCredit == credit {
		if m.laneLaunchOwed() {
			return
		}
		m.refreshCredit = nil
	}
	if credit.giveBack() {
		m.log.Warn(creditTakenBackMessage, "state", m.claim.State, "wake", m.wake != nil)
	}
}

func (m *Machine) endRefreshLane() {
	if !m.laneLaunchOwed() {
		m.releaseRefresh()
	}
	m.pluginRelaunch = nil
}
