package githubrate

import (
	"context"
	"time"
)

// PendingChargeLife is how long a CI repair request that may have been charged, with no answer
// that showed a rise of its own, counts against its installation's counter after its attempt
// ended. GitHub keeps two split counters for one installation, and a lost answer can leave the
// charge on a counter whose reset this process has not seen; GitHub's resets are at most an hour
// ahead, so every counter the request could have charged resets within an hour of it.
const PendingChargeLife = time.Hour

// observation is the strongest count GitHub's answers named for one counter of one installation at
// one exact reset (an epoch second): the highest valid used count seen at that reset, with its
// limit, and the newest time an answer named that count. An equal count refreshes at; a lower one
// never does. It lives until its own reset passes.
type observation struct {
	used, limit int
	reset, at   time.Time
}

func (o observation) window(resource string) Window {
	return Window{Resource: resource, Limit: o.limit, Used: o.used, Remaining: max(o.limit-o.used, 0), Reset: o.reset.UTC()}
}

// liveLocked drops key's observations whose reset has passed at now and answers the rest. The
// caller holds c.mu.
func (c *Counter) liveLocked(key window, now time.Time) []observation {
	live := c.live[key]
	kept := live[:0]
	for _, o := range live {
		if o.reset.After(now) {
			kept = append(kept, o)
		}
	}
	clear(live[len(kept):])
	if len(kept) == 0 {
		delete(c.live, key)
		return nil
	}
	c.live[key] = kept
	return kept
}

// liveAtLocked answers the used count of key's observation at reset's epoch second, false where
// none is live. The caller holds c.mu.
func (c *Counter) liveAtLocked(key window, reset, now time.Time) (int, bool) {
	for _, o := range c.liveLocked(key, now) {
		if o.reset.Unix() == reset.Unix() {
			return o.used, true
		}
	}
	return 0, false
}

// seeLocked takes one of GitHub's answers into key's observation at the answer's own reset: an
// answer with a limit and a reset still to come. The caller holds c.mu and applies the rule for an
// ordinary answer of 0 used, which adds nothing (observe), before it calls this.
func (c *Counter) seeLocked(key window, bucket Bucket, now time.Time) {
	if bucket.Limit <= 0 || bucket.Used < 0 || !bucket.Reset.After(now) {
		return
	}
	live := c.liveLocked(key, now)
	for i := range live {
		o := &live[i]
		if o.reset.Unix() != bucket.Reset.Unix() {
			continue
		}
		if bucket.Used >= o.used {
			o.used, o.limit, o.at = bucket.Used, bucket.Limit, now
		}
		return
	}
	c.sweepLocked(now)
	if c.live == nil {
		c.live = map[window][]observation{}
	}
	c.live[key] = append(c.live[key], observation{used: bucket.Used, limit: bucket.Limit, reset: bucket.Reset, at: now})
}

// sweepLocked drops, for every installation's counter, the observations whose reset has passed at
// now and the pending charges past PendingChargeLife, so a counter the process no longer reads, as
// of an installation GitHub replaced, keeps nothing past them. It runs when a new reset or a new
// charge enters. The caller holds c.mu.
func (c *Counter) sweepLocked(now time.Time) {
	for key := range c.live {
		c.liveLocked(key, now)
	}
	for key := range c.charges {
		c.chargesLocked(key, now)
	}
}

// strongestLocked answers installation's live observation of resource with the highest used count,
// on equal counts the one an answer named last, read at c.now(); false where none is live. The
// caller holds c.mu.
func (c *Counter) strongestLocked(installation, resource string) (observation, bool) {
	var best observation
	found := false
	for _, o := range c.liveLocked(window{installation: installation, counter: resource}, c.now()) {
		if !found || o.used > best.used || o.used == best.used && o.at.After(best.at) {
			best, found = o, true
		}
	}
	return best, found
}

type ticketState int

const (
	ticketOpen ticketState = iota
	ticketPending
	ticketDone
)

// Ticket is the charge the CI repair holds against one installation's counter for one wire
// attempt Counter.Admit admitted: open while the attempt has not ended, pending once it may have
// been charged with no answer that showed a rise of its own, until PendingChargeLife after it
// ended, and done once an answer showed its rise or the attempt was not sent. Its state lives
// under the Counter's lock, and every completion after the first changes nothing.
type Ticket struct {
	counter *Counter
	key     window
	state   ticketState
	ended   time.Time
}

// End completes a ticket the Counter's count of the attempt's answer did not: an attempt that was
// sent stays charged as pending, and one that was not sent is released. It is what the attempt's
// end does after the transport ran it.
func (t *Ticket) End(sent bool) {
	if t == nil || t.counter == nil {
		return
	}
	c := t.counter
	c.mu.Lock()
	defer c.mu.Unlock()
	state := ticketDone
	if sent {
		state = ticketPending
	}
	c.completeLocked(t, state, c.now())
}

// completeLocked moves an open ticket to state at now; a completed ticket stays as it is. The
// caller holds c.mu.
func (c *Counter) completeLocked(t *Ticket, state ticketState, now time.Time) {
	if t.state != ticketOpen {
		return
	}
	t.state, t.ended = state, mutantEnd(c, t.key, now, false)
	if state == ticketDone {
		c.forgetLocked(t)
	}
}

func (c *Counter) forgetLocked(t *Ticket) {
	delete(c.charges[t.key], t)
	if len(c.charges[t.key]) == 0 {
		delete(c.charges, t.key)
	}
}

// chargesLocked answers key's open charges and its pending ones within PendingChargeLife of their
// attempt's end at now, and forgets the pending ones past it. The caller holds c.mu.
func (c *Counter) chargesLocked(key window, now time.Time) int64 {
	var n int64
	for t := range c.charges[key] {
		if t.state == ticketPending && !now.Before(t.ended.Add(PendingChargeLife)) {
			t.state = ticketDone
			c.forgetLocked(t)
			continue
		}
		n++
	}
	return n
}

func mutantEnd(c *Counter, key window, now time.Time, latest bool) time.Time {
	var at time.Time
	for _, o := range c.liveLocked(key, now) {
		if at.IsZero() || latest && o.reset.After(at) || !latest && o.reset.Before(at) {
			at = o.reset
		}
	}
	if at.IsZero() {
		return now
	}
	return at.Add(-PendingChargeLife)
}

type repairTicketKey struct{}

// WithRepairTicket puts the CI repair's ticket for one wire attempt on the attempt's request
// context, so the Counter settles it in the step that records the attempt's answer.
func WithRepairTicket(ctx context.Context, t *Ticket) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, repairTicketKey{}, t)
}

func repairTicketOf(ctx context.Context) *Ticket {
	t, _ := ctx.Value(repairTicketKey{}).(*Ticket)
	return t
}

// settleLocked completes the ticket of an attempt whose answer the Counter counted: an answer of
// the ticket's installation and counter whose used count rose above the observation its reset held
// before it pays for the attempt, and any other answer moves the ticket to pending. The caller
// holds c.mu and has recorded the answer.
func (c *Counter) settleLocked(t *Ticket, key window, rose bool, now time.Time) {
	if t.counter != c {
		return
	}
	if rose && t.key == key {
		c.completeLocked(t, ticketDone, now)
	} else {
		c.completeLocked(t, ticketPending, now)
	}
	if c.settled != nil {
		c.settled()
	}
}

// AdmitVerdict is Counter.Admit's answer for one attempt.
type AdmitVerdict int

const (
	// Admitted: the attempt holds an open charge, its Ticket.
	Admitted AdmitVerdict = iota
	// NeedProbe: no observation of the counter is live, or, before a reading of GitHub's counts, no
	// answer named the strongest count within the freshness asked for.
	NeedProbe
	// Stale: after a reading of GitHub's counts, no answer named the strongest count within the
	// freshness asked for, as when the reading named another reset.
	Stale
	// AtCeiling: the strongest count and the repair's charges already reach the ceiling.
	AtCeiling
)

// AdmitResult is Counter.Admit's verdict with the strongest live count it judged, as a Window (the
// zero Window where none is live), when an answer last named that count (Named), and the repair's
// open and pending charges of the counter it added to it (Charges).
type AdmitResult struct {
	Verdict AdmitVerdict
	Window  Window
	Named   time.Time
	Charges int64
}

// Admit admits one wire attempt of the CI repair against installation's counter of resource,
// under the Counter's lock and on its clock. It takes the live observation with the highest used
// count. Where none is live, or, before a reading (probed false), no answer named that count within
// freshFor, it answers NeedProbe; after a reading (probed true), the same age answers Stale. Where
// that count and the repair's open and pending charges of the counter, before this attempt,
// already reach ceiling(window), it answers AtCeiling. Otherwise it opens one charge for the
// attempt and answers its Ticket. An answer the Counter records before Admit reads the count is in
// the count, and an attempt Admit admits is charged before the lock is released.
func (c *Counter) Admit(installation, resource string, ceiling func(Window) int, freshFor time.Duration, probed bool) (*Ticket, AdmitResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.admitLocked(installation, resource, ceiling, freshFor, probed)
}

func (c *Counter) admitLocked(installation, resource string, ceiling func(Window) int, freshFor time.Duration, probed bool) (*Ticket, AdmitResult) {
	now := c.now()
	key := window{installation: installation, counter: resource}
	strongest, ok := c.strongestLocked(installation, resource)
	if !ok {
		return nil, AdmitResult{Verdict: NeedProbe}
	}
	result := AdmitResult{Window: strongest.window(resource), Named: strongest.at, Charges: c.chargesLocked(key, now)}
	if now.Sub(strongest.at) >= freshFor {
		result.Verdict = NeedProbe
		if probed {
			result.Verdict = Stale
		}
		return nil, result
	}
	if int64(strongest.used)+result.Charges >= int64(ceiling(result.Window)) {
		result.Verdict = AtCeiling
		return nil, result
	}
	c.sweepLocked(now)
	t := &Ticket{counter: c, key: key}
	if c.charges == nil {
		c.charges = map[window]map[*Ticket]struct{}{}
	}
	if c.charges[key] == nil {
		c.charges[key] = map[*Ticket]struct{}{}
	}
	c.charges[key][t] = struct{}{}
	result.Verdict = Admitted
	return t, result
}

// RepairCount answers, on the Counter's clock and without charging anything, installation's live
// observation of resource with the highest used count and the CI repair's open and pending charges
// of that counter: the sum Admit compares with its ceiling. ok is false where no observation of the
// counter is live.
func (c *Counter) RepairCount(installation, resource string) (w Window, charges int64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	charges = c.chargesLocked(window{installation: installation, counter: resource}, c.now())
	strongest, ok := c.strongestLocked(installation, resource)
	if !ok {
		return Window{}, charges, false
	}
	return strongest.window(resource), charges, true
}
