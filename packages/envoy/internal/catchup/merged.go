package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// refusedError is a read the service refuses with refusal, which the run answers in place of a
// result: a merged read of a context whose subject holds no record, or whose record in force is a
// retirement.
type refusedError struct {
	refusal *listenerwire.CatchupRefusal
}

func (e *refusedError) Error() string {
	return "catch-up refuses the read: " + string(e.refusal.Code)
}

// mergedView is what a merged read of a context N admits from the other mailboxes of N's session,
// by the merged-view rule of the parent design ("Context admission and eligibility"): a copy of
// another mailbox X is in the view only when its mailbox sequence is above X's floor, N's scope
// permits it (scopePermits), and it is direct mail of N's session, or its source is before the cut
// of N's registration in force with its topic in that registration's accepted set, or its
// Envoy-Session-Contexts stamp names N. N's own items are always in the view. No eligibility
// interval and no follow history enters it, so a follow or an unfollow after the registration
// moves no copy into or out of it.
type mergedView struct {
	// sid is N's session, ctx N and mailbox N's own mailbox subject.
	sid, ctx, mailbox string
	// identity is the mailbox stream identity the read captured, which a floor is held to.
	identity string
	// scope is N's scope, each context record of N naming the same, since N's id hashes it.
	scope contextScope
	// cut is the sequence of N's registration in force, and accepted the topics it accepted.
	cut      uint64
	accepted []string
	// floors is each other mailbox's floor, by its context, read once for the read.
	floors map[string]uint64
}

// mergedView reads the view of context cid of session sid under the captured identity: its
// registration in force (registrationInForce), whose scope, cut and accepted topics the view
// holds.
func (s *Service) mergedView(ctx context.Context, sid, cid, identity string) (*mergedView, error) {
	registration, cut, err := s.registrationInForce(ctx, sid, cid)
	if err != nil {
		return nil, err
	}
	mailbox, err := native.SessionMailboxSubject(sid, cid)
	if err != nil {
		return nil, err
	}
	return &mergedView{
		sid:      sid,
		ctx:      cid,
		mailbox:  mailbox,
		identity: identity,
		scope:    scopeOfRecord(registration),
		cut:      cut,
		accepted: registration.Topics,
		floors:   map[string]uint64{},
	}, nil
}

// admits reports whether frame, the frame built of an item of a session mailbox of v's session, is
// in v's view. An item of N's own mailbox is. An item of another mailbox X is only when it is a
// data copy above X's floor (floor) that N's scope permits by its origin project and subject
// (contextScope.permits), and one of three holds: it is direct mail of N's session (directTo), a
// copy of the daemon's agent-input family addressed to N's session among them; its source is
// before N's cut and its origin subject matches a topic N's registration in force accepted; or its
// Envoy-Session-Contexts stamp names N. A family copy addressed to another session is in no view,
// and a family copy never matches a topic. Every other item of X, a marker or gap of X's among
// them, is excluded.
func (s *Service) admits(ctx context.Context, v *mergedView, frame native.Frame) (bool, error) {
	owner, ok := strings.CutPrefix(frame.Subject, native.SessionMailboxPrefix+v.sid+".")
	if !ok {
		return false, fmt.Errorf("a merged read of session %s read %s, which is no mailbox of the session", v.sid, frame.Subject)
	}
	if owner == v.ctx {
		return true, nil
	}
	item := frame.Item.Copy
	if frame.Item.Type != native.ItemTypeCopy || item == nil {
		return false, nil
	}
	floor, err := s.floor(ctx, v, owner)
	if err != nil {
		return false, err
	}
	if frame.Sequence <= floor || !v.scope.permits(item.OriginProject, item.OriginSubject) {
		return false, nil
	}
	switch input := native.ParseAgentInputSubject(item.OriginSubject); input.Class {
	case native.AgentInputInFamily:
		return input.Input.Session == v.sid, nil
	case native.AgentInputMalformed:
		return false, nil
	}
	if directTo(item.OriginSubject, v.sid) || slices.Contains(item.SessionContexts, v.ctx) {
		return true, nil
	}
	if item.SourceSeq == nil || *item.SourceSeq >= v.cut {
		return false, nil
	}
	for _, topic := range v.accepted {
		if routing.Match(topic, item.OriginSubject) {
			return true, nil
		}
	}
	return false, nil
}

// floor is the floor of the mailbox of context owner of v's session: the owner's mailbox_seq when
// its position names v's identity, and 0 when its position names another identity or there is
// none, since a sequence under another identity says nothing of this stream. It is read from the
// owner's position key once for the read.
func (s *Service) floor(ctx context.Context, v *mergedView, owner string) (uint64, error) {
	if floor, ok := v.floors[owner]; ok {
		return floor, nil
	}
	position, held, err := s.position(ctx, v.sid, owner)
	if err != nil {
		return 0, fmt.Errorf("read the position of context %s: %w", owner, err)
	}
	floor := uint64(0)
	if held && position.MailboxStreamID == v.identity {
		floor = position.MailboxSeq
	}
	v.floors[owner] = floor
	return floor, nil
}

// directTo reports whether subject is a direct message of session sid: its agent subject under a
// project or under none (contracts.AgentSubject), or in the old form, which names no project
// (contracts.LegacyAgentSubject). A session id holds no dot, so the token after the project is the
// whole of the session.
func directTo(subject, sid string) bool {
	rest, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !ok {
		return false
	}
	if rest == sid {
		return true
	}
	_, session, ok := strings.Cut(rest, ".")
	return ok && session == sid
}

// registrationInForce is the registration in force of context cid of session sid and its sequence
// in ENVOY_NOTIFICATIONS, which is its cut: the record in force (recordInForce) when that is a
// registration, and the registration it names when it is a follow or an unfollow. A context whose
// record in force is a retirement is refused retired, naming that record's sequence.
func (s *Service) registrationInForce(ctx context.Context, sid, cid string) (listenerwire.CatchupContextRecord, uint64, error) {
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return listenerwire.CatchupContextRecord{}, 0, err
	}
	record, seq, err := s.recordInForce(ctx, subject, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextRecord{}, 0, err
	}
	switch record.Kind {
	case listenerwire.CatchupContextRegistration:
		return record, seq, nil
	case listenerwire.CatchupContextFollow, listenerwire.CatchupContextUnfollow:
		named := *record.RegistrationSeq
		msg, err := bus.NextBySubject(ctx, s.js, bus.Stream, subject, named)
		if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
			return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("read the registration %d of %s: %w", named, subject, err)
		}
		if err != nil || msg.Sequence != named {
			return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("the record %d of %s names the registration %d, which the subject does not hold", seq, subject, named)
		}
		registration, err := contextRecordOf(msg, sid, cid)
		if err != nil {
			return listenerwire.CatchupContextRecord{}, 0, err
		}
		if registration.Kind != listenerwire.CatchupContextRegistration {
			return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("the record %d of %s names the record %d as its registration, which is a %s", seq, subject, named, registration.Kind)
		}
		return registration, named, nil
	default:
		return listenerwire.CatchupContextRecord{}, 0, retired(seq)
	}
}

// retired is the refusal of a request of a context whose record in force, at seq, is a
// retirement: the service's or an owner's.
func retired(seq uint64) error {
	return &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &seq}}
}

// recordInForce is the record in force on a context's subject, and its sequence, read at the
// leader of ENVOY_NOTIFICATIONS: the newest record, except an owner's retirement whose named
// sequence is not the record just before it, which takes no effect, so the record before it is in
// force, by the same rule. A subject that holds no record, or only owner's retirements that take
// no effect, is refused unknown.
func (s *Service) recordInForce(ctx context.Context, subject, sid, cid string) (listenerwire.CatchupContextRecord, uint64, error) {
	unknown := &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown}}
	msg, err := bus.LastBySubject(ctx, s.js, bus.Stream, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return listenerwire.CatchupContextRecord{}, 0, unknown
	}
	if err != nil {
		return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("read the newest record of %s: %w", subject, err)
	}
	for {
		record, err := contextRecordOf(msg, sid, cid)
		if err != nil {
			return listenerwire.CatchupContextRecord{}, 0, err
		}
		if record.Kind != listenerwire.CatchupContextOwnerRetirement {
			return record, msg.Sequence, nil
		}
		named := *record.NamedSeq
		// The record just before the retirement is at or after the record it names, when the
		// subject holds one there; else it is before that sequence.
		from := uint64(1)
		if named < msg.Sequence {
			from = named
		}
		before, err := s.recordBefore(ctx, subject, from, msg.Sequence)
		if err == nil && before == nil && from > 1 {
			before, err = s.recordBefore(ctx, subject, 1, from)
		}
		if err != nil {
			return listenerwire.CatchupContextRecord{}, 0, err
		}
		if before == nil {
			return listenerwire.CatchupContextRecord{}, 0, unknown
		}
		if before.Sequence == named {
			return record, msg.Sequence, nil
		}
		msg = before
	}
}

// recordBefore is the newest message of subject in ENVOY_NOTIFICATIONS at or after from and below
// seq, read forward at the stream's leader, one read for each message of the subject there; nil
// when the subject holds none there.
func (s *Service) recordBefore(ctx context.Context, subject string, from, seq uint64) (*jetstream.RawStreamMsg, error) {
	var last *jetstream.RawStreamMsg
	for next := from; next < seq; {
		msg, err := bus.NextBySubject(ctx, s.js, bus.Stream, subject, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the records of %s from %d: %w", subject, next, err)
		}
		if msg.Sequence >= seq {
			break
		}
		last, next = msg, msg.Sequence+1
	}
	return last, nil
}

// contextRecordOf is the context record msg holds, refused unless it decodes as one of session sid
// and context cid.
func contextRecordOf(msg *jetstream.RawStreamMsg, sid, cid string) (listenerwire.CatchupContextRecord, error) {
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextRecord](msg.Data)
	if err != nil {
		return record, fmt.Errorf("the message %d of %s is no context record: %w", msg.Sequence, msg.Subject, err)
	}
	if record.SessionID != sid || record.ContextID != cid {
		return record, fmt.Errorf("the record %d of %s names session %s and context %s", msg.Sequence, msg.Subject, record.SessionID, record.ContextID)
	}
	return record, nil
}
