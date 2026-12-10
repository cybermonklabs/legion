package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The tests here run on an in-process three-server cluster (testnats.StartCluster), one per test
// or subtest, so each has the stream and its buckets to itself; a test that needs a single server
// says so.

// testStreamMaxBytes is a byte limit every member of a test cluster can reserve.
const testStreamMaxBytes = 8 << 20

// startClusterJetStream starts a three-server cluster and returns it with a JetStream context
// connected to whichever running member answers (testnats.Cluster.JetStream).
func startClusterJetStream(t *testing.T) (*testnats.Cluster, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	return cluster, cluster.JetStream(t)
}

// clusterConn is a connection to cluster, closed when the test ends: OpenKeyValueAtStart and
// OpenKeyValue take the connection their bucket's jetstream handle is opened on (KeyValue), which
// a JetStream context alone cannot name.
func clusterConn(t *testing.T, cluster *testnats.Cluster) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	return conn
}

// startOnCluster runs a start of a deployed program on cluster, a cluster of three servers: the
// provisioning step's fixture applies the table at three copies, each byte limit under
// testStreamMaxBytes, with provision's changes after it (testnats.Provisioned), and the program
// connects with options (Connect), closed when the test ends.
func startOnCluster(t *testing.T, cluster *testnats.Cluster, provision []testnats.ProvisionOption, options ...ConnectOption) *Client {
	t.Helper()
	testnats.Provisioned(t, cluster.URL(), append([]testnats.ProvisionOption{testnats.WithReplicas(3), testnats.WithMaxBytesCap(testStreamMaxBytes)}, provision...)...)
	client, err := Connect(cluster.URLs(), options...)
	if err != nil {
		t.Fatalf("start with %d options: %v", len(options), err)
	}
	t.Cleanup(client.Close)
	return client
}

// A full stream refuses a publish with ErrStreamFull, an ErrStoreFull and no ErrRefused, through
// Publish and through a window's send, and keeps every message it stored before it filled: the
// same count, first and last sequence, bytes and contents (single server). The stream is the one
// the provisioning step makes (testnats.Provisioned), with a small byte limit in its row, so a
// change of that row, such as its discard rule, reaches this test.
func TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	client := provisionedClient(t, provisionedOnSharedServer(t, testnats.WithRowMaxBytes(Stream, limit)))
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
	if !errors.Is(full, ErrStreamFull) || !errors.Is(full, ErrStoreFull) || errors.Is(full, ErrRefused) || !errors.As(full, &apiErr) {
		t.Fatalf("publish %d into the full stream = %v, want ErrStreamFull and ErrStoreFull matching the server's error and no ErrRefused", stored, full)
	}
	t.Logf("publish into the full stream: %v", full)
	before, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if before.State.Msgs != uint64(stored) || before.State.FirstSeq != 1 || before.State.LastSeq != uint64(stored) {
		t.Fatalf("stream state = %+v, want sequences 1 through %d", before.State, stored)
	}

	if err := <-client.WindowUntil(nil).PublishAsync(envelope(stored)); !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrRefused) {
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

// boundedFileStore is the most a boundedStoreConfig server's JetStream keeps on disk.
const boundedFileStore = 1 << 30

// boundedStoreConfig is a server whose JetStream keeps at most boundedFileStore on disk, whatever
// free space the machine reports, and admits a client with no credential.
var boundedStoreConfig = fmt.Sprintf("jetstream {\n  max_file_store: %d\n  max_memory_store: %d\n}\n", boundedFileStore, 64<<20)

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

// memberJetStream is a JetStream context on member i of cluster alone, as a program of the
// deployment that connected to that member holds: every request a start makes goes to that one
// member, so a member that has not applied a create answers for it.
func memberJetStream(t *testing.T, cluster *testnats.Cluster, i int) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, cluster.Servers[i].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(i), err)
	}
	return conn, js
}
