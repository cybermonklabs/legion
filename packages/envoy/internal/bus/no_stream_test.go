package bus

// A write no stream takes is sent again while the stream is there, captures the write's subject
// and the write's bound lasts (sentAgainWhileNoStream): a stream whose leader was just named
// answers "no response from stream" until that leader serves. The loop's own rows script the
// answers, with no server. The rest make "no responders" on one server, with no timing deciding
// it: the bucket's or the notification stream's stream deleted; a bucket's stream moved off a
// key's subject (keyUnserved), which a bucket write still sends again for; a stored publish sent
// where no stream captures it while the notification stream keeps its subjects (offSubjectClient),
// which is a stream that is there, captures the publish's subject and does not take it, as one
// whose leader does not serve yet; or the notification stream moved off the publish's subject, a
// narrowing, which a stored publish is not sent again for. A row that ends a context ends it from
// inside a send, at the send it names.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// scriptedWrite answers each send of a write as script says, in order, and nil once it is spent:
// each step is the error that send answers. gone answers whether the stream was found gone, and
// counts how often it was asked. No server is behind it.
type scriptedWrite struct {
	script []error
	sends  int
	gone   bool
	reads  int
}

func (s *scriptedWrite) send() (int, error) {
	s.sends++
	if s.sends <= len(s.script) {
		return s.sends, s.script[s.sends-1]
	}
	return s.sends, nil
}

func (s *scriptedWrite) streamGone(context.Context) bool {
	s.reads++
	return s.gone
}

// The loop sends a write again after each "no response from stream" while the stream is there,
// and returns the first other answer: here two such answers, then the write is taken.
func TestAWriteNoStreamTookIsSentAgainUntilAStreamTakesIt(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrNoStreamResponse, nats.ErrNoStreamResponse}}
	value, err := sentAgainWhileNoStream(rowWait(t), write.send, write.streamGone)
	if err != nil || value != 3 || write.sends != 3 || write.reads != 2 {
		t.Fatalf("a write answered no stream twice = %d, %v after %d sends and %d reads; want the third send taken, the stream read after each no-stream answer", value, err, write.sends, write.reads)
	}
}

// The loop returns at once, without sending again or reading the stream, an answer that is not
// "no response from stream": here a timeout, which may have reached a stream.
func TestAWriteAnsweredOtherwiseIsSentOnce(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrTimeout}}
	if _, err := sentAgainWhileNoStream(rowWait(t), write.send, write.streamGone); !errors.Is(err, nats.ErrTimeout) || write.sends != 1 || write.reads != 0 {
		t.Fatalf("a write that timed out = %v after %d sends and %d reads, want the timeout after one send and no read", err, write.sends, write.reads)
	}
}

// The loop returns "no response from stream" at once when the stream is gone: sending again could
// not reach it.
func TestAWriteToAStreamFoundGoneIsSentOnce(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrNoStreamResponse, nats.ErrNoStreamResponse}, gone: true}
	if _, err := sentAgainWhileNoStream(rowWait(t), write.send, write.streamGone); !errors.Is(err, nats.ErrNoStreamResponse) || write.sends != 1 {
		t.Fatalf("a write to a stream found gone = %v after %d sends, want nats.ErrNoStreamResponse after one send", err, write.sends)
	}
}

// When its context ends, the loop returns the last send's "no response from stream", not the
// context's end: that answer says nothing was stored.
func TestAWriteNoStreamTakesReturnsThatAnswerWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrNoStreamResponse}}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sentAgainWhileNoStream(ended, write.send, write.streamGone); !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, context.Canceled) || write.sends != 1 {
		t.Fatalf("a write no stream took under an ended context = %v after %d sends, want nats.ErrNoStreamResponse after one send", err, write.sends)
	}
}

// pastDeadline is a context whose deadline has passed while it has not ended, as a deadline's
// context is between its deadline and its timer, which fires late under load.
type pastDeadline struct{ context.Context }

func (pastDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// The loop sends nothing again within noStreamMargin of its context's deadline, read from the
// deadline rather than from the context's end: here a context past its deadline that has not
// ended, after one "no response from stream".
func TestAWriteNoStreamTookIsNotSentAgainPastItsDeadline(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrNoStreamResponse}}
	ctx := pastDeadline{context.Background()}
	if ctx.Err() != nil {
		t.Fatalf("the past-deadline context has ended (%v), so this row holds nothing", ctx.Err())
	}
	if _, err := sentAgainWhileNoStream(ctx, write.send, write.streamGone); !errors.Is(err, nats.ErrNoStreamResponse) || write.sends != 1 {
		t.Fatalf("a write no stream took past its deadline = %v after %d sends, want nats.ErrNoStreamResponse after one send", err, write.sends)
	}
}

// nearDeadline is a context that has not ended and whose deadline, each time it is read after its
// first far reads, is 99 ms away: a context within noStreamMargin of its deadline however long
// the code reading it took. The first far reads answer a deadline an hour away.
type nearDeadline struct {
	context.Context
	far   int32
	reads atomic.Int32
}

func (c *nearDeadline) Deadline() (time.Time, bool) {
	if c.reads.Add(1) <= c.far {
		return time.Now().Add(time.Hour), true
	}
	return time.Now().Add(99 * time.Millisecond), true
}

// The loop sends nothing again within noStreamMargin of its context's deadline: here 99 ms away,
// before the pause, after one "no response from stream". A margin under 99 ms sends it again.
func TestAWriteNoStreamTookIsNotSentAgainWithinTheMarginOfItsDeadline(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrNoStreamResponse}}
	ctx := &nearDeadline{Context: context.Background()}
	if _, err := sentAgainWhileNoStream(ctx, write.send, write.streamGone); !errors.Is(err, nats.ErrNoStreamResponse) || write.sends != 1 {
		t.Fatalf("a write no stream took 99 ms before its deadline = %v after %d sends, want nats.ErrNoStreamResponse after one send", err, write.sends)
	}
}

// The loop reads its deadline again after the pause, and sends nothing again when the pause brought
// it within noStreamMargin: here the deadline is an hour away when read before the pause and 99 ms
// away when read after it.
func TestAWriteNoStreamTookIsNotSentAgainWhenThePauseBringsItsDeadlineNear(t *testing.T) {
	t.Parallel()
	write := &scriptedWrite{script: []error{nats.ErrNoStreamResponse}}
	ctx := &nearDeadline{Context: context.Background(), far: 1}
	if _, err := sentAgainWhileNoStream(ctx, write.send, write.streamGone); !errors.Is(err, nats.ErrNoStreamResponse) || write.sends != 1 {
		t.Fatalf("a write no stream took whose pause brought its deadline within 99 ms = %v after %d sends, want nats.ErrNoStreamResponse after one send", err, write.sends)
	}
	if reads := ctx.reads.Load(); reads < 2 {
		t.Fatalf("the loop read its deadline %d times, want before and after the pause", reads)
	}
}

// The pause between two sends grows with each send and stops growing at 2 s: drawn at its top, it
// is 50 ms after the first send, then 250 ms, 500 ms, 1 s, 2 s and 2 s.
func TestThePauseBetweenSendsGrowsUpToTwoSeconds(t *testing.T) {
	t.Parallel()
	top := func(n int64) int64 { return n - 1 }
	var got []time.Duration
	for sent := 1; sent <= 6; sent++ {
		got = append(got, noStreamPause(sent, top).Round(time.Millisecond))
	}
	want := []time.Duration{50 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 2 * time.Second}
	if !slices.Equal(got, want) {
		t.Fatalf("the pauses at their top = %v, want %v", got, want)
	}
}

// countedLegacy is the legacy handle of a bucket, counting the writes sent through it. Its Put
// answers as put says when put is set, and sends through the real handle otherwise.
type countedLegacy struct {
	nats.KeyValue
	put   func(n int32, key string, value []byte) (uint64, error)
	sends atomic.Int32
	// conn is the connection the bucket's handles are on.
	conn *nats.Conn
}

func (l *countedLegacy) Put(key string, value []byte) (uint64, error) {
	n := l.sends.Add(1)
	if l.put != nil {
		return l.put(n, key, value)
	}
	return l.KeyValue.Put(key, value)
}

func (l *countedLegacy) Update(key string, value []byte, last uint64) (uint64, error) {
	l.sends.Add(1)
	return l.KeyValue.Update(key, value, last)
}

// countedBucket is a bucket on the test's own server, its handle built over a counting legacy
// handle (countedLegacy), and the account's JetStream context. The handle sends a write no stream
// took again until the test's give-up (testwait.UntilGiveUp), so only a row's own read of the
// write's answer or its caller's end ends the sends before the row's waits give up. Its jetstream
// context waits to that give-up too for a send whose caller has no deadline
// (testnats.RequestTimeout), where nats.go would end it after its own five seconds.
func countedBucket(t *testing.T, bucket string) (KeyValue, *countedLegacy, nats.JetStreamContext, *nats.KeyValueConfig) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	// The bucket's create is the fixture's setup, before any fault a row injects, so it waits to
	// the shared wait's give-up; the bound a row asserts is the one its own call carries.
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	config := &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}
	legacy, err := js.CreateKeyValue(config)
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	streams, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream context: %v", err)
	}
	watch, err := streams.KeyValue(rowWait(t), bucket)
	if err != nil {
		t.Fatalf("open the jetstream handle: %v", err)
	}
	counted := &countedLegacy{KeyValue: legacy, conn: conn}
	kv := NewKeyValue(counted, watch, streams)
	kv.noStreamWait = testwait.UntilGiveUp(t)
	return kv, counted, js, config
}

// A put the server answers "no response from stream" while the bucket's stream is there is sent
// again and stored: here the stream is deleted, and made again inside the first send that draws
// that answer, before the handle reads it.
func TestAPutNoStreamTookIsSentAgainOnceTheStreamIsThere(t *testing.T) {
	t.Parallel()
	kv, legacy, js, config := countedBucket(t, "envoy_no_stream_put_test")
	if err := js.DeleteStream("KV_" + config.Bucket); err != nil {
		t.Fatalf("delete the bucket's stream: %v", err)
	}
	var once sync.Once
	var recreated error
	legacy.put = func(_ int32, key string, value []byte) (uint64, error) {
		revision, err := legacy.KeyValue.Put(key, value)
		if errors.Is(err, nats.ErrNoStreamResponse) {
			once.Do(func() { _, recreated = js.CreateKeyValue(config) })
		}
		return revision, err
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("a put no stream took, the stream then made again: %v (sends %d, recreate %v)", err, legacy.sends.Load(), recreated)
	}
	if recreated != nil || legacy.sends.Load() < 2 {
		t.Fatalf("the stream was made again with %v after %d sends; want it made and the put sent again", recreated, legacy.sends.Load())
	}
	entry, err := kv.Get("key")
	if err != nil || string(entry.Value()) != "value" {
		t.Fatalf("read the key back = %v, %v; want value", entry, err)
	}
}

// A put to a bucket whose stream is gone fails with nats.ErrNoStreamResponse after one send: the
// read after the answer finds no stream.
func TestAPutToABucketWhoseStreamIsGoneIsSentOnce(t *testing.T) {
	t.Parallel()
	kv, legacy, js, config := countedBucket(t, "envoy_no_stream_gone_test")
	if err := js.DeleteStream("KV_" + config.Bucket); err != nil {
		t.Fatalf("delete the bucket's stream: %v", err)
	}
	if _, err := kv.Put("key", []byte("value")); !errors.Is(err, nats.ErrNoStreamResponse) || legacy.sends.Load() != 1 {
		t.Fatalf("a put to a bucket whose stream is gone = %v after %d sends, want nats.ErrNoStreamResponse after one send", err, legacy.sends.Load())
	}
}

// keyUnserved moves the stream of config's bucket off the subject of key, so a write of key draws
// "no response from stream" while the stream is there, and returns a func that moves it back.
func keyUnserved(t *testing.T, js nats.JetStreamContext, config *nats.KeyValueConfig) func() error {
	t.Helper()
	stream := "KV_" + config.Bucket
	info, err := js.StreamInfo(stream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	served := info.Config
	unserved := served
	unserved.Subjects = []string{"$KV." + config.Bucket + ".unserved.>"}
	if _, err := js.UpdateStream(&unserved, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("move the bucket's stream off its keys: %v", err)
	}
	return func() error {
		_, err := js.UpdateStream(&served, nats.Context(rowWait(t)))
		return err
	}
}

// awaitMessagesSent waits, until the test binary's deadline less 30 s, until conn has sent n
// messages since before.
func awaitMessagesSent(t *testing.T, conn *nats.Conn, before, n uint64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (uint64, bool) {
		sent := conn.Stats().OutMsgs - before
		return sent, sent >= n
	})
}

// A put under its caller's context (PutWithin) goes through the jetstream handle and is sent again
// by the bus as a legacy put is: here the stream does not take the key until the first send has
// drawn "no response from stream" (nats.go's three requests and the bus's read of the stream, four
// messages), and the put, sent again, is stored.
func TestABoundPutNoStreamTookIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	kv, legacy, js, config := countedBucket(t, "envoy_no_stream_bound_put_test")
	serve := keyUnserved(t, js, config)
	before := legacy.conn.Stats().OutMsgs
	put := make(chan error, 1)
	go func() {
		_, err := kv.PutWithin(rowWait(t), "key", []byte("value"))
		put <- err
	}()
	awaitMessagesSent(t, legacy.conn, before, 4, "the put's first send and the read of the stream after it")
	if err := serve(); err != nil {
		t.Fatalf("move the bucket's stream back onto its keys: %v", err)
	}
	if err := testwait.Receive(t, "the bound put's answer", put); err != nil {
		t.Fatalf("a bound put no stream took, the stream then moved back = %v", err)
	}
	if legacy.sends.Load() != 0 {
		t.Fatalf("the bound put went through the legacy handle %d times, want none", legacy.sends.Load())
	}
	entry, err := kv.Get("key")
	if err != nil || string(entry.Value()) != "value" {
		t.Fatalf("read the key back = %v, %v; want value", entry, err)
	}
}

// streamReadFunc replaces the stream-info read while retaining the rest of a JetStream handle.
type streamReadFunc struct {
	jetstream.JetStream
	stream func(context.Context, string) (jetstream.Stream, error)
}

func (s streamReadFunc) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	return s.stream(ctx, name)
}

// BoundedOn may leave its closure running, but canceling its caller after a no-stream answer
// ends the write's retry span too. The first completed stream read is held until BoundedOn has
// answered, and the closure's answer is held separately so an answer cannot win the cancellation.
func TestABoundedOnWriteWhoseCallerEndsAfterNoStreamIsNotSentAgainAndLandsNothingLater(t *testing.T) {
	t.Parallel()
	kv, legacy, js, config := countedBucket(t, "envoy_bounded_no_stream_caller")
	serve := keyUnserved(t, js, config)
	caller, giveUp := context.WithCancel(rowWait(t))
	defer giveUp()
	read := make(chan struct{})
	releaseRead := make(chan struct{})
	releaseAnswer := make(chan struct{})
	var unblockRead, unblockAnswer sync.Once
	openRead := func() { unblockRead.Do(func() { close(releaseRead) }) }
	openAnswer := func() { unblockAnswer.Do(func() { close(releaseAnswer) }) }
	defer openRead()
	defer openAnswer()
	streams := kv.streams
	var first sync.Once
	kv.streams = streamReadFunc{JetStream: streams, stream: func(ctx context.Context, name string) (jetstream.Stream, error) {
		info, err := streams.Stream(ctx, name)
		first.Do(func() {
			close(read)
			<-releaseRead
		})
		return info, err
	}}
	type answer struct {
		answered bool
		err      error
	}
	answers := make(chan answer, 1)
	exited := make(chan struct{})
	go func() {
		_, answered, err := BoundedOn(caller, kv, func() (uint64, error) {
			defer close(exited)
			revision, err := kv.PutWithin(caller, "key", []byte("abandoned"))
			<-releaseAnswer
			return revision, err
		})
		answers <- answer{answered: answered, err: err}
	}()
	testwait.Receive(t, "the abandoned write's first no-stream answer and completed stream read", read)
	giveUp()
	if got := testwait.Receive(t, "BoundedOn to give up", answers); got.answered || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("BoundedOn after its caller canceled = answered %t, %v; want false, context.Canceled", got.answered, got.err)
	}
	afterGiveUp := legacy.conn.Stats().OutMsgs
	openRead()
	openAnswer()
	// The closure's exit is the end of its sends, and a send after the give-up fails the row as it
	// goes out: a write that kept sending would exit only once its retry span ended.
	if sent := testwait.Until(t, "the abandoned BoundedOn closure to exit, sending nothing after its caller gave up", func() (uint64, bool) {
		sent := legacy.conn.Stats().OutMsgs - afterGiveUp
		select {
		case <-exited:
			return sent, true
		default:
			return sent, sent != 0
		}
	}); sent != 0 {
		t.Fatalf("the abandoned BoundedOn write sent again after its caller gave up: %d additional messages", sent)
	}
	if err := serve(); err != nil {
		t.Fatalf("move the bucket's stream back onto its keys: %v", err)
	}
	if _, err := kv.PutWithin(rowWait(t), "key", []byte("next")); err != nil {
		t.Fatalf("the caller's next write: %v", err)
	}
	if entry, err := kv.Get("key"); err != nil || string(entry.Value()) != "next" {
		t.Fatalf("the abandoned BoundedOn write landed after its caller gave up: key = %v, %v; want next", entry, err)
	}
}

// A put its caller gave up on (PutWithin) sends nothing after the caller has: here the stream does
// not take the key, the caller gives up during nats.go's own sends again, then the stream takes
// the key again and the caller's next write deletes it, and the key stays deleted once the
// given-up put has answered. The legacy handle's put went on sending after its caller gave up and
// could land after that delete.
func TestAPutWhoseCallerGaveUpLandsNothingAfterItsNextWrite(t *testing.T) {
	t.Parallel()
	kv, legacy, js, config := countedBucket(t, "envoy_no_stream_caller_test")
	serve := keyUnserved(t, js, config)
	caller, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	before := legacy.conn.Stats().OutMsgs
	gaveUp := make(chan error, 1)
	go func() {
		_, err := kv.PutWithin(caller, "key", []byte("given up"))
		gaveUp <- err
	}()
	awaitMessagesSent(t, legacy.conn, before, 2, "the put's first request and nats.go's first send again")
	giveUp()
	if err := serve(); err != nil {
		t.Fatalf("move the bucket's stream back onto its keys: %v", err)
	}
	if err := kv.Delete("key"); err != nil {
		t.Fatalf("the caller's next write, a delete: %v", err)
	}
	if err := testwait.Receive(t, "the given-up put's answer", gaveUp); err == nil {
		t.Fatal("the given-up put answered that it was stored")
	}
	if entry, err := kv.Get("key"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read the key after the caller's delete = %v, %v; want it deleted, the given-up put landing nothing after it", entry, err)
	}
}

// A put under its caller's context (PutWithin) sends nothing when the caller's deadline is within
// noStreamMargin: the jetstream handle sends under a context that ends noStreamMargin before the
// caller's deadline, so with that deadline 99 ms away the put is refused before it leaves, and
// answers that context's end, context.DeadlineExceeded, as PutWithin answers a context that has
// ended. Without the margin it would go out and be stored.
func TestAPutWhoseCallerHasLessThanTheMarginLeftSendsNothing(t *testing.T) {
	t.Parallel()
	kv, legacy, _, _ := countedBucket(t, "envoy_no_stream_margin_test")
	before := legacy.conn.Stats().OutMsgs
	_, err := kv.PutWithin(&nearDeadline{Context: context.Background()}, "key", []byte("value"))
	sent := legacy.conn.Stats().OutMsgs - before
	if !errors.Is(err, context.DeadlineExceeded) || sent != 0 || legacy.sends.Load() != 0 {
		t.Fatalf("a put whose caller's deadline is 99 ms away = %v after %d messages (%d through the legacy handle), want context.DeadlineExceeded and none", err, sent, legacy.sends.Load())
	}
	if entry, err := kv.Get("key"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read the key = %v, %v; want it not stored", entry, err)
	}
}

// A write the stream refuses is not sent again: here an update at a revision the key has moved
// past, which the stream answers with its conflict at once.
func TestAConflictingUpdateIsSentOnce(t *testing.T) {
	t.Parallel()
	kv, legacy, _, _ := countedBucket(t, "envoy_no_stream_conflict_test")
	first, err := kv.Put("key", []byte("one"))
	if err != nil {
		t.Fatalf("put the key: %v", err)
	}
	if _, err := kv.Put("key", []byte("two")); err != nil {
		t.Fatalf("put the key again: %v", err)
	}
	before := legacy.sends.Load()
	if _, err := kv.Update("key", []byte("three"), first); !IsCASConflict(err) {
		t.Fatalf("an update at a revision the key moved past = %v, want a conflict", err)
	}
	if sent := legacy.sends.Load() - before; sent != 1 {
		t.Fatalf("the conflicting update was sent %d times, want once", sent)
	}
}

// countedPublisher is a client's JetStream context that counts each publish the stored path sends
// through it and the messages the connection sent during it, and calls after, when set, with the
// publish's number and answer before it returns, and read, when set, with the number of publishes
// made so far once a read of a stream through it (StreamInfo, the stored path's read after a send
// no stream took) is answered. While off is on, it sends each publish to its subject under
// offStreamPrefix, which no stream captures, so the server answers "no responders" whatever the
// stream captures, and each send is still one request.
type countedPublisher struct {
	nats.JetStreamContext
	conn  *nats.Conn
	after func(n int, err error)
	read  func(sent int)
	off   atomic.Bool
	mu    sync.Mutex
	sent  []uint64
}

// offStreamPrefix is what a countedPublisher whose off switch is on puts before a publish's
// subject: no stream on the test's server captures a subject under it.
const offStreamPrefix = "offstream."

func (p *countedPublisher) PublishMsg(msg *nats.Msg, opts ...nats.PubOpt) (*nats.PubAck, error) {
	if p.off.Load() {
		out := *msg
		out.Subject = offStreamPrefix + msg.Subject
		msg = &out
	}
	before := p.conn.Stats().OutMsgs
	ack, err := p.JetStreamContext.PublishMsg(msg, opts...)
	p.mu.Lock()
	p.sent = append(p.sent, p.conn.Stats().OutMsgs-before)
	n := len(p.sent)
	p.mu.Unlock()
	if p.after != nil {
		p.after(n, err)
	}
	return ack, err
}

func (p *countedPublisher) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := p.JetStreamContext.StreamInfo(stream, opts...)
	if p.read != nil {
		p.read(len(p.messages()))
	}
	return info, err
}

func (p *countedPublisher) messages() []uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

// countedClient is a client owning the notification stream on the test's own server, on options
// after its own, whose stored path sends through the counting publisher it returns. Its keeper and
// its own read of the deployed stream's subjects run only every hour, so neither puts back nor
// reads a change a row makes to the stream.
func countedClient(t *testing.T, options ...ConnectOption) (*Client, *countedPublisher) {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, append([]ConnectOption{WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	counted := &countedPublisher{JetStreamContext: client.JS(), conn: client.Conn}
	client.mu.Lock()
	client.js = counted
	client.mu.Unlock()
	return client, counted
}

// offSubjectClient is countedClient with its publisher's off switch on: the notification stream
// keeps its subjects, which capture agent notifications, and each stored publish goes where no
// stream captures it, so it draws "no response from stream" while the stream is there and
// captures the publish's subject, as a stream whose leader does not serve yet answers. It returns
// the client and the counting publisher, whose switch a row turns off (counted.off.Store(false))
// so the next send goes to the publish's own subject.
func offSubjectClient(t *testing.T, options ...ConnectOption) (*Client, *countedPublisher) {
	t.Helper()
	client, counted := countedClient(t, options...)
	counted.off.Store(true)
	return client, counted
}

// offSubjectEnvelope is an agent notification, on a subject the notification stream captures
// until a row moves the stream off it.
var offSubjectEnvelope = contracts.Envelope{
	EventID: "event-off-subject", Source: "dispatch",
	Topic: "notifications.agent.ses_off_subject", DedupeKey: "dispatch.event.off_subject",
}

// A stored publish sends one request at each send, so every pause between two sends is the bus
// loop's, which stops before a send once the publish's context has ended. nats.go's own loop sends
// again with a context that ended in its pause and answers the context's error, which the stored
// path reads as a send that may have stored the message. Here the stream is there and captures the
// subject, the publisher sends the publish where no stream captures it (offSubjectClient), and the
// read of the stream after the second send ends the context: the publish fails with "no response
// from stream", without ErrUnacknowledged, after two sends of one message each. The context ends
// after the second send has answered, not inside it: a send runs under the publish's context
// (Bounded), so a context that ended inside a send could answer that send with its own end, a send
// that may have stored the message.
func TestAStoredPublishNoStreamTakesSendsOneRequestEachSendAndStoresNothing(t *testing.T) {
	t.Parallel()
	client, counted := offSubjectClient(t, acknowledgementsUntilTheGiveUp(t))
	ctx, end := context.WithCancel(rowWait(t))
	defer end()
	counted.read = func(sent int) {
		if sent == 2 {
			end()
		}
	}
	_, err := client.PublishStoredAck(ctx, offSubjectEnvelope.Topic, offSubjectEnvelope, "")
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a publish no stream took, its context ended after the second send = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if sent := counted.messages(); !slices.Equal(sent, []uint64{1, 1}) {
		t.Fatalf("messages the connection sent during each publish = %v, want [1 1]: one request a send, two sends", sent)
	}
}

// A stored publish the server answers "no response from stream" while the stream is there and
// captures its subject is sent again and stored: here the publisher's off switch is turned off
// inside the first send that draws that answer, so it sends to the publish's own subject again.
func TestAStoredPublishNoStreamTookIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	client, counted := offSubjectClient(t, acknowledgementsUntilTheGiveUp(t))
	counted.after = func(n int, err error) {
		if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
			counted.off.Store(false)
		}
	}
	ack, err := client.PublishStoredAck(rowWait(t), offSubjectEnvelope.Topic, offSubjectEnvelope, "")
	sent := counted.messages()
	if err != nil {
		t.Fatalf("a publish no stream took, then sent to its own subject = %v (messages a send %v)", err, sent)
	}
	if ack.Sequence == 0 || ack.Duplicate || len(sent) < 2 {
		t.Fatalf("the publish was acknowledged %+v after %d sends, want a new message stored by a send after the first", ack, len(sent))
	}
}

// A stored publish to a deleted notification stream fails with nats.ErrNoStreamResponse within
// its context and without ErrUnacknowledged, after one send of one message: the read after the
// answer finds no stream, so it is not sent again, and no send of it reached a stream.
func TestAStoredPublishToAStreamThatIsGoneIsSentOnceAndStoresNothing(t *testing.T) {
	t.Parallel()
	client, counted := countedClient(t, acknowledgementsUntilTheGiveUp(t))
	if err := client.JS().DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	_, err := client.PublishStoredAck(rowWait(t), offSubjectEnvelope.Topic, offSubjectEnvelope, "")
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a publish to a stream that is gone = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if sent := counted.messages(); !slices.Equal(sent, []uint64{1}) {
		t.Fatalf("messages the connection sent during each publish = %v, want [1]: one send, not sent again", sent)
	}
}

// A stored publish to a subject the notification stream does not capture fails with
// nats.ErrNoStreamResponse without ErrUnacknowledged after one send of one message, and stores
// nothing: the read after the answer finds the stream, and none of its subjects captures the
// publish's, so sending it again cannot be taken. A hub move's quiesce can narrow the stream off
// a role's kept lane while the listener's client still holds subjects that capture it, so the
// keep's publish goes through JetStream. Here
// the stream is moved off the subjects of agent notifications behind the client, which still holds
// subjects that capture them, and the read of the stream after a second send ends the context, so
// a loop that sends again fails at once rather than at the row's bound.
func TestAStoredPublishToASubjectTheStreamDoesNotCaptureIsSentOnceAndStoresNothing(t *testing.T) {
	t.Parallel()
	client, counted := countedClient(t, acknowledgementsUntilTheGiveUp(t))
	js := client.JS()
	before, err := js.StreamInfo(Stream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	narrowed := before.Config
	narrowed.Subjects = slices.DeleteFunc(slices.Clone(before.Config.Subjects), func(s string) bool { return s == "notifications.agent.>" })
	if len(narrowed.Subjects) == len(before.Config.Subjects) {
		t.Fatalf("the stream carries no notifications.agent.> to move off: %v", before.Config.Subjects)
	}
	if _, err := js.UpdateStream(&narrowed, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("move the stream off notifications.agent.>: %v", err)
	}
	ctx, end := context.WithCancel(rowWait(t))
	defer end()
	counted.read = func(sent int) {
		if sent == 2 {
			end()
		}
	}
	_, err = client.PublishStoredAck(ctx, offSubjectEnvelope.Topic, offSubjectEnvelope, "")
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a publish to a subject the stream does not capture = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if sent := counted.messages(); !slices.Equal(sent, []uint64{1}) {
		t.Fatalf("messages the connection sent during each publish = %v, want [1]: one send to a subject the stream does not capture, not sent again", sent)
	}
	after, err := js.StreamInfo(Stream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read the stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs {
		t.Fatalf("the stream holds %d messages after the publish, %d before: the publish was stored", after.State.Msgs, before.State.Msgs)
	}
}

// closingPublisher is a client's JetStream context whose first publish closes the client's
// connection and is then sent on it, so it answers that the connection closed and nothing reaches
// the server. The connection closes without its ClosedCB, so no recovery replaces it in the
// background: the one replacement is the one sendStored dials (ensureConnWithContext).
type closingPublisher struct {
	nats.JetStreamContext
	client *Client
	calls  atomic.Int32
}

func (p *closingPublisher) PublishMsg(msg *nats.Msg, opts ...nats.PubOpt) (*nats.PubAck, error) {
	if p.calls.Add(1) == 1 {
		p.client.mu.Lock()
		conn := p.client.Conn
		p.client.mu.Unlock()
		conn.SetClosedHandler(nil)
		conn.Close()
	}
	return p.JetStreamContext.PublishMsg(msg, opts...)
}

// afterReconnectDeadline is a context that has not ended and whose deadline is an hour away while
// the client still has the connection it had when the row began, and 99 ms away once the client has
// replaced it: a publish's deadline that turns near only during its reconnect. It counts the near
// reads.
type afterReconnectDeadline struct {
	context.Context
	client *Client
	first  *nats.Conn
	near   atomic.Int32
}

func (c *afterReconnectDeadline) Deadline() (time.Time, bool) {
	c.client.mu.Lock()
	replaced := c.client.Conn != c.first
	c.client.mu.Unlock()
	if !replaced {
		return time.Now().Add(time.Hour), true
	}
	c.near.Add(1)
	return time.Now().Add(99 * time.Millisecond), true
}

// The stored path's send again after a reconnect starts under the loop's rule, read once the
// reconnect is done: not within noStreamMargin of the publish's deadline. Here the first send, made
// under a message id so that it may be sent again, closes the client's connection and answers the
// loss of that connection, sendStored dials a new one (Reconnected), and the deadline turns 99 ms
// away only once the new one is in place: the call fails with the first send's answer, nothing is
// sent again and nothing is stored. A rule read before the reconnect, while the deadline was still
// an hour away, sends again and stores the message.
func TestAStoredPublishIsNotSentAgainWhenItsReconnectBringsItsDeadlineNear(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithKeepInterval(time.Hour))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	before, err := client.JS().StreamInfo(Stream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	client.mu.Lock()
	first := client.Conn
	publisher := &closingPublisher{JetStreamContext: client.js, client: client}
	client.js = publisher
	client.mu.Unlock()
	ctx := &afterReconnectDeadline{Context: context.Background(), client: client, first: first}
	msg := &nats.Msg{Subject: offSubjectEnvelope.Topic, Data: []byte(`{}`), Header: nats.Header{nats.MsgIdHdr: []string{"reconnect-near-deadline"}}}
	ack, err := client.sendStored(ctx, msg)
	client.mu.Lock()
	replaced := client.Conn != first
	client.mu.Unlock()
	if !replaced {
		t.Fatal("sendStored dialed no new connection, so this row holds nothing")
	}
	if !errors.Is(err, ErrRequestLostWithConnection) || ack.Resent {
		t.Fatalf("a publish whose reconnect brought its deadline within 99 ms = %+v, %v, want ErrRequestLostWithConnection and no send again", ack, err)
	}
	if ctx.near.Load() == 0 {
		t.Fatal("the deadline was never read after the reconnect, so the rule was not read where this row holds it")
	}
	after, err := client.JS().StreamInfo(Stream, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("read the stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs {
		t.Fatalf("the stream holds %d messages after the publish, %d before: the publish was sent again and stored", after.State.Msgs, before.State.Msgs)
	}
}

// listenerWithoutStreamNames starts a server whose one granted user holds the listener grant
// without $JS.API.STREAM.NAMES (a hub or callout predating that grant) and returns the server and
// that user's nkey seed.
func listenerWithoutStreamNames(t *testing.T) (*testnats.Granted, string) {
	t.Helper()
	grant := testnats.ListenerGrant(t, "box-a")
	before := len(grant.Publish.Allow)
	grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool {
		return subject == jsAPI("STREAM.NAMES")
	})
	if len(grant.Publish.Allow) != before-1 {
		t.Fatalf("the listener grant fixture holds no %s to remove", jsAPI("STREAM.NAMES"))
	}
	seed, public := testnats.User(t)
	return testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant}), seed
}

// streamNamesRefusalWarnings counts the WARN records in logs that report a $JS.API.STREAM.NAMES
// refusal classifying a write gone without the meta leader's assignment read.
func streamNamesRefusalWarnings(t *testing.T, logs *capturedLogs) int {
	t.Helper()
	count := 0
	for _, record := range logs.records(t) {
		level, _ := record["level"].(string)
		subject, _ := record["subject"].(string)
		msg, _ := record["msg"].(string)
		if level == "WARN" && subject == jsAPI("STREAM.NAMES") && strings.Contains(msg, "classified gone") {
			count++
		}
	}
	return count
}

// A bucket write to a deleted stream by a client whose grant lacks $JS.API.STREAM.NAMES falls back
// to stopping as gone: each write is sent once and fails with nats.ErrNoStreamResponse, and the
// client logs one WARN naming the refused subject across two such writes.
func TestABucketWriteToADeletedStreamWithStreamNamesRefusedIsSentOnceAndLogsOnce(t *testing.T) {
	t.Parallel()
	server, seed := listenerWithoutStreamNames(t)
	admin, err := testnats.ConnectSeed(t, server.AdminURL, "")
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open admin JetStream: %v", err)
	}
	if _, err := adminJS.CreateKeyValue(&nats.KeyValueConfig{Bucket: InterestBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create bucket %s: %v", InterestBucket, err)
	}

	logs := captureLogs()
	client, err := Connect([]string{server.URL()}, answeredOnTheWallClock(t, WithEnvironment(testnats.SeedOnly(seed)), WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect granted client: %v", err)
	}
	t.Cleanup(client.Close)

	opened, err := OpenKeyValue(rowWait(t), client.Conn, client.JS(), InterestBucket)
	if err != nil {
		t.Fatalf("open bucket %s: %v", InterestBucket, err)
	}
	var writeSends atomic.Int32
	counted := &countedLegacy{KeyValue: opened.Legacy(), conn: client.Conn}
	counted.put = func(_ int32, key string, value []byte) (uint64, error) {
		if writeSends.Add(1) >= 2 {
			return 0, errors.New("sent again after STREAM.NAMES refused")
		}
		return counted.KeyValue.Put(key, value)
	}
	kv := NewKeyValue(counted, opened.WatchHandle(), opened.Streams())
	kv.noStreamWait = testwait.UntilGiveUp(t)

	if err := adminJS.DeleteStream("KV_" + InterestBucket); err != nil {
		t.Fatalf("delete bucket stream: %v", err)
	}

	writeSends.Store(0)
	if _, err := kv.Put("key-1", []byte("value-1")); !errors.Is(err, nats.ErrNoStreamResponse) || writeSends.Load() != 1 {
		t.Fatalf("want one send and nats.ErrNoStreamResponse with STREAM.NAMES refused: first write = %v after %d sends", err, writeSends.Load())
	}
	writeSends.Store(0)
	if _, err := kv.Put("key-2", []byte("value-2")); !errors.Is(err, nats.ErrNoStreamResponse) || writeSends.Load() != 1 {
		t.Fatalf("want one send and nats.ErrNoStreamResponse with STREAM.NAMES refused: second write = %v after %d sends", err, writeSends.Load())
	}
	if got := streamNamesRefusalWarnings(t, logs); got != 1 {
		t.Fatalf("want the refusal logged once: got %d WARN records for %s in:\n%s", got, jsAPI("STREAM.NAMES"), logs.String())
	}
}

// A stored publish to a deleted notification stream by a client whose grant lacks
// $JS.API.STREAM.NAMES falls back to stopping as gone: one send, nothing stored, and one WARN line
// logged across two such publishes on one client.
func TestAStoredPublishToADeletedStreamWithStreamNamesRefusedIsSentOnce(t *testing.T) {
	t.Parallel()
	server, seed := listenerWithoutStreamNames(t)
	admin, err := testnats.ConnectSeed(t, server.AdminURL, "")
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open admin JetStream: %v", err)
	}

	logs := captureLogs()
	client, err := ConnectOwningStream([]string{server.URL()}, answered(t,
		WithEnvironment(testnats.SeedOnly(seed)),
		WithLogger(logs.logger),
		WithReplicas(1),
		WithKeepInterval(time.Hour),
		WithStreamSubjectsRefresh(time.Hour),
		acknowledgementsUntilTheGiveUp(t),
	)...)
	if err != nil {
		t.Fatalf("connect granted client owning stream: %v", err)
	}
	t.Cleanup(client.Close)

	counted := &countedPublisher{JetStreamContext: client.JS(), conn: client.Conn}
	client.mu.Lock()
	client.js = counted
	client.mu.Unlock()

	if err := adminJS.DeleteStream(Stream); err != nil {
		t.Fatalf("delete notification stream: %v", err)
	}

	ctx1, end1 := context.WithCancel(rowWait(t))
	defer end1()
	counted.after = func(n int, _ error) {
		if n >= 2 {
			end1()
		}
	}
	_, err = client.PublishStoredAck(ctx1, offSubjectEnvelope.Topic, offSubjectEnvelope, "")
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) || !slices.Equal(counted.messages(), []uint64{1}) {
		t.Fatalf("want one stored send with STREAM.NAMES refused: first publish err=%v messages=%v", err, counted.messages())
	}

	ctx2, end2 := context.WithCancel(rowWait(t))
	defer end2()
	counted.after = func(n int, _ error) {
		if n >= 3 {
			end2()
		}
	}
	_, err = client.PublishStoredAck(ctx2, offSubjectEnvelope.Topic, offSubjectEnvelope, "")
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) || !slices.Equal(counted.messages(), []uint64{1, 1}) {
		t.Fatalf("want one stored send with STREAM.NAMES refused: second publish err=%v messages=%v", err, counted.messages())
	}
	if _, infoErr := adminJS.StreamInfo(Stream); !errors.Is(infoErr, nats.ErrStreamNotFound) {
		t.Fatalf("want one stored send with STREAM.NAMES refused: stream info after publish = %v, want nats.ErrStreamNotFound", infoErr)
	}
	if got := streamNamesRefusalWarnings(t, logs); got != 1 {
		t.Fatalf("want the refusal logged once: got %d WARN records for %s in:\n%s", got, jsAPI("STREAM.NAMES"), logs.String())
	}
}

type wrongNotificationAck struct {
	nats.JetStreamContext
	ack nats.PubAck
}

func (p wrongNotificationAck) PublishMsg(*nats.Msg, ...nats.PubOpt) (*nats.PubAck, error) {
	return &p.ack, nil
}

func TestStoredNotificationRejectsWrongStreamOrZeroSequence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ack  nats.PubAck
	}{
		{"wrong stream", nats.PubAck{Stream: "WRONG", Sequence: 42}},
		{"zero sequence", nats.PubAck{Stream: Stream}},
		{"positive sequence", nats.PubAck{Stream: Stream, Sequence: 3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, _ := countedClient(t)
			js := client.JS()
			client.mu.Lock()
			client.js = wrongNotificationAck{js, row.ack}
			client.mu.Unlock()
			reported := false
			sequence, err := client.PublishStoredEachWithin(rowWait(t), offSubjectEnvelope, time.Hour,
				func(string, bool, bool) { reported = true })
			if row.name == "positive sequence" {
				if err != nil || sequence != 3 || !reported {
					t.Fatalf("valid acknowledgement returned %d, %v, reported=%t", sequence, err, reported)
				}
			} else if !errors.Is(err, ErrUnacknowledged) || sequence != 0 || reported {
				t.Fatalf("invalid acknowledgement returned %d, %v, reported=%t", sequence, err, reported)
			}
		})
	}
}
