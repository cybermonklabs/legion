package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const createdBucketSendWait = 2 * time.Second

// If this test fails because it is brittle, delete it.
func TestEnsureKeyValueCreatesAThreeCopyBucketWhoseFirstElectionIsSlow(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(createdBucketSendWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "envoy_create_test"
	kv, err := EnsureKeyValue(t.Context(), conn, deadlineHandles(t, conn, js), &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("ensure a three-copy bucket: %v", err)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("put into the bucket the start created: %v", err)
	}
	if copies := testnats.Copies(testnats.AwaitSettledStream(t, cluster.JetStream(t), "KV_"+bucket).Cluster); copies != 3 {
		t.Fatalf("bucket stream has %d copies, want 3", copies)
	}
}

func hasLeader(t *testing.T, ctx context.Context, js nats.JetStreamContext, stream string) bool {
	t.Helper()
	info := rowRead(t, ctx, js, stream)
	return info.Cluster != nil && info.Cluster.Leader != ""
}

func raiseAsAnotherProgram(t *testing.T, ctx context.Context, js nats.JetStreamContext, bucket string) {
	t.Helper()
	info, err := readBucketStream(ctx, slog.Default(), js, bucket, sendUnwrapped)
	if err != nil {
		t.Fatalf("another program's read of %s: %v", bucket, err)
	}
	if _, err := raiseStream(ctx, slog.Default(), plainCalls{js}, info, 3); err != nil {
		t.Fatalf("another program's raise: %v", err)
	}
}

func rowRead(t *testing.T, ctx context.Context, js nats.JetStreamContext, stream string) *nats.StreamInfo {
	t.Helper()
	for {
		ask, cancel := context.WithTimeout(ctx, RequestTimeout)
		info, err := js.StreamInfo(stream, nats.Context(ask))
		cancel()
		switch {
		case err == nil:
			return info
		case !unanswered(err) || ctx.Err() != nil:
			t.Fatalf("read %s: %v", stream, err)
		default:
			t.Logf("read %s drew no answer (%v); reading it again", stream, err)
		}
	}
}

func TestAWaitForTheLeaderEndsOnlyOnceTheLeaderTakesWrites(t *testing.T) {
	t.Parallel()
	for _, step := range []streamStep{afterCreate, afterRaise, afterOpen} {
		reads := &scriptedReads{script: []string{"unserved", "unserved"}}
		if err := awaitStreamLeader(t.Context(), slog.New(slog.DiscardHandler), reads, step, "KV_envoy_unserved_test"); err != nil {
			t.Fatalf("after %s: the wait = %v, want nil once the leader serves", step, err)
		}
		if got := reads.reads.Load(); got != 3 {
			t.Fatalf("after %s: the wait read the stream %d times, want 3: it ended on a read whose leader took no write yet", step, got)
		}
	}
	unserved := servingStreamInfo("KV_envoy_unserved_test")
	unserved.Cluster.LeaderSince = nil
	if !leaderless(unserved) {
		t.Fatal("a start reads a stream whose named leader takes no write yet as led: its first write would draw no answer")
	}
	unserved.Cluster.Replicas = []*nats.PeerInfo{{Name: "n2", Current: true}, {Name: "n3", Current: true}}
	if got, want := copiesBehind(unserved, 3), leaderNotServing(unserved); want == "" || got != want {
		t.Fatalf("a raised bucket's wait reads three current copies under a leader that takes no write yet as %q, want %q", got, want)
	}
	since := time.Now()
	served := *unserved
	served.Cluster = &nats.ClusterInfo{Leader: "n1", LeaderSince: &since, Replicas: unserved.Cluster.Replicas}
	if got := copiesBehind(&served, 3); got != "" {
		t.Fatalf("the same three current copies under a leader that takes writes read as %q, want current", got)
	}
	unserved.Cluster.Replicas = nil
	unserved.Config.Replicas = 1
	if short := leaderNotServing(unserved); short != "" {
		t.Fatalf("a one-copy stream named with its member reads as %q, want serving: a wait on it would last to the hang guard", short)
	}
}

func TestAStartThatFindsAJustRaisedBucketAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_found_raised_test"
	wait := rowWait(t)
	if _, err := EnsureKeyValue(wait, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	raiseAsAnotherProgram(t, wait, js, bucket)
	startJS := deadlineHandles(t, conn, js)
	kv, err := EnsureKeyValue(wait, conn, startJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("a start that finds the raised bucket: %v", err)
	}
	if !hasLeader(t, wait, js, "KV_"+bucket) {
		t.Fatal("the start answered while the raised bucket's stream had no leader")
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("the first put after the start: %v", err)
	}
}

func TestAStartAtOneCopyThatFindsAJustRaisedBucketAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_found_raised_one_copy_test"
	wait := rowWait(t)
	if _, err := EnsureKeyValue(wait, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	raiseAsAnotherProgram(t, wait, js, bucket)
	startJS := deadlineHandles(t, conn, js)
	kv, err := EnsureKeyValue(wait, conn, startJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("a start at one copy that finds the raised bucket: %v", err)
	}
	if !hasLeader(t, wait, js, "KV_"+bucket) {
		t.Fatal("the start at one copy answered while the raised bucket's stream had no leader")
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("the first put after the start: %v", err)
	}
}

type missingOnceJetStream struct {
	nats.JetStreamContext
	looked bool
}

func (js *missingOnceJetStream) KeyValue(bucket string) (nats.KeyValue, error) {
	if !js.looked {
		js.looked = true
		return nil, nats.ErrBucketNotFound
	}
	return js.JetStreamContext.KeyValue(bucket)
}

func TestAStartAtOneCopyWhoseCreateMeetsAnotherStartsCreateAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_created_elsewhere_test"
	wait := rowWait(t)
	other, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the other start's JetStream: %v", err)
	}
	creates, err := conn.SubscribeSync("$JS.API.STREAM.CREATE.KV_" + bucket)
	if err != nil {
		t.Fatalf("listen for the other start's create: %v", err)
	}
	t.Cleanup(func() { _ = creates.Unsubscribe() })
	if err := conn.FlushWithContext(wait); err != nil {
		t.Fatalf("flush the listener: %v", err)
	}
	var abandon context.CancelFunc
	var abandoned chan error
	send := func() {
		createCtx, cancel := context.WithCancel(t.Context())
		abandon, abandoned = cancel, make(chan error, 1)
		go func(ended chan<- error) {
			_, err := other.CreateKeyValue(createCtx, jetstream.KeyValueConfig{Bucket: bucket, Storage: jetstream.FileStorage, Replicas: 3})
			ended <- err
		}(abandoned)
	}
	send()
	type createTries struct {
		Tries   int
		LastErr error
	}
	read := createTries{Tries: 1}
	testwait.Until(t, "the other start's create to go out, without which this row holds nothing (the last read is how many tries were made and the last ended one's error)", func() (createTries, bool) {
		_, err := creates.NextMsg(testwait.Poll)
		if err == nil {
			return read, true
		}
		if !errors.Is(err, nats.ErrTimeout) {
			t.Fatalf("read the other start's create: %v", err)
		}
		select {
		case ended := <-abandoned:
			read.LastErr = ended
			abandon()
			send()
			read.Tries++
		default:
		}
		return read, false
	})
	abandon()
	<-abandoned
	testwait.Until(t, "the meta leader to list the other start's stream (the last read is the streams it listed)", func() ([]string, bool) {
		var listed []string
		for name := range js.StreamNames() {
			listed = append(listed, name)
		}
		return listed, slices.Contains(listed, "KV_"+bucket)
	})
	startJS := deadlineHandles(t, conn, js)
	kv, err := EnsureKeyValue(wait, conn, &missingOnceJetStream{JetStreamContext: startJS}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("a start at one copy whose create met another start's: %v", err)
	}
	info := rowRead(t, wait, js, "KV_"+bucket)
	if info.Config.Replicas != 3 {
		t.Fatalf("the bucket's stream has %d copies, want the other start's 3: this start's create made the bucket, so this row holds nothing", info.Config.Replicas)
	}
	if info.Cluster == nil || info.Cluster.Leader == "" {
		t.Fatal("the start at one copy answered while the other start's stream had no leader")
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("the first put after the start: %v", err)
	}
}

func TestAStartThatFindsAJustRaisedStreamAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	wait := rowWait(t)
	startOnCluster(t, cluster, WithReplicas(1)).Close()
	if _, err := raiseStream(wait, slog.Default(), plainCalls{js}, rowRead(t, wait, js, Stream), 3); err != nil {
		t.Fatalf("another program's raise: %v", err)
	}
	client := startOnCluster(t, cluster, WithReplicas(3))
	if !hasLeader(t, wait, js, Stream) {
		t.Fatal("the start answered while the raised stream had no leader")
	}
	if err := client.Publish(contracts.Envelope{
		EventID: "event-found-raised", Source: "dispatch",
		Topic: "notifications.agent.ses_found_raised", DedupeKey: "dispatch.event.found_raised",
	}); err != nil {
		t.Fatalf("the first publish after the start: %v", err)
	}
}

type earlyAnswerJetStream struct {
	nats.JetStreamContext
	wait             context.Context
	creates          *nats.Subscription
	sent             int
	first            []byte
	answeredNoLeader bool
}

func (js *earlyAnswerJetStream) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.sent++; js.sent > 1 {
		info, err := js.JetStreamContext.AddStream(cfg, opts...)
		if err == nil && (info.Cluster == nil || info.Cluster.Leader == "") {
			js.answeredNoLeader = true
		}
		return info, err
	}
	cut, cancel := context.WithCancel(js.wait)
	go func() {
		defer cancel()
		if seen, err := js.creates.NextMsgWithContext(js.wait); err == nil {
			js.first = seen.Data
		}
	}()
	_, _ = js.JetStreamContext.AddStream(cfg, append(slices.Clone(opts), nats.Context(cut))...)
	<-cut.Done()
	return nil, context.DeadlineExceeded
}

type scriptedCreate struct {
	nats.JetStreamContext
	mu      sync.Mutex
	creates [][]byte
	config  nats.StreamConfig
	after   int
}

func (s *scriptedCreate) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.creates) < 2 {
		return nil, nats.ErrStreamNotFound
	}
	s.after++
	info := servingStreamInfo(stream)
	info.Config = s.config
	if s.after == 1 {
		info.Cluster.Leader, info.Cluster.LeaderSince = "", nil
	}
	return info, nil
}

func (s *scriptedCreate) AddStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	s.creates = append(s.creates, sent)
	s.config = *cfg
	if len(s.creates) == 1 {
		return nil, context.DeadlineExceeded
	}
	return &nats.StreamInfo{Config: *cfg, Cluster: &nats.ClusterInfo{}}, nil
}

func TestAStartWhoseCreateIsAnsweredWithNoLeaderReadsTheStreamUntilItHasOne(t *testing.T) {
	t.Parallel()
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	script := &scriptedCreate{}
	if _, err := ensureStreamWithConfig(rowWait(t), slog.Default(), plainCalls{script}, heldNoConsumer, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start whose create was answered with no leader: %v", err)
	}
	script.mu.Lock()
	defer script.mu.Unlock()
	if len(script.creates) != 2 || !bytes.Equal(script.creates[0], script.creates[1]) {
		t.Fatalf("the start sent %d creates, %q; want the lost one and an equal one again", len(script.creates), script.creates)
	}
	if script.after < 2 {
		t.Fatalf("the start read the stream %d times after the create was answered with no leader, want at least 2: the read that found no leader and the one that found it", script.after)
	}
}

type copiesAtEachRead struct {
	nats.JetStreamContext
	mu       sync.Mutex
	config   nats.StreamConfig
	copies   []int
	loseSend bool
	raised   bool
	waits    int
}

func (s *copiesAtEachRead) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.copies) > 0 {
		s.config.Replicas, s.copies = s.copies[0], s.copies[1:]
	}
	info := servingStreamInfo(stream)
	info.Config = s.config
	if s.raised {
		s.waits++
		if s.waits == 1 {
			info.Cluster.Leader, info.Cluster.LeaderSince = "", nil
		}
	}
	return info, nil
}

func (s *copiesAtEachRead) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.config = *cfg
	if s.loseSend {
		s.loseSend = false
		s.config.MaxAge = time.Minute
		return nil, nats.ErrTimeout
	}
	s.raised = true
	return &nats.StreamInfo{Config: s.config}, nil
}

func TestAStartWaitsForTheLeaderOfCopiesRaisedSinceAnyOfItsReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		copies   []int
		loseSend bool
	}{
		{name: "lowered since the start's read, and raised by its update", copies: []int{3, 1}},
		{name: "raised by another start since the start's read", copies: []int{1, 3}},
		{name: "raised by its update that drew no answer, and another setting changed since", copies: []int{3, 1}, loseSend: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
			script := &copiesAtEachRead{config: cfg, copies: row.copies, loseSend: row.loseSend}
			script.config.MaxAge = time.Minute
			if _, err := ensureStreamWithConfig(rowWait(t), slog.Default(), plainCalls{script}, heldNoConsumer, &cfg, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("a start that updates the stream: %v", err)
			}
			script.mu.Lock()
			defer script.mu.Unlock()
			if script.config.Replicas != 3 || script.config.MaxAge != cfg.MaxAge {
				t.Fatalf("the start left %d copies and the age %s, want 3 and %s", script.config.Replicas, script.config.MaxAge, cfg.MaxAge)
			}
			if script.waits != 2 {
				t.Fatalf("after its update the start read the stream %d times, want 2: the read that found no leader and the one that found it", script.waits)
			}
		})
	}
}

func TestAReconnectRunThatFindsTheStreamWithNoLeaderRunsTheHooksAfterIt(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 5)
	desired := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	deployed := desired
	deployed.Metadata = stampGeneration(map[string]string{StreamIDMetadataKey: "deployed-leaderless-stream"})
	cluster.CreateStream(t, deployed)
	held := testnats.HoldStreamWithoutLeader(t, cluster, Stream, RequestTimeout)
	if !leaderless(held.Info) {
		t.Fatalf("the surviving copy reported a serving leader: %+v", held.Info.Cluster)
	}

	client := connectForStreamRead(t, cluster.Servers[held.Kept].URL(), WithReplicas(3))
	client.streamConfig = &desired
	client.AddReconnectHook(client.ensureStreamOn)
	var after atomic.Bool
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		after.Store(true)
		return nil
	})

	conn := client.Conn
	var err error
	testwait.Returns(t, "the run of the reconnect hooks to end", func() {
		client.rewatchMu.Lock()
		defer client.rewatchMu.Unlock()
		events, _ := HookCoverage(client)
		err = client.runReconnectHooks(conn, events)
	})
	if err != nil || !after.Load() {
		t.Fatalf("a run that found the stream with no leader = %v, the hook after the ensure ran: %t; want nil and the hook run", err, after.Load())
	}
}
