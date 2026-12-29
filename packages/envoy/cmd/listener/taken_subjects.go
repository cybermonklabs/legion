package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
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
	last       uint64
	lastStored time.Time
	forms      map[string][]string
}

func listFormMail(ctx context.Context, client *bus.Client) (*formMail, error) {
	filters := make([]string, 0, len(formLanes))
	for _, lane := range formLanes {
		filters = append(filters, lane+">")
	}
	return listMail(ctx, client, filters)
}

func listSessionMail(ctx context.Context, client *bus.Client, session string) (*formMail, error) {
	return listMail(ctx, client, slices.DeleteFunc(takenSubjects(session), func(subject string) bool {
		return strings.HasPrefix(subject, contracts.AgentTopicPrefix)
	}))
}

func listMail(ctx context.Context, client *bus.Client, filters []string) (*formMail, error) {
	mail := &formMail{last: math.MaxUint64, forms: map[string][]string{}}
	for _, filter := range filters {
		subjects, end, err := client.StoredSubjects(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("list the subjects under %s: %w", filter, err)
		}
		ctx = bus.WithStreamReach(ctx, end.Sequence)
		if end.Sequence < mail.last {
			mail.last, mail.lastStored = end.Sequence, end.Stored
		}
		for _, subject := range subjects {
			if form, ok := contracts.PerSessionFormOf(subject); ok {
				mail.forms[form.Session] = append(mail.forms[form.Session], subject)
			}
		}
	}
	return mail, nil
}

func (m *formMail) subjects(session string) []string {
	return append([]string{contracts.LegacyAgentSubject(session)}, m.forms[session]...)
}

func (m *formMail) settledPlace(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord) uint64 {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, takeoverPlaceWindow)
	defer cancel()
	first, err := cfg.client.FirstSequenceSince(ctx, m.lastStored.Add(-cmp.Or(cfg.placeAge, takeoverPlaceAge)))
	if err != nil {
		if !errors.Is(err, nats.ErrMsgNotFound) {
			cfg.logger.Warn(takeoverPlaceUnreadLine,
				slog.String("role", record.Role),
				slog.String("previous_session_id", record.Previous),
				slog.String("error", err.Error()))
		}
		return 0
	}
	return min(first, m.last+1)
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
	client  *bus.Client
	session string
	last    uint64
	mail    *formMail
	heads   []takenSubjectHead
}

type takenSubjectHead struct {
	subject string
	message bus.StoredMessage
	read    bool
}

func (h takenSubjectHead) holdsMessage() bool { return h.message.Sequence != 0 }

func newTakenSubjectScan(client *bus.Client, session string, last uint64, mail *formMail) *takenSubjectScan {
	scan := &takenSubjectScan{client: client, session: session, last: last}
	if mail != nil {
		scan.take(mail)
	}
	return scan
}

func (s *takenSubjectScan) take(mail *formMail) {
	heads := slices.DeleteFunc(s.heads, func(head takenSubjectHead) bool { return !head.holdsMessage() })
	for _, subject := range mail.subjects(s.session) {
		if !slices.ContainsFunc(heads, func(head takenSubjectHead) bool { return head.subject == subject }) {
			heads = append(heads, takenSubjectHead{subject: subject})
		}
	}
	s.mail, s.heads = mail, heads
}

func (s *takenSubjectScan) start(ctx context.Context, read func(ctx context.Context, subject string) (bus.StoredMessage, error)) (uint64, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, s.session)
	if s.mail == nil {
		if err := s.list(ctx); err != nil {
			return 0, err
		}
	}
	first, err := s.first(ctx, 0, read)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return 0, nil
	case err != nil:
		return 0, err
	}
	return min(first.Sequence, s.mail.last+1), nil
}

func (s *takenSubjectScan) next(ctx context.Context, from uint64) (bus.StoredMessage, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, s.session)
	if s.mail == nil {
		if err := s.list(ctx); err != nil {
			return bus.StoredMessage{}, err
		}
	}
	read := func(ctx context.Context, subject string) (bus.StoredMessage, error) {
		return s.client.NextStoredMessage(ctx, subject, from)
	}
	first, err := s.first(ctx, from, read)
	if err != nil {
		return bus.StoredMessage{}, err
	}
	younger, ended := s.younger(), s.mail.lastStored
	if younger.IsZero() && first.Sequence <= s.mail.last {
		return first, nil
	}
	if err := s.list(ctx); err != nil {
		return bus.StoredMessage{}, err
	}
	if !younger.IsZero() && !younger.After(s.mail.lastStored) {
		return bus.StoredMessage{}, fmt.Errorf("%w: a message inside the list that ended at %s was stored at %s", bus.ErrStreamWentBack, ended, younger)
	}
	return s.first(ctx, from, read)
}

func (s *takenSubjectScan) younger() time.Time {
	var earliest time.Time
	for _, head := range s.heads {
		stored := head.message.Time
		if head.message.Sequence <= s.mail.last && stored.After(s.mail.lastStored) && (earliest.IsZero() || stored.Before(earliest)) {
			earliest = stored
		}
	}
	return earliest
}

func (s *takenSubjectScan) list(ctx context.Context) error {
	for _, head := range s.heads {
		ctx = bus.WithStreamReach(ctx, head.message.Sequence)
	}
	mail, err := listSessionMail(ctx, s.client, s.session)
	if err != nil {
		return err
	}
	s.take(mail)
	return nil
}

func (s *takenSubjectScan) first(ctx context.Context, from uint64, read func(ctx context.Context, subject string) (bus.StoredMessage, error)) (bus.StoredMessage, error) {
	ctx = bus.WithStreamReach(ctx, s.mail.last)
	var first bus.StoredMessage
	for i := range s.heads {
		head := &s.heads[i]
		if !head.read || head.holdsMessage() && head.message.Sequence < from {
			message, err := read(ctx, head.subject)
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				return bus.StoredMessage{}, fmt.Errorf("read %s: %w", head.subject, err)
			}
			if s.last != 0 && message.Sequence > s.last {
				message = bus.StoredMessage{}
			}
			head.message, head.read = message, true
		}
		if head.holdsMessage() && (first.Sequence == 0 || head.message.Sequence < first.Sequence) {
			first = head.message
		}
	}
	if first.Sequence == 0 {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return first, nil
}
