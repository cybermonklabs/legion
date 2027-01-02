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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testStreamMaxBytes = 8 << 20

func startClusterJetStream(t *testing.T) (*testnats.Cluster, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	return cluster, cluster.JetStream(t)
}

func clusterConn(t *testing.T, cluster *testnats.Cluster) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	return conn
}

func startOnCluster(t *testing.T, cluster *testnats.Cluster, options ...ConnectOption) *Client {
	t.Helper()
	client, err := ConnectOwningStream(cluster.URLs(), options...)
	if err != nil {
		t.Fatalf("start with %d options: %v", len(options), err)
	}
	t.Cleanup(client.Close)
	return client
}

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

func awaitKeptValue(t *testing.T, kv KeyValue, key, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("get %s after the raise to answer %q", key, want), func() (string, bool) {
		entry, err := kv.Get(key)
		return fmt.Sprintf("%v, %v", entry, err), err == nil && string(entry.Value()) == want
	})
}

func TestAReconcileOnTheClusterKeepsTheCopiesTheByteLimitTheIDAndTheLimitsItDoesNotOwn(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	cluster.CreateStream(t, nats.StreamConfig{
		Name: "reconcile_fixture", Subjects: []string{"test.reconcile.fixture"}, Storage: nats.FileStorage,
	})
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
				deployed := deployedClusterStream(drift.change)
				cluster.CreateStream(t, deployed)
				t.Cleanup(func() {
					if err := js.DeleteStream(Stream); err != nil {
						t.Errorf("delete the stream before the next reconcile case: %v", err)
					}
				})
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

func TestAStartRaisesAnR1StreamToThreeCopiesKeepingItsMessagesAndMovingItsConsumers(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	deployed := parseConnectOptions([]ConnectOption{WithReplicas(1)}).streamConfig()
	deployed.Metadata = stampGeneration(map[string]string{StreamIDMetadataKey: "deployed-r1-stream"})
	cluster.CreateStream(t, deployed)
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

func TestEnsureKeyValueRaisesAnR1BucketToThreeCopiesChangingNothingElse(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	conn := clusterConn(t, cluster)
	const bucket = "envoy_raise_test"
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

	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, TTL: 7 * 24 * time.Hour, Storage: nats.FileStorage, Replicas: 3})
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
	if err := js.DeleteStream("KV_"+bucket, nats.Context(testnats.Context(t))); err != nil {
		t.Fatalf("delete the test bucket before stopping the cluster: %v", err)
	}
}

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
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), plainCalls{counting}, heldNoConsumer, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("start setting %d: %v", testStreamMaxBytes, err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a start setting a smaller limit wrote %v, want nothing", writes)
	}
	if got := testnats.AwaitSettledStream(t, js, Stream).Config.MaxBytes; got != 2*testStreamMaxBytes {
		t.Fatalf("stream byte limit = %d after a start setting %d, want the deployed %d", got, testStreamMaxBytes, 2*testStreamMaxBytes)
	}
}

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

func TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithStreamMaxBytes(limit))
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

func TestARefusedRaiseNamesTheReplicaSetting(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))
	const bucket = "envoy_refused_test"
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

func stopAFollower(t *testing.T, cluster *testnats.Cluster) int {
	t.Helper()
	cluster.AwaitReady(t)
	stopped := (metaLeader(t, cluster) + 1) % len(cluster.Servers)
	cluster.Servers[stopped].Stop(t)
	cluster.AwaitReady(t)
	return stopped
}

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
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), plainCalls{counting}, heldNoConsumer, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure the stream with one server stopped: %v", err)
	}
	if _, err := EnsureKeyValue(t.Context(), clusterConn(t, cluster), counting, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("ensure the bucket with one server stopped: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a start with one server stopped wrote %v, want nothing", writes)
	}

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

func TestARefusedStreamNamesTheSettingsItCarried(t *testing.T) {
	t.Parallel()
	const tooLarge = int64(1) << 60
	for _, row := range []struct {
		name    string
		deploy  bool
		options []ConnectOption
		want    string
		code    nats.ErrorCode
		unnamed string
	}{
		{name: "a create at three copies", options: []ConnectOption{WithReplicas(3)}, want: ReplicasEnvVar + "=3: "},
		{name: "a create with a byte limit the server cannot reserve", options: []ConnectOption{WithStreamMaxBytes(tooLarge)}, want: fmt.Sprintf("%s=%d: ", StreamMaxBytesEnvVar, tooLarge)},
		{
			name:    "a create with both, whose byte limit one server judges first (10047)",
			options: []ConnectOption{WithReplicas(3), WithStreamMaxBytes(tooLarge)},
			want:    fmt.Sprintf("%s=%d: ", StreamMaxBytesEnvVar, tooLarge),
			code:    jsStorageResourcesExceeded,
			unnamed: ReplicasEnvVar,
		},
		{name: "an update to a byte limit the server cannot reserve", deploy: true, options: []ConnectOption{WithStreamMaxBytes(tooLarge)}, want: fmt.Sprintf("%s=%d: ", StreamMaxBytesEnvVar, tooLarge)},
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
			if row.code != 0 && apiErr.ErrorCode != row.code {
				t.Fatalf("start error = %q under code %d, want the server's code %d", err, apiErr.ErrorCode, row.code)
			}
			if row.unnamed != "" && strings.Contains(err.Error(), row.unnamed) {
				t.Fatalf("start error = %q, want it not to name %s: the server judged only the byte limit", err, row.unnamed)
			}
		})
	}
}

const boundedFileStore = 1 << 30

var boundedStoreConfig = fmt.Sprintf("jetstream {\n  max_file_store: %d\n  max_memory_store: %d\n}\n", boundedFileStore, 64<<20)

func TestASecondStartOnASingleServerWritesNothing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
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
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), plainCalls{counting}, consumerNamesOn(client, client.Conn), &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if _, err := EnsureKeyValue(t.Context(), client.Conn, counting, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("second open of the bucket: %v", err)
	}
	if writes := counting.written(); len(writes) != 0 {
		t.Fatalf("a second start wrote %v, want nothing", writes)
	}
}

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

// If this test fails because it is brittle, delete it.
func TestARefusedUpdateNamesTheConsumerCapAndTheServerThatTakesItOnlyForTheServersOwnRefusal(t *testing.T) {
	t.Parallel()
	serversRefusal := &nats.APIError{Code: 500, ErrorCode: nats.JSStreamInvalidConfig, Description: maxConsumersRefusal}
	uncapped := &nats.StreamConfig{Name: Stream, MaxConsumers: -1}
	capped := &nats.StreamConfig{Name: Stream, MaxConsumers: streamMaxConsumers}
	namedCap := fmt.Sprintf("max_consumers %d", streamMaxConsumers)
	oneCopy := &nats.StreamConfig{Name: "KV_envoy_refused", Replicas: 1}
	raised := &nats.StreamConfig{Name: "KV_envoy_refused", Replicas: 3}
	bytesOnly := &nats.StreamConfig{Name: "KV_envoy_refused", Replicas: 1, MaxBytes: testStreamMaxBytes}
	both := &nats.StreamConfig{Name: "KV_envoy_refused", Replicas: 3, MaxBytes: testStreamMaxBytes}
	namedReplicas := ReplicasEnvVar + "=3"
	namedBytes := fmt.Sprintf("%s=%d", StreamMaxBytesEnvVar, testStreamMaxBytes)
	neither := []string{ReplicasEnvVar, StreamMaxBytesEnvVar}
	answer := func(code int, errorCode nats.ErrorCode, description string) *nats.APIError {
		return &nats.APIError{Code: code, ErrorCode: errorCode, Description: description}
	}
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
			name:     "the server's own refusal wrapped on its way out names the cap and the server that takes it",
			refusal:  fmt.Errorf("reconcile %s: %w", Stream, serversRefusal),
			deployed: uncapped,
			request:  capped,
			names:    []string{namedCap, streamMaxConsumersFloor, serversRefusal.Error()},
		},
		{
			name:     "a request that went unanswered names no setting",
			refusal:  nats.ErrTimeout,
			deployed: uncapped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
		{
			name:     "a refusal that is no API answer names no setting",
			refusal:  errors.New("nats: insufficient resources"),
			deployed: uncapped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
		{
			name:     "a refusal of the storage type under the invalid-configuration code names no setting",
			refusal:  answer(500, nats.JSStreamInvalidConfig, "stream configuration update can not change storage type"),
			deployed: uncapped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
		{
			name:     "the cap refusal's words from something that is no API answer name no setting",
			refusal:  errors.New("nats: " + maxConsumersRefusal),
			deployed: uncapped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
		{
			name:     "the cap refusal's words in an answer under another code name no setting",
			refusal:  answer(500, nats.JSErrCodeInsufficientResourcesErr, maxConsumersRefusal),
			deployed: uncapped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
		{
			name:     "a refusal of an update that changes no cap is returned as it is",
			refusal:  serversRefusal,
			deployed: capped,
			request:  capped,
			unnamed:  []string{"max_consumers", streamMaxConsumersFloor},
		},
		{
			name:     "nats.go's refusal of a replicas change while it reconnects names no setting",
			refusal:  reconnectingSend{refusal: nats.ErrConnectionReconnecting},
			deployed: oneCopy,
			request:  raised,
			unnamed:  []string{ReplicasEnvVar},
		},
		{name: "no responders names no setting", refusal: nats.ErrNoResponders, deployed: oneCopy, request: both, unnamed: neither},
		{name: "a closed connection names no setting", refusal: nats.ErrConnectionClosed, deployed: oneCopy, request: both, unnamed: neither},
		{name: "a grant refusal names no setting", refusal: grantRefusalOf(updateSubject("envoy_refused")), deployed: oneCopy, request: both, unnamed: neither},
		{name: "JetStream unavailable (10008) names no setting", refusal: answer(503, 10008, "JetStream system temporarily unavailable"), deployed: oneCopy, request: both, unnamed: neither},
		{name: "the stream not found (10059) names no setting", refusal: answer(404, nats.JSErrCodeStreamNotFound, "stream not found"), deployed: oneCopy, request: both, unnamed: neither},
		{name: "a subject overlap (10065) names no setting", refusal: answer(400, jsStreamSubjectOverlap, "subjects overlap with an existing stream"), deployed: oneCopy, request: both, unnamed: neither},
		{
			name:     "an unlisted write error joined to a re-read's replicas answer names no setting",
			refusal:  fmt.Errorf("%w, and the read after it: %w", nats.ErrNoResponders, answer(500, 10074, "replicas > 1 not supported in non-clustered mode")),
			deployed: oneCopy,
			request:  both,
			unnamed:  neither,
		},
		{
			name:     "a replicas refusal (10074) names the replica count and not the byte limit",
			refusal:  answer(500, 10074, "replicas > 1 not supported in non-clustered mode"),
			deployed: oneCopy,
			request:  both,
			names:    []string{namedReplicas},
			unnamed:  []string{StreamMaxBytesEnvVar},
		},
		{
			name:     "a storage refusal (10047) names the byte limit and not the replica count",
			refusal:  answer(500, 10047, "insufficient storage resources available"),
			deployed: oneCopy,
			request:  both,
			names:    []string{namedBytes},
			unnamed:  []string{ReplicasEnvVar},
		},
		{name: "the HA-asset quota's insufficient resources (10023) names no setting", refusal: answer(500, nats.JSErrCodeInsufficientResourcesErr, "insufficient resources"), deployed: oneCopy, request: both, unnamed: neither},
		{
			name:     "a placement short of peers (10005) names the replica count and not the byte limit",
			refusal:  answer(500, 10005, "no suitable peers for placement"),
			deployed: oneCopy,
			request:  both,
			names:    []string{namedReplicas},
			unnamed:  []string{StreamMaxBytesEnvVar},
		},
		{
			name:     "a placement short of storage (10005) names the byte limit and not the replica count",
			refusal:  answer(500, 10005, "no suitable peers for placement, insufficient storage"),
			deployed: oneCopy,
			request:  both,
			names:    []string{namedBytes},
			unnamed:  []string{ReplicasEnvVar},
		},
		{name: "a placement refused for an offline peer (10005) names no setting", refusal: answer(500, 10005, "no suitable peers for placement, peer offline"), deployed: oneCopy, request: both, unnamed: neither},
		{
			name:     "a placement whose unmatched tags hold the words insufficient storage (10005) names no setting",
			refusal:  answer(500, 10005, "no suitable peers for placement, tags not matched ['insufficient storage']"),
			deployed: oneCopy,
			request:  both,
			unnamed:  neither,
		},
		{
			name:     "a placement whose excluded tags hold the words insufficient storage (10005) names no setting",
			refusal:  answer(500, 10005, "no suitable peers for placement, tags excluded ['insufficient storage']"),
			deployed: oneCopy,
			request:  both,
			unnamed:  neither,
		},
		{name: "a replicas refusal (10061) names the replica count it refused", refusal: answer(500, 10061, "Replicas configuration can not be updated"), deployed: oneCopy, request: raised, names: []string{namedReplicas}},
		{name: "a byte limit refusal (10122) names the byte limit it refused", refusal: answer(400, 10122, "stream max bytes exceeds account limit max stream bytes"), deployed: oneCopy, request: bytesOnly, names: []string{namedBytes}},
		{name: "a memory refusal (10028) names the byte limit it refused", refusal: answer(500, 10028, "insufficient memory resources available"), deployed: oneCopy, request: bytesOnly, names: []string{namedBytes}},
		{name: "an invalid configuration that names the replicas (10052) names the replica count", refusal: answer(500, nats.JSStreamInvalidConfig, "maximum replicas is 1"), deployed: oneCopy, request: both, names: []string{namedReplicas}, unnamed: []string{StreamMaxBytesEnvVar}},
		{
			name:     "an invalid configuration that names the message TTL flag (10052) names that flag",
			refusal:  answer(500, nats.JSStreamInvalidConfig, "counter stream cannot use message TTLs"),
			deployed: &nats.StreamConfig{Name: Stream, Replicas: 1},
			request:  &nats.StreamConfig{Name: Stream, Replicas: 3, AllowMsgTTL: true},
			names:    []string{NotificationsAllowMsgTTLEnvVar + "=true"},
			unnamed:  []string{ReplicasEnvVar},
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

// ClusterStateAnswer reads the server's answer by its JetStream code, through either package's
// APIError and through any wrapping, and never by its text: an answer the cluster's state gives is
// one, an answer about the request is not, and an error that only reads like the cluster's answer
// is not either. A start that took a refused request for the cluster's state would retry a
// configuration that never succeeds, and one that missed it would crash-loop through a rolling
// restart of the hub.
func TestClusterStateAnswerReadsTheCodeOfEitherPackagesAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		code int
		ok   bool
	}{
		{"legacy no peers, wrapped", fmt.Errorf("raise KV_x: %w", &nats.APIError{Code: 500, ErrorCode: 10005, Description: "no suitable peers for placement"}), 10005, true},
		{"legacy insufficient resources", &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeInsufficientResourcesErr}, int(nats.JSErrCodeInsufficientResourcesErr), true},
		{"legacy not available", &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotAvailable}, int(nats.JSErrCodeJetStreamNotAvailable), true},
		{"legacy not leader", &nats.APIError{Code: 500, ErrorCode: 10009}, 10009, true},
		{"jetstream replicas not supported, wrapped", fmt.Errorf("open bucket: %w", &jetstream.APIError{Code: 500, ErrorCode: 10074}), 10074, true},
		{"jetstream no peers", &jetstream.APIError{Code: 500, ErrorCode: 10005}, 10005, true},
		{"legacy stream name in use", &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamNameInUse}, 0, false},
		{"jetstream bad request", &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeBadRequest}, 0, false},
		{"the text alone", errors.New("nats: no suitable peers for placement"), 0, false},
		{"no answer", nats.ErrTimeout, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, ok := ClusterStateAnswer(row.err)
			if code != row.code || ok != row.ok {
				t.Fatalf("ClusterStateAnswer(%v) = (%d, %t), want (%d, %t)", row.err, code, ok, row.code, row.ok)
			}
		})
	}
}
