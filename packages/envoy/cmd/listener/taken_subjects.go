package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func takenSubjects(session string) []string {
	agent := contracts.LegacyAgentSubject(session)
	return slices.DeleteFunc(bus.SessionOwnSubjects(session), func(subject string) bool {
		return strings.HasPrefix(subject, contracts.AgentTopicPrefix) && subject != agent
	})
}

var formLanes = [...]string{native.DispatchAgentPrefix, native.GithubMergeStatePrefix, native.BrokerWakePrefix, native.NoticePrefix}

type formMail struct {
	last  uint64
	forms map[string][]string
}

func listFormMail(ctx context.Context, client *bus.Client) (*formMail, error) {
	mail := &formMail{last: math.MaxUint64, forms: map[string][]string{}}
	for _, lane := range formLanes {
		subjects, last, err := client.StoredSubjects(ctx, lane+">")
		if err != nil {
			return nil, fmt.Errorf("list the subjects under %s: %w", lane, err)
		}
		mail.last = min(mail.last, last)
		for _, subject := range subjects {
			if form, ok := contracts.PerSessionFormOf(subject); ok {
				mail.forms[form.Session] = append(mail.forms[form.Session], subject)
			}
		}
	}
	return mail, nil
}

func (m *formMail) leavesOut(session, subject string) bool {
	return m != nil && !strings.HasPrefix(subject, contracts.AgentTopicPrefix) &&
		!slices.ContainsFunc(m.forms[session], func(form string) bool { return bus.SubjectContains(subject, form) })
}

func takenStart(ctx context.Context, client *bus.Client, session string, mail *formMail, read func(ctx context.Context, subject string) (bus.StoredMessage, error)) (uint64, error) {
	subjects := takenSubjects(session)
	var last uint64
	if mail != nil {
		last = mail.last
		subjects = slices.DeleteFunc(subjects, func(subject string) bool { return mail.leavesOut(session, subject) })
	} else {
		var err error
		if _, last, err = client.StreamIDAndLastSequence(ctx); err != nil && !errors.Is(err, bus.ErrNoStreamID) {
			return 0, fmt.Errorf("read the end of %s: %w", bus.Stream, err)
		}
	}
	owned := bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, session)
	first, err := bus.FirstStoredOf(subjects, math.MaxUint64, func(subject string) (bus.StoredMessage, error) { return read(owned, subject) })
	if err != nil || first == math.MaxUint64 {
		return 0, err
	}
	return min(first, last+1), nil
}

func lastTakenSequence(ctx context.Context, client *bus.Client, session string) (uint64, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, session)
	var last uint64
	for _, subject := range takenSubjects(session) {
		seq, err := client.LastStoredSequence(ctx, subject)
		if err != nil {
			return 0, fmt.Errorf("read the end of %s: %w", subject, err)
		}
		last = max(last, seq)
	}
	return last, nil
}

type takenSubjectScan struct {
	client   *bus.Client
	session  string
	subjects []string
	last     uint64
	horizon  uint64
	heads    []takenSubjectHead
}

type takenSubjectHead struct {
	message    bus.StoredMessage
	read, none bool
}

func newTakenSubjectScan(client *bus.Client, session string, last uint64, mail *formMail) *takenSubjectScan {
	subjects := takenSubjects(session)
	scan := &takenSubjectScan{client: client, session: session, subjects: subjects, last: last, horizon: last, heads: make([]takenSubjectHead, len(subjects))}
	if mail != nil {
		scan.horizon = mail.last
		for i, subject := range subjects {
			none := mail.leavesOut(session, subject)
			scan.heads[i] = takenSubjectHead{read: none, none: none}
		}
	}
	return scan
}

func (s *takenSubjectScan) next(ctx context.Context, from uint64) (bus.StoredMessage, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, s.session)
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
		for i := range s.heads {
			if err := s.read(ctx, i, from, true); err != nil {
				return bus.StoredMessage{}, err
			}
		}
		s.horizon = horizon
		first, found = s.first()
	}
	if !found {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return first, nil
}

func (s *takenSubjectScan) read(ctx context.Context, i int, from uint64, again bool) error {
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
	if !strings.HasPrefix(s.subjects[i], contracts.AgentTopicPrefix) {
		last, err := s.client.LastStoredSequence(ctx, s.subjects[i])
		if err != nil {
			return fmt.Errorf("read the end of %s: %w", s.subjects[i], err)
		}
		if last < from {
			*head = takenSubjectHead{read: true, none: true}
			return nil
		}
	}
	message, err := nextStoredThrough(ctx, s.client, s.subjects[i], from, s.last)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		*head = takenSubjectHead{read: true, none: true}
	case err != nil:
		return fmt.Errorf("read %s after %d: %w", s.subjects[i], from, err)
	default:
		*head = takenSubjectHead{read: true, message: message}
	}
	return nil
}

func nextStoredThrough(ctx context.Context, client *bus.Client, subject string, next, last uint64) (bus.StoredMessage, error) {
	stored, err := client.NextStoredMessage(ctx, subject, next)
	if err == nil && last != 0 && stored.Sequence > last {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return stored, err
}

func (s *takenSubjectScan) first() (bus.StoredMessage, bool) {
	var first bus.StoredMessage
	found := false
	for _, head := range s.heads {
		if !head.none && (!found || head.message.Sequence < first.Sequence) {
			first, found = head.message, true
		}
	}
	return first, found
}

func (s *takenSubjectScan) anyNone() bool {
	for _, head := range s.heads {
		if head.none {
			return true
		}
	}
	return false
}
