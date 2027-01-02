// packages/envoy/internal/cipher/proxy/carried.go
// The watch of what this pod carries: one entry per grant that an open call depends on, as the
// call's enrollment holds it. An entry reads its grant once each watch interval on the proxy's own
// clock (Options.Clock), and holds every one of its calls to that one reading in memory
// (carryRefusal). A call is a call to a bound
// host, a tunnel or a plain forward. It depends on the grant its password proves, and on the grant
// it is handled for when that is another grant of the connection's enrollment, so such a call is a
// member of two entries. Where the values this pod holds for a grant are spent by their time alone,
// the watch checks the grant with no value read, which mints nothing (carriedValues): a value's next
// token is minted for the next request that needs it, and not for a call that carries one already.
// broker_airlock_carried_calls counts the open calls, and broker_airlock_carried_grants the entries.
package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The times of a carried call. No request is read on it again once it has started, so they are the
// whole of what ends it with its grant. While the database answers, a call is over at most
// watchInterval + watchReadBound + closeBound after the end of its grant has committed: eight
// seconds, which leaves a loss of access two of its ten to reach the broker. The time a request took
// between its own check and its leaving adds nothing to them (joinLocked, lastLookAfter).
const (
	// watchReadBound is how long a reading's connection read and its question on the hold may take,
	// on the proxy's own clock as the hold's own times are. It is shorter than watchInterval, so the
	// readings of a grant do not pile up on a database that stalls, and long enough for the hold to
	// ask Dispatch and then read its kept answer.
	watchReadBound = 3 * time.Second
	// lastLookAfter is how long ago the newest check of a grant may have begun when a request leaves
	// by it: an older one is made again first (lastLook). It is no longer than watchInterval, so
	// that a request which leaves without a look has its grant's next reading in time (joinLocked).
	lastLookAfter = watchInterval
	// closeBound is how long a connection may take to close once its call has been cut. crypto/tls
	// gives its closing message five seconds, which a command that reads nothing would use up.
	closeBound = closeWithin
	// lostContact is how long a call goes on after the start of its last good reading. A reading that
	// fails ends nothing, so that a database failover cuts no stream; but a call whose grant nobody
	// can read must not run without end. With closeBound it makes ten minutes.
	lostContact = 10*time.Minute - closeBound
)

// watchInterval is the longest time from the start of one reading of a grant to the next, whatever
// became of it: an end that commits just after a reading has read the grant waits this long. Each
// reading costs the database the reads of one request, so a shorter interval costs every pod
// more of them for each grant it carries a call of. scripts/revocation-check.sh reads this line.
const watchInterval = 4 * time.Second

// NewCarriedCalls registers broker_airlock_carried_calls on r, the gauge Options.CarriedCalls
// takes: how many calls the airlock's proxy carries on this pod now.
func NewCarriedCalls(r *metrics.Registry) *metrics.Gauge {
	return r.NewGauge("broker_airlock_carried_calls",
		"Calls that the airlock's proxy carries on this pod now, each held to its grants by the watch until it ends: every call to a bound host while it runs, among them a WebSocket the proxy joined, a streamed answer and a long poll, and every tunnel and plain forward to a host no grant binds.")
}

// NewCarriedGrants registers broker_airlock_carried_grants on r, the gauge Options.CarriedGrants
// takes: how many grants the carried calls on this pod depend on now.
func NewCarriedGrants(r *metrics.Registry) *metrics.Gauge {
	return r.NewGauge("broker_airlock_carried_grants",
		"Grants that at least one call the airlock's proxy carries on this pod depends on now, each read once per watch interval for all of its calls. A call handled for another grant of its connection's enrollment depends on both grants and counts for each.")
}

// carriedCalls is the watch of every call this pod carries, by the grants the calls depend on.
// A grant has one entry (grantWatch) for each enrollment whose open calls depend on it (watchKey):
// the first such call makes the entry, later calls join it, and the last call's end takes it out,
// with its timer and its gauge count.
//
// seq orders the joins and the readings: each join and each reading's start takes the next number,
// so a reading after the join applies in full. Between admission and joining, a reading can
// still show an ended grant or a name withheld under the same policy.
//
// No clock is read and no connection is closed under mu, but timers are armed under it.
type carriedCalls struct {
	// calls and grants are Options.CarriedCalls and Options.CarriedGrants, set at each join and
	// each leave.
	calls, grants *metrics.Gauge

	mu       sync.Mutex
	seq      uint64
	open     int
	watches  map[watchKey]*grantWatch
	policies map[policyKey]*carriedPolicy
}

func newCarriedCalls(calls, grants *metrics.Gauge) *carriedCalls {
	return &carriedCalls{calls: calls, grants: grants, watches: map[watchKey]*grantWatch{}, policies: map[policyKey]*carriedPolicy{}}
}

// watchKey is a grant as one enrollment holds it. The placeholders that an enrollment was given for
// a grant end together, but not with those of the next one: the end of a Google account deletes its
// sessions' placeholders, and the grant moves to the same session once that enrolls anew. An entry
// for both would let a call from before the end go on behind the new placeholder, or end a new call
// with the old one.
type watchKey struct{ grant, enrollment string }

// grantWatch is one grant's entry: the calls that depend on it, the timer of its next reading, and
// the newest answer of each part of its readings. Its fields are read and written under
// carriedCalls.mu, but for grant, enrollment and placeholder, which are set when the entry is made
// and never after.
type grantWatch struct {
	// grant is the grant's id, and enrollment the one that held it for the calls. placeholder is the
	// placeholder its reads present: the one the call that made the entry presented for this grant,
	// its password or the placeholder it is handled by. It opens the grant for as long as every
	// other one of that enrollment does (watchKey), so the call that made the entry may end while the
	// entry reads on with it.
	grant, enrollment, placeholder string
	hold                           holdSubject

	// members is every open call that depends on the grant. carrying is how many of them carry a
	// value of it, those handled for this grant that take one (connInfo.takesValue): a reading reads
	// the grant's values only while one does.
	members  map[*carriedCall]struct{}
	carrying int

	// timer is armed at due, a moment of the entry's grid: one watch interval after the last one, or
	// earlier where a call joined whose own check began before the last reading did (joinLocked). The
	// grid goes on from there.
	timer clock.Timer
	due   time.Time
	// stop ends the context of the entry's reads, which a read in flight when the last call leaves
	// is ended by. closed is set at that leave: nothing arms the timer or publishes an answer after
	// it.
	stop   context.CancelFunc
	closed bool

	// connection and values are the newest answers of the two parts that a later check of a call
	// reads (carryRefusal), nil before the first one. A part that refuses the grant, and the hold,
	// leave nothing here: they end the calls at once (refuseCalls). readingValues is whether a read
	// of the values runs.
	connection    *connectionAnswer
	values        *valuesAnswer
	readingValues bool
	ended         *readRefusal
}

// reading is one moment of an entry's grid, or the look of one request before it leaves
// (lastLook): its number in the order of joins and readings, and when it started.
type reading struct {
	began uint64
	start time.Time
}

// connectionAnswer is what the connection read of one reading answered: the grant as it is, paused
// (pausedRead) or not.
type connectionAnswer struct {
	reading
	grant requests.AirlockConnection
}

type holdSubject struct {
	person string
	policy policyKey
}

func holdSubjectOf(grant requests.AirlockConnection) holdSubject {
	return holdSubject{person: heldAs(grant), policy: policyKeyOf(grant.Policy)}
}

// valuesAnswer is the grant's values as one reading read them.
type valuesAnswer struct {
	reading
	secrets map[string]requests.AirlockSecret
}

// admission is when each check that let a request in began: the read of the grant its password
// proves, the read of the grant it is handled for, which is the same one where that is the same
// grant, and the question on the hold.
type admission struct{ presented, handled, hold time.Time }

// carriedCall is one call the proxy carries: what its checks read (info, chosen, channel), what its
// line names when the watch ends it (r, id, message), how it is ended (end), and the entries it is a
// member of. Its fields are read and written under carriedCalls.mu but for r, id, message, end and
// admitted, which never change.
type carriedCall struct {
	// info and chosen are what the call is handled for. The body of a call can settle its route and
	// its slot after it has joined (settleCarried): the slot of a call whose body names it is ""
	// until then, and no reading ends the call for it before.
	info   connInfo
	chosen pair
	// channel is the Slack channel of a limited name's post once the call has settled, and "" for
	// every other call.
	channel string
	// leaving is whether the request may have left for its service (settleCarried): what ends the
	// call from then on must not tell the command to send it again.
	leaving     bool
	r           *http.Request
	id, message string
	end         func(*cutCall)

	// presented is the entry of the grant its password proves, and handled the entry of the grant it
	// is handled for, which is presented itself when that is the same grant.
	presented, handled *grantWatch
	admitted           admission
	policy             *carriedPolicy
	unread             *unreadCall
	rec                *answerWriter
	// joined is the call's number in the order of joins and readings (carriedCalls.seq).
	joined uint64
	// lost fires when contact with the call's grants has been lost for too long (loseContact), on
	// its own and not by any reading, so a reading that is stuck holds it up no longer.
	lost clock.Timer
	// why is what ended the call, nil while nothing has: it is ended once, however many checks
	// refuse it. left is set once the call has returned.
	why  *cutCall
	left bool
}

// watchCarried holds one call the proxy carries to the grants it depends on, from now until the
// call returns, and answers the call, which its handler has leaveCarried let go. presented is what
// the call's own request read of the grant its password proves, and info.grant the grant it is
// handled for, whose placeholder is info.handledBy when that is another grant. admitted is when
// those reads began. message is the line a cut logs and end is how the call is ended: the cancel of
// its context, or the cut of a joined connection.
//
// The call joins the entry of each grant it depends on, and the first call of a grant makes that
// grant's entry. The call is ended
//
//   - at the first reading of either grant that began after it joined and no longer carries it
//     (watchGrant), or as its request is about to leave (settleCarried); and
//   - lostContact after the start of the last good reading of either grant (loseContact).
func (s *Server) watchCarried(presented requests.AirlockConnection, admitted admission, info connInfo, r *http.Request, chosen pair, id, message string, end func(*cutCall)) *carriedCall {
	if info.decided != nil {
		decided := *info.decided
		info.decided = &decided
	}
	call := &carriedCall{info: info, chosen: chosen, admitted: admitted, r: r, id: id, message: message, end: end, rec: info.answer}
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	call.joined = w.seq
	call.presented = s.joinLocked(now, admitted.presented, presented, info.password, call)
	call.handled = call.presented
	if info.handledBy != "" {
		call.handled = s.joinLocked(now, admitted.handled, info.grant, info.handledBy, call)
	}
	if info.takesValue() {
		call.handled.carrying++
	}
	call.lost = s.clock.AfterFunc(call.lastGood().Add(s.lostContact).Sub(now), func() { s.loseContact(call) })
	if info.decided != nil {
		call.policy = s.followLocked(admitted.presented, info.decided.policy)
		call.policy.calls[call] = struct{}{}
	}
	w.open++
	w.settleLocked()
	s.checkJoined(now, call)
	return call
}

// joinLocked makes call a member of the entry of grant as its enrollment holds it, and makes the
// entry, its timer and the goroutine of its readings when there is none. checked is when the call's
// own check of the grant began.
//
// checkJoined applies a confirmed grant end that followed checked. The next watch reading starts
// at most one watch interval after checked. An older check moves nothing because the request
// must be checked again before it leaves (lastLook). One join brings one reading forward at most.
func (s *Server) joinLocked(now, checked time.Time, grant requests.AirlockConnection, placeholder string, call *carriedCall) *grantWatch {
	w := s.carried
	key := watchKey{grant: grant.GrantID, enrollment: grant.EnrollmentID}
	g, ok := w.watches[key]
	if !ok {
		ctx, stop := context.WithCancel(context.Background())
		g = &grantWatch{
			grant:       key.grant,
			enrollment:  key.enrollment,
			placeholder: placeholder,
			hold:        holdSubjectOf(grant),
			members:     map[*carriedCall]struct{}{},
			timer:       s.clock.NewTimer(s.watch),
			due:         now.Add(s.watch),
			stop:        stop,
		}
		w.watches[key] = g
		go s.watchGrant(ctx, g)
	}
	if first := checked.Add(s.watch); first.Before(g.due) && !first.Before(now) {
		g.due = first
		g.timer.ResetAt(first)
	}
	g.members[call] = struct{}{}
	return g
}

// leaveCarried takes call out of each entry it is a member of. The last call of an entry takes the
// entry out: its timer is stopped and its context ended here, under the lock its answers are
// published under, so the entry reads nothing and arms nothing after.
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
	call.lost.Stop()
	if p := call.policy; p != nil {
		delete(p.calls, call)
		w.unfollowLocked(p)
	}
	if call.info.takesValue() {
		call.handled.carrying--
	}
	w.leaveLocked(call.presented, call)
	if call.handled != call.presented {
		w.leaveLocked(call.handled, call)
	}
	w.open--
	w.settleLocked()
}

// checkJoined applies durable observations made while the request waited to join.
func (s *Server) checkJoined(now time.Time, call *carriedCall) {
	for _, g := range []*grantWatch{call.presented, call.handled} {
		if g.ended != nil && call.readBefore(g, g.ended.reading) {
			s.cutLocked(g, call, &g.ended.cut)
			return
		}
	}
	s.cutLocked(call.handled, call, carryRefusal(now, call))
}

// readBefore reports whether a reading followed the request's own check of g.
func (call *carriedCall) readBefore(g *grantWatch, read reading) bool {
	asked := call.info.asked
	if g != call.presented {
		asked = call.info.handledAsked
	}
	if asked == 0 {
		asked = call.joined
	}
	return asked < read.began
}

func (s *Server) arrived(conn *cutConn) {
	s.carried.mu.Lock()
	defer s.carried.mu.Unlock()
	conn.requests++
}

// returned takes a request that has returned off both counts of conn in one step: between the two,
// closeLeft would take a call that was cut for another request and leave the connection open. call is
// the request in the watch, nil where it never joined.
func (s *Server) returned(conn *cutConn, call *carriedCall) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	conn.requests--
	if call != nil && call.why != nil {
		conn.ended--
	}
}

func (w *carriedCalls) leaveLocked(g *grantWatch, call *carriedCall) {
	delete(g.members, call)
	if len(g.members) > 0 {
		return
	}
	g.closed = true
	g.timer.Stop()
	g.stop()
	delete(w.watches, watchKey{grant: g.grant, enrollment: g.enrollment})
}

// settleLocked sets both gauges to what the watch holds: the grants first, so a reader that saw
// the calls of a join or a leave reads the grants of the same one.
func (w *carriedCalls) settleLocked() {
	w.grants.Set(int64(len(w.watches)))
	w.calls.Set(int64(w.open))
}

// watchGrant is the goroutine of one entry, until the entry's last call has left. At each firing of
// its timer it arms the timer for the next moment of the grid and starts a reading (readWatched). It
// waits for no part of it, so a reading that is slow or stuck hides no end that the next one finds.
// Moments that pass while this goroutine is not scheduled are read for once.
func (s *Server) watchGrant(watch context.Context, g *grantWatch) {
	for {
		select {
		case <-watch.Done():
			return
		case <-g.timer.C():
		}
		start := s.clock.Now()
		ctx, endReads := s.clock.WithTimeout(watch, watchReadBound)
		read, subject, open := s.beginWatched(g, start)
		if !open {
			endReads()
			return
		}
		go func() {
			defer endReads()
			s.readWatched(ctx, watch, g, read, subject)
		}()
	}
}

func (s *Server) beginWatched(g *grantWatch, start time.Time) (read reading, subject holdSubject, open bool) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return reading{}, holdSubject{}, false
	}
	w.seq++
	g.due = nextWatch(g.due, start, s.watch)
	g.timer.ResetAt(g.due)
	return reading{began: w.seq, start: start}, g.hold, true
}

// nextWatch is the first moment after start on the grid of interval that due is on: due plus one
// interval, or, where a reading due at due started later than that, the grid's first moment after
// its start, so the interval it started in gets no other reading.
func nextWatch(due, start time.Time, interval time.Duration) time.Time {
	next := due.Add(interval)
	if next.After(start) {
		return next
	}
	return due.Add((start.Sub(due)/interval + 1) * interval)
}

// readWatched is one reading of g for the calls that depend on it: the connection read every
// request makes for itself (readGrant), the hold of the grant's person (readHold), and, while a call
// carries one, the grant's values (readValues). Each part publishes its own answer as soon as it has
// it, and no part waits for another: the connection read and the hold start together, both on ctx,
// which watchReadBound ends, and the values are read on watch, the entry's own context, beside the
// readings that follow.
//
// The parallel hold uses the policy and person known at the start of the read, including when the
// connection cannot be read. If the connection answers under a different policy or for another
// person, its hold is checked separately.
func (s *Server) readWatched(ctx, watch context.Context, g *grantWatch, read reading, subject holdSubject) {
	var hold sync.WaitGroup
	defer hold.Wait()
	hold.Go(func() { s.readHold(ctx, g, read, subject) })
	grant, refused := s.readGrant(ctx, g, read, nil)
	if refused != nil && !pausedRead(grant, refused.err) {
		return
	}
	s.readValues(watch, g, read, grant)
	if current := holdSubjectOf(grant); current != subject {
		s.readHold(ctx, g, read, current)
	}
}

// readRefusal is what a request is refused with for one failed read of its grant (grantRefusal): the
// read's error, the answer, and how many entries of this pod's value cache the read took out.
type readRefusal struct {
	reading
	err     error
	cut     cutCall
	removed int
}

// readGrant is one connection read of g's grant (AirlockConnection) for the calls that depend on
// it, as part of read. A grant the read answers, or answers as paused (pausedRead), is g's newest
// state, and each call is held to it. A refusal of the grant ends its calls, in the status, code and
// words that every other call of the grant is refused with. Any other failure says nothing about the
// grant and ends nothing: a database failover cuts no stream the airlock carries. The error is logged
// where grantRefusal logs one, once for the read and not once for each call.
//
// It answers the grant, and for a failed read its refusal, a pause's among them. looking is the
// request that the read is made for, nil for a reading of the watch: its own handler refuses it.
func (s *Server) readGrant(ctx context.Context, g *grantWatch, read reading, looking *carriedCall) (requests.AirlockConnection, *readRefusal) {
	grant, removed, err := s.readConnection(ctx, g.placeholder)
	var refused *readRefusal
	if err != nil {
		status, code, why := s.grantRefusal(ctx, "connection", err)
		refused = &readRefusal{reading: read, err: err, cut: cutCall{status, code, why}, removed: removed}
	}
	switch {
	case err == nil || pausedRead(grant, err):
		s.publish(g, read, looking, func() {
			if g.connection == nil || g.connection.began < read.began {
				g.hold = holdSubjectOf(grant)
				g.connection = &connectionAnswer{reading: read, grant: grant}
			}
		})
	case grantOver(err):
		s.endGrantCalls(g, looking, refused)
	case refused.cut.endsCalls():
		s.refuseCalls(g, read, looking, &refused.cut)
	}
	return grant, refused
}

// grantOver is whether err, the refusal of a grant by its connection read or its release checks, says that
// the grant is over, which nothing takes back: its row says so, or the connection read ended it. A grant
// refused for now, as one whose requester's group was not read, has the same code and words of its own. So
// has one that the release checks end: its row says so at the next read.
func grantOver(err error) bool {
	var ended *requests.EndedGrantError
	return errors.As(err, &ended) || err.Error() == requests.ErrGrantNotLive.Error()
}

// pausedRead is whether a connection read that failed with err paused its grant rather than refused
// it: a requests.RequesterGroupUnread that came with the grant it read, as requests'
// AirlockConnection answers a pause. The pause comes from a name of a requester role, and a fresh
// read that no longer lists the person for another name of the grant, one with no requester role, is
// a real end that only the values read finds (requests' release checks, whose end beats a pause, run
// by AirlockValues and AirlockCheck alike). So a reading goes on from a pause as from a live grant.
func pausedRead(grant requests.AirlockConnection, err error) bool {
	var paused requests.RequesterGroupUnread
	return grant.GrantID != "" && errors.As(err, &paused)
}

func (s *Server) readHold(ctx context.Context, g *grantWatch, read reading, subject holdSubject) {
	if _, why := s.carryHold(ctx, subject.person); why != nil {
		s.refuseHold(g, read, subject.policy, nil, why)
	}
}

func (s *Server) refuseHold(g *grantWatch, read reading, policy policyKey, switching *carriedPolicy, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	for call := range g.members {
		if call.joined < read.began && (call.holdPolicy() == policy || switching != nil && call.policy == switching) {
			s.cutLocked(g, call, why)
		}
	}
}

func (c *carriedCall) holdPolicy() policyKey {
	if c.policy != nil {
		return c.policy.key
	}
	if c.unread != nil {
		return c.unread.policy.key
	}
	return policyKeyOf(c.info.grant.Policy)
}

// readValues starts a read of the values of grant, g's grant as read's connection read answered it,
// on a goroutine of its own, while a call carries one and no such read runs: carriedValues can wait
// for another request's read under a lock that knows no context. It answers from what this pod holds
// unless the live policy version has moved or a name has been reread, so it reads the grant again
// exactly when a policy change could have ended it - a retag, a raised tier, a narrowed requesters
// list - which the connection read never sees. Values spent by their time alone are checked and not
// read. A failed read or check that refuses the grant ends the calls that carry a value of it
// (endsCalls), and any other leaves them to the values read last.
func (s *Server) readValues(watch context.Context, g *grantWatch, read reading, grant requests.AirlockConnection) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed || g.readingValues || g.carrying == 0 {
		return
	}
	g.readingValues = true
	go func() {
		defer func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			g.readingValues = false
		}()
		ctx, endRead := s.grantReads(watch)
		defer endRead()
		secrets, err := s.carriedValues(ctx, grant)
		if err == nil {
			s.publish(g, read, nil, func() { g.values = &valuesAnswer{reading: read, secrets: secrets} })
			return
		}
		status, code, why := s.grantRefusal(ctx, "values", err)
		refused := &readRefusal{reading: read, err: err, cut: cutCall{status, code, why}}
		if grantOver(err) {
			s.endGrantCalls(g, nil, refused)
		} else if refused.cut.endsCalls() {
			s.refuseCarriers(g, read, &refused.cut)
		}
	}()
}

// publish takes an answer of read into g with take, and ends each call that depends on g, joined
// before read began and is no longer carried by what its grants' newest answers say (carryRefusal).
// An entry that has left takes nothing. looking, where it is set, is left alone: it is the request
// that the read was made for.
func (s *Server) publish(g *grantWatch, read reading, looking *carriedCall, take func()) {
	// Read before the lock is taken, so that a clock that panics leaves no lock held.
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return
	}
	take()
	for call := range g.members {
		if call != looking && call.readBefore(g, read) {
			s.cutLocked(call.handled, call, carryRefusal(now, call))
		}
	}
}

// endGrantCalls retains a confirmed end for requests that checked the grant before this reading.
func (s *Server) endGrantCalls(g *grantWatch, looking *carriedCall, refused *readRefusal) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if g.closed {
		return
	}
	if g.ended == nil || g.ended.began < refused.began {
		g.ended = refused
	}
	for call := range g.members {
		if call != looking && call.readBefore(g, refused.reading) {
			s.cutLocked(g, call, &refused.cut)
		}
	}
}

// refuseCalls ends with why, which read answered of the whole of g's grant, each call that depends on
// g and joined before read began, but looking.
func (s *Server) refuseCalls(g *grantWatch, read reading, looking *carriedCall, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	for call := range g.members {
		if call.joined < read.began && call != looking {
			s.cutLocked(g, call, why)
		}
	}
}

// refuseCarriers is refuseCalls for the calls that carry a value of g alone: a failed read of the
// values does not say whether the grant has ended, and the next connection read does.
func (s *Server) refuseCarriers(g *grantWatch, read reading, why *cutCall) {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	for call := range g.members {
		if call.joined < read.began && call.handled == g && call.info.takesValue() {
			s.cutLocked(g, call, why)
		}
	}
}

// connectionFor is the newest answer of g's connection read that began after call joined, and nil
// where there is none yet; valuesFor is that of its values.
func (g *grantWatch) connectionFor(call *carriedCall) *connectionAnswer {
	if g.connection == nil || !call.readBefore(g, g.connection.reading) {
		return nil
	}
	return g.connection
}

func (g *grantWatch) valuesFor(call *carriedCall) *valuesAnswer {
	if g.values == nil || g.values.began < call.joined {
		return nil
	}
	return g.values
}

// checkedAt is when the newest good reading of g that applies to call started: own, the request's
// own read of that grant, or a later one. A reading is good when its connection read has answered.
func (c *carriedCall) checkedAt(g *grantWatch, own time.Time) time.Time {
	if answer := g.connectionFor(c); answer != nil && answer.began > c.joined && answer.start.After(own) {
		return answer.start
	}
	return own
}

// lastGood is the older of the newest good readings of the two grants call depends on.
func (c *carriedCall) lastGood() time.Time {
	presented, handled := c.checkedAt(c.presented, c.admitted.presented), c.checkedAt(c.handled, c.admitted.handled)
	if handled.Before(presented) {
		return handled
	}
	return presented
}

// contactLost is what a call is ended with lostContact after its last good reading. The call may
// have reached its service, so it says nothing of making it again.
const contactLost = "the broker could not read this call's grant for ten minutes, so it ended the call"

// loseContact is a call's own timer: it ends the call where its last good reading started
// lostContact ago, and else waits for the rest of it.
func (s *Server) loseContact(call *carriedCall) {
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if call.left {
		return
	}
	if rest := call.lastGood().Add(s.lostContact).Sub(now); rest > 0 {
		call.lost.Reset(rest)
		return
	}
	s.cutLocked(call.handled, call, &cutCall{http.StatusServiceUnavailable, codeGrantUnreadable, contactLost})
}

// lastLook checks the grants of call again directly before its request leaves for its service: each
// connection read whose newest answer began more than lastLookAfter ago, and the question on the
// hold where that began more than requests.CheckLife ago, since the request has waited for its body,
// its secret's value or an answer of its service until now. A connection read made here is a reading
// of its grant like one of the watch's, and settleCarried then decides by it. For the hold only the
// request's own question counts, since the watch goes by an answer that Dispatch may have given
// before a hold. The reads run under a bound of their own from ctx (grantReads).
//
// It answers what the request is refused with, as a new request would be, and nil for one that may
// go on.
func (s *Server) lastLook(ctx context.Context, call *carriedCall) *readRefusal {
	now := s.clock.Now()
	stale, operator := s.carried.uncheckedSince(call, now.Add(-lastLookAfter))
	askHold := operator != "" && now.Sub(call.admitted.hold) > requests.CheckLife
	if len(stale) == 0 && !askHold {
		return nil
	}
	reads, endReads := s.grantReads(ctx)
	defer endReads()
	for _, g := range stale {
		grant, refused := s.readGrant(reads, g, s.carried.begin(now), call)
		if refused != nil {
			return refused
		}
		if g == call.handled {
			operator = heldAs(grant)
		}
	}
	if operator != "" && (askHold || now.Sub(call.admitted.hold) > requests.CheckLife) {
		if status, code, why := s.holdRefusal(projectaccess.Fresh(reads), operator); status != 0 {
			return &readRefusal{cut: cutCall{status, code, why}}
		}
	}
	return nil
}

// uncheckedSince is the entries of call whose newest good reading started before then, and the
// person that the grant it is handled for acts for.
func (w *carriedCalls) uncheckedSince(call *carriedCall, then time.Time) (stale []*grantWatch, operator string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if call.checkedAt(call.presented, call.admitted.presented).Before(then) {
		stale = append(stale, call.presented)
	}
	if call.handled != call.presented && call.checkedAt(call.handled, call.admitted.handled).Before(then) {
		stale = append(stale, call.handled)
	}
	return stale, call.handled.hold.person
}

// begin numbers a reading that starts at start.
func (w *carriedCalls) begin(start time.Time) reading {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	return reading{began: w.seq, start: start}
}

// settleCarried gives a call under the watch the route, the slot and the Slack channel that it now
// leaves for, and answers why its grants no longer carry it for them, nil while they do. An answer
// published before now was checked without the slot and the channel the call's body names, so the
// call is checked here against the newest answers that apply to it, and ended where they refuse it,
// rather than at the next reading. From a nil answer on, the request may have left.
func (s *Server) settleCarried(call *carriedCall, info connInfo, chosen pair, channel string) *cutCall {
	// Read before the lock is taken, as publish reads it.
	now := s.clock.Now()
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	call.info.route, call.chosen, call.channel = info.route, chosen, channel
	if info.decided != nil {
		decided := *info.decided
		call.info.decided = &decided
	}
	s.cutLocked(call.handled, call, carryRefusal(now, call))
	call.leaving = call.why == nil
	return call.why
}

func (call *carriedCall) cutReason() *cutCall {
	if call.why != nil || call.unread == nil {
		return call.why
	}
	return call.unread.why
}

func (s *Server) startCarriedAnswer(call *carriedCall, command *commandSide) *cutCall {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if why := call.cutReason(); why != nil || command == nil {
		return why
	}
	return command.start()
}

func (s *Server) releaseCarried(call *carriedCall, command *commandSide) *cutCall {
	w := s.carried
	w.mu.Lock()
	defer w.mu.Unlock()
	if why := call.cutReason(); why != nil {
		return why
	}
	if why := command.release(); why != nil {
		return why
	}
	if call.unread != nil {
		w.leaveUnreadLocked(call.unread)
	}
	w.leaveCallLocked(call)
	return nil
}

// cutLocked ends call with why, which the newest answers of g gave, once, and not at all for a nil
// why: it marks the call and ends it on a goroutine of its own, so a close that waits on its socket
// holds no other call's end. The end stops the call in both directions, so the handler it is carried
// in returns, and the call leaves its entries. What is still open of it closeBound later is closed
// (closeLeft).
func (s *Server) cutLocked(g *grantWatch, call *carriedCall, why *cutCall) {
	if why == nil || call.why != nil || call.left {
		return
	}
	call.why = why
	call.rec.endedBy(why.code)
	if conn := call.info.cut; conn != nil {
		conn.ended++
		// An HTTP/1.1 connection carries this call alone and closes with it (refuseCut), and the
		// password of a connection whose own grant has ended opens nothing more.
		if call.r.ProtoMajor == 1 || (g == call.presented && why.status == http.StatusProxyAuthRequired) {
			conn.over = true
		}
		s.clock.AfterFunc(closeBound, func() { s.closeLeft(call) })
	}
	fields := s.callFields(call.id, call.info.callFor(call.chosen), call.r, why.status, why.why)
	go func() {
		s.log.Info(call.message, fields...)
		call.end(why)
	}()
}

// closeLeft closes the connection of a call to a bound host that was cut closeBound ago, under its
// TLS, whose closing message would else wait for a command that reads nothing. It closes one that
// nothing may follow on (cutConn.over), and one whose call has still not returned, and neither while
// another request runs there: an HTTP/2 connection stays open for the calls of a grant that goes on.
func (s *Server) closeLeft(call *carriedCall) {
	conn := call.info.cut
	w := s.carried
	w.mu.Lock()
	closing := conn.requests <= conn.ended && (conn.over || !call.left)
	w.mu.Unlock()
	if closing {
		_ = conn.Conn.Close()
	}
}

// credentialChanged is the words a request is refused with, 503 GRANT_UNREADABLE, when the values
// read after its body are not the ones it was decided on (serveBound's refuseChanged), or its name
// has been given a limit that it was not read by (carryRefusal). Both come before it leaves.
const credentialChanged = "the credential changed while the proxy prepared the request. Try the request again"

// limitGained is the words a call is ended with, 403 CHANNEL_NOT_ALLOWED, when its name is given a
// limit after the call may have left for its service. They say nothing of sending it again: a
// message that had arrived would then be posted twice.
const limitGained = "this secret now posts only to the channels of a private project, so the broker ended the call, which was not read for them"

// joinMessage is the message of the line the close of a joined connection logs. The call itself
// logs its own line when the join ends (callMessage), so this one is no second call line: it
// says why the join ended rather than how the call did.
const joinMessage = "airlock proxy: a joined connection its grant no longer carries"

// cutMessage is the message of the line the end of any other carried call its grant stopped
// carrying logs: a streamed answer, a long poll, a gRPC call whose answers stream. It says why the
// call was ended, as joinMessage does for a joined connection. A call cut before its service
// answered is refused after it (serveBound's refuseCut), and its refusal record is its call's
// one line; one cut while its answer streams logs this line beside its call line, which serveBound
// writes marked aborted as ReverseProxy aborts the handler that was copying it, so this one is no
// second call line either.
const cutMessage = "airlock proxy: a carried call its grant no longer carries"

// cutCall is why the grant behind a carried call stopped carrying it: the status, the code and
// the words every later call of that grant is refused with. The watch cancels the call's context
// with it, which is how serveBound tells a call the watch ended from one that it refuses itself
// (cutOf) and from a service that could not be reached (ErrorHandler).
type cutCall struct {
	status int
	code   string
	why    string
}

func (c *cutCall) Error() string { return c.why }

// cutJoined stops the bytes of a joined connection and then closes it. The stop comes first
// because the connection is a *tls.Conn, and tls.Conn.Close writes close_notify, which the
// command reads as the end of the stream, and closes the socket under it only after that
// write, which crypto/tls gives five seconds of its own: in that window the copy from the
// command is still running on an open socket, so a command that answers the end of the stream
// with one more frame would have that frame carried to the service after the airlock decided
// the grant no longer carries this connection.
//
// What shuts that window is the connection under the TLS, which carries no byte it reads once
// the cut is decided (cutConn, where why a read deadline does not decide it is written out).
// The flag goes first because it is the decision; the deadline follows, since it is what wakes
// a read parked in the poller; and the close follows that, still writing close_notify, so the
// command reads a clean end of stream, a read deadline bounding no write.
func cutJoined(cut *cutConn, c net.Conn) {
	cut.stopped.Store(true)
	_ = c.SetReadDeadline(time.Now())
	_ = c.Close()
}

// endsCalls is whether the answer that one failed read of a grant gives a request ends the calls
// that depend on the grant too: a refusal of the grant does, in the status, code and words every
// other call of it is refused with, and anything else does not - a read that did not happen, which
// grantRefusal has logged, or a Google account whose token is live or being minted, which it
// answers 409. The broker ends the grant for a live one, and the next connection read finds that.
//
// The answer tells the two apart and not the error, because the two do not always agree: a mint
// whose upstream could not be asked is an ErrMintFailed, which is a refusal of the requests package,
// and grantRefusal answers it 503 all the same, since nothing of it says the grant has ended. Reading
// the error would end a WebSocket or a stream that a github-app, google-login or azure-login name
// still carries every time its upstream has a bad minute.
func (c cutCall) endsCalls() bool {
	return c.status == http.StatusProxyAuthRequired || c.status == http.StatusForbidden
}

// carryRefusal is why the grant that call is handled for no longer carries it, and nil while it
// does, read in memory from the newest answers of the watch that began after the call joined
// (connectionFor, valuesFor). A part with no such answer leaves its checks undone: the call's own
// request made them. The caller holds carriedCalls.mu. In order:
//
//   - the grant's own expiry at now, which needs no read, and which is all there is to check of a
//     tunnel and a plain forward (connInfo.unbound): they go to no name of the grant;
//   - the name the call was decided for is no longer a name of the grant, which is how a name that
//     an operator withholds reaches a call that reads no request again;
//   - for a call that carries a value (connInfo.takesValue), a name that has been given a limit
//     since the call was read (requests.AirlockGrantName.Limited), which the call was not held to,
//     and a limited post whose channel the grant no longer allows;
//   - and the value: its name or its slot is released no more (slotReleased), the rule a new call of
//     that slot is refused by - a github-app installation gone since the release.
//
// A refusal of a whole grant is no part of this: it ends the calls as it is read (refuseCalls).
func carryRefusal(now time.Time, call *carriedCall) *cutCall {
	info, chosen := call.info, call.chosen
	if expires := info.grant.Expires; expires != nil && !now.Before(*expires) {
		return &cutCall{http.StatusProxyAuthRequired, codeGrantNotLive, "this grant expired while the proxy carried this call"}
	}
	connection, values := call.handled.connectionFor(call), call.handled.valuesFor(call)
	if info.unbound {
		return nil
	}
	if connection != nil && (call.policy == nil || policyKeyOf(connection.grant.Policy) == call.policy.key) {
		name, held := connection.grant.Names[chosen.name]
		if why := carriedNameRefusal(call, name, held, connection.began > call.joined); why != nil {
			return why
		}
	}
	if values == nil || !info.takesValue() {
		return nil
	}
	secret, carried := values.secrets[chosen.name]
	if !carried {
		return &cutCall{http.StatusForbidden, codeNoValue, chosen.name + " is no longer a name of this grant"}
	}
	if chosen.slot != "" && !slotReleased(secret, chosen.slot) {
		return &cutCall{http.StatusForbidden, codeNoValue, noSlotValue(chosen)}
	}
	return nil
}

func carriedNameRefusal(call *carriedCall, name requests.AirlockGrantName, held, checkChannel bool) *cutCall {
	info, chosen := call.info, call.chosen
	switch {
	case !held:
		return &cutCall{http.StatusForbidden, codeNoBoundName, chosen.name + " is no longer a name of this grant"}
	case !checkChannel || !info.takesValue() || !name.Limited:
	case !info.grant.Names[chosen.name].Limited && call.leaving:
		return &cutCall{http.StatusForbidden, codeChannelNotAllowed, limitGained}
	case !info.grant.Names[chosen.name].Limited:
		return &cutCall{http.StatusServiceUnavailable, codeGrantUnreadable, credentialChanged}
	case call.channel != "":
		if why := slackChannelRefused(name.Channels, call.channel); why != "" {
			return &cutCall{http.StatusForbidden, codeChannelNotAllowed, channelNotAllowed + ": " + why}
		}
	}
	return nil
}

type decision struct {
	policy  requests.AirlockPolicy
	request *proxyrules.Request
	grant   proxyrules.Grant
	// operation reports why the inspected body fails a rule that admits by operation alone.
	operation func(operation string) string
}

func (d *decision) refusedUnder(rules proxyrules.Rules) *cutCall {
	if _, why := proxyrules.Admit(rules, d.grant, d.request); why != "" {
		return &cutCall{http.StatusForbidden, codeNotAllowed, why}
	}
	if operation := proxyrules.Operation(rules, d.grant, d.request); operation != "" {
		if why := d.operation(operation); why != "" {
			return &cutCall{http.StatusForbidden, codeNotAllowed, "not allowed by rule: its allow admits it by rows of the operation " + operation + " alone, and " + why}
		}
	}
	return nil
}

// carryHold reports whether the hold admits a call to a policy and whether the call must end.
// An unreadable hold leaves an open call to its other checks. A held answer that could not be
// kept still proves a hold, and an expired not-held answer has reached the bound for service.
func (s *Server) carryHold(ctx context.Context, operator string) (served bool, cut *cutCall) {
	if operator == "" {
		return true, nil
	}
	switch v := s.hold.Decide(ctx, operator); v.Kind {
	case hold.Served:
		return true, nil
	case hold.Held, hold.HeldUnkept:
		return false, &cutCall{http.StatusForbidden, hold.CodeHeld, v.HeldWords()}
	case hold.DeadlinePassed:
		s.logHoldUnread(ctx, operator, v.Err)
		status, code, words := v.Refusal()
		return false, &cutCall{status, code, words}
	default:
		s.logHoldUnread(ctx, operator, v.Err)
	}
	return false, nil
}

// cutOf is why the watch ended the call that ctx is the context of, and nil while it has not.
func cutOf(ctx context.Context) *cutCall {
	var why *cutCall
	errors.As(context.Cause(ctx), &why)
	return why
}
