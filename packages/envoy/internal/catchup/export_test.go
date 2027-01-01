package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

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

func (s *Service) Stopping() bool { return s.stopping.Load() }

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
