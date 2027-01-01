// packages/envoy/internal/cipher/proxy/carried.go
// The watch of the calls this pod carries: one entry per grant that an open call depends on,
// which reads that grant once each watch interval on the proxy's own clock (Options.Clock) and
// checks every call of the grant against that one reading in memory (carryRefusal). A call depends
// on the grant its connection's password proves, and on the grant it is handled for when that is
// another grant of the connection's enrollment, so such a call is a member of two entries. Where
// the values this pod holds for a grant are spent by their time alone, the watch checks the grant
// with no value read, which mints nothing (carriedValues): a value's next token is minted for the
// next request that needs it, and not for a call that carries one already.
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
// and its gauge count. A call joins as serveBound hands it to the service and leaves as serveBound
// returns (watchCarried).
//
// seq orders the joins and the reads: each join and each read's start takes the next number, a
// request's own read among them (connInfo.asked). A reading applies whole to a call only when the
// read began after the call joined (readingFor, checksLocked): it is then no older than what admitted
// the call. One that began before the join may be older, and would judge the call on a state its own
// request had read past. But where it began after the request's own read, no other read finds before the
// next interval what it found: such a reading applies to the call in what nothing takes back, the
// grant's end and the names the grant has left (grantReading.lasting).
type carriedCalls struct {
	// calls and grants are Options.CarriedCalls and Options.CarriedGrants, set at each join and
	// each leave.
	calls, grants *metrics.Gauge

	mu      sync.Mutex
	seq     uint64
	open    int
	watches map[string]*grantWatch
	// policies is each policy an open call is held under (follow.go).
	policies map[policyKey]*carriedPolicy
}

func newCarriedCalls(calls, grants *metrics.Gauge) *carriedCalls {
	return &carriedCalls{calls: calls, grants: grants, watches: map[string]*grantWatch{}, policies: map[policyKey]*carriedPolicy{}}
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
	members  map[*carriedCall]struct{}
	carrying int

	// timer is armed at due, the next moment of the entry's grid: one watch interval after the read that
	// found the grant live for the call that made the entry, and each interval after it.
	timer clock.Timer
	due   time.Time
	// stop ends the context of the entry's reads, which a read in flight when the last call
	// leaves is ended by. closed is set at that leave: nothing arms the timer or publishes a
	// reading after it.
	stop   context.CancelFunc
	closed bool

	// latest is the last reading the entry published, nil before its first read. found is what lasts of
	// the last read that said whether the grant lives (keepLocked), nil before the first.
	latest, found *grantReading
}

// carriedCall is one call the proxy carries: what its check reads (info, chosen), what its line
// names when the watch ends it (r, rec, message), how it is ended (end), and the entries it is a
// member of. presented is the entry of the grant its connection's password proves, and handled the
// entry of the grant it is handled for, which is presented itself when that is the same grant.
type carriedCall struct {
	info   connInfo
	chosen pair
	r      *http.Request
	// rec is the answer the call is carried in, nil for none, which notes why the watch ended it.
	rec     *answerWriter
	message string
	end     func(*cutCall)

	presented, handled *grantWatch
	// policy is the entry of the policy the call was last decided under.
	policy *carriedPolicy
	// joined is the call's number in the order of joins and reads (carriedCalls.seq), and asked the
	// number of its request's own read of the grant. cut is set once a reading ends the call, and left
	// once the call has returned: either way no later reading ends it again.
	asked, joined uint64
	cut, left     bool
	refused       *cutCall
}

// askRelease is how much a reading asks about the release of its grant, for the calls handled for it.
type askRelease int

const (
	// askNone asks nothing: no call is handled for the grant.
	askNone askRelease = iota
	// askAllowed asks whether a release is allowed now, which reads no value.
	askAllowed
	// askValues reads the grant's values, which a release that is allowed answers.
	askValues
)

// grantReading is one read of one grant, published to every call that depends on it and never
// written after. began is its number in the order of joins and reads, and at the moment it began.
type grantReading struct {
	began uint64
	at    time.Time
	// grant is what the connection read answered, the zero value when the read failed.
	grant requests.AirlockConnection
	// decided is whether the reading decides every call that depends on the grant without the
	// call's own name and slot, and cut is the end it decides, nil for none: a connection read
	// that failed ends the calls on a refusal of the grant and otherwise leaves them to the hold
	// of the person they were admitted under; a read that answered ends them when the hold of the
	// grant's person does.
	decided bool
	cut     *cutCall
	// released is whether the reading asked about the release of the grant and it was allowed.
	// releaseCut is the end a refusal of it decides for the calls handled for this grant, nil for a
	// release that was allowed, not asked about, or whose read did not happen. values is what a
	// reading of the values answered, nil for every other.
	released   bool
	releaseCut *cutCall
	values     map[string]requests.AirlockSecret
	// over is the end of the grant itself, by whichever read of the reading found it (grantOver), and nil
	// where none did. It is cut or releaseCut too, which also hold a refusal for now.
	over *cutCall
	// partial is whether the reading is what lasts of another (lasting).
	partial bool
}

// answered is whether the reading holds the grant as its connection read answered it, false for nil and
// for a partial one, by which no call is held under a policy.
func (r *grantReading) answered() bool { return r != nil && !r.decided && !r.partial }

// grantOver is whether err, the refusal of a grant by its connection read or its release checks, says that
// the grant is over, which nothing takes back: its row says so, or the connection read ended it. A grant
// refused for now, as one whose requester's group was not read, has the same code and words of its own. So
// has one that the release checks end: its row says so at the next read.
func grantOver(err error) bool {
	var ended *requests.EndedGrantError
	return errors.As(err, &ended) || err.Error() == requests.ErrGrantNotLive.Error()
}

// lasting is what of the reading holds for a call whose own request read the grant before this read
// began, though the call joined after: the grant's end, and the names the grant carried. A hold, a
// refusal for now or a value gone can have been taken back before the request asked for them itself.
func (r *grantReading) lasting() *grantReading {
	return &grantReading{began: r.began, at: r.at, grant: r.grant, decided: r.decided || r.over != nil, cut: r.over, over: r.over, partial: true}
}

// watchCarried holds one call the proxy carries to the grants it depends on, from now until the
// call returns, and answers the function that lets it go, which serveBound defers. It is the whole
// of what holds such a call to its grants once it has started: no request is read on it again,
// and the idle limit bounds nothing on a call whose service keeps sending. presented is what the
// call's own request read of its connection's grant, and info.grant the grant it is handled for,
// whose placeholder is info.handledBy when that is another grant. rec is the answer the call is
// carried in, message is the line a cut logs and end is how the call is ended: the cancel of its
// context, or the cut of a joined connection.
//
// The call joins the entry of each grant it depends on, and the first call of a grant makes that
// grant's entry, whose timer is armed one watch interval after the call's own read of its grant: its
// values can have taken longer since. A call is checked at each read of an
// entry it is a member of that began after it joined, so a call depending on two grants is
// checked at the reads of both, each against the latest reading of the other. A call that joins an entry
// can have waited for its values past a read of it: it is checked here against what lasts of that one
// (missedLocked), since the entry's next read can be a whole interval off.
func (s *Server) watchCarried(presented requests.AirlockConnection, info connInfo, r *http.Request, chosen pair, rec *answerWriter, message string, end func(*cutCall)) *carriedCall {
	decision := *info.decided
	info.decided = &decision
	loggedRequest := *r
	call := &carriedCall{info: info, chosen: chosen, r: &loggedRequest, rec: rec, message: message, end: end, asked: info.asked}
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	w.seq++
	call.joined = w.seq
	call.presented = s.joinLocked(info.read, presented.GrantID, info.password, presented.Operator, call)
	call.handled = call.presented
	if info.handledBy != "" {
		call.handled = s.joinLocked(info.read, info.grant.GrantID, info.handledBy, info.grant.Operator, call)
	}
	if info.unswapped == "" {
		call.handled.carrying++
	}
	w.open++
	call.policy = s.followLocked(now, info.decided.policy)
	call.policy.calls[call] = struct{}{}
	w.settleLocked()
	missed := call.missedLocked()
	w.mu.Unlock()
	s.cutRefused(now, missed)
	return call
}

// settleCarried publishes the route and slot that the request body helped choose.
func (s *Server) settleCarried(call *carriedCall, info connInfo, chosen pair) *cutCall {
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	call.info, call.chosen = info, chosen
	why := call.refused
	ends := false
	if why == nil {
		why = s.carryRefusal(now, info, chosen, call.presented.readingFor(call), call.handled.readingFor(call))
		if why != nil {
			ends = call.endLocked(why)
		}
	}
	w.mu.Unlock()
	if ends {
		s.closeCarried(call, why)
	}
	return why
}

// startCarriedAnswer checks for a cut before the response writer becomes active.
func (s *Server) startCarriedAnswer(call *carriedCall, command *commandSide) *cutCall {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if call.refused != nil {
		return call.refused
	}
	return command.start()
}

// releaseCarried leaves the response writer available for a retry only while the call has not been cut.
func (s *Server) releaseCarried(call *carriedCall, command *commandSide) *cutCall {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if call.refused != nil {
		return call.refused
	}
	command.release()
	w.leaveCallLocked(call)
	return nil
}

// number is the next number in the order of joins and reads.
func (w *carriedCalls) number() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return w.seq
}

// joinLocked makes call a member of grantID's entry, and makes the entry, its timer and the
// goroutine of its reads when the grant has none. live is a moment before the grant was last found live.
func (s *Server) joinLocked(live time.Time, grantID, placeholder, operator string, call *carriedCall) *grantWatch {
	w := s.carried
	g, ok := w.watches[grantID]
	if !ok {
		ctx, stop := context.WithCancel(context.Background())
		g = &grantWatch{
			grant:       grantID,
			placeholder: placeholder,
			operator:    operator,
			members:     map[*carriedCall]struct{}{},
			timer:       s.clock.NewTimerAt(live.Add(s.watch)),
			due:         live.Add(s.watch),
			stop:        stop,
		}
		w.watches[grantID] = g
		go s.watchGrant(ctx, g)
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
	w.leaveCallLocked(call)
}

func (w *carriedCalls) leaveCallLocked(call *carriedCall) {
	if call.left {
		return
	}
	call.left = true
	delete(call.policy.calls, call)
	w.unfollowLocked(call.policy)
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

// restWait is how long after a read of a grant's watch began the watch waits for the rest of it (readRest)
// before it arms its timer for the next one. It ends the wait and not the read. It is less than the watch
// interval, and a read that has taken longer already is not waited for at all, so neither a secret's
// provider nor a slow answer about the grant costs the watch its next read.
const restWait = 2 * time.Second

// watchGrant is the goroutine of one entry's reads, until the entry's last call has left. At each
// firing of its timer it reads the grant once: whether the grant lives, by its connection read, against
// which it checks each call that depends on the grant at once (checkLive), and then what the read asks
// besides, the hold, the release checks and the values, which can wait for a provider (startRest). That
// rest runs beside this goroutine, for one read of the grant at a time, and holds the next firing up
// until restWait after the read began at most. So a grant that ends is found at the first moment of the grid after its end, whatever
// a value is waiting for. An interval in which the rest of an earlier read still runs asks for no other
// rest. The timer is armed again at the next moment of the grid after the check (armWatch).
//
// Every answer counts, however late: a refusal ends the calls as it answers, and not at a later firing.
// A read is made once per interval at most: an interval that passes while a connection read runs, or
// while this goroutine is not scheduled, is not read for later, and the next read is at the grid's
// next moment.
func (s *Server) watchGrant(ctx context.Context, g *grantWatch) {
	// rest is closed once the rest of the read that last asked for it has been published, and nil before
	// the first.
	var rest chan struct{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.timer.C():
		}
		reading := s.readLive(ctx, g)
		if reading == nil {
			return
		}
		select {
		case <-rest:
			rest = nil
		default:
		}
		if rest == nil {
			rest = s.startRest(ctx, g, reading)
		}
		s.awaitRest(ctx, rest, reading.at.Add(restWait))
		if !s.armWatch(g, reading.at) {
			return
		}
	}
}

// readLive is the part of a read of g that says whether the grant lives, each call of the grant checked
// against it, and nil for an entry that has left.
func (s *Server) readLive(ctx context.Context, g *grantWatch) *grantReading {
	began, at, live := s.beginRead(g)
	if !live {
		return nil
	}
	reads, endReads := s.grantReads(ctx)
	defer endReads()
	reading := &grantReading{began: began, at: at}
	s.readGrantOf(reads, reading, g.placeholder)
	s.checkLive(g, reading)
	return reading
}

// startRest asks the rest of reading and publishes it, on a goroutine of its own under a bound of its
// own, and closes the channel it answers once that is over.
func (s *Server) startRest(ctx context.Context, g *grantWatch, reading *grantReading) chan struct{} {
	over := make(chan struct{})
	go func() {
		defer close(over)
		reads, endReads := s.grantReads(ctx)
		defer endReads()
		s.readRest(reads, reading, g.operator, s.carried.asks(g, askValues))
		s.publishCarried(g, reading)
	}()
	return over
}

// awaitRest waits for rest, until the moment until at most.
func (s *Server) awaitRest(ctx context.Context, rest chan struct{}, until time.Time) {
	waits, end := s.clock.WithDeadline(ctx, until)
	defer end()
	select {
	case <-rest:
	case <-waits.Done():
	}
}

// readGrant is one read of g (readCarried), published and checked (publishCarried), and false for an
// entry that has left. It asks release of the grant only while a member is handled for it.
func (s *Server) readGrant(ctx context.Context, g *grantWatch, release askRelease) bool {
	began, at, live := s.beginRead(g)
	if !live {
		return false
	}
	reading := s.readCarried(ctx, g.placeholder, g.operator, s.carried.asks(g, release))
	reading.began, reading.at = began, at
	return s.publishCarried(g, reading)
}

// beginRead is the number and the moment of a read of g that begins now, and false for an entry that
// has left.
func (s *Server) beginRead(g *grantWatch) (began uint64, at time.Time, live bool) {
	// Read before the lock is taken, so that a clock that panics leaves no lock held.
	at = s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return w.seq, at, !g.closed
}

// asks is release while a call is handled for g, and askNone while none is.
func (w *carriedCalls) asks(g *grantWatch, release askRelease) askRelease {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.carrying == 0 {
		return askNone
	}
	return release
}

// armWatch keeps one catch-up read when a slow connection read crossed a grid moment.
func (s *Server) armWatch(g *grantWatch, started time.Time) bool {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return false
	}
	// The next moment of the grid after now: a timer armed for a moment the clock has passed since
	// fires at once, and the next read then checks at that clock's time.
	g.due = nextWatch(g.due, started, s.watch)
	g.timer.ResetAt(g.due)
	return true
}

// readCarried is one read of a grant for the calls that depend on it, presenting placeholder, and
// it is the one authoritative read of the grant those calls get in its interval: the connection
// read every request makes for itself (AirlockConnection), the hold of the grant's person, and what
// release asks: the grant's values (carriedValues), which answers from what this pod holds unless the
// live policy version has moved or a name has been reread, so it reads the grant again exactly when
// a policy change could have ended it - a retag, a raised tier, a narrowed requesters list - which
// the connection read never sees; or the checks of that release alone, which a call open at a switch
// is decided by (follow.go).
// When only a value's age prompts the check, the watch runs the grant checks without minting.
//
// Any error of one of these reads that is no refusal of the grant decides no end of a call, with the
// error logged where grantRefusal logs one, once for the read and not once for each call: a read
// that failed says nothing about the grant, and a database failover must cut no WebSocket and no
// stream the airlock carries. Nor is such a read any answer for a request: each request reads its
// grant for itself. A grant the connection read finds ended leaves this pod's value cache at once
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
// is set, its values at their normal due reread or check (carriedValues). The pause comes from a
// name of a requester role, the one the connection read checks, and a fresh read that no longer
// lists the person for another name of the grant, one with no requester role, is a real end that
// only the values read finds: the values read answers it (requests' release checks, whose end
// beats a pause, run by AirlockValues and AirlockCheck alike) and so ends the calls, where stopping
// at the pause would carry them on. A values read that finds the grant paused too ends nothing
// (carryRead), and a request on the connection is still refused 503 by its own read.
//
// The reads and the hold check run under a bound of their own, taken as the read starts
// (grantReads) from watch, the entry's context, which the end of the grant's last call ends: a
// store that stalls fails that one read with its ERROR line, and the next interval reads again. A
// grant's own watch asks the two parts of it apart, each under a bound of its own (watchGrant).
func (s *Server) readCarried(watch context.Context, placeholder, operator string, release askRelease) *grantReading {
	ctx, endRead := s.grantReads(watch)
	defer endRead()
	reading := &grantReading{}
	s.readGrantOf(ctx, reading, placeholder)
	s.readRest(ctx, reading, operator, release)
	return reading
}

// readGrantOf is the first part of readCarried, the connection read, into reading. A grant it finds
// ended leaves this pod's value cache at once, as it does at a request's read (readConnection).
func (s *Server) readGrantOf(ctx context.Context, reading *grantReading, placeholder string) {
	grant, _, err := s.readConnection(ctx, placeholder)
	if err != nil {
		reading.decided, reading.cut = true, s.carryRead(ctx, "connection", err)
		if grantOver(err) {
			reading.over = reading.cut
		}
		var paused requests.RequesterGroupUnread
		if reading.cut != nil || grant.GrantID == "" || !errors.As(err, &paused) {
			return
		}
		// The pause leaves the grant in place. Its release can still observe another name ending.
		reading.decided = false
	}
	reading.grant = grant
}

// readRest is what readCarried asks after the connection read, into reading: nothing more where that
// read ended the grant's calls, the hold of operator alone where it failed, and otherwise the hold of the
// grant's person and what release asks.
func (s *Server) readRest(ctx context.Context, reading *grantReading, operator string, release askRelease) {
	if reading.cut != nil {
		return
	}
	if reading.decided {
		reading.cut = s.carryHold(ctx, operator)
		return
	}
	grant := reading.grant
	if reading.cut = s.carryHold(ctx, heldAs(grant)); reading.cut != nil {
		reading.decided = true
		return
	}
	read := "values"
	var err error
	switch release {
	case askNone:
		return
	case askAllowed:
		read = "release"
		_, err = s.grants.AirlockCheck(ctx, grant.GrantID)
	case askValues:
		reading.values, err = s.carriedValues(ctx, grant)
	}
	if err != nil {
		reading.releaseCut = s.carryRead(ctx, read, err)
		if grantOver(err) {
			reading.over = reading.releaseCut
		}
		return
	}
	reading.released = true
}

// callCheck is one call with the readings of the two grants it depends on that it is checked against.
type callCheck struct {
	call               *carriedCall
	presented, handled *grantReading
}

// checksLocked is each open call that depends on g, with what reading says of it and the latest reading
// of the other grant it depends on: the whole of reading for a call that joined before the read began, and
// what lasts of it for one that joined since but whose request had read the grant before.
func (g *grantWatch) checksLocked(reading *grantReading) []callCheck {
	lasting := reading.lasting()
	checks := make([]callCheck, 0, len(g.members))
	for call := range g.members {
		if call.asked > reading.began || call.cut {
			continue
		}
		says := reading
		if call.joined > reading.began {
			says = lasting
		}
		of := func(watch *grantWatch) *grantReading {
			if watch == g {
				return says
			}
			return watch.readingFor(call)
		}
		checks = append(checks, callCheck{call, of(call.presented), of(call.handled)})
	}
	return checks
}

// keepLocked keeps what lasts of reading for the calls that join after it (missedLocked). An end stands
// over whatever else was read, and a read that failed keeps nothing.
func (g *grantWatch) keepLocked(reading *grantReading) {
	found := reading.lasting()
	if found.cut != nil || !found.decided && (g.found == nil || g.found.began <= found.began) {
		g.found = found
	}
}

// missedLocked is call, as it joins, with what lasts of the reads of its grants that began after its own
// request's read. It is empty where there is none.
func (call *carriedCall) missedLocked() []callCheck {
	of := func(g *grantWatch) *grantReading {
		if g.found == nil || g.found.began < call.asked {
			return nil
		}
		return g.found
	}
	presented, handled := of(call.presented), of(call.handled)
	if presented == nil && handled == nil {
		return nil
	}
	return []callCheck{{call, presented, handled}}
}

// cutRefused ends each call its check refuses (carryRefusal, cutCarried), and answers the others.
func (s *Server) cutRefused(now time.Time, checks []callCheck) []callCheck {
	carried := checks[:0]
	for _, c := range checks {
		w := s.carried
		w.mu.Lock()
		why := s.carryRefusal(now, c.call.info, c.call.chosen, c.presented, c.handled)
		ends := why != nil && c.call.endLocked(why)
		w.mu.Unlock()
		if why != nil {
			if ends {
				s.closeCarried(c.call, why)
			}
			continue
		}
		carried = append(carried, c)
	}
	return carried
}

// supersededLocked is whether a reading of g that began after reading has been published, and so decides
// in its place. One that found the grant ended is never superseded: the later read can have answered before
// that end, and an end found late ends the grant's calls as it is found.
func (g *grantWatch) supersededLocked(reading *grantReading) bool {
	if reading.over != nil {
		return false
	}
	return g.latest != nil && g.latest.began > reading.began
}

// checkLive ends each call of g that reading refuses by what it has read so far. It does not publish
// reading, so the rest of an earlier read that still runs is not dropped for it, and it holds no call
// under another policy, since nothing here says that a release is allowed. A superseded reading decides
// nothing (supersededLocked).
func (s *Server) checkLive(g *grantWatch, reading *grantReading) {
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	if g.closed || g.supersededLocked(reading) {
		w.mu.Unlock()
		return
	}
	g.keepLocked(reading)
	checks := g.checksLocked(reading)
	w.mu.Unlock()
	s.cutRefused(now, checks)
}

// publishCarried makes reading g's latest, checks each call that depends on g against it
// (checksLocked) and against the latest reading of the other grant it depends on, and ends
// each call the check refuses (cutCarried). A call both of whose grants answered, whose handled grant
// may be released, and which the check carries, is held from then on under the policy it was so
// decided under (holdCallLocked), the older of the two where the policy moved between the reads. A
// reading whose release failed decides nothing of that, since the policy may refuse it. A superseded
// reading is dropped (supersededLocked). It answers false for an entry that has left, which publishes
// nothing.
func (s *Server) publishCarried(g *grantWatch, reading *grantReading) bool {
	// Read before the lock is taken, so that a clock that panics leaves no lock held.
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	if g.closed || g.supersededLocked(reading) {
		defer w.mu.Unlock()
		return !g.closed
	}
	g.latest = reading
	g.keepLocked(reading)
	checks := g.checksLocked(reading)
	w.mu.Unlock()
	carried := s.cutRefused(now, checks)

	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range carried {
		if !c.presented.answered() || !c.handled.answered() || c.call.info.decided.operation == nil ||
			(c.call.info.unswapped == "" && !c.handled.released) {
			continue
		}
		if policyKeyOf(c.presented.grant.Policy) == policyKeyOf(c.handled.grant.Policy) &&
			c.presented.grant.Policy.Head.ProfileGeneration >= c.call.policy.key.generation {
			s.holdCallLocked(c.call, c.presented)
		}
	}
	return !g.closed
}

// readingFor is g's latest reading where it began after call joined, and nil where g has not been
// read since.
func (g *grantWatch) readingFor(call *carriedCall) *grantReading {
	if g.latest == nil || g.latest.began < call.joined {
		return nil
	}
	return g.latest
}

// nextWatch is the first moment after now on the grid of interval that due is on: due plus one
// interval, or, where the clock has passed that, the grid's first moment after now, so an interval
// the clock passed while a read ran is read for at no other moment.
func nextWatch(due, now time.Time, interval time.Duration) time.Time {
	next := due.Add(interval)
	if next.After(now) {
		return next
	}
	return due.Add((now.Sub(due)/interval + 1) * interval)
}

// endLocked marks call as cut with why, and answers false where it was cut or has returned already.
// Its answer notes why here, before the end lets the handler write the answer's completion line.
func (call *carriedCall) endLocked(why *cutCall) bool {
	ends := !call.cut && !call.left
	call.cut = true
	if ends {
		call.refused = why
		call.rec.endedBy(why.code)
	}
	return ends
}

// closeCarried closes a call endLocked has just marked: it logs the call's line and ends it on a
// goroutine of its own, so a close that waits on its socket - crypto/tls gives the close_notify of a
// joined connection five seconds of its own - holds no other call's end. The end stops the call in
// both directions, so the ServeHTTP it was carried in returns, and the call leaves its entries.
func (s *Server) closeCarried(call *carriedCall, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	info, chosen := call.info, call.chosen
	w.mu.Unlock()
	go func() {
		s.log.Info(call.message, s.callFields(call.rec.ID(), info.callFor(chosen), call.r, why.status, why.why)...)
		call.end(why)
	}()
}
