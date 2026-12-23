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

// A subject under a form's prefix that names no session answers "" and true: it is no session's.
func formSession(subject string) (session string, underForm bool) {
	if !contracts.UnderPerSessionFormPrefix(subject) {
		return "", false
	}
	form, _ := contracts.PerSessionFormOf(subject)
	return form.Session, true
}

// Dispatch's keep-again forward on its form keeps a role's topic in the envelope.
func formDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, session string) {
	if strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix) {
		storedForwardDelivery(cfg, message, item, session)
		return
	}
	agentSubjectDelivery(cfg, message, item, session)
}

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

// A follow of Dispatch's lane with a wildcard family token that overlaps sessionID's own Dispatch
// form without containing it is followed as one filter for each family but the form's: the
// consumer's reduction would merge the pair into a filter over all of Dispatch's lane.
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

// ownSubjectScan reads a session's own subjects in stream order, as one subject. A subject that
// held nothing is read again only for a message past the end of the stream as the scan last read
// it (horizon): a message stored there after that read lies past that end too, so the scan never
// answers a message after one it passed over.
type ownSubjectScan struct {
	client   *bus.Client
	subjects []string
	last     uint64 // 0 bounds nothing
	horizon  uint64
	heads    []ownSubjectHead
}

type ownSubjectHead struct {
	message    bus.StoredMessage
	read, none bool
}

func newOwnSubjectScan(client *bus.Client, session string, last uint64) *ownSubjectScan {
	subjects := bus.SessionOwnSubjects(session)
	return &ownSubjectScan{client: client, subjects: subjects, last: last, horizon: last, heads: make([]ownSubjectHead, len(subjects))}
}

// from never goes down between calls.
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

func (s *ownSubjectScan) anyNone() bool {
	for _, head := range s.heads {
		if head.none {
			return true
		}
	}
	return false
}
