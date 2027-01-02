package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

	_, err = kv.CreateWithin(ctx, "k", []byte("two"))
	var apiErr *nats.APIError
	if !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) || !errors.As(err, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("CreateWithin over live key = %v, want nats.ErrKeyExists, IsCASConflict and *nats.APIError 10071", err)
	}

	rev2, err := kv.UpdateWithin(ctx, "k", []byte("two"), rev)
	if err != nil || rev2 <= rev {
		t.Fatalf("UpdateWithin(k, %d) = %d, %v; want revision past %d", rev, rev2, err, rev)
	}
	_, err = kv.UpdateWithin(ctx, "k", []byte("stale"), rev)
	apiErr = nil
	if !errors.Is(err, nats.ErrKeyRevisionMismatch) || !errors.Is(err, nats.ErrKeyExists) || !IsCASConflict(err) || !errors.As(err, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("UpdateWithin at stale revision = %v, want nats.ErrKeyRevisionMismatch, nats.ErrKeyExists, IsCASConflict and *nats.APIError 10071", err)
	}

	rev3, err := kv.PutWithin(ctx, "k", []byte("three"))
	if err != nil || rev3 <= rev2 {
		t.Fatalf("PutWithin(k) = %d, %v; want revision past %d", rev3, err, rev2)
	}
	entry, err = kv.GetWithin(ctx, "k")
	if err != nil || string(entry.Value()) != "three" || entry.Revision() != rev3 {
		t.Fatalf("GetWithin(k) after PutWithin = %v, %v; want %q at %d", entry, err, "three", rev3)
	}

	if err := kv.Delete("k"); err != nil {
		t.Fatalf("delete k: %v", err)
	}
	if _, err := kv.GetWithin(ctx, "k"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("GetWithin(k) after delete = %v, want nats.ErrKeyNotFound", err)
	}
	if _, err := kv.CreateWithin(ctx, "k", []byte("reborn")); err != nil {
		t.Fatalf("CreateWithin over delete marker: %v", err)
	}

	for name, call := range map[string]func(key string, val []byte) error{
		"GetWithin":    func(k string, _ []byte) error { _, err := kv.GetWithin(ctx, k); return err },
		"CreateWithin": func(k string, v []byte) error { _, err := kv.CreateWithin(ctx, k, v); return err },
		"UpdateWithin": func(k string, v []byte) error { _, err := kv.UpdateWithin(ctx, k, v, 0); return err },
		"PutWithin":    func(k string, v []byte) error { _, err := kv.PutWithin(ctx, k, v); return err },
	} {
		if err := call("a..b", []byte("v")); !errors.Is(err, ErrInvalidSubject) || !errors.Is(err, ErrRefused) {
			t.Errorf("%s(a..b) = %v, want ErrInvalidSubject", name, err)
		}
		if err := call("bad!key", []byte("v")); !errors.Is(err, ErrInvalidKey) || !errors.Is(err, ErrRefused) {
			t.Errorf("%s(bad!key) = %v, want ErrInvalidKey", name, err)
		}
		if name == "GetWithin" {
			continue
		}
		oversize := make([]byte, valueBound+1)
		err := call("size_"+strings.ToLower(name), oversize)
		if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), strconv.Itoa(len(oversize))) || !strings.Contains(err.Error(), strconv.Itoa(valueBound)) {
			t.Errorf("%s of %d bytes = %v, want ErrTooLarge naming %d and %d", name, len(oversize), err, len(oversize), valueBound)
		}
	}
}

type plantedAnswerKV struct {
	jetstream.KeyValue
	err error
}

func (p plantedAnswerKV) Get(context.Context, string) (jetstream.KeyValueEntry, error) {
	return nil, p.err
}
func (p plantedAnswerKV) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	return 0, p.err
}
func (p plantedAnswerKV) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, p.err
}
func (p plantedAnswerKV) Put(context.Context, string, []byte) (uint64, error) {
	return 0, p.err
}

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

func TestKeyValueWithinRespectsContextCancellationAndTimeout(t *testing.T) {
	t.Parallel()
	const bucket = "kv_within_ctx"
	proxy := testnats.StartProxy(t, testnats.URL(t))
	kv := withinBucket(t, proxy.URL(), bucket, nil)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, call := range map[string]func() error{
		"GetWithin":    func() error { _, err := kv.GetWithin(cancelled, "cancelled"); return err },
		"CreateWithin": func() error { _, err := kv.CreateWithin(cancelled, "cancelled", []byte("v")); return err },
		"UpdateWithin": func() error { _, err := kv.UpdateWithin(cancelled, "cancelled", []byte("v"), 0); return err },
		"PutWithin":    func() error { _, err := kv.PutWithin(cancelled, "cancelled", []byte("v")); return err },
	} {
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
	for _, tc := range []struct {
		name    string
		subject string
		call    func(ctx context.Context) error
	}{
		{
			name:    "GetWithin",
			subject: "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + ".held_get",
			call:    func(ctx context.Context) error { _, err := kv.GetWithin(ctx, "held_get"); return err },
		},
		{
			name:    "CreateWithin",
			subject: "$KV." + bucket + ".held_create",
			call: func(ctx context.Context) error {
				_, err := kv.CreateWithin(ctx, "held_create", []byte("v"))
				return err
			},
		},
		{
			name:    "UpdateWithin",
			subject: "$KV." + bucket + ".held_update",
			call: func(ctx context.Context) error {
				_, err := kv.UpdateWithin(ctx, "held_update", []byte("v"), seedRev)
				return err
			},
		},
		{
			name:    "PutWithin",
			subject: "$KV." + bucket + ".held_put",
			call:    func(ctx context.Context) error { _, err := kv.PutWithin(ctx, "held_put", []byte("v")); return err },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(time.Unix(1_700_000_000, 0))
			withheld := proxy.Withhold(tc.subject, "")
			defer withheld.Release()

			callCtx, stop := clock.WithShownTimeout(fake, testwait.Context(t), bound)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- tc.call(callCtx) }()

			testwait.Receive(t, tc.name+" request to reach the proxy", withheld.Held())
			fake.Advance(bound - time.Millisecond)
			select {
			case err := <-done:
				t.Fatalf("%s returned before its deadline: %v", tc.name, err)
			default:
			}
			fake.Advance(time.Millisecond)
			if err := testwait.Receive(t, tc.name+" to end at its deadline", done); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s at its deadline = %v, want context.DeadlineExceeded", tc.name, err)
			}
		})
	}
}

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
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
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
	if sent := requestBeforeMarker(t, kv.owner.Connection(), watcher.Connection(), directGets, stream); sent != nil {
		t.Fatalf("a WithStreamMessageReads handle sent the direct get %s", sent.Subject)
	}
	if requestFor(t, streamMsgGets, stream, testwait.Remaining(t, testwait.Margin())) == nil {
		t.Fatalf("a WithStreamMessageReads handle sent no stream message get of %s", stream)
	}

	plainJS, err := watcher.Conn.JetStream()
	if err != nil {
		t.Fatalf("open the plain JetStream context: %v", err)
	}
	plain, err := OpenKeyValue(ctx, watcher.Conn, plainJS, bucket)
	if err != nil {
		t.Fatalf("open %s on the plain connection: %v", bucket, err)
	}
	if err := plain.Delete(key); err != nil {
		t.Fatalf("the plain client deletes %s: %v", key, err)
	}
	if _, err := plain.CreateWithin(ctx, key, []byte("plain")); err != nil {
		t.Fatalf("the plain client creates %s over its delete marker: %v", key, err)
	}
	if requestFor(t, directGets, stream, testwait.Remaining(t, testwait.Margin())) == nil {
		t.Fatal("the plain client sent no direct get, so the watcher cannot distinguish the two modes")
	}
}

func TestAWriteWithinRefusesACrossedAcknowledgement(t *testing.T) {
	t.Parallel()
	const bucket, other = "kv_crossed_write", `{"stream":"OTHER","seq":900000}`
	uri, kv := leaderReadBucket(t, bucket)
	put(t, kv.Legacy(), "asked")
	last := put(t, kv.Legacy(), "asked")
	relay := testnats.StartUnansweredRelayOn(t, uri, "$KV."+bucket+".asked")
	through := openThrough(t, relay.URL(), bucket)
	own := func(revision uint64) string { return fmt.Sprintf(`{"stream":"KV_%s","seq":%d}`, bucket, revision) }
	update := func() (uint64, error) {
		return through.UpdateWithin(testwait.Context(t), "asked", []byte("new"), last)
	}
	for i, row := range []struct {
		name, acknowledged string
		write              func() (uint64, error)
	}{
		{"an update, acknowledged at the revision it replaces", own(last), update},
		{"an update, acknowledged below that revision", own(last - 1), update},
		{"an update, acknowledged by another stream", other, update},
		{"a create, acknowledged by another stream", other, func() (uint64, error) {
			return through.CreateWithin(testwait.Context(t), "asked", []byte("new"))
		}},
		{"a put, acknowledged by another stream", other, func() (uint64, error) {
			return through.PutWithin(testwait.Context(t), "asked", []byte("new"))
		}},
		{"a delete, acknowledged by another stream", other, func() (uint64, error) {
			return 0, through.DeleteWithHeader(testwait.Context(t), "asked", last, nil)
		}},
	} {
		answer := fmt.Sprintf("crossed.write.%d", i)
		testnats.RespondOn(t, kv.Conn(), answer, row.acknowledged)
		relay.Misdirect(0, 1, answer)
		got, err := row.write()
		if !errors.Is(err, ErrOtherAnswer) || IsCASConflict(err) || got != 0 || relay.Sent() != 1 {
			t.Errorf("%s: %d, %v after %d sends; want %v after 1", row.name, got, err, relay.Sent(), ErrOtherAnswer)
		}
	}
	if got, err := update(); err != nil || got != last+1 {
		t.Errorf("the same update with its own acknowledgement gives %d, %v; want %d", got, err, last+1)
	}
}

func TestABoundWriteAnsweredAfterTheResendLimitButInsideItsCallersDeadlineIsStored(t *testing.T) {
	t.Parallel()
	const bucket = "kv_within_delayed_ack"
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	kv := withinBucket(t, proxy.URL(), bucket, nil)
	kv.noStreamWait = 250 * time.Millisecond
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	js, err := observer.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the observer's JetStream: %v", err)
	}
	raw, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the observer's bucket: %v", err)
	}
	caller, cancel := context.WithTimeout(rowWait(t), 10*time.Second)
	defer cancel()
	proxy.FreezeServerReplies()
	defer proxy.Restore()
	done := make(chan error, 1)
	go func() {
		_, err := kv.PutWithin(caller, "delayed", []byte("stored"))
		done <- err
	}()
	testwait.Until(t, "the delayed put to be stored while its acknowledgement is held", func() (error, bool) {
		entry, err := raw.Get("delayed")
		return err, err == nil && string(entry.Value()) == "stored"
	})
	hold := time.NewTimer(2 * kv.noStreamWait)
	defer hold.Stop()
	select {
	case <-hold.C:
	case <-caller.Done():
		t.Fatalf("a bound put answered after the resend limit: caller ended while holding its reply: %v", caller.Err())
	}
	proxy.Restore()
	if err := testwait.Receive(t, "the delayed put's acknowledgement", done); err != nil {
		t.Fatalf("a bound put answered after the resend limit but inside its caller's deadline = %v, want it stored", err)
	}
	if entry, err := kv.GetWithin(rowWait(t), "delayed"); err != nil || string(entry.Value()) != "stored" {
		t.Fatalf("read delayed after its acknowledgement = %v, %v; want stored", entry, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestABoundWriteNoStreamTakesStopsAtTheResendLimitUnderALongCaller(t *testing.T) {
	t.Parallel()
	base := withinBucket(t, testnats.URL(t), "kv_within_retry_limit", nil)
	for _, withDeadline := range []bool{true, false} {
		t.Run(fmt.Sprintf("caller deadline %t", withDeadline), func(t *testing.T) {
			caller, cancel := context.WithCancel(context.Background())
			defer cancel()
			if withDeadline {
				var end context.CancelFunc
				caller, end = context.WithTimeout(caller, time.Hour)
				defer end()
			}
			kv := base
			kv.noStreamWait = time.Second
			var firstEntered, retryDeadline time.Time
			before := time.Now()
			reads := 0
			var mu sync.Mutex
			badSpan := ""
			kv.streams = streamReadFunc{stream: func(span context.Context, _ string) (jetstream.Stream, error) {
				mu.Lock()
				defer mu.Unlock()
				reads++
				deadline, ok := span.Deadline()
				if !ok || deadline.Before(before.Add(kv.noStreamLimit())) || deadline.After(firstEntered.Add(kv.noStreamLimit())) {
					badSpan = fmt.Sprintf("retry span ends at %v (present %t), want the limit from the first send's start", deadline, ok)
					cancel()
				}
				retryDeadline = deadline.Add(-NoStreamMargin)
				return nil, nil
			}}
			sends := 0
			_, err := writtenWithin(kv, caller, "retried", func(given context.Context) (int, error) {
				sends++
				deadline, ok := given.Deadline()
				if sends == 1 {
					firstEntered = time.Now()
					if callerDeadline, bounded := caller.Deadline(); bounded {
						if !ok || !deadline.Equal(callerDeadline.Add(-NoStreamMargin)) {
							t.Errorf("first send ends at %v (present %t), want only its caller's deadline less NoStreamMargin", deadline, ok)
						}
					} else if given != caller {
						t.Error("a first send without a caller deadline did not keep its caller context")
					}
				} else {
					mu.Lock()
					retryEnd := retryDeadline
					mu.Unlock()
					if !ok || !deadline.Equal(retryEnd) || sends > 2 {
						t.Errorf("want the resend limit to end the no-stream loop before the caller's deadline: send %d ends at %v, want %v", sends, deadline, retryEnd)
						cancel()
					}
					<-given.Done()
				}
				return sends, jetstream.ErrNoStreamResponse
			})
			mu.Lock()
			defer mu.Unlock()
			if !errors.Is(err, jetstream.ErrNoStreamResponse) || reads == 0 || caller.Err() != nil || badSpan != "" {
				t.Fatalf("want the resend limit to end the no-stream loop before the caller's deadline: answer %v after %d sends and %d stream reads, caller %v; %s", err, sends, reads, caller.Err(), badSpan)
			}
		})
	}
}
