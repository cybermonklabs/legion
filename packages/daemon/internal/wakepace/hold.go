package wakepace

import (
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	capacityWindow         = time.Minute
	capacityHoldTime       = 2 * time.Minute
	capacityReceiptHistory = capacityWindow + capacityHoldTime
)

// CapacityRefusal is a distinct accepted report from a claim.
type CapacityRefusal struct {
	Claim  string    `json:"claim"`
	Status int       `json:"status"`
	At     time.Time `json:"at"`
}

// CapacityHold describes the decision that holds both paced wakes and new admissions.
type CapacityHold struct {
	Since     time.Time
	Until     time.Time
	Cause     []CapacityRefusal
	HeldWakes int
}

type capacityState struct {
	admissions sync.RWMutex
	refusals   []CapacityRefusal
	hold       *CapacityHold
	opening    bool
	started    func(CapacityHold)
	ended      func()
}

// UseCapacityHoldEvents installs the notification hooks before the pacer serves.
func (p *Pacer) UseCapacityHoldEvents(started func(CapacityHold), ended func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity.started, p.capacity.ended = started, ended
}

// BeginAdmission orders an admission effect against a capacity hold. Release it
// when the write it authorized ends, including when the write fails.
func (p *Pacer) BeginAdmission() (release func(), ok bool) {
	if !p.capacity.admissions.TryRLock() {
		return nil, false
	}
	p.mu.Lock()
	held := p.capacity.hold != nil
	p.mu.Unlock()
	if held {
		p.capacity.admissions.RUnlock()
		return nil, false
	}
	return p.capacity.admissions.RUnlock, true
}

// CapacityHold gives a snapshot of the current hold, if any.
func (p *Pacer) CapacityHold() *CapacityHold {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.capacity.hold == nil || p.capacity.opening {
		return nil
	}
	hold := *p.capacity.hold
	hold.Cause = slices.Clone(hold.Cause)
	hold.HeldWakes = len(p.queues[First]) + len(p.queues[Second])
	return &hold
}

// ReportReceivedCapacityRefusal applies a receipt that the daemon has already
// authenticated and saved, with its original receipt time rather than a replay's time.
func (p *Pacer) ReportReceivedCapacityRefusal(report CapacityRefusal) {
	if p.limiter.Interval() == 0 || (report.Status != 429 && report.Status != 529) {
		return
	}
	p.mu.Lock()
	newHold := p.takeCapacityRefusal(report)
	p.mu.Unlock()
	if !newHold {
		return
	}
	p.capacity.admissions.Lock()
	p.mu.Lock()
	c := &p.capacity
	c.opening = false
	arm, hold, start := p.schedule(c.hold.Until), c.hold, c.started
	p.mu.Unlock()
	p.capacity.admissions.Unlock()
	if start != nil {
		start(*hold)
	}
	arm()
}

func (p *Pacer) takeCapacityRefusal(report CapacityRefusal) bool {
	c := &p.capacity
	now := p.now()
	oldest := now.Add(-capacityReceiptHistory)
	keep := sort.Search(len(c.refusals), func(i int) bool { return !c.refusals[i].At.Before(oldest) })
	c.refusals = slices.Delete(c.refusals, 0, keep)
	incoming := sort.Search(len(c.refusals), func(i int) bool { return c.refusals[i].At.After(report.At) })
	c.refusals = slices.Insert(c.refusals, incoming, report)
	cause := capacityCause(c.refusals, incoming)
	if len(cause) == 0 {
		return false
	}
	until := cause[len(cause)-1].At.Add(capacityHoldTime)
	if !until.After(now) || c.hold != nil && !until.After(c.hold.Until) {
		return false
	}
	starting := c.hold == nil
	since := now
	if !starting {
		since = c.hold.Since
	}
	c.hold = &CapacityHold{Since: since, Until: until, Cause: cause}
	if !starting {
		return false
	}
	c.opening = true
	p.held = false
	p.timer++
	return true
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
