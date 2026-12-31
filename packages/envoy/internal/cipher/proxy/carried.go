// packages/envoy/internal/cipher/proxy/carried.go
// The watch of the calls this pod carries: one entry per grant that an open call depends on,
// which reads that grant once each watch interval on the proxy's own clock (Options.Clock) and
// checks every call of the grant against that one reading in memory (carryRefusal). A call depends
// on the grant its connection's password proves, and on the grant it is handled for when that is
// another grant of the connection's enrollment, so such a call is a member of two entries.
// broker_airlock_carried_calls counts the open calls, and broker_airlock_carried_grants the
// entries.
package proxy

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

// NewCarriedCalls registers broker_airlock_carried_calls on r, the gauge Options.CarriedCalls
// takes: how many calls the airlock's proxy carries on this pod now.
func NewCarriedCalls(r *metrics.Registry) *metrics.Gauge {
	return r.NewGauge("broker_airlock_carried_calls",
		"Calls to a bound host that the airlock's proxy carries on this pod now, each held to its grants by the watch until it ends: a WebSocket the proxy joined, a streamed answer, a long poll, and every other call while it runs.")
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
// and its gauge count. A call joins before serveBound reads any of its body and leaves as serveBound
// returns (watchCarried).
//
// seq orders the joins and the reads: each join and each read's start takes the next number, so a
// reading applies to a call only when the read began after the call joined (readingFor,
// publishCarried). The call's own request read its grant before the call joined (serveBound), so
// a reading that began after the join is no older than what admitted the call; one that began
// before it may be older, and would judge the call on a state its own request had read past.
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

	// members is every open call that depends on the grant. carrying is how many of them carry a
	// value of it, those handled for this grant and not unswapped (connInfo.unswapped): the read
	// reads the grant's values only while one does.
	members  map[*carriedCall]struct{}
	carrying int

	// timer is armed at due, a moment of the entry's grid: one watch interval after the entry was
	// made, and each interval after it.
	timer clock.Timer
	due   time.Time
	// stop ends the context of the entry's reads, which a read in flight when the last call
	// leaves is ended by. closed is set at that leave: nothing arms the timer or publishes a
	// reading after it.
	stop   context.CancelFunc
	closed bool

	// latest is the last reading the entry published, nil before its first read.
	latest *grantReading

	// known is the read of the grant that began last of those that answered: the entry's own reads, and the
	// one that each call's request made before the call joined.
	known *knownGrant
}

// grantReadStart is the start of one read of a grant: its number in the order of joins and reads
// (carriedCalls.seq), and its moment with no monotonic reading, so that its age counts the time that the
// machine sleeps.
type grantReadStart struct {
	seq uint64
	at  time.Time
}

// knownGrant is a read of a grant that answered, and the names it gave.
type knownGrant struct {
	grantReadStart
	names map[string]requests.AirlockGrantName
}

// carriedCall is one call the proxy carries: what its check reads (info, chosen), what its line
// names when the watch ends it (r, id, message), how it is ended (end), and the entries it is a
// member of. info and chosen are read and written under carriedCalls.mu, since the body of a
// call can settle its route and its slot after it has joined (settleCarried): the slot of a call
// whose body names it is "" until then, and no reading ends the call for it before. presented is
// the entry of the grant its connection's password proves, and handled the entry of the grant it is
// handled for, which is presented itself when that is the same grant.
type carriedCall struct {
	info        connInfo
	chosen      pair
	r           *http.Request
	id, message string
	end         func(*cutCall)

	presented, handled *grantWatch
	// joined is the call's number in the order of joins and reads (carriedCalls.seq). cut is set
	// once a reading ends the call, and left once the call has returned: either way no later
	// reading ends it again.
	joined    uint64
	cut, left bool
}

// grantReading is one read of one grant, published to every call that depends on it and never
// written after. began is its number in the order of joins and reads.
type grantReading struct {
	began uint64
	// grant is what the connection read answered, the zero value when the read failed.
	grant requests.AirlockConnection
	// known is what the entry knew as this reading was published (grantWatch.known), and nil for a reading that
	// no entry has published.
	known *knownGrant
	// kindUnread is set where the connection read failed because the member kind of the grant's person could be
	// neither asked for nor read from what the broker kept: the end of the calls once that has lasted
	// (answerEnds).
	kindUnread *cutCall
	// decided is whether the reading decides every call that depends on the grant without the
	// call's own name and slot, and cut is the end it decides, nil for none: a connection read
	// that failed ends the calls on a refusal of the grant and otherwise leaves them to the hold
	// of the person they were admitted under; a read that answered, or paused the grant
	// (pausedRead), ends them when the hold of the grant's person does, and is not decided.
	decided bool
	cut     *cutCall
	// values is the grant's values, read for the calls that carry one; nil where the read was not
	// made or failed, and valuesCut is a failed read's end of those calls, nil for a failure that
	// ends none (carryRead).
	values    map[string]requests.AirlockSecret
	valuesCut *cutCall
}

// watchCarried holds one call the proxy carries to the grants it depends on, from now until the
// call returns, and answers the call, which serveBound has leaveCarried let go. It is the whole
// of what holds such a call to its grants once it has started: no request is read on it again,
// and the idle limit bounds nothing on a call whose service keeps sending. presented is what the
// call's own request read of its connection's grant, and info.grant the grant it is handled for,
// whose placeholder is info.handledBy when that is another grant. message is the line a cut logs
// and end is how the call is ended: the cancel of its context, or the cut of a joined connection.
//
// The call joins the entry of each grant it depends on, and the first call of a grant makes that
// grant's entry, whose timer is armed one watch interval on. A call is checked at each read of an
// entry it is a member of that began after it joined, so a call depending on two grants is
// checked at the reads of both, each against the latest reading of the other, and once more as
// serveBound settles what it carries the call for (settleCarried).
func (s *Server) watchCarried(presented requests.AirlockConnection, info connInfo, r *http.Request, chosen pair, id, message string, end func(*cutCall)) *carriedCall {
	call := &carriedCall{info: info, chosen: chosen, r: r, id: id, message: message, end: end}
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	call.joined = w.seq
	call.presented = s.joinLocked(now, presented, info.password, info.ownRead, call)
	call.handled = call.presented
	if info.handledBy != "" {
		call.handled = s.joinLocked(now, info.grant, info.handledBy, info.handledRead, call)
	}
	if info.unswapped == "" {
		call.handled.carrying++
	}
	w.open++
	w.settleLocked()
	return call
}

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
	presented, handled := call.presented.readingFor(call), call.handled.readingFor(call)
	w.mu.Unlock()
	why := s.carryRefusal(now, info, chosen, presented, handled)
	if why != nil {
		s.cutCarried(call, why)
	}
	return why
}

// beginGrantRead is the start of a read of a grant that a request is about to make.
func (s *Server) beginGrantRead() grantReadStart {
	// Read before the lock is taken, as publishCarried reads it.
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return grantReadStart{w.seq, now.Round(0)}
}

// joinLocked makes call a member of the entry of grant, and makes the entry, its timer and the goroutine of
// its reads when the grant has none. read is the start of the read by which the call's own request got
// grant. The entry can have read the grant since, and then keeps what it knows.
func (s *Server) joinLocked(now time.Time, grant requests.AirlockConnection, placeholder string, read grantReadStart, call *carriedCall) *grantWatch {
	w := s.carried
	g, ok := w.watches[grant.GrantID]
	if !ok {
		ctx, stop := context.WithCancel(context.Background())
		g = &grantWatch{
			grant:       grant.GrantID,
			placeholder: placeholder,
			operator:    grant.Operator,
			members:     map[*carriedCall]struct{}{},
			timer:       s.clock.NewTimer(s.watch),
			due:         now.Add(s.watch),
			stop:        stop,
		}
		w.watches[grant.GrantID] = g
		go s.watchGrant(ctx, g)
	}
	if g.known == nil || read.seq > g.known.seq {
		g.known = &knownGrant{read, grant.Names}
	}
	g.members[call] = struct{}{}
	return g
}

// leaveCarried takes call out of each entry it is a member of. The last call of an entry takes the
// entry out: its timer is stopped and its context ended here, under the lock its reads publish
// under, so the entry reads nothing and arms nothing after.
func (s *Server) leaveCarried(call *carriedCall) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	call.left = true
	if call.info.unswapped == "" {
		call.handled.carrying--
	}
	w.leaveLocked(call.presented, call)
	if call.handled != call.presented {
		w.leaveLocked(call.handled, call)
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
// firing of its timer it reads the grant once (readCarried), publishes the reading and checks each
// call that depends on the grant against it (publishCarried), and arms the timer again at the
// first moment of its grid after the read's start. A moment that has passed by then fires at once,
// so a read that is slow, for whatever reason, hides an end of the grant no longer than it lasts.
// At most one read begins in each interval of the grid: the moments that pass while a read runs,
// or while this goroutine is not scheduled, are read for once.
func (s *Server) watchGrant(ctx context.Context, g *grantWatch) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.timer.C():
		}
		start, began, values, open := s.beginCarriedRead(g)
		if !open {
			return
		}
		reading := s.readCarried(ctx, g.placeholder, g.operator, values)
		reading.began = began
		if !s.publishCarried(g, reading, start) {
			return
		}
	}
}

// beginCarriedRead answers the moment the read of g starts at, its number, whether it reads the
// grant's values, which it does while a member carries one, and false for an entry that has left.
func (s *Server) beginCarriedRead(g *grantWatch) (start time.Time, began uint64, values, open bool) {
	// Read before the lock is taken, as publishCarried reads it.
	start = s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return start, 0, false, false
	}
	w.seq++
	return start, w.seq, g.carrying > 0, true
}

// readCarried is one read of a grant for the calls that depend on it, presenting placeholder, and
// it is the one authoritative read of the grant those calls get in its interval: the connection
// read every request makes for itself (AirlockConnection), the hold of the grant's person, and,
// when values is set, the grant's values (valuesFor), which answers from what this pod holds
// unless the live policy version has moved or a name has been reread, so it reads the grant again
// exactly when a policy change could have ended it - a retag, a raised tier, a narrowed
// requesters list - which the connection read never sees.
//
// Any error of either read that is no refusal of the grant decides no end of a call, with the
// error logged where grantRefusal logs one, once for the read and not once for each call: a read
// that failed says nothing about the grant, and a database failover must cut no WebSocket and no
// stream the airlock carries. Nor is such a read any answer for a request: each request reads its
// grant for itself.
//
// Reads that keep failing do end calls, before the last answer is ten minutes old (answerEnds): a call
// that carries a project's secret, since the project can have turned private, and every call while it is
// the member kind of the grant's person that cannot be read. A person whose kept kind may not be served
// ends the calls at once (carryRead). One failed read also ends a call whose name the last read that
// answered no longer gave (carryRefusal).
//
// A grant the connection read finds ended leaves this pod's value cache at once
// (endedRead), as it does at a request's read, by the generation the cache had made as this read
// began.
//
// The hold is read as a request reads it (holdRefusal) but for two things: any answer that holds
// the person ends the calls, a held answer the broker could not keep among them (hold.HeldUnkept),
// since that answer still says Dispatch holds them; and of the checks that decide nothing, one
// whose person's last not-held answer has passed its deadline (hold.DeadlinePassed) ends the calls
// too, 503 HOLD_UNCHECKABLE in fixed words, since that deadline is the bound the broker serves the
// person to and a call opened before it must not outlive it. Every other check that decides
// nothing - Dispatch refusing the broker's own account, an answer the broker can neither ask for
// nor read - leaves the calls to the checks after it, logged, as a read that failed does. The hold
// is asked whatever the connection read answers: of the operator that read names, and, when the
// read fails with no refusal of the grant, of operator, the person the entry's first call was
// admitted under. A read that fails so is the requests package's project check that cannot ask
// Dispatch, among others, and that is the outage in which only the hold's kept answer and its
// deadline still say whether the person may be served, so such a read must not skip them. Every
// grant of one enrollment acts for the enrollment's one person, so a call depending on two grants
// is held to that person's hold by either reading.
//
// A connection read paused by a requesters group with no fresh read (pausedRead) is the one failed
// read that is read on from: its refusal is logged as any other's and ends nothing, and the grant
// that comes with it is checked as a live read's is, its person's hold, its names and, when values
// is set, its values at their normal due reread (valuesFor). The pause comes from a name of a
// requester role, the one the connection read checks, and a fresh read that no longer lists the
// person for another name of the grant, one with no requester role, is a real end that only the
// values read finds: the values read answers it (requests' AirlockValues, whose end beats a pause)
// and so ends the calls, where stopping at the pause would carry them on. A values read that finds
// the grant paused too ends nothing (carryRead), and a request on the connection is still refused
// 503 by its own read.
//
// The reads and the hold check run under a bound of their own, taken as the read starts
// (grantReads) from watch, the entry's context, which the end of the grant's last call ends: a
// store that stalls fails that one read with its ERROR line, and the next read follows it at once.
func (s *Server) readCarried(watch context.Context, placeholder, operator string, values bool) *grantReading {
	ctx, endRead := s.grantReads(watch)
	defer endRead()
	reading := &grantReading{}
	// A grant the read finds ended leaves this pod's value cache at once, as it does at a
	// request's read (readConnection).
	grant, _, err := s.readConnection(ctx, placeholder)
	if err != nil {
		// A pause (pausedRead) is logged as every failed read is, ends nothing itself, and reads
		// on as a live grant does, so the values read below can end the calls.
		if reading.cut = s.carryRead(ctx, "connection", err); reading.cut != nil || !pausedRead(grant, err) {
			reading.decided = true
			if reading.cut == nil {
				reading.cut = s.carryHold(ctx, operator)
			}
			var uncheckable *projectaccess.MemberKindUncheckable
			if errors.As(err, &uncheckable) && !uncheckable.CallerEnded() {
				reading.kindUnread = &cutCall{http.StatusServiceUnavailable, projectaccess.UncheckableCode, uncheckable.Error()}
			}
			return reading
		}
	}
	reading.grant = grant
	if reading.cut = s.carryHold(ctx, grant.Operator); reading.cut != nil {
		reading.decided = true
		return reading
	}
	if values {
		if reading.values, err = s.valuesFor(ctx, grant); err != nil {
			reading.valuesCut = s.carryRead(ctx, "values", err)
		}
	}
	return reading
}

// pausedRead is whether a connection read that failed with err paused its grant rather than refused
// it: a requests.RequesterGroupUnread that came with the grant it read, as requests'
// AirlockConnection answers a pause.
func pausedRead(grant requests.AirlockConnection, err error) bool {
	var paused requests.RequesterGroupUnread
	return grant.GrantID != "" && errors.As(err, &paused)
}

// publishCarried makes reading g's latest, checks each call that depends on g and joined before
// the read began against it and against the latest reading of the other grant it depends on, ends
// each call the check refuses (cutCarried), each on a goroutine of its own, so a close that waits on
// its socket holds no other call's end, and arms g's timer at the grid's first moment after start,
// when the read began. It answers false for an entry that has left, which publishes nothing.
func (s *Server) publishCarried(g *grantWatch, reading *grantReading, start time.Time) bool {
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
		return false
	}
	if reading.grant.GrantID != "" && reading.began > g.known.seq {
		g.known = &knownGrant{grantReadStart{reading.began, start.Round(0)}, reading.grant.Names}
	}
	reading.known = g.known
	g.latest = reading
	checks := make([]check, 0, len(g.members))
	for call := range g.members {
		if call.joined > reading.began || call.cut {
			continue
		}
		checks = append(checks, check{call, call.info, call.chosen, call.presented.readingFor(call), call.handled.readingFor(call)})
	}
	w.mu.Unlock()

	for _, c := range checks {
		if why := s.carryRefusal(now, c.info, c.chosen, c.presented, c.handled); why != nil {
			go s.cutCarried(c.call, why)
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return false
	}
	// Counted from the read's start and not from now: a moment that passed while the read ran fires
	// at once, and the read it starts sees what this one was too early to see.
	g.due = nextWatch(g.due, start, s.watch)
	g.timer.ResetAt(g.due)
	return true
}

// projectUnread is what a call that carries a project's secret is ended with by answerEnds.
const projectUnread = "the broker could not check this secret's project for almost ten minutes; make the call again"

// keptReadMargin is how far a read can run past grantReadBound: the reads of what the broker kept about a
// person run outside that bound, for up to a second each.
const keptReadMargin = 2 * time.Second

// answerEnds is whether an answer asked for at at can be projectaccess.KeptProjectAnswerTTL old before the
// watch's next read has ended. at is zero where there is no such answer to grow old.
func (s *Server) answerEnds(now, at time.Time) bool {
	return !at.IsZero() && now.Add(s.watch+s.grantReadBound+keptReadMargin).Sub(at) >= projectaccess.KeptProjectAnswerTTL
}

// readingFor is g's latest reading where it began after call joined, and nil where g has not been
// read since.
func (g *grantWatch) readingFor(call *carriedCall) *grantReading {
	if g.latest == nil || g.latest.began < call.joined {
		return nil
	}
	return g.latest
}

// nextWatch is the first moment after start on the grid of interval that due is on: due plus one
// interval, or, where a read due at due started later than that, the grid's first moment after its
// start, so the interval it started in gets no other read.
func nextWatch(due, start time.Time, interval time.Duration) time.Time {
	next := due.Add(interval)
	if next.After(start) {
		return next
	}
	return due.Add((start.Sub(due)/interval + 1) * interval)
}

// cutCarried ends call with why, once, however many of its checks refuse it: it logs the call's line
// and ends it. The end can wait on the call's socket - crypto/tls gives the close_notify of a joined
// connection five seconds of its own. It stops the call in both directions, so the ServeHTTP it was
// carried in returns, and the call leaves its entries.
func (s *Server) cutCarried(call *carriedCall, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	ended := call.cut || call.left
	call.cut = true
	info, chosen := call.info, call.chosen
	w.mu.Unlock()
	if ended {
		return
	}
	s.log.Info(call.message, s.callFields(call.id, info.callFor(chosen), call.r, why.status, why.why)...)
	call.end(why)
}
