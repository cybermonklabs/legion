package supervise

import "sync"

type RefreshAdmitter interface {
	Admit() *RefreshCredit
	Correct(waiting int)
}

type RefreshCredit struct {
	mu        sync.Mutex
	released  bool
	holder    *Machine
	doRelease func()
}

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

type RefreshGate struct {
	credits int

	mu     sync.Mutex
	out    map[*RefreshCredit]uint64
	held   int
	window uint64
}

func NewRefreshGate(rate int) *RefreshGate {
	g := &RefreshGate{out: map[*RefreshCredit]uint64{}}
	if rate > 0 {
		g.credits = rate
	}
	return g
}

var _ RefreshAdmitter = (*RefreshGate)(nil)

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
