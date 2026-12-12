package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The series of observed delivery the service emits (the parent design's "Observed delivery on the
// native path"), named in the family of the listener's envoy_messages_delivered_total. The service
// registers each on its metrics registry, which its health port serves on /metrics.
const (
	// RefusedSeries counts each permanent refusal a library reports for a message: each dead-letter
	// request the service answers with its record, a refusal sent again among them
	// (serveDeadLetter).
	RefusedSeries = "envoy_messages_refused_total"
	// DeadLetteredSeries counts each dead-letter record the service stored durably, once for each
	// record however many requests find it stored (storeDeadLetter).
	DeadLetteredSeries = "envoy_messages_dead_lettered_total"
	// OldestOwedSeries is the age in seconds of the oldest data item a live context still owes: the
	// largest age over the contexts the replica's tail checks read in the last heartbeat period
	// (observeOwed, owedAges).
	OldestOwedSeries = "envoy_messages_oldest_owed_age_seconds"
)

// ObservedSeries is every series of observed delivery the service emits: the one list a reader of
// production's series takes their names from.
var ObservedSeries = []string{RefusedSeries, DeadLetteredSeries, OldestOwedSeries}

// owedAges is the age each live context owed at its last tail check, and when that check ran, by
// context, which the oldest-owed gauge reads.
type owedAges struct {
	mu     sync.Mutex
	checks map[string]owedCheck
}

// owedCheck is what one tail check found a context owes: the age of its oldest outstanding data
// item, 0 for none, at the check's time.
type owedCheck struct {
	age     time.Duration
	checked time.Time
}

// record keeps check as what the context key owes, in place of its earlier check.
func (o *owedAges) record(key string, check owedCheck) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.checks == nil {
		o.checks = map[string]owedCheck{}
	}
	o.checks[key] = check
}

// oldest is the largest age, in whole seconds, over the contexts checked in the heartbeat period
// before now (contracts.SessionHeartbeat, the period each library's tail check comes at), and 0
// when none of them owes anything or none was checked. A check older than the period is dropped,
// since its context has not been checked since: retired, gone, or checked by another replica.
func (o *owedAges) oldest(now time.Time) int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	var oldest time.Duration
	for key, check := range o.checks {
		if now.Sub(check.checked) > contracts.SessionHeartbeat {
			delete(o.checks, key)
			continue
		}
		oldest = max(oldest, check.age)
	}
	return int64(oldest / time.Second)
}

// observeOwed records, for the oldest-owed gauge, what context cid of session sid owes at the tail
// check request requestID made, whose context state is state and whose capture is taken
// (oldestOwed). A read that fails records nothing and is logged: the check's answer does not depend
// on it.
func (s *Service) observeOwed(ctx context.Context, sid, cid, requestID string, state contextState, taken capture) {
	age, err := s.oldestOwed(ctx, sid, cid, requestID, state, taken)
	if err != nil {
		s.logger.Warn("catch-up could not read the oldest item a context owes at its tail check", "session", sid, "context", cid, "request_id", requestID, "error", err)
		return
	}
	s.owed.record(sid+"."+cid, owedCheck{age: age, checked: taken.at})
}

// owedReading is what one tail check reads the stream under: the identity and the tail it
// captured, and its request id, which the frames it reads items back as name.
type owedReading struct {
	identity, requestID string
	tail                uint64
}

// oldestOwed is the age of the oldest data item context cid of session sid owes at a tail check:
// the check's time, taken.at, less the stored time of the first outstanding data item, and 0 when
// there is none. Before the context's activation point (activated) that item is the first data
// item of its merged view after read_seq, by the view's own rule (viewOf, admits: each other
// mailbox's floor under the captured identity, the context's scope with each origin project's
// visibility read once for the check, and direct mail, a topic of the registration in force before
// its cut, or the stamp); after it, the first data copy of the context's own mailbox after
// mailbox_seq. A registration, rebuild or gap marker, of the context's own mailbox or another's, is
// never that item. A position under another identity than the captured one names no cursor of this
// stream, so the stream counts from its first item. Each item is found by leader-routed reads of
// ENVOY_MAILBOXES (bus.Client.NextBySubject), one for each item passed over and none past the
// captured tail, never by a reader, so a tail check still makes none.
func (s *Service) oldestOwed(ctx context.Context, sid, cid, requestID string, state contextState, taken capture) (time.Duration, error) {
	position, held, err := s.position(ctx, sid, cid)
	if err != nil {
		return 0, fmt.Errorf("read the context's position: %w", err)
	}
	if held && position.MailboxStreamID != taken.identity {
		position = native.NativePosition{}
	}
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return 0, err
	}
	registration, cut, err := s.registrationOf(ctx, subject, sid, cid, state)
	if err != nil {
		return 0, err
	}
	mailbox, err := native.SessionMailboxSubject(sid, cid)
	if err != nil {
		return 0, err
	}
	r := owedReading{identity: taken.identity, requestID: requestID, tail: taken.tail}
	activated, err := s.activated(ctx, r, mailbox, registration, cut, position)
	if err != nil {
		return 0, err
	}
	var first *bus.SubjectMessage
	if activated {
		first, err = s.firstOwed(ctx, r, mailbox, position.MailboxSeq, nil)
	} else {
		var view *mergedView
		if view, err = viewOf(sid, cid, taken.identity, registration, cut); err != nil {
			return 0, err
		}
		first, err = s.firstOwed(ctx, r, native.SessionMailboxPrefix+sid+".*", position.ReadSeq, view)
	}
	if err != nil || first == nil {
		return 0, err
	}
	return max(taken.at.Sub(first.Time), 0), nil
}

// activated reports whether a context at position has passed its activation point: the
// registration marker fan-out stores in the context's own mailbox for its registration in force,
// registration at cut, whose Envoy-Source-Seq is cut and whose Envoy-Source-Stream-Id is
// ENVOY_NOTIFICATIONS' identity, so a sequence of another stream history does not match. It has
// once the position's read_seq, valid for that registration (registration_seq is cut), is at or
// above the marker. Fan-out stores the marker after the record, so after the tail the registration
// kept where that names the captured identity; the own mailbox is read forward from there, at the
// stream's leader, until the marker or past read_seq.
func (s *Service) activated(ctx context.Context, r owedReading, mailbox string, registration listenerwire.CatchupContextRecord, cut uint64, position native.NativePosition) (bool, error) {
	if position.RegistrationSeq != cut {
		return false, nil
	}
	next := uint64(1)
	if registration.MailboxStreamID == r.identity {
		next = registration.TailSeq + 1
	}
	notifications := ""
	for next <= position.ReadSeq {
		msg, err := s.store.NextBySubject(ctx, native.MailboxStream, mailbox, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read %s from %d: %w", mailbox, next, err)
		}
		if msg.Sequence > position.ReadSeq {
			return false, nil
		}
		next = msg.Sequence + 1
		frame, err := storedFrame(msg, r.identity, r.requestID)
		if err != nil || frame.Item.Type != native.ItemTypeMarker || frame.Item.Marker != native.MarkerRegistration ||
			frame.Item.MarkerSource == nil || frame.Item.MarkerSource.Seq != cut {
			continue
		}
		if notifications == "" {
			if notifications, err = s.notificationsIdentity(ctx); err != nil {
				return false, err
			}
		}
		if frame.Item.MarkerSource.StreamID == notifications {
			return true, nil
		}
	}
	return false, nil
}

// firstOwed is the first data copy on filter after sequence after and at or below the reading's
// tail that view admits (admits), every data copy where view is nil, read forward at the leader of
// ENVOY_MAILBOXES one item at a time, and nil when there is none. An item the frame builder refuses
// is no data copy any frame carries, and is passed over with every marker and gap.
func (s *Service) firstOwed(ctx context.Context, r owedReading, filter string, after uint64, view *mergedView) (*bus.SubjectMessage, error) {
	for next := after + 1; next <= r.tail; {
		msg, err := s.store.NextBySubject(ctx, native.MailboxStream, filter, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s from %d: %w", filter, next, err)
		}
		if msg.Sequence > r.tail {
			return nil, nil
		}
		next = msg.Sequence + 1
		frame, err := storedFrame(msg, r.identity, r.requestID)
		if err != nil || frame.Item.Type != native.ItemTypeCopy {
			continue
		}
		if view != nil {
			in, err := s.admits(ctx, view, frame)
			if err != nil {
				return nil, err
			}
			if !in {
				continue
			}
		}
		return &msg, nil
	}
	return nil, nil
}
