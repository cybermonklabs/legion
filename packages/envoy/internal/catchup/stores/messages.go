package stores

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MessageReading binds stored message facts to the identity and bounds observed after the read.
type MessageReading struct {
	Value bus.StreamValue
	Info  bus.StreamInfo
}

// ListWrite retains competing facts without deciding list order or recovery across losses.
type ListWrite struct {
	WriteOutcome
	Revision   uint64
	StoreID    string
	Current    MessageReading
	WriteError error
}

// ReadLog reads only seq from the log. A missing or substituted number proves no deletion. A message with a broken
// header comes together with bus.ErrBrokenHeader.
func (s *Store) ReadLog(ctx context.Context, seq uint64) (bus.ExactReading, error) {
	return s.readExact(ctx, bus.Stream, seq)
}

func (s *Store) readExact(ctx context.Context, stream string, seq uint64) (bus.ExactReading, error) {
	if seq == 0 {
		return bus.ExactReading{}, errors.New("stores: an exact read needs a sequence above zero")
	}
	got, after, err := settledRead(ctx, s, stream, func(api bus.JetStreamAPI, _ bus.StreamInfo) (readFacts[bus.ExactReading], error) {
		got, err := bus.ReadExactValue(ctx, api, stream, seq)
		return readFacts[bus.ExactReading]{value: got, last: max(got.Value.Seq, got.ReturnedSequence)}, err
	})
	got.Info = after
	return got, err
}

// ReadCIEvent asks once for the CI event at seq. The login may ask that store for nothing else, so no identity and no
// bounds come with it: the caller compares what it gets with the reference that named seq.
func (s *Store) ReadCIEvent(ctx context.Context, seq uint64) (bus.StreamValue, error) {
	got, err := bus.ReadExactValue(ctx, s.api, cievidence.CopiesStream, seq)
	return got.Value, err
}

// ReadMailbox reads only seq from the mailboxes. Identity and bounds accompany a missing number.
func (s *Store) ReadMailbox(ctx context.Context, seq uint64) (bus.ExactReading, error) {
	return s.readExact(ctx, native.MailboxStream, seq)
}

// ReadList reads the session's newest list at the leader, never by searching old log blocks.
func (s *Store) ReadList(ctx context.Context, session string) (MessageReading, error) {
	if !validSession(session) {
		return MessageReading{}, fmt.Errorf("stores: %q is not a native session id", session)
	}
	return s.readNewest(ctx, bus.Stream, native.SessionListPrefix+session)
}

func newest(ctx context.Context, stream, subject string) func(bus.JetStreamAPI, bus.StreamInfo) (readFacts[bus.StreamValue], error) {
	return func(api bus.JetStreamAPI, _ bus.StreamInfo) (readFacts[bus.StreamValue], error) {
		value, err := bus.LastValue(ctx, api, stream, subject, "catchup")
		return readFacts[bus.StreamValue]{value: value, last: value.Seq}, err
	}
}

func (s *Store) readNewest(ctx context.Context, stream, subject string) (MessageReading, error) {
	value, after, err := settledRead(ctx, s, stream, newest(ctx, stream, subject))
	if err != nil {
		return MessageReading{}, err
	}
	return MessageReading{Value: value, Info: after}, nil
}

// WriteList uses the entry's stable write identity to recognize any earlier unanswered try.
// WriteBefore names the entry the writer built on, not the entry now at the condition's number.
func (s *Store) WriteList(ctx context.Context, publishTimeout time.Duration, session, storeID string, after uint64, entry listentry.Entry, priorUnanswered bool) (ListWrite, error) {
	if !validSession(session) {
		return ListWrite{}, fmt.Errorf("stores: %q is not a native session id", session)
	}
	if entry.Before != after {
		return ListWrite{}, errors.New("stores: list predecessor differs from its publish condition")
	}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		return ListWrite{}, err
	}
	info, err := s.settledInfo(ctx, bus.Stream)
	if err != nil {
		return ListWrite{}, err
	}
	if storeID == "" || storeID != info.ID {
		return ListWrite{}, bus.ErrStreamIdentityChanged
	}
	if after > info.State.LastSeq {
		return ListWrite{}, bus.ErrStreamWentBack
	}
	subject := native.SessionListPrefix + session
	if after == 0 {
		found, err := bus.ReadSubject(ctx, s.api, bus.Stream, subject, "catchup")
		if err != nil {
			if errors.Is(err, bus.ErrUnreadableSubject) {
				if _, settled := s.settledInfo(ctx, bus.Stream); settled != nil {
					return ListWrite{}, settled
				}
			}
			return ListWrite{}, err
		}
		if found.Listed {
			current, readErr := s.ReadList(ctx, session)
			if errors.Is(readErr, ErrRecoveryNotSettled) {
				return ListWrite{}, readErr
			}
			if readErr == nil && current.Info.ID != storeID {
				return ListWrite{Current: current}, bus.ErrStreamIdentityChanged
			}
			own := readErr == nil && ownList(current, entry.Write, after)
			return ListWrite{WriteOutcome: writeOutcome(jetstream.ErrKeyRevisionMismatch, own, priorUnanswered), Revision: current.Value.Seq, StoreID: storeID, Current: current, WriteError: bus.ErrSubjectExists}, readErr
		}
	}
	publishing, cancel, err := publishContext(ctx, publishTimeout)
	if err != nil {
		return ListWrite{}, err
	}
	seq, writeErr := s.publish(publishing, bus.Stream, func(conn *nats.Conn) (uint64, error) {
		current, err := s.settledInfo(publishing, bus.Stream)
		if err != nil {
			return 0, err
		}
		if current.ID != storeID {
			return 0, bus.ErrStreamIdentityChanged
		}
		if current.State.LastSeq < info.State.LastSeq {
			return 0, bus.ErrStreamWentBack
		}
		return kvpublish.UpdateHeaders(publishing, conn, bus.Stream, subject, body, header, after)
	})
	cancel()
	if errors.Is(writeErr, ErrRecoveryNotSettled) {
		return ListWrite{}, writeErr
	}
	got := ListWrite{WriteOutcome: writeOutcome(writeErr, false, priorUnanswered), Revision: seq, StoreID: storeID, WriteError: writeErr}
	if writeErr == nil {
		return got, nil
	}
	current, err := s.ReadList(ctx, session)
	if errors.Is(err, ErrRecoveryNotSettled) {
		return ListWrite{}, err
	}
	got.Current = current
	if err != nil {
		return got, err
	}
	got.Revision = current.Value.Seq
	if current.Info.ID != storeID {
		return got, bus.ErrStreamIdentityChanged
	}
	got.WriteOutcome = writeOutcome(writeErr, ownList(current, entry.Write, after), priorUnanswered)
	return got, nil
}

func ownList(current MessageReading, write string, after uint64) bool {
	if current.Value.Seq <= after {
		return false
	}
	header, err := nats.DecodeHeadersMsg(current.Value.Header)
	if err != nil {
		return false
	}
	var values []string
	for name, next := range header {
		if strings.EqualFold(name, listentry.HeaderWrite) {
			values = append(values, next...)
		}
	}
	return len(values) == 1 && values[0] == write
}

// MissingNumber reports a leader miss or a substituted number, neither of which proves loss.
func MissingNumber(err error) bool {
	return errors.Is(err, bus.ErrNoMessage) || errors.Is(err, bus.ErrWrongSequence)
}
