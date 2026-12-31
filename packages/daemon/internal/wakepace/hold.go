package wakepace

import (
	"slices"
	"sort"
	"time"
)

const (
	capacityWindow   = time.Minute
	capacityHoldTime = 2 * time.Minute
)

// CapacityRefusal is one accepted provider capacity report at its event time.
type CapacityRefusal struct {
	Claim  string    `json:"claim"`
	Status int       `json:"status"`
	At     time.Time `json:"at"`
}

// CapacityHold is a snapshot of the active hold, its three qualifying refusals,
// and the number of wakes currently queued behind it.
type CapacityHold struct {
	Until     time.Time         `json:"until"`
	Cause     []CapacityRefusal `json:"cause"`
	HeldWakes int               `json:"held_wakes"`
}

type capacityState struct {
	ordering          chan struct{}
	hold              *CapacityHold
	awaitingAdmission bool
	since             time.Time
	refusals          []CapacityRefusal
	started           func(CapacityHold)
	ended             func()
	events            []func()
	notifying         bool
}

// UseCapacityHoldEvents installs the start and expiry callbacks. Call it during
// setup. Callbacks run in transition order outside the pacer's lock.
func (p *Pacer) UseCapacityHoldEvents(started func(CapacityHold), ended func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity.started, p.capacity.ended = started, ended
}

// CapacityHeld reports whether the provider hold has started after an earlier admission.
func (p *Pacer) CapacityHeld() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.capacity.hold != nil && !p.capacity.awaitingAdmission
}

// BeginAdmission orders an admission effect against a provider hold.
// Its caller releases the ordering when the checked request or local transaction ends.
func (p *Pacer) BeginAdmission() (func(), bool) {
	p.capacity.ordering <- struct{}{}
	release := func() { <-p.capacity.ordering }
	p.mu.Lock()
	holding := p.capacity.hold != nil
	p.mu.Unlock()
	if holding {
		release()
		return nil, false
	}
	return release, true
}

// CapacityHold returns an independent snapshot of the active hold, or nil.
func (p *Pacer) CapacityHold() *CapacityHold {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.capacitySnapshot()
}

func (p *Pacer) capacitySnapshot() *CapacityHold {
	if p.capacity.hold == nil || p.capacity.awaitingAdmission {
		return nil
	}
	hold := *p.capacity.hold
	hold.Cause = slices.Clone(hold.Cause)
	hold.HeldWakes = len(p.queues[First]) + len(p.queues[Second])
	return &hold
}

// ReportCapacityRefusal evaluates a provider report received by the pacer now.
func (p *Pacer) ReportCapacityRefusal(claim string, status int, at time.Time) {
	p.ReportReceivedCapacityRefusal(claim, status, at, p.now())
}

// ReportReceivedCapacityRefusal uses the daemon's ingress time to qualify the event.
// The caller deduplicates before passing the event and its original receipt time.
func (p *Pacer) ReportReceivedCapacityRefusal(claim string, status int, at, received time.Time) {
	if p.limiter.Interval() == 0 || (status != 429 && status != 529) {
		return
	}
	received = received.Round(0)
	at = at.Round(0)
	if at.Before(received.Add(-capacityWindow)) || at.After(received) || !p.recordCapacityRefusal(claim, status, at, received) {
		return
	}
	arm, notify := p.startCapacityHold()
	if arm != nil {
		arm()
	}
	if notify {
		p.notifyCapacityEvents()
	}
}

func (p *Pacer) recordCapacityRefusal(claim string, status int, at, received time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity.pruneRefusals(received)
	refusals := p.capacity.refusals
	incoming := sort.Search(len(refusals), func(i int) bool { return refusals[i].At.After(at) })
	refusals = slices.Insert(refusals, incoming, CapacityRefusal{Claim: claim, Status: status, At: at})
	p.capacity.refusals = refusals
	cause := capacityCause(refusals, incoming)
	if len(cause) == 0 {
		return false
	}
	until := cause[len(cause)-1].At.Add(capacityHoldTime)
	if !until.After(p.now()) {
		return false
	}
	if hold := p.capacity.hold; hold != nil {
		if until.After(hold.Until) {
			p.capacity.hold = &CapacityHold{Until: until, Cause: cause}
			p.pending = until
		}
		return false
	}
	p.capacity.hold = &CapacityHold{Until: until, Cause: cause}
	p.capacity.awaitingAdmission = true
	p.capacity.since = received
	p.pending = until
	p.timer++
	p.held, p.draining = false, false
	return true
}

func (p *Pacer) startCapacityHold() (func(), bool) {
	p.capacity.ordering <- struct{}{}
	defer func() { <-p.capacity.ordering }()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity.awaitingAdmission = false
	arm := p.schedule(p.capacity.hold.Until)
	notify := false
	if started := p.capacity.started; started != nil {
		hold := p.capacitySnapshot()
		notify = p.capacity.note(func() { started(*hold) })
	}
	return arm, notify
}

func (c *capacityState) pruneRefusals(now time.Time) {
	oldest := now.Add(-2 * capacityWindow)
	keep := sort.Search(len(c.refusals), func(i int) bool { return !c.refusals[i].At.Before(oldest) })
	if keep == len(c.refusals) {
		c.refusals = nil
	} else if keep > 0 {
		c.refusals = slices.Delete(c.refusals, 0, keep)
	}
}

func capacityCause(refusals []CapacityRefusal, incoming int) []CapacityRefusal {
	claim := refusals[incoming].Claim
	left, right, distinct := -1, -1, -1
	for first, end, other := 0, -1, -1; first <= incoming; first++ {
		until := refusals[first].At.Add(capacityWindow)
		for end+1 < len(refusals) && !refusals[end+1].At.After(until) {
			end++
			if refusals[end].Claim != claim {
				other = end
			}
		}
		if end >= incoming && end-first >= 2 && other >= first {
			left, right, distinct = first, end, other
			if right == len(refusals)-1 {
				break
			}
		}
	}
	if right < 0 {
		return nil
	}
	witnesses := [3]int{incoming, right, distinct}
	switch {
	case incoming == right:
		witnesses[1] = left
		if left == distinct {
			witnesses[1]++
		}
	case right == distinct:
		witnesses[2] = left
		if left == incoming {
			witnesses[2]++
		}
	}
	slices.Sort(witnesses[:])
	return []CapacityRefusal{refusals[witnesses[0]], refusals[witnesses[1]], refusals[witnesses[2]]}
}

func (c *capacityState) note(event func()) bool {
	if event == nil {
		return false
	}
	c.events = append(c.events, event)
	if c.notifying {
		return false
	}
	c.notifying = true
	return true
}

func (p *Pacer) notifyCapacityEvents() {
	for {
		p.mu.Lock()
		if len(p.capacity.events) == 0 {
			p.capacity.notifying = false
			p.mu.Unlock()
			return
		}
		event := p.capacity.events[0]
		p.capacity.events[0] = nil
		p.capacity.events = p.capacity.events[1:]
		p.mu.Unlock()
		event()
	}
}
