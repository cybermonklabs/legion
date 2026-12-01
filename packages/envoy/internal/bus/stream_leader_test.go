// A start that creates or raises a stream of more than one copy, or finds one another program
// created or raised a moment ago, answers once the stream has a leader, on in-process
// three-server clusters (testnats.StartCluster). A row that needs the stream's first election
// slow forces the order a slow election makes; the issue's verification runs the rest against a
// server that holds that election.

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createdBucketSendWait is the JetStream wait of the row below: the known-session bucket's, the
// shortest a production caller opens a bucket with (internal/session/known.go,
// knownBucketOpenWait).
const createdBucketSendWait = 2 * time.Second

// A start creates a three-copy bucket however long the bucket's first leader election takes. The
// server answers that create only once the stream's group has elected its leader, so on a cluster
// whose election is slow every send of the create can draw no answer until then: the start sends
// it again until the server answers, as long as its context and its hang guard last, where it
// once gave up after three sends, six seconds at this wait. On a cluster that elects at once the
// first send is answered; the row that holds the slow election is this one run against a server
// that holds the stream's first election (the issue's verification).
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
	if _, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatalf("ensure a three-copy bucket: %v", err)
	}
	// The put needs an answer, so it does not go through the start's 2 s context, whose wait is for
	// the create, which the start sends again.
	kv, err := rawJetStream(t, cluster.Servers[0].URL()).KeyValue(bucket)
	if err != nil {
		t.Fatalf("open a handle on the bucket the start created, for the put: %v", err)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("put into the bucket the start created: %v", err)
	}
	if copies := testnats.Copies(testnats.AwaitSettledStream(t, rawJetStream(t, cluster.URL()), "KV_"+bucket).Cluster); copies != 3 {
		t.Fatalf("bucket stream has %d copies, want 3", copies)
	}
}

// A start that creates the notification stream at three copies answers only once the stream has a
// leader, so the first publish after it is answered. The server answers the create's first send
// at the stream's first leader election, but a send made again while that election runs is an
// equal create, which it answers at once with the stream still leaderless; a start that took that
// answer as the stream's served a publish no leader could store ("no response from stream"). On a
// cluster that elects at once this row passes either way; the run that holds it is this row against
// a server that holds the stream's first election (the issue's verification).
func TestAStartThatCreatesTheStreamAtThreeCopiesServesItsFirstPublish(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client := startOnCluster(t, cluster, WithReplicas(3))
	if err := client.Publish(contracts.Envelope{
		EventID: "event-created", Source: "dispatch",
		Topic: "notifications.agent.ses_created", DedupeKey: "dispatch.event.created",
	}); err != nil {
		t.Fatalf("the first publish after a start that created the stream at three copies: %v", err)
	}
}

// A start that raises the notification stream from one copy to three answers only once the raised
// stream has a leader that takes a write, so the first publish after it is answered. The server
// answers the raise at once, from the member that held the one copy, and the stream has no leader
// until its new group elects one; a publish sent then draws no answer even after the leader is
// there, so a start that took the raise's answer as the stream's left its first publish to fail at
// its 5 s bound, with no election held. A start that took the new leader's name as the stream's
// lost its first publish the same way while that leader had not yet applied its first entry as
// leader (leaderNotServing): envoy-go-race job 139083337221, "the stream did not acknowledge the
// publish" after 5.79 s, with nothing stored. On a cluster whose leader applies at once this row
// passes either way; the run that holds it is this row against a server that holds the new
// leader's first apply (the issue's verification).
func TestAStartThatRaisesTheStreamToThreeCopiesServesItsFirstPublish(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	startOnCluster(t, cluster, WithReplicas(1)).Close()
	client := startOnCluster(t, cluster, WithReplicas(3))
	if err := client.Publish(contracts.Envelope{
		EventID: "event-raised", Source: "dispatch",
		Topic: "notifications.agent.ses_raised", DedupeKey: "dispatch.event.raised",
	}); err != nil {
		t.Fatalf("the first publish after a start that raised the stream to three copies: %v", err)
	}
}

// hasLeader reads stream once and reports whether it names a leader then: the fact a start that
// answered must leave behind, read with one request so that the row does not itself wait for it.
// It reads the name alone, not whether that leader takes a write yet (leaderNotServing): a read a
// member other than the leader answers names the leader with no LeaderSince, so one read cannot
// tell, and each row's write after it is what shows the leader serves.
func hasLeader(t *testing.T, js nats.JetStreamContext, stream string) bool {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	return info.Cluster != nil && info.Cluster.Leader != ""
}

// A start's wait for a stream's leader does not end on a read that names the new leader before that
// leader takes a write: nats-server names it from its election on and stores a write only once it
// has applied its first entry as leader, which a read reports as Cluster.LeaderSince
// (leaderNotServing). A start that ended its wait on the name handed its caller a stream that
// dropped the first publish with no answer. Here the first two reads name n1 with no LeaderSince,
// and the wait must read until the third, which carries it. So must a raised bucket's wait for its
// copies (copiesBehind), and a start's check of a stream it finds (leaderless).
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
	// Three copies, every replica current: the named leader taking no write is the only shortfall,
	// and the same read with LeaderSince set is current.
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
	// A stream of one copy has no Raft node and reports no LeaderSince: its named member serves.
	unserved.Config.Replicas = 1
	if short := leaderNotServing(unserved); short != "" {
		t.Fatalf("a one-copy stream named with its member reads as %q, want serving: a wait on it would last to the hang guard", short)
	}
}

// A start that finds a bucket another program raised a moment ago, whose new group has not elected
// its leader yet, waits for that leader before it answers. Its own raise is nothing (the bucket has
// the copies already), and the other program's raise was answered at once, with the stream
// leaderless, so a start that took the stream as it found it handed its caller a bucket whose first
// put drew no answer.
func TestAStartThatFindsAJustRaisedBucketAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := setUpJetStream(t, cluster.Servers[0].URL())
	// The create and the other program's raise are writes, sent on a context of their own
	// (clusterStartJetStream). The start under test finds the copies there and writes nothing, so
	// it runs on the row's context, and so does the put through the handle it returns.
	startConn, startJS := clusterStartJetStream(t, cluster.Servers[0].URL())
	const bucket = "envoy_found_raised_test"
	if _, err := EnsureKeyValue(t.Context(), startConn, startJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	if _, err := raiseReplicas(t.Context(), slog.Default(), startJS, bucket, 3); err != nil {
		t.Fatalf("another program's raise: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatalf("a start that finds the raised bucket: %v", err)
	}
	if !hasLeader(t, js, "KV_"+bucket) {
		t.Fatal("the start answered while the raised bucket's stream had no leader")
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("the first put after the start: %v", err)
	}
}

// A start configured with one copy that finds a bucket another program, configured with three,
// raised a moment ago waits for that leader too: programs with different ENVOY_NATS_REPLICAS run
// side by side while a deployment raises the setting, and the start at one copy raises nothing,
// so the read of the stream it makes is for the leader alone.
func TestAStartAtOneCopyThatFindsAJustRaisedBucketAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := setUpJetStream(t, cluster.Servers[0].URL())
	// The create and the other program's raise are writes, sent on a context of their own
	// (clusterStartJetStream). The start under test, at one copy, raises nothing, so it runs on the
	// row's context, and so does the put through the handle it returns.
	startConn, startJS := clusterStartJetStream(t, cluster.Servers[0].URL())
	const bucket = "envoy_found_raised_one_copy_test"
	if _, err := EnsureKeyValue(t.Context(), startConn, startJS, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket: %v", err)
	}
	if _, err := raiseReplicas(t.Context(), slog.Default(), startJS, bucket, 3); err != nil {
		t.Fatalf("another program's raise: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("a start at one copy that finds the raised bucket: %v", err)
	}
	if !hasLeader(t, js, "KV_"+bucket) {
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
// is answered first. That read waits the 5 s the row names (jetstream.WithDefaultTimeout),
// nats.go's own default, which a loaded machine can outlast, ending the try with no create sent,
// so a try that ends before its create is seen is made again. A try that ended before its create
// was seen sent no create, so making the try again writes nothing that the row reads.
//
// A create that has gone out has not landed. The meta leader hands each JetStream API request to
// one of a pool of GOMAXPROCS workers (nats-server v2.15.1 server/jetstream_api.go:1029 and
// :1111), so this start's create, sent after the other's, can take the meta leader's lock first
// (jetstream_cluster.go:11045) and make the bucket at one copy; the other's is then answered
// "stream name already in use with a different configuration". Run 44543481925 failed this way
// (job 135627934452). So the row waits until the meta leader lists the other start's stream, which
// it reads from the same assignments the create checks (jetstream_api.go:1828 and
// jetstream_cluster.go:11053), before this start looks for the bucket.
func TestAStartAtOneCopyWhoseCreateMeetsAnotherStartsCreateAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := setUpJetStream(t, cluster.Servers[0].URL())
	const bucket = "envoy_created_elsewhere_test"
	other, err := jetstream.New(conn, jetstream.WithDefaultTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("open the other start's JetStream: %v", err)
	}
	creates, err := conn.SubscribeSync("$JS.API.STREAM.CREATE.KV_" + bucket)
	if err != nil {
		t.Fatalf("listen for the other start's create: %v", err)
	}
	t.Cleanup(func() { _ = creates.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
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
			// The try ended before its create was seen, on its account read's wait or on an answer
			// that is an error, and it is made again. No verdict reads such an error: the row fails
			// only at the give-up, where it names the last error (LastErr).
			read.LastErr = ended
			abandon()
			send()
			read.Tries++
		default:
		}
		return read, false
	})
	abandon()
	testwait.Receive(t, "the abandoned create's try to end once abandon cancelled it", abandoned)
	testwait.Until(t, "the meta leader to list the other start's stream (the last read is the streams it listed)", func() ([]string, bool) {
		// Each read of the stream names waits the bus's RequestTimeout, not js's own wait, which
		// runs to the test's give-up (setUpJetStream) and would hold the row there on one lost
		// read. The short wait ends a try, not the row: a read changes nothing on the server, so a
		// read sent again, or an earlier one answered late, cannot change what the row reads, and
		// no verdict reads how many reads the wait made.
		var listed []string
		for name := range js.StreamNames(nats.MaxWait(RequestTimeout)) {
			listed = append(listed, name)
		}
		return listed, slices.Contains(listed, "KV_"+bucket)
	})
	kv, err := EnsureKeyValue(t.Context(), conn, &missingOnceJetStream{JetStreamContext: js}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
	if err != nil {
		t.Fatalf("a start at one copy whose create met another start's: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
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
	startOnCluster(t, cluster, WithReplicas(1)).Close()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the one-copy stream: %v", err)
	}
	raised := info.Config
	raised.Replicas = 3
	if _, err := js.UpdateStream(&raised); err != nil {
		t.Fatalf("another program's raise: %v", err)
	}
	client := startOnCluster(t, cluster, WithReplicas(3))
	if !hasLeader(t, js, Stream) {
		t.Fatal("the start answered while the raised stream had no leader")
	}
	if err := client.Publish(contracts.Envelope{
		EventID: "event-found-raised", Source: "dispatch",
		Topic: "notifications.agent.ses_found_raised", DedupeKey: "dispatch.event.found_raised",
	}); err != nil {
		t.Fatalf("the first publish after the start: %v", err)
	}
}

// earlyAnswerJetStream loses the answer to a start's first create: that send is published on conn
// to the create's API subject with a reply subject nobody reads, and conn is flushed, so the server
// has taken the create before the start is told its send drew no answer (context.DeadlineExceeded).
// The server answers that create only at the stream's first leader election, and the answer finds
// nobody waiting. The start sends the create again, through the real context on the same
// connection, and the server answers that equal create at once, while the stream has no leader:
// the order a slow election makes, forced without holding the election and without a clock.
type earlyAnswerJetStream struct {
	nats.JetStreamContext
	conn *nats.Conn
	// flush is the context the first send's flush waits under (testnats.Context), made on the test
	// goroutine, since the start makes its sends on a goroutine of its own (Bounded).
	flush context.Context
	sent  int
}

func (js *earlyAnswerJetStream) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.sent++; js.sent > 1 {
		return js.JetStreamContext.AddStream(cfg, opts...)
	}
	create, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := js.conn.PublishRequest(jsAPI("STREAM.CREATE", cfg.Name), js.conn.NewInbox(), create); err != nil {
		return nil, err
	}
	if err := js.conn.FlushWithContext(js.flush); err != nil {
		return nil, err
	}
	return nil, context.DeadlineExceeded
}

// A start whose create of the stream at three copies is answered before the stream's first
// election ends answers only once the stream has a leader.
func TestAStartWhoseStreamCreateIsAnsweredEarlyAnswersOnceItHasALeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, startJS := clusterStartJetStream(t, cluster.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	cfg := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	early := &earlyAnswerJetStream{JetStreamContext: startJS, conn: conn, flush: testnats.Context(t)}
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), early, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start whose create's first answer was lost: %v", err)
	}
	if early.sent < 2 {
		t.Fatalf("creates sent = %d, want the first one's answer lost and the create sent again", early.sent)
	}
	if !hasLeader(t, js, Stream) {
		t.Fatal("the start answered while the stream it created had no leader")
	}
}

// A run of the reconnect hooks that finds the stream with no leader, as one whose other members
// are lost is, goes on to the hooks after the stream's ensure rather than waiting the start's hang
// guard for an election that run did not cause (atReconnect): those hooks rewatch the program's
// state, and a run that ended at the ensure would leave every cache it rewatches stale. It once
// waited the 36 s guard, failed the run with "the stream had no leader when the wait ended", and
// ran no hook after the ensure. Here two of the stream's three members are stopped, so the one the
// client is connected to answers the stream's read with no leader for as long as the row runs, and
// no election can end a wait for one. The proof is the run's answer and the hook it ran, not a
// time: a run that waits for that election ends only at its hang guard, with that error, and never
// reaches the hook after the ensure.
//
// The row's own wait is for the remaining member to answer the read at all: nats-server's member
// answers a read of a group it sees with no leader only once its JetStream has run past a startup
// threshold of 10 s (isGroupLeaderless, v2.15.1 server/jetstream_cluster.go), and leaves it
// unanswered before then, so the row takes about that long whatever the run does.
func TestAReconnectRunThatFindsTheStreamWithNoLeaderRunsTheHooksAfterIt(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitReady(t)
	client, err := ConnectOwningStream([]string{cluster.Servers[0].URL()}, clusterStart(t, WithReplicas(3))...)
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
	// Each read of the row's own wait waits the bus's RequestTimeout, not the client's wait to the
	// give-up. The row expects the member to leave its reads unanswered until that threshold: a
	// member that is not the stream's leader and does not yet count the stream's group leaderless
	// (isGroupLeaderless, server/jetstream_cluster.go:1500-1542) returns with no answer
	// (jsStreamInfoRequest, nats-server v2.15.1 server/jetstream_api.go:2101-2133), and a wait to
	// the give-up would hold the row there on its first read. The short wait ends a try, not the
	// row: a read is sent again only after a wait that drew no answer, or after an answer, judged
	// at once, that does not yet show the read with no leader the row waits for. A read changes
	// nothing on the server, and no verdict reads how many reads the wait made.
	testwait.Until(t, "the remaining member to answer the stream's read with no leader, which this row needs", func() (string, bool) {
		info, err := client.JS().StreamInfo(Stream, nats.MaxWait(RequestTimeout))
		none := err == nil && leaderless(info)
		return fmt.Sprintf("read error %v, no leader %t", err, none), none
	})

	if err := client.runReconnectHooks(client.Conn); err != nil || !after.Load() {
		t.Fatalf("a run that found the stream with no leader = %v, the hook after the ensure ran: %t; want nil and the hook run, which a run that waits for an election it did not cause reaches neither",
			err, after.Load())
	}
}
