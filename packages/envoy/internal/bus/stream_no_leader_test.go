package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const noLeaderWaitLine = "envoy nats stream request answered that JetStream has no leader yet; sending it again"

func noLeaderReply(kind string) []byte {
	return fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_%s_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`, kind)
}

type noLeaderStart struct {
	kind  string
	relay *testnats.UnansweredRelay
	logs  *logtest.Buffer
	run   *running[*Client]
}

func beginMeetingNoLeader(t *testing.T, cluster *testnats.Cluster, kind string, redirects int, options ...ConnectOption) *noLeaderStart {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), "$JS.API.STREAM."+strings.ToUpper(kind)+"."+Stream)
	responder := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(responder.Close)
	redirected := "test.no-leader." + kind
	var refused atomic.Bool
	sub, err := responder.Subscribe(redirected, func(msg *nats.Msg) {
		if refused.CompareAndSwap(false, true) {
			_ = msg.Respond(noLeaderReply(kind))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	relay.Misdirect(0, redirects, redirected)

	logs := &logtest.Buffer{}
	options = answered(t, slices.Concat(options, []ConnectOption{WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))})...)
	return &noLeaderStart{kind: kind, relay: relay, logs: logs, run: runCall(func() (*Client, error) {
		return ConnectOwningStream([]string{relay.URL()}, options...)
	})}
}

func (s *noLeaderStart) await(t *testing.T) (*Client, error) {
	t.Helper()
	client, err := s.run.await(t, "the start to return")
	if client != nil {
		t.Cleanup(client.Close)
	}
	if err == nil && !strings.Contains(s.logs.String(), noLeaderWaitLine) {
		t.Fatalf("the start whose %s drew 10008 logged no %q:\n%s", s.kind, noLeaderWaitLine, s.logs.String())
	}
	return client, err
}

func startMeetingNoLeader(t *testing.T, cluster *testnats.Cluster, kind string, options ...ConnectOption) (*Client, error) {
	t.Helper()
	return beginMeetingNoLeader(t, cluster, kind, 1, options...).await(t)
}

func TestAStartWhoseCreateMeetsAClusterWithNoLeaderCreatesTheStreamOnceALeaderAnswers(t *testing.T) {
	t.Parallel()
	t.Run("a leader answers", func(t *testing.T) {
		t.Parallel()
		cluster, js := startClusterJetStream(t)
		if _, err := startMeetingNoLeader(t, cluster, "create", WithReplicas(1)); err != nil {
			t.Fatalf("the start whose create met 10008: %v", err)
		}
		if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 1 {
			t.Fatalf("the stream the start created has %d copies, want 1", info.Config.Replicas)
		}
	})
	t.Run("no leader answers", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		began := time.Now()
		fake := clocktest.New(began)
		start := beginMeetingNoLeader(t, cluster, "create", 1<<20, WithReplicas(1), WithClock(fake), WithStartHangGuard(startHangGuard))
		awaitSent(t, start.relay, 2, "the start to send its create again after the answer that JetStream has no leader")
		endsOnlyAt(t, fake, began.Add(startHangGuard), "the start's hang guard", start.run.done)
		_, err := start.await(t)
		var refusal *nats.APIError
		if !errors.Is(err, errHangGuard) || !errors.As(err, &refusal) || refusal.ErrorCode != nats.JSErrCodeJetStreamNotAvailable {
			t.Fatalf("the start on a cluster where no JetStream leader answered ended with %v, want its hang guard (%v) and the answer that JetStream has no leader (%d)", err, errHangGuard, nats.JSErrCodeJetStreamNotAvailable)
		}
	})
}

func TestAStartWhoseRaiseMeetsAClusterWithNoLeaderRaisesTheStreamOnceALeaderAnswers(t *testing.T) {
	t.Parallel()
	cluster, js := startClusterJetStream(t)
	startOnCluster(t, cluster, answered(t, WithReplicas(1))...)
	if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 1 {
		t.Fatalf("control: the first start left %d copies, want 1", info.Config.Replicas)
	}
	if _, err := startMeetingNoLeader(t, cluster, "update", WithReplicas(3)); err != nil {
		t.Fatalf("the start that raises the stream to three copies: %v", err)
	}
	if info := testnats.AwaitSettledStream(t, js, Stream); info.Config.Replicas != 3 {
		t.Fatalf("the stream the start raised has %d copies, want 3", info.Config.Replicas)
	}
}

func noLeaderError() error {
	return &nats.APIError{Code: 503, ErrorCode: nats.JSErrCodeJetStreamNotAvailable, Description: "JetStream system temporarily unavailable"}
}

type leaderlessThenSilent struct {
	calls    atomic.Int32
	silent   chan struct{}
	released chan struct{}
}

func newLeaderlessThenSilent(t *testing.T) *leaderlessThenSilent {
	l := &leaderlessThenSilent{silent: make(chan struct{}, 1), released: make(chan struct{})}
	t.Cleanup(func() { close(l.released) })
	return l
}

func (l *leaderlessThenSilent) answer() error {
	switch l.calls.Add(1) {
	case 1:
		return noLeaderError()
	case 2:
		l.silent <- struct{}{}
	}
	<-l.released
	return errors.New("the row ended")
}

type silentUpdates struct {
	nats.JetStreamContext
	*leaderlessThenSilent
}

func (js silentUpdates) UpdateStream(*nats.StreamConfig, ...nats.JSOpt) (*nats.StreamInfo, error) {
	return nil, js.answer()
}

func (js silentUpdates) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	return servingStreamInfo(stream), nil
}

type silentReads struct {
	nats.JetStreamContext
	*leaderlessThenSilent
}

func (js silentReads) StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error) {
	return nil, js.answer()
}

func TestAWaitThatEndsInSilenceNamesTheEarlierAnswerThatJetStreamHasNoLeader(t *testing.T) {
	t.Parallel()
	const stream = "KV_envoy_noleader_test"
	logger := slog.New(slog.DiscardHandler)
	for _, row := range []struct {
		name string
		wait func(ctx context.Context, answers *leaderlessThenSilent) error
	}{
		{"a request sent again", func(ctx context.Context, answers *leaderlessThenSilent) error {
			_, err := sentAgain(ctx, logger, "a request", func() (struct{}, error) { return struct{}{}, answers.answer() })
			return err
		}},
		{"a read sent again", func(ctx context.Context, answers *leaderlessThenSilent) error {
			_, err := readAgain(ctx, logger, "a read", readLimitOf(ctx), func() (struct{}, error) { return struct{}{}, answers.answer() })
			return err
		}},
		{"a request sent again on that answer alone", func(ctx context.Context, answers *leaderlessThenSilent) error {
			_, err := sentAgainWhile(ctx, logger, "a request", NoLeader, func() (struct{}, error) { return struct{}{}, answers.answer() })
			return err
		}},
		{"a stream's update", func(ctx context.Context, answers *leaderlessThenSilent) error {
			raise := func(current *nats.StreamInfo) (nats.StreamConfig, bool) { return current.Config, true }
			_, err := updateStream(ctx, logger, plainCalls{silentUpdates{leaderlessThenSilent: answers}}, servingStreamInfo(stream), raise, func(*nats.StreamInfo) bool { return false })
			return err
		}},
		{"the wait for a stream's leader", func(ctx context.Context, answers *leaderlessThenSilent) error {
			return awaitStreamLeader(countedReads(ctx), logger, silentReads{leaderlessThenSilent: answers}, afterOpen, stream)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := newLeaderlessThenSilent(t)
			ctx, end := context.WithCancelCause(withLeaderWait(context.Background(), nil))
			defer end(nil)
			run := runCall(func() (struct{}, error) { return struct{}{}, row.wait(ctx, answers) })
			testwait.Receive(t, "the request after the answer that JetStream has no leader", answers.silent)
			end(errHangGuard)
			if _, err := run.await(t, "the wait to end with its context"); !errors.Is(err, errHangGuard) || !NoLeader(err) {
				t.Fatalf("the wait ended with %v, want its context's end (%v) and the earlier answer (%d)", err, errHangGuard, nats.JSErrCodeJetStreamNotAvailable)
			}
		})
	}
}

func TestARequestSentAgainOnNoLeaderAloneEndsAtALostAnswer(t *testing.T) {
	t.Parallel()
	sends := 0
	_, err := sentAgainWhile(withLeaderWait(testwait.Context(t), nil), slog.New(slog.DiscardHandler), "a request", NoLeader, func() (struct{}, error) {
		if sends++; sends == 1 {
			return struct{}{}, noLeaderError()
		}
		return struct{}{}, nats.ErrTimeout
	})
	if sends != 2 || !errors.Is(err, nats.ErrTimeout) || !NoLeader(err) {
		t.Fatalf("the request made %d sends and ended with %v, want two, and the lost answer with the earlier one that JetStream has no leader", sends, err)
	}
}

type newerWriteDuringMigration struct {
	nats.JetStreamContext
	purges, updates atomic.Int32
}

func (js *newerWriteDuringMigration) PurgeStream(name string, opts ...nats.JSOpt) error {
	if js.purges.Add(1) > 1 {
		return js.JetStreamContext.PurgeStream(name, opts...)
	}
	newer := &newerWriteDuringLostUpdateJetStream{JetStreamContext: js.JetStreamContext}
	if _, err := newer.UpdateStream(&nats.StreamConfig{Name: name}); !errors.Is(err, nats.ErrTimeout) {
		return err
	}
	return noLeaderError()
}

func (js *newerWriteDuringMigration) UpdateStream(config *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.updates.Add(1)
	return js.JetStreamContext.UpdateStream(config, opts...)
}

func TestAMigrationSentAgainLeavesTheStreamThatANewerBuildWroteMeanwhile(t *testing.T) {
	t.Parallel()
	js, _ := streamTestJetStream(t)
	own := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	legacy := own
	legacy.Subjects = slices.Concat(streamCarriedSubjects, roleLaneSubjects)
	if _, err := js.AddStream(&legacy); err != nil {
		t.Fatalf("make the stream with the role lanes: %v", err)
	}
	refused := &newerWriteDuringMigration{JetStreamContext: js}
	if _, err := ensureStreamWithConfig(countedReads(withLeaderWait(answeredStart(t), nil)), slog.New(slog.DiscardHandler), plainCalls{refused}, heldNoConsumer, &own, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the start whose migration met 10008 while a newer build wrote the stream = %v, want nil", err)
	}
	if purges, updates := refused.purges.Load(), refused.updates.Load(); purges != 1 || updates != 0 {
		t.Fatalf("the start sent %d purges and %d updates, want the refused purge alone: the stream is a newer build's by the time that the migration would be sent again", purges, updates)
	}
	got := deployedStream(t, js).Config
	if want := strconv.Itoa(streamConfigGeneration + 1); got.Metadata[streamGenerationKey] != want || got.MaxAge != newerBuildMaxAge {
		t.Fatalf("the stream carries generation %q and age %s, want the newer build's %s and %s", got.Metadata[streamGenerationKey], got.MaxAge, want, newerBuildMaxAge)
	}
}

type newerWriteDuringLeaderWait struct {
	nats.JetStreamContext
	found, newer   nats.StreamConfig
	reads, updates atomic.Int32
}

func (js *newerWriteDuringLeaderWait) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	info := servingStreamInfo(stream)
	switch js.reads.Add(1) {
	case 1:
		info.Config, info.Cluster = js.found, &nats.ClusterInfo{}
	case 2:
		return nil, noLeaderError()
	default:
		info.Config = js.newer
	}
	return info, nil
}

func (js *newerWriteDuringLeaderWait) UpdateStream(config *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.updates.Add(1)
	return &nats.StreamInfo{Config: *config}, nil
}

func TestAStartThatWaitsForTheStreamsLeaderLeavesWhatANewerBuildWroteMeanwhile(t *testing.T) {
	t.Parallel()
	own := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	js := &newerWriteDuringLeaderWait{found: own, newer: own}
	js.found.MaxAge = own.MaxAge / 2
	js.newer.MaxAge, js.newer.Metadata = newerBuildMaxAge, map[string]string{streamGenerationKey: strconv.Itoa(streamConfigGeneration + 1)}
	if _, err := ensureStreamWithConfig(countedReads(withLeaderWait(answeredStart(t), nil)), slog.New(slog.DiscardHandler), plainCalls{js}, heldNoConsumer, &own, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the start that waited for the stream's leader = %v, want nil", err)
	}
	if updates := js.updates.Load(); updates != 0 || js.reads.Load() != 3 {
		t.Fatalf("the start sent %d updates after %d reads, want none after three: the read that ended the wait found a newer build's stream", updates, js.reads.Load())
	}
}

func TestAStartThatWaitsForTheStreamsLeaderChecksTheRetentionThatItsLastReadFound(t *testing.T) {
	t.Parallel()
	own := parseConnectOptions([]ConnectOption{WithReplicas(3)}).streamConfig()
	own.AllowMsgTTL = true
	js := &newerWriteDuringLeaderWait{found: own, newer: own}
	js.newer.Retention, js.newer.Metadata = nats.InterestPolicy, map[string]string{streamGenerationKey: strconv.Itoa(streamConfigGeneration - 1)}
	_, err := ensureStreamWithConfig(countedReads(withLeaderWait(answeredStart(t), nil)), slog.New(slog.DiscardHandler), plainCalls{js}, heldNoConsumer, &own, capsAnUnsetStream, atStart)
	if err == nil || !strings.Contains(err.Error(), "requires Limits retention") {
		t.Fatalf("the start that needs message TTLs, whose wait for a leader ended on a stream with interest retention = %v, want its refusal", err)
	}
	if updates := js.updates.Load(); updates != 0 {
		t.Fatalf("the start that refused the stream's retention sent %d updates, want none", updates)
	}
}

type changedWhileLeaderless struct {
	nats.JetStreamContext
	refusedAt, readAt time.Time
	sent              []nats.StreamConfig
}

func (js *changedWhileLeaderless) UpdateStream(config *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.sent = append(js.sent, *config)
	if len(js.sent) == 1 {
		js.refusedAt = time.Now()
		return nil, noLeaderError()
	}
	return &nats.StreamInfo{Config: *config}, nil
}

func (js *changedWhileLeaderless) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.readAt = time.Now()
	info := servingStreamInfo(stream)
	info.Config.Description = "another build's"
	return info, nil
}

func TestAnUpdateThatMeetsNoLeaderIsSentAgainFromAReadMadeAfterItsWait(t *testing.T) {
	t.Parallel()
	js := &changedWhileLeaderless{}
	raise := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		raised := current.Config
		raised.Replicas = 5
		return raised, true
	}
	if _, err := updateStream(countedReads(withLeaderWait(testwait.Context(t), nil)), slog.New(slog.DiscardHandler), plainCalls{js}, servingStreamInfo("KV_envoy_noleader_test"), raise, func(*nats.StreamInfo) bool { return false }); err != nil {
		t.Fatalf("the update that met 10008 once: %v", err)
	}
	if waited := js.readAt.Sub(js.refusedAt); waited < noLeaderInterval {
		t.Fatalf("the update read the stream %s after the answer that JetStream has no leader, want the read after the wait of %s", waited, noLeaderInterval)
	}
	if len(js.sent) != 2 || js.sent[1].Description != "another build's" || js.sent[1].Replicas != 5 {
		t.Fatalf("the update sent %+v, want a second send made from the read before it", js.sent)
	}
}

func TestACreateWhoseReadOfTheStreamItFoundMeetsNoLeaderAnswersThat(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "envoy_create_meets_no_leader"
	if _, err := js.AddStream(&nats.StreamConfig{Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("make the bucket's stream with other settings: %v", err)
	}
	reads := &noLeaderFirstReads{JetStreamContext: js}
	ctx := withLeaderWait(testwait.Context(t), nil)
	answer, err := createBucketStream(ctx, conn, reads, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if !errors.Is(err, nats.ErrStreamNameAlreadyInUse) || answer.stream == nil {
		t.Fatalf("control: the create of a stream made with other settings = %v, want %v", err, nats.ErrStreamNameAlreadyInUse)
	}
	if err := updateInUseBucketStream(ctx, slog.New(slog.DiscardHandler), reads, answer.stream, err); !NoLeader(err) {
		t.Fatalf("the in-use create whose read met 10008 = %v; want that answer, so the create is sent again", err)
	}
}

type noLeaderFirstReads struct {
	nats.JetStreamContext
	reads atomic.Int32
}

func (r *noLeaderFirstReads) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if r.reads.Add(1) == 1 {
		return nil, noLeaderError()
	}
	return servingStreamInfo(stream), nil
}

func TestAWaitOnAStreamWhoseReadDrawsNoLeaderReadsItAgain(t *testing.T) {
	t.Parallel()
	for _, step := range []streamStep{afterCreate, afterRaise, afterOpen} {
		reads := &noLeaderFirstReads{}
		if err := awaitStreamLeader(countedReads(withLeaderWait(t.Context(), nil)), slog.New(slog.DiscardHandler), reads, step, "KV_envoy_noleader_test"); err != nil {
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
		if got := NoLeader(row.err); got != row.want {
			t.Errorf("%s: NoLeader(%v) = %t, want %t", row.name, row.err, got, row.want)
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
	start := beginMeetingNoLeader(t, cluster, "purge", 1, WithReplicas(1))
	if client, err := start.await(t); client == nil || err != nil {
		t.Fatalf("the start whose migration purge met 10008 returned a client = %t and %v, want a client and no error", client != nil, err)
	}
	if purges, want := start.relay.Sent(), 1+2*len(roleLaneSubjects); purges < want {
		t.Fatalf("the start sent %d purges, want at least %d: the refused one, each role lane's when the migration was sent again, and each once more after the update", purges, want)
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
	logs := captureLogs()
	client, err := Connect([]string{relay.URL()}, answered(t, WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := jetStreamOn(conn, untilGiveUp(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })
	responder := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(responder.Close)
	const redirected = "test.create-answered-no-leader"
	first := make(chan error, 1)
	ctx := withLeaderWait(testnats.Context(t), nil)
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
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	relay.Misdirect(0, 1, redirected)
	_, err = CreateMissingCopiedBucket(withWaitClock(ctx, clocktest.New(time.Now())), conn, js, SessionBucket, 3)
	if firstErr := testwait.Receive(t, "the first create to land before the 10008 answer", first); firstErr != nil {
		t.Fatalf("control: first create: %v", firstErr)
	}
	if !errors.Is(err, ErrBucketExists) || !errors.Is(err, ErrStreamCreateSent) {
		t.Fatalf("create after 10008 = %v, want ErrBucketExists marked ErrStreamCreateSent", err)
	}
	if sends := relay.Sent(); sends < 2 {
		t.Fatalf("creates sent = %d, want the redirected create and a retry", sends)
	}
	if answers := logs.recordsWithMsg(t, noLeaderWaitLine); len(answers) == 0 {
		t.Fatalf("the create logged no %q: the client never read the 10008", noLeaderWaitLine)
	}
}

type noLeaderFirstStreamRead struct {
	nats.JetStreamContext
	reads atomic.Int32
}

func (js *noLeaderFirstStreamRead) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.reads.Add(1) == 1 {
		return nil, noLeaderError()
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

func TestAStartWhoseFirstStreamReadDrawsNoLeaderReadsTheStreamAgain(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reads := &noLeaderFirstStreamRead{JetStreamContext: js}
	own := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	if _, err := ensureStreamWithConfig(withLeaderWait(answeredStart(t), nil), slog.New(slog.DiscardHandler), plainCalls{reads}, heldNoConsumer, &own, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the start whose first read of the stream drew 10008 = %v, want the stream made once a read answers", err)
	}
	if got := reads.reads.Load(); got < 2 {
		t.Fatalf("the start read the stream %d times, want the read that drew 10008 and one after it", got)
	}
	if info := deployedStream(t, js); info.Config.Name != Stream {
		t.Fatalf("the start left the stream %q, want %s", info.Config.Name, Stream)
	}
}

func TestAReadThatDrawsNoLeaderReadsAgainUntilTheLeaderAnswers(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	ctx := withReadLimit(withWaitClock(withLeaderWait(testwait.Context(t), nil), fake))
	var reads atomic.Int32
	_, err := readAgain(ctx, slog.New(slog.DiscardHandler), "a read", readLimitOf(ctx), func() (struct{}, error) {
		fake.StepWall(2 * time.Second)
		if reads.Add(1) < 5 {
			return struct{}{}, noLeaderError()
		}
		return struct{}{}, nil
	})
	if err != nil || reads.Load() != 5 {
		t.Fatalf("a read whose leader answered after 8s of 10008 made %d reads and answered %v, want five and the leader's answer", reads.Load(), err)
	}
}

func TestAReadThatDrawsNoLeaderUntilItsGuardEndsNamesTheAnswerAndTheGuard(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	guarded, cancel := hangGuard(withLeaderWait(testwait.Context(t), nil), 3*time.Second)
	defer cancel()
	ctx := withReadLimit(withWaitClock(guarded, fake))
	var reads atomic.Int32
	_, err := readAgain(ctx, slog.New(slog.DiscardHandler), "a read", readLimitOf(ctx), func() (struct{}, error) {
		reads.Add(1)
		fake.StepWall(2 * time.Second)
		return struct{}{}, noLeaderError()
	})
	if !NoLeader(err) || !errors.Is(err, errHangGuard) || reads.Load() < 5 {
		t.Fatalf("a read that drew 10008 until its guard ended made %d reads and answered %v, want at least five and an error that names both the answer and the guard", reads.Load(), err)
	}
}

type noLeaderReads struct {
	nats.JetStreamContext
	reads atomic.Int32
}

func (js *noLeaderReads) StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.reads.Add(1)
	return nil, noLeaderError()
}

func (js *noLeaderReads) KeyValue(string) (nats.KeyValue, error) {
	js.reads.Add(1)
	return nil, noLeaderError()
}

func TestAReadThatNoCallerWaitsOnReturnsTheFirstNoLeaderAnswer(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	for _, row := range []struct {
		name string
		read func(ctx context.Context, js nats.JetStreamContext) error
	}{
		{"a read", func(ctx context.Context, js nats.JetStreamContext) error {
			_, err := readAgain(ctx, logger, "a read", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
			return err
		}},
		{"the wait for a stream's leader", func(ctx context.Context, js nats.JetStreamContext) error {
			return awaitStreamLeader(ctx, logger, js, afterCreate, Stream)
		}},
		{"a bucket's raise of its age", func(ctx context.Context, js nats.JetStreamContext) error {
			return RaiseMaxAge(ctx, conn, js, "raised", time.Hour)
		}},
		{"a bucket's open on a connection of no client", func(ctx context.Context, js nats.JetStreamContext) error {
			_, err := EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: "lease", History: 1, Storage: nats.MemoryStorage})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
			defer cancel()
			reads := &noLeaderReads{JetStreamContext: js}
			err := row.read(ctx, reads)
			if !NoLeader(err) || reads.reads.Load() != 1 {
				t.Fatalf("%s that no caller waits on made %d reads and answered %v, want one and the 10008 itself, so that its caller reads the cluster's state", row.name, reads.reads.Load(), err)
			}
		})
	}
}

type lostAnswerUpdates struct {
	nats.JetStreamContext
	leaderless     bool
	onLost, onRead func()
	mu             sync.Mutex
	stored         nats.StreamConfig
	updates, reads int
}

func (js *lostAnswerUpdates) UpdateStream(config *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.mu.Lock()
	js.stored = *config
	js.updates++
	js.mu.Unlock()
	if js.onLost != nil {
		js.onLost()
	}
	return nil, nats.ErrTimeout
}

func (js *lostAnswerUpdates) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.onRead != nil {
		js.onRead()
	}
	js.mu.Lock()
	js.reads++
	reads, stored := js.reads, js.stored
	js.mu.Unlock()
	if js.leaderless && reads == 1 {
		return nil, noLeaderError()
	}
	info := servingStreamInfo(stream)
	info.Config = stored
	return info, nil
}

func (js *lostAnswerUpdates) counts() (updates, reads int) {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.updates, js.reads
}

func raisedToFive(current *nats.StreamInfo) (nats.StreamConfig, bool) {
	raised := current.Config
	raised.Replicas = 5
	return raised, true
}

func holdsFive(again *nats.StreamInfo) bool { return again.Config.Replicas == 5 }

func TestAnUpdateWhoseAnswerIsLostReadsTheStreamAgainThroughNoLeader(t *testing.T) {
	t.Parallel()
	js := &lostAnswerUpdates{leaderless: true}
	if _, err := updateStream(countedReads(withLeaderWait(testwait.Context(t), nil)), slog.New(slog.DiscardHandler), plainCalls{js}, servingStreamInfo("KV_envoy_readback_test"), raisedToFive, holdsFive); err != nil {
		t.Fatalf("the update whose answer was lost, and whose read after it drew 10008 once = %v, want nil: the next read finds the update stored", err)
	}
	if updates, reads := js.counts(); updates != 1 || reads != 2 {
		t.Fatalf("the update sent %d updates and %d reads, want one update and two reads: the read that drew 10008 and the one that found the update", updates, reads)
	}
}

func TestAnUpdateWhoseAnswerIsLostIsReadBackBeforeItWaits(t *testing.T) {
	t.Parallel()
	errWaitEnded := errors.New("the caller's wait ended")
	ctx, end := context.WithCancelCause(countedReads(withLeaderWait(testwait.Context(t), nil)))
	defer end(nil)
	var late atomic.Pointer[time.Timer]
	js := &lostAnswerUpdates{
		onLost: func() { late.Store(time.AfterFunc(bucketAppliedInterval*4/5, func() { end(errWaitEnded) })) },
		onRead: func() {
			if timer := late.Load(); timer != nil {
				timer.Stop()
			}
		},
	}
	if _, err := updateStream(ctx, slog.New(slog.DiscardHandler), plainCalls{js}, servingStreamInfo("KV_envoy_readback_test"), raisedToFive, holdsFive); err != nil {
		t.Fatalf("the update whose answer was lost, whose caller's wait ends %s later = %v, want nil: a read at once finds the update stored", bucketAppliedInterval*4/5, err)
	}
	if updates, reads := js.counts(); updates != 1 || reads != 1 {
		t.Fatalf("the update sent %d updates and %d reads, want one of each", updates, reads)
	}
}
