// The listener's rules for the four per-session forms (contracts.PerSessionFormOf), each of which
// carries copies for the one session its subject names: Dispatch's, the merge-state form, the
// broker's wake and the notice lane. Each is that session's own subject. Its consumer filters on
// its own forms (bus.SessionOwnSubjects), the durable path decides a form's copy for the session
// its subject names, and a takeover pass reads the previous session's own subjects in stream
// order.

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// formSession is the session subject names where it is one of the per-session forms, and whether
// subject lies under a form's prefix at all (contracts.UnderPerSessionFormPrefix). A subject under
// a prefix that names no session, with a token missing, one too many or one a form refuses,
// answers "" and true: it is no session's.
func formSession(subject string) (session string, underForm bool) {
	if !contracts.UnderPerSessionFormPrefix(subject) {
		return "", false
	}
	form, _ := contracts.PerSessionFormOf(subject)
	return form.Session, true
}

// formDelivery decides a copy stored on a per-session form for session, the one its subject names
// (listenerDeliveryHandler), as a copy on that session's agent subject is decided, whatever its
// envelope's topic: one whose envelope keeps a role's topic, as Dispatch's keep-again forward on
// its form does, as a stored forward (storedForwardDelivery), and every other as a message to the
// session (agentSubjectDelivery). Interest matching and the fan-out never see it.
func formDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, session string) {
	if strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix) {
		storedForwardDelivery(cfg, message, item, session)
		return
	}
	agentSubjectDelivery(cfg, message, item, session)
}

// dispatchFamilies is each family token of Dispatch's lane (bus.DispatchTopicPrefix) but its
// per-session form's (native.DispatchAgentPrefix), read from the families contracts.SubjectProject
// has a row for.
var dispatchFamilies = func() []string {
	var families []string
	for _, family := range contracts.SubjectProjectFamilies() {
		token, under := strings.CutPrefix(family, bus.DispatchTopicPrefix)
		token, wildcard := strings.CutSuffix(token, ".>")
		if under && wildcard && family != native.DispatchAgentPrefix+">" && !strings.Contains(token, ".") {
			families = append(families, token)
		}
	}
	return families
}()

// appendFollowFilters appends to filters what sessionID's consumer filters on for topic, a topic of
// its interest row: topic itself, unless it is a follow of Dispatch's lane with a wildcard family
// token (notifications.dispatch.*.<project>.>) that overlaps sessionID's own Dispatch form without
// containing it. The consumer's reduction would merge such a pair into a filter over all of
// Dispatch's lane, so it is followed as one filter for each family but the form's
// (dispatchFamilies): every event it covers but the copies on Dispatch's form, which the session's
// own form brings it when they are its own and which the relay withholds from it when they are
// another session's.
func appendFollowFilters(filters []string, sessionID, topic string) []string {
	rest, wildcardFamily := strings.CutPrefix(topic, bus.DispatchTopicPrefix+"*.")
	if !wildcardFamily {
		return append(filters, topic)
	}
	own := native.DispatchAgentPrefix + "*." + sessionID
	if !bus.SubjectsOverlap(topic, own) || bus.SubjectContains(topic, own) {
		return append(filters, topic)
	}
	for _, family := range dispatchFamilies {
		filters = append(filters, bus.DispatchTopicPrefix+family+"."+rest)
	}
	return filters
}

// lastOwnSequence is the highest last sequence over session's own subjects (bus.SessionOwnSubjects),
// and 0 where none holds a message.
func lastOwnSequence(ctx context.Context, client *bus.Client, session string) (uint64, error) {
	var last uint64
	for _, subject := range bus.SessionOwnSubjects(session) {
		seq, err := client.LastStoredSequence(ctx, subject)
		if err != nil {
			return 0, fmt.Errorf("read the end of %s: %w", subject, err)
		}
		last = max(last, seq)
	}
	return last, nil
}

// firstOwnStored is the lowest sequence read answers over session's own subjects
// (bus.SessionOwnSubjects), each read with read, and nats.ErrMsgNotFound where every read answers
// it.
func firstOwnStored(session string, read func(subject string) (bus.StoredMessage, error)) (uint64, error) {
	var first uint64
	for _, subject := range bus.SessionOwnSubjects(session) {
		stored, err := read(subject)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", subject, err)
		}
		if first == 0 || stored.Sequence < first {
			first = stored.Sequence
		}
	}
	if first == 0 {
		return 0, nats.ErrMsgNotFound
	}
	return first, nil
}

// ownSubjectScan reads a session's own subjects (bus.SessionOwnSubjects) in stream order, as one
// subject, for a takeover pass of the session: next answers the first message at or after a
// sequence on any of them. It keeps the next message it read on each subject until a step passes
// it, so a step reads again only the subjects whose kept message it passed. A subject that held
// nothing is read again only for a message past the end of the stream as the scan read it
// (horizon): a message stored on that subject after its read lies past that end too, so the scan
// never answers a message after one it passed over.
type ownSubjectScan struct {
	client   *bus.Client
	subjects []string
	// last bounds the scan, which answers no message past it; 0 bounds nothing.
	last uint64
	// horizon is the last sequence the stream held when the scan last read its end, which every
	// read that found nothing came after: last for a bounded scan, which answers nothing past it.
	horizon uint64
	heads   []ownSubjectHead
}

// ownSubjectHead is what the scan last read on one subject: the next message there, or none.
type ownSubjectHead struct {
	message    bus.StoredMessage
	read, none bool
}

func newOwnSubjectScan(client *bus.Client, session string, last uint64) *ownSubjectScan {
	subjects := bus.SessionOwnSubjects(session)
	return &ownSubjectScan{client: client, subjects: subjects, last: last, horizon: last, heads: make([]ownSubjectHead, len(subjects))}
}

// next is the first message at or after from on any of the scan's subjects, through last where the
// scan is bounded, and nats.ErrMsgNotFound where none holds one; from never goes down between
// calls. Any other error is a read's.
func (s *ownSubjectScan) next(ctx context.Context, from uint64) (bus.StoredMessage, error) {
	for i := range s.heads {
		if err := s.read(ctx, i, from, false); err != nil {
			return bus.StoredMessage{}, err
		}
	}
	first, found := s.first()
	if found && first.Sequence > s.horizon && s.anyNone() {
		_, horizon, err := s.client.StreamIDAndLastSequence(ctx)
		if err != nil && !errors.Is(err, bus.ErrNoStreamID) {
			return bus.StoredMessage{}, fmt.Errorf("read the end of %s: %w", bus.Stream, err)
		}
		s.horizon = horizon
		for i := range s.heads {
			if err := s.read(ctx, i, from, true); err != nil {
				return bus.StoredMessage{}, err
			}
		}
		first, found = s.first()
	}
	if !found {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return first, nil
}

// read reads subject i's next message at or after from where the scan holds none for it yet, or
// has passed the one it holds; a subject that held nothing is read again only where again is set.
func (s *ownSubjectScan) read(ctx context.Context, i int, from uint64, again bool) error {
	head := &s.heads[i]
	switch {
	case !head.read:
	case head.none:
		if !again {
			return nil
		}
	case head.message.Sequence >= from:
		return nil
	}
	message, err := nextStoredThrough(ctx, s.client, s.subjects[i], from, s.last)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		*head = ownSubjectHead{read: true, none: true}
	case err != nil:
		return fmt.Errorf("read %s after %d: %w", s.subjects[i], from, err)
	default:
		*head = ownSubjectHead{read: true, message: message}
	}
	return nil
}

// first is the lowest message the scan holds, and whether it holds one.
func (s *ownSubjectScan) first() (bus.StoredMessage, bool) {
	var first bus.StoredMessage
	found := false
	for _, head := range s.heads {
		if !head.none && (!found || head.message.Sequence < first.Sequence) {
			first, found = head.message, true
		}
	}
	return first, found
}

// anyNone reports whether a subject of the scan held nothing at its last read.
func (s *ownSubjectScan) anyNone() bool {
	for _, head := range s.heads {
		if head.none {
			return true
		}
	}
	return false
}
