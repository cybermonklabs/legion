package wakepace

import (
	"net/http"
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

// RefusesCapacity reports whether a model provider's HTTP status refuses a request
// for lack of capacity: 429 (too many requests) or 529 (overloaded).
func RefusesCapacity(status int) bool {
	return status == http.StatusTooManyRequests || status == 529
}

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
	closing    bool
	events     []capacityEvent
	delivering bool
	started    func(CapacityHold)
	extended   func(CapacityHold)
	ended      func()
}

type capacityEventKind int

const (
	capacityBegan capacityEventKind = iota
	capacityExtended
	capacityEnded
)

type capacityEvent struct {
	kind capacityEventKind
	hold CapacityHold
}

// UseCapacityHoldEvents installs the notification hooks before the pacer serves.
// The pacer calls them in the order of the hold's changes, one call for each change.
// It calls extended when a report moves the deadline of a hold in effect.
// A report that moves the deadline before the hold takes effect calls no hook:
// started gives the moved deadline.
func (p *Pacer) UseCapacityHoldEvents(started, extended func(CapacityHold), ended func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity.started, p.capacity.extended, p.capacity.ended = started, extended, ended
}

func (p *Pacer) noteCapacityEvent(kind capacityEventKind) {
	event := capacityEvent{kind: kind}
	if kind != capacityEnded {
		event.hold = *p.capacity.hold
		event.hold.Cause = slices.Clone(event.hold.Cause)
	}
	p.capacity.events = append(p.capacity.events, event)
}

func (p *Pacer) deliverCapacityEvents() {
	p.mu.Lock()
	c := &p.capacity
	if c.delivering {
		p.mu.Unlock()
		return
	}
	c.delivering = true
	for len(c.events) > 0 {
		event := c.events[0]
		c.events = slices.Delete(c.events, 0, 1)
		var hook func()
		switch started, extended, ended := c.started, c.extended, c.ended; {
		case event.kind == capacityBegan && started != nil:
			hook = func() { started(event.hold) }
		case event.kind == capacityExtended && extended != nil:
			hook = func() { extended(event.hold) }
		case event.kind == capacityEnded && ended != nil:
			hook = ended
		}
		p.mu.Unlock()
		if hook != nil {
			hook()
		}
		p.mu.Lock()
	}
	c.delivering = false
	p.mu.Unlock()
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

// StopCapacityHold tells the pacer its daemon stops, and gives the hold in effect, if any.
// A hold's start or end after this call calls no hook.
func (p *Pacer) StopCapacityHold() (CapacityHold, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.capacity.started, p.capacity.extended, p.capacity.ended = nil, nil, nil
	if p.capacity.hold == nil || p.capacity.opening {
		return CapacityHold{}, false
	}
	hold := *p.capacity.hold
	hold.Cause = slices.Clone(hold.Cause)
	return hold, true
}

// ReportReceivedCapacityRefusal applies a receipt that the daemon has already
// authenticated and saved, with its original receipt time rather than a replay's time.
// A report that starts a hold arms the hold's end at once and does not wait for
// the admissions that began before it.
func (p *Pacer) ReportReceivedCapacityRefusal(report CapacityRefusal) {
	if p.limiter.Interval() == 0 || !RefusesCapacity(report.Status) {
		return
	}
	p.mu.Lock()
	arm := p.takeCapacityRefusal(report)
	p.mu.Unlock()
	if arm == nil {
		p.deliverCapacityEvents()
		return
	}
	arm()
	if p.capacity.admissions.TryLock() {
		p.openCapacityHold()
		return
	}
	go func() {
		p.capacity.admissions.Lock()
		p.openCapacityHold()
	}()
}

func (p *Pacer) openCapacityHold() {
	p.mu.Lock()
	c := &p.capacity
	c.opening = false
	p.noteCapacityEvent(capacityBegan)
	closing := c.closing
	var timer uint64
	if closing {
		c.closing = false
		p.timer++
		timer = p.timer
	}
	p.mu.Unlock()
	c.admissions.Unlock()
	p.deliverCapacityEvents()
	if closing {
		p.turn(timer)
	}
}

func (p *Pacer) takeCapacityRefusal(report CapacityRefusal) func() {
	c := &p.capacity
	now := p.now()
	oldest := now.Add(-capacityReceiptHistory)
	keep := sort.Search(len(c.refusals), func(i int) bool { return !c.refusals[i].At.Before(oldest) })
	c.refusals = slices.Delete(c.refusals, 0, keep)
	incoming := sort.Search(len(c.refusals), func(i int) bool { return c.refusals[i].At.After(report.At) })
	c.refusals = slices.Insert(c.refusals, incoming, report)
	cause := capacityCause(c.refusals, incoming)
	if len(cause) == 0 {
		return nil
	}
	until := cause[len(cause)-1].At.Add(capacityHoldTime)
	if !until.After(now) || c.hold != nil && !until.After(c.hold.Until) {
		return nil
	}
	starting := c.hold == nil
	since := now
	if !starting {
		since = c.hold.Since
	}
	c.hold = &CapacityHold{Since: since, Until: until, Cause: cause}
	if !starting {
		if !c.opening {
			p.noteCapacityEvent(capacityExtended)
		}
		return nil
	}
	c.opening = true
	p.held = false
	return p.schedule(until)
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
		if end >= incoming && end-first >= 1 && other >= first {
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
