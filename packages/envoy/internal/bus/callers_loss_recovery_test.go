package bus

import (
	"context"
	"errors"
	"log/slog"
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

// The rows of this file are callers of the request helpers, each made where the hold
// (testnats.ReplyHold) withholds the reply of one of its requests and then cuts the connection,
// refusing every reconnect until the row restores it: what the caller does with a request lost
// with its connection (ErrRequestLostWithConnection) is the row's subject. A caller that answers
// the loss answers it while the client is still disconnected (answeredWhileCut); a caller that
// sends the request again sends nothing while the connection is down and is answered once it is
// back (answeredOnceBack). Every wait is bounded by the test's deadline alone (testwait's
// give-up), so a caller that waited for the reconnect where it should have answered never answers
// and the row gives up.

// runHeld runs call on a goroutine of its own and returns where its answer comes.
func runHeld(call func() error) <-chan error {
	answers := make(chan error, 1)
	go func() { answers <- call() }()
	return answers
}

// heldNow holds the replies to the requests on prefix from now on, and hands the hold's report over
// as a row's arm would.
func heldNow(hold *testnats.ReplyHold, prefix string) <-chan *testnats.HeldReplies {
	held := make(chan *testnats.HeldReplies, 1)
	held <- hold.Hold(prefix)
	return held
}

// armOnce returns a function that holds the replies to the requests on prefix from its first call
// on, and where the hold's report comes: a row hands it to a JetStream context that calls it from
// inside the caller (armedStreamInfo, armedLookup), so the hold takes a request the caller makes
// after one it lets through.
func armOnce(hold *testnats.ReplyHold, prefix string) (func(), <-chan *testnats.HeldReplies) {
	held := make(chan *testnats.HeldReplies, 1)
	return sync.OnceFunc(func() { held <- hold.Hold(prefix) }), held
}

// armedStreamInfo is a JetStream context whose read of a stream (StreamInfo) arms a hold
// (armOnce), before the read is sent or after it is answered.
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

// armedLookup is a JetStream context whose lookup of a bucket (KeyValue) arms a hold (armOnce) once
// it is answered.
type armedLookup struct {
	nats.JetStreamContext
	arm func()
}

func (j armedLookup) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	j.arm()
	return kv, err
}

// awaitWithheld waits until the hold armed on held has withheld the reply of the call what names
// and, for a call that flushes behind its publish, forwarded that flush's PONG, so the call waits
// on its reply. A call that answers first fails the row.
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

// answeredWhileCut cuts hold once the call's reply is withheld (awaitWithheld) and returns the
// call's answer, which must come while nats.go still reads client's connection down; then it
// restores the hold and waits for the client to reconnect, for what the row does next.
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

// lostWhileCut is answeredWhileCut for a call that must answer the loss itself.
func lostWhileCut(t *testing.T, hold *testnats.ReplyHold, client *Client, what string, held <-chan *testnats.HeldReplies, flush flushes, answers <-chan error) {
	t.Helper()
	if err := answeredWhileCut(t, hold, client, what, held, flush, answers); !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("%s whose reply the drop lost answered %v, want ErrRequestLostWithConnection", what, err)
	}
}

// answeredOnceBack cuts hold once the call's reply is withheld (awaitWithheld), requires the call
// to stay unanswered for outage while the hold refuses every reconnect, restores the hold, and
// returns the call's answer once the connection is back.
func answeredOnceBack(t *testing.T, hold *testnats.ReplyHold, what string, held <-chan *testnats.HeldReplies, answers <-chan error) error {
	t.Helper()
	awaitWithheld(t, what, held, noFlush, answers)
	hold.Cut()
	testwait.Quiet(t, "the answer of "+what, answers, outage,
		"a step that sends again without waiting for the reconnect sends into the outage, where nats.go refuses the send (ErrReconnecting) and the step ends on it; no state of the step's says it is waiting for the reconnect, and the only later action, the restore, is what it waits for, so the row holds the outage for forty of the pauses between two sends")
	hold.Restore()
	return testwait.Receive(t, "the answer of "+what+" once the connection was back", answers)
}

// heldBucket is a bucket of its own on client's connection, opened as the listener opens its
// buckets (EnsureKeyValue through the client's JetStream context), before anything is held.
func heldBucket(t *testing.T, client *Client, bucket string) KeyValue {
	t.Helper()
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket %s: %v", bucket, err)
	}
	return kv
}

// A start's step, a keeper's pass and a bucket's open whose reply the drop of its connection lost
// each do what their caller needs of them: a start's create of a bucket (createBucketStream), its
// lookup of one, its read of one it found, its open of the bucket's handle (ensureKeyValue, its
// read and its wrapKeyValue), the setting of a bucket's age (SetKeyValueMaxAge), a keeper's read of
// the stream (keepStream) and of a bucket it raises (readBucketStream) send nothing while the
// connection is down and send again once it is back, where the step is answered; a read of the
// deployed stream's subjects (readStreamSubjects, under readDeployedSubjects) keeps the subjects the
// client held, and the next read keeps the new ones; and a bucket's open with one send (OpenKeyValue,
// its lookup and its handle's open, and WrapKeyValue) answers the loss, and the open made again
// once the connection is back opens the bucket.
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
				if info, err = readBucketStream(ctx, client.log(), client.JS(), bucket); err != nil {
					return err
				}
				_, err = raiseStream(ctx, client.log(), client.JS(), info, 2)
				return err
			}))
			if info == nil || info.Config.Name != "KV_"+bucket {
				t.Fatalf("the keeper's read of a bucket it raises whose reply the drop lost = %+v (%v), want the bucket's stream read once the connection was back", info, err)
			}
			// The server is no cluster, so the raise the read leads to is refused: the read was
			// sent again once the connection was back and answered, and the raise is the
			// server's own answer, naming the setting.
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
			// What the client keeps is read as the lost read answers, while the connection is
			// down: once it is back, the reconnect's own ensure of the stream keeps a read of its
			// own.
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

// cutBeforeSendAgain is a step's log handler that cuts hold, and waits for conn's RECONNECTING,
// the first time the step logs that it sends a request again (sentAgain's WARN, which it logs
// before its wait and its send again): the send again then meets the outage. cut reports whether
// it has. The wait is the status event alone, registered before the cut: it runs on the step's
// goroutine, where a test may not fail, and a row whose event never came gives up on the step's
// answer instead.
type cutBeforeSendAgain struct {
	slog.Handler
	once *sync.Once
	cut  *atomic.Bool
	hold *testnats.ReplyHold
	conn *nats.Conn
}

func (h cutBeforeSendAgain) Handle(ctx context.Context, record slog.Record) error {
	if strings.HasPrefix(record.Message, "envoy nats stream request unanswered; sending it again") {
		h.once.Do(func() {
			reconnecting := h.conn.StatusChanged(nats.RECONNECTING)
			h.hold.Cut()
			<-reconnecting
			h.cut.Store(true)
		})
	}
	return h.Handler.Handle(ctx, record)
}

func (h cutBeforeSendAgain) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h cutBeforeSendAgain) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

// A keeper's read of the stream (keepStream) or of a bucket it raises (readBucketStream) that drew
// no answer within its read limit is sent again once the client is connected again, when the
// connection drops between that limit's end and the send again: it waits for the reconnect as it
// does for a read the drop lost, rather than send into the outage, where nats.go refuses the send
// (ErrReconnecting) and the keeper's pass ends on it. Each row reads with a first read limit of
// 50 ms (firstReadLimitKey) while the hold withholds the read's reply, so the limit ends with the
// connection up, and its logger cuts the hold as the step logs its send again
// (cutBeforeSendAgain). The step must stay unanswered for outage while the hold refuses every
// reconnect, and be answered once the hold is restored.
//
// The control: each row requires the cut to have come from the step's log line, so a step that
// stopped logging its send again, or that sent nothing again, fails the row rather than pass it.
func TestAKeepersReadSentAgainIntoAnOutageWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_send_again_outage"
	for _, row := range []struct {
		name   string
		prefix func(client *Client) string
		step   func(ctx context.Context, logger *slog.Logger, client *Client) error
	}{
		{"keepStream", func(*Client) string { return streamInfoSubject }, func(ctx context.Context, logger *slog.Logger, client *Client) error {
			cfg := *client.streamConfig
			_, err := keepStream(ctx, logger, client.JS(), &cfg, serverDefaultsAnUnsetCap(client.Conn.ConnectedServerVersion()))
			return err
		}},
		{"readBucketStream", func(*Client) string { return jsAPI("STREAM.INFO", "KV_"+bucket) }, func(ctx context.Context, logger *slog.Logger, client *Client) error {
			_, err := readBucketStream(ctx, logger, client.JS(), bucket)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t)
			t.Cleanup(hold.Restore)
			if row.name == "readBucketStream" {
				heldBucket(t, client, bucket)
			}
			var cut atomic.Bool
			logger := slog.New(cutBeforeSendAgain{Handler: client.log().Handler(), once: &sync.Once{}, cut: &cut, hold: hold, conn: client.Connection()})
			ctx := context.WithValue(testwait.Context(t), firstReadLimitKey{}, 50*time.Millisecond)
			held := heldNow(hold, row.prefix(client))
			answers := runHeld(func() error { return row.step(ctx, logger, client) })
			awaitWithheld(t, "the step's read", held, noFlush, answers)
			testwait.Quiet(t, "the answer of the step's read", answers, outage,
				"a read sent again into the outage is refused (ErrReconnecting) and the step ends on it; the only later action, the restore, is what the step waits for")
			if !cut.Load() {
				t.Fatal("control: the step logged no send again within the outage, so the row never cut the connection between a read's limit and its send again")
			}
			hold.Restore()
			if err := testwait.Receive(t, "the answer of the step's read once the connection was back", answers); err != nil {
				t.Fatalf("the step whose read was sent again into the outage answered %v once the connection was back, want its read answered", err)
			}
		})
	}
}

// A read or a compound write of a bucket, or a read of the stream, whose reply the drop of its
// connection lost answers the loss while the client is still disconnected, and the call made again
// once the connection is back is answered: a fenced delete (KeyValue.DeleteAt), the delete of a
// key the handle may not read (KeyValue.DeleteAtRead), a read of a revision from the leader
// (KeyValue.GetRevisionFromLeader), the marker read of a key a get found none of (newestMessage,
// under KeyValue.GetLatest's newestMarker), the read of a key and its revision (KeyValue.GetLatest),
// the read of what a bucket holds (KeyValue.HeldEntries), a stream message read of an edge
// listener's handle, of a key's newest value and of a revision (streamMessageReads.read), the read
// of a session's handover successors (Client.HandoverSuccessors) and of a subject's newest stored
// sequence (Client.LastStoredSequence). A watch's stop whose reply the drop lost holds no reader:
// a history read (KeyValue.firstDelivery) answers its history while the client is still
// disconnected, and the watcher a refused watch's construction built (KeyValue.watchRefused's
// release) is let go before the connection is back.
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
		// The grant refuses one named create of the watch's shape, which answers the watch before
		// its own create goes out: what that create then builds is the release's to let go.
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
		// nats.go's stop takes the watch's subscription out before it sends the consumer's delete,
		// so the watcher's updates may close before the hold has the delete's reply: the row reads
		// them once the reply is withheld and the connection cut, which no reconnect undoes before
		// the restore.
		awaitWithheld(t, "the release's stop of the watcher a refused watch built", stops, noFlush, nil)
		hold.Cut()
		if !watcherEnds(t, built.watcher) {
			t.Fatal("the watcher the refused watch built was still running at the test's deadline, with its stop's reply lost")
		}
		hold.Restore()
	})
}

// readLossPublisher is a countedPublisher whose reads of the stream after a send no stream took
// (streamWillNotTake: StreamInfo, then StreamNameBySubject for a stream not found) hand their
// answers to reads, and whose stream read turns the off switch off, so a send after it goes to the
// publish's own subject.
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

// A stored publish's read of the stream after a send no stream took (sendStored's willNotTake,
// streamWillNotTake) whose reply the drop of its connection lost answers the loss while the client
// is still disconnected. A lost read of the stream says nothing against sending again, so the
// publish is sent again once the connection is back and stored; a lost read of the stream names
// for a stream the read found missing (streamAssigned) stops the resend, and the publish answers
// "no response from stream", which says nothing was stored. The hold withholds the read's reply,
// then cuts the connection and refuses every reconnect until the read has answered. The run's read
// limit (firstReadLimitKey) is past the test's wait, so a read the drop did not end never answers
// and the row gives up.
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
