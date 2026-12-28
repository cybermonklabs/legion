package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	sentAgainLine    = "envoy nats stream request unanswered; sending it again"
	refusedAgainLine = "envoy nats stream request refused while NATS reconnects; sending it again once connected"
)

func runHeld(call func() error) <-chan error {
	answers := make(chan error, 1)
	go func() { answers <- call() }()
	return answers
}

func heldNow(hold *testnats.ReplyHold, prefix string) <-chan *testnats.HeldReplies {
	held := make(chan *testnats.HeldReplies, 1)
	held <- hold.Hold(prefix)
	return held
}

func armOnce(hold *testnats.ReplyHold, prefix string) (func(), <-chan *testnats.HeldReplies) {
	held := make(chan *testnats.HeldReplies, 1)
	return sync.OnceFunc(func() { held <- hold.Hold(prefix) }), held
}

type armedStreamInfo struct {
	nats.JetStreamContext
	before bool
	arm    func()
}

func (j armedStreamInfo) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if j.before {
		j.arm()
	}
	info, err := j.JetStreamContext.StreamInfo(stream, opts...)
	if !j.before {
		j.arm()
	}
	return info, err
}

type armedLookup struct {
	nats.JetStreamContext
	arm func()
}

func (j armedLookup) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	j.arm()
	return kv, err
}

func awaitWithheld(t *testing.T, what string, held <-chan *testnats.HeldReplies, flush flushes, answers <-chan error) {
	t.Helper()
	var replies *testnats.HeldReplies
	testwait.Until(t, "the hold to withhold the reply of "+what, func() (struct{}, bool) {
		select {
		case err := <-answers:
			t.Fatalf("%s answered %v before the hold withheld its reply", what, err)
		default:
		}
		if replies == nil {
			select {
			case replies = <-held:
			default:
				return struct{}{}, false
			}
		}
		select {
		case <-replies.Withheld():
		default:
			return struct{}{}, false
		}
		if flush {
			select {
			case <-replies.Flushed():
			default:
				return struct{}{}, false
			}
		}
		return struct{}{}, true
	})
}

func answeredWhileCut(t *testing.T, hold *testnats.ReplyHold, client *Client, what string, held <-chan *testnats.HeldReplies, flush flushes, answers <-chan error) error {
	t.Helper()
	awaitWithheld(t, what, held, flush, answers)
	hold.Cut()
	err := testwait.Receive(t, what+" whose reply the drop lost", answers)
	connected := natsReadsConnected(client)
	hold.Restore()
	if connected {
		t.Fatalf("%s answered %v only once the client was connected again, want it answered while the client was disconnected", what, err)
	}
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return client.Connection().Status().String(), natsReadsConnected(client)
	})
	return err
}

func lostWhileCut(t *testing.T, hold *testnats.ReplyHold, client *Client, what string, held <-chan *testnats.HeldReplies, flush flushes, answers <-chan error) {
	t.Helper()
	if err := answeredWhileCut(t, hold, client, what, held, flush, answers); !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("%s whose reply the drop lost answered %v, want ErrRequestLostWithConnection", what, err)
	}
}

func answeredOnceBack(t *testing.T, hold *testnats.ReplyHold, what string, held <-chan *testnats.HeldReplies, answers <-chan error) error {
	t.Helper()
	awaitWithheld(t, what, held, noFlush, answers)
	hold.Cut()
	testwait.Quiet(t, "the answer of "+what, answers, outage,
		"a step that answers during the outage has ended on a send nats.go refused there (ErrReconnecting) rather than waiting for the connection and sending it again, as sentAgain and updateStream do (the keeper's read under its probe slot is made again by the keeper itself); no state of the step's says it is waiting for the reconnect, and the only later action, the restore, is what it waits for, so the row holds the outage for forty of the pauses between two sends")
	hold.Restore()
	return testwait.Receive(t, "the answer of "+what+" once the connection was back", answers)
}

func heldBucket(t *testing.T, client *Client, bucket string) KeyValue {
	t.Helper()
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket %s: %v", bucket, err)
	}
	return kv
}

// If this test fails because it is brittle, delete it.
func TestEveryStartAndKeeperCallWhoseReplyTheDropLostRecovers(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_caller_loss"
	streamRead := jsAPI("STREAM.INFO", "KV_"+bucket)
	usable := func(t *testing.T, kv KeyValue) {
		t.Helper()
		if _, err := kv.Put("key", []byte("value")); err != nil {
			t.Fatalf("a write through the handle the step answered: %v", err)
		}
	}
	ensure := func(t *testing.T, client *Client, js nats.JetStreamContext, kv *KeyValue) func() error {
		ctx := testwait.Context(t)
		return func() error {
			var err error
			*kv, err = EnsureKeyValue(ctx, client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			return err
		}
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T, client *Client, hold *testnats.ReplyHold)
	}{
		{"createBucketStream", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			var kv KeyValue
			held := heldNow(hold, jsAPI("STREAM.CREATE", "KV_"+bucket))
			if err := answeredOnceBack(t, hold, "a bucket's create", held, runHeld(ensure(t, client, client.JS(), &kv))); err != nil {
				t.Fatalf("the open whose create the drop lost = %v, want the bucket open once the connection was back", err)
			}
			usable(t, kv)
		}},
		{"ensureKeyValue's lookup", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			var kv KeyValue
			if err := answeredOnceBack(t, hold, "a bucket's lookup", heldNow(hold, streamRead), runHeld(ensure(t, client, client.JS(), &kv))); err != nil {
				t.Fatalf("the open whose lookup the drop lost = %v, want the bucket open once the connection was back", err)
			}
			usable(t, kv)
		}},
		{"ensureKeyValue's read of the bucket it found", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			arm, held := armOnce(hold, streamRead)
			var kv KeyValue
			if err := answeredOnceBack(t, hold, "a found bucket's read", held, runHeld(ensure(t, client, armedStreamInfo{client.JS(), true, arm}, &kv))); err != nil {
				t.Fatalf("the open whose read of the bucket it found the drop lost = %v, want the bucket open once the connection was back", err)
			}
			usable(t, kv)
		}},
		{"ensureKeyValue's handle open (wrapKeyValue)", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			arm, held := armOnce(hold, streamRead)
			var kv KeyValue
			if err := answeredOnceBack(t, hold, "a bucket's handle open", held, runHeld(ensure(t, client, armedStreamInfo{client.JS(), false, arm}, &kv))); err != nil {
				t.Fatalf("the open whose handle open the drop lost = %v, want the bucket open once the connection was back", err)
			}
			usable(t, kv)
		}},
		{"SetKeyValueMaxAge", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			var age time.Duration
			if err := answeredOnceBack(t, hold, "a bucket's age setting", heldNow(hold, streamRead), runHeld(func() error {
				var err error
				age, err = SetKeyValueMaxAge(testwait.Context(t), client.Conn, client.JS(), bucket, time.Hour)
				return err
			})); err != nil || age != time.Hour {
				t.Fatalf("the age setting whose read the drop lost = %v (%v), want the hour set once the connection was back", age, err)
			}
			if info, err := client.JS().StreamInfo("KV_" + bucket); err != nil || info.Config.MaxAge != time.Hour {
				t.Fatalf("the bucket's stream after the setting: %+v (%v), want a MaxAge of an hour", info, err)
			}
		}},
		{"keepStream", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			cfg := *client.streamConfig
			var restored []string
			if err := answeredOnceBack(t, hold, "a keeper's read of the stream", heldNow(hold, streamInfoSubject), runHeld(func() error {
				var err error
				restored, err = keepStream(testwait.Context(t), client.log(), client.JS(), &cfg, serverDefaultsAnUnsetCap(client.Conn.ConnectedServerVersion()))
				return err
			})); err != nil || len(restored) != 0 {
				t.Fatalf("the keeper's pass whose read the drop lost restored %v (%v), want the stream read once the connection was back and found needing nothing", restored, err)
			}
		}},
		{"readBucketStream, then raiseStream", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			var info *nats.StreamInfo
			err := answeredOnceBack(t, hold, "a keeper's read of a bucket it raises", heldNow(hold, streamRead), runHeld(func() error {
				ctx := testwait.Context(t)
				var err error
				if info, err = readBucketStream(ctx, client.log(), client, client.JS(), bucket); err != nil {
					return err
				}
				_, err = raiseStream(ctx, client.log(), client.JS(), info, 2)
				return err
			}))
			if info == nil || info.Config.Name != "KV_"+bucket {
				t.Fatalf("the keeper's read of a bucket it raises whose reply the drop lost = %+v (%v), want the bucket's stream read once the connection was back", info, err)
			}
			if err == nil || errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting) || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=2") {
				t.Fatalf("the raise whose read the drop lost = %v, want the server's refusal of a raise past one copy, read once the connection was back", err)
			}
		}},
		{"keepBuckets", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			record := &streamInfoAnswers{errs: map[int]error{}}
			if err := answeredOnceBack(t, hold, "a keeper's pass over a bucket it raises", heldNow(hold, streamRead), runHeld(func() error {
				client.keepBuckets(testwait.Context(t), recordedStreamInfo{client.JS(), record}, []string{bucket}, 2)
				return nil
			})); err != nil {
				t.Fatalf("the keeper's pass whose read of the bucket the drop lost = %v", err)
			}
			record.mu.Lock()
			calls := record.calls
			record.mu.Unlock()
			last, answered := record.answer(calls)
			if calls < 2 || !answered || last.err != nil {
				t.Fatalf("the keeper's pass made %d reads of the bucket, the last answered %t with %v, want the bucket read again and answered once the connection was back", calls, answered, last.err)
			}
		}},
		{"readStreamSubjects, under readDeployedSubjects", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			before := client.deployedSubjects.Load()
			if before == nil {
				t.Fatal("the owning client keeps no read of the stream's subjects after its start")
			}
			ctx := testwait.Context(t)
			read := func() error {
				if !client.readDeployedSubjects(ctx, client.Connection(), RequestTimeout) {
					return errors.New("the read reports the stream's subjects refused")
				}
				return nil
			}
			var kept *subjectsRead
			if err := answeredWhileCut(t, hold, client, "a read of the deployed subjects", heldNow(hold, streamInfoSubject), noFlush, runHeld(func() error {
				err := read()
				kept = client.deployedSubjects.Load()
				return err
			})); err != nil {
				t.Fatalf("the read of the deployed subjects whose reply the drop lost = %v", err)
			}
			if kept != before {
				t.Fatalf("the read whose reply the drop lost kept %+v, want the subjects the client held, %+v", kept, before)
			}
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
			if kept := client.deployedSubjects.Load(); kept.seq <= before.seq || len(kept.subjects) == 0 {
				t.Fatalf("the read made again once the connection was back kept %+v, want its own read of the subjects", kept)
			}
		}},
		{"OpenKeyValue's lookup", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			open := func() error {
				_, err := OpenKeyValue(testwait.Context(t), client.Conn, client.JS(), bucket)
				return err
			}
			lostWhileCut(t, hold, client, "a bucket's open", heldNow(hold, streamRead), noFlush, runHeld(open))
			if err := open(); err != nil {
				t.Fatalf("the open made again once the connection was back: %v", err)
			}
		}},
		{"OpenKeyValue's handle open (wrapKeyValue)", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			heldBucket(t, client, bucket)
			arm, held := armOnce(hold, streamRead)
			lostWhileCut(t, hold, client, "a bucket's open", held, noFlush, runHeld(func() error {
				_, err := OpenKeyValue(testwait.Context(t), client.Conn, armedLookup{client.JS(), arm}, bucket)
				return err
			}))
			if _, err := OpenKeyValue(testwait.Context(t), client.Conn, client.JS(), bucket); err != nil {
				t.Fatalf("the open made again once the connection was back: %v", err)
			}
		}},
		{"WrapKeyValue", func(t *testing.T, client *Client, hold *testnats.ReplyHold) {
			legacy, err := client.JS().KeyValue(heldBucket(t, client, bucket).Bucket())
			if err != nil {
				t.Fatalf("look the bucket up: %v", err)
			}
			wrap := func() error {
				_, err := WrapKeyValue(client.Conn, legacy)
				return err
			}
			lostWhileCut(t, hold, client, "a bucket's wrap", heldNow(hold, streamRead), noFlush, runHeld(wrap))
			if err := wrap(); err != nil {
				t.Fatalf("the wrap made again once the connection was back: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t)
			t.Cleanup(hold.Restore)
			row.run(t, client, hold)
		})
	}
}

type redialGate struct {
	armed   atomic.Bool
	entered chan struct{}
	enter   sync.Once
	release chan struct{}
	opened  sync.Once
}

func newRedialGate() *redialGate {
	return &redialGate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *redialGate) take(_ int, wait time.Duration) time.Duration {
	if !g.armed.Load() {
		return wait
	}
	g.enter.Do(func() { close(g.entered) })
	<-g.release
	return 0
}

func (g *redialGate) open() {
	g.opened.Do(func() {
		g.armed.Store(false)
		close(g.release)
	})
}

func redialGatedClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.ReplyHold, *redialGate) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	gate := newRedialGate()
	own := []ConnectOption{WithReplicas(1), WithPromptReconnect(), WithRedialWait(gate.take), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour)}
	if end, bounded := testwait.GiveUpAt(t); bounded {
		own = append(own, WithBucketReadTimeout(time.Until(end)))
	}
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, append(own, options...)...)...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(gate.open)
	if followedLife(client.Connection()) == nil {
		t.Fatal("nothing follows the client's connection, so no drop ends a life a send could take")
	}
	return client, hold, gate
}

func dropAtGate(hold *testnats.ReplyHold, gate *redialGate, conn *nats.Conn) {
	old := followedLife(conn)
	gate.armed.Store(true)
	hold.Drop()
	<-old
	<-gate.entered
}

type cutAtSendAgain struct {
	slog.Handler
	request string
	cut     func()
	once    *sync.Once
}

func (h cutAtSendAgain) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == sentAgainLine && loggedRequest(record, h.request) {
		h.once.Do(h.cut)
	}
	return h.Handler.Handle(ctx, record)
}

func (h cutAtSendAgain) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h cutAtSendAgain) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func loggedRequest(record slog.Record, request string) bool {
	named := false
	record.Attrs(func(attr slog.Attr) bool {
		named = attr.Key == "request" && attr.Value.String() == request
		return !named
	})
	return named
}

type recordedStreamInfo struct {
	nats.JetStreamContext
	record *streamInfoAnswers
}

type streamInfoAnswers struct {
	mu    sync.Mutex
	calls int
	errs  map[int]error
}

type streamInfoAnswer struct{ err error }

func (j recordedStreamInfo) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	j.record.mu.Lock()
	j.record.calls++
	call := j.record.calls
	j.record.mu.Unlock()
	info, err := j.JetStreamContext.StreamInfo(stream, opts...)
	j.record.mu.Lock()
	j.record.errs[call] = err
	j.record.mu.Unlock()
	return info, err
}

func (r *streamInfoAnswers) answer(call int) (streamInfoAnswer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	err, ok := r.errs[call]
	return streamInfoAnswer{err}, ok
}

func requireRefusedOn(t *testing.T, what string, err, refusal error, conn *nats.Conn) {
	t.Helper()
	var refused reconnectingSend
	if !errors.As(err, &refused) || !errors.Is(err, refusal) || errors.Is(err, ErrRequestLostWithConnection) || refused.conn != conn {
		t.Fatalf("%s answered %v, refused on %p, want %v named ErrReconnecting on the connection %p and no loss", what, err, refused.conn, refusal, conn)
	}
}

func awaitWithheldBefore[A any](t *testing.T, held *testnats.HeldReplies, step string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the hold to withhold the reply of the first read of "+step, step, answered, func() (bool, bool) {
		select {
		case <-held.Withheld():
			return true, true
		default:
			return false, false
		}
	})
}

func TestAKeepersReadSentAgainIntoAnOutageWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	client, hold, gate := redialGatedClient(t)
	conn := client.Connection()
	reads := clocktest.New(time.Now())
	ctx := withReadLimit(withWaitClock(testwait.Context(t), reads))
	record := &streamInfoAnswers{errs: map[int]error{}}
	logger := slog.New(cutAtSendAgain{Handler: captureLogs().logger.Handler(), request: Stream + " STREAM.INFO", once: &sync.Once{},
		cut: func() { dropAtGate(hold, gate, conn) }})
	held := hold.Hold(streamInfoSubject)
	cfg := *client.streamConfig
	step := runHeld(func() error {
		_, err := keepStream(ctx, logger, recordedStreamInfo{client.JS(), record}, &cfg, serverDefaultsAnUnsetCap(conn.ConnectedServerVersion()))
		return err
	})
	awaitWithheldBefore(t, held, "the keeper's pass", step)
	limit := reads.Now().Add(firstReadLimit)
	reads.AwaitArmedAt(t, "the limit of the keeper's first read", limit)
	reads.Set(limit)
	resent := testwait.UntilBeforeAnswer(t, "the answer of the keeper's read sent again", "the keeper's pass", step, func() (streamInfoAnswer, bool) {
		return record.answer(2)
	})
	requireRefusedOn(t, "the keeper's read sent again into the outage", resent.err, nats.ErrReconnectBufExceeded, conn)
	waitCap := limit.Add(RequestTimeout)
	testwait.UntilBeforeAnswer(t, "the read refused while NATS reconnects to wait for its connection (awaitReconnect's cap armed on the read clock)", "the keeper's pass", step, func() ([]time.Time, bool) {
		armed := reads.Armed()
		return armed, slices.ContainsFunc(armed, waitCap.Equal)
	})
	gate.open()
	if err := testwait.Receive(t, "the keeper's pass once the connection was back", step); err != nil {
		t.Fatalf("the keeper's pass whose read was sent again into the outage answered %v once the connection was back, want its read answered", err)
	}
}

func TestABucketHandleOpenRefusedWhileNATSReconnectsNamesItsConnection(t *testing.T) {
	t.Parallel()
	client, hold, gate := redialGatedClient(t)
	legacy, err := client.JS().KeyValue(heldBucket(t, client, "envoy_refused_open").Bucket())
	if err != nil {
		t.Fatalf("look the bucket up: %v", err)
	}
	conn := client.Connection()
	testwait.Receive(t, "the drop to end the connection's life with the reconnect held at the gate", runHeld(func() error {
		dropAtGate(hold, gate, conn)
		return nil
	}))
	_, err = WrapKeyValue(conn, legacy)
	requireRefusedOn(t, "the bucket handle's open while NATS reconnects", err, nats.ErrReconnectBufExceeded, conn)
}

func TestAStartsFirstSendRefusedWhileNATSReconnectsIsSentAgainOnceConnected(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_first_send"
	logs := captureLogs()
	client, hold, gate := redialGatedClient(t)
	heldBucket(t, client, bucket)
	conn := client.Connection()
	testwait.Receive(t, "the drop to end the connection's life with the reconnect held at the gate", runHeld(func() error {
		dropAtGate(hold, gate, conn)
		return nil
	}))
	reads := clocktest.New(time.Now())
	var kv KeyValue
	step := runHeld(func() error {
		var err error
		kv, err = ensureKeyValue(withWaitClock(testwait.Context(t), reads), logs.logger, startHangGuard, conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		return err
	})
	waitCap := reads.Now().Add(RequestTimeout)
	testwait.UntilBeforeAnswer(t, "the lookup refused while NATS reconnects to wait for its connection (awaitReconnect's cap armed on the read clock)", "the bucket's open", step, func() ([]time.Time, bool) {
		armed := reads.Armed()
		return armed, slices.ContainsFunc(armed, waitCap.Equal)
	})
	refusals := logs.recordsWithMsg(t, refusedAgainLine)
	if len(refusals) != 1 || refusals[0]["request"] != "KV_"+bucket+" STREAM.INFO" || refusals[0]["sent"] != float64(0) {
		t.Fatalf("the open logged %v, want one %q line naming the lookup KV_%s STREAM.INFO with no send made", refusals, refusedAgainLine, bucket)
	}
	gate.open()
	if err := testwait.Receive(t, "the bucket's open once the connection was back", step); err != nil {
		t.Fatalf("the open whose first lookup nats.go refused while it reconnected = %v once the connection was back, want the bucket open", err)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("a write through the handle the open answered: %v", err)
	}
}

func TestABucketCreateRefusedForNoServerVersionIsSentAgainOnceConnected(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_no_version_create"
	logs := captureLogs()
	var lossHeld atomic.Bool
	lossLetGo := make(chan struct{})
	letLossGo := sync.OnceFunc(func() { close(lossLetGo) })
	t.Cleanup(letLossGo)
	client, hold, gate := redialGatedClient(t, withLifeEndGate(func() {
		if lossHeld.Load() {
			<-lossLetGo
		}
	}))
	conn := client.Connection()
	lookup := armedLookup{JetStreamContext: client.JS(), arm: sync.OnceFunc(func() {
		lossHeld.Store(true)
		dropAtGate(hold, gate, conn)
	})}
	reads := clocktest.New(time.Now())
	var kv KeyValue
	step := runHeld(func() error {
		var err error
		kv, err = ensureKeyValue(withWaitClock(testwait.Context(t), reads), logs.logger, startHangGuard, conn, lookup, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		return err
	})
	waitCap := reads.Now().Add(RequestTimeout)
	testwait.UntilBeforeAnswer(t, "the create refused for no server version to wait for its connection (awaitReconnect's cap armed on the read clock)", "the bucket's ensure", step, func() ([]time.Time, bool) {
		armed := reads.Armed()
		return armed, slices.ContainsFunc(armed, waitCap.Equal)
	})
	refusals := logs.recordsWithMsg(t, refusedAgainLine)
	if len(refusals) != 1 || refusals[0]["request"] != "KV_"+bucket+" create" || refusals[0]["sent"] != float64(0) {
		t.Fatalf("the ensure logged %v, want one %q line naming the create KV_%s create with no send made", refusals, refusedAgainLine, bucket)
	}
	gate.open()
	if err := testwait.Receive(t, "the bucket's ensure once the connection was back", step); err != nil {
		t.Fatalf("the ensure whose create found no server version while NATS reconnected = %v once the connection was back, want the bucket made", err)
	}
	letLossGo()
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("a write through the handle the ensure answered: %v", err)
	}
}

type missDelivered struct {
	nats.JetStreamContext
	missed *atomic.Bool
}

func (j missDelivered) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		j.missed.Store(true)
	}
	return kv, err
}

type heldAtNextNow struct {
	*clocktest.Fake
	armed   *atomic.Bool
	reached chan<- struct{}
	resume  <-chan struct{}
	once    *sync.Once
}

func (c heldAtNextNow) Now() time.Time {
	if c.armed.Load() {
		c.once.Do(func() {
			c.reached <- struct{}{}
			<-c.resume
		})
	}
	return c.Fake.Now()
}

func TestABucketCreateThatMeetsADroppedConnectionNothingGatesIsSentAgainOnceConnected(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_no_version_create_ungated"
	logs := captureLogs()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	t.Cleanup(proxy.Restore)
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	if followedLife(conn) == nil {
		t.Fatal("nothing follows the client's connection, so its lookup would not run on the watched path")
	}
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	t.Cleanup(func() { _ = handed.DeleteKeyValue(bucket) })
	var missed atomic.Bool
	reached, resume := make(chan struct{}, 1), make(chan struct{})
	letEnsureGo := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(letEnsureGo)
	reads := clocktest.New(time.Now())
	afterMiss := heldAtNextNow{Fake: reads, armed: &missed, reached: reached, resume: resume, once: &sync.Once{}}
	var kv KeyValue
	step := runHeld(func() error {
		var err error
		kv, err = ensureKeyValue(withWaitClock(testwait.Context(t), afterMiss), logs.logger, startHangGuard, conn, missDelivered{JetStreamContext: handed, missed: &missed}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		return err
	})
	testwait.UntilBeforeAnswer(t, "the watched lookup to deliver its miss to the start (its read limit's clock read after the answer)", "the bucket's ensure", step, func() (bool, bool) {
		select {
		case <-reached:
			return true, true
		default:
			return false, false
		}
	})
	proxy.Cut()
	testwait.Until(t, "the connection to read as not connected once the proxy cut it", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status != nats.CONNECTED
	})
	letEnsureGo()
	waitCap := reads.Now().Add(RequestTimeout)
	testwait.UntilBeforeAnswer(t, "the create refused for no server version to wait for its connection (awaitReconnect's cap armed on the read clock)", "the bucket's ensure", step, func() ([]time.Time, bool) {
		armed := reads.Armed()
		return armed, slices.ContainsFunc(armed, waitCap.Equal)
	})
	refusals := logs.recordsWithMsg(t, refusedAgainLine)
	if len(refusals) != 1 || refusals[0]["request"] != "KV_"+bucket+" create" || refusals[0]["sent"] != float64(0) {
		t.Fatalf("the ensure logged %v, want one %q line naming the create KV_%s create with no send made", refusals, refusedAgainLine, bucket)
	}
	proxy.Restore()
	if err := testwait.Receive(t, "the bucket's ensure once the connection was back", step); err != nil {
		t.Fatalf("the ensure whose create found no server version while NATS reconnected = %v once the connection was back, want the bucket made", err)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("a write through the handle the ensure answered: %v", err)
	}
}

type refusedStreamUpdates struct {
	nats.JetStreamContext
	conn   *nats.Conn
	record *streamUpdateRefusals
}

type streamUpdateRefusals struct {
	mu     sync.Mutex
	refuse int
	sent   int
}

func (j refusedStreamUpdates) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	j.record.mu.Lock()
	j.record.sent++
	refused := j.record.sent <= j.record.refuse
	j.record.mu.Unlock()
	if refused {
		return nil, reconnectingOn(j.conn, nats.ErrReconnectBufExceeded)
	}
	return j.JetStreamContext.UpdateStream(cfg, opts...)
}

func (r *streamUpdateRefusals) sends() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent
}

func TestAnAgeSettingWhoseUpdateNATSRefusedBeforeItLeftSendsItAgain(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_update"
	client := sharedServerClient(t)
	heldBucket(t, client, bucket)
	conn := client.Connection()
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	record := &streamUpdateRefusals{refuse: 1}
	age, err := SetKeyValueMaxAge(testwait.Context(t), conn, refusedStreamUpdates{JetStreamContext: handed, conn: conn, record: record}, bucket, time.Hour)
	if err != nil || age != time.Hour {
		t.Fatalf("the age setting whose first update nats.go refused before it left = %s, %v, want 1h and nil", age, err)
	}
	if sent := record.sends(); sent != 2 {
		t.Fatalf("updates sent = %d, want 2: the one nats.go refused and the one sent again", sent)
	}
	if info, err := handed.StreamInfo("KV_" + bucket); err != nil || info.Config.MaxAge != time.Hour {
		t.Fatalf("the bucket's stream after the age setting = %+v, %v, want a max age of 1h", info, err)
	}
}

func raiseRig(t *testing.T, bucket string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := serverClient(t, cluster.Servers[0].URL()).Connection()
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	if _, err := handed.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket the open raises: %v", err)
	}
	return conn, handed
}

func TestARaiseWhoseUpdateNATSRefusedBeforeItLeftSendsItAgain(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_raise"
	conn, handed := raiseRig(t, bucket)
	record := &streamUpdateRefusals{refuse: 1}
	js := refusedStreamUpdates{JetStreamContext: handed, conn: conn, record: record}
	if _, err := EnsureKeyValue(testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("the open whose raise nats.go refused before it left = %v, want the bucket raised and open", err)
	}
	if sent := record.sends(); sent != 2 {
		t.Fatalf("raises sent = %d, want 2: the one nats.go refused and the one sent again", sent)
	}
	if info := testnats.AwaitSettledStream(t, handed, "KV_"+bucket); info.Config.Replicas != 3 {
		t.Fatalf("the raised stream has %d copies, want 3", info.Config.Replicas)
	}
}

func TestARaiseUnderAHeldLockWhoseUpdateNATSRefusedEndsOnTheRefusal(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_raise_held"
	conn, handed := raiseRig(t, bucket)
	record := &streamUpdateRefusals{refuse: 1}
	js := refusedStreamUpdates{JetStreamContext: handed, conn: conn, record: record}
	_, err := EnsureKeyValue(WithLockHeld(testwait.Context(t)), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if prefix := "raise KV_" + bucket + ": "; err == nil || !strings.HasPrefix(err.Error(), prefix) || !errors.Is(err, ErrReconnecting) || !errors.Is(err, nats.ErrReconnectBufExceeded) {
		t.Fatalf("the open under a held lock whose raise nats.go refused before it left = %v, want it named %q, holding ErrReconnecting and nats.go's refusal", err, prefix)
	}
	if sent := record.sends(); sent != 1 {
		t.Fatalf("raises sent under a held lock = %d, want 1: the refusal ends the open, so the lock is not held through a wait for the connection", sent)
	}
}

func refusedUntilTheGuard(t *testing.T, bucket string, call func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error) error {
	t.Helper()
	start := time.Now()
	fake := clocktest.New(start)
	conn := sharedServerClient(t, WithClock(fake), WithStartHangGuard(startHangGuard)).Connection()
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	if _, err := handed.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	t.Cleanup(func() { _ = handed.DeleteKeyValue(bucket) })
	record := &streamUpdateRefusals{refuse: 1 << 30}
	ended := runHeld(func() error {
		return call(context.Background(), conn, refusedStreamUpdates{JetStreamContext: handed, conn: conn, record: record})
	})
	testwait.UntilBeforeAnswer(t, "the update nats.go refused to be sent again", "the call", ended, func() (int, bool) {
		sent := record.sends()
		return sent, sent >= 2
	})
	return endsOnlyAt(t, fake, start.Add(startHangGuard), "the start's hang guard", ended)
}

func requireEndedOnTheRefusal(t *testing.T, what string, err error, prefix string) {
	t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), prefix) || !errors.Is(err, errHangGuard) || !errors.Is(err, ErrReconnecting) || !errors.Is(err, nats.ErrReconnectBufExceeded) {
		t.Fatalf("%s = %v, want it named %q, ending at the hang guard with ErrReconnecting and nats.go's last refusal in its chain", what, err, prefix)
	}
	if strings.Contains(err.Error(), ReplicasEnvVar) {
		t.Fatalf("%s = %v, want no setting named: the server judged nothing", what, err)
	}
}

func TestAnAgeSettingWhoseEveryUpdateNATSRefusesEndsAtTheHangGuardByName(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_age_never"
	err := refusedUntilTheGuard(t, bucket, func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
		_, err := SetKeyValueMaxAge(ctx, conn, js, bucket, time.Hour)
		return err
	})
	requireEndedOnTheRefusal(t, "the age setting whose every update nats.go refused", err, "set KV_"+bucket+" max age: ")
}

func TestARaiseWhoseEveryUpdateNATSRefusesEndsAtTheHangGuardByName(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_refused_raise_never"
	err := refusedUntilTheGuard(t, bucket, func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
		_, err := EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Replicas: 3})
		return err
	})
	requireEndedOnTheRefusal(t, "the open whose every raise nats.go refused", err, "raise KV_"+bucket+": ")
}

type scriptedSends struct {
	answers []error
	calls   atomic.Int32
}

func (s *scriptedSends) send() (struct{}, error) {
	call := s.calls.Add(1)
	if int(call) <= len(s.answers) {
		return struct{}{}, s.answers[call-1]
	}
	return struct{}{}, nil
}

func TestASendTheServerAnsweredIsNotSentAgainWhateverTheStatusReadFound(t *testing.T) {
	t.Parallel()
	answer := &nats.APIError{Code: 500, ErrorCode: 10074, Description: "replicas > 1 not supported in non-clustered mode"}
	sends := &scriptedSends{answers: []error{reconnectingSend{refusal: answer}}}
	_, err := sentAgain(testwait.Context(t), slog.New(slog.DiscardHandler), "KV_envoy_answered create", sends.send)
	if calls := sends.calls.Load(); calls != 1 || !errors.Is(err, answer) {
		t.Fatalf("a send the server answered with %v, labelled reconnecting, made %d calls and answered %v, want one call and that answer", answer, calls, err)
	}
}

func TestASendNATSRefusedBeforeItLeftIsSentAgain(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	sends := &scriptedSends{answers: []error{reconnectingSend{refusal: nats.ErrReconnectBufExceeded}}}
	if _, err := sentAgain(testwait.Context(t), logs.logger, "KV_envoy_refused create", sends.send); err != nil || sends.calls.Load() != 2 {
		t.Fatalf("a send nats.go refused once made %d calls and answered %v, want two calls and nil", sends.calls.Load(), err)
	}
	if refusals := logs.recordsWithMsg(t, refusedAgainLine); len(refusals) != 1 || refusals[0]["sent"] != float64(0) {
		t.Fatalf("the send logged %v, want one %q line with no send made", refusals, refusedAgainLine)
	}
}

func TestASendThatTimedOutWhileNATSReconnectedCountsAsASend(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	timedOut := reconnectingSend{refusal: fmt.Errorf("no answer within %s: %w", time.Second, context.DeadlineExceeded)}
	sends := &scriptedSends{answers: []error{timedOut}}
	if _, err := sentAgain(testwait.Context(t), logs.logger, "KV_envoy_timed_out STREAM.INFO", sends.send); err != nil || sends.calls.Load() != 2 {
		t.Fatalf("a send that timed out once made %d calls and answered %v, want two calls and nil", sends.calls.Load(), err)
	}
	if refusals := logs.recordsWithMsg(t, refusedAgainLine); len(refusals) != 0 {
		t.Fatalf("the send that timed out logged %v, want no %q line: it was sent", refusals, refusedAgainLine)
	}
	if again := logs.recordsWithMsg(t, sentAgainLine); len(again) != 1 || again[0]["sent"] != float64(1) {
		t.Fatalf("the send that timed out logged %v, want one %q line counting it as sent", again, sentAgainLine)
	}
}

type cancelAtRecord struct {
	message string
	at      int32
	seen    atomic.Int32
	cancel  context.CancelFunc
}

func (h *cancelAtRecord) Enabled(context.Context, slog.Level) bool { return true }

func (h *cancelAtRecord) Handle(_ context.Context, record slog.Record) error {
	if record.Message == h.message && h.seen.Add(1) == h.at {
		h.cancel()
	}
	return nil
}

func (h *cancelAtRecord) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *cancelAtRecord) WithGroup(string) slog.Handler { return h }

func TestAWaitThatEndsAfterRefusalsAloneHoldsTheLastRefusal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	sends := &scriptedSends{answers: []error{reconnectingSend{refusal: nats.ErrReconnectBufExceeded}, reconnectingSend{refusal: nats.ErrConnectionReconnecting}}}
	endAtTheSecond := slog.New(&cancelAtRecord{message: refusedAgainLine, at: 2, cancel: cancel})
	_, err := sentAgain(ctx, endAtTheSecond, "KV_envoy_refused STREAM.INFO", sends.send)
	if !errors.Is(err, ErrReconnecting) || !errors.Is(err, nats.ErrConnectionReconnecting) || errors.Is(err, nats.ErrReconnectBufExceeded) || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("a wait that ended after two refusals answered %v, want it to say nothing was sent, holding ErrReconnecting, nats.go's last refusal (%v) and not its first (%v), and the wait's end", err, nats.ErrConnectionReconnecting, nats.ErrReconnectBufExceeded)
	}
	if calls := sends.calls.Load(); calls != 2 {
		t.Fatalf("the wait made %d sends, want 2: it ended after the second refusal", calls)
	}
}

func TestAWaitThatEndsWhileTheSendAfterARefusalIsInFlightSaysThatSendDrewNoAnswer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	refusal := reconnectingSend{refusal: nats.ErrConnectionReconnecting}
	reached, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	var calls atomic.Int32
	ended := runCall(func() (struct{}, error) {
		return sentAgain(ctx, slog.New(slog.DiscardHandler), "KV_envoy_in_flight create", func() (struct{}, error) {
			if calls.Add(1) == 1 {
				return struct{}{}, refusal
			}
			close(reached)
			<-release
			return struct{}{}, nil
		})
	})
	testwait.Receive(t, "the send after the refusal to reach the server's stand-in", reached)
	cancel()
	_, err := ended.await(t, "the wait's end while the second send is held")
	if err == nil || strings.Contains(err.Error(), "nothing was sent") || !strings.Contains(err.Error(), "1 sends drew no answer") ||
		!errors.Is(err, nats.ErrConnectionReconnecting) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a wait that ended while the send after a refusal was held = %v, want it to say that send drew no answer, not that nothing was sent, holding the refusal before it (%v) and the wait's end", err, nats.ErrConnectionReconnecting)
	}
}

func TestEveryKeyValueAndStreamReadWhoseReplyTheDropLostAnswersTheLoss(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_lost_reply"
	keyWrites := "$KV." + bucket + "."
	directGet := jsAPI("DIRECT.GET", "KV_"+bucket) + "." + keyWrites
	leaderRead := jsAPI("STREAM.MSG.GET", "KV_"+bucket)
	put := func(t *testing.T, kv KeyValue, key string) uint64 {
		t.Helper()
		revision, err := kv.Put(key, []byte("value"))
		if err != nil {
			t.Fatalf("write %s: %v", key, err)
		}
		return revision
	}
	for _, row := range []struct {
		name    string
		options []ConnectOption
		run     func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue)
	}{
		{"KeyValue.DeleteAt", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "fenced")
			lostWhileCut(t, hold, client, "a fenced delete", heldNow(hold, keyWrites+"fenced"), noFlush, runHeld(func() error {
				_, err := kv.DeleteAt(testwait.Context(t), "fenced", revision)
				return err
			}))
			if _, err := kv.Get("fenced"); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("a read of the key once the connection was back = %v, want nats.ErrKeyNotFound: the lost delete landed", err)
			}
		}},
		{"KeyValue.DeleteAtRead of a key it may not read", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			key := strings.Repeat("k", maxSubjectBytes-getOverhead(bucket)+1)
			if err := kv.RefusesRead(key); !errors.Is(err, ErrRefused) {
				t.Fatalf("the handle's read of the row's key = %v, want it refused", err)
			}
			remove := func() error {
				_, err := kv.DeleteAtRead(testwait.Context(t), key)
				return err
			}
			lostWhileCut(t, hold, client, "a delete of a key the handle may not read", heldNow(hold, keyWrites+key), noFlush, runHeld(remove))
			if err := remove(); err != nil {
				t.Fatalf("the delete made again once the connection was back: %v", err)
			}
		}},
		{"KeyValue.GetRevisionFromLeader", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "revision")
			read := func() error {
				_, err := kv.GetRevisionFromLeader(testwait.Context(t), "revision", revision)
				return err
			}
			lostWhileCut(t, hold, client, "a leader read of a revision", heldNow(hold, leaderRead), noFlush, runHeld(read))
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
		}},
		{"KeyValue.newestMessage, under newestMarker", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			put(t, kv, "marked")
			if err := kv.Delete("marked"); err != nil {
				t.Fatalf("delete the key: %v", err)
			}
			lostWhileCut(t, hold, client, "a marker read", heldNow(hold, directGet+"marked"), noFlush, runHeld(func() error {
				_, err := kv.newestMarker("marked")
				return err
			}))
			if revision, err := kv.newestMarker("marked"); err != nil || revision == 0 {
				t.Fatalf("the marker read made again once the connection was back = %d (%v), want the delete marker's revision", revision, err)
			}
		}},
		{"KeyValue.GetLatest", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "latest")
			lostWhileCut(t, hold, client, "a read of a key and its revision", heldNow(hold, directGet+"latest"), noFlush, runHeld(func() error {
				_, err := kv.GetLatest("latest")
				return err
			}))
			if latest, err := kv.GetLatest("latest"); err != nil || latest.Revision != revision {
				t.Fatalf("the read made again once the connection was back = %+v (%v), want revision %d", latest, err, revision)
			}
		}},
		{"KeyValue.HeldEntries", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			put(t, kv, "held")
			lostWhileCut(t, hold, client, "a read of what the bucket holds", heldNow(hold, jsAPI("STREAM.INFO", "KV_"+bucket)), noFlush, runHeld(func() error {
				_, _, err := kv.HeldEntries(testwait.Context(t), ">")
				return err
			}))
			if _, entries, err := kv.HeldEntries(testwait.Context(t), ">"); err != nil || len(entries) != 1 {
				t.Fatalf("the read made again once the connection was back = %d entries (%v), want the one the bucket holds", len(entries), err)
			}
		}},
		{"streamMessageReads.read", []ConnectOption{WithStreamMessageReads()}, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "edge")
			for _, read := range []struct {
				what string
				call func() error
			}{
				{"an edge handle's read of a key", func() error { _, err := kv.Get("edge"); return err }},
				{"an edge handle's read of a revision", func() error { _, err := kv.GetRevision("edge", revision); return err }},
			} {
				lostWhileCut(t, hold, client, read.what, heldNow(hold, leaderRead), noFlush, runHeld(read.call))
				if err := read.call(); err != nil {
					t.Fatalf("%s made again once the connection was back: %v", read.what, err)
				}
			}
		}},
		{"Client.HandoverSuccessors", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, _ KeyValue) {
			read := func() error {
				_, err := client.HandoverSuccessors(testwait.Context(t), "ses_caller_loss")
				return err
			}
			lostWhileCut(t, hold, client, "a read of a session's handover successors", heldNow(hold, streamInfoSubject), noFlush, runHeld(read))
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
		}},
		{"Client.LastStoredSequence", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, _ KeyValue) {
			subject := contracts.AgentSubject(contracts.NoProject, "ses_caller_loss")
			read := func() error {
				_, err := client.LastStoredSequence(testwait.Context(t), subject)
				return err
			}
			lostWhileCut(t, hold, client, "a read of a subject's newest stored sequence", heldNow(hold, streamInfoSubject), withFlush, runHeld(read))
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
		}},
		{"KeyValue.firstDelivery's watch stop", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "history")
			var history []jetstream.KeyValueEntry
			if err := answeredWhileCut(t, hold, client, "a history read", heldNow(hold, jsAPI("CONSUMER.DELETE", "KV_"+bucket)), noFlush, runHeld(func() error {
				var err error
				history, err = kv.ReadHistory(testwait.Context(t), "history")
				return err
			})); err != nil || len(history) != 1 || history[0].Revision() != revision {
				t.Fatalf("a history read whose watch's stop the drop lost answered %d revisions (%v), want the key's one, at %d", len(history), err, revision)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client, err := ConnectOwningStream([]string{hold.URL()}, append([]ConnectOption{WithReplicas(1)}, row.options...)...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			row.run(t, client, hold, lostReplyBucket(t, client))
		})
	}

	t.Run("KeyValue.watchRefused's release", func(t *testing.T) {
		t.Parallel()
		named := watchRefusalCreate("named", "$KV."+watchRefusalBucket+".allowed")
		seed, public := testnats.User(t)
		hold := testnats.StartReplyHold(t, testnats.StartNkeyDenied(t, public, named))
		t.Cleanup(hold.Restore)
		reads := make(chan error, 4)
		client, err := Connect([]string{hold.URL()}, answered(t, WithEnvironment(testnats.SeedOnly(seed)), WithSignalledRecordRead(func(found error) { reads <- found }))...)
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		ctx := testwait.Context(t)
		kv, err := EnsureKeyValue(ctx, client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: watchRefusalBucket, Storage: nats.MemoryStorage})
		if err != nil {
			t.Fatalf("create the bucket: %v", err)
		}
		released := make(chan struct{})
		held := &heldWatch{KeyValue: kv.WatchHandle(), started: make(chan struct{}), released: released, release: sync.OnceFunc(func() { close(released) }), built: make(chan watchBuilt, 1)}
		t.Cleanup(held.release)
		watched := runHeld(func() error {
			watcher, err := NewKeyValue(kv.Legacy(), held, kv.Streams()).WatchKeys(ctx, "allowed")
			if err == nil {
				stopWatch(watcher)
			}
			return err
		})
		testwait.Receive(t, "the watch to reach its held construction", held.started)
		refuse(t, client, named)
		if found := testwait.Receive(t, "the watch's read of the record the refusal's signal woke", reads); found == nil {
			t.Fatal("the watch's read of the record found no refusal, so its own create answers it and no release runs")
		}
		if err := testwait.Receive(t, "the refused watch's answer", watched); !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the watch whose shape's create the grant refused answered %v, want ErrPublishDenied", err)
		}
		stops := heldNow(hold, jsAPI("CONSUMER.DELETE", "KV_"+watchRefusalBucket))
		held.release()
		built := testwait.Receive(t, "what the watch's own create built", held.built)
		if built.err != nil {
			t.Fatalf("the watch's own create = %v, want it allowed: the grant refuses only the consumer named %q", built.err, "named")
		}
		awaitWithheld(t, "the release's stop of the watcher a refused watch built", stops, noFlush, nil)
		hold.Cut()
		if !watcherEnds(t, built.watcher) {
			t.Fatal("the watcher the refused watch built was still running at the test's deadline, with its stop's reply lost")
		}
		hold.Restore()
	})
}

type readLossPublisher struct {
	*countedPublisher
	reads chan error
}

func (p readLossPublisher) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := p.countedPublisher.JetStreamContext.StreamInfo(stream, opts...)
	p.off.Store(false)
	p.reads <- err
	return info, err
}

func (p readLossPublisher) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	name, err := p.countedPublisher.JetStreamContext.StreamNameBySubject(subject, opts...)
	p.reads <- err
	return name, err
}

func TestAStoredSendsStreamReadWhoseReplyTheDropLostAnswersTheLossAtTheDrop(t *testing.T) {
	t.Parallel()
	rig := func(t *testing.T) (*Client, *testnats.ReplyHold, readLossPublisher) {
		t.Helper()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		t.Cleanup(hold.Restore)
		client, err := ConnectOwningStream([]string{hold.URL()}, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), WithReconnectWait(10*time.Millisecond))
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		publisher := readLossPublisher{countedPublisher: &countedPublisher{JetStreamContext: client.JS(), conn: client.Conn}, reads: make(chan error, 4)}
		client.mu.Lock()
		client.js = publisher
		client.mu.Unlock()
		return client, hold, publisher
	}
	envelope := offSubjectEnvelope
	envelope.DedupeKey = "dispatch.event.stored_read_loss"
	publishCtx := func(t *testing.T) context.Context {
		return context.WithValue(testwait.Context(t), firstReadLimitKey{}, time.Hour)
	}
	lostRead := func(t *testing.T, client *Client, publisher readLossPublisher) {
		t.Helper()
		err := testwait.Receive(t, "the stored path's read whose reply the drop lost", publisher.reads)
		if client.Connection().IsConnected() {
			t.Fatalf("the read answered %v only once the client was connected again, want it answered while the client was disconnected", err)
		}
		if !errors.Is(err, ErrRequestLostWithConnection) {
			t.Fatalf("the stored path's read whose reply the drop lost answered %v, want ErrRequestLostWithConnection", err)
		}
	}

	t.Run("the stream read", func(t *testing.T) {
		t.Parallel()
		client, hold, publisher := rig(t)
		publisher.off.Store(true)
		held := heldNow(hold, streamInfoSubject)
		var ack StoredAck
		published := runHeld(func() error {
			var err error
			ack, err = client.PublishStoredAck(publishCtx(t), envelope.Topic, envelope, "")
			return err
		})
		awaitWithheld(t, "the stored path's stream read after a send no stream took", held, noFlush, published)
		hold.Cut()
		lostRead(t, client, publisher)
		hold.Restore()
		if err := testwait.Receive(t, "the publish sent again once the connection was back", published); err != nil || ack.Sequence == 0 {
			t.Fatalf("the publish whose stream read the drop lost = %+v, %v; want it sent again and stored", ack, err)
		}
	})

	t.Run("the stream names read", func(t *testing.T) {
		t.Parallel()
		client, hold, publisher := rig(t)
		if err := publisher.DeleteStream(Stream); err != nil {
			t.Fatalf("delete the stream: %v", err)
		}
		held := heldNow(hold, jsAPI("STREAM.NAMES"))
		published := runHeld(func() error {
			_, err := client.PublishStoredAck(publishCtx(t), envelope.Topic, envelope, "")
			return err
		})
		awaitWithheld(t, "the stored path's read of the stream names after a stream read found none", held, noFlush, published)
		if err := testwait.Receive(t, "the stored path's stream read", publisher.reads); !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatalf("the stored path's stream read answered %v, want the stream not found", err)
		}
		hold.Cut()
		lostRead(t, client, publisher)
		if err := testwait.Receive(t, "the publish whose names read the drop lost", published); !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("the publish whose names read the drop lost = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
		}
		hold.Restore()
	})
}
