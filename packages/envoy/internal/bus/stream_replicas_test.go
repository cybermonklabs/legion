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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// A raise while a publisher sends loses nothing the stream acknowledged: every publish is either
// acknowledged and then stored at its sequence, or answered with an error.
func TestRaisingTheStreamWhileAPublisherSendsKeepsEveryAcknowledgedMessage(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))

	acked := map[uint64]string{}
	var failed int
	raised := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		after := 0
		for i := 0; after < 50; i++ {
			select {
			case <-raised:
				after++
			default:
			}
			data := fmt.Sprintf("message %d", i)
			ack, err := js.Publish("notifications.agent.publisher", []byte(data), nats.MsgId(data))
			if err != nil {
				failed++
				continue
			}
			acked[ack.Sequence] = data
		}
	}()
	startOnCluster(t, cluster, WithReplicas(3))
	close(raised)
	<-done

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
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the R1 bucket: %v", err)
	}

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(3))
			if err != nil {
				errs[i] = err
				return
			}
			defer client.Close()
			_, errs[i] = EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
		}()
	}
	wg.Wait()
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

	client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(5))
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
// it.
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
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	testnats.AwaitSettledStream(t, js, Stream)
	testnats.AwaitSettledStream(t, js, "KV_"+bucket)

	stopped := stopAFollower(t, cluster)
	js = cluster.JetStream(t)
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
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: made, Storage: nats.FileStorage, Replicas: 3}); err != nil {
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
	client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(3))
	if err != nil {
		t.Fatalf("start at three copies with %s, a follower in the JetStream meta group, stopped: %v", cluster.Name(stopped), err)
	}
	t.Cleanup(client.Close)
	js := cluster.JetStream(t)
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
	js = cluster.JetStream(t)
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
	client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(5))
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
			_, uri := testnats.StartConfig(t, boundedStoreConfig, []string{"-js"}, true)
			if row.deploy {
				client, err := ConnectOwningStream([]string{uri})
				if err != nil {
					t.Fatalf("deploy the stream: %v", err)
				}
				client.Close()
			}
			client, err := ConnectOwningStream([]string{uri}, row.options...)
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

||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// A raise while a publisher sends loses nothing the stream acknowledged: every publish is either
// acknowledged and then stored at its sequence, or answered with an error.
func TestRaisingTheStreamWhileAPublisherSendsKeepsEveryAcknowledgedMessage(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))

	acked := map[uint64]string{}
	var failed int
	raised := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		after := 0
		for i := 0; after < 50; i++ {
			select {
			case <-raised:
				after++
			default:
			}
			data := fmt.Sprintf("message %d", i)
			ack, err := js.Publish("notifications.agent.publisher", []byte(data), nats.MsgId(data))
			if err != nil {
				failed++
				continue
			}
			acked[ack.Sequence] = data
		}
	}()
	startOnCluster(t, cluster, WithReplicas(3))
	close(raised)
	<-done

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
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the R1 bucket: %v", err)
	}

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(3))
			if err != nil {
				errs[i] = err
				return
			}
			defer client.Close()
			_, errs[i] = EnsureKeyValue(t.Context(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
		}()
	}
	wg.Wait()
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

	client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(5))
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
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	testnats.AwaitSettledStream(t, js, Stream)
	testnats.AwaitSettledStream(t, js, "KV_"+bucket)

	stopped := stopAFollower(t, cluster)
	js = cluster.JetStream(t)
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
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), js, &nats.KeyValueConfig{Bucket: made, Storage: nats.FileStorage, Replicas: 3}); err != nil {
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
	client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(3))
	if err != nil {
		t.Fatalf("start at three copies with %s, a follower in the JetStream meta group, stopped: %v", cluster.Name(stopped), err)
	}
	t.Cleanup(client.Close)
	js := cluster.JetStream(t)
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
	js = cluster.JetStream(t)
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
	client, err := ConnectOwningStream(cluster.URLs(), WithReplicas(5))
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
			_, uri := testnats.StartConfig(t, boundedStoreConfig, []string{"-js"}, true)
			if row.deploy {
				client, err := ConnectOwningStream([]string{uri})
				if err != nil {
					t.Fatalf("deploy the stream: %v", err)
				}
				client.Close()
			}
			client, err := ConnectOwningStream([]string{uri}, row.options...)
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

=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
		{"a stream with no cap, which the server answers as -1, on 2.15.1", -1, "2.15.1", streamMaxConsumers},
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	return conn, js
}
