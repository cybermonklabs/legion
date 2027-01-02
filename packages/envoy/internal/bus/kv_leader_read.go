package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/listenerwire"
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

// ErrOtherAnswer is wrapped by the error of a request whose answer names another stream, subject or number
// than the request does. A server can, very rarely, give one request the answer of another.
var ErrOtherAnswer = errors.New("the answer belongs to another request")

// RefuseCrossed compares what an answer names, subjects or the stream, with what was asked for, which can be a
// filter. A page that lists nothing has no subject to compare, so it passes.
func RefuseCrossed(asked string, answered ...string) error {
	for _, name := range answered {
		if name != asked && RefuseOutside(asked, name) != nil {
			return fmt.Errorf("%w: asked for %q, answered for %q", ErrOtherAnswer, asked, name)
		}
	}
	return nil
}

// RefusePartOf compares how many subjects a list of a whole stream counts with how many the stream has by the same
// answer.
func RefusePartOf(counted, held uint64) error {
	if counted < held {
		return fmt.Errorf("%w: asked for each subject of a stream, and %d of %d are counted", ErrOtherAnswer, counted, held)
	}
	return nil
}

// AskTwice asks once more after an answer that belongs to another request (ErrOtherAnswer), and never a third time. Both
// tries have to share one deadline, which the caller gives to ask. As with AskLeader, only the first answer can say
// that the stream is missing.
func AskTwice[A any](ask func() (A, error)) (A, error) {
	answer, err := ask()
	if !errors.Is(err, ErrOtherAnswer) {
		return answer, err
	}
	again, second := ask()
	if BucketMissing(second) {
		return answer, err
	}
	return again, second
}

func (kv KeyValue) newestMessage(key string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return kv.newestMessageOn(kv.streams.Conn(), key, opts...)
}

func (kv KeyValue) newestMessageOn(conn *nats.Conn, key string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	js, err := JetStreamOn(conn)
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
	return message, RefuseOutside(subject, answered)
}

type leaderEntry struct {
	bucket   string
	key      string
	value    []byte
	revision uint64
	created  time.Time
	op       nats.KeyValueOp
	header   nats.Header
	block    []byte
	servers  bool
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
	return read.servers
}

func serverWroteHeaders(header nats.Header) bool {
	if header.Get("Status") != "" {
		return true
	}
	for _, name := range serverWrittenHeaders {
		if _, held := header[name]; held {
			return true
		}
	}
	return false
}

// readStoredHeaders reads block, a header block as the stream stores it, as nats.go does, and says whether
// the NATS server wrote it. A block in any other form than the one that listenerwire.ParseStoredHeaderBlock
// reads counts as the server's: nats.go shows no header after the block's first empty line, and none at all
// of a block that it cannot decode.
func readStoredHeaders(block []byte) (header nats.Header, servers bool) {
	if len(block) == 0 {
		return nil, false
	}
	header, err := nats.DecodeHeadersMsg(block)
	if err != nil {
		return nil, true
	}
	_, err = listenerwire.ParseStoredHeaderBlock(block)
	return header, err != nil || serverWroteHeaders(header)
}

func leaderHeader(entry nats.KeyValueEntry) nats.Header {
	read, ok := entry.(leaderEntry)
	if !ok || len(read.header) == 0 {
		return nil
	}
	return read.header
}

func leaderBlock(entry nats.KeyValueEntry) (block []byte, given bool) {
	read, given := entry.(leaderEntry)
	return read.block, given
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
	entry := leaderEntryOf(newest.Operation(), leaderHeader(newest), isServerWritten(newest), newest.Revision(), newest.Value())
	entry.Created = newest.Created()
	return entry
}

func leaderEntryOf(operation nats.KeyValueOp, header nats.Header, servers bool, revision uint64, value []byte) LeaderEntry {
	entry := LeaderEntry{Kind: LeaderPut, Revision: revision, Header: header}
	switch {
	case operation != nats.KeyValuePut:
		entry.Kind = LeaderMarker
	case servers:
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
	message, err := kv.leaderMessage(ctx, key, revision)
	eventline.APIError("KeyValue.GetRevisionFromLeader", "STREAM.MSG.GET", err)
	if err != nil {
		return nil, kv.leaderReadError(key, revision, err)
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
// another subject is a failed read (ErrOtherAnswer) and never a value.
func (kv KeyValue) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if err := refusedKey(key, kv.leaderReadCheck(key)); err != nil {
		return nil, err
	}
	if err := kv.guarded(key); err != nil {
		return nil, err
	}
	if reads, ok := kv.legacy.(LeaderReads); ok {
		return reads.NewestFromLeader(ctx, key)
	}
	message, err := kv.leaderMessage(ctx, key, 0)
	eventline.APIError("KeyValue.NewestFromLeader", "STREAM.MSG.GET", err)
	if err != nil {
		return nil, kv.leaderReadError(key, 0, err)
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
		message, err := kv.leaderMessage(ctx, keys, 0)
		eventline.APIError("KeyValue.LastRevisionFromLeader", "STREAM.MSG.GET", err)
		if err != nil {
			return 0, kv.leaderReadError(keys, 0, err)
		}
		return message.Sequence, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	return newest, err
}

func (kv KeyValue) leaderReadError(key string, revision uint64, err error) error {
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nats.ErrKeyNotFound
	}
	if revision == 0 {
		return fmt.Errorf("read key %s of KV bucket %s from its stream's leader: %w", key, kv.Bucket(), err)
	}
	return fmt.Errorf("read key %s of KV bucket %s at revision %d from its stream's leader: %w", key, kv.Bucket(), revision, err)
}

// LeaderRequests sends a bucket's leader reads itself: a KeyValue whose bucket has it sends each
// STREAM.MSG.GET of a read from the leader as one call of LeaderRequest, which gives that request's
// reply, so a caller that watches its requests sees each one alone.
type LeaderRequests interface {
	LeaderRequest(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
}

func (kv KeyValue) leaderMessage(ctx context.Context, key string, revision uint64) (*storedAnswer, error) {
	subject := subjectsPrefix(kv.Bucket()) + key
	var asked any = lastStoredMessageRequest{LastFor: subject}
	if revision != 0 {
		asked = struct {
			Seq uint64 `json:"seq"`
		}{revision}
	}
	request, err := json.Marshal(asked)
	if err != nil {
		return nil, err
	}
	stream := "KV_" + kv.Bucket()
	if requests, ok := kv.legacy.(LeaderRequests); ok {
		answer, err := requests.LeaderRequest(ctx, &nats.Msg{Subject: jsAPI("STREAM.MSG.GET", stream), Data: request})
		if err != nil {
			return nil, err
		}
		return storedOfLeader(stream, subject, revision, answer)
	}
	conn := kv.streams.Conn()
	return leaderGet(kv.owner, ctx, kv.owner.ownBucketReadTimeout(), conn, stream, func(ctx context.Context) (*storedAnswer, error) {
		message, err := watchedOn(ctx, kv.owner, conn, func() (*storedAnswer, error) {
			return namedRead(namedRequests{conn: conn, unwatched: true}, []nats.JSOpt{nats.Context(ctx)}, func(...nats.JSOpt) (*storedAnswer, error) {
				answer, err := conn.RequestWithContext(ctx, jsAPI("STREAM.MSG.GET", stream), request)
				if err != nil {
					return nil, err
				}
				message, err := readStoredMessage[storedAnswer](stream, answer.Data)
				if err == nil && revision != 0 && message.Sequence != revision {
					return nil, otherSequence(stream, revision, message.Sequence)
				}
				return message, err
			})
		})
		if err == nil && revision == 0 {
			err = RefuseOutside(subject, message.Subject)
		}
		return message, err
	}, func(ctx context.Context, nc *nats.Conn) (*storedAnswer, error) {
		answer, err := askDefinitely(ctx, nc, &nats.Msg{Subject: jsAPI("STREAM.MSG.GET", stream), Data: request}, nil)
		if err != nil {
			return nil, err
		}
		return storedOfLeader(stream, subject, revision, answer)
	})
}

func storedOfLeader(stream, subject string, revision uint64, answer *nats.Msg) (*storedAnswer, error) {
	message, err := readStoredMessage[storedAnswer](stream, answer.Data)
	if err != nil {
		return nil, err
	}
	if revision != 0 && message.Sequence != revision {
		return nil, otherSequence(stream, revision, message.Sequence)
	}
	if revision == 0 {
		if err := RefuseOutside(subject, message.Subject); err != nil {
			return nil, err
		}
	}
	return message, nil
}

func leaderGet[T any](owner *Client, ctx context.Context, wait time.Duration, conn *nats.Conn, stream string, get func(ctx context.Context) (T, error), repeat func(context.Context, *nats.Conn) (T, error)) (T, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithShownTimeout(owner.ownClock(), ctx, wait)
		defer cancel()
	}
	value, err := refusedByContext(owner, ctx, conn, func() []string { return []string{jsAPI("STREAM.MSG.GET", stream)} }, func(ctx context.Context) (T, error) {
		return AskTwice(func() (T, error) {
			armOpenPublish(ctx)
			return get(ctx)
		})
	})
	return answeredDefinitely(ctx, owner, value, err, func(ctx context.Context, nc *nats.Conn) (T, error) {
		return AskTwice(func() (T, error) { return repeat(ctx, nc) })
	})
}

func (kv KeyValue) entryOf(key string, message *storedAnswer) leaderEntry {
	header, servers := readStoredHeaders(message.Header)
	return leaderEntry{
		bucket:   kv.Bucket(),
		key:      key,
		value:    message.Data,
		revision: message.Sequence,
		created:  message.Time,
		op:       kvOperation(header),
		header:   header,
		block:    message.Header,
		servers:  servers,
	}
}
