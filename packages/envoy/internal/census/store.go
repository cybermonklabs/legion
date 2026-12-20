package census

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

var errStoreUnavailable = errors.New("the known-session bucket is not open")
var errStoreBound = errors.New("the census bucket reached its byte limit")

// knownBucketStore uses the bucket and census view the listener already opens and watches.
// Every write is conditional on the clock subject's last sequence; no record is ever deleted.
type knownBucketStore struct {
	bucket func() (bus.KeyValue, bool)
	rows   func(func(string, session.CensusRow))
	age    time.Duration
}

func (s *knownBucketStore) handle() (bus.KeyValue, error) {
	kv, open := s.bucket()
	if !open {
		return bus.KeyValue{}, errStoreUnavailable
	}
	return kv, nil
}

func (s *knownBucketStore) maxAge() time.Duration { return s.age }

func (s *knownBucketStore) readClock(ctx context.Context) (clockEntry, error) {
	kv, err := s.handle()
	if err != nil {
		return clockEntry{}, err
	}
	latest, _, err := bus.BoundedOn(ctx, kv, func() (bus.LatestEntry, error) { return kv.GetLatestFromLeader(ctx, clockKey) })
	if errors.Is(err, nats.ErrKeyNotFound) {
		return clockEntry{Revision: latest.Revision}, nil
	}
	if err != nil {
		return clockEntry{}, err
	}
	var record clockRecord
	if err := json.Unmarshal(latest.Entry.Value(), &record); err != nil || record.Version != 1 || !validToken(record.Owner) {
		return clockEntry{}, fmt.Errorf("the census clock at revision %d is not a clock record", latest.Revision)
	}
	return clockEntry{Record: record, Stored: latest.Entry.Created(), Revision: latest.Revision}, nil
}

func (s *knownBucketStore) writeClock(ctx context.Context, expected uint64, record clockRecord) (clockEntry, error) {
	kv, err := s.handle()
	if err != nil {
		return clockEntry{}, err
	}
	value, err := json.Marshal(record)
	if err != nil {
		return clockEntry{}, err
	}
	revision, _, err := bus.BoundedOn(ctx, kv, func() (uint64, error) { return kv.UpdateWithin(ctx, clockKey, value, expected) })
	if bus.IsCASConflict(err) {
		return clockEntry{}, errFenced
	}
	if err != nil {
		return clockEntry{}, storeBound(err)
	}
	stored, _, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetRevisionFromLeader(ctx, clockKey, revision) })
	if err != nil {
		return clockEntry{}, fmt.Errorf("read the stored time of census clock revision %d: %w", revision, err)
	}
	return clockEntry{Record: record, Stored: stored.Created(), Revision: revision}, nil
}

// load reads the existing census view once its watcher is Following, never a new watch or a
// per-key read of the leader. Its caller waits for the view to catch up before calling here.
func (s *knownBucketStore) load(ctx context.Context) (map[string]storedMark, error) {
	kv, err := s.handle()
	if err != nil {
		return nil, err
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	s.age = state.MaxAge
	marks := make(map[string]storedMark)
	s.rows(func(key string, row session.CensusRow) {
		if !strings.HasPrefix(key, statePrefix) {
			return
		}
		record, valid := decodeState(row.Value)
		if valid {
			marks[key] = storedMark{Record: record, Written: row.Written}
		}
	})
	return marks, nil
}

func (s *knownBucketStore) put(ctx context.Context, clock uint64, key string, record absenceRecord) error {
	value, err := record.encode()
	if err != nil {
		return err
	}
	kv, err := s.handle()
	if err != nil {
		return err
	}
	prefix := "$KV." + kv.Bucket() + "."
	msg := &nats.Msg{Subject: prefix + key, Data: value}
	_, _, err = bus.BoundedOn(ctx, kv, func() (*jetstream.PubAck, error) {
		return kv.Streams().PublishMsg(ctx, msg,
			jetstream.WithExpectStream("KV_"+kv.Bucket()),
			jetstream.WithExpectLastSequenceForSubject(clock, prefix+clockKey))
	})
	var api *jetstream.APIError
	if errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		return errFenced
	}
	return storeBound(err)
}

// JetStream's store-failed code covers other failures too; only its byte-limit description is
// the DiscardNew bound refusal (the same classification as bus.streamFull).
func storeBound(err error) error {
	var modern *jetstream.APIError
	var legacy *nats.APIError
	full := errors.As(err, &modern) && modern.ErrorCode == 10077 && modern.Description == "maximum bytes exceeded"
	full = full || errors.As(err, &legacy) && legacy.ErrorCode == 10077 && legacy.Description == "maximum bytes exceeded"
	if full {
		return fmt.Errorf("%w: %w", errStoreBound, err)
	}
	return err
}
