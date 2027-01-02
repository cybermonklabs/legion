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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runHeld(call func() error) <-chan error {
	answers := make(chan error, 1)
	go func() { answers <- call() }()
	return answers
}

func heldNow(hold *testnats.ReplyHold, prefix string) <-chan *testnats.HeldReplies {
	return heldReplies(hold.Hold(prefix))
}

func heldReplies(replies *testnats.HeldReplies) <-chan *testnats.HeldReplies {
	held := make(chan *testnats.HeldReplies, 1)
	held <- replies
	return held
}

func armOnce(hold *testnats.ReplyHold, prefix string) (func(), <-chan *testnats.HeldReplies) {
	held := make(chan *testnats.HeldReplies, 1)
	return sync.OnceFunc(func() { held <- hold.Hold(prefix) }), held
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
		"a step that sends again without waiting for the reconnect sends into the outage, where nats.go refuses the send (ErrReconnecting) and the step ends on it; no state of the step's says it is waiting for the reconnect, and the only later action, the restore, is what it waits for, so the row holds the outage for forty of the pauses between two sends")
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
				restored, err = keepStream(testwait.Context(t), client.log(), client.servedJS(), &cfg, serverDefaultsAnUnsetCap(client.Conn.ConnectedServerVersion()))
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
				if info, err = readBucketStream(ctx, client.log(), client.JS(), bucket, sendUnwrapped); err != nil {
					return err
				}
				_, err = raiseStream(ctx, client.log(), client.servedJS(), info, 2)
				return err
			}))
			if info == nil || info.Config.Name != "KV_"+bucket {
				t.Fatalf("the keeper's read of a bucket it raises whose reply the drop lost = %+v (%v), want the bucket's stream read once the connection was back", info, err)
			}
			if err == nil || errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting) || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=2") {
				t.Fatalf("the raise whose read the drop lost = %v, want the server's refusal of a raise past one copy, read once the connection was back", err)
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

type cutAtSendAgain struct {
	slog.Handler
	armed *atomic.Pointer[sendAgainCut]
}

type sendAgainCut struct {
	once     sync.Once
	hold     *testnats.ReplyHold
	conn     *nats.Conn
	withheld <-chan struct{}
	request  string
	refused  atomic.Int32
}

func (h cutAtSendAgain) Handle(ctx context.Context, record slog.Record) error {
	if cut := h.armed.Load(); cut != nil && cut.names(record) {
		switch {
		case strings.HasPrefix(record.Message, "envoy nats stream request unanswered; sending it again"):
			cut.once.Do(func() {
				select {
				case <-cut.withheld:
				case <-time.After(RequestTimeout):
				}
				dropped := cut.conn.StatusChanged(nats.RECONNECTING, nats.CLOSED)
				cut.hold.Cut()
				select {
				case <-dropped:
				case <-time.After(RequestTimeout):
				}
			})
		case strings.HasPrefix(record.Message, "envoy nats stream request refused while NATS reconnects"):
			cut.refused.Add(1)
		}
	}
	return h.Handler.Handle(ctx, record)
}

func (c *sendAgainCut) names(record slog.Record) bool {
	named := c.request == ""
	record.Attrs(func(attr slog.Attr) bool {
		named = named || attr.Key == "request" && attr.Value.String() == c.request
		return !named
	})
	return named
}

func (h cutAtSendAgain) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h cutAtSendAgain) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

type stepSends struct {
	conn *nats.Conn
	mu   sync.Mutex
	up   []bool
}

func (s *stepSends) began() {
	up := s.conn.Status() == nats.CONNECTED
	s.mu.Lock()
	defer s.mu.Unlock()
	s.up = append(s.up, up)
}

func (s *stepSends) read() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.up)
}

type sendsOf struct {
	servedJetStream
	stream string
	sends  *stepSends
}

func (j sendsOf) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if stream == j.stream {
		j.sends.began()
	}
	return j.servedJetStream.StreamInfo(stream, opts...)
}

const listenerCheckTimeout = 10 * time.Second

// A step's read that drew no answer within its read limit is sent again once the client is
// connected again, when the connection drops between that limit's end and the send again: the send
// again meets the outage, where nats.go refuses it before it leaves (ErrReconnecting), and the step
// waits for the reconnect, as it does for a read the drop lost, then sends once more. The rows are
// a keeper's read of the stream (keepStream), of a bucket it raises (readBucketStream), that read
// under the keeper's probe of the bucket (Client.keepBuckets), and a start's open of a bucket's
// handle (wrapKeyValue). Each row reads with a first read limit of 50 ms (firstReadLimitKey) while
// the hold withholds the first read's reply, so that limit ends with the connection up, and the
// client's logger cuts the hold as the step logs its send again (cutAtSendAgain), once the hold has
// withheld that reply: a cut before it would release the hold, and the row would wait for a reply
// it no longer withholds.
//
// Each row records whether the connection was up as each of the step's sends began (stepSends),
// and holds the outage until it has seen a send begin into it: a row that restored the link first
// would pass on a step that never met a refusal. It then requires that, for outage, no other send
// begins and the step does not answer, so that a step that sends again throughout the outage fails
// as a step that ends on the refusal does. Once the hold is restored, the step must be answered by
// one more send, begun with the connection up: the sends are up, down, up.
//
// The keeper's row also requires that a listener's probe of the same bucket (ProbeCopiedBucket),
// made while the keeper waits for the reconnect, reads within the deadline of a listener's check
// (listenerCheckTimeout): the keeper holds the bucket's probe for a send, not across the waits
// between its sends, so the listener's check does not spend its deadline on the keeper's reconnect.
// Its control: the client's JetStream context must take the keeper's probe of the bucket, or the
// listener's read would not wait on the keeper at all.
func TestAStepsReadSentAgainIntoAnOutageWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_send_again_outage"
	bucketRead := jsAPI("STREAM.INFO", "KV_"+bucket)
	for _, row := range []struct {
		name      string
		options   []ConnectOption
		prefix    string
		start     func(t *testing.T, client *Client, sends *stepSends) func(ctx context.Context) error
		alongside func(t *testing.T, client *Client, answers <-chan error)
	}{
		{"keepStream", nil, streamInfoSubject, func(_ *testing.T, client *Client, sends *stepSends) func(context.Context) error {
			cfg := *client.streamConfig
			unsetCap := serverDefaultsAnUnsetCap(client.Conn.ConnectedServerVersion())
			return func(ctx context.Context) error {
				_, err := keepStream(ctx, client.log(), sendsOf{client.servedJS(), Stream, sends}, &cfg, unsetCap)
				return err
			}
		}, nil},
		{"readBucketStream", nil, bucketRead, func(t *testing.T, client *Client, sends *stepSends) func(context.Context) error {
			heldBucket(t, client, bucket)
			return func(ctx context.Context) error {
				_, err := readBucketStream(ctx, client.log(), sendsOf{client.servedJS(), "KV_" + bucket, sends}, bucket, sendUnwrapped)
				return err
			}
		}, nil},
		{"Client.keepBuckets, beside a listener's probe", []ConnectOption{WithKeptBuckets(bucket), WithKeepInterval(time.Hour)}, bucketRead, func(t *testing.T, client *Client, sends *stepSends) func(context.Context) error {
			heldBucket(t, client, bucket)
			if reads, ok := client.JS().(refusalReads); !ok || reads.owner != client || !client.tracksBucket(bucket) {
				t.Fatalf("control: the client's JetStream context %T does not take the keeper's probe of %s, so a listener's read of it would not wait on the keeper", client.JS(), bucket)
			}
			return func(ctx context.Context) error {
				client.keepBuckets(ctx, sendsOf{client.servedJS(), "KV_" + bucket, sends}, []string{bucket}, 2)
				return nil
			}
		}, func(t *testing.T, client *Client, _ <-chan error) {
			js := client.JS()
			read := make(chan struct{})
			ctx, cancel := context.WithTimeout(testwait.Context(t), listenerCheckTimeout)
			defer cancel()
			probe := runHeld(func() error {
				_, err := ProbeCopiedBucket(ctx, js, bucket, func() (*nats.StreamInfo, error) {
					close(read)
					return js.StreamInfo("KV_" + bucket)
				})
				return err
			})
			err := testwait.Receive(t, "a listener's probe of the bucket, made while the keeper waits for the reconnect", probe)
			select {
			case <-read:
			default:
				t.Fatalf("a listener's probe of the bucket, within the %s of a listener's check, answered %v without a read while the keeper waited for the reconnect, want it read: the keeper held the bucket's probe across its wait", listenerCheckTimeout, err)
			}
		}},
		{"wrapKeyValue, a start's handle open", nil, bucketRead, func(t *testing.T, client *Client, sends *stepSends) func(context.Context) error {
			legacy := heldBucket(t, client, bucket).Legacy()
			trace := jetstream.WithClientTrace(&jetstream.ClientTrace{RequestSent: func(subject string, _ []byte) {
				if subject == bucketRead {
					sends.began()
				}
			}})
			return func(ctx context.Context) error {
				_, err := wrapKeyValue(ctx, client.Connection(), legacy, false, startSendsAgain, openOrCreate, trace)
				return err
			}
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			armed := new(atomic.Pointer[sendAgainCut])
			logger := slog.New(cutAtSendAgain{Handler: followsDefault.Handler(), armed: armed})
			client, hold := heldClient(t, append([]ConnectOption{WithLogger(logger)}, row.options...)...)
			t.Cleanup(hold.Restore)
			conn := client.Connection()
			if conn.Opts.ReconnectBufSize != -1 {
				t.Fatalf("control: the client's ReconnectBufSize = %d, want -1, so that nats.go refuses a send begun while the connection is down", conn.Opts.ReconnectBufSize)
			}
			sends := &stepSends{conn: conn}
			step := row.start(t, client, sends)
			replies := hold.Hold(row.prefix)
			armed.Store(&sendAgainCut{hold: hold, conn: conn, withheld: replies.Withheld()})
			ctx := context.WithValue(testwait.Context(t), firstReadLimitKey{}, 50*time.Millisecond)
			answers := runHeld(func() error { return step(ctx) })
			awaitWithheld(t, "the step's first read", heldReplies(replies), noFlush, answers)
			into := testwait.UntilBeforeAnswer(t, "a send of the step's read to begin into the outage", "the step", answers, func() ([]bool, bool) {
				up := sends.read()
				return up, slices.Contains(up, false)
			})
			if len(into) < 2 || !into[0] {
				t.Fatalf("the step's sends began with the connection up = %v, want the first up, the read the hold withheld, before one into the outage", into)
			}
			if row.alongside != nil {
				row.alongside(t, client, answers)
			}
			testwait.Quiet(t, "the step's answer", answers, outage,
				"a send into the outage is refused at once, and a step that ends on that refusal answers within a pause; the only later action, the restore, is what a step waiting for the reconnect waits for")
			if up := sends.read(); !slices.Equal(up, []bool{true, false}) {
				t.Fatalf("the step's sends began with the connection up = %v by the outage's end, want [true false]: one send into the outage, refused, then a wait for the reconnect, not a send again into the outage", up)
			}
			hold.Restore()
			if err := testwait.Receive(t, "the step's answer once the connection was back", answers); err != nil {
				t.Fatalf("the step whose read was sent again into the outage answered %v once the connection was back, want its read answered", err)
			}
			if up := sends.read(); !slices.Equal(up, []bool{true, false, true}) {
				t.Fatalf("the step's sends began with the connection up = %v, want [true false true]: the one send after the refused one begun once the client was connected again", up)
			}
		})
	}
}

// A start's lookup of a bucket, and its create of one, that drew no answer are sent again once the
// client is connected again, when the connection drops before the send again. Both read the
// server's version before they send, and a client that is reconnecting reports none, so the send
// again is refused before a byte leaves: the start must wait for the reconnect, as it does for
// nats.go's refusal of a send, and then open the bucket. Each row runs EnsureKeyValue through a
// hold that withholds the reply of the row's request, the lookup's with a first read limit of 50 ms
// (firstReadLimitKey) and the create's at the client's request wait, and the client's logger cuts
// the hold as the start logs that it sends that request again (cutAtSendAgain), once the hold has
// withheld that reply.
//
// A refusal before the send reaches no JetStream context a test can wrap, so each row counts the
// start's WARN for each send of the request refused while NATS reconnects (sentAgain). It holds the
// outage until that WARN, then requires that, for outage, the start neither answers nor logs a
// second refusal, so that a start that ends on the refusal fails as one that sends again
// throughout the outage does. Once the hold is restored, the start must answer, and a write
// through the handle an open answered must land. "the max-age raise" runs RaiseMaxAge's read of the
// bucket's stream through a plain JetStream context of the connection, as the listener opens its
// state bucket, so the step must name the connection itself.
func TestAStartsBucketLookupAndCreateSentAgainIntoAnOutageWaitForTheReconnect(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_send_again_outage"
	const stream = "KV_" + bucket
	ensure := func(ctx context.Context, client *Client) (KeyValue, error) {
		return EnsureKeyValue(ctx, client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	}
	raise := func(ctx context.Context, client *Client) (KeyValue, error) {
		js, err := client.Conn.JetStream(nats.MaxWait(2 * time.Second))
		if err != nil {
			return KeyValue{}, err
		}
		return KeyValue{}, RaiseMaxAge(ctx, client.Conn, js, bucket, time.Hour)
	}
	for _, row := range []struct {
		name      string
		request   string
		prefix    string
		found     bool
		readLimit time.Duration
		start     func(context.Context, *Client) (KeyValue, error)
		opens     bool
	}{
		{"the lookup", stream + " STREAM.INFO", jsAPI("STREAM.INFO", stream), true, 50 * time.Millisecond, ensure, true},
		{"the create", stream + " create", jsAPI("STREAM.CREATE", stream), false, 0, ensure, true},
		{"the max-age raise", stream + " STREAM.INFO", jsAPI("STREAM.INFO", stream), true, 50 * time.Millisecond, raise, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			armed := new(atomic.Pointer[sendAgainCut])
			client, hold := heldClient(t, WithLogger(slog.New(cutAtSendAgain{Handler: followsDefault.Handler(), armed: armed})))
			t.Cleanup(hold.Restore)
			if row.found {
				heldBucket(t, client, bucket)
			}
			replies := hold.Hold(row.prefix)
			cut := &sendAgainCut{hold: hold, conn: client.Connection(), withheld: replies.Withheld(), request: row.request}
			armed.Store(cut)
			ctx := testwait.Context(t)
			if row.readLimit != 0 {
				ctx = context.WithValue(ctx, firstReadLimitKey{}, row.readLimit)
			}
			var kv KeyValue
			answers := runHeld(func() error {
				var err error
				kv, err = row.start(ctx, client)
				return err
			})
			awaitWithheld(t, "the start's "+row.request, heldReplies(replies), noFlush, answers)
			testwait.UntilBeforeAnswer(t, row.name+" sent again into the outage and refused", "the start", answers, func() (int32, bool) {
				refused := cut.refused.Load()
				return refused, refused > 0
			})
			testwait.Quiet(t, "the start's answer", answers, outage,
				"a start that ends on the refusal answers within a pause; the only later action, the restore, is what a start waiting for the reconnect waits for")
			if refused := cut.refused.Load(); refused != 1 {
				t.Fatalf("the start logged %d sends of %s refused while NATS reconnects by the outage's end, want 1: one send into the outage, refused, then a wait for the reconnect, not a send again into the outage", refused, row.request)
			}
			hold.Restore()
			if err := testwait.Receive(t, "the start's answer once the connection was back", answers); err != nil {
				t.Fatalf("the start whose %s was sent again into the outage answered %v once the connection was back, want it done", row.name, err)
			}
			if !row.opens {
				return
			}
			if _, err := kv.Put("key", []byte("value")); err != nil {
				t.Fatalf("a write through the handle the start answered: %v", err)
			}
		})
	}
}

var errSentAfterTheReply = errors.New("the step sent its read again after the server's reply")

// A send again that the server answered is the step's answer, even where the connection drops
// between the reply and the client's read of its state, so that namedOn names the reply
// ErrReconnecting as it names nats.go's refusal of a send: only a send that nats.go refused before
// it left is sent again once the connection is back (sentAgain). Each row's step is sentAgain over
// a read whose first send draws no answer and whose second send begins after the hold cut the
// connection. In "the server's reply", the second send answers the server's own reply to a read of
// a stream it does not hold, which namedOn names while the client reconnects: the step must answer
// that reply after two sends, with the connection still down. In "nats.go's refusal", the second
// send is the read itself, which nats.go refuses before it leaves: the step must wait for the
// reconnect, and answer the server's reply to its third send.
//
// The control: each row's second send must answer ErrReconnecting named on the client's
// connection, as namedOn names both, so a row whose answer was not so named fails rather than
// passes on the step's answer alone.
func TestOnlyASendNatsRefusedIsSentAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	const absent = "KV_envoy_absent_bucket"
	for _, row := range []struct {
		name    string
		refused bool
	}{
		{"the server's reply", false},
		{"nats.go's refusal", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t)
			t.Cleanup(hold.Restore)
			conn := client.Connection()
			ctx := testwait.Context(t)
			read := func() error {
				_, err := client.JS().StreamInfo(absent)
				return err
			}
			reply := read()
			if !errors.Is(reply, nats.ErrStreamNotFound) || errors.Is(reply, ErrReconnecting) {
				t.Fatalf("the server's reply to a read of a stream it does not hold = %v, want nats.ErrStreamNotFound", reply)
			}
			reconnecting := conn.StatusChanged(nats.RECONNECTING)
			hold.Cut()
			testwait.Receive(t, "the client's RECONNECTING once the hold cut its connection", reconnecting)
			sends := &stepSends{conn: conn}
			seconds := make(chan error, 1)
			answers := runHeld(func() error {
				_, err := sentAgain(ctx, client.log(), absent+" STREAM.INFO", func() (struct{}, error) {
					sends.began()
					switch sent := len(sends.read()); {
					case sent == 1:
						return struct{}{}, fmt.Errorf("no answer within %s: %w", firstReadLimit, context.DeadlineExceeded)
					case sent == 2 && row.refused:
						err := read()
						seconds <- err
						return struct{}{}, err
					case sent == 2:
						err := namedOn(ctx, conn, reply)
						seconds <- err
						return struct{}{}, err
					case !row.refused:
						return struct{}{}, errSentAfterTheReply
					}
					return struct{}{}, read()
				})
				return err
			})
			second := testwait.Receive(t, "the step's second send", seconds)
			var named reconnectingSend
			switch {
			case row.refused && (!errors.As(second, &named) || named.conn != conn):
				t.Fatalf("control: the step's second send answered %v, want ErrReconnecting named on the client's connection, as namedOn names nats.go's refusal while the client reconnects", second)
			case !row.refused && (second != reply || errors.Is(second, ErrReconnecting)):
				t.Fatalf("control: the step's second send answered %v, want the server's reply %v as it is: namedOn returns an answer the server gave, not ErrReconnecting", second, reply)
			}
			if !row.refused {
				err := testwait.Receive(t, "the step's answer", answers)
				if up := sends.read(); !errors.Is(err, nats.ErrStreamNotFound) || len(up) != 2 || conn.Status() == nats.CONNECTED {
					t.Fatalf("the step whose second send the server answered = %v after %d sends (connection %s), want the server's nats.ErrStreamNotFound after 2, with the connection still down", err, len(up), conn.Status())
				}
				return
			}
			testwait.Quiet(t, "the step's answer", answers, outage,
				"a step that ends on nats.go's refusal answers within a pause; the only later action, the restore, is what a step waiting for the reconnect waits for")
			hold.Restore()
			err := testwait.Receive(t, "the step's answer once the connection was back", answers)
			if up := sends.read(); !errors.Is(err, nats.ErrStreamNotFound) || !slices.Equal(up, []bool{false, false, true}) {
				t.Fatalf("the step whose second send nats.go refused = %v after sends begun with the connection up = %v, want the server's nats.ErrStreamNotFound to a third send begun once connected again", err, up)
			}
		})
	}
}

const refusedAgainLine = "envoy nats stream request refused while NATS reconnects; sending it again once connected"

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
		kv, err = ensureKeyValue(withWaitClock(testwait.Context(t), reads), logs.logger, startHangGuard, client, conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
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

type cutAfterLookup struct {
	nats.JetStreamContext
	looked chan<- struct{}
	cut    <-chan struct{}
	once   *sync.Once
}

func (j cutAfterLookup) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	j.once.Do(func() {
		j.looked <- struct{}{}
		<-j.cut
	})
	return kv, err
}

func TestABucketCreateThatMeetsADroppedConnectionNothingGatesIsSentAgainOnceConnected(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_no_version_create_ungated"
	logs := captureLogs()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	t.Cleanup(proxy.Restore)
	conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	t.Cleanup(func() { _ = handed.DeleteKeyValue(bucket) })
	looked, cut := make(chan struct{}, 1), make(chan struct{})
	letLookupGo := sync.OnceFunc(func() { close(cut) })
	t.Cleanup(letLookupGo)
	lookup := cutAfterLookup{JetStreamContext: handed, looked: looked, cut: cut, once: &sync.Once{}}
	reads := clocktest.New(time.Now())
	var kv KeyValue
	step := runHeld(func() error {
		var err error
		kv, err = ensureKeyValue(withWaitClock(testwait.Context(t), reads), logs.logger, startHangGuard, clientOwning(conn), conn, lookup, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		return err
	})
	testwait.UntilBeforeAnswer(t, "the bucket's lookup to find no bucket", "the bucket's ensure", step, func() (bool, bool) {
		select {
		case <-looked:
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
	letLookupGo()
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
	client := testServerClient(t)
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
	conn := testServerClient(t, WithClock(fake), WithStartHangGuard(startHangGuard)).Connection()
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
		client.js = plainCalls{publisher}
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
