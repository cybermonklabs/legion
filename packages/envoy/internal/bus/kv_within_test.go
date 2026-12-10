package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withinBucket opens a memory-backed KV bucket named bucket on uri with config adjustments in
// cfg, and removes it when the test ends.
func withinBucket(t *testing.T, uri, bucket string, cfg func(*nats.KeyValueConfig), opts ...ConnectOption) KeyValue {
	t.Helper()
	client, err := Connect([]string{uri}, opts...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	spec := &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}
	if cfg != nil {
		cfg(spec)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, spec)
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	return kv
}

// GetWithin, CreateWithin, UpdateWithin and PutWithin round-trip against a real bucket and match
// the legacy errors callers check: nats.ErrKeyNotFound for an absent or deleted key,
// nats.ErrKeyExists and IsCASConflict for a Create over a live key or an Update at another
// revision (with *nats.APIError carrying 10071), nats.ErrKeyRevisionMismatch for an Update
// conflict, and ErrTooLarge / ErrInvalidSubject / ErrInvalidKey for refused keys and values.
func TestKeyValueWithinMatchesLegacyAnswers(t *testing.T) {
	t.Parallel()
	const valueBound = 1024
	kv := withinBucket(t, testnats.URL(t), "kv_within_answers", func(c *nats.KeyValueConfig) {
		c.MaxValueSize = valueBound
	})
	ctx := testwait.Context(t)

	if _, err := kv.GetWithin(ctx, "absent"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("GetWithin(absent) = %v, want nats.ErrKeyNotFound", err)
	}

	rev, err := kv.CreateWithin(ctx, "k", []byte("one"))
	if err != nil || rev == 0 {
		t.Fatalf("CreateWithin(k) = %d, %v; want a stored revision", rev, err)
	}
	entry, err := kv.GetWithin(ctx, "k")
	if err != nil || string(entry.Value()) != "one" || entry.Revision() != rev || entry.Operation() != nats.KeyValuePut || entry.Key() != "k" || entry.Bucket() != kv.Bucket() {
		t.Fatalf("GetWithin(k) = %#v, %v; want value %q at revision %d", entry, err, "one", rev)
	}

	// Create over a live value: nats.ErrKeyExists, IsCASConflict, *nats.APIError 10071.
	_, err = kv.CreateWithin(ctx, "k", []byte("two"))
	var apiErr *nats.APIError
	if !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) || !errors.As(err, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("CreateWithin over live key = %v, want nats.ErrKeyExists, IsCASConflict and *nats.APIError 10071", err)
	}

	// Update at the current revision succeeds; Update at the stale one matches both legacy CAS
	// errors and *nats.APIError 10071.
	rev2, err := kv.UpdateWithin(ctx, "k", []byte("two"), rev)
	if err != nil || rev2 <= rev {
		t.Fatalf("UpdateWithin(k, %d) = %d, %v; want revision past %d", rev, rev2, err, rev)
	}
	_, err = kv.UpdateWithin(ctx, "k", []byte("stale"), rev)
	apiErr = nil
	if !errors.Is(err, nats.ErrKeyRevisionMismatch) || !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) || !errors.As(err, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("UpdateWithin at stale revision = %v, want nats.ErrKeyRevisionMismatch, nats.ErrKeyExists, IsCASConflict and *nats.APIError 10071", err)
	}

	// Put overwrites whatever revision is there.
	rev3, err := kv.PutWithin(ctx, "k", []byte("three"))
	if err != nil || rev3 <= rev2 {
		t.Fatalf("PutWithin(k) = %d, %v; want revision past %d", rev3, err, rev2)
	}
	entry, err = kv.GetWithin(ctx, "k")
	if err != nil || string(entry.Value()) != "three" || entry.Revision() != rev3 {
		t.Fatalf("GetWithin(k) after PutWithin = %v, %v; want %q at %d", entry, err, "three", rev3)
	}

	// Delete marker: GetWithin answers nats.ErrKeyNotFound, CreateWithin writes over it.
	if err := kv.Delete("k"); err != nil {
		t.Fatalf("delete k: %v", err)
	}
	if _, err := kv.GetWithin(ctx, "k"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("GetWithin(k) after delete = %v, want nats.ErrKeyNotFound", err)
	}
	if _, err := kv.CreateWithin(ctx, "k", []byte("reborn")); err != nil {
		t.Fatalf("CreateWithin over delete marker: %v", err)
	}

	// Wrapper's own checks and tooLarge: invalid subject, invalid alphabet, oversize value.
	for _, operation := range withinOperations {
		call := func(key string, value []byte) error { return operation.call(ctx, kv, key, value, 0) }
		name := operation.name
		if err := call("a..b", []byte("v")); !errors.Is(err, ErrInvalidSubject) || !errors.Is(err, ErrRefused) {
			t.Errorf("%s(a..b) = %v, want ErrInvalidSubject", name, err)
		}
		if err := call("bad!key", []byte("v")); !errors.Is(err, ErrInvalidKey) || !errors.Is(err, ErrRefused) {
			t.Errorf("%s(bad!key) = %v, want ErrInvalidKey", name, err)
		}
		if name == "get" {
			continue
		}
		oversize := make([]byte, valueBound+1)
		err := call("size_"+name, oversize)
		if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), strconv.Itoa(len(oversize))) || !strings.Contains(err.Error(), strconv.Itoa(valueBound)) {
			t.Errorf("%s of %d bytes = %v, want ErrTooLarge naming %d and %d", name, len(oversize), err, len(oversize), valueBound)
		}
	}
}

// plantedAnswerKV is a jetstream.KeyValue whose get and write calls return err without sending
// anything, so a row can test how each *Within method maps jetstream errors a single server does
// not produce (such as a replicated stream's 10164 wrong-last-sequence refusal). CreateWithin's
// writes are Updates, and a refusal of its first write reads the real bucket's key once.
type plantedAnswerKV struct {
	jetstream.KeyValue
	err error
}

func (p plantedAnswerKV) Get(context.Context, string) (jetstream.KeyValueEntry, error) {
	return nil, p.err
}
func (p plantedAnswerKV) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, p.err
}
func (p plantedAnswerKV) Put(context.Context, string, []byte) (uint64, error) {
	return 0, p.err
}

// Each *Within method maps the jetstream package's not-found, exists, revision-mismatch and
// *jetstream.APIError answers - replicated 10164 CAS conflicts and non-CAS API errors among them -
// to the legacy errors callers match.
func TestKeyValueWithinMapsJetStreamErrorsToLegacyErrors(t *testing.T) {
	t.Parallel()
	base := withinBucket(t, testnats.URL(t), "kv_within_err_map", nil)
	ctx := testwait.Context(t)

	api10071 := &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 1"}
	api10164 := &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequenceConstant, Description: "wrong last sequence: 1"}
	api10077 := &jetstream.APIError{Code: 500, ErrorCode: 10077, Description: "maximum messages exceeded"}

	rows := []struct {
		name        string
		planted     error
		call        func(kv KeyValue) error
		wantIs      []error
		wantAPI     *nats.APIError
		wantCAS     bool
		wantNoMatch []error
	}{
		{
			name:    "GetWithin maps jetstream.ErrKeyNotFound",
			planted: jetstream.ErrKeyNotFound,
			call:    func(kv KeyValue) error { _, err := kv.GetWithin(ctx, "k"); return err },
			wantIs:  []error{nats.ErrKeyNotFound, jetstream.ErrKeyNotFound},
		},
		{
			name:    "CreateWithin maps 10071 ErrKeyExists",
			planted: fmt.Errorf("nats: %w: key exists", api10071),
			call:    func(kv KeyValue) error { _, err := kv.CreateWithin(ctx, "k", []byte("v")); return err },
			wantIs:  []error{nats.ErrKeyExists, jetstream.ErrKeyExists},
			wantAPI: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: api10071.Description},
			wantCAS: true,
		},
		{
			name:    "CreateWithin maps replicated 10164 ErrKeyExists",
			planted: fmt.Errorf("nats: %w: %w", api10164, jetstream.ErrKeyExists),
			call:    func(kv KeyValue) error { _, err := kv.CreateWithin(ctx, "k", []byte("v")); return err },
			wantIs:  []error{nats.ErrKeyExists, jetstream.ErrKeyExists},
			wantAPI: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant, Description: api10164.Description},
			wantCAS: true,
		},
		{
			name:    "UpdateWithin maps 10071 revision mismatch to ErrKeyRevisionMismatch and ErrKeyExists",
			planted: fmt.Errorf("nats: %w: %w", api10071, jetstream.ErrKeyRevisionMismatch),
			call:    func(kv KeyValue) error { _, err := kv.UpdateWithin(ctx, "k", []byte("v"), 1); return err },
			wantIs:  []error{nats.ErrKeyRevisionMismatch, nats.ErrKeyExists, jetstream.ErrKeyRevisionMismatch},
			wantAPI: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: api10071.Description},
			wantCAS: true,
		},
		{
			name:    "UpdateWithin maps replicated 10164 revision mismatch to ErrKeyRevisionMismatch and ErrKeyExists",
			planted: fmt.Errorf("nats: %w: %w", api10164, jetstream.ErrKeyRevisionMismatch),
			call:    func(kv KeyValue) error { _, err := kv.UpdateWithin(ctx, "k", []byte("v"), 1); return err },
			wantIs:  []error{nats.ErrKeyRevisionMismatch, nats.ErrKeyExists, jetstream.ErrKeyRevisionMismatch},
			wantAPI: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant, Description: api10164.Description},
			wantCAS: true,
		},
		{
			name:        "PutWithin maps *jetstream.APIError to *nats.APIError",
			planted:     fmt.Errorf("nats: %w", api10077),
			call:        func(kv KeyValue) error { _, err := kv.PutWithin(ctx, "k", []byte("v")); return err },
			wantAPI:     &nats.APIError{Code: 500, ErrorCode: 10077, Description: api10077.Description},
			wantCAS:     false,
			wantNoMatch: []error{nats.ErrKeyExists, nats.ErrKeyRevisionMismatch, nats.ErrKeyNotFound},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			kv := NewKeyValue(base.Legacy(), plantedAnswerKV{KeyValue: base.WatchHandle(), err: row.planted}, base.Streams())
			err := row.call(kv)
			if err == nil {
				t.Fatalf("got nil error, want mapped %v", row.planted)
			}
			for _, want := range row.wantIs {
				if !errors.Is(err, want) {
					t.Errorf("err = %v, want errors.Is(err, %v)", err, want)
				}
			}
			for _, notWant := range row.wantNoMatch {
				if errors.Is(err, notWant) {
					t.Errorf("err = %v, unexpectedly matches %v", err, notWant)
				}
			}
			if got := IsCASConflict(err); got != row.wantCAS {
				t.Errorf("IsCASConflict(%v) = %t, want %t", err, got, row.wantCAS)
			}
			if row.wantAPI != nil {
				var got *nats.APIError
				if !errors.As(err, &got) || *got != *row.wantAPI {
					t.Errorf("errors.As(*nats.APIError) = %#v, want %#v (err: %v)", got, row.wantAPI, err)
				}
			}
		})
	}
}

// Each *Within method ends with ctx: a cancelled ctx sends nothing and answers context.Canceled, and
// a call whose request is held in flight stays open until the deadline on the caller's clock is
// reached and then answers context.DeadlineExceeded.
func TestKeyValueWithinRespectsContextCancellationAndTimeout(t *testing.T) {
	t.Parallel()
	const bucket = "kv_within_ctx"
	proxy := testnats.StartProxy(t, testnats.URL(t))
	kv := withinBucket(t, proxy.URL(), bucket, nil)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, operation := range withinOperations {
		name := operation.name
		call := func() error { return operation.call(cancelled, kv, "cancelled", []byte("v"), 0) }
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s on a cancelled context = %v, want context.Canceled", name, err)
		}
	}
	if _, err := kv.Get("cancelled"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a cancelled write left key cancelled in the bucket: %v", err)
	}

	seedRev, err := kv.Put("held_update", []byte("seed"))
	if err != nil {
		t.Fatalf("seed held_update: %v", err)
	}
	const bound = 2 * time.Second
	for _, operation := range withinOperations {
		key := "held_" + operation.name
		subject := "$KV." + bucket + "." + key
		if operation.name == "get" {
			subject = "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + "." + key
		}
		t.Run(operation.name, func(t *testing.T) {
			fake := clocktest.New(time.Unix(1_700_000_000, 0))
			withheld := proxy.Withhold(subject, "")
			defer withheld.Release()

			callCtx, stop := clock.WithShownTimeout(fake, testwait.Context(t), bound)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- operation.call(callCtx, kv, key, []byte("v"), seedRev) }()

			testwait.Receive(t, operation.name+" request to reach the proxy", withheld.Held())
			fake.Advance(bound - time.Millisecond)
			select {
			case err := <-done:
				t.Fatalf("%s returned before its deadline: %v", operation.name, err)
			default:
			}
			fake.Advance(time.Millisecond)
			if err := testwait.Receive(t, operation.name+" to end at its deadline", done); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s at its deadline = %v, want context.DeadlineExceeded", operation.name, err)
			}
		})
	}
}

// A client that asked for stream message reads (WithStreamMessageReads, an edge listener's) makes
// GetWithin and CreateWithin without a direct get: every key read goes through STREAM.MSG.GET, and
// CreateWithin still writes over a delete marker and refuses a live key with nats.ErrKeyExists.
func TestKeyValueWithinWithStreamMessageReadsSendsNoDirectGet(t *testing.T) {
	t.Parallel()
	const bucket = "kv_within_stream_msg_reads"
	const key = "ses_live"
	stream := "KV_" + bucket
	uri := testnats.URL(t)
	kv := withinBucket(t, uri, bucket, nil, WithStreamMessageReads())

	watcher, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect watcher: %v", err)
	}
	t.Cleanup(watcher.Close)
	directGets, err := watcher.Conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatalf("subscribe direct gets: %v", err)
	}
	streamMsgGets, err := watcher.Conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatalf("subscribe stream message gets: %v", err)
	}
	if err := watcher.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	ctx := testwait.Context(t)
	rev, err := kv.CreateWithin(ctx, key, []byte("first"))
	if err != nil {
		t.Fatalf("CreateWithin(%s): %v", key, err)
	}
	entry, err := kv.GetWithin(ctx, key)
	if err != nil || string(entry.Value()) != "first" || entry.Revision() != rev {
		t.Fatalf("GetWithin(%s) = %v, %v; want %q at %d", key, entry, err, "first", rev)
	}
	if _, err := kv.GetWithin(ctx, "absent"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("GetWithin(absent) = %v, want nats.ErrKeyNotFound", err)
	}
	if err := kv.Delete(key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	if _, err := kv.GetWithin(ctx, key); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("GetWithin(%s) after delete = %v, want nats.ErrKeyNotFound", key, err)
	}
	if _, err := kv.CreateWithin(ctx, key, []byte("second")); err != nil {
		t.Fatalf("CreateWithin(%s) over delete marker: %v", key, err)
	}
	if _, err := kv.CreateWithin(ctx, key, []byte("third")); !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) {
		t.Fatalf("CreateWithin(%s) over live value = %v, want nats.ErrKeyExists", key, err)
	}
	if sent := requestFor(t, directGets, stream, noRequestFor); sent != nil {
		t.Fatalf("a WithStreamMessageReads handle sent the direct get %s", sent.Subject)
	}
	if requestFor(t, streamMsgGets, stream, testwait.Remaining(t, 30*time.Second)) == nil {
		t.Fatalf("a WithStreamMessageReads handle sent no stream message get of %s", stream)
	}
	// The control: a handle that reads directly sends the direct get the subscription sees.
	plain := withinBucket(t, uri, bucket, nil)
	if _, err := plain.GetWithin(ctx, key); err != nil {
		t.Fatalf("GetWithin(%s) on a handle that reads directly: %v", key, err)
	}
	if requestFor(t, directGets, stream, testwait.Remaining(t, 30*time.Second)) == nil {
		t.Fatalf("a handle that reads directly sent no direct get of %s the subscription saw", stream)
	}
}

// withinOperation is one call a caller bounds by its context: a read of key (GetWithin) or a write
// of value under it (CreateWithin, UpdateWithin at revision, PutWithin).
type withinOperation struct {
	name string
	call func(ctx context.Context, kv KeyValue, key string, value []byte, revision uint64) error
}

// withinOperations is every call a caller bounds by its context.
var withinOperations = []withinOperation{
	{"get", func(ctx context.Context, kv KeyValue, key string, _ []byte, _ uint64) error {
		_, err := kv.GetWithin(ctx, key)
		return err
	}},
	{"create", func(ctx context.Context, kv KeyValue, key string, value []byte, _ uint64) error {
		_, err := kv.CreateWithin(ctx, key, value)
		return err
	}},
	{"update", func(ctx context.Context, kv KeyValue, key string, value []byte, revision uint64) error {
		_, err := kv.UpdateWithin(ctx, key, value, revision)
		return err
	}},
	{"put", func(ctx context.Context, kv KeyValue, key string, value []byte, _ uint64) error {
		_, err := kv.PutWithin(ctx, key, value)
		return err
	}},
}

// rawWithinCalls is a jetstream handle that reports each get and write it is handed as the call
// begins, before the handle calls nats.go (began), and once it has returned (ended): a row knows the
// call was handed to the jetstream handle, and joins a call its caller abandoned. CreateWithin's
// writes are Updates. began does not say that the call waits for nats.go's connection lock, which a
// row that needs it waits for after began, reading the call by its method (rawWithinFrames).
type rawWithinCalls struct {
	jetstream.KeyValue
	began chan struct{}
	ended chan struct{}
}

func (r rawWithinCalls) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	r.began <- struct{}{}
	defer func() { r.ended <- struct{}{} }()
	return r.KeyValue.Get(ctx, key)
}

func (r rawWithinCalls) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	r.began <- struct{}{}
	defer func() { r.ended <- struct{}{} }()
	return r.KeyValue.Update(ctx, key, value, revision)
}

func (r rawWithinCalls) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	r.began <- struct{}{}
	defer func() { r.ended <- struct{}{} }()
	return r.KeyValue.Put(ctx, key, value)
}

// rawWithinFrames names, for each operation of withinOperations, the method of rawWithinCalls its
// jetstream call runs, as a goroutine's trace spells a method with a value receiver
// (testnats.AwaitCallParkedOnLock): GetWithin's call is a Get, CreateWithin's and UpdateWithin's are
// Updates, and PutWithin's is a Put.
var rawWithinFrames = map[string]string{
	"get":    "github.com/sjawhar/envoy/internal/bus.rawWithinCalls.Get",
	"create": "github.com/sjawhar/envoy/internal/bus.rawWithinCalls.Update",
	"update": "github.com/sjawhar/envoy/internal/bus.rawWithinCalls.Update",
	"put":    "github.com/sjawhar/envoy/internal/bus.rawWithinCalls.Put",
}

// Each call a caller bounds by its context answers at that bound while nats.go holds its
// connection lock through a reconnect's handshake. A context alone does not end the jetstream
// call: nats.go takes the lock to send its request, and takes it again to forget the reply once the
// context ends, so the call itself waits out the handshake. The bus waits for the call only within
// the context (Bounded), and the abandoned call runs on to its own end.
//
// The rows are get, create, update and put, on a handle that reads directly and on one that reads
// by stream message gets (WithStreamMessageReads, an edge listener's), each with the handshake held
// before the call is sent ("before_send") and after its request has left the client ("after_send":
// the proxy withholds it, so no answer comes, and the connection is dropped under it). A
// before_send row learns that its jetstream call was handed to the jetstream handle
// (rawWithinCalls), then waits until the call waits for nats.go's connection lock, which the held
// handshake holds (testnats.AwaitCallParkedOnLock): a call whose context ended before nats.go's
// request read it would answer that end without waiting for the lock. The caller's bound is a
// second on a fake: the row moves the fake to a millisecond short of it and requires no answer,
// then to the bound and requires context.DeadlineExceeded within the handshake attempt held when
// the call began (HandshakeHold.AnswersWithinAttempt, which requires the lock still held then). It
// then releases the hold and joins the abandoned call. The stream message get reads from the
// leader, which waits for its request within its context already (namedRead): that row is a
// control that passes either way.
//
// The negative control makes the jetstream call on the caller's goroutine: then no answer comes
// while the attempt is held, and the wait for it fails the row naming it.
func TestKeyValueWithinReturnsAtItsDeadlineDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	for _, streamMessages := range []bool{false, true} {
		for _, operation := range withinOperations {
			for _, phase := range []string{"before_send", "after_send"} {
				t.Run(fmt.Sprintf("%s/stream_message_reads_%t/%s", operation.name, streamMessages, phase), func(t *testing.T) {
					t.Parallel()
					const bucket, key = "within_handshake", "held"
					hold := testnats.StartHandshakeHold(t, testnats.URL(t))
					options := []ConnectOption{WithClock(clocktest.Held()), WithPromptReconnect()}
					if streamMessages {
						options = append(options, WithStreamMessageReads())
					}
					kv := withinBucket(t, hold.URL(), bucket, nil, options...)
					conn := kv.Conn()
					// Registered after the client's close, so they run before it: nats.go's Close
					// waits for the lock a held handshake holds.
					t.Cleanup(hold.Restore)
					t.Cleanup(hold.Release)
					var revision uint64
					if operation.name != "create" {
						var err error
						if revision, err = kv.Put(key, []byte("seed")); err != nil {
							t.Fatalf("seed %s: %v", key, err)
						}
					}
					raw := rawWithinCalls{KeyValue: kv.WatchHandle(), began: make(chan struct{}, 1), ended: make(chan struct{}, 1)}
					kv = NewKeyValue(kv.Legacy(), raw, kv.Streams())
					// The leader's get is no jetstream call: it is made through the legacy context.
					jetstreamCall := !(streamMessages && operation.name == "get")
					subject := "$KV." + bucket + "." + key
					switch {
					case operation.name != "get":
					case streamMessages:
						subject = "$JS.API.STREAM.MSG.GET.KV_" + bucket
					default:
						subject = "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + "." + key
					}
					withheld := hold.Withhold(subject, "")
					defer withheld.Release()
					if phase == "before_send" {
						hold.HoldReconnectUntilEnded(t, conn)
					}
					fake := clocktest.New(time.Unix(1_700_000_000, 0))
					ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), bound)
					defer cancel()
					answered := make(chan error, 1)
					go func() { answered <- operation.call(ctx, kv, key, []byte("next"), revision) }()
					switch {
					case phase == "after_send":
						testwait.Receive(t, operation.name+"'s request to leave the client", withheld.Held())
						hold.HoldReconnectUntilEnded(t, conn)
					case jetstreamCall:
						testwait.Receive(t, operation.name+"'s jetstream call to begin during the held handshake", raw.began)
						testnats.AwaitCallParkedOnLock(t, rawWithinFrames[operation.name])
					}
					fake.Advance(bound - time.Millisecond)
					select {
					case err := <-answered:
						t.Fatalf("%s answered a millisecond before its caller's bound: %v", operation.name, err)
					default:
					}
					fake.Advance(time.Millisecond)
					answers := hold.AnswersWithinAttempt(t, conn, operation.name+" at its caller's bound", func() error { return <-answered })
					if !errors.Is(answers[0], context.DeadlineExceeded) {
						t.Fatalf("%s at its caller's bound during the held handshake = %v, want context.DeadlineExceeded", operation.name, answers[0])
					}
					releaseUntilConnected(t, hold, conn)
					if jetstreamCall {
						testwait.Receive(t, "the abandoned jetstream call of "+operation.name+" to return once the hold was released", raw.ended)
					}
				})
			}
		}
	}
}

// observedWrites is a jetstream handle that counts the writes it is handed and hands each write's
// own answer to the row as the write returns, before the bus reads anything about it.
type observedWrites struct {
	jetstream.KeyValue
	writes  atomic.Int64
	answers chan error
}

func (o *observedWrites) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	o.writes.Add(1)
	stored, err := o.KeyValue.Update(ctx, key, value, revision)
	o.answers <- err
	return stored, err
}

func (o *observedWrites) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	o.writes.Add(1)
	stored, err := o.KeyValue.Put(ctx, key, value)
	o.answers <- err
	return stored, err
}

// A write a caller bounds by its context that the stream refuses for its size answers ErrTooLarge
// at that bound even when the answer's one diagnostic, the read of the bucket's largest value, is
// held: the read is made within what is left of the caller's context (tooLargeWithin), and a read
// that context ends leaves the limit out of the answer.
//
// The rows are create, update and put of a value one byte past the bucket's MaxValueSize. Each
// requires the stream's own refusal of the one write (API 10054), then holds only the STREAM.INFO
// the diagnostic sends. The client's own clock is a fake nothing moves, so only the caller's bound,
// a second on another fake, can end that read. With the bound reached first, the answer is
// ErrTooLarge, a *nats.APIError with code 10054 and the value's size, without the limit, and comes
// while the read is still held. With the read released first, the answer names the limit too.
// Either way the write is sent once.
//
// The negative control makes the diagnostic under a context of its own (tooLarge): then the answer
// waits for the held read, and the row fails at its wait for the answer.
func TestKeyValueWithinTooLargeDiagnosticEndsWithTheCaller(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	for _, operation := range withinOperations[1:] {
		for _, releasedFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/diagnostic_released_first_%t", operation.name, releasedFirst), func(t *testing.T) {
				t.Parallel()
				const bucket, key, largest = "within_oversize", "large", 1024
				proxy := testnats.StartProxy(t, testnats.URL(t))
				kv := withinBucket(t, proxy.URL(), bucket, func(c *nats.KeyValueConfig) { c.MaxValueSize = largest }, WithClock(clocktest.Held()))
				var revision uint64
				if operation.name == "update" {
					var err error
					if revision, err = kv.Put(key, []byte("seed")); err != nil {
						t.Fatalf("seed %s: %v", key, err)
					}
				}
				observed := &observedWrites{KeyValue: kv.WatchHandle(), answers: make(chan error, 2)}
				kv = NewKeyValue(kv.Legacy(), observed, kv.Streams())
				info := proxy.Withhold(openSubject(bucket), "")
				defer info.Release()
				fake := clocktest.New(time.Unix(1_700_000_000, 0))
				ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), bound)
				defer cancel()
				value := make([]byte, largest+1)
				answered := make(chan error, 1)
				go func() { answered <- operation.call(ctx, kv, key, value, revision) }()
				refusal := testwait.Receive(t, "the stream's answer to the oversized "+operation.name, observed.answers)
				var refused *jetstream.APIError
				if !errors.As(refusal, &refused) || refused.ErrorCode != jsStreamMessageExceedsMaximum {
					t.Fatalf("the stream answered the oversized %s with %v, want API error %d", operation.name, refusal, jsStreamMessageExceedsMaximum)
				}
				testwait.Receive(t, "the diagnostic's read of the bucket's largest value to be held", info.Held())
				if releasedFirst {
					info.Release()
				} else {
					fake.Advance(bound)
				}
				err := testwait.Receive(t, "the oversized "+operation.name+" to answer within its caller's bound while its diagnostic is held", answered)
				var api *nats.APIError
				if !errors.Is(err, ErrTooLarge) || !errors.As(err, &api) || api.ErrorCode != jsStreamMessageExceedsMaximum || !strings.Contains(err.Error(), strconv.Itoa(len(value))) {
					t.Fatalf("the oversized %s = %v, want ErrTooLarge with API error %d naming its %d bytes", operation.name, err, jsStreamMessageExceedsMaximum, len(value))
				}
				if limit := fmt.Sprintf(", %d bytes with its headers", largest); strings.Contains(err.Error(), limit) != releasedFirst {
					t.Fatalf("the oversized %s = %v; the bucket's limit is named: %t, want %t, whether the diagnostic answered first", operation.name, err, !releasedFirst, releasedFirst)
				}
				if writes := observed.writes.Load(); writes != 1 {
					t.Fatalf("the oversized %s sent %d writes, want 1", operation.name, writes)
				}
			})
		}
	}
}

// CreateWithin answers a failure of its marker probe as that failure, never as a conflict: a key
// whose newest message is a delete marker refuses the create's first write (wrong last sequence),
// and the create must read that message before it writes over it. Reported as a conflict, an
// outage of that read would make a caller that retries a conflict (legionagents' claim) take it for
// another writer's claim.
//
// The rows read directly and by stream message gets (WithStreamMessageReads), each over a real
// delete marker. The row requires the stream's own refusal of the first write, then ends the probe
// three ways: its caller's bound reached while the proxy withholds it ("deadline"), its caller's
// cancel while it is withheld ("cancel"), and the grant's refusal of the probe's subject, the direct
// get or the leader's stream message get, before the caller's bound ("refused"). The answer is
// context.DeadlineExceeded, context.Canceled or ErrPublishDenied respectively, never IsCASConflict,
// and no second write is sent. TestKeyValueWithinMatchesLegacyAnswers and
// TestKeyValueWithinWithStreamMessageReadsSendsNoDirectGet keep the answers over a live value and
// over a delete marker.
//
// The negative control answers a failed probe with the write's conflict, as the jetstream package's
// Create does: then every row fails its classification.
func TestCreateWithinReturnsAMarkerProbeFailure(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	for _, streamMessages := range []bool{false, true} {
		for _, end := range []string{"deadline", "cancel", "refused"} {
			t.Run(fmt.Sprintf("stream_message_reads_%t/%s", streamMessages, end), func(t *testing.T) {
				t.Parallel()
				const bucket, key = "within_failed_probe", "deleted"
				probe := "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + "." + key
				if streamMessages {
					probe = "$JS.API.STREAM.MSG.GET.KV_" + bucket
				}
				options := []ConnectOption{WithClock(clocktest.Held())}
				if streamMessages {
					options = append(options, WithStreamMessageReads())
				}
				uri := testnats.URL(t)
				if end == "refused" {
					// Every subject the bucket's open, its writes and the client's replies use, and
					// neither read of one key.
					seed, public := testnats.User(t)
					uri = testnats.StartNkeyGranted(t, public, "_INBOX.>", accountInfoSubject(), openSubject(bucket), createSubject(bucket),
						updateSubject(bucket), "$KV."+bucket+".>").URL
					options = append(options, WithEnvironment(testnats.SeedOnly(seed)))
				}
				// A row whose caller ends the probe reaches the server through a proxy that withholds
				// the probe; in the other the grant refuses it.
				var proxy *testnats.Proxy
				if end != "refused" {
					proxy = testnats.StartProxy(t, uri)
					uri = proxy.URL()
				}
				kv := withinBucket(t, uri, bucket, nil, options...)
				if _, err := kv.Put(key, []byte("first")); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
				if err := kv.Delete(key); err != nil {
					t.Fatalf("delete %s: %v", key, err)
				}
				observed := &observedWrites{KeyValue: kv.WatchHandle(), answers: make(chan error, 2)}
				kv = NewKeyValue(kv.Legacy(), observed, kv.Streams())
				var withheld *testnats.Withheld
				if proxy != nil {
					withheld = proxy.Withhold(probe, "")
					defer withheld.Release()
				}
				fake := clocktest.New(time.Unix(1_700_000_000, 0))
				ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), bound)
				defer cancel()
				sentAt := time.Now()
				answered := make(chan error, 1)
				go func() {
					_, err := kv.CreateWithin(ctx, key, []byte("second"))
					answered <- err
				}()
				if first := testwait.Receive(t, "the stream's answer to the create's first write", observed.answers); !IsCASConflict(legacyAnswer(first)) {
					t.Fatalf("the create's first write over the delete marker = %v, want the stream's wrong-last-sequence refusal", first)
				}
				want := context.DeadlineExceeded
				switch end {
				case "deadline":
					testwait.Receive(t, "the probe to be withheld", withheld.Held())
					fake.Advance(bound)
				case "cancel":
					testwait.Receive(t, "the probe to be withheld", withheld.Held())
					cancel()
					want = context.Canceled
				case "refused":
					// The bus reads the record of a refusal once the probe's wait has ended
					// (refusedAfter), so the bound is reached once the record holds it.
					testwait.Until(t, "the record of the grant's refusal of "+probe, func() (bool, bool) {
						held := kv.owner.holdsRefusal(probe, sentAt)
						return held, held
					})
					fake.Advance(bound)
					want = ErrPublishDenied
				}
				err := testwait.Receive(t, "the create to answer its probe's failure", answered)
				if !errors.Is(err, want) || IsCASConflict(err) {
					t.Fatalf("the create whose probe failed (%s) = %v, want %v and no conflict (IsCASConflict %t)", end, err, want, IsCASConflict(err))
				}
				if writes := observed.writes.Load(); writes != 1 {
					t.Fatalf("the create whose probe failed (%s) sent %d writes, want 1", end, writes)
				}
			})
		}
	}
}
