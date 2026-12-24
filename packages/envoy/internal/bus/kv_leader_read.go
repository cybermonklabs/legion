package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/clock"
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

func (kv KeyValue) newestMessage(key string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	js, err := JetStreamOn(kv.streams.Conn())
	if err != nil {
		return nil, err
	}
	bucket := kv.Bucket()
	message, err := js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key, opts...)
	// Both callers send this read as a direct get unless the client reads by stream message gets.
	family := "DIRECT.GET"
	if kv.owner != nil && kv.owner.streamMessageReads {
		family = "STREAM.MSG.GET"
	}
	eventline.APIError("KeyValue.newestMessage", family, err)
	return message, err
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

// LeaderKind classifies a key's newest message read from the bucket's stream leader.
type LeaderKind uint8

const (
	// LeaderAbsent is a key the stream holds no message for.
	LeaderAbsent LeaderKind = iota
	// LeaderMarker is a delete or purge marker.
	LeaderMarker
	// LeaderServerWritten is a put the server wrote on its own (isServerWritten), no writer's record.
	LeaderServerWritten
	// LeaderPut is a writer's put.
	LeaderPut
)

// LeaderEntry is a key's newest message read from the bucket's stream leader (ReadFromLeader),
// classified: its kind, the sequence it is stored at (Revision, 0 for an absent key, the true
// stored sequence otherwise and never a copied one), and the value of a writer's put (nil for every
// other kind), plus Header, the stored message's headers (nil when the message carries none). It is
// the reading every caller of ReadFromLeader that decides a delete, or the revision a write is
// fenced on, shares. GetLatestFromLeader, the leader read of internal/session's registration
// writes, builds none: it answers a LatestEntry, with a put the server wrote as Entry nil beside
// nats.ErrKeyNotFound at the revision that put is stored at. Both judge a put by isServerWritten,
// so a new kind of server-written message is classified in one place.
type LeaderEntry struct {
	Kind     LeaderKind
	Revision uint64
	Value    []byte
	Header   nats.Header
}

// WrittenByServer reports whether the leader's newest message for the key is a put the server wrote
// on its own and no writer's record.
func (e LeaderEntry) WrittenByServer() bool { return e.Kind == LeaderServerWritten }

// ReadFromLeader reads key's newest message from the bucket's stream leader (NewestFromLeader) and
// classifies it (LeaderEntryOf): a key the stream holds no message for is LeaderAbsent at revision
// 0. A read the leader refused or did not answer is the error, not a kind: no caller may decide a
// delete or a write over a key it could not read.
func (kv KeyValue) ReadFromLeader(ctx context.Context, key string) (LeaderEntry, error) {
	newest, err := kv.NewestFromLeader(ctx, key)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return LeaderEntry{Kind: LeaderAbsent}, nil
	case err != nil:
		return LeaderEntry{}, err
	}
	return LeaderEntryOf(newest), nil
}

// LeaderEntryOf classifies newest, a key's newest message as a read of the bucket's stream leader
// answered it (NewestFromLeader, GetFromLeader): a delete or purge marker is LeaderMarker, a put
// the server wrote is LeaderServerWritten, and a writer's put is LeaderPut with its value, each at
// the sequence it is stored at. An entry a direct get answered carries none of the headers that
// tell the server's put from a writer's, so it is no entry to classify here.
func LeaderEntryOf(newest nats.KeyValueEntry) LeaderEntry {
	switch {
	case newest.Operation() != nats.KeyValuePut:
		return LeaderEntry{Kind: LeaderMarker, Revision: newest.Revision(), Header: leaderHeader(newest)}
	case isServerWritten(newest):
		return LeaderEntry{Kind: LeaderServerWritten, Revision: newest.Revision(), Header: leaderHeader(newest)}
	default:
		return LeaderEntry{Kind: LeaderPut, Revision: newest.Revision(), Value: newest.Value(), Header: leaderHeader(newest)}
	}
}

// GetFromLeader reads key as Get reads it, with one difference: the leader of the bucket's
// stream answers it. It is the stream message get of that stream,
// `$JS.API.STREAM.MSG.GET.KV_<bucket>`, asking for the newest message on the key's subject
// `$KV.<bucket>.<key>`, where Get is a direct get. nats.go sends exactly that request for
// GetLastMsg unless the call is given nats.DirectGet (nats.go@v1.55.0 jsm.go:1317-1334), so this
// is that call rather than a request of this package's own; TestTheLeaderReadSendsTheStreamMessageGetWhereGetSendsTheDirectGet
// reads the wire and is what holds nats.go to it.
//
// What that buys is the one hazard a direct get carries. Every bucket this package opens is
// created AllowDirect, so nats.go answers each of its reads with a direct get, and nats-server
// hands such a read to any copy of the stream that is 90% caught up rather than to the leader
// (kv_ensure.go:406-407 records the same hazard against the same bucket family, from
// server/jetstream_cluster.go:2622-2641, v2.10.29). A copy that has not applied a Put made a
// moment ago answers that the key is not there. A caller that only enriches what it holds can
// read again; a caller that takes something away on the strength of a key being absent cannot,
// because what it takes away is gone. The listener's delete of a session's JetStream consumer is
// that caller: it re-reads the session bucket under the session's lock and deletes the consumer
// only where the session has no record at all, so a stale miss deletes the consumer of a
// relaunch that is live, and that session's relay stops until it registers again. A stream
// message get is answered by the stream's leader alone (nats-server v2.15.1
// jetstream_api.go:3956-3958), which holds every write the bucket has taken, so a record the
// bucket holds is never absent from its answer.
//
// It answers in Get's vocabulary wherever it can. A key the bucket does not hold is
// nats.ErrKeyNotFound, and so is one whose newest message is a delete or a purge marker, which
// is how Get reports both (NewestFromLeader answers the marker itself). A key Get refuses before
// it sends anything is refused here before anything is sent and with the same error
// (RefusesRead): the two read the same keys, so a caller that moves from one to the other is
// refused the same ones. Any other answer from the stream is the error nats.go reports, named
// with the key and the bucket.
//
// ctx bounds the whole read, the one request it sends included. A ctx carrying no deadline is
// bounded by RequestTimeout, the bound every other read of a bucket's stream through this handle
// takes (ReadStreamState), on the clock of the client that owns the handle's connection
// (WithClock), so no caller waits on this read for good.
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

// GetLatestFromLeader reads key as GetLatest reads it, from the leader of the bucket's stream, as
// NewestFromLeader reads it: the one stream message get of the key's newest message, which answers
// a delete or purge marker's revision too, so no second read finds the marker. A conditional write
// that lost to another write reads the key so before it writes again (internal/session's
// registration writes), since a copy that keeps answering a write behind would hand it the revision
// it just lost on, again and again. A put the server wrote (isServerWritten) is answered as no
// entry, nats.ErrKeyNotFound with the revision it is stored at, as a marker is: the headers that
// tell it from a writer's record reach this read alone, never GetLatest's direct get, so a write
// fenced on that revision replaces it there and never carries its body forward as a writer's.
// Everything else is GetFromLeader's: its refusals, its errors and its bound on ctx.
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

// LeaderRevisionReads is a bucket handle that answers a read of one revision from the stream's
// leader itself (GetRevisionFromLeader), as LeaderReads is for the newest message: the fault seam
// for a test's wrapper of a handle. No nats.go handle implements it.
type LeaderRevisionReads interface {
	RevisionFromLeader(ctx context.Context, key string, revision uint64) (nats.KeyValueEntry, error)
}

// GetRevisionFromLeader reads key at revision as GetRevision reads it, with GetFromLeader's one
// difference: the leader of the bucket's stream answers it, with the stream message get by
// sequence, `$JS.API.STREAM.MSG.GET.KV_<bucket>` asking for `{"seq":revision}`, where GetRevision
// is a direct get by sequence, `$JS.API.DIRECT.GET.KV_<bucket>` with no key token, which no grant
// of a listener holds (natsgrant's KVWrite holds `$JS.API.DIRECT.GET.KV_<bucket>.>` and the stream
// message get). The leader holds every write the bucket took, so nats.ErrKeyNotFound means only
// that the bucket holds no put of key at revision: a later write of the key replaced it, a delete
// or purge marker stands there, or the stream removed it. A message at revision that is another
// key's is nats.ErrKeyNotFound too, as GetRevision answers. Refusals, errors and ctx are
// GetFromLeader's.
func (kv KeyValue) GetRevisionFromLeader(ctx context.Context, key string, revision uint64) (nats.KeyValueEntry, error) {
	if err := kv.RefusesRead(key); err != nil {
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

// LeaderReads is a bucket handle that answers a read of one key from the stream's leader itself, in
// place of the stream: the fault seam for a test whose wrapper of a handle (NewKeyValue,
// KeyValue.Legacy) plants a fault in every read of a key, the leader's included. NewestFromLeader,
// and so GetFromLeader, ReadFromLeader and GetLatestFromLeader, asks a handle that implements it
// after its own refusals and sends nothing to the stream. LastRevisionFromLeader, a read of a
// pattern of keys, has a seam of its own (LastRevisionReads). No nats.go handle implements either,
// so every production read goes to the stream's leader, and a wrapper that does not implement them
// leaves the leader's reads to the stream, as a copy that is behind leaves them.
type LeaderReads interface {
	NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error)
}

// NewestFromLeader is GetFromLeader with the delete and purge markers answered rather than
// reported as a key that is not there: key's newest message on the bucket's stream, read from the
// stream's leader, whose Operation is nats.KeyValueDelete or nats.KeyValuePurge for a marker and
// whose Revision is the sequence the message is stored at. A key the stream holds no message for
// is nats.ErrKeyNotFound; refusals, errors and ctx are GetFromLeader's.
//
// It is for a write that names the revision it replaces, made where a direct get answered that
// the key holds no value: the marker the key may hold is what that write replaces, and nats.go's
// Create replaces it at the revision a direct get reports for it, which is not the marker's own
// when the server stored the marker as its answer to a direct get of another key's marker. Such a
// copy carries its source's Nats-Sequence header ahead of its own, and a direct get reports the
// first; a write fenced on it is refused at every attempt. A stream message get reports the
// sequence the message is stored at (nats.RawStreamMsg.Sequence).
func (kv KeyValue) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if err := kv.RefusesRead(key); err != nil {
		return nil, err
	}
	if reads, ok := kv.legacy.(LeaderReads); ok {
		return reads.NewestFromLeader(ctx, key)
	}
	message, err := kv.leaderMessage(ctx, key, 0, func(js nats.JetStreamContext, stream string, opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		message, err := js.GetLastMsg(stream, "$KV."+kv.Bucket()+"."+key, opt)
		eventline.APIError("KeyValue.NewestFromLeader", "STREAM.MSG.GET", err)
		return message, err
	})
	if err != nil {
		return nil, err
	}
	return kv.entryOf(key, message), nil
}

// LastRevisionReads is a legacy KV handle that answers LastRevisionFromLeader itself, as
// LeaderReads answers NewestFromLeader: a test's stand-in for a read the leader does not answer.
type LastRevisionReads interface {
	LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error)
}

// LastRevisionFromLeader is the stream sequence of the newest message the bucket's stream holds on
// a key keys matches (a pattern of keys, as kvwatch.WithKeys names one, wildcards allowed), read
// from the stream's leader with a stream message get of last_by_subj, as NewestFromLeader reads one
// key's; 0 where no key it matches holds a message. It makes no RefusesRead check: keys is a
// pattern, which names no one key a refusal could be judged for. A read the grant refuses draws no
// answer; on a handle a bus client owns, it ends as that client records the refusal, with an error
// that names it (refusedByContext), and on any other at the read's bound. The bound, errors and
// ctx are leaderMessage's. A legacy handle that implements LastRevisionReads answers it instead.
//
// kvwatch's settleFor reads it for the newest record a read's consumer must deliver before the read
// completes, not the stream's LastSeq: that may be a key a watcher of some keys does not watch,
// which its consumer never delivers.
func (kv KeyValue) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if reads, ok := kv.legacy.(LastRevisionReads); ok {
		return reads.LastRevisionFromLeader(ctx, keys)
	}
	message, err := kv.leaderMessage(ctx, keys, 0, func(js nats.JetStreamContext, stream string, opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		message, err := js.GetLastMsg(stream, "$KV."+kv.Bucket()+"."+keys, opt)
		eventline.APIError("KeyValue.LastRevisionFromLeader", "STREAM.MSG.GET", err)
		return message, err
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return message.Sequence, nil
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
		return get(nats.Context(ctx))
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
