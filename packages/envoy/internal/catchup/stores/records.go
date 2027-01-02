package stores

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/topology"
)

const recordsStream = "KV_" + topology.SessionRecordsBucket
const recordsSubject = "$KV." + topology.SessionRecordsBucket + "."

// ErrRecordsSettings refuses settings that invalidate the records' bounds or conditional writes.
var ErrRecordsSettings = errors.New("stores: the session records have unsafe settings")

// Record is a key's exact stored bytes and conditional revision under one store and the same connections.
// A zero revision means the leader's index confirms no entry. A marker retains its own revision.
type Record struct {
	Key      string
	StoreID  string
	Recovery Recovery
	Value    bus.StreamValue

	connection reconnects
}

// RecordWrite retains the observed record even when the operation's outcome remains unknown.
type RecordWrite struct {
	WriteOutcome
	Revision   uint64
	StoreID    string
	Current    Record
	WriteError error
}

// ReadRecord reads one key at the leader, preserving its body, header block and stored time. Where the leader returns
// nothing for a session's key, its index settles that with one question for all keys of the session. That answer serves
// the other reads and first writes of the Store, which lives for one call. A key that was found, that an answer named, or
// for which the Store has sent a write, needs a new one each time.
func (s *Store) ReadRecord(ctx context.Context, key string) (Record, error) {
	return s.readRecord(ctx, key, false)
}

func (s *Store) readRecord(ctx context.Context, key string, again bool) (Record, error) {
	connection := s.connection()
	value, err := s.openRecord(ctx, key, again)
	if err != nil {
		return Record{}, err
	}
	after, err := s.recordsInfo(ctx)
	if err != nil {
		return Record{}, err
	}
	return s.settledRecord(value, after, connection)
}

func (s *Store) openRecord(ctx context.Context, key string, again bool) (openedKey, error) {
	if err := concreteKey(key); err != nil {
		return openedKey{}, err
	}
	if err := checkRecordSize(key, nil); err != nil {
		return openedKey{}, err
	}
	var asked *bus.SubjectIndex
	value, err := openRead(ctx, s, recordsStream, func(api bus.JetStreamAPI, before bus.StreamInfo) (got readFacts[bus.StreamValue], err error) {
		got, asked, err = s.lastRecord(ctx, api, key, before.ID, again)
		return got, err
	})
	return openedKey{openedRead: value, key: key, asked: asked}, err
}

func (s *Store) settledRecord(value openedKey, after bus.StreamInfo, connection reconnects) (Record, error) {
	if err := value.settledBy(after); err != nil {
		return Record{}, err
	}
	if err := s.sameConnection(connection); err != nil {
		return Record{}, err
	}
	if value.asked != nil {
		_, session, _ := strings.Cut(value.key, ".")
		s.absences.note(session, *value.asked, connection)
	}
	return Record{Key: value.key, StoreID: after.ID, Recovery: RecoveryOf(after), Value: value.got.value, connection: connection}, nil
}

func (s *Store) beforeRecordsInfo(ctx context.Context) (bus.StreamInfo, error) {
	info, err := s.beforeInfo(ctx, recordsStream)
	if err != nil {
		return bus.StreamInfo{}, err
	}
	if checkRecordsSettings(info.Config) != nil {
		return s.recordsInfo(ctx)
	}
	return info, nil
}

func (s *Store) recordsInfo(ctx context.Context) (bus.StreamInfo, error) {
	info, err := s.afterInfo(ctx, recordsStream)
	if err != nil {
		return bus.StreamInfo{}, err
	}
	if err := checkRecordsSettings(info.Config); err != nil {
		return bus.StreamInfo{}, err
	}
	return info, nil
}

// WriteRecord preserves the caller's exact bytes. priorUnanswered includes earlier tries of this operation.
func (s *Store) WriteRecord(ctx context.Context, publishTimeout time.Duration, at Record, value []byte, priorUnanswered bool) (RecordWrite, error) {
	if err := checkRecordSize(at.Key, value); err != nil {
		return RecordWrite{}, err
	}
	if _, err := versioned(value); err != nil {
		return RecordWrite{}, err
	}
	if len(at.Value.Data) != 0 {
		if _, err := versioned(at.Value.Data); err != nil {
			return RecordWrite{}, err
		}
	}
	return s.changeRecord(ctx, publishTimeout, at, value, false, priorUnanswered, func(ctx context.Context, revision uint64) (uint64, error) {
		return s.publish(ctx, recordsStream, func(conn *nats.Conn) (uint64, error) {
			return kvpublish.Update(ctx, conn, recordsSubject+at.Key, value, revision)
		})
	})
}

// DeleteRecord deletes only the revision read in at, retaining any competitor's current facts.
func (s *Store) DeleteRecord(ctx context.Context, publishTimeout time.Duration, at Record, priorUnanswered bool) (RecordWrite, error) {
	if at.Value.Seq == 0 {
		return RecordWrite{}, errors.New("stores: a conditional delete needs a stored revision")
	}
	if len(at.Value.Data) != 0 {
		if _, err := versioned(at.Value.Data); err != nil {
			return RecordWrite{}, err
		}
	}
	return s.changeRecord(ctx, publishTimeout, at, nil, true, priorUnanswered, func(ctx context.Context, revision uint64) (uint64, error) {
		return s.publish(ctx, recordsStream, func(conn *nats.Conn) (uint64, error) {
			return 0, kvpublish.Delete(ctx, conn, recordsSubject+at.Key, revision)
		})
	})
}

func (s *Store) changeRecord(ctx context.Context, publishTimeout time.Duration, at Record, value []byte, deleting, priorUnanswered bool, write func(context.Context, uint64) (uint64, error)) (RecordWrite, error) {
	if err := concreteKey(at.Key); err != nil {
		return RecordWrite{}, err
	}
	if err := checkRecordSize(at.Key, nil); err != nil {
		return RecordWrite{}, err
	}
	if err := s.sameConnection(at.connection); err != nil {
		return RecordWrite{}, err
	}
	revision, held := at.Value.Seq, false
	_, absent := s.absences.of(at.Key, at.StoreID, s.connection())
	if revision == 0 && !absent {
		found, err := bus.ReadSubject(ctx, s.api, recordsStream, recordsSubject+at.Key, "catchup")
		if err != nil {
			return RecordWrite{}, err
		}
		revision, held = found.Seq, found.Listed && !found.Marker
	}
	info, err := s.recordsInfo(ctx)
	if err != nil {
		return RecordWrite{}, err
	}
	if at.StoreID == "" || at.StoreID != info.ID {
		return RecordWrite{}, bus.ErrStreamIdentityChanged
	}
	if held {
		current, err := s.ReadRecord(ctx, at.Key)
		if err != nil {
			return RecordWrite{}, err
		}
		if current.StoreID != at.StoreID {
			return RecordWrite{Current: current}, bus.ErrStreamIdentityChanged
		}
		own := !deleting && !current.Value.Marker && bytes.Equal(current.Value.Data, value)
		return RecordWrite{WriteOutcome: writeOutcome(jetstream.ErrKeyRevisionMismatch, own, priorUnanswered), Revision: current.Value.Seq, StoreID: at.StoreID, Current: current, WriteError: bus.ErrSubjectExists}, nil
	}
	if revision > info.State.LastSeq {
		return RecordWrite{}, bus.ErrStreamWentBack
	}
	publishing, cancel, err := publishContext(ctx, publishTimeout)
	if err != nil {
		return RecordWrite{}, err
	}
	s.absences.disprove(at.Key)
	seq, writeErr := write(publishing, revision)
	cancel()
	got := RecordWrite{WriteOutcome: writeOutcome(writeErr, false, priorUnanswered), Revision: seq, StoreID: at.StoreID, WriteError: writeErr}
	if writeErr == nil {
		return got, nil
	}
	current, err := s.ReadRecord(ctx, at.Key)
	got.Current = current
	if err != nil {
		return got, fmt.Errorf("stores: reread record %s after its write: %w", at.Key, err)
	}
	got.Revision = current.Value.Seq
	if current.StoreID != at.StoreID {
		return got, bus.ErrStreamIdentityChanged
	}
	own := !deleting && current.Value.Seq > revision && !current.Value.Marker && bytes.Equal(current.Value.Data, value)
	got.WriteOutcome = writeOutcome(writeErr, own, priorUnanswered)
	return got, nil
}
