package bus

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sentAgainLine is the WARN a start's step writes for each send of a request it sends again
// (sentAgain).
const sentAgainLine = "envoy nats stream request unanswered; sending it again"

// createAfterClose is a JetStream context whose create of a copied bucket's stream (createStream)
// first runs closeClient, the close of the client that owns the context's connection, and then
// sends the create through that client's own context: a client that closes or replaces its
// connection between the open's reads of the server's version and its create. The open is handed
// it unwatched, over the client's context unwatched too (unwatchedJetStream), so that the close
// comes before any watch of the create is taken: a close under a watched create answers the
// client's stop (lostOrClosed), a lasting close, and not the loss of a connection no client owns.
type createAfterClose struct {
	nats.JetStreamContext
	closeClient func()
}

func (j createAfterClose) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	j.closeClient()
	return createStream(j.JetStreamContext, cfg)
}

// sentAgainLines counts the lines logs holds of the step's sends of request it sends again.
func sentAgainLines(t *testing.T, logs *capturedLogs, request string) int {
	t.Helper()
	lines := 0
	for _, record := range logs.recordsWithMsg(t, sentAgainLine) {
		if record["request"] == request {
			lines++
		}
	}
	return lines
}

// A create-only open of a copied bucket (CreateMissingCopiedBucket) through a client's own
// JetStream context sends its STREAM.CREATE through requestStreamCreate. A create whose answer the
// drop of its connection lost answers ErrRequestLostWithConnection, and the open sends the step
// again (openKeyValue's sentAgain):
//   - on the client's own connection (the client's requestConfirmed), the step waits for the
//     connection, sends the identical create again once it is back, and the open answers a handle
//     on the bucket; the server receives the create twice. The hold withholds the create's answer,
//     then cuts the connection and refuses every reconnect until the open has logged the create as
//     one it sends again.
//   - on a connection its client closed (RequestConfirmedOnConn, which a connection no client owns
//     sends on), the loss names no client, so the step waits for no connection and is sent again
//     after its pause: that send ends at its read of the server's version, which a closed
//     connection reports none of, with no create sent, and the open answers ErrNoServerVersion
//     marked ErrStreamCreateSent, the mark `envoy-infra buckets create` reports as a bucket that may
//     have been created. The client closes between the open's version reads and its create
//     (createAfterClose), so the server receives no create.
func TestACopiedBucketsStreamCreateTheDropLostIsSentAgainByTheOpen(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	request := stream + " create"
	t.Run("on the client's own connection (requestConfirmed)", func(t *testing.T) {
		t.Parallel()
		logs := captureLogs()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		t.Cleanup(hold.Restore)
		client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithLogger(logs.logger))
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		creates := receivedAt(t, createSubject(SessionBucket))
		held := heldNow(hold, createSubject(SessionBucket))
		var kv KeyValue
		answers := runHeld(func() error {
			var err error
			kv, err = CreateMissingCopiedBucket(testwait.Context(t), client.Conn, client.JS(), SessionBucket, 1)
			return err
		})
		awaitWithheld(t, "a create-only open's create", held, withFlush, answers)
		hold.Cut()
		testwait.Until(t, "the open to log its lost create as one it sends again (the last read is how many such lines it logged)", func() (int, bool) {
			select {
			case err := <-answers:
				t.Fatalf("the create-only open answered %v while the connection was down, before it logged its lost create as one it sends again", err)
			default:
			}
			lines := sentAgainLines(t, logs, request)
			return lines, lines > 0
		})
		if natsReadsConnected(client) {
			t.Fatal("the client read connected again while the hold still refused every reconnect")
		}
		hold.Restore()
		if err := testwait.Receive(t, "the create-only open's answer once the connection was back", answers); err != nil {
			t.Fatalf("the create-only open whose create the drop lost = %v, want the bucket open once the connection was back", err)
		}
		received := testwait.Until(t, "the server to receive the create twice", func() (int32, bool) {
			n := creates.Load()
			return n, n >= 2
		})
		if received != 2 {
			t.Fatalf("the server received %d creates, want 2: the one whose answer the drop lost and the one sent again once the connection was back", received)
		}
		if _, err := kv.Put("session-1", []byte("held")); err != nil {
			t.Fatalf("a write through the handle the open answered: %v", err)
		}
	})
	t.Run("on a connection its client closed (RequestConfirmedOnConn)", func(t *testing.T) {
		t.Parallel()
		logs := captureLogs()
		client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1), WithLogger(logs.logger))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		creates := receivedAt(t, createSubject(SessionBucket))
		conn := client.Conn
		js := namedRequests{JetStreamContext: createAfterClose{JetStreamContext: unwatchedJetStream(client.JS()), closeClient: client.Close}, conn: conn, unwatched: true}
		_, err = CreateMissingCopiedBucket(testwait.Context(t), conn, js, SessionBucket, 1)
		if !errors.Is(err, ErrNoServerVersion) || !errors.Is(err, ErrStreamCreateSent) {
			t.Fatalf("the create-only open whose create its client closed the connection under = %v, want ErrNoServerVersion marked ErrStreamCreateSent", err)
		}
		lines := logs.recordsWithMsg(t, sentAgainLine)
		if len(lines) != 1 || lines[0]["request"] != request || !strings.Contains(fmt.Sprint(lines[0]["error"]), ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the open logged %v, want one %q line for %q naming %q", lines, sentAgainLine, request, ErrRequestLostWithConnection)
		}
		if clientOwning(conn) != nil {
			t.Fatal("a client still owns the connection its client closed")
		}
		if n := creates.Load(); n != 0 {
			t.Fatalf("the server received %d creates, want none: the create was refused unsent on the closed connection, and the step sent again ended at its version read", n)
		}
	})
}

// createdAfterTheLookup is a JetStream context whose lookup of a bucket (KeyValue) answers as the
// server answers it and then runs made, which the row gives once: another start of the deployment
// that creates the bucket between this open's lookup and its create.
type createdAfterTheLookup struct {
	nats.JetStreamContext
	made func()
}

func (j createdAfterTheLookup) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	j.made()
	return kv, err
}

// An open of a bucket (EnsureKeyValue) whose create finds the stream's name in use, as when another
// start, of a build whose bucket discards its oldest messages, created the bucket between this
// open's lookup and its create, reads that stream (createBucketStream). A read whose reply the drop
// of its connection lost is the step's loss: the open sends the whole step again once the
// connection is back (openKeyValue's sentAgain), whose create finds the name in use again and whose
// read is answered, and the open answers a handle on the bucket; the server receives the step's
// create twice, after the other start's. The hold withholds the read's reply, then cuts the
// connection and refuses every reconnect until the open has logged the request it sends again.
// nats-server 2.15.4 answers the read with a configuration that differs from the one the create
// sent in more than its discard policy and its direct gets, so no step sends an update.
func TestABucketOpenWhoseReadOfAStreamInUseTheDropLostSendsTheStepAgain(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_create_read_lost"
	stream := "KV_" + bucket
	logs := captureLogs()
	uri := testnats.URL(t)
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	other, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the other start's connection: %v", err)
	}
	creates, updates := receivedAt(t, createSubject(bucket)), receivedAt(t, updateSubject(bucket))
	held := make(chan *testnats.HeldReplies, 1)
	made := sync.OnceFunc(func() {
		if _, err := other.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
			t.Errorf("the other start's create of the bucket: %v", err)
		}
		// A create equal to the stream's configuration is answered as made, with no read.
		info, err := other.StreamInfo(stream)
		if err != nil {
			t.Errorf("read the other start's stream: %v", err)
		} else {
			info.Config.Discard = nats.DiscardOld
			if _, err := other.UpdateStream(&info.Config); err != nil {
				t.Errorf("have the other start's stream discard its oldest messages: %v", err)
			}
		}
		held <- hold.Hold(jsAPI("STREAM.INFO", stream))
	})
	var kv KeyValue
	answers := runHeld(func() error {
		var err error
		kv, err = EnsureKeyValue(testwait.Context(t), client.Conn, createdAfterTheLookup{JetStreamContext: client.JS(), made: made}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		return err
	})
	awaitWithheld(t, "the read of the stream whose name the create found in use", held, noFlush, answers)
	hold.Cut()
	request := testwait.Until(t, "the open to log a request it sends again", func() (string, bool) {
		select {
		case err := <-answers:
			t.Fatalf("the open answered %v while the connection was down, before it logged a request it sends again", err)
		default:
		}
		lines := logs.recordsWithMsg(t, sentAgainLine)
		if len(lines) == 0 {
			return "", false
		}
		return fmt.Sprint(lines[0]["request"]), true
	})
	if request != stream+" create" {
		t.Fatalf("the open sent %q again, want its create's step, %q: the read's loss read as a stream in use has the open look the bucket up while the connection is down", request, stream+" create")
	}
	if natsReadsConnected(client) {
		t.Fatal("the client read connected again while the hold still refused every reconnect")
	}
	hold.Restore()
	if err := testwait.Receive(t, "the open's answer once the connection was back", answers); err != nil {
		t.Fatalf("the open whose read of the stream in use the drop lost = %v, want the bucket open once the connection was back", err)
	}
	received := testwait.Until(t, "the server to receive the creates", func() (int32, bool) {
		n := creates.Load()
		return n, n >= 3
	})
	if received != 3 {
		t.Fatalf("the server received %d creates, want 3: the other start's, the open's step whose read the drop lost, and that step sent again", received)
	}
	if n := updates.Load(); n != 1 {
		t.Fatalf("the server received %d updates, want 1: the other start's, and none of the open's steps", n)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("a write through the handle the open answered: %v", err)
	}
}
