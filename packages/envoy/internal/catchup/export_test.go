package catchup

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// SessionCalls is what the service asks of calls.Calls.
type SessionCalls = sessionCalls

// NewFollowing is New for programs that may follow only what the patterns of mayFollow match.
func NewFollowing(settings Values, logger *slog.Logger, c clock.Clock, mayFollow []string) *Service {
	return newService(settings, logger, c, mayFollow)
}

// AnswerBy has c answer what sessions ask about their mail. It is for before Run, as EndsBy and KeepDutiesBy.
func (s *Service) AnswerBy(c SessionCalls) { s.calls = c }

// ReadOldBy has old answer for the copies that the service does not give out by itself, for programs that may follow what
// the patterns of mayFollow match. It is for before Run.
func (s *Service) ReadOldBy(old chains.Old, mayFollow []string) {
	s.calls = calls.New(calls.Settings{
		Clock: s.clock, Places: s.requestPlaces, Keeper: s.keeper, Private: s.private, MayFollow: mayFollow, Found: s.found,
		Walker: &chains.Walker{Clock: s.clock, Old: old}, Copies: func(what calls.Fate, n int) { s.series.copies.Add(int64(n), string(what)) },
		Seen: s.seenOf, Heard: s.heardOf,
	})
}

// ListPrivateBy has the list of private projects asked for by c in place of the service's clock. It is for before Run, as
// AnswerBy.
func (s *Service) ListPrivateBy(c clock.Clock) { s.listClock = c }

// PrivateList is the list of private projects by which a call goes now.
func (s *Service) PrivateList(ctx context.Context) visible.PrivateList {
	return s.private.List(ctx, s.standing().conns())
}

// EndsBy has left tell how long the answering connection has still to live, in place of the NATS server.
func (s *Service) EndsBy(left func() (time.Duration, error)) {
	s.askEnd = func(*login) (time.Duration, error) { return left() }
}

// GateNow has g decide for the standing login from now on. No call may be under way.
func (s *Service) GateNow(g *bus.HubGate) { s.standing().gate = g }

// KeepDutiesBy has keep do the duties in place of duties.Keep.
func (s *Service) KeepDutiesBy(keep func(ctx context.Context, settings duties.Settings, name string, work duties.Work)) {
	s.keepDuty = keep
}

func (s *Service) Seen(ctx context.Context, sid string) (lists.Attendance, error) {
	return s.seen(ctx, sid)
}

func (s *Service) SeenOf(ctx context.Context, sid string) (mailrules.PresenceFacts, time.Time) {
	return s.seenOf(ctx, sid)
}

var (
	PresenceFacts = presenceFacts
	ProgramsOf    = programsOf
)

func (s *Service) Found(c lists.Case, session string) { s.found(c, session) }

// FillMailParts takes each place of a mail part until release.
func (s *Service) FillMailParts() (release func()) { return fill(s.mailPlaces) }

func (s *Service) FillHeartbeatReads(ctx context.Context) (release func()) {
	held := make([]stores.Place, 0, stores.ReadShares()[stores.HeartbeatMail])
	for range cap(held) {
		if place, err := s.requestPlaces.Take(ctx, stores.HeartbeatMail); err == nil {
			held = append(held, place)
		}
	}
	return func() {
		for _, place := range held {
			place.Release()
		}
	}
}

// ListRoom is what a replica takes of one kind of the call list: how many are carried out at a time, and how many are held
// with how many bytes, those that wait among them.
type ListRoom struct{ AtOnce, Calls, Bytes int }

// LimitSignIns gives the sign-ins this room. It is for before Run, as LimitChanges.
func (s *Service) LimitSignIns(room ListRoom) {
	s.signIns = newSignIns(room.AtOnce, room.Calls, room.Bytes)
}

// LimitChanges gives the changes and the ends this room.
func (s *Service) LimitChanges(room ListRoom) {
	s.changes = newChanges(room.AtOnce, room.Calls, room.Bytes)
}

// FillChanges takes each place of the changes and the ends until release.
func (s *Service) FillChanges() (release func()) { return fill(s.changes.places) }

// ListPlaces is how many places of the sign-ins and of the changes and ends are taken.
func (s *Service) ListPlaces() (signIns, changes int) {
	newest := s.signIns.newest
	newest.mu.Lock()
	defer newest.mu.Unlock()
	return newest.taken, len(s.changes.places)
}

// SignInPlaces are places of sign-ins apart from a replica.
type SignInPlaces struct{ newestFirst }

// NewSignInPlaces has so many places.
func NewSignInPlaces(atOnce int) *SignInPlaces { return &SignInPlaces{newestFirst{atOnce: atOnce}} }

// Take waits for a place until waiting ends, and reports whether it has one.
func (p *SignInPlaces) Take(waiting context.Context) bool { return p.take(waiting) }

// ReleaseAfter gives a place back right after giveUp, before anybody who waits can have seen what giveUp did.
func (p *SignInPlaces) ReleaseAfter(giveUp func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	giveUp()
	p.handOver()
}

// ListsHeld is how many calls of list the replica holds, those that wait among them, and their bytes.
func (s *Service) ListsHeld() (calls, bytes int) {
	for _, p := range []*pool{s.signIns, s.changes} {
		p.mu.Lock()
		calls, bytes = calls+p.held, bytes+p.heldBytes
		p.mu.Unlock()
	}
	return calls, bytes
}

// Looks is how many looks at waiting mail are under way.
func (s *Service) Looks() (looks int) {
	s.owed.mu.Lock()
	defer s.owed.mu.Unlock()
	for _, at := range s.owed.sessions {
		if at.underWay {
			looks++
		}
	}
	return looks
}

// CallsUnderWay is how many calls of verb hold a place now.
func (s *Service) CallsUnderWay(verb string) int { return len(s.served[s.servedAt(verb)].places) }

// FillCalls takes each place of the calls of verb until release.
func (s *Service) FillCalls(verb string) (release func()) {
	return fill(s.served[s.servedAt(verb)].places)
}

// FillLines has the replica take no call of mail and of receipt into its line. It is for before Run.
func (s *Service) FillLines() {
	for verb, serve := range map[string]serves{native.SessionCallVerbMail: s.serveMail, native.SessionCallVerbReceipt: s.serveReceipt} {
		s.served[s.servedAt(verb)] = s.inTime(verb, callPrefix(verb)+"*.*", callLimit, turnWithin, &pool{}, serve)
	}
}

func (s *Service) servedAt(verb string) int {
	return slices.IndexFunc(s.served, func(call servedCall) bool { return call.verb == verb })
}

func fill(places chan struct{}) (release func()) {
	for range cap(places) {
		places <- struct{}{}
	}
	return func() {
		for range cap(places) {
			<-places
		}
	}
}

// LeaveQueues has the replica take no further call and no further heartbeat. What it has taken goes on.
func (s *Service) LeaveQueues() (err error) {
	p := s.standing()
	for _, sub := range slices.Concat(p.subscriptions(), p.calls) {
		err = errors.Join(err, sub.Unsubscribe())
	}
	return errors.Join(err, p.answer.Flush())
}

// CallsPending limits how many calls of verb the NATS client of the standing login keeps, and tells how many it has
// dropped.
func (s *Service) CallsPending(verb string, limit int) (dropped func() int, err error) {
	sub := s.standing().calls[s.servedAt(verb)]
	return func() int { n, _ := sub.Dropped(); return n }, sub.SetPendingLimits(limit, -1)
}

var (
	Unavailable = unavailable
	RenewBefore = renewBefore
)

func (s *Service) WriteRecordOn(ctx context.Context, last presence.ServiceRecord) error {
	_, err := presence.WriteServiceRecord(ctx, s.standing().store.Conn, native.ReadServiceKey, last)
	return err
}

// Dropped is how many heartbeats the NATS client of the standing login has dropped.
func (s *Service) Dropped() (dropped int) {
	for _, sub := range s.standing().subscriptions() {
		more, _ := sub.Dropped()
		dropped += more
	}
	return dropped
}

// LimitPending is how many heartbeats the NATS client of the standing login keeps from now on until they are taken.
func (s *Service) LimitPending(heartbeats int) (err error) {
	for _, sub := range s.standing().subscriptions() {
		err = errors.Join(err, sub.SetPendingLimits(heartbeats, -1))
	}
	return err
}

// ApartUntil is until when the replica takes every heartbeat.
func (s *Service) ApartUntil() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apartUntil
}

// Queues are the queues of the standing login's subscriptions, and "" for one of its own.
func (s *Service) Queues() (queues []string) { return s.standing().Queues() }

// Queues are the queues of these logins' subscriptions, as Service.Queues says.
func (p *logins) Queues() (queues []string) {
	for _, sub := range p.subscriptions() {
		queues = append(queues, sub.Queue)
	}
	return queues
}

// Leaving reports whether these logins have begun to leave.
func (p *logins) Leaving() bool {
	select {
	case <-p.leaving:
		return true
	default:
		return false
	}
}

// StopWatching ends the watcher of these logins with the loss of a login beside them that it has not read.
func (p *logins) StopWatching() {
	p.answer.RemoveStatusListener(p.changed)
	p.watching.Wait()
	p.lostBeside <- struct{}{}
}

// Settled reports whether the standing login has answered every heartbeat that its client has.
func (s *Service) Settled() bool {
	for _, sub := range s.standing().subscriptions() {
		if waiting, _, err := sub.Pending(); err == nil && waiting > 0 {
			return false
		}
	}
	return len(s.inside) == 0
}

// Failure is the last write that failed.
func (s *Service) Failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure.err
}

// HoldAttendance keeps the replica from handling what happens to its connection until release.
func (s *Service) HoldAttendance() (release func()) {
	s.attendance.asking.Lock()
	return s.attendance.asking.Unlock
}

// BreakNow begins a new time in which the replica takes every heartbeat, and leaves the standing login as it is.
func (s *Service) BreakNow() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apartUntil = s.clock.Now().Add(ApartFor)
}

func (s *Service) Stopping() bool { return s.running.Err() != nil }

func (s *Service) Attending() bool {
	s.attendance.mu.Lock()
	defer s.attendance.mu.Unlock()
	return s.attendance.attending
}

// AttendsSince is when the replica last came back from an absence. The NATS client can report one return twice,
// for a refused try that ends and for the connection that then stands, and the second report moves it.
func (s *Service) AttendsSince() time.Time {
	s.attendance.mu.Lock()
	defer s.attendance.mu.Unlock()
	return s.attendance.since
}

// RenewsAt is when the replica begins to renew the logins that stand.
func (s *Service) RenewsAt() time.Time {
	p := s.standing()
	return p.ends().Add(-p.renewBefore)
}

// Event is what happens to a replica at a time after its zero.
type Event struct {
	At time.Duration
	Is EventKind
}

// EventKind is one of Returns, Leaves and StandsStill.
type EventKind int

// Returns is a confirmation of the subscription, Leaves the loss of the connection, and StandsStill the last
// note of the clock before the replica stands still until the next event or the end.
const (
	Returns EventKind = iota
	Leaves
	StandsStill
)

// AttendedAfter is enoughIn at a time after zero, for a replica that notes its clock every 5 seconds.
func AttendedAfter(zero time.Time, events []Event, at time.Duration) time.Duration {
	var a attendance
	for i, event := range events {
		until := at
		if i+1 < len(events) {
			until = events[i+1].At
		}
		switch event.Is {
		case Returns:
			_ = a.confirm(func() time.Time { return zero.Add(event.At) }, func() error { return nil })
		case Leaves:
			a.leave()
		case StandsStill:
			a.note(zero.Add(event.At))
			continue
		}
		for noted := event.At; noted <= until; noted += noteEvery {
			a.note(zero.Add(noted))
		}
	}
	return a.enoughIn(zero.Add(at))
}

// AttendsFrom is the time from which a replica attends that asked for the server's confirmation at one time and
// had it at another.
func AttendsFrom(asked, confirmed time.Time) time.Time {
	var a attendance
	now := asked
	_ = a.confirm(func() time.Time { return now }, func() error {
		now = confirmed
		return nil
	})
	return a.since
}

// NotesWhileItAsks reports whether a replica notes its clock while the server has not yet confirmed its subscription.
func NotesWhileItAsks() bool {
	var a attendance
	noted := make(chan struct{})
	err := a.confirm(time.Now, func() error {
		go func() {
			a.note(time.Now())
			close(noted)
		}()
		select {
		case <-noted:
			return nil
		case <-time.After(5 * time.Second):
			return context.DeadlineExceeded
		}
	})
	return err == nil
}

// Standing is the pair of logins that counts. A test keeps it to follow the pair after the next one has taken over.
func (s *Service) Standing() *logins { return s.standing() }

func (s *Service) CloseAnsweringLogin() { s.standing().answer.Close() }

func (s *Service) AnsweringLogin() *nats.Conn { return s.standing().answer.Conn }

func (s *Service) StorageLogin() *nats.Conn { return s.standing().store.Conn }

func (s *Service) NativeStorageLogin() *nats.Conn { return s.standing().nativeStore.Conn }

// BeginsJudged is how each mail and list begins: it waits for a lost storage login.
func (s *Service) BeginsJudged(ctx context.Context) error {
	return (&judging{p: s.standing()}).begin(ctx)
}

func (s *Service) HoldRequests() (release func()) {
	for range cap(s.inside) {
		s.inside <- struct{}{}
	}
	return func() {
		for range cap(s.inside) {
			<-s.inside
		}
	}
}
