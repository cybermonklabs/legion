package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// noLeaderWaitLine is the line a start logs once a request of its stream ensure draws the answer
// of a cluster with no JetStream leader (sentAgain, updateStream).
const noLeaderWaitLine = "envoy nats stream request answered that JetStream has no leader yet; sending it again"

// noLeaderReply is a member's answer to a JetStream API request of kind (create, update) it
// cannot serve because the cluster's metadata group has no leader: nats-server's
// JSClusterNotAvailErr, which a member sends once its metadata group is older than its lost-quorum
// interval and it sees no leader (server/jetstream_cluster.go, isLeaderless).
func noLeaderReply(kind string) []byte {
	return fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_%s_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`, kind)
}

// noStreamAnswer is a member's answer to a read of a stream the cluster does not hold.
const noStreamAnswer = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`

// noLeaderForcing is what startMeetingNoLeader answers a start with: read, its answer to the start's
// reads of the notification stream (STREAM.INFO), and refused, the kind of the request (create or
// update) whose first send it answers 10008 (noLeaderReply).
type noLeaderForcing struct {
	read    []byte
	refused string
}

// atCreate is the forcing of a start that creates the notification stream: its read finds none, and
// its create draws 10008.
var atCreate = noLeaderForcing{read: []byte(noStreamAnswer), refused: "create"}

// atRaise is the forcing of a start that raises the notification stream as it stood at read: its
// read finds that stream, and its update draws 10008.

// atPurge is the forcing of a start that migrates the notification stream's subjects off a stream
// whose read answers with legacy role-lane subjects: its read finds that stream, and its purge
// draws 10008. The start must retry the purge (sentAgain), not end at it.
func atPurge(read []byte) noLeaderForcing { return noLeaderForcing{read: read, refused: "purge"} }
func atRaise(read []byte) noLeaderForcing { return noLeaderForcing{read: read, refused: "update"} }

// startMeetingNoLeader runs a start of a deployed program (ConnectOwningStream with options) on
// cluster through one member that does not lead its metadata group, while that member hears no other
// (testnats.Cluster.FreezeRoutes), so nothing that needs the metadata leader is answered by the
// cluster. A subscriber on that member answers the start's reads of the stream and the first send of
// the request forcing names with 10008, as a member whose metadata group has no leader answers, and
// then stops answering. With thaw, the routes are thawed as soon as the start has logged that it
// waits for a leader (noLeaderWaitLine) or has returned, so the cluster's own leader answers; the
// freeze is usually shorter than raft's 4 s minimum election timeout, so no election need follow.
// Without thaw, the routes stay frozen and no member ever answers as a leader. It answers what the
// start returned.
func startMeetingNoLeader(t *testing.T, cluster *testnats.Cluster, forcing noLeaderForcing, thaw bool, options ...ConnectOption) (*Client, error) {
	t.Helper()
	leader := cluster.MetaLeader()
	if leader < 0 {
		t.Fatal("control: the cluster has no metadata leader before the routes are frozen")
	}
	member := (leader + 1) % len(cluster.Servers)
	if member == leader {
		t.Fatalf("control: member %d leads the JetStream metadata group, want a member that does not", member)
	}
	answering := testnats.Connect(t, cluster.Servers[member].URL())
	t.Cleanup(answering.Close)
	refused := make(chan struct{})
	read, err := answering.Subscribe("$JS.API.STREAM.INFO."+Stream, func(msg *nats.Msg) { _ = msg.Respond(forcing.read) })
	if err != nil {
		t.Fatal(err)
	}
	refuse, err := answering.Subscribe("$JS.API.STREAM."+strings.ToUpper(forcing.refused)+"."+Stream, func(msg *nats.Msg) {
		select {
		case <-refused:
			return
		default:
		}
		close(refused)
		_ = msg.Respond(noLeaderReply(forcing.refused))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := answering.Flush(); err != nil {
		t.Fatal(err)
	}
	unfreeze := cluster.FreezeRoutes(t)
	t.Cleanup(unfreeze)

	logs := &logtest.Buffer{}
	type started struct {
		client *Client
		err    error
	}
	done := make(chan started, 1)
	go func() {
		client, err := ConnectOwningStream([]string{cluster.Servers[member].URL()},
			slices.Concat(options, []ConnectOption{WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))})...)
		done <- started{client, err}
	}()
	var result started
	testwait.Until(t, fmt.Sprintf("the start's %s to draw the answer of a cluster with no JetStream leader", forcing.refused), func() (string, bool) {
		select {
		case <-refused:
			return "", true
		case result = <-done:
			return "", true
		default:
		}
		return "no send of it yet", false
	})
	_ = read.Unsubscribe()
	_ = refuse.Unsubscribe()
	if result.client != nil || result.err != nil {
		select {
		case <-refused:
			// The 10008 was sent as the start returned: the rows below read what it returned.
		default:
			t.Fatalf("the start returned before its %s drew the answer of a cluster with no JetStream leader: %v", forcing.refused, result.err)
		}
	}
	if thaw && result.client == nil && result.err == nil {
		testwait.Until(t, "the start to say it waits for a JetStream leader, or to return", func() (string, bool) {
			select {
			case result = <-done:
				return "the start returned", true
			default:
			}
			return logs.String(), strings.Contains(logs.String(), noLeaderWaitLine)
		})
		unfreeze()
	}
	if result.client == nil && result.err == nil {
		result = testwait.Receive(t, "the start to return", done)
	}
	if result.client != nil {
		t.Cleanup(result.client.Close)
	}
	return result.client, result.err
}

// startOnClusterAfterNoLeader is startOnCluster through a cluster whose leader answers only after
// the start's create drew the answer that JetStream has none (startMeetingNoLeader, atCreate). A
// row takes it in place of startOnCluster to put its start through that answer.
func startOnClusterAfterNoLeader(t *testing.T, cluster *testnats.Cluster, options ...ConnectOption) *Client {
	t.Helper()
	client, err := startMeetingNoLeader(t, cluster, atCreate, true, options...)
	if err != nil {
		t.Fatalf("start with %d options: %v", len(options), err)
	}
	return client
}

// A start whose create of the notification stream draws the answer of a cluster with no JetStream
// leader (10008, "JetStream system temporarily unavailable") creates the stream once a leader
// answers, within its hang guard: that answer is a cluster between leaders, which a loaded machine's
// missed heartbeats bring about, not a refusal of the create. A start on a cluster where no leader
// ever answers ends at its hang guard, with an error that still names that answer. The rows run the
// start through a member cut off from the others (startMeetingNoLeader).
func TestAStartWhoseCreateMeetsAClusterWithNoLeaderCreatesTheStreamOnceALeaderAnswers(t *testing.T) {
	t.Parallel()
	t.Run("a leader answers", func(t *testing.T) {
		t.Parallel()
		cluster, js := startClusterJetStream(t)
		startOnClusterAfterNoLeader(t, cluster, WithReplicas(1))
		if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 1 {
			t.Fatalf("the stream the start created has %d copies, want 1", info.Config.Replicas)
		}
	})
	t.Run("no leader answers", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		guard := 15 * time.Second
		_, err := startMeetingNoLeader(t, cluster, atCreate, false, WithReplicas(1), WithStartHangGuard(guard))
		var refusal *nats.APIError
		switch {
		case err == nil:
			t.Fatal("the start on a cluster where no JetStream leader answered returned no error")
		case !errors.Is(err, errHangGuard):
			t.Fatalf("the start on a cluster where no JetStream leader answered answered %v, want its hang guard of %s to end it", err, guard)
		case !errors.As(err, &refusal) || refusal.ErrorCode != nats.JSErrCodeJetStreamNotAvailable:
			t.Fatalf("the start that its hang guard ended answered %v, want the error to name the cluster's answer that it had no leader (%d)", err, nats.JSErrCodeJetStreamNotAvailable)
		}
	})
}

// A start whose raise of the notification stream's copies draws the answer of a cluster with no
// JetStream leader raises the stream once a leader answers, as a create does: the update is read
// back and sent again (updateStream), the shape of stream_replicas_test.go's raise of a one-copy
// stream to three copies. The first start creates the stream with one copy; the second, with three,
// reads that stream and sends its raise through a member cut off from the others
// (startMeetingNoLeader, atRaise), whose read answers the stream as the first start left it.
func TestAStartWhoseRaiseMeetsAClusterWithNoLeaderRaisesTheStreamOnceALeaderAnswers(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))
	testnats.AwaitSettledStream(t, js, Stream)
	reader := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(reader.Close)
	read, err := reader.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		t.Fatalf("read the one-copy stream: %v", err)
	}
	var answer struct {
		Error *nats.APIError `json:"error"`
		nats.StreamInfo
	}
	if err := json.Unmarshal(read.Data, &answer); err != nil || answer.Error != nil || answer.Config.Replicas != 1 {
		t.Fatalf("control: the read of the stream the second start is to be answered with = %s (error %v), want the one-copy stream", read.Data, err)
	}
	if _, err := startMeetingNoLeader(t, cluster, atRaise(read.Data), true, WithReplicas(3)); err != nil {
		t.Fatalf("the start that raises the stream to three copies: %v", err)
	}
	if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 3 {
		t.Fatalf("the stream the start raised has %d copies, want 3", info.Config.Replicas)
	}
}

// noLeaderFirstReads answers its first read of a stream 10008, as a member does while the cluster's
// metadata group has no leader, and every later read with a stream whose leader serves
// (servingStreamInfo). No server is behind it. The count is atomic because a read the wait
// abandons at its limit runs on beside the next one.
type noLeaderFirstReads struct {
	nats.JetStreamContext
	reads atomic.Int32
}

func (r *noLeaderFirstReads) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if r.reads.Add(1) == 1 {
		return nil, &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotAvailable, Description: "JetStream system temporarily unavailable"}
	}
	return servingStreamInfo(stream), nil
}

// A wait on a stream after a create, a raise or a read (awaitStream: awaitStreamLeader,
// awaitReplicasCurrent) whose read draws 10008 reads the stream again rather than end the start:
// the answer says the metadata group has no leader, nothing of the stream, and a member that does not
// lead the stream answers its read so (nats-server v2.15.4 jsStreamInfoRequest,
// server/jetstream_api.go:2110-2113). The fake answers the first read 10008 and the next with a
// stream whose leader serves (noLeaderFirstReads).
func TestAWaitOnAStreamWhoseReadDrawsNoLeaderReadsItAgain(t *testing.T) {
	t.Parallel()
	for _, step := range []streamStep{afterCreate, afterRaise, afterOpen} {
		reads := &noLeaderFirstReads{}
		// The reads are counted, so none is abandoned at the first read limit (countedReads).
		if err := awaitStreamLeader(countedReads(t.Context()), slog.New(slog.DiscardHandler), reads, step, "KV_envoy_noleader_test"); err != nil {
			t.Fatalf("after %s: the wait = %v, want nil once a read finds the stream's leader serving", step, err)
		}
		if got := reads.reads.Load(); got != 2 {
			t.Fatalf("after %s: the wait read the stream %d times, want 2: the read that drew 10008 and the one after it", step, got)
		}
	}
}

// noLeader reads the 10008 of either client's JetStream error, wrapped or not, and no other code:
// the legacy context's *nats.APIError, which a start's stream requests answer, and the jetstream
// package's *jetstream.APIError, which a bucket's handle open answers (EnsureKeyValue).
func TestNoLeaderReadsTheNoLeaderAnswerOfEitherClient(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"the legacy context's 10008", &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotAvailable}, true},
		{"the jetstream package's 10008", &jetstream.APIError{Code: 503, ErrorCode: jetstream.ErrorCode(nats.JSErrCodeJetStreamNotAvailable)}, true},
		{"the legacy context's 10008, wrapped", fmt.Errorf("KV_x STREAM.CREATE: %w", &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotAvailable}), true},
		{"the jetstream package's 10008, wrapped", fmt.Errorf("open KV_x: %w", &jetstream.APIError{Code: 503, ErrorCode: jetstream.ErrorCode(nats.JSErrCodeJetStreamNotAvailable)}), true},
		{"another 503, insufficient resources", &nats.APIError{Code: 503, ErrorCode: 10023}, false},
		{"the jetstream package's other 503", &jetstream.APIError{Code: 503, ErrorCode: 10023}, false},
		{"no JetStream error", errors.New("nats: timeout"), false},
		{"no error", nil, false},
	} {
		if got := noLeader(row.err); got != row.want {
			t.Errorf("%s: noLeader(%v) = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}

// A start whose role-lane migration draws 10008 retries the purge and succeeds. The first start
// creates the stream with subjects that include role lanes (the layout before the migration); the
// second, whose current subjects do not, reconciles the stream and migrates: its purge draws
// 10008 from the isolated member. With the fix, sentAgain retries within the hang guard.
func TestAStartWhoseMigrationPurgeMeetsNoLeaderRetriesIt(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	member := 0
	uri := cluster.Servers[member].URL()
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatal(err)
	}
	// Create the stream with legacy subjects that capture role lanes.
	legacy := *streamCfg
	legacy.Subjects = slices.Concat(streamCarriedSubjects, roleLaneSubjects)
	legacy.Replicas = 1
	if _, err := js.AddStream(&legacy); err != nil {
		t.Fatalf("create legacy stream: %v", err)
	}
	// Add a consumer with the old broad filter, as the migration expects.
	if _, err := js.AddConsumer(Stream, &nats.ConsumerConfig{
		Durable:       "legacy-consumer",
		FilterSubject: "notifications.>",
		AckPolicy:     nats.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("add legacy consumer: %v", err)
	}
	// Read the stream as the forced member will answer the second start.
	read, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		t.Fatalf("read the legacy stream: %v", err)
	}
	conn.Close()
	// The second start: its reconcile migrates the subjects. Its purge draws 10008 from the
	// isolated member; with sentAgain, it retries once the routes thaw.
	client, err := startMeetingNoLeader(t, cluster, atPurge(read.Data), true, WithReplicas(1))
	if err != nil {
		t.Fatalf("the start whose migration purge met 10008: %v", err)
	}
	if client == nil {
		t.Fatal("the start returned nil without an error")
	}
}

// A create-only open must not say another client created the bucket when its own first create
// landed but a member answered 10008. The relay redirects that create to a responder which sends
// the original request to the cluster, waits for it to create the stream, and answers 10008.
// The next create finds that stream and the error must say this call may have made it.
func TestCreateMissingCopiedBucketMarksCreateAnsweredNoLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	subject := createSubject(SessionBucket)
	relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), subject)
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	js, err := jetStreamOn(conn, RequestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })
	responder := testnats.Connect(t, cluster.URL())
	t.Cleanup(responder.Close)
	const redirected = "test.create-answered-no-leader"
	first := make(chan error, 1)
	ctx := testnats.Context(t)
	sub, err := responder.Subscribe(redirected, func(msg *nats.Msg) {
		answer, requestErr := responder.RequestWithContext(ctx, subject, msg.Data)
		if requestErr == nil {
			var result struct {
				DidCreate bool `json:"did_create"`
			}
			requestErr = json.Unmarshal(answer.Data, &result)
			if requestErr == nil && !result.DidCreate {
				requestErr = errors.New("the first create did not confirm creation")
			}
		}
		first <- requestErr
		_ = msg.Respond(noLeaderReply("create"))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	relay.Misdirect(0, 1, redirected)
	_, err = CreateMissingCopiedBucket(ctx, conn, js, SessionBucket, 3)
	if firstErr := testwait.Receive(t, "the first create to land before the 10008 answer", first); firstErr != nil {
		t.Fatalf("control: first create: %v", firstErr)
	}
	if !errors.Is(err, ErrBucketExists) || !errors.Is(err, ErrStreamCreateSent) {
		t.Fatalf("create after 10008 = %v, want ErrBucketExists marked ErrStreamCreateSent", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want the redirected create and the retry", sends)
	}
}
