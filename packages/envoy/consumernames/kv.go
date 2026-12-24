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

	"github.com/sjawhar/envoy/topology"
)

// SessionBucket is the KV bucket that holds the session family's selection records, one key per
// session id, and its sentinel (SentinelKey): the topology's row of it
// (topology.SessionConsumersBucket). No running writer creates it: the topology apply does, or the
// operator's create-bucket, and the listener opens it by lookup only.
const SessionBucket = topology.SessionConsumersBucket

// SentinelKey is the key of a KV store's sentinel (StoreState). It holds a '.', which no logical
// name holds (CheckKey), so it is a system key. create-bucket writes it when it first creates the
// bucket; while it is absent every call is refused (ErrNoSentinel), so a bucket recreated empty
// never makes a lost record look like a new key.
const SentinelKey = "envoy.bucket"

// RecordTTL is the Nats-TTL every write of a record to SessionBucket carries (KVStore.Write), a
// session's and a listener durable's alike: 30 days, the age envoy_known_sessions keeps a session
// known for (session.KnownSessionRetention, internal/bus.KnownSessionBucketMaxAge), for the same
// reason, so a session gone for good leaves no record behind. This package cannot import either,
// which import it; topology's TestTheSessionConsumersRowTakesAThirtyDayKeyTTL holds the two equal.
// The sentinel and the hold barrier carry none: an expired sentinel would refuse every call
// (ErrNoSentinel). A record that expires is a key never written, which a session's next call
// creates afresh by its family's first-create rule.
const RecordTTL = 30 * 24 * time.Hour

// RecordRenewAge is how old a record's last write may grow before its owner writes it again as it
// is (Names.RecordLastFloor, Names.Renew): half of RecordTTL, so a live record is renewed long
// before it expires.
const RecordRenewAge = RecordTTL / 2

// MaxRecordBytes is the longest record's JSON KVStore writes (Write refuses a longer one, as
// ErrRecordTooLarge), the bound on every record's value in SessionBucket that the topology row's
// size states. It holds the longest record the families write with room to spare: a listener
// durable's key at its longest, every consumer name at the server's 255 bytes, the most retired
// and abandoned names (MaxRetired), and an operation, a last floor and a restore all set
// (TestTheLongestRecordFitsTheRecordBound). The sentinel keeps no such bound: its orphan list is
// a recovery's, which no code caps, and the hub's maximum payload bounds it.
const MaxRecordBytes = 8 << 10

// SessionBucketConfig is the stream configuration SessionBucket is created with, at replicas
// copies: the topology row's (topology.SessionConsumersBucket's Config), the one the topology
// apply makes, but for its copies. One value a key, kept with no age, on file storage, and a
// per-message TTL allowed (AllowMsgTTL) with no subject delete-marker TTL, so a record that
// expires leaves with no marker. nats.go's KeyValueConfig cannot say that, since it allows a
// per-message TTL only beside a marker TTL (LimitMarkerTTL), so the bucket is created as its
// stream (createBucket).
func SessionBucketConfig(replicas int) jetstream.StreamConfig {
	return bucketConfig(SessionBucket, replicas)
}

// bucketConfig is SessionBucketConfig under bucket's name: the stream KV_<bucket> on the subjects
// $KV.<bucket>.>, which a test of createBucket makes under other names. The row's configuration is
// nats.go's legacy type, whose JSON is the server's as the jetstream package's is, so it converts
// through it whole; a row the conversion cannot read is a program's error.
func bucketConfig(bucket string, replicas int) jetstream.StreamConfig {
	for _, row := range topology.Declared() {
		if row.Bucket == nil || row.Bucket.Bucket != SessionBucket {
			continue
		}
		data, err := json.Marshal(row.Config())
		if err != nil {
			panic(fmt.Sprintf("consumernames: the topology row of %s: %v", SessionBucket, err))
		}
		var config jetstream.StreamConfig
		if err := json.Unmarshal(data, &config); err != nil {
			panic(fmt.Sprintf("consumernames: the topology row of %s: %v", SessionBucket, err))
		}
		config.Name, config.Subjects = "KV_"+bucket, []string{"$KV." + bucket + ".>"}
		config.Replicas = max(replicas, 1)
		return config
	}
	panic("consumernames: the topology declares no row of " + SessionBucket)
}

// CreateSessionBucket creates SessionBucket at replicas copies (SessionBucketConfig) and writes
// its sentinel state, as the operator's create-bucket does before the cutover, and answers a
// KVStore of it that sends its requests through request. A connection no bus client owns sends
// them through bus.ConnRequester, so each ends at the connection's loss. The sentinel names
// SessionFamily (WriteSentinel): a state that names another family is refused before the bucket is
// created, since this bucket is the session family's alone. A bucket that exists already is
// refused, since no writer may adopt a bucket another may own. The sentinel is written only once
// the new stream answers, within ctx's deadline, else createBucketWait (createBucket).
func CreateSessionBucket(ctx context.Context, conn *nats.Conn, request Requester, replicas int, state StoreState) (*KVStore, error) {
	if _, err := ownSentinel(state, SentinelKey, SessionFamily); err != nil {
		return nil, fmt.Errorf("consumer names: %s: %w", SessionBucket, err)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	return createBucket(ctx, conn, request, SessionBucketConfig(replicas), state)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	return createBucket(ctx, conn, SessionBucketConfig(replicas), state)
=======
	return createBucket(ctx, conn, SessionBucket, replicas, state)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// createBucketWait bounds a create's wait for its new stream to answer when ctx carries no
// deadline.
const createBucketWait = 30 * time.Second

// createBucket is CreateSessionBucket of bucket (bucketConfig). On a cluster the new stream
// answers nobody for a moment after its create: until it has a leader, and its interest has
// reached the member conn is on, that member answers a read that the stream does not exist
// (ErrNoStore), or finds no responder for a read or a write (nats.ErrNoResponders); and a meta
// leader that has not yet applied the create answers a read "stream not found" for a moment even
// after the stream answered one. For a bucket just created each means only "not yet", so the
// sentinel's leader read is tried again until the stream answers it (no record, the key never
// written), and the sentinel's write until a responder takes it. Past the bound the create fails
// naming the bucket; the bucket stays, with no sentinel, which every call refuses (ErrNoSentinel)
// until a create-bucket run writes one.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
func createBucket(ctx context.Context, conn *nats.Conn, request Requester, config jetstream.KeyValueConfig, state StoreState) (*KVStore, error) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
func createBucket(ctx context.Context, conn *nats.Conn, config jetstream.KeyValueConfig, state StoreState) (*KVStore, error) {
=======
func createBucket(ctx context.Context, conn *nats.Conn, bucket string, replicas int, state StoreState) (*KVStore, error) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	if _, err := js.CreateStream(ctx, bucketConfig(bucket, replicas)); err != nil {
		return nil, fmt.Errorf("consumer names: create %s: %w", bucket, err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, createBucketWait)
		defer cancel()
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	store := newKVStore(config.Bucket, request)
	_, _, err = untilAnswered(ctx, config.Bucket, func() ([]byte, uint64, error) { return store.last(ctx, SentinelKey) })
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	store := newKVStore(config.Bucket, ConnRequester{conn})
	_, _, err = untilAnswered(ctx, config.Bucket, func() ([]byte, uint64, error) { return store.last(ctx, SentinelKey) })
=======
	store := newKVStore(bucket, ConnRequester{conn})
	_, _, err = untilAnswered(ctx, bucket, func() ([]byte, uint64, error) {
		data, revision, _, err := store.last(ctx, SentinelKey)
		return data, revision, err
	})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil && !errors.Is(err, ErrNoRecord) && !errors.Is(err, ErrRecordDeleted) {
		return nil, err
	}
	_, _, err = untilAnswered(ctx, bucket, func() ([]byte, uint64, error) {
		revision, err := store.WriteSentinel(ctx, state, 0)
		return nil, revision, err
	})
	if err != nil {
		return nil, err
	}
	return store, nil
}

// untilAnswered runs attempt until it answers anything but ErrNoStore or nats.ErrNoResponders, and
// answers that; once ctx ends it answers the last of those, naming the bucket.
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

// Requester sends one request and answers its one reply: a JetStream API request or a publish to
// a stream that answers with its acknowledgement. A request the server refuses under the
// connection's permissions is the requester's own error, which KVStore returns wrapped. The bus
// gives the two this package's callers use, both through its request helper, so a request whose
// reply a drop of the connection lost ends at that drop: a client's (bus.Client.SelectionStore)
// and one over a connection no client owns (bus.ConnRequester).
type Requester interface {
	Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
}

// KVStore is the session family's Store, over the selection bucket's stream, through raw requests:
// each read takes the key's last message from the stream's leader (a stream message get, which a
// direct get is not), so a record written a moment ago is never read as absent, and a key whose
// last message is a delete or a purge marker is seen as one (ErrRecordDeleted) rather than as a key
// never written. Each write is a publish conditional on the key's last sequence, which is the
// record's revision; a record's write carries its Nats-TTL (RecordTTL), which nats.go's KV put
// cannot set, and the sentinel's none. The session family is the one a KV bucket keeps, its session
// consumers' records and the listener durables' (DurableKey); Dispatch's and the daemons' are in
// Postgres (consumernames/pgstore, which a binary that keeps only this store does not link). So its
// sentinel must name SessionFamily.
type KVStore struct {
	bucket  string
	request Requester
	// timeout bounds a request whose ctx carries no deadline.
	timeout time.Duration
}

// NewKVStore is the session family's store over SessionBucket, through request.
func NewKVStore(request Requester) *KVStore {
	return newKVStore(SessionBucket, request)
}

// newKVStore is NewKVStore over bucket: createBucket's, which a test runs on the session bucket's
// configuration under other names.
func newKVStore(bucket string, request Requester) *KVStore {
	return &KVStore{bucket: bucket, request: request, timeout: 5 * time.Second}
}

// Bucket is the bucket the store reads.
func (s *KVStore) Bucket() string { return s.bucket }

// kvOperationHeader marks a KV delete or purge marker (nats.go kv.go), whose value is kvDelete or
// kvPurge.
const (
	kvOperationHeader = "KV-Operation"
	kvDelete          = "DEL"
	kvPurge           = "PURGE"
)

// State implements Store: it reads the sentinel.
func (s *KVStore) State(ctx context.Context) (StoreState, error) {
	state, _, err := s.sentinel(ctx)
	return state, err
}

// sentinel reads the sentinel and its revision. A key never written, or whose last message is a
// delete or purge marker, is a missing sentinel (ErrNoSentinel); a value under SentinelKey that is
// not the session family's sentinel (DecodeKVValue) is ErrMalformedSentinel, naming the key and
// the value's sequence: a sentinel naming Dispatch's or a daemon's store under the session bucket's
// key is none of its own.
func (s *KVStore) sentinel(ctx context.Context) (StoreState, uint64, error) {
	data, revision, _, err := s.last(ctx, SentinelKey)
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

// Read implements Store. A value under logical that is not logical's record (DecodeKVValue) is
// ErrMalformedRecord, naming the key and the value's sequence. The sentinel's key is no record's
// (ErrInvalidKey, recordKey).
func (s *KVStore) Read(ctx context.Context, logical string) (Record, uint64, error) {
	record, revision, _, err := s.ReadWritten(ctx, logical)
	return record, revision, err
}

// ReadWritten is Read, and when the stream stored the record's message: its last write, which a
// record's owner renews once it is RecordRenewAge old (Names), since the record leaves RecordTTL
// after it.
func (s *KVStore) ReadWritten(ctx context.Context, logical string) (Record, uint64, time.Time, error) {
	if err := recordKey(logical); err != nil {
		return Record{}, 0, time.Time{}, err
	}
	data, revision, written, err := s.last(ctx, logical)
	if err != nil {
		return Record{}, 0, time.Time{}, err
	}
	record, _, _, err := DecodeKVValue(logical, data)
	if err != nil {
		return Record{}, 0, time.Time{}, fmt.Errorf("%w (the bucket %s, sequence %d)", err, s.bucket, revision)
	}
	return record, revision, written, nil
}

// Write implements Store. It writes the record under its own key (Record.Key), never under the
// sentinel's (recordKey): only WriteSentinel writes there. The write carries the record's Nats-TTL,
// RecordTTL, so the bucket drops a record no owner wrote for that long. A record every read would
// refuse (EncodeRecord) is refused as ErrMalformedRecord, and one over MaxRecordBytes as
// ErrRecordTooLarge; nothing is written.
func (s *KVStore) Write(ctx context.Context, logical string, record Record, revision uint64) (uint64, error) {
	if err := recordKey(logical); err != nil {
		return 0, err
	}
	record.Key = logical
	data, err := EncodeRecord(record)
	if err != nil {
		return 0, err
	}
	if len(data) > MaxRecordBytes {
		return 0, fmt.Errorf("%w: the record of %s is %d bytes, over %d", ErrRecordTooLarge, logical, len(data), MaxRecordBytes)
	}
	return s.put(ctx, logical, data, revision, RecordTTL)
}

// recordKey refuses, as ErrInvalidKey, the sentinel's key (SentinelKey) as the key of a record: a
// record read there is the sentinel decoded as no record, and one written there replaces the
// sentinel, after which every State is ErrMalformedSentinel.
func recordKey(logical string) error {
	if logical == SentinelKey {
		return fmt.Errorf("%w: %q is the sentinel's key, no record's", ErrInvalidKey, logical)
	}
	return nil
}

// WriteSentinel writes the sentinel, under its own key (StoreState.Key) and naming the session
// family, which it sets when state names none (EncodeSentinel), if its revision is still revision
// (0: never written): the operator's create-bucket and replay write it, and a test of a family
// writes it as they do. It carries no Nats-TTL: an expired sentinel would refuse every call
// (ErrNoSentinel). A state naming another family is refused as ErrSentinelFamily, and nothing is
// written.
func (s *KVStore) WriteSentinel(ctx context.Context, state StoreState, revision uint64) (uint64, error) {
	data, err := EncodeSentinel(state, SentinelKey, SessionFamily)
	if err != nil {
		return 0, fmt.Errorf("consumer names: the bucket %s's %s: %w", s.bucket, SentinelKey, err)
	}
	return s.put(ctx, SentinelKey, data, revision, 0)
}

// EndReplay clears replay_from and the orphan list from the sentinel when none of the listed
// orphans is in held, the names the stream's consumers carry now, and reports whether replay mode
// is over. The listener's sweep calls it with the consumers it listed.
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

// storedMessage is one message of the bucket's stream as a STREAM.MSG.GET answers it: its subject,
// its sequence, its header block, its value and when the stream stored it.
type storedMessage struct {
	Subject string    `json:"subject"`
	Seq     uint64    `json:"seq"`
	Header  []byte    `json:"hdrs"`
	Data    []byte    `json:"data"`
	Time    time.Time `json:"time"`
}

// lastBySubject is the STREAM.MSG.GET of a subject's last message.
type lastBySubject struct {
	LastBySubject string `json:"last_by_subj"`
}

// getMessage sends request, a STREAM.MSG.GET of the bucket's stream, which its leader answers,
// within the store's bound, and answers the message it names; what names the read in its errors
// (the key, or the sequence a walk asked for). The server's answer that it holds no such message
// (10037) is ErrNoRecord. Only its answer that the stream does not exist (10059) is ErrNoStore: a
// read no server answered (no responders) tells nothing of the bucket, and is a failed read like a
// timeout.
func (s *KVStore) getMessage(ctx context.Context, what string, request any) (storedMessage, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	body, err := json.Marshal(request)
	if err != nil {
		return storedMessage{}, err
	}
	reply, err := s.request.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET." + s.stream(), Data: body})
	if err != nil {
		return storedMessage{}, fmt.Errorf("consumer names: read %s from %s: %w", what, s.stream(), err)
	}
	var response struct {
		Message *storedMessage      `json:"message"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return storedMessage{}, fmt.Errorf("consumer names: read the answer for %s from %s: %w", what, s.stream(), err)
	}
	switch {
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return storedMessage{}, ErrNoRecord
	case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return storedMessage{}, fmt.Errorf("%w: %s (%w)", ErrNoStore, s.stream(), response.Error)
	case response.Error != nil:
		return storedMessage{}, fmt.Errorf("consumer names: read %s from %s: %w", what, s.stream(), response.Error)
	case response.Message == nil:
		return storedMessage{}, fmt.Errorf("consumer names: the answer for %s from %s holds no message", what, s.stream())
	}
	return *response.Message, nil
}

// header is msg's NATS header, nil for a message with none; what names the message in the error of
// a header block that does not decode.
func (s *KVStore) header(what string, msg storedMessage) (nats.Header, error) {
	if len(msg.Header) == 0 {
		return nil, nil
	}
	header, err := nats.DecodeHeadersMsg(msg.Header)
	if err != nil {
		return nil, fmt.Errorf("consumer names: read %s's header from %s: %w", what, s.stream(), err)
	}
	return header, nil
}

// last reads key's last message from the leader of the bucket's stream (getMessage), and when the
// stream stored it. A key whose last message is a delete or purge marker is ErrRecordDeleted.
func (s *KVStore) last(ctx context.Context, key string) ([]byte, uint64, time.Time, error) {
	msg, err := s.getMessage(ctx, key, lastBySubject{s.subject(key)})
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	header, err := s.header(key, msg)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	if op := header.Get(kvOperationHeader); op == kvDelete || op == kvPurge {
		return nil, 0, time.Time{}, fmt.Errorf("%w: %s's last message in %s is a %s marker", ErrRecordDeleted, key, s.bucket, op)
	}
	return msg.Data, msg.Seq, msg.Time, nil
}

// put publishes data on key if the key's last sequence is revision, with a Nats-TTL of ttl
// (jetstream.MsgTTLHeader, in the duration form nats.go's own publish option writes) when ttl is
// above 0 and none otherwise. A write no server answers (no responders: no stream captures the
// key's subject yet, or no JetStream answers at all) tells nothing of the bucket, as a read that
// meets none (last), so it is a failed write wrapping nats.ErrNoResponders, never ErrNoStore: only
// a read's stream-not-found answer is the missing store. A bucket whose stream does not allow a
// per-message TTL refuses a write that carries one (10166, "per-message TTL is disabled"), which
// is that failed write, naming the server's answer.
func (s *KVStore) put(ctx context.Context, key string, data []byte, revision uint64, ttl time.Duration) (uint64, error) {
	return s.putMarked(ctx, key, data, revision, ttl, "")
}

// putMarked is put of a message that carries marker, a KV delete marker's or purge marker's
// KV-Operation (DEL or PURGE), when it is not empty: a purge marker with Nats-Rollup sub too, as
// nats.go's KV purge writes one.
func (s *KVStore) putMarked(ctx context.Context, key string, data []byte, revision uint64, ttl time.Duration, marker string) (uint64, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	msg := &nats.Msg{Subject: s.subject(key), Header: nats.Header{}, Data: data}
	msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
	if ttl > 0 {
		msg.Header.Set(jetstream.MsgTTLHeader, ttl.String())
	}
	if marker != "" {
		msg.Header.Set(kvOperationHeader, marker)
	}
	if marker == kvPurge {
		msg.Header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)
	}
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
	// A replicated stream answers a write that meets another in flight on the same key with 10164,
	// one copy a stale write with 10071: either is the record changed under the write.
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
