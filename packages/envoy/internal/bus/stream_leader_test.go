// A start that finds a stream of more than one copy the provisioning step created or raised a
// moment ago answers once the stream has a leader that takes writes, on in-process three-server
// clusters (testnats.StartCluster).

package bus

import (
	"context"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// hasLeader reads stream within ctx and reports whether it names a leader then: the fact a start
// that answered must leave behind, read from one answer so that the row does not itself wait for
// it (rowRead). It reads the name alone, not whether that leader takes a write yet
// (LeaderNotServing): a read a member other than the leader answers names the leader with no
// LeaderSince, so one read cannot tell, and each row's write after it is what shows the leader
// serves.
func hasLeader(t *testing.T, ctx context.Context, js nats.JetStreamContext, stream string) bool {
	t.Helper()
	info := rowRead(t, ctx, js, stream)
	return info.Cluster != nil && info.Cluster.Leader != ""
}

// raiseAsAnotherProgram raises bucket to three copies as the provisioning step does: one read of
// its stream (rowRead), then one update of it at three copies, both within ctx, the row's deadline.
// The update is answered at once, by the member that held the one copy, while the new group has
// no leader yet.
func raiseAsAnotherProgram(t *testing.T, ctx context.Context, js nats.JetStreamContext, bucket string) {
	t.Helper()
	raised := rowRead(t, ctx, js, "KV_"+bucket).Config
	raised.Replicas = 3
	if _, err := js.UpdateStream(&raised, nats.Context(ctx)); err != nil {
		t.Fatalf("the provisioning step's raise of %s: %v", bucket, err)
	}
}

// rowRead reads stream until a read is answered. Each read takes a context of its own, cut to
// RequestTimeout and to ctx, the row's deadline, and ends with it, so a read the server leaves
// unanswered (a member answers some reads with nothing at all, sentAgain) ends before the next is
// sent, and is logged. An answer that is an error, or the end of ctx, fails the row.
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

// A start's wait for a stream's leader does not end on a read that names the new leader before that
// leader takes a write: nats-server names it from its election on and stores a write only once it
// has applied its first entry as leader, which a read reports as Cluster.LeaderSince
// (LeaderNotServing). A start that ended its wait on the name handed its caller a stream that
// dropped the first publish with no answer. Here the first two reads name n1 with no LeaderSince,
// and the wait must read until the third, which carries it. So must a start's check of a stream it
// finds (leaderless).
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
	// A stream of one copy has no Raft node and reports no LeaderSince: its named member serves.
	unserved.Config.Replicas = 1
	if short := LeaderNotServing(unserved); short != "" {
		t.Fatalf("a one-copy stream named with its member reads as %q, want serving: a wait on it would last to the hang guard", short)
	}
}

// A start that finds a bucket the provisioning step raised a moment ago, whose new group has not
// elected its leader yet, waits for that leader before it answers (OpenKeyValueAtStart). The raise
// was answered at once, with the stream leaderless, so a start that took the stream as it found it
// handed its caller a bucket whose first put drew no answer.
func TestAStartThatFindsAJustRaisedBucketAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_found_raised_test"
	wait := rowWait(t)
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if _, err := OpenKeyValueAtStart(wait, conn, js, bucket); err != nil {
		t.Fatalf("open the one-copy bucket: %v", err)
	}
	raiseAsAnotherProgram(t, wait, js, bucket)
	kv, err := OpenKeyValueAtStart(wait, conn, js, bucket)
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517

// A start configured with one copy that finds a bucket another program, configured with three,
// raised a moment ago waits for that leader too: programs with different ENVOY_NATS_REPLICAS run
// side by side while a deployment raises the setting, and the start at one copy raises nothing,
// so the read of the stream it makes is for the leader alone.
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
	kv, err := EnsureKeyValue(wait, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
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

// missingOnceJetStream answers the first KeyValue lookup "bucket not found", as a start's lookup
// is answered when it lands just before another start's create: the start then sends its own
// create and draws "stream name already in use".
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

// A start at one copy whose create meets a bucket another start, configured with three, created
// a moment before waits for that stream's leader: the other start's count is not this one's, and
// its create may have been answered before its stream's first election ended. The other start's
// create is abandoned the moment a listener on its subject sees it go out, so it lands with its
// answer lost; the cut is made on the create itself, so the account read nats.go makes before it
// is answered first. That read waits nats.go's own 5 s, which a loaded machine can outlast, ending
// the try with no create sent, so a try that ends before its create is seen is made again.
//
// A create that has gone out has not landed. The meta leader hands each JetStream API request to
// one of a pool of GOMAXPROCS workers (nats-server v2.15.1 server/jetstream_api.go:1029 and
// :1111), so this start's create, sent after the other's, can take the meta leader's lock first
// (jetstream_cluster.go:11045) and make the bucket at one copy; the other's is then answered
// "stream name already in use with a different configuration". So the row waits until the meta
// leader lists the other start's stream, which it reads from the same assignments the create
// checks (jetstream_api.go:1828 and jetstream_cluster.go:11053), before this start looks for the
// bucket.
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
	// The reading is how many tries were made and how the last one that ended ended, so a try
	// that always fails before its create goes out names its error when the wait gives up.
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
	kv, err := EnsureKeyValue(wait, conn, &missingOnceJetStream{JetStreamContext: js}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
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

// A start that finds the notification stream another program raised a moment ago waits for its
// leader too, for the same reason: the raise was answered at once, and a publish sent while the
// stream has no leader draws no answer.
func TestAStartThatFindsAJustRaisedStreamAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	wait := rowWait(t)
	startOnCluster(t, cluster, WithReplicas(1)).Close()
	// Another program's raise, made as a start makes one (raiseStream), so an update the server
	// leaves unanswered is read again rather than taken for a refusal.
	if _, err := raiseStream(wait, slog.Default(), js, rowRead(t, wait, js, Stream), 3); err != nil {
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

// earlyAnswerJetStream loses the answer to a start's first create of the stream. That send goes
// out under a context the row ends the moment creates, a listener on the same connection, sees the
// create reach the server, and it answers context.DeadlineExceeded, as a send whose wait ran out
// does, whatever the server sent back. So the server has taken the first create, its answer never
// reaches the start, and the start sends the create again (sentAgain), on any machine. It records
// whether an answer the start took for a create sent again named no leader (answeredNoLeader).
type earlyAnswerJetStream struct {
	nats.JetStreamContext
	wait    context.Context
	creates *nats.Subscription
	sent    int
	// first is the first create as the listener saw it reach the server, nil when it saw none.
	first []byte
	// answeredNoLeader is whether a create's answer the start took named no leader for the stream.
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

// A start whose create of the stream at three copies is answered while the stream has no leader
// answers only once the stream has a leader. The row loses the start's first create's answer and
// lets the start send it again (earlyAnswerJetStream), reads the start's leader at once, then
// checks that each create reached the server and was the first one again.
//
// Whether the server answers the create sent again while the stream has no leader is the
// cluster's: the meta leader can take the resend before the first create, and the first election
// can end before the resend lands. Then this run tests nothing of the order, and passes, since
// the start's answer is right either way; it says which order it got.
func TestAStartWhoseStreamCreateIsAnsweredEarlyAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	wait := rowWait(t)
	conn := clusterConn(t, cluster)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	creates, err := conn.SubscribeSync(jsAPI("STREAM.CREATE", Stream))
	if err != nil {
		t.Fatalf("listen for the start's creates: %v", err)
	}
	t.Cleanup(func() { _ = creates.Unsubscribe() })
	if err := conn.FlushWithContext(wait); err != nil {
		t.Fatalf("flush the listener: %v", err)
	}
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	early := &earlyAnswerJetStream{JetStreamContext: js, wait: wait, creates: creates}
	if _, err := ensureStreamWithConfig(wait, slog.Default(), early, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start whose create's first answer was lost: %v", err)
	}
	if !hasLeader(t, wait, js, Stream) {
		t.Fatal("the start answered while the stream it created had no leader")
	}
	if early.first == nil {
		t.Fatal("the listener never saw the start's first create reach the server, so this row holds nothing")
	}
	if early.sent < 2 {
		t.Fatalf("creates sent = %d, want the first one's answer lost and the create sent again", early.sent)
	}
	for i := 2; i <= early.sent; i++ {
		again, err := creates.NextMsgWithContext(wait)
		if err != nil {
			t.Fatalf("create %d of the %d the start sent never reached the server: %v", i, early.sent, err)
		}
		if !bytes.Equal(again.Data, early.first) {
			t.Fatalf("create %d the start sent was %s, want the first create's %s: an equal create", i, again.Data, early.first)
		}
	}
	t.Logf("a create's answer the start took named no leader: %t", early.answeredNoLeader)
}

// scriptedCreate is the start's JetStream context in the row below, with no server behind it. The
// first read finds no stream; the first create's answer is lost (context.DeadlineExceeded, as a
// send whose wait ran out); the second create is answered with a three-copy stream with no leader,
// as a server answers an equal create while the stream's first election runs
// (jetstream_cluster.go:6957-6979); and the reads after that answer find no leader once and then
// a leader that takes writes, one whose read carries LeaderSince (servingStreamInfo), since a
// start's wait for the leader ends only on that (leaderNotServing). Every other call panics on the
// nil JetStreamContext, so the start makes no call the script does not name. It records each
// create's configuration as JSON taken the moment it is sent, so a map or slice the start changes
// between two sends shows in the bytes, and the reads made after the creates.
type scriptedCreate struct {
	nats.JetStreamContext
	mu      sync.Mutex
	creates [][]byte
	// config is the last create's configuration, which the reads after the creates answer.
	config nats.StreamConfig
	after  int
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

// A start whose create of the stream at three copies is answered with no leader reads the stream
// until it has a leader that takes writes before it answers, in the order a slow first election
// makes, forced on any machine (scriptedCreate): the start sends the create again after the first
// answer is lost, the resend is answered with no leader, and the start answers only after the read
// that names a leader that takes writes. A start that took the create's answer as the stream's made
// none of those reads.
func TestAStartWhoseCreateIsAnsweredWithNoLeaderReadsTheStreamUntilItHasOne(t *testing.T) {
	t.Parallel()
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	script := &scriptedCreate{}
	if _, err := ensureStreamWithConfig(rowWait(t), slog.Default(), script, &cfg, capsAnUnsetStream, atStart); err != nil {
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

// A run of the reconnect hooks that finds the stream with no leader, as one whose other members
// are lost is, goes on to the hooks after the stream's ensure rather than waiting the start's hang
// guard for an election that run did not cause (atReconnect): those hooks rewatch the program's
// state, and a run that ended at the ensure would leave every cache it rewatches stale. Here two
// of the stream's three members are stopped until the row's cleanup, so the one the client is
// connected to answers the stream's read with no leader for as long as the row runs, and no
// election can end while it does: a run that waited for one ends at its hang guard with an error
// and runs no hook after the ensure, or, waiting with no guard, does not end before the row's
// deadline, where the wait for the run gives up (testwait.Returns).
func TestAReconnectRunThatFindsTheStreamWithNoLeaderRunsTheHooksAfterIt(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitReady(t)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, WithReplicas(3))
	if err != nil {
		t.Fatalf("connect owning the stream at three copies: %v", err)
	}
	t.Cleanup(client.Close)
	var after atomic.Bool
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		after.Store(true)
		return nil
	})
	cluster.Servers[1].Stop(t)
	cluster.Servers[2].Stop(t)
	testwait.UntilPolling(t, 100*time.Millisecond, "the remaining member to answer the stream's read with no leader, which this row needs", func() (string, bool) {
		info, err := client.JS().StreamInfo(Stream)
		none := err == nil && leaderless(info)
		return fmt.Sprintf("read error %v, no leader %t", err, none), none
	})

	conn := client.Conn
	testwait.Returns(t, "the run of the reconnect hooks to end", func() { err = client.runReconnectHooks(conn) })
	if err != nil || !after.Load() {
		t.Fatalf("a run that found the stream with no leader = %v, the hook after the ensure ran: %t; want nil and the hook run", err, after.Load())
	}
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd

// A start configured with one copy that finds a bucket another program, configured with three,
// raised a moment ago waits for that leader too: programs with different ENVOY_NATS_REPLICAS run
// side by side while a deployment raises the setting, and the start at one copy raises nothing,
// so the read of the stream it makes is for the leader alone.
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
	kv, err := EnsureKeyValue(wait, conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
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

// missingOnceJetStream answers the first KeyValue lookup "bucket not found", as a start's lookup
// is answered when it lands just before another start's create: the start then sends its own
// create and draws "stream name already in use".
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

// A start at one copy whose create meets a bucket another start, configured with three, created
// a moment before waits for that stream's leader: the other start's count is not this one's, and
// its create may have been answered before its stream's first election ended. The other start's
// create is abandoned the moment a listener on its subject sees it go out, so it lands with its
// answer lost; the cut is made on the create itself, so the account read nats.go makes before it
// is answered first. That read waits nats.go's own 5 s, which a loaded machine can outlast, ending
// the try with no create sent, so a try that ends before its create is seen is made again.
//
// A create that has gone out has not landed. The meta leader hands each JetStream API request to
// one of a pool of GOMAXPROCS workers (nats-server v2.15.1 server/jetstream_api.go:1029 and
// :1111), so this start's create, sent after the other's, can take the meta leader's lock first
// (jetstream_cluster.go:11045) and make the bucket at one copy; the other's is then answered
// "stream name already in use with a different configuration". So the row waits until the meta
// leader lists the other start's stream, which it reads from the same assignments the create
// checks (jetstream_api.go:1828 and jetstream_cluster.go:11053), before this start looks for the
// bucket.
func TestAStartAtOneCopyWhoseCreateMeetsAnotherStartsCreateAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	const bucket = "envoy_created_elsewhere_test"
	wait := rowWait(t)
	other, err := jetstream.New(conn)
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
	// The reading is how many tries were made and how the last one that ended ended, so a try
	// that always fails before its create goes out names its error when the wait gives up.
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
	kv, err := EnsureKeyValue(wait, conn, &missingOnceJetStream{JetStreamContext: js}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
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

// A start that finds the notification stream another program raised a moment ago waits for its
// leader too, for the same reason: the raise was answered at once, and a publish sent while the
// stream has no leader draws no answer.
func TestAStartThatFindsAJustRaisedStreamAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	wait := rowWait(t)
	startOnCluster(t, cluster, WithReplicas(1)).Close()
	// Another program's raise, made as a start makes one (raiseStream), so an update the server
	// leaves unanswered is read again rather than taken for a refusal.
	if _, err := raiseStream(wait, slog.Default(), js, rowRead(t, wait, js, Stream), 3); err != nil {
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

// earlyAnswerJetStream loses the answer to a start's first create of the stream. That send goes
// out under a context the row ends the moment creates, a listener on the same connection, sees the
// create reach the server, and it answers context.DeadlineExceeded, as a send whose wait ran out
// does, whatever the server sent back. So the server has taken the first create, its answer never
// reaches the start, and the start sends the create again (sentAgain), on any machine. It records
// whether an answer the start took for a create sent again named no leader (answeredNoLeader).
type earlyAnswerJetStream struct {
	nats.JetStreamContext
	wait    context.Context
	creates *nats.Subscription
	sent    int
	// first is the first create as the listener saw it reach the server, nil when it saw none.
	first []byte
	// answeredNoLeader is whether a create's answer the start took named no leader for the stream.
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

// A start whose create of the stream at three copies is answered while the stream has no leader
// answers only once the stream has a leader. The row loses the start's first create's answer and
// lets the start send it again (earlyAnswerJetStream), reads the start's leader at once, then
// checks that each create reached the server and was the first one again.
//
// Whether the server answers the create sent again while the stream has no leader is the
// cluster's: the meta leader can take the resend before the first create, and the first election
// can end before the resend lands. Then this run tests nothing of the order, and passes, since
// the start's answer is right either way; it says which order it got.
func TestAStartWhoseStreamCreateIsAnsweredEarlyAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	wait := rowWait(t)
	conn := clusterConn(t, cluster)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	creates, err := conn.SubscribeSync(jsAPI("STREAM.CREATE", Stream))
	if err != nil {
		t.Fatalf("listen for the start's creates: %v", err)
	}
	t.Cleanup(func() { _ = creates.Unsubscribe() })
	if err := conn.FlushWithContext(wait); err != nil {
		t.Fatalf("flush the listener: %v", err)
	}
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	early := &earlyAnswerJetStream{JetStreamContext: js, wait: wait, creates: creates}
	if _, err := ensureStreamWithConfig(wait, slog.Default(), early, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start whose create's first answer was lost: %v", err)
	}
	if !hasLeader(t, wait, js, Stream) {
		t.Fatal("the start answered while the stream it created had no leader")
	}
	if early.first == nil {
		t.Fatal("the listener never saw the start's first create reach the server, so this row holds nothing")
	}
	if early.sent < 2 {
		t.Fatalf("creates sent = %d, want the first one's answer lost and the create sent again", early.sent)
	}
	for i := 2; i <= early.sent; i++ {
		again, err := creates.NextMsgWithContext(wait)
		if err != nil {
			t.Fatalf("create %d of the %d the start sent never reached the server: %v", i, early.sent, err)
		}
		if !bytes.Equal(again.Data, early.first) {
			t.Fatalf("create %d the start sent was %s, want the first create's %s: an equal create", i, again.Data, early.first)
		}
	}
	t.Logf("a create's answer the start took named no leader: %t", early.answeredNoLeader)
}

// scriptedCreate is the start's JetStream context in the row below, with no server behind it. The
// first read finds no stream; the first create's answer is lost (context.DeadlineExceeded, as a
// send whose wait ran out); the second create is answered with a three-copy stream with no leader,
// as a server answers an equal create while the stream's first election runs
// (jetstream_cluster.go:6957-6979); and the reads after that answer find no leader once and then
// a leader that takes writes, one whose read carries LeaderSince (servingStreamInfo), since a
// start's wait for the leader ends only on that (leaderNotServing). Every other call panics on the
// nil JetStreamContext, so the start makes no call the script does not name. It records each
// create's configuration as JSON taken the moment it is sent, so a map or slice the start changes
// between two sends shows in the bytes, and the reads made after the creates.
type scriptedCreate struct {
	nats.JetStreamContext
	mu      sync.Mutex
	creates [][]byte
	// config is the last create's configuration, which the reads after the creates answer.
	config nats.StreamConfig
	after  int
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

// A start whose create of the stream at three copies is answered with no leader reads the stream
// until it has a leader that takes writes before it answers, in the order a slow first election
// makes, forced on any machine (scriptedCreate): the start sends the create again after the first
// answer is lost, the resend is answered with no leader, and the start answers only after the read
// that names a leader that takes writes. A start that took the create's answer as the stream's made
// none of those reads.
func TestAStartWhoseCreateIsAnsweredWithNoLeaderReadsTheStreamUntilItHasOne(t *testing.T) {
	t.Parallel()
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	script := &scriptedCreate{}
	if _, err := ensureStreamWithConfig(rowWait(t), slog.Default(), script, &cfg, capsAnUnsetStream, atStart); err != nil {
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

// A run of the reconnect hooks that finds the stream with no leader, as one whose other members
// are lost is, goes on to the hooks after the stream's ensure rather than waiting the start's hang
// guard for an election that run did not cause (atReconnect): those hooks rewatch the program's
// state, and a run that ended at the ensure would leave every cache it rewatches stale. Here two
// of the stream's three members are stopped until the row's cleanup, so the one the client is
// connected to answers the stream's read with no leader for as long as the row runs, and no
// election can end while it does: a run that waited for one ends at its hang guard with an error
// and runs no hook after the ensure, or, waiting with no guard, does not end before the row's
// deadline, where the wait for the run gives up (testwait.Returns).
func TestAReconnectRunThatFindsTheStreamWithNoLeaderRunsTheHooksAfterIt(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitReady(t)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, WithReplicas(3))
	if err != nil {
		t.Fatalf("connect owning the stream at three copies: %v", err)
	}
	t.Cleanup(client.Close)
	var after atomic.Bool
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		after.Store(true)
		return nil
	})
	cluster.Servers[1].Stop(t)
	cluster.Servers[2].Stop(t)
	testwait.UntilPolling(t, 100*time.Millisecond, "the remaining member to answer the stream's read with no leader, which this row needs", func() (string, bool) {
		info, err := client.JS().StreamInfo(Stream)
		none := err == nil && leaderless(info)
		return fmt.Sprintf("read error %v, no leader %t", err, none), none
	})

	conn := client.Conn
	testwait.Returns(t, "the run of the reconnect hooks to end", func() { err = client.runReconnectHooks(conn) })
	if err != nil || !after.Load() {
		t.Fatalf("a run that found the stream with no leader = %v, the hook after the ensure ran: %t; want nil and the hook run", err, after.Load())
	}
}
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
