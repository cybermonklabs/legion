package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests here run on an in-process three-server cluster (testnats.StartCluster), one per test
// or subtest, so each has the stream and its buckets to itself; a test that needs a single server
// says so.

// testStreamMaxBytes is a byte limit every member of a test cluster can reserve.
const testStreamMaxBytes = 8 << 20

// startClusterJetStream starts a three-server cluster and returns it with a JetStream context on a
// connection to whichever running member answers, whose requests wait to the test's give-up
// (rawJetStream).
func startClusterJetStream(t *testing.T) (*testnats.Cluster, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	return cluster, rawJetStream(t, cluster.URL())
}

// clusterConn is a connection to cluster, closed when the test ends: EnsureKeyValue and
// OpenKeyValue take the connection their bucket's jetstream handle is opened on (KeyValue), which
// a JetStream context alone cannot name.
func clusterConn(t *testing.T, cluster *testnats.Cluster) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	return conn
}

// startOnCluster runs a start of a deployed program on cluster: ConnectOwningStream with options,
// each of whose JetStream requests waits the bus's RequestTimeout (clusterStart) unless options set
// a wait of their own.
func startOnCluster(t *testing.T, cluster *testnats.Cluster, options ...ConnectOption) *Client {
	t.Helper()
	client, err := ConnectOwningStream(cluster.URLs(), clusterStart(t, options...)...)
	if err != nil {
		t.Fatalf("start with %d options: %v", len(options), err)
	}
	t.Cleanup(client.Close)
	return client
}

// clusterStart is the options of a start that owns the stream on a three-server cluster
// (ConnectOwningStream, the constructor every caller passes these options to): answered of options
// with a wait of the bus's RequestTimeout for each send (WithRequestWait) put before them.
// parseConnectOptions applies the options in order, so that wait wins over answered's wait to the
// test's give-up, a row that names a wait of its own in options still wins over it, and under
// -timeout 0, where answered puts no wait first, the wait stays RequestTimeout.
//
// Such a start, and its keeper, send writes that nats-server can apply and then leave unanswered:
// a create, a raise or an update of a stream. In nats-server v2.15.1 a raise applied on a member
// that is not yet the new group's leader returns with no answer
// (server/jetstream_cluster.go:6873-6881), and an update whose meta proposal fails gets none
// (server/jetstream_cluster.go:11498-11499, after server/raft.go:1055-1060). The start sends an
// update that drew no answer again only when the read after it does not hold the update
// (updateStream, stream.go:1493-1526), and sends a create again after each send that drew no
// answer (sentAgain, start_wait.go:311-331). A client that waited to the test's give-up would hold
// a send whose answer was dropped until the start's 36 s hang guard (startHangGuard), and the start
// would fail. So each send waits the bus's RequestTimeout, the wait a deployed client gives each
// send. The short wait ends a try, not the row.
//
// The rule covers starts on a cluster only. A client that only reads, a Connect client that owns
// no stream and every start on a single server keep answered: the drops above happen only on a
// cluster.
func clusterStart(t *testing.T, options ...ConnectOption) []ConnectOption {
	return answered(t, append([]ConnectOption{WithRequestWait(RequestTimeout)}, options...)...)
}

// clusterStartJetStream is a connection to url, closed when the test ends, and a JetStream context
// on it whose requests wait the bus's RequestTimeout (nats.MaxWait), for a row that hands the
// context to code under test that creates, raises or updates a stream on a cluster
// (EnsureKeyValue, raiseReplicas, ensureStreamWithConfig, updateStream): such a write can be
// applied and left unanswered, and is sent again only after a send whose wait drew no answer
// (clusterStart gives the rule and its citations). It is setUpJetStream with that wait in place of
// the test's give-up (untilGiveUp). The row keeps a context of its own, whose requests wait to the
// give-up, for its reads and its checks.
func clusterStartJetStream(t *testing.T, url string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open the start's JetStream on %s: %v", url, err)
	}
	return conn, js
}

// deployedClusterStream is the stream as a deployment with three copies and a byte limit holds it,
// with limits this binary does not own and an id, changed by change. It discards old messages, as
// a stream an earlier build created does. Its consumer cap is the binary's own, taken from
// streamCfg with the rest.
func deployedClusterStream(change func(*nats.StreamConfig)) nats.StreamConfig {
	deployed := *streamCfg
	deployed.Replicas = 3
	deployed.MaxBytes = testStreamMaxBytes
	deployed.MaxMsgsPerSubject = 1_000
	deployed.MaxMsgSize = 64 << 10
	deployed.Discard = nats.DiscardOld
	deployed.Metadata = map[string]string{StreamIDMetadataKey: "deployed-id", "owner": "operations"}
	change(&deployed)
	return deployed
}

// awaitKeptValue reads key through kv until the bucket answers with want, and fails the test if
// no read does. The wait is bounded only by the test binary's deadline (testwait.Until): a
// copy a raise adds catches up with a one-message stream in milliseconds, and a loaded machine
// only makes it later.
//
// A KV read is a direct get, and nats-server hands a copy the direct-get queue group as soon as
// that copy is 90% caught up with its leader, rather than when it is current
// (server/jetstream_cluster.go:2622-2641, v2.10.29), so a read taken just after a raise can be
// answered "key not found" by a copy that does not hold the key yet. A value the raise kept is
// committed to the bucket's stream, so a copy that holds it answers; a value a raise dropped is
// on no copy, and no read answers with it.
func awaitKeptValue(t *testing.T, kv KeyValue, key, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("get %s after the raise to answer %q", key, want), func() (string, bool) {
		entry, err := kv.Get(key)
		return fmt.Sprintf("%v, %v", entry, err), err == nil && string(entry.Value()) == want
	})
}

// On an existing three-copy stream with a byte limit, DiscardOld and an id, a start that changes
// its subjects, its age or its duplicate window keeps the three copies, the byte limit, the id and
// every limit it does not own (MaxMsgsPerSubject, MaxMsgSize), and corrects the age, the window and
// discard, to DiscardNew.
// That holds for a start whose settings match the deployment's and for one whose replica setting
// is 1 with no byte limit set: a start never lowers the copies and never drops a deployed limit.
func TestAReconcileOnTheClusterKeepsTheCopiesTheByteLimitTheIDAndTheLimitsItDoesNotOwn(t *testing.T) {
	t.Parallel()
	for _, drift := range []struct {
		name   string
		change func(*nats.StreamConfig)
	}{
		{"subjects", func(c *nats.StreamConfig) {
			c.Subjects = slices.DeleteFunc(slices.Clone(streamCfg.Subjects), func(s string) bool { return s == "notifications.legion.>" })
		}},
		{"a one-minute age", func(c *nats.StreamConfig) { c.MaxAge, c.Duplicates = time.Minute, time.Minute }},
		{"no duplicate window", func(c *nats.StreamConfig) { c.Duplicates = 0 }},
	} {
		for _, start := range []struct {
			name    string
			options []ConnectOption
		}{
			{"setting 3 and the byte limit", []ConnectOption{WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes)}},
			{"setting 1 and no byte limit", []ConnectOption{WithReplicas(1)}},
		} {
			t.Run(drift.name+"/"+start.name, func(t *testing.T) {
				t.Parallel()
				cluster, js := startClusterJetStream(t)
				deployed := deployedClusterStream(drift.change)
				cluster.CreateStream(t, deployed)
				before := testnats.AwaitSettledStream(t, js, Stream).Config

				startOnCluster(t, cluster, start.options...)

				info := testnats.AwaitSettledStream(t, js, Stream)
				got := info.Config
				if got.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
					t.Errorf("stream replicas = %d with %d copies, want 3", got.Replicas, testnats.Copies(info.Cluster))
				}
				if got.MaxBytes != testStreamMaxBytes || got.Discard != nats.DiscardNew {
					t.Errorf("stream byte limit = %d discarding %v, want %d discarding new", got.MaxBytes, got.Discard, testStreamMaxBytes)
				}
				if got.MaxAge != streamDuplicateWindow || got.Duplicates != streamDuplicateWindow {
					t.Errorf("stream age = %s and duplicate window = %s, want %s", got.MaxAge, got.Duplicates, streamDuplicateWindow)
				}
				for _, subject := range streamCfg.Subjects {
					if !slices.Contains(got.Subjects, subject) {
						t.Errorf("stream subjects = %v, want %s among them", got.Subjects, subject)
					}
				}
				want := maps.Clone(before.Metadata)
				want[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
				if !maps.Equal(got.Metadata, want) {
					t.Errorf("stream metadata = %v, want the deployed %v with this build's generation", got.Metadata, before.Metadata)
				}
				if got.MaxMsgsPerSubject != before.MaxMsgsPerSubject || got.MaxMsgSize != before.MaxMsgSize {
					t.Errorf("stream MaxMsgsPerSubject = %d and MaxMsgSize = %d, want the deployed %d and %d", got.MaxMsgsPerSubject, got.MaxMsgSize, before.MaxMsgsPerSubject, before.MaxMsgSize)
				}
			})
		}
	}
}

// A start whose setting is 3 raises an R1 stream to three copies, keeping its messages, its
// metadata and its first and last sequence, and every durable consumer created with no replica
// count of its own (as the listener's and Dispatch's two are) moves to three copies with it.
func TestAStartRaisesAnR1StreamToThreeCopiesKeepingItsMessagesAndMovingItsConsumers(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))
	for i := range 5 {
		if _, err := js.Publish(fmt.Sprintf("notifications.agent.s%d", i), []byte(fmt.Sprintf("message %d", i))); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	durables := []string{ListenerDurable("test-machine"), DispatchDeliveryDurable, DispatchJobDurable}
	for _, durable := range durables {
		if _, err := js.AddConsumer(Stream, &nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}); err != nil {
			t.Fatalf("create durable %s: %v", durable, err)
		}
	}
	before := testnats.AwaitSettledStream(t, js, Stream)
	if testnats.Copies(before.Cluster) != 1 {
		t.Fatalf("deployed stream has %d copies, want 1", testnats.Copies(before.Cluster))
	}

	startOnCluster(t, cluster, WithReplicas(3))

	after := testnats.AwaitSettledStream(t, js, Stream)
	if after.Config.Replicas != 3 || testnats.Copies(after.Cluster) != 3 {
		t.Fatalf("stream replicas = %d with %d copies, want 3", after.Config.Replicas, testnats.Copies(after.Cluster))
	}
	if after.State.Msgs != before.State.Msgs || after.State.FirstSeq != before.State.FirstSeq || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("stream state = %+v after the raise, want the deployed %+v", after.State, before.State)
	}
	if !maps.Equal(after.Config.Metadata, before.Config.Metadata) || after.Config.Metadata[StreamIDMetadataKey] == "" {
		t.Fatalf("stream metadata = %v after the raise, want the deployed %v", after.Config.Metadata, before.Config.Metadata)
	}
	for seq := before.State.FirstSeq; seq <= before.State.LastSeq; seq++ {
		msg, err := js.GetMsg(Stream, seq)
		if err != nil {
			t.Fatalf("read message %d after the raise: %v", seq, err)
		}
		if want := fmt.Sprintf("message %d", seq-1); string(msg.Data) != want {
			t.Fatalf("message %d = %q, want %q", seq, msg.Data, want)
		}
	}
	for _, durable := range durables {
		testnats.AwaitConsumerCopies(t, js, Stream, durable, 3)
	}
}

// EnsureKeyValue raises an existing R1 bucket to the deployment's three copies, and the update
// changes nothing else about the bucket's stream, whatever else the opener's configuration says.
// OpenKeyValue, the rebuild path, raises nothing, and a bucket is never lowered.
func TestEnsureKeyValueRaisesAnR1BucketToThreeCopiesChangingNothingElse(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	conn := clusterConn(t, cluster)
	const bucket = "envoy_raise_test"
	// The put below writes to the bucket through conn, the rebuild after it looks the bucket up
	// through js and opens its jetstream handle on conn, and the raise does both on a connection of
	// its own (clusterStartJetStream): three connections, so up to three members. Created through
	// the cluster, which comes back only once every member answers for the bucket and can route a
	// write to it.
	created := cluster.CreateKeyValue(t, conn, &nats.KeyValueConfig{
		Bucket:      bucket,
		Description: "deployed by operations",
		History:     5,
		TTL:         time.Hour,
		MaxBytes:    1 << 20,
		Storage:     nats.FileStorage,
		Replicas:    1,
	})
	if _, err := created.Put("key", []byte("value")); err != nil {
		t.Fatalf("put: %v", err)
	}
	before := testnats.AwaitSettledStream(t, js, "KV_"+bucket)

	counting := &countingJetStream{JetStreamContext: js}
	if _, err := OpenKeyValue(context.Background(), conn, counting, bucket); err != nil {
		t.Fatalf("open the bucket for a rebuild: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("OpenKeyValue wrote %v, want nothing", writes)
	}

	startConn, startJS := clusterStartJetStream(t, cluster.URL())
	kv, err := EnsureKeyValue(t.Context(), startConn, startJS, &nats.KeyValueConfig{Bucket: bucket, TTL: 7 * 24 * time.Hour, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("ensure the bucket at three copies: %v", err)
	}

	after := testnats.AwaitSettledStream(t, js, "KV_"+bucket)
	if testnats.Copies(after.Cluster) != 3 {
		t.Fatalf("bucket stream has %d copies, want 3", testnats.Copies(after.Cluster))
	}
	want := before.Config
	want.Replicas = 3
	if !reflect.DeepEqual(after.Config, want) {
		t.Fatalf("bucket stream config = %+v after the raise, want the deployed one with only replicas 3: %+v", after.Config, want)
	}
	awaitKeptValue(t, kv, "key", "value")

	if _, err := EnsureKeyValue(t.Context(), conn, counting, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("ensure the bucket at one copy: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a start at one copy wrote %v to a three-copy bucket, want nothing", writes)
	}
	if got := testnats.AwaitSettledStream(t, js, "KV_"+bucket).Config.Replicas; got != 3 {
		t.Fatalf("bucket replicas = %d after a start at one copy, want 3", got)
	}
}

// A stream created with a byte limit has it and refuses new messages once full. A later start
// that sets no limit keeps the deployed one, one that sets a larger one raises it to that, and one
// that sets a smaller one, as a program still set to the old limit after a raise, keeps the larger
// deployed limit and writes nothing: a start never lowers it.
func TestTheStreamTakesTheDeploymentsByteLimitAndKeepsADeployedOne(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes))
	info := testnats.AwaitSettledStream(t, js, Stream)
	if info.Config.MaxBytes != testStreamMaxBytes || info.Config.Discard != nats.DiscardNew || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("created stream byte limit = %d discarding %v with %d copies, want %d discarding new with 3", info.Config.MaxBytes, info.Config.Discard, testnats.Copies(info.Cluster), testStreamMaxBytes)
	}

	startOnCluster(t, cluster, WithReplicas(3))
	if got := testnats.AwaitSettledStream(t, js, Stream).Config.MaxBytes; got != testStreamMaxBytes {
		t.Fatalf("stream byte limit = %d after a start with none set, want the deployed %d", got, testStreamMaxBytes)
	}

	startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(2*testStreamMaxBytes))
	if got := testnats.AwaitSettledStream(t, js, Stream).Config.MaxBytes; got != 2*testStreamMaxBytes {
		t.Fatalf("stream byte limit = %d after a start setting %d, want that", got, 2*testStreamMaxBytes)
	}

	counting := &countingJetStream{JetStreamContext: js}
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes)}).streamConfig()
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), counting, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("start setting %d: %v", testStreamMaxBytes, err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a start setting a smaller limit wrote %v, want nothing", writes)
	}
	if got := testnats.AwaitSettledStream(t, js, Stream).Config.MaxBytes; got != 2*testStreamMaxBytes {
		t.Fatalf("stream byte limit = %d after a start setting %d, want the deployed %d", got, testStreamMaxBytes, 2*testStreamMaxBytes)
	}
}

// A start that sets a byte limit gives it to a deployed stream with none.
func TestAStartGivesItsByteLimitToAStreamWithNone(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(3))
	if got := testnats.AwaitSettledStream(t, js, Stream).Config.MaxBytes; got > 0 {
		t.Fatalf("created stream byte limit = %d, want none", got)
	}

	startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes))
	if got := testnats.AwaitSettledStream(t, js, Stream).Config.MaxBytes; got != testStreamMaxBytes {
		t.Fatalf("stream byte limit = %d after a start setting %d, want that", got, testStreamMaxBytes)
	}
}

// A full stream refuses a publish with ErrStreamFull, which is no ErrRefused, through Publish and
// through a window's send, and keeps every message it stored before it filled: the same count,
// first and last sequence, bytes and contents (single server, small limit).
func TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithStreamMaxBytes(limit))...)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(client.Close)
	js := client.JS()
	envelope := func(i int) contracts.Envelope {
		return contracts.Envelope{
			EventID:        fmt.Sprintf("event-%d", i),
			Source:         "test",
			Topic:          fmt.Sprintf("notifications.agent.s%d", i),
			DedupeKey:      fmt.Sprintf("full.%d", i),
			PayloadSummary: strings.Repeat("x", 1<<10),
		}
	}
	const most = 64
	stored := 0
	var full error
	for ; stored < most; stored++ {
		if full = client.Publish(envelope(stored)); full != nil {
			break
		}
	}
	if stored == 0 || stored == most {
		t.Fatalf("%d of %d publishes stored within %d bytes, want the stream to fill part way", stored, most, limit)
	}
	var apiErr *nats.APIError
	if !errors.Is(full, ErrStreamFull) || errors.Is(full, ErrRefused) || !errors.As(full, &apiErr) {
		t.Fatalf("publish %d into the full stream = %v, want ErrStreamFull matching the server's error and no ErrRefused", stored, full)
	}
	t.Logf("publish into the full stream: %v", full)
	before, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if before.State.Msgs != uint64(stored) || before.State.FirstSeq != 1 || before.State.LastSeq != uint64(stored) {
		t.Fatalf("stream state = %+v, want sequences 1 through %d", before.State, stored)
	}

	if err := testwait.Receive(t, "the answer to a window's send into the full stream", client.WindowUntil(nil).PublishAsync(envelope(stored))); !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrRefused) {
		t.Fatalf("a window's send into the full stream = %v, want ErrStreamFull and no ErrRefused", err)
	}
	if err := client.Publish(envelope(stored + 1)); !errors.Is(err, ErrStreamFull) {
		t.Fatalf("a second publish into the full stream = %v, want ErrStreamFull", err)
	}
	after, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.FirstSeq != before.State.FirstSeq ||
		after.State.LastSeq != before.State.LastSeq || after.State.Bytes != before.State.Bytes {
		t.Fatalf("stream state after the refusals = %+v, want the state before them, %+v", after.State, before.State)
	}
	for i := range stored {
		want, err := json.Marshal(envelope(i))
		if err != nil {
			t.Fatal(err)
		}
		msg, err := js.GetMsg(Stream, uint64(i+1))
		if err != nil {
			t.Fatalf("read stored message %d: %v", i+1, err)
		}
		if msg.Subject != envelope(i).Topic || !bytes.Equal(msg.Data, want) {
			t.Fatalf("stored message %d = %s %s, want %s %s", i+1, msg.Subject, msg.Data, envelope(i).Topic, want)
		}
	}
}

// A raise while a publisher sends loses nothing the stream acknowledged: every publish is either
// acknowledged and then stored at its sequence, or answered with an error.
//
// A publish across the raise can draw no answer. Rather than wait ten seconds for it, the publisher
// waits 250 ms for each send's answer (nats.AckWait) and sends the message again each time that
// wait runs out, nats.go's timeout or context.DeadlineExceeded; an answer that is an error is
// counted as failed. Three things keep the row as strict as one long wait. Every send of a message
// carries that message's MsgId (nats.MsgId), so the stream's duplicate check answers a send of a
// message it already stored with the first copy's sequence (PubAck.Sequence, PubAck.Duplicate),
// where the row then reads the message back. The stream the row's starts create keeps streamCfg's
// duplicate window, streamDuplicateWindow (72 h), longer than the span over which one message is
// sent again, which ends at the shared wait's give-up. And a message the stream never answers is
// sent again until that give-up (testwait.Context), never for a count of tries: the publisher stops
// there, and the wait for it fails naming the message.
func TestRaisingTheStreamWhileAPublisherSendsKeepsEveryAcknowledgedMessage(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))

	send := func(data string) (*nats.PubAck, error) {
		return js.Publish("notifications.agent.publisher", []byte(data), nats.MsgId(data), nats.AckWait(250*time.Millisecond))
	}
	acked := map[uint64]string{}
	var failed int
	// Where the publisher is, which the wait for it reads: each message it sends, how many times it
	// sent it and whether it was answered, and, once it has sent its last message, finished. The
	// publisher writes acked and failed before it adds finished, and the row reads them once Next
	// has returned finished: Add and Next take the stream's mutex, so those reads follow the writes.
	var places testwait.Stream[string]
	const finished = "its last message, answered"
	ctx := testwait.Context(t)
	raised := make(chan struct{})
	go func() {
		after := 0
		for i := 0; after < 50; i++ {
			select {
			case <-raised:
				after++
			default:
			}
			data := fmt.Sprintf("message %d", i)
			var ack *nats.PubAck
			var err error
			for sends := 1; ; sends++ {
				if ctx.Err() != nil {
					return
				}
				places.Add(fmt.Sprintf("%s, sent %d times with no answer yet", data, sends))
				if ack, err = send(data); !unanswered(err) {
					places.Add(fmt.Sprintf("%s, answered on its send %d", data, sends))
					break
				}
			}
			if err != nil {
				failed++
				continue
			}
			acked[ack.Sequence] = data
		}
		places.Add(finished)
	}()
	startOnCluster(t, cluster, WithReplicas(3))
	close(raised)
	testwait.Next(t, "the publisher to have its 50 messages after the raise answered (the last read is the message it was sending)", &places, func(place string) bool {
		return place == finished
	})

	testnats.AwaitSettledStream(t, js, Stream)
	if len(acked) == 0 {
		t.Fatalf("no publish was acknowledged (%d failed)", failed)
	}
	for seq, data := range acked {
		msg, err := js.GetMsg(Stream, seq)
		if err != nil {
			t.Fatalf("read acknowledged message %d (%q): %v", seq, data, err)
		}
		if string(msg.Data) != data {
			t.Fatalf("message %d = %q, want the acknowledged %q", seq, msg.Data, data)
		}
	}
	t.Logf("%d publishes acknowledged and stored, %d answered with an error", len(acked), failed)
}

// Two starts raising the same R1 stream and the same R1 bucket at once both succeed and leave
// three copies of each.
func TestTwoStartsRaisingOneStreamAtOnceBothSucceed(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))
	const bucket = "envoy_race_test"
	startConn, startJS := clusterStartJetStream(t, cluster.URL())
	if _, err := EnsureKeyValue(t.Context(), startConn, startJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the R1 bucket: %v", err)
	}

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each start waits the bus's RequestTimeout per send (clusterStart), its raise of the
			// bucket through client.JS() below included.
			client, err := ConnectOwningStream(cluster.URLs(), clusterStart(t, WithReplicas(3))...)
			if err != nil {
				errs[i] = err
				return
			}
			defer client.Close()
			_, errs[i] = EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
		}()
	}
	testwait.Returns(t, "both starts to return", wg.Wait)
	for i, err := range errs {
		if err != nil {
			t.Errorf("start %d: %v", i, err)
		}
	}
	for _, stream := range []string{Stream, "KV_" + bucket} {
		if info := testnats.AwaitSettledStream(t, js, stream); info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
			t.Fatalf("%s replicas = %d with %d copies, want 3", stream, info.Config.Replicas, testnats.Copies(info.Cluster))
		}
	}
}

// A raise the cluster refuses, more copies than it has servers, fails the start naming the replica
// setting, for the stream and for a bucket, whose error names the bucket's stream first, and leaves
// both as they were.
func TestARefusedRaiseNamesTheReplicaSetting(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))
	const bucket = "envoy_refused_test"
	// The refused raise below looks the bucket up through js, a connection of its own: created
	// through the cluster, which comes back only once every member answers for the bucket.
	cluster.CreateKeyValue(t, clusterConn(t, cluster), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})

	// The start's raise of the stream, and the bucket's raise below, are refused at once with no
	// proposal (NoPeers, nats-server v2.15.1 server/jetstream_cluster.go:11433-11437): nothing is
	// applied whose answer could be dropped, so both wait to the test's give-up (answered, js), and
	// neither takes clusterStart's per-send wait.
	client, err := ConnectOwningStream(cluster.URLs(), answered(t, WithReplicas(5))...)
	if err == nil {
		client.Close()
		t.Fatal("a start raised the stream to five copies on three servers")
	}
	var apiErr *nats.APIError
	if !strings.HasPrefix(err.Error(), ReplicasEnvVar+"=5: ") || !errors.As(err, &apiErr) {
		t.Fatalf("start error = %q, want the server's refusal naming %s=5", err, ReplicasEnvVar)
	}
	_, err = EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 5})
	if want := "raise KV_" + bucket + ": " + ReplicasEnvVar + "=5: "; err == nil || !strings.HasPrefix(err.Error(), want) || !errors.As(err, &apiErr) {
		t.Fatalf("raise the bucket to five copies = %v, want the server's refusal starting %q", err, want)
	}
	for _, stream := range []string{Stream, "KV_" + bucket} {
		if info := testnats.AwaitSettledStream(t, js, stream); info.Config.Replicas != 1 {
			t.Fatalf("%s replicas = %d after a refused raise, want 1", stream, info.Config.Replicas)
		}
	}
}

// stopAFollower waits until the JetStream meta leader of cluster, every member of which runs,
// counts every member with its JetStream statistics (Cluster.AwaitReady), stops a member other
// than that leader, waits until JetStream is ready without it, and returns its index.
//
// nats-server v2.15.1's meta leader places a stream's copies, and places one on a member only
// while it holds that member's JetStream statistics, which reach it in the member's STATSZ: a
// member without them it discards as offline (server/jetstream_cluster.go:10763-10767,
// server/server.go:407-412), and with two members left for three copies it refuses the create,
// "no suitable peers for placement, peer offline". A stop marks the member offline and keeps its
// statistics (server/events.go:1728-1734), and a follower's stop leaves the leader leading, the
// two members left being a quorum, so the leader that counted the follower still places a copy on
// it. A stopped leader would leave the placement to the member elected next, which holds the
// stopped member's statistics only if one of its STATSZ has arrived since the route between the
// two registered, which records none (server/route.go:2375-2388); in a cluster that has just
// formed, none may have.
func stopAFollower(t *testing.T, cluster *testnats.Cluster) int {
	t.Helper()
	cluster.AwaitReady(t)
	stopped := (metaLeader(t, cluster) + 1) % len(cluster.Servers)
	cluster.Servers[stopped].Stop(t)
	cluster.AwaitReady(t)
	return stopped
}

// metaLeader is the index of the member that leads cluster's JetStream meta group, read once every
// member's /jsz names that member; every member must be running.
func metaLeader(t *testing.T, cluster *testnats.Cluster) int {
	t.Helper()
	ctx := testwait.Context(t)
	named := testwait.Until(t, "every member's /jsz to name one JetStream meta leader", func() ([]string, bool) {
		named := make([]string, len(cluster.Servers))
		for i, server := range cluster.Servers {
			leader, err := jszMetaLeader(ctx, server)
			if err != nil {
				named[i] = err.Error()
				return named, false
			}
			named[i] = leader
		}
		return named, cluster.Member(named[0]) >= 0 && !slices.ContainsFunc(named, func(leader string) bool { return leader != named[0] })
	})
	return cluster.Member(named[0])
}

// jszMetaLeader is the server_name of the JetStream meta leader server's /jsz names, "" while it
// knows none. The read ends with ctx, the shared wait's (testwait.Context), so a monitor that never
// answers fails the row by name at the wait's give-up rather than holding it past the binary's
// deadline: the read runs inside a wait's own question, which the wait cannot cut short.
func jszMetaLeader(ctx context.Context, server *testnats.Server) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.MonitorURL()+"/jsz", nil)
	if err != nil {
		return "", fmt.Errorf("read /jsz: %w", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("read /jsz: %w", err)
	}
	defer response.Body.Close()
	var jsz struct {
		Meta struct {
			Leader string `json:"leader"`
		} `json:"meta_cluster"`
	}
	if err := json.NewDecoder(response.Body).Decode(&jsz); err != nil {
		return "", fmt.Errorf("decode /jsz: %w", err)
	}
	return jsz.Meta.Leader, nil
}

// With one server of three stopped and the stream and a bucket already at three copies, a start
// succeeds and writes nothing to either; a bucket created at three copies with one server stopped
// lands, with the stopped member among its peers. The server stopped does not lead the JetStream
// meta group (stopAFollower).
func TestOneServerStoppedAStartOfAThreeCopyDeploymentWritesNothing(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes))
	const bucket = "envoy_stopped_test"
	startConn, startJS := clusterStartJetStream(t, cluster.URL())
	if _, err := EnsureKeyValue(t.Context(), startConn, startJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	testnats.AwaitSettledStream(t, js, Stream)
	testnats.AwaitSettledStream(t, js, "KV_"+bucket)

	stopped := stopAFollower(t, cluster)
	js = rawJetStream(t, cluster.URL())
	testnats.AwaitStreamLeader(t, js, Stream, cluster.Name(stopped))
	testnats.AwaitStreamLeader(t, js, "KV_"+bucket, cluster.Name(stopped))

	startOnCluster(t, cluster, WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes))
	startOnCluster(t, cluster, WithReplicas(3))
	counting := &countingJetStream{JetStreamContext: js}
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3), WithStreamMaxBytes(testStreamMaxBytes)}).streamConfig()
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), counting, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure the stream with one server stopped: %v", err)
	}
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), counting, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("ensure the bucket with one server stopped: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a start with one server stopped wrote %v, want nothing", writes)
	}

	// nats-server v2.15.1 places a three-copy bucket with one of three servers stopped, one
	// offline peer assigned, and the create lands rather than being refused. Our own refusal of a
	// count the cluster cannot hold at all is TestARefusedRaiseNamesTheReplicaSetting's.
	const made = "envoy_new_test"
	startConn, startJS = clusterStartJetStream(t, cluster.URL())
	if _, err := EnsureKeyValue(t.Context(), startConn, startJS, &nats.KeyValueConfig{Bucket: made, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("create a three-copy bucket with one server stopped: %v", err)
	}
	info, err := js.StreamInfo("KV_" + made)
	if err != nil {
		t.Fatalf("read the new bucket's stream: %v", err)
	}
	if info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("the new bucket's stream has %d copies configured and %d assigned, want 3 and 3", info.Config.Replicas, testnats.Copies(info.Cluster))
	}
}

// A create of the stream at three copies with one server of three stopped lands on nats-server
// v2.15.1, with the stopped member among the stream's peers, and the start serves: it publishes
// and reads back. Once the stopped member starts again it catches up, and the stream holds three
// settled copies with the message the start published. The server stopped does not lead the
// JetStream meta group (stopAFollower): the leader that counted it places the create.
func TestOneServerStoppedACreateAtThreeCopiesLandsAndTheStoppedMemberCatchesUp(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	stopped := stopAFollower(t, cluster)
	client, err := ConnectOwningStream(cluster.URLs(), clusterStart(t, WithReplicas(3))...)
	if err != nil {
		t.Fatalf("start at three copies with %s, a follower in the JetStream meta group, stopped: %v", cluster.Name(stopped), err)
	}
	t.Cleanup(client.Close)
	js := rawJetStream(t, cluster.URL())
	info := testnats.AwaitStreamLeader(t, js, Stream, cluster.Name(stopped))
	if info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("stream replicas = %d with %d copies assigned, want 3 and 3", info.Config.Replicas, testnats.Copies(info.Cluster))
	}
	if err := client.Publish(contracts.Envelope{
		EventID: "event-stopped", Source: "dispatch",
		Topic: "notifications.agent.ses_stopped", DedupeKey: "dispatch.event.stopped",
	}); err != nil {
		t.Fatalf("publish with one server stopped: %v", err)
	}

	cluster.Servers[stopped].Start(t)
	cluster.AwaitReady(t)
	js = rawJetStream(t, cluster.URL())
	after := testnats.AwaitStreamCopies(t, js, Stream, 3)
	if after.State.Msgs != 1 {
		t.Fatalf("stream state = %+v once the stopped member caught up, want the one message", after.State)
	}
}

// A create at more copies than the cluster has servers fails the start, and the error names the
// replica setting, as a refused raise to the same count does (TestARefusedRaiseNamesTheReplicaSetting).
func TestACreateAtFiveCopiesOnThreeServersFailsNamingTheSetting(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	// The create is refused at once with no proposal (NoPeers, nats-server v2.15.1
	// server/jetstream_cluster.go:11089-11093), so the start waits to the test's give-up (answered).
	client, err := ConnectOwningStream(cluster.URLs(), answered(t, WithReplicas(5))...)
	if err == nil {
		client.Close()
		t.Fatal("a start created the stream at five copies on three servers")
	}
	var apiErr *nats.APIError
	if !strings.HasPrefix(err.Error(), ReplicasEnvVar+"=5: ") || !errors.As(err, &apiErr) {
		t.Fatalf("start error = %q, want the server's refusal naming %s=5", err, ReplicasEnvVar)
	}
}

// A server's refusal of the stream names each setting the refused create or update carried, with
// its value, and wraps the server's error (single server). A single nats-server v2.15.1 refuses a
// create at more than one copy but takes an update to more, recording the count while it holds one
// copy, so a refused raise is TestARefusedRaiseNamesTheReplicaSetting's, on a cluster.
//
// Each row runs on a server of its own whose JetStream may keep at most boundedFileStore on disk
// (boundedStoreConfig), so tooLarge is a byte limit it cannot reserve on any machine. The shared
// server keeps the default, 75% of the free space of its store's filesystem, and gVisor reports
// about 2^63 bytes free on / and /tmp: a test whose temporary directory is there saw the server
// reserve tooLarge and take the stream.
func TestARefusedStreamNamesTheSettingsItCarried(t *testing.T) {
	t.Parallel()
	const tooLarge = int64(1) << 60
	for _, row := range []struct {
		name    string
		deploy  bool // a start at one copy and no byte limit creates the stream first
		options []ConnectOption
		want    string
	}{
		{"a create at three copies", false, []ConnectOption{WithReplicas(3)}, ReplicasEnvVar + "=3: "},
		{"a create with a byte limit the server cannot reserve", false, []ConnectOption{WithStreamMaxBytes(tooLarge)}, fmt.Sprintf("%s=%d: ", StreamMaxBytesEnvVar, tooLarge)},
		{"a create with both", false, []ConnectOption{WithReplicas(3), WithStreamMaxBytes(tooLarge)}, fmt.Sprintf("%s=3, %s=%d: ", ReplicasEnvVar, StreamMaxBytesEnvVar, tooLarge)},
		{"an update to a byte limit the server cannot reserve", true, []ConnectOption{WithStreamMaxBytes(tooLarge)}, fmt.Sprintf("%s=%d: ", StreamMaxBytesEnvVar, tooLarge)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartConfig(t, boundedStoreConfig, []string{"-js"}, true)
			if row.deploy {
				client, err := ConnectOwningStream([]string{uri}, answered(t)...)
				if err != nil {
					t.Fatalf("deploy the stream: %v", err)
				}
				client.Close()
			}
			client, err := ConnectOwningStream([]string{uri}, answered(t, row.options...)...)
			if err == nil {
				client.Close()
				t.Fatal("the server took the stream")
			}
			var apiErr *nats.APIError
			if !strings.HasPrefix(err.Error(), row.want) || !errors.As(err, &apiErr) {
				t.Fatalf("start error = %q, want the server's error after %q", err, row.want)
			}
		})
	}
}

// boundedFileStore is the most a boundedStoreConfig server's JetStream keeps on disk.
const boundedFileStore = 1 << 30

// boundedStoreConfig is a server whose JetStream keeps at most boundedFileStore on disk, whatever
// free space the machine reports, and admits a client with no credential.
var boundedStoreConfig = fmt.Sprintf("jetstream {\n  max_file_store: %d\n  max_memory_store: %d\n}\n", boundedFileStore, 64<<20)

// On a single server with the default settings, a start after the one that created the stream and
// a bucket writes nothing to either.
func TestASecondStartOnASingleServerWritesNothing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	t.Cleanup(client.Close)
	const bucket = "envoy_single_test"
	if _, err := EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	counting := &countingJetStream{JetStreamContext: client.JS()}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), counting, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if _, err := EnsureKeyValue(t.Context(), client.Conn, counting, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("second open of the bucket: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a second start wrote %v, want nothing", writes)
	}
}

// countingJetStream records every stream and bucket write a start sends through it.
type countingJetStream struct {
	nats.JetStreamContext
	mu     sync.Mutex
	writes []string
}

func (js *countingJetStream) record(write string) {
	js.mu.Lock()
	defer js.mu.Unlock()
	js.writes = append(js.writes, write)
}

func (js *countingJetStream) written() []string {
	js.mu.Lock()
	defer js.mu.Unlock()
	return slices.Clone(js.writes)
}

func (js *countingJetStream) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.record("create stream " + cfg.Name)
	return js.JetStreamContext.AddStream(cfg, opts...)
}

func (js *countingJetStream) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.record("update stream " + cfg.Name)
	return js.JetStreamContext.UpdateStream(cfg, opts...)
}

// The reconcile owns the consumer cap as it owns the byte limit, with one question put to the
// server it writes to. A deployed cap that is positive and below the one this binary compiles is
// raised on every server, since such a cap bounds the stream's consumers wherever it runs. A
// deployed -1 or 0, a stream that carries no cap, is raised only where the server caps such a
// stream at a default of its own (serverDefaultsAnUnsetCap, nats-server 2.15 and later): on
// every older server that stream has no limit at all, so the raise would write a cap where the
// deployment asked for none and the stream has nothing this binary's cap fixes. A deployed cap
// above the compiled one is left as it is on both, so an operator's raise stands. Each row names
// the version the connected server answers, read by serverDefaultsAnUnsetCap, so a predicate
// that answered wrongly would fail the rows below rather than its own table alone.
func TestOwnedStreamRaisesTheConsumerCapWhereItBindsAndKeepsAHigherDeployedOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deployed int
		version  string
		want     int
	}{
		{"a stream with no cap, which the server answers as -1, on the VM hub's 2.15.1", -1, "2.15.1", streamMaxConsumers},
		{"the same stream on 2.10.29, which caps no stream that sets none", -1, "2.10.29", -1},
		{"a stream whose cap is 0, which the server reads as none too, on 2.15.1", 0, "2.15.1", streamMaxConsumers},
		{"a stream whose cap is 0 on 2.10.29", 0, "2.10.29", 0},
		{"a stream capped below the compiled cap on 2.15.1", 1000, "2.15.1", streamMaxConsumers},
		{"a stream capped below the compiled cap on 2.10.29", 1000, "2.10.29", streamMaxConsumers},
		{"a stream an operator capped above it on 2.15.1", streamMaxConsumers + 4000, "2.15.1", streamMaxConsumers + 4000},
		{"a stream an operator capped above it on 2.10.29", streamMaxConsumers + 4000, "2.10.29", streamMaxConsumers + 4000},
	} {
		t.Run(row.name, func(t *testing.T) {
			info := &nats.StreamInfo{Config: nats.StreamConfig{Name: Stream, MaxConsumers: row.deployed}}
			owned := ownedStream(info, streamCfg, serverDefaultsAnUnsetCap(row.version))
			if owned.MaxConsumers != row.want {
				t.Fatalf("a stream deployed at %d, on nats-server %s, is owned at %d, want %d", row.deployed, row.version, owned.MaxConsumers, row.want)
			}
		})
	}
}

// A server below the floor refuses the update that carries the cap with a bare `can not change
// MaxConsumers`, which names neither the value asked for nor a server that would take it, so the
// bus names the field as nats-server spells it, the cap this binary asks for and the first server
// that takes the change. Any other refusal of an update that changes the cap names the field and
// the cap alone, the refusal the server sends under the same invalid-configuration code for
// another field included: a server that would have taken the cap is nothing to the operator whose
// update it refused for another reason. A refusal of an update whose cap is the deployed stream's
// own is returned as it is: that refusal is not the cap's.
func TestARefusedUpdateNamesTheConsumerCapAndTheServerThatTakesItOnlyForTheServersOwnRefusal(t *testing.T) {
	t.Parallel()
	serversRefusal := &nats.APIError{Code: 500, ErrorCode: nats.JSStreamInvalidConfig, Description: maxConsumersRefusal}
	uncapped := &nats.StreamConfig{Name: Stream, MaxConsumers: -1}
	capped := &nats.StreamConfig{Name: Stream, MaxConsumers: streamMaxConsumers}
	namedCap := fmt.Sprintf("max_consumers %d", streamMaxConsumers)
	for _, row := range []struct {
		name     string
		refusal  error
		deployed *nats.StreamConfig
		request  *nats.StreamConfig
		names    []string
		unnamed  []string
	}{
		{
			name:     "the server's own refusal of the change names the cap and the server that takes it",
			refusal:  serversRefusal,
			deployed: uncapped,
			request:  capped,
			names:    []string{namedCap, streamMaxConsumersFloor, serversRefusal.Error()},
		},
		{
			name:     "a refusal that is no API error at all names the cap alone",
			refusal:  errors.New("nats: insufficient resources"),
			deployed: uncapped,
			request:  capped,
			names:    []string{namedCap},
			unnamed:  []string{streamMaxConsumersFloor},
		},
		{
			name:     "a refusal of another field under the same invalid-configuration code names the cap alone",
			refusal:  &nats.APIError{Code: 500, ErrorCode: nats.JSStreamInvalidConfig, Description: "stream configuration update can not change storage type"},
			deployed: uncapped,
			request:  capped,
			names:    []string{namedCap},
			unnamed:  []string{streamMaxConsumersFloor},
		},
		{
			name:     "a refusal of an update that changes no cap is returned as it is",
			refusal:  serversRefusal,
			deployed: capped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			named := refusedSettings(row.refusal, row.deployed, row.request)
			if !errors.Is(named, row.refusal) {
				t.Fatalf("the refused update reads %q, want the server's error wrapped in it", named)
			}
			for _, want := range row.names {
				if !strings.Contains(named.Error(), want) {
					t.Errorf("the refused update reads %q, want it to name %q", named, want)
				}
			}
			for _, unwanted := range row.unnamed {
				if strings.Contains(named.Error(), unwanted) {
					t.Errorf("the refused update reads %q, want it not to name %q", named, unwanted)
				}
			}
			if len(row.names) == 0 && named != row.refusal {
				t.Errorf("the refused update reads %q, want the server's error itself", named)
			}
		})
	}
}

// maxConsumersRefused reads the server's own words rather than the code they arrive under, so it
// takes that refusal however it reaches the bus, as nats.go's *nats.APIError or wrapped in what a
// start adds on the way out, and it takes no refusal the server sends under the same code for
// another field, which is the whole reason the words and not the code are read.
func TestTheConsumerCapRefusalIsReadByTheServersOwnWordsAndNoOthers(t *testing.T) {
	t.Parallel()
	serversRefusal := &nats.APIError{Code: 500, ErrorCode: nats.JSStreamInvalidConfig, Description: maxConsumersRefusal}
	for _, row := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"no error at all", nil, false},
		{"the server's refusal as nats.go hands it over", serversRefusal, true},
		{"the same refusal wrapped on its way out", fmt.Errorf("reconcile %s: %w", Stream, serversRefusal), true},
		{"the same words from something that is no API error", errors.New("nats: " + maxConsumersRefusal), true},
		{"another field refused under the same invalid-configuration code", &nats.APIError{Code: 500, ErrorCode: nats.JSStreamInvalidConfig, Description: "stream configuration update can not change storage type"}, false},
		{"a refusal that is nothing to do with the configuration", &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeInsufficientResourcesErr, Description: "insufficient resources"}, false},
		{"a request that went unanswered", nats.ErrTimeout, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if refused := maxConsumersRefused(row.err); refused != row.refused {
				t.Fatalf("maxConsumersRefused(%v) = %t, want %t", row.err, refused, row.refused)
			}
		})
	}
}

// serverDefaultsAnUnsetCap reads the connected server's version to answer the one question a
// deployed stream with no consumer cap raises: whether this server caps it at a default of its
// own, which nats-server does from 2.15 and no release before it does. Only the major and the
// minor decide, a pre-release counts as the release it leads to, and a string that carries no
// version - the empty one a client with no live connection answers among them - is no such
// server, so a bus that cannot read a version raises no stream that has no cap.
func TestTheServerVersionThatDefaultsAnUnsetConsumerCapIsReadFrom215Onwards(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version  string
		defaults bool
	}{
		{"2.10.29", false},
		{"2.12.5", false},
		{"2.14.9", false},
		{"2.15.0", true},
		{"2.15.1", true},
		{"3.0.0", true},
		{"", false},
		{"2.15", true},
		{"2.15.0-RC.1", true},
		{"2.14.9-RC.4", false},
		{"v2.15.1", true},
		{"2.9.25", false},
		{"1.99.99", false},
		{"2.100.0", true},
		{"10.0.0", true},
		{"2", false},
		{"2.", false},
		{"2.x", false},
		{"nats-server", false},
	} {
		t.Run(fmt.Sprintf("nats-server %q", row.version), func(t *testing.T) {
			if defaults := serverDefaultsAnUnsetCap(row.version); defaults != row.defaults {
				t.Fatalf("serverDefaultsAnUnsetCap(%q) = %t, want %t", row.version, defaults, row.defaults)
			}
		})
	}
}
