// packages/envoy/internal/cipher/proxy/carried.go
// The watch of the calls this pod carries: one entry per grant that an open call depends on,
// which reads that grant once each watch interval on the proxy's own clock (Options.Clock) and
// checks every call of the grant against that one reading in memory (carryRefusal). A call depends
// on the grant its connection's password proves, and on the grant it is handled for when that is
// another grant of the connection's enrollment, so such a call is a member of two entries. A tunnel
// and a plain-HTTP request are calls too, which carry no value of their grant. While a grant cannot
// be read its calls go on, each until its own lost-contact limit (endLostContact).
// broker_airlock_carried_calls counts the open calls, and broker_airlock_carried_grants the
// entries.
package proxy

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

// NewCarriedCalls registers broker_airlock_carried_calls on r, the gauge Options.CarriedCalls
// takes: how many calls the airlock's proxy carries on this pod now.
func NewCarriedCalls(r *metrics.Registry) *metrics.Gauge {
	return r.NewGauge("broker_airlock_carried_calls",
		"Calls that the airlock's proxy carries on this pod now, each held to its grants by the watch until it ends: a WebSocket the proxy joined, a streamed answer, a long poll, every other call to a bound host while it runs, a tunnel to an unbound host, and a plain-HTTP request.")
}

// NewCarriedGrants registers broker_airlock_carried_grants on r, the gauge Options.CarriedGrants
// takes: how many grants the carried calls on this pod depend on now.
func NewCarriedGrants(r *metrics.Registry) *metrics.Gauge {
	return r.NewGauge("broker_airlock_carried_grants",
		"Grants that at least one call the airlock's proxy carries on this pod depends on now, each read once per watch interval for all of its calls. A call handled for another grant of its connection's enrollment depends on both grants and counts for each.")
}

// carriedCalls is the watch of every call this pod carries, by the grants the calls depend on.
// Each grant has one entry (grantWatch) while at least one open call depends on it: the first such
// call makes the entry, later calls join it, and the last call's end takes it out, with its timer
// and its gauge count. A call to a bound host joins before serveBound reads any of its body and
// leaves as serveBound returns, and a tunnel leaves once both of its ends are closed (watchCarried).
//
// seq orders the reads: each watch read's start takes the next number, and so does the answer of each
// read that admits a request (admit), so a reading applies to a call only when it began after the
// read that admitted the call had answered (dependence.reading, publishCarried). Such a reading is no
// older than what admitted the call; one that began before may be older, and would judge the call on
// a state its own request had read past.
type carriedCalls struct {
	// calls and grants are Options.CarriedCalls and Options.CarriedGrants, set at each join and
	// each leave.
	calls, grants *metrics.Gauge

	mu      sync.Mutex
	seq     uint64
	open    int
	watches map[string]*grantWatch
}

func newCarriedCalls(calls, grants *metrics.Gauge) *carriedCalls {
	return &carriedCalls{calls: calls, grants: grants, watches: map[string]*grantWatch{}}
}

// grantWatch is one grant's entry: the calls that depend on it, the timer of its next read, and
// the last reading it published. Its fields are read and written under carriedCalls.mu, but for
// grant, placeholder and operator, which are set when the entry is made and never after.
type grantWatch struct {
	// grant is the grant's id. placeholder is the placeholder its reads present: the one the call
	// that made the entry presented for this grant, its connection's password or the placeholder
	// it is handled by. Every placeholder of a grant is read as the same grant (AirlockConnection),
	// so the call that made the entry may end while the entry reads on with it. operator is the
	// person that call was admitted under, whose hold the read asks when the connection read
	// fails with no answer about the grant.
	grant, placeholder, operator string

	// members is every open call that depends on the grant. carrying is how many of them are
	// handled for this grant, whose names and values they carry: the read reads the grant's
	// values only while one is.
	members  map[*carriedCall]*dependence
	carrying int

	// heldUntil is the deadline of the last not-held answer for the grant's person, from a request
	// that joined or from a read, and zero for an answer with none (carryHold).
	heldUntil time.Time

	// timer is armed at due, the next moment of the entry's grid: one watch interval after the read
	// that admitted the entry's first call began, and each interval after it.
	timer clock.Timer
	due   time.Time
	// stop ends the context of the entry's reads, which a read in flight when the last call
	// leaves is ended by. closed is set at that leave: nothing arms the timer or publishes a
	// reading after it.
	stop   context.CancelFunc
	closed bool

	// latest is the last reading the entry published, nil before its first read.
	latest *grantReading
}

// admission is the read of a grant that admitted a request.
type admission struct {
	// began is when the read began, by the proxy's clock, with that clock's monotonic reading: a
	// step of the wall clock neither shortens nor lengthens what is counted from it.
	began time.Time
	// good is when the request's first read of the grant began, the one its hold and the grant's
	// release checks were asked with: a new read before the call opens (renewed) asks neither.
	good time.Time
	// answered is the read's number in carriedCalls.seq, taken once it had answered.
	answered uint64
	// heldUntil is the deadline of the not-held answer the request was admitted under, zero for none.
	heldUntil time.Time
}

// admit is the admission of a request by a read of its grant that began at began and has answered.
func (w *carriedCalls) admit(began time.Time) admission {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return admission{began: began, good: began, answered: w.seq}
}

// renewed is admitted, the admission of a request by placeholder's grant, or that of a new read of the
// grant where the first began a watch interval ago or longer. A request that waited that long on its
// hold, its values or its lookup has had no watch yet, so its grant can have ended meanwhile and the
// request would still leave. The error is that read's refusal of the grant, with how many entries it took
// out of the value cache. A read that says nothing about the grant leaves the first admission, as it
// leaves an open call (readCarried), and the watch reads the grant again as the call joins.
func (s *Server) renewed(ctx context.Context, admitted admission, placeholder string) (admission, int, error) {
	now := s.clock.Now()
	if now.Sub(admitted.began) < s.watch {
		return admitted, 0, nil
	}
	ctx, endRead := s.watchReads(ctx)
	defer endRead()
	if _, removed, err := s.readConnection(ctx, placeholder); err != nil {
		if s.carryRead(ctx, "connection", err) == nil {
			return admitted, 0, nil
		}
		return admission{}, removed, err
	}
	again := s.carried.admit(now)
	again.good, again.heldUntil = admitted.good, admitted.heldUntil
	return again, 0, nil
}

// carriedCall is one call the proxy carries: what its check reads (info, chosen), what its line
// names when the watch ends it (r, id, message), how it is ended (end), and its dependence on each
// grant. info and chosen are read and written under carriedCalls.mu, since the body of a
// call can settle its route and its slot after it has joined (settleCarried): the slot of a call
// whose body names it is "" until then, and no reading ends the call for it before. A call whose
// chosen names nothing, a tunnel or a plain-HTTP request, carries no value. presented is its
// dependence on the grant its connection's password proves, and handled on the grant it is
// handled for, which is presented itself when that is the same grant.
type carriedCall struct {
	info        connInfo
	chosen      pair
	r           *http.Request
	id, message string
	end         func(*cutCall)

	presented, handled *dependence
	// contact is the timer of the call's lost-contact limit (endLostContact).
	contact clock.Timer
	// cut is set once a reading or the limit ends the call, and left once the call has returned:
	// either way nothing ends it again.
	cut, left bool
}

// dependence is one call's dependence on one grant: the grant's entry, the number of the read that
// admitted the call by the grant (admission.answered), and when the last good reading of the grant
// that applies to the call began (publishCarried), which is admission.good until the watch has one.
type dependence struct {
	watch    *grantWatch
	admitted uint64
	good     time.Time
}

// contactEnds is when the call has been limit without a good reading of a grant it depends on.
func (c *carriedCall) contactEnds(limit time.Duration) time.Time {
	first := c.presented.good
	if c.handled.good.Before(first) {
		first = c.handled.good
	}
	return first.Add(limit)
}

// spends is whether the call carries a value of the grant that depends is on.
func (c *carriedCall) spends(depends *dependence) bool {
	return depends == c.handled && c.chosen.name != ""
}

// grantReading is one read of one grant, published to every call that depends on it and never
// written after. began is its number in the order of reads, and at when it began. A read of a grant
// whose values are read too publishes two: the first before the values are read, since that read can
// wait on an upstream, and an end of the grant must not wait with it.
type grantReading struct {
	began uint64
	at    time.Time
	// grant is what the connection read answered, the zero value when the read failed. live is whether
	// both it and the hold answered, and checked whether the grant's release checks have passed under
	// the live policy version, by this read or before it (valueCache.checkedUnder).
	grant         requests.AirlockConnection
	live, checked bool
	// heldUntil is the deadline of the person's not-held answer, zero for an answer with none, and nil
	// for a check that got no such answer.
	heldUntil *time.Time
	// decided is whether the reading decides every call that depends on the grant without the
	// call's own name and slot, and cut is the end it decides, nil for none: a connection read
	// that failed ends the calls on a refusal of the grant and otherwise leaves them to the hold
	// of the person they were admitted under; a read that answered ends them when the hold of the
	// grant's person does.
	decided bool
	cut     *cutCall
	// values is the grant's values, read for the calls handled for this grant; nil where the read
	// was not made, has not answered yet or failed, and valuesCut is a failed read's end of those
	// calls, nil for a read that did not happen.
	values    map[string]requests.AirlockSecret
	valuesCut *cutCall
}

// watchCarried holds one call the proxy carries to the grants it depends on, from now until the
// call ends, and answers the call, which its handler has leaveCarried let go. It is the whole
// of what holds such a call to its grants once it has started: no request is read on it again,
// and the idle limit bounds nothing on a call whose service keeps sending. presented is what the
// call's own request read of its connection's grant, and call.info.grant the grant it is handled
// for, whose placeholder is call.info.handledBy when that is another grant. admitted is the read of
// the first and carriedFor that of the second.
//
// The call joins the entry of each grant it depends on, and the first call of a grant makes that
// grant's entry, whose first read begins one watch interval after the read that admitted the call. A
// call is checked here against the readings that apply to it already, since a reading published
// between its admission and now did not check it, and then at each read of an entry it is a member of,
// so a call depending on two grants is checked at the reads of both, each against the latest reading
// of the other, and once more as serveBound settles what it carries the call for (settleCarried).
func (s *Server) watchCarried(presented requests.AirlockConnection, admitted, carriedFor admission, call *carriedCall) *carriedCall {
	now := s.clock.Now()
	info := call.info
	w := s.carried
	w.mu.Lock()
	call.presented = s.joinLocked(now, presented.GrantID, info.password, presented.Operator, admitted, call)
	call.handled = call.presented
	if info.handledBy != "" {
		call.handled = s.joinLocked(now, info.grant.GrantID, info.handledBy, info.grant.Operator, carriedFor, call)
	}
	if call.chosen.name != "" {
		call.handled.watch.carrying++
	}
	w.open++
	w.settleLocked()
	call.contact = s.clock.AfterFunc(call.contactEnds(s.contactLimit).Sub(now), func() { s.endLostContact(call) })
	chosen, ofPresented, ofHandled := call.chosen, call.presented.reading(), call.handled.reading()
	w.mu.Unlock()
	if why := s.carryRefusal(now, info, chosen, ofPresented, ofHandled); why != nil {
		s.cutCarried(call, why)
	}
	return call
}

// endLostContact ends call where no good reading of a grant it depends on has begun for
// contactLimit, and otherwise waits out what is left of the limit. It is the call's own timer and no
// step of the watch's reads, so a read that never returns cannot put it off.
func (s *Server) endLostContact(call *carriedCall) {
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	if call.cut || call.left {
		w.mu.Unlock()
		return
	}
	if left := call.contactEnds(s.contactLimit).Sub(now); left > 0 {
		call.contact.Reset(left)
		w.mu.Unlock()
		return
	}
	call.cut = true
	w.mu.Unlock()
	go s.endCarried(call, &cutCall{http.StatusServiceUnavailable, codeGrantUnreadable, contactLost})
}

// contactLost is what a command is told of a call its lost-contact limit ended.
const contactLost = "the broker could not read this call's grant for ten minutes, so it ended the call; make the call again"

// settleCarried gives a call under the watch the route and the slot that serveBound now carries it
// for, and answers why its grants no longer carry it for them, nil while they do. A reading
// published before now was checked without the slot the call's body names, so the call is checked
// here against the latest readings that apply to it, and ended where they refuse it, rather than at
// the next interval.
func (s *Server) settleCarried(call *carriedCall, route, slot string) *cutCall {
	// Read before the lock is taken, as publishCarried reads it.
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	call.info.route, call.chosen.slot = route, slot
	info, chosen := call.info, call.chosen
	presented, handled := call.presented.reading(), call.handled.reading()
	w.mu.Unlock()
	why := s.carryRefusal(now, info, chosen, presented, handled)
	if why != nil {
		s.cutCarried(call, why)
	}
	return why
}

// joinLocked makes call, admitted by a read of grantID, a member of the grant's entry, and makes the
// entry, its timer and the goroutine of its reads when the grant has none.
func (s *Server) joinLocked(now time.Time, grantID, placeholder, operator string, admitted admission, call *carriedCall) *dependence {
	w := s.carried
	g, ok := w.watches[grantID]
	if !ok {
		ctx, stop := context.WithCancel(context.Background())
		due := admitted.began.Add(s.watch)
		g = &grantWatch{
			grant:       grantID,
			placeholder: placeholder,
			operator:    operator,
			members:     map[*carriedCall]*dependence{},
			timer:       s.clock.NewTimer(due.Sub(now)),
			due:         due,
			stop:        stop,
		}
		w.watches[grantID] = g
		go s.watchGrant(ctx, g)
	}
	g.heldUntil = admitted.heldUntil
	d := &dependence{watch: g, admitted: admitted.answered, good: admitted.good}
	g.members[call] = d
	return d
}

// leaveCarried takes call out of each entry it is a member of, and stops its lost-contact timer. The
// last call of an entry takes the entry out: its timer is stopped and its context ended here, under
// the lock its reads publish under, so the entry reads nothing and arms nothing after.
func (s *Server) leaveCarried(call *carriedCall) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	call.left = true
	call.contact.Stop()
	if call.chosen.name != "" {
		call.handled.watch.carrying--
	}
	w.leaveLocked(call.presented.watch, call)
	if call.handled != call.presented {
		w.leaveLocked(call.handled.watch, call)
	}
	w.open--
	w.settleLocked()
}

func (w *carriedCalls) leaveLocked(g *grantWatch, call *carriedCall) {
	delete(g.members, call)
	if len(g.members) > 0 {
		return
	}
	g.closed = true
	g.timer.Stop()
	g.stop()
	delete(w.watches, g.grant)
}

// settleLocked sets both gauges to what the watch holds: the grants first, so a reader that saw
// the calls of a join or a leave reads the grants of the same one.
func (w *carriedCalls) settleLocked() {
	w.grants.Set(int64(len(w.watches)))
	w.calls.Set(int64(w.open))
}

// watchGrant is the goroutine of one entry's reads, until the entry's last call has left. At each
// firing of its timer it reads the grant once (readCarried), publishes what the read answers and
// checks each call that depends on the grant against it (publishCarried), and arms the timer again
// after the check. A read is made once per interval at most: the intervals that pass while a read
// runs, or while this goroutine is not scheduled, are read for once, at once (nextWatch).
func (s *Server) watchGrant(ctx context.Context, g *grantWatch) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.timer.C():
		}
		read, open := s.beginCarriedRead(g)
		if !open {
			return
		}
		s.readCarried(ctx, read, func(reading *grantReading) { s.publishCarried(g, reading) })
		if !s.armCarried(g) {
			return
		}
	}
}

// carriedRead is one read of a grant that starts now: its number, when it began, what it presents, and
// whether it reads the grant's values, which it does while a member is handled for the grant.
type carriedRead struct {
	began                 uint64
	at                    time.Time
	placeholder, operator string
	heldUntil             time.Time
	values                bool
}

// beginCarriedRead numbers the read of g that starts now, and answers false for an entry that has
// left.
func (s *Server) beginCarriedRead(g *grantWatch) (carriedRead, bool) {
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return carriedRead{}, false
	}
	w.seq++
	return carriedRead{began: w.seq, at: now, placeholder: g.placeholder, operator: g.operator, heldUntil: g.heldUntil, values: g.carrying > 0}, true
}

// armCarried arms g's timer for its next read, and answers false for an entry that has left.
func (s *Server) armCarried(g *grantWatch) bool {
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return false
	}
	g.due = nextWatch(g.due, now, s.watch)
	g.timer.ResetAt(g.due)
	return true
}

// readCarried is one read of a grant for the calls that depend on it, and it is the one
// authoritative read of the grant those calls get in its interval: the connection read every
// request makes for itself (AirlockConnection), the hold of the grant's person, and, when
// read.values is set, the grant's values (valuesFor), which answers from what this pod holds
// unless the live policy version has moved or a name has been reread, so it reads the grant again
// exactly when a policy change could have ended it - a retag, a raised tier, a narrowed
// requesters list - which the connection read never sees. It publishes what the first two say before
// it reads the values, and once more with the values.
//
// Any error of either read that is no refusal of the grant decides no end of a call, with the
// error logged where grantRefusal logs one, once for the read and not once for each call: a read
// that failed says nothing about the grant, and a database failover must cut no WebSocket and no
// stream the airlock carries. Which readings renew a call's lost-contact limit is publishCarried's
// to say. Nor is such a read any answer for a request: each request reads its grant for itself. A
// grant the connection read finds ended leaves this pod's value cache at once (endedRead), as it does
// at a request's read, by the generation the cache had made as this read began.
//
// The hold is read as a request reads it (holdRefusal) but for two things: any answer that holds
// the person ends the calls, a held answer the broker could not keep among them (hold.HeldUnkept),
// since that answer still says Dispatch holds them; and of the checks that decide nothing, one
// whose person's last not-held answer has passed its deadline (hold.DeadlinePassed) ends the calls
// too, 503 HOLD_UNCHECKABLE in fixed words, since that deadline is the bound the broker serves the
// person to and a call opened before it must not outlive it. Every other check that decides
// nothing - Dispatch refusing the broker's own account, an answer the broker can neither ask for
// nor read - leaves the calls to the checks after it, logged, as a read that failed does, until
// the deadline of the last not-held answer the entry knows (carryHold). The hold
// is asked whatever the connection read answers: of the operator that read names, and, when the
// read fails with no refusal of the grant, of operator, the person the entry's first call was
// admitted under. A read that fails so is the requests package's project check that cannot ask
// Dispatch, among others, and that is the outage in which only the hold's kept answer and its
// deadline still say whether the person may be served, so such a read must not skip them. Every
// grant of one enrollment acts for the enrollment's one person, so a call depending on two grants
// is held to that person's hold by either reading.
//
// The reads and the hold check run under a bound of their own, taken as the read starts
// (watchReads) from watch, the entry's context, which the end of the grant's last call ends: a
// store that stalls fails that one read with its ERROR line, and the next interval reads again.
func (s *Server) readCarried(watch context.Context, read carriedRead, publish func(*grantReading)) {
	ctx, endRead := s.watchReads(watch)
	defer endRead()
	reading := grantReading{began: read.began, at: read.at}
	// A grant the read finds ended leaves this pod's value cache at once, as it does at a
	// request's read (readConnection).
	grant, _, err := s.readConnection(ctx, read.placeholder)
	if err != nil {
		reading.decided = true
		if reading.cut = s.carryRead(ctx, "connection", err); reading.cut == nil {
			reading.heldUntil, reading.cut = s.carryHold(ctx, read.operator, read.heldUntil)
		}
		publish(&reading)
		return
	}
	reading.grant, reading.checked = grant, s.values.checkedUnder(grant.GrantID, s.grants.PolicyVersion())
	reading.heldUntil, reading.cut = s.carryHold(ctx, grant.Operator, read.heldUntil)
	reading.live, reading.decided = reading.heldUntil != nil, reading.cut != nil
	publish(&reading)
	if reading.decided || !read.values {
		return
	}
	valued := reading
	if valued.values, err = s.valuesFor(ctx, grant); err != nil {
		valued.valuesCut = s.carryRead(ctx, "values", err)
	}
	valued.checked = s.values.checkedUnder(grant.GrantID, s.grants.PolicyVersion())
	publish(&valued)
}

// watchReads is the context of one watch read of a grant: ctx, ended watchReadBound after now.
func (s *Server) watchReads(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, s.watchBound)
}

// publishCarried makes reading g's latest, checks each call that depends on g and was admitted before
// the read began against it and against the latest reading of the other grant it depends on, and ends
// each call the check refuses (cutCarried), each on a goroutine of its own, so a close that waits on
// its socket holds no other call's end. A good reading renews the lost-contact limit of those calls
// from the moment it began: one whose connection read and hold answered, and, for a call that carries
// a value of the grant, whose release checks stand under the live policy version. A value that
// cannot be read or minted makes no reading bad. An entry that has left publishes nothing.
func (s *Server) publishCarried(g *grantWatch, reading *grantReading) {
	// Read before the lock is taken, so that a clock that panics leaves no lock held.
	now := s.clock.Now()
	type check struct {
		call               *carriedCall
		info               connInfo
		chosen             pair
		presented, handled *grantReading
	}
	w := s.carried
	w.mu.Lock()
	if g.closed {
		w.mu.Unlock()
		return
	}
	g.latest = reading
	if reading.heldUntil != nil {
		g.heldUntil = *reading.heldUntil
	}
	checks := make([]check, 0, len(g.members))
	for call, depends := range g.members {
		if depends.admitted > reading.began || call.cut {
			continue
		}
		if reading.live && (reading.checked || !call.spends(depends)) {
			depends.good = reading.at
		}
		checks = append(checks, check{call, call.info, call.chosen, call.presented.reading(), call.handled.reading()})
	}
	w.mu.Unlock()

	for _, c := range checks {
		if why := s.carryRefusal(now, c.info, c.chosen, c.presented, c.handled); why != nil {
			go s.cutCarried(c.call, why)
		}
	}
}

// reading is the latest reading of the grant where it began after the read that admitted the call had
// answered, and nil where the grant has not been read since.
func (d *dependence) reading() *grantReading {
	if latest := d.watch.latest; latest != nil && latest.began > d.admitted {
		return latest
	}
	return nil
}

// nextWatch is the moment of the read after the one due at due, now that that read is done, on the grid
// of interval that due is on: due plus one interval, or, where the clock has passed that, the grid's last
// moment, for which the timer fires at once. A read that took its whole bound is so followed by the next
// one with no wait, and the intervals that passed while one ran are read for once and not one by one.
func nextWatch(due, now time.Time, interval time.Duration) time.Time {
	return due.Add(max(1, now.Sub(due)/interval) * interval)
}

// cutCarried ends call with why, once, however many of its checks refuse it.
func (s *Server) cutCarried(call *carriedCall, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	ended := call.cut || call.left
	call.cut = true
	w.mu.Unlock()
	if !ended {
		s.endCarried(call, why)
	}
}

// endCarried logs the line of a call that has been cut, and ends the call. The end can wait on the
// call's socket, until watchCloseBound closes that under it. It stops the call in both directions, so
// the handler it was carried in returns, and the call leaves its entries.
func (s *Server) endCarried(call *carriedCall, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	info, chosen := call.info, call.chosen
	w.mu.Unlock()
	s.log.Info(call.message, s.callFields(call.id, info.callFor(chosen), call.r, why.status, why.why)...)
	call.end(why)
}
