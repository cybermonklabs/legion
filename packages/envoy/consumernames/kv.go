package consumernames

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

const SessionBucket = "envoy_session_consumers"

const SentinelKey = "envoy.bucket"

func SessionBucketConfig(replicas int) jetstream.KeyValueConfig {
	return jetstream.KeyValueConfig{
		Bucket:      SessionBucket,
		Description: "Envoy session consumers' selection records: each session's current consumer name",
		History:     1,
		Storage:     jetstream.FileStorage,
		Replicas:    max(replicas, 1),
	}
}

func CreateSessionBucket(ctx context.Context, conn *nats.Conn, request Requester, replicas int, state StoreState) (*KVStore, error) {
	if _, err := ownSentinel(state, SentinelKey, SessionFamily); err != nil {
		return nil, fmt.Errorf("consumer names: %s: %w", SessionBucket, err)
	}
	return createBucket(ctx, conn, request, SessionBucketConfig(replicas), state)
}

const createBucketWait = 30 * time.Second

func createBucket(ctx context.Context, conn *nats.Conn, request Requester, config jetstream.KeyValueConfig, state StoreState) (*KVStore, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	if _, err := js.CreateKeyValue(ctx, config); err != nil {
		eventline.APIError("createBucket", "STREAM.CREATE", err)
		return nil, fmt.Errorf("consumer names: create %s: %w", config.Bucket, err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, createBucketWait)
		defer cancel()
	}
	store := newKVStore(config.Bucket, request)
	_, _, err = untilAnswered(ctx, config.Bucket, func() ([]byte, uint64, error) { return store.last(ctx, SentinelKey) })
	if err != nil && !errors.Is(err, ErrNoRecord) && !errors.Is(err, ErrRecordDeleted) {
		return nil, err
	}
	_, _, err = untilAnswered(ctx, config.Bucket, func() ([]byte, uint64, error) {
		revision, err := store.WriteSentinel(ctx, state, 0)
		return nil, revision, err
	})
	if err != nil {
		return nil, err
	}
	return store, nil
}

func untilAnswered(ctx context.Context, bucket string, attempt func() ([]byte, uint64, error)) ([]byte, uint64, error) {
	for {
		data, revision, err := attempt()
		if !errors.Is(err, ErrNoStore) && !errors.Is(err, nats.ErrNoResponders) {
			return data, revision, err
		}
		if sleep(ctx, 50*time.Millisecond) != nil {
			return nil, 0, fmt.Errorf("consumer names: %s did not answer after its create: %w", bucket, err)
		}
	}
}

// Requester sends a selection store's requests to the stream. CreateIfAbsent is the guard of a
// write that expects its subject empty (the bus's CreateIfAbsent): it sends write only where the
// stream's leader finds subject empty, at expected 0 where it lists no message and at a delete or
// purge marker's sequence over one, and answers an error matching ErrConflict where subject holds a
// value and one matching ErrWriteUnknown where the stream refused write and subject then holds no
// value; a subject the leader lists but cannot read sends nothing and answers another error.
type Requester interface {
	Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
	CreateIfAbsent(ctx context.Context, stream, subject, writer string, write func(ctx context.Context, expected uint64) (uint64, error)) (uint64, error)
}

// RecordWriter is the writer label (envoy_unreadable_subject_total's writer) of a selection
// record's first write, which goes through Requester.CreateIfAbsent.
const RecordWriter = "consumer_name"

type KVStore struct {
	bucket  string
	request Requester
	timeout time.Duration
}

func NewKVStore(request Requester) *KVStore {
	return newKVStore(SessionBucket, request)
}

func newKVStore(bucket string, request Requester) *KVStore {
	return &KVStore{bucket: bucket, request: request, timeout: 5 * time.Second}
}

func (s *KVStore) Bucket() string { return s.bucket }

const kvOperationHeader = "KV-Operation"

func (s *KVStore) State(ctx context.Context) (StoreState, error) {
	state, _, err := s.sentinel(ctx)
	return state, err
}

func (s *KVStore) sentinel(ctx context.Context) (StoreState, uint64, error) {
	data, revision, err := s.last(ctx, SentinelKey)
	if errors.Is(err, ErrNoRecord) || errors.Is(err, ErrRecordDeleted) {
		return StoreState{}, 0, fmt.Errorf("%w: the bucket %s holds no %s", ErrNoSentinel, s.bucket, SentinelKey)
	}
	if err != nil {
		return StoreState{}, 0, err
	}
	_, state, _, err := DecodeKVValue(SentinelKey, data)
	if err != nil {
		return StoreState{}, 0, fmt.Errorf("%w (the bucket %s, sequence %d)", err, s.bucket, revision)
	}
	return state, revision, nil
}

func (s *KVStore) Read(ctx context.Context, logical string) (Record, uint64, error) {
	if err := recordKey(logical); err != nil {
		return Record{}, 0, err
	}
	data, revision, err := s.last(ctx, logical)
	if err != nil {
		return Record{}, 0, err
	}
	record, _, _, err := DecodeKVValue(logical, data)
	if err != nil {
		return Record{}, 0, fmt.Errorf("%w (the bucket %s, sequence %d)", err, s.bucket, revision)
	}
	return record, revision, nil
}

func (s *KVStore) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	if err := recordKey(logical); err != nil {
		return 0, err
	}
	record.Key = logical
	data, err := EncodeRecord(record)
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		return s.create(ctx, logical, data)
	}
	return s.put(ctx, logical, data, revision)
}

func (s *KVStore) create(ctx context.Context, key string, data []byte) (uint64, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	return s.request.CreateIfAbsent(ctx, s.stream(), s.subject(key), RecordWriter, func(ctx context.Context, expected uint64) (uint64, error) {
		return s.put(ctx, key, data, expected)
	})
}

func recordKey(logical string) error {
	if logical == SentinelKey {
		return fmt.Errorf("%w: %q is the sentinel's key, no record's", ErrInvalidKey, logical)
	}
	return nil
}

func (s *KVStore) WriteSentinel(ctx context.Context, state StoreState, revision uint64) (uint64, error) {
	data, err := EncodeSentinel(state, SentinelKey, SessionFamily)
	if err != nil {
		return 0, fmt.Errorf("consumer names: the bucket %s's %s: %w", s.bucket, SentinelKey, err)
	}
	return s.put(ctx, SentinelKey, data, revision)
}

func (s *KVStore) EndReplay(ctx context.Context, held func(name string) bool) (bool, error) {
	state, revision, err := s.sentinel(ctx)
	if err != nil {
		return false, err
	}
	if state.ReplayFrom == 0 {
		return true, nil
	}
	for _, orphan := range state.Orphans {
		if held(orphan) {
			return false, nil
		}
	}
	state.ReplayFrom, state.Orphans = 0, nil
	if _, err := s.WriteSentinel(ctx, state, revision); err != nil {
		return false, err
	}
	return true, nil
}

func (s *KVStore) subject(key string) string { return "$KV." + s.bucket + "." + key }

func (s *KVStore) stream() string { return "KV_" + s.bucket }

func (s *KVStore) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, s.timeout)
}

func (s *KVStore) last(ctx context.Context, key string) ([]byte, uint64, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	body, err := json.Marshal(struct {
		LastBySubject string `json:"last_by_subj"`
	}{s.subject(key)})
	if err != nil {
		return nil, 0, err
	}
	reply, err := s.request.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET." + s.stream(), Data: body})
	if err != nil {
		return nil, 0, fmt.Errorf("consumer names: read %s from %s: %w", key, s.stream(), err)
	}
	var response struct {
		Message *struct {
			Subject string `json:"subject"`
			Seq     uint64 `json:"seq"`
			Header  []byte `json:"hdrs"`
			Data    []byte `json:"data"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return nil, 0, fmt.Errorf("consumer names: read the answer for %s from %s: %w", key, s.stream(), err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("KVStore.last", "STREAM.MSG.GET", int(response.Error.ErrorCode))
	}
	switch {
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return nil, 0, ErrNoRecord
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return nil, 0, fmt.Errorf("%w: %s (%w)", ErrNoStore, s.stream(), response.Error)
	case response.Error != nil:
		return nil, 0, fmt.Errorf("consumer names: read %s from %s: %w", key, s.stream(), response.Error)
	case response.Message == nil:
		return nil, 0, fmt.Errorf("consumer names: the answer for %s from %s holds no message", key, s.stream())
	case response.Message.Subject != s.subject(key):
		return nil, 0, fmt.Errorf("consumer names: the read of %s from %s was answered with the newest message of %s", key, s.stream(), response.Message.Subject)
	}
	if len(response.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(response.Message.Header)
		if err != nil {
			return nil, 0, fmt.Errorf("consumer names: read %s's header from %s: %w", key, s.stream(), err)
		}
		if op := header.Get(kvOperationHeader); op == "DEL" || op == "PURGE" {
			return nil, 0, fmt.Errorf("%w: %s's last message in %s is a %s marker", ErrRecordDeleted, key, s.bucket, op)
		}
	}
	return response.Message.Data, response.Message.Seq, nil
}

func (s *KVStore) put(ctx context.Context, key string, data []byte, revision uint64) (uint64, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	msg := &nats.Msg{Subject: s.subject(key), Header: nats.Header{}, Data: data}
	msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
	reply, err := s.request.Request(ctx, msg)
	if err != nil {
		return 0, fmt.Errorf("consumer names: write %s to %s: %w", key, s.bucket, err)
	}
	var ack struct {
		Seq   uint64              `json:"seq"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &ack); err != nil {
		return 0, fmt.Errorf("consumer names: read the acknowledgement of %s's write to %s: %w", key, s.bucket, err)
	}
	switch {
	case ack.Error != nil && (ack.Error.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
		ack.Error.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant):
		return 0, fmt.Errorf("%w: %s in %s is past revision %d (%w)", ErrConflict, key, s.bucket, revision, ack.Error)
	case ack.Error != nil:
		return 0, fmt.Errorf("consumer names: write %s to %s: %w", key, s.bucket, ack.Error)
	case ack.Seq == 0:
		return 0, fmt.Errorf("consumer names: the write of %s to %s was acknowledged with no sequence", key, s.bucket)
	}
	return ack.Seq, nil
}
