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

const noLeaderWaitLine = "envoy nats stream request answered that JetStream has no leader yet; sending it again"

func noLeaderReply(kind string) []byte {
	return fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_%s_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`, kind)
}

// The relay sends the start's first request of kind to a subject only the test's responder
// hears, so the cluster never sees that send and the start passes only by sending it again.
// Without thaw every later send goes there too, and the responder, which answers only the first,
// stays subscribed: a request no one subscribes to draws "no responders" at once, which is
// neither 10008 nor a send left unanswered. The responder is on the relay's member, so its
// flushed subscription is there before the start's first send, with no route between them.
func startMeetingNoLeader(t *testing.T, cluster *testnats.Cluster, kind string, thaw bool, options ...ConnectOption) (*Client, error) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), "$JS.API.STREAM."+strings.ToUpper(kind)+"."+Stream)
	responder := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(responder.Close)
	redirected := "test.no-leader." + kind
	refused := make(chan struct{})
	sub, err := responder.Subscribe(redirected, func(msg *nats.Msg) {
		select {
		case <-refused:
			return
		default:
		}
		close(refused)
		_ = msg.Respond(noLeaderReply(kind))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	sends := 1
	if !thaw {
		sends = 1 << 20
	}
	relay.Misdirect(0, sends, redirected)

	logs := &logtest.Buffer{}
	type started struct {
		client *Client
		err    error
	}
	done := make(chan started, 1)
	// The test's give-up is the guard unless options set one, so a start a leader answers ends on
	// that answer and not at the bus's 36 s guard, which a loaded machine can pass first.
	options = slices.Concat([]ConnectOption{WithStartHangGuard(testwait.UntilGiveUp(t))}, options,
		[]ConnectOption{WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))})
	go func() {
		client, err := ConnectOwningStream([]string{relay.URL()}, options...)
		done <- started{client, err}
	}()
	result := testwait.Receive(t, "the start to return", done)
	if result.client != nil {
		t.Cleanup(result.client.Close)
	}
	select {
	case <-refused:
	default:
		t.Fatalf("the start returned before its %s drew the answer of a cluster with no JetStream leader: %v", kind, result.err)
	}
	if result.err == nil && !strings.Contains(logs.String(), noLeaderWaitLine) {
		t.Fatalf("the start whose %s drew 10008 logged no %q:\n%s", kind, noLeaderWaitLine, logs.String())
	}
	return result.client, result.err
}

func TestAStartWhoseCreateMeetsAClusterWithNoLeaderCreatesTheStreamOnceALeaderAnswers(t *testing.T) {
	t.Parallel()
	t.Run("a leader answers", func(t *testing.T) {
		t.Parallel()
		cluster, js := startClusterJetStream(t)
		if _, err := startMeetingNoLeader(t, cluster, "create", true, WithReplicas(1)); err != nil {
			t.Fatalf("the start whose create met 10008: %v", err)
		}
		if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 1 {
			t.Fatalf("the stream the start created has %d copies, want 1", info.Config.Replicas)
		}
	})
	t.Run("no leader answers", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		guard := 15 * time.Second
		_, err := startMeetingNoLeader(t, cluster, "create", false, WithReplicas(1), WithStartHangGuard(guard))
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

func TestAStartWhoseRaiseMeetsAClusterWithNoLeaderRaisesTheStreamOnceALeaderAnswers(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, WithReplicas(1))
	if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 1 {
		t.Fatalf("control: the first start left %d copies, want 1", info.Config.Replicas)
	}
	if _, err := startMeetingNoLeader(t, cluster, "update", true, WithReplicas(3)); err != nil {
		t.Fatalf("the start that raises the stream to three copies: %v", err)
	}
	if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 3 {
		t.Fatalf("the stream the start raised has %d copies, want 3", info.Config.Replicas)
	}
}

type noLeaderFirstReads struct {
	nats.JetStreamContext
	// Atomic because a read the wait abandons at its limit runs on beside the next one.
	reads atomic.Int32
}

func (r *noLeaderFirstReads) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if r.reads.Add(1) == 1 {
		return nil, &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotAvailable, Description: "JetStream system temporarily unavailable"}
	}
	return servingStreamInfo(stream), nil
}

func TestAWaitOnAStreamWhoseReadDrawsNoLeaderReadsItAgain(t *testing.T) {
	t.Parallel()
	for _, step := range []streamStep{afterCreate, afterRaise, afterOpen} {
		reads := &noLeaderFirstReads{}
		// Counted, so a read a loaded machine answers late is not abandoned at the first read
		// limit and read again, which would fail the count.
		if err := awaitStreamLeader(countedReads(t.Context()), slog.New(slog.DiscardHandler), reads, step, "KV_envoy_noleader_test"); err != nil {
			t.Fatalf("after %s: the wait = %v, want nil once a read finds the stream's leader serving", step, err)
		}
		if got := reads.reads.Load(); got != 2 {
			t.Fatalf("after %s: the wait read the stream %d times, want 2: the read that drew 10008 and the one after it", step, got)
		}
	}
}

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

func TestAStartWhoseMigrationPurgeMeetsNoLeaderRetriesIt(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	legacy := *streamCfg
	legacy.Subjects = slices.Concat(streamCarriedSubjects, roleLaneSubjects)
	legacy.Replicas = 1
	cluster.CreateStream(t, legacy)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(Stream, &nats.ConsumerConfig{
		Durable:       "legacy-consumer",
		FilterSubject: "notifications.>",
		AckPolicy:     nats.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("add legacy consumer: %v", err)
	}
	client, err := startMeetingNoLeader(t, cluster, "purge", true, WithReplicas(1))
	if err != nil {
		t.Fatalf("the start whose migration purge met 10008: %v", err)
	}
	if client == nil {
		t.Fatal("the start returned nil without an error")
	}
	if info := testnats.AwaitSettledStream(t, js, Stream); streamCapturesRoleLanes(info.Config.Subjects) {
		t.Fatalf("the stream carries %v after the start, want the role lanes migrated off", info.Config.Subjects)
	}
}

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
	responder := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(responder.Close)
	const redirected = "test.create-answered-no-leader"
	first := make(chan error, 1)
	ctx := testnats.Context(t)
	// The responder makes the redirected create itself before it answers 10008, so the call's
	// own create lands although its answer says JetStream had no leader.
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
