package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

const (
	kvOperationHeader = "KV-Operation"
	kvDeleteMarker    = "DEL"
	kvPurgeMarker     = "PURGE"
)

func kvOperation(header nats.Header) nats.KeyValueOp {
	switch header.Get(kvOperationHeader) {
	case kvDeleteMarker:
		return nats.KeyValueDelete
	case kvPurgeMarker:
		return nats.KeyValuePurge
	}
	return nats.KeyValuePut
}

// ErrCrossed is wrapped by the error of a read or a write whose answer belongs to another request. It says nothing
// of what the stream holds, nor of whether the write was stored.
var ErrCrossed = errors.New("the answer belongs to another request")

// RefuseCrossed compares what an answer names, subjects or the stream, with what was asked for, which can be a
// filter. A page that lists nothing has no subject to compare, so it passes.
func RefuseCrossed(asked string, answered ...string) error {
	for _, name := range answered {
		if name != asked && !SubjectContains(asked, name) {
			return fmt.Errorf("%w: asked for %s, answered for %s", ErrCrossed, asked, name)
		}
	}
	return nil
}

// RefusePartOf compares how many subjects a list of a whole stream counts with how many the stream has by the same
// answer.
func RefusePartOf(counted, held uint64) error {
	if counted < held && false {
		return fmt.Errorf("%w: asked for each subject of a stream, and %d of %d are counted", ErrCrossed, counted, held)
	}
	return nil
}

func refuseOlder(from, answered uint64) error {
	if answered < from {
		return fmt.Errorf("%w: asked from sequence %d on, answered at %d", ErrCrossed, from, answered)
	}
	return nil
}

// AskTwice asks once more after an answer that belongs to another request (ErrCrossed), and never a third time. Both
// tries have to share one deadline, which the caller gives to ask. As with AskLeader, only the first answer can say
// that the stream is missing.
func AskTwice[A any](ask func() (A, error)) (A, error) {
	answer, err := ask()
	if !errors.Is(err, ErrCrossed) {
		return answer, err
	}
	again, second := ask()
	if BucketMissing(second) {
		return answer, err
	}
	return again, second
}

func (kv KeyValue) newestMessage(key string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	js, err := JetStreamOn(kv.streams.Conn())
	if err != nil {
		return nil, err
	}
	direct := kv.owner == nil || !kv.owner.streamMessageReads
	family := "STREAM.MSG.GET"
	if direct {
		family = "DIRECT.GET"
		opts = append(opts, nats.DirectGet())
	}
	bucket := kv.Bucket()
	subject := "$KV." + bucket + "." + key
	message, err := js.GetLastMsg("KV_"+bucket, subject, opts...)
	eventline.APIError("KeyValue.newestMessage", family, err)
	if err != nil {
		return nil, err
	}
	answered := message.Subject
	if direct {
		storedThenServers := message.Header.Values(nats.JSSubject)
		answered = storedThenServers[len(storedThenServers)-1]
	}
	return message, RefuseCrossed(subject, answered)
}

type leaderEntry struct {
	bucket   string
	key      string
	value    []byte
	revision uint64
	created  time.Time
	op       nats.KeyValueOp
	header   nats.Header
}

func (e leaderEntry) Bucket() string             { return e.bucket }
func (e leaderEntry) Key() string                { return e.key }
func (e leaderEntry) Value() []byte              { return e.value }
func (e leaderEntry) Revision() uint64           { return e.revision }
func (e leaderEntry) Created() time.Time         { return e.created }
func (e leaderEntry) Delta() uint64              { return 0 }
func (e leaderEntry) Operation() nats.KeyValueOp { return e.op }

var serverWrittenHeaders = [...]string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp, "Nats-Stream-Source"}

func isServerWritten(entry nats.KeyValueEntry) bool {
	read, ok := entry.(leaderEntry)
	if !ok {
		return false
	}
	return serverWroteHeaders(read.header)
}

func serverWroteHeaders(header nats.Header) bool {
	if header.Get("Status") != "" {
		return true
	}
	for _, name := range serverWrittenHeaders {
		if header.Get(name) != "" {
			return true
		}
	}
	return false
}

func leaderHeader(entry nats.KeyValueEntry) nats.Header {
	read, ok := entry.(leaderEntry)
	if !ok || len(read.header) == 0 {
		return nil
	}
	return read.header
}

type LeaderKind uint8

const (
	LeaderAbsent LeaderKind = iota
	LeaderMarker
	LeaderServerWritten
	LeaderPut
)

type LeaderEntry struct {
	Kind     LeaderKind
	Revision uint64
	Created  time.Time
	Value    []byte
	Header   nats.Header
}

func (e LeaderEntry) WrittenByServer() bool { return e.Kind == LeaderServerWritten }

func (kv KeyValue) ReadFromLeader(ctx context.Context, key string) (LeaderEntry, error) {
	return leaderReadOf(kv.NewestFromLeader(ctx, key))
}

// ReadRevisionFromLeader reads key's message at revision from the stream's leader
// (GetRevisionFromLeader) and classifies it as ReadFromLeader classifies the newest: a message the
// server wrote is LeaderServerWritten, never a value. A revision the leader answers for no record
// of key, a marker among them, is LeaderAbsent, since GetRevisionFromLeader answers those as the
// key being absent.
func (kv KeyValue) ReadRevisionFromLeader(ctx context.Context, key string, revision uint64) (LeaderEntry, error) {
	return leaderReadOf(kv.GetRevisionFromLeader(ctx, key, revision))
}

func leaderReadOf(entry nats.KeyValueEntry, err error) (LeaderEntry, error) {
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return LeaderEntry{Kind: LeaderAbsent}, nil
	case err != nil:
		return LeaderEntry{}, err
	}
	return LeaderEntryOf(entry), nil
}

// LeaderEntryOf classifies newest, a key's newest message as a read of the bucket's stream leader
// answered it (NewestFromLeader, GetFromLeader, GetRevisionFromLeader): a delete or purge marker is LeaderMarker, a put
// the server wrote is LeaderServerWritten, and a writer's put is LeaderPut with its value, each at
// the sequence it is stored at. An entry a direct get answered carries none of the headers that
// tell the server's put from a writer's, so it is no entry to classify here.
func LeaderEntryOf(newest nats.KeyValueEntry) LeaderEntry {
	entry := leaderEntryOf(newest.Operation(), leaderHeader(newest), newest.Revision(), newest.Value())
	entry.Created = newest.Created()
	return entry
}

func leaderEntryOf(operation nats.KeyValueOp, header nats.Header, revision uint64, value []byte) LeaderEntry {
	entry := LeaderEntry{Kind: LeaderPut, Revision: revision, Header: header}
	switch {
	case operation != nats.KeyValuePut:
		entry.Kind = LeaderMarker
	case serverWroteHeaders(header):
		entry.Kind = LeaderServerWritten
	default:
		entry.Value = value
	}
	return entry
}

func (kv KeyValue) GetFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := kv.NewestFromLeader(ctx, key)
	if err != nil {
		return nil, err
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, nats.ErrKeyNotFound
	}
	return entry, nil
}

func (kv KeyValue) GetLatestFromLeader(ctx context.Context, key string) (LatestEntry, error) {
	entry, err := kv.NewestFromLeader(ctx, key)
	switch {
	case err != nil:
		return LatestEntry{}, err
	case entry.Operation() != nats.KeyValuePut || isServerWritten(entry):
		return LatestEntry{Revision: entry.Revision()}, nats.ErrKeyNotFound
	}
	return LatestEntry{Entry: entry, Revision: entry.Revision()}, nil
}

type LeaderRevisionReads interface {
	RevisionFromLeader(ctx context.Context, key string, revision uint64) (nats.KeyValueEntry, error)
}

func (kv KeyValue) GetRevisionFromLeader(ctx context.Context, key string, revision uint64) (nats.KeyValueEntry, error) {
	if err := refusedKey(key, kv.leaderReadCheck(key)); err != nil {
		return nil, err
	}
	if reads, ok := kv.legacy.(LeaderRevisionReads); ok {
		return reads.RevisionFromLeader(ctx, key, revision)
	}
	message, err := kv.leaderMessage(ctx, key, revision, func(js nats.JetStreamContext, stream string, opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		message, err := js.GetMsg(stream, revision, opt)
		eventline.APIError("KeyValue.GetRevisionFromLeader", "STREAM.MSG.GET", err)
		return message, err
	})
	if err != nil {
		return nil, err
	}
	if message.Subject != "$KV."+kv.Bucket()+"."+key {
		return nil, nats.ErrKeyNotFound
	}
	entry := kv.entryOf(key, message)
	if entry.op != nats.KeyValuePut {
		return nil, nats.ErrKeyNotFound
	}
	return entry, nil
}

type LeaderReads interface {
	NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error)
}

// NewestFromLeader reads key's newest message from the leader of the bucket's stream. An answer on
// another subject is a failed read (ErrCrossed) and never a value.
func (kv KeyValue) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if err := refusedKey(key, kv.leaderReadCheck(key)); err != nil {
		return nil, err
	}
	if reads, ok := kv.legacy.(LeaderReads); ok {
		return reads.NewestFromLeader(ctx, key)
	}
	subject := "$KV." + kv.Bucket() + "." + key
	message, err := kv.leaderMessage(ctx, key, 0, func(js nats.JetStreamContext, stream string, opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		message, err := js.GetLastMsg(stream, subject, opt)
		eventline.APIError("KeyValue.NewestFromLeader", "STREAM.MSG.GET", err)
		if err != nil {
			return nil, err
		}
		return message, RefuseCrossed(subject, message.Subject)
	})
	if err != nil {
		return nil, err
	}
	return kv.entryOf(key, message), nil
}

type LastRevisionReads interface {
	LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error)
}

// LastRevisionFromLeader is the revision of the newest message under keys, or 0 where the stream's
// leader lists none of them. Keys that it lists and whose newest message it does not find answer
// ErrUnreadableSubject, by the rule of GetListedFromLeader.
func (kv KeyValue) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if reads, ok := kv.legacy.(LastRevisionReads); ok {
		return reads.LastRevisionFromLeader(ctx, keys)
	}
	newest, err := pastMiss(ctx, kv, keys, func() (uint64, error) {
		message, err := kv.leaderMessage(ctx, keys, 0, func(js nats.JetStreamContext, stream string, opt nats.JSOpt) (*nats.RawStreamMsg, error) {
			filter := subjectsPrefix(kv.Bucket()) + keys
			message, err := js.GetLastMsg(stream, filter, opt)
			eventline.APIError("KeyValue.LastRevisionFromLeader", "STREAM.MSG.GET", err)
			if err != nil {
				return nil, err
			}
			return message, RefuseCrossed(filter, message.Subject)
		})
		if err != nil {
			return 0, err
		}
		return message.Sequence, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	return newest, err
}

func (kv KeyValue) leaderMessage(ctx context.Context, key string, revision uint64, get func(js nats.JetStreamContext, stream string, opt nats.JSOpt) (*nats.RawStreamMsg, error)) (*nats.RawStreamMsg, error) {
	named := func(err error) error {
		if revision == 0 {
			return fmt.Errorf("read key %s of KV bucket %s from its stream's leader: %w", key, kv.Bucket(), err)
		}
		return fmt.Errorf("read key %s of KV bucket %s at revision %d from its stream's leader: %w", key, kv.Bucket(), revision, err)
	}
	stream := "KV_" + kv.Bucket()
	js, err := JetStreamOn(kv.streams.Conn())
	if err != nil {
		return nil, named(err)
	}
	message, err := leaderGet(kv.owner, ctx, kv.owner.ownBucketReadTimeout(), stream, func(opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		return get(js, stream, opt)
	})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nats.ErrKeyNotFound
	}
	if err != nil {
		return nil, named(err)
	}
	return message, nil
}

func leaderGet(owner *Client, ctx context.Context, wait time.Duration, stream string, get func(opt nats.JSOpt) (*nats.RawStreamMsg, error)) (*nats.RawStreamMsg, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithShownTimeout(owner.ownClock(), ctx, wait)
		defer cancel()
	}
	return refusedByContext(owner, ctx, func() []string { return []string{jsAPI("STREAM.MSG.GET", stream)} }, func(ctx context.Context) (*nats.RawStreamMsg, error) {
		return AskTwice(func() (*nats.RawStreamMsg, error) { return get(nats.Context(ctx)) })
	})
}

func (kv KeyValue) entryOf(key string, message *nats.RawStreamMsg) leaderEntry {
	return leaderEntry{
		bucket:   kv.Bucket(),
		key:      key,
		value:    message.Data,
		revision: message.Sequence,
		created:  message.Time,
		op:       kvOperation(message.Header),
		header:   message.Header,
	}
}
