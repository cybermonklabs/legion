package bus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func freshSubjectsClient(t *testing.T, options ...ConnectOption) (*Client, nats.JetStreamContext, string) {
	t.Helper()
	uri := testnats.URL(t)
	client, js := freshSubjectsClientVia(t, uri, uri, options...)
	return client, js, uri
}

func freshSubjectsClientVia(t *testing.T, uri, dial string, options ...ConnectOption) (*Client, nats.JetStreamContext) {
	t.Helper()
	js := rawJetStream(t, uri)
	current := *streamCfg
	current.Replicas = 1
	current.Metadata = map[string]string{generationKey: "1"}
	if _, err := js.AddStream(&current); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	client, err := Connect([]string{dial}, append([]ConnectOption{startDeadline(t), WithStreamSubjectsRefresh(time.Hour)}, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client the connect returned is not connected")
	}
	if !client.readDeployedSubjects(context.Background(), conn, untilGiveUp(t)) {
		t.Fatal("the client's read of the stream's subjects was refused")
	}
	return client, js
}

func streamInfoReads(t *testing.T, client *Client, uri string) func() int {
	t.Helper()
	watcher := testnats.Connect(t, uri, nats.Name("stream-info-watcher"))
	t.Cleanup(watcher.Close)
	reads, err := watcher.SubscribeSync(streamInfoSubject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", streamInfoSubject, err)
	}
	marker := nats.NewInbox()
	markers := make(chan *nats.Msg, 1)
	if _, err := watcher.ChanSubscribe(marker, markers); err != nil {
		t.Fatalf("subscribe to the count's marker %s: %v", marker, err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watcher's subscriptions: %v", err)
	}
	return func() int {
		t.Helper()
		conn := client.ConnectedConn()
		if conn == nil {
			t.Fatal("the client holds no connection to send the count's marker on")
		}
		if err := conn.Publish(marker, nil); err != nil {
			t.Fatalf("send the count's marker on the client's connection: %v", err)
		}
		testwait.Receive(t, "the count's marker, sent on the client's connection, at the watcher", markers)
		pending, _, err := reads.Pending()
		if err != nil {
			t.Fatalf("count the reads: %v", err)
		}
		for range pending {
			if _, err := reads.NextMsgWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("take a counted read: %v", err)
			}
		}
		return pending
	}
}

func judgeAtOnce(client *Client, topic string, n int) ([]bool, time.Duration) {
	release := make(chan struct{})
	answers := make([]bool, n)
	var wg sync.WaitGroup
	for i := range n {
		ask := client.AskDeployedSubjects()
		wg.Go(func() {
			<-release
			answers[i] = ask.Uncaptured(context.Background(), topic)
		})
	}
	began := time.Now()
	close(release)
	wg.Wait()
	return answers, time.Since(began)
}

func lastReread(client *Client) (started, ended time.Time) {
	client.subjectsRereadMu.Lock()
	defer client.subjectsRereadMu.Unlock()
	return client.subjectsRereadStarted, client.subjectsRereadAt
}

func rereadInFlight(client *Client) chan struct{} {
	client.subjectsRereadMu.Lock()
	defer client.subjectsRereadMu.Unlock()
	return client.subjectsRereading
}

// If this test fails because it is brittle, delete it.
func TestABurstOfUncapturedJudgementsReadsTheDeployedSubjectsOncePerGap(t *testing.T) {
	t.Parallel()
	const (
		uncaptured = "notifications.nostream.burst"
		captured   = "notifications.team.burst"
		burst      = 20
	)
	if StreamCaptures(uncaptured) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream captures", uncaptured)
	}
	client, _, uri := freshSubjectsClient(t, answered(t)...)
	reads := streamInfoReads(t, client, uri)

	answers, _ := judgeAtOnce(client, captured, burst)
	if slices.Contains(answers, true) {
		t.Fatalf("judgements of %s answered %v, want none uncaptured", captured, answers)
	}
	if n := reads(); n != 0 {
		t.Fatalf("%d judgements of %s, which the stream captures, sent %d reads of the stream's subjects, want none", burst, captured, n)
	}

	answers, took := judgeAtOnce(client, uncaptured, burst)
	if slices.Contains(answers, false) {
		t.Fatalf("judgements of %s answered %v, want all uncaptured", uncaptured, answers)
	}
	if n := reads(); n != 1 {
		t.Fatalf("%d judgements of %s at once, in %s, sent %d reads of the stream's subjects, want 1", burst, uncaptured, took.Round(time.Microsecond), n)
	}
	_, ended := lastReread(client)
	t.Logf("%d judgements of %s at once took %s and sent one read of the stream's subjects", burst, uncaptured, took.Round(time.Microsecond))

	answers, took = judgeAtOnce(client, uncaptured, burst)
	if slices.Contains(answers, false) {
		t.Fatalf("judgements of %s asked inside the gap answered %v, want all uncaptured", uncaptured, answers)
	}
	if n := reads(); n != 1 {
		t.Fatalf("%d judgements of %s asked inside %s of the last read sent %d reads, want 1, which they share", burst, uncaptured, streamSubjectsRereadGap, n)
	}
	started, _ := lastReread(client)
	if gap := started.Sub(ended); gap < streamSubjectsRereadGap {
		t.Fatalf("the read the judgements asked inside the gap waited for started %s after the last one ended, under %s", gap, streamSubjectsRereadGap)
	}
	t.Logf("%d judgements asked inside the gap took %s and shared one read, started %s after the last one ended", burst, took.Round(time.Microsecond), started.Sub(ended).Round(time.Microsecond))
}

func TestAnUncapturedJudgementReadsASubjectAddedSinceTheLastRead(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, _ := freshSubjectsClient(t, answered(t)...)
	addNewerSubject(t, js)
	if client.DeployedStreamCaptures(topic) {
		t.Fatalf("the client judged %s captured before reading the stream's subjects again; the row needs a stale read", topic)
	}
	if client.AskDeployedSubjects().Uncaptured(context.Background(), topic) {
		t.Fatalf("Uncaptured(%s) = true after the stream added notifications.x.>", topic)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after the fresh read: the read was not kept", topic)
	}
}

const (
	newerSubject = "notifications.x.>"
	newerTopic   = "notifications.x.y"
)

func requireOnlyNewerCaptures(t *testing.T) {
	t.Helper()
	if StreamCaptures(newerTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic only a newer build's subject captures", newerTopic)
	}
}

func addNewerSubject(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	newer := *streamCfg
	newer.Replicas = 1
	newer.Subjects = append(slices.Clone(streamCarriedSubjects), newerSubject)
	newer.Metadata = map[string]string{generationKey: "2"}
	if _, err := js.UpdateStream(&newer); err != nil {
		t.Fatalf("the newer build adds its subject: %v", err)
	}
}

func TestASubjectsReadThatEndsAfterALaterOneKeepsTheLaterOnesSubjects(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, _ := freshSubjectsClient(t, answered(t)...)
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	held, release := make(chan struct{}), make(chan struct{})
	releaseR1 := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseR1)
	var holding atomic.Bool
	holding.Store(true)
	client.beforeSubjectsKept = func() {
		if holding.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
	}
	r1 := make(chan struct{})
	r1Wait := testwait.UntilGiveUp(t)
	go func() {
		defer close(r1)
		client.readDeployedSubjects(context.Background(), conn, r1Wait)
	}()
	testwait.Receive(t, "the periodic read of the stream's subjects to reach the moment before it keeps them", held)

	addNewerSubject(t, js)
	if client.AskDeployedSubjects().Uncaptured(context.Background(), topic) {
		t.Fatalf("Uncaptured(%s) = true after the newer build added notifications.x.>", topic)
	}
	r2 := client.deployedSubjects.Load()
	if !slices.Contains(r2.subjects, newerSubject) {
		t.Fatalf("the fresh read kept %v, without notifications.x.>", r2.subjects)
	}

	releaseR1()
	testwait.Receive(t, "the periodic read to end once released", r1)
	if kept := client.deployedSubjects.Load(); kept != r2 {
		t.Fatalf("after the periodic read that started first ended last, the client keeps %v (read %d), not the fresh read's %v (read %d)",
			kept.subjects, kept.seq, r2.subjects, r2.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after the periodic read that started first ended last", topic)
	}
}

func TestASubjectsReadThatStartsAfterTheKeptOneReplacesIt(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, _ := freshSubjectsClient(t)
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	first := client.subjectsReadSeq.Load() + 1
	if !client.readDeployedSubjects(context.Background(), conn, testwait.UntilGiveUp(t)) {
		t.Fatal("the first read of the stream's subjects was refused")
	}
	r1 := client.deployedSubjects.Load()
	if r1.seq != first {
		t.Fatalf("after the first read, numbered %d, the client keeps read %d: the first read's answer was not kept", first, r1.seq)
	}
	if slices.Contains(r1.subjects, newerSubject) {
		t.Fatalf("the first read kept %v before the newer build added notifications.x.>", r1.subjects)
	}

	addNewerSubject(t, js)
	if !client.readDeployedSubjects(context.Background(), conn, testwait.UntilGiveUp(t)) {
		t.Fatal("the second read of the stream's subjects was refused")
	}
	r2 := client.deployedSubjects.Load()
	if r2 == r1 || !slices.Contains(r2.subjects, newerSubject) {
		t.Fatalf("the read that started after the kept one (read %d) ended keeps %v (read %d), without notifications.x.>",
			r1.seq, r2.subjects, r2.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after a read that started after the kept one", topic)
	}
}

func TestAPublishJudgesItsTransportOnAFreshReadOfTheSubjects(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, uri := freshSubjectsClient(t, answered(t, acknowledgementsUntilTheGiveUp(t))...)
	reads := streamInfoReads(t, client, uri)
	addNewerSubject(t, js)
	kept := client.deployedSubjects.Load()
	if kept == nil {
		t.Fatal("the client holds no read of the stream's subjects; the row needs the one made at its connect")
	}
	if slices.Contains(kept.subjects, newerSubject) || !client.UsesCoreTransport(topic) {
		t.Fatalf("the client holds %v and judges %s core %t before the publish; the row needs the subjects read at its connect, without notifications.x.>",
			kept.subjects, topic, client.UsesCoreTransport(topic))
	}
	if n := reads(); n != 0 {
		t.Fatalf("the stream's subjects were read %d times since the newer build added notifications.x.>; the row needs none before the publish", n)
	}

	envelope := contracts.Envelope{
		EventID:        "evt-fresh-transport",
		Source:         "dispatch",
		Topic:          topic,
		DedupeKey:      "dispatch.fresh-transport.1",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a topic only a subject added since the client's last read captures",
		TraceID:        "trace-fresh-transport",
	}
	publish := func() bool {
		t.Helper()
		duplicate, err := client.PublishReportingDuplicateWithin(testwait.Context(t), envelope)
		if err != nil {
			t.Fatalf("publish on %s: %v", topic, err)
		}
		return duplicate
	}
	if publish() {
		t.Fatalf("the first publish on %s reported a duplicate", topic)
	}
	msgID := ForwardMsgID(envelope.DedupeKey, topic)
	stored, err := js.GetLastMsg(Stream, topic)
	if err != nil {
		t.Fatalf("the stream holds no message on %s after a publish that answered success (%v): no acknowledgement confirmed the store, as none does for a publish sent over core NATS", topic, err)
	}
	if got := stored.Header.Get(nats.MsgIdHdr); got != msgID {
		t.Fatalf("the stream stored the publish on %s under Nats-Msg-Id %q, want %q: the publish went over core NATS on the client's stale subjects, which carries no MsgId and draws no acknowledgement, not through JetStream",
			topic, got, msgID)
	}
	if !publish() {
		t.Fatalf("the repeat of the publish on %s reported no duplicate of Nats-Msg-Id %q", topic, msgID)
	}
	info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: topic})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if got := info.State.Subjects[topic]; got != 1 {
		t.Fatalf("the stream holds %d messages on %s after a publish and its repeat, want 1", got, topic)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // after the reread clock moves, the judgement must return within 2 * firstStreamSubjectsRead on the wall clock.
func TestAPublishsTransportDoesNotWaitOnAnUnansweredSubjectsRead(t *testing.T) {
	const uncaptured = "notifications.nostream.inflight"
	if StreamCaptures(uncaptured) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream captures", uncaptured)
	}
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	rereadStart := time.Now()
	rereads := clocktest.New(rereadStart)
	client, _ := freshSubjectsClientVia(t, uri, relay.URL(), WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))), WithSubjectsRereadClock(rereads))
	relay.Arm(1)
	waiting := make(chan bool, 1)
	go func() { waiting <- client.AskDeployedSubjects().Uncaptured(context.Background(), uncaptured) }()
	testnats.AwaitSent(t, relay, 1, "the judgement that started the read (its answer: whether no stream captures "+uncaptured+")", waiting)
	inFlight := rereadInFlight(client)
	if inFlight == nil {
		t.Fatal("the judgement's read of the stream's subjects reached the relay and is not in flight; the row needs it in flight")
	}

	envelope := contracts.Envelope{
		EventID:        "evt-transport-in-flight",
		Source:         "dispatch",
		Topic:          uncaptured,
		DedupeKey:      "dispatch.transport-in-flight.1",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a topic no stream captures, published while a read of the subjects goes unanswered",
		TraceID:        "trace-transport-in-flight",
	}
	if _, err := client.PublishReportingDuplicateWithin(testwait.Context(t), envelope); err != nil {
		t.Fatalf("publish on %s: %v", uncaptured, err)
	}
	if rereadInFlight(client) != inFlight {
		t.Fatalf("the judgement's read of the stream's subjects ended before the publish on %s returned: its transport waited on the unanswered read in flight", uncaptured)
	}
	select {
	case answer := <-waiting:
		t.Fatalf("the judgement that started the read answered %t before the publish returned; the row needs that read still in flight", answer)
	default:
	}
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the stream's subjects were read %d times, want only the one in flight: the publish's transport read them again", sent)
	}
	readBound := rereadStart.Add(firstStreamSubjectsRead)
	rereads.AwaitArmedAt(t, "the bound of the judgement's read, on the reread clock (WithSubjectsRereadClock)", readBound)
	rereads.Set(readBound)
	select {
	case answer := <-waiting:
		if answer {
			t.Fatalf("the judgement of %s whose read went unanswered answered uncaptured, on no read made after it asked", uncaptured)
		}
	case <-time.After(2 * firstStreamSubjectsRead):
		t.Fatalf("the judgement of %s did not end within twice the read's own bound of %s", uncaptured, firstStreamSubjectsRead)
	}
}

// If this test fails because it is brittle, delete it.
func TestASubjectsReadBegunUnderTheConnectionLockLandsForThePublishThatJoinsIt(t *testing.T) {
	t.Parallel()
	const (
		topic      = newerTopic
		uncaptured = "notifications.nostream.held"
	)
	requireOnlyNewerCaptures(t)
	if StreamCaptures(uncaptured) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream captures", uncaptured)
	}
	uri := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, uri)
	rereads := clocktest.New(time.Now())
	client, js := freshSubjectsClientVia(t, uri, hold.URL(), WithSubjectsRereadClock(movedAtTheGiveUp(t, rereads)))
	reads := streamInfoReads(t, client, uri)
	addNewerSubject(t, js)
	atConnect := client.deployedSubjects.Load()
	if atConnect == nil || slices.Contains(atConnect.subjects, newerSubject) || !client.UsesCoreTransport(topic) {
		t.Fatalf("the client holds %+v and judges %s core %t; the row needs the subjects it read at its connect, without notifications.x.>",
			atConnect, topic, client.UsesCoreTransport(topic))
	}
	if n := reads(); n != 0 {
		t.Fatalf("the stream's subjects were read %d times since the newer build added notifications.x.>; the row needs none before the hold", n)
	}
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	type reread struct {
		reading chan struct{}
		seq     uint64
		started time.Time
	}
	inFlight := func() reread {
		client.subjectsRereadMu.Lock()
		defer client.subjectsRereadMu.Unlock()
		return reread{reading: client.subjectsRereading, seq: client.subjectsRereadSeq, started: client.subjectsRereadStarted}
	}

	release := hold.HoldWriteLock(t, conn)
	if t.Failed() {
		return
	}
	ctx := testwait.Context(t)
	judged := make(chan bool, 1)
	go func() { judged <- client.AskDeployedSubjects().Uncaptured(ctx, uncaptured) }()
	held := testwait.Until(t, "the judgement's read of the stream's subjects to start", func() (reread, bool) {
		read := inFlight()
		return read, read.reading != nil
	})
	if armed := rereads.Armed(); len(armed) != 0 {
		t.Fatalf("the reread clock holds deadlines %v before the row moves it; the row needs the read's bound armed only once the lock is let go", armed)
	}
	rereads.Advance(firstStreamSubjectsRead)
	ending, end := context.WithCancel(ctx)
	defer end()
	ended := parkedInJoin(t, "the transport of the publish whose context ends", func() bool { return client.PublishTakesJetStream(ending, topic) })
	joined := parkedInJoin(t, "the transport of the publish that waits", func() bool { return client.PublishTakesJetStream(ctx, topic) })

	end()
	if testwait.Receive(t, "the transport of the publish whose context ended while the lock was held", ended) {
		t.Fatalf("the publish's transport whose context ended while nats.go's connection lock was held answered JetStream for %s; the read it joined had not landed", topic)
	}
	testnats.RequireLockHeld(t, conn)
	if now := inFlight(); now.reading != held.reading {
		t.Fatalf("the read numbered %d ended while nats.go's connection lock was held; the row needs it in flight until the lock is let go", held.seq)
	}

	release()
	if !testwait.Receive(t, "the transport of the publish that joined the read, once the lock was let go", joined) {
		kept := client.deployedSubjects.Load()
		t.Fatalf("the publish's transport that joined the read begun under nats.go's connection lock answered core NATS for %s once the lock was let go (its context: %v); the client keeps %v (read %d), the joined read is %d",
			topic, ctx.Err(), kept.subjects, kept.seq, held.seq)
	}
	kept := client.deployedSubjects.Load()
	if kept.seq != held.seq || !slices.Contains(kept.subjects, newerSubject) {
		t.Fatalf("the client keeps %v (read %d), want the joined read %d with notifications.x.>", kept.subjects, kept.seq, held.seq)
	}
	if last := client.subjectsReadSeq.Load(); last != held.seq {
		t.Fatalf("the client numbered read %d after the joined read %d; the row needs the joined read alone", last, held.seq)
	}
	if n := reads(); n != 1 {
		t.Fatalf("the stream's subjects were read %d times for the joined read, want 1", n)
	}
	if !testwait.Receive(t, "the judgement that started the read", judged) {
		t.Fatalf("the judgement of %s answered captured once the read it started landed, which holds no subject capturing it", uncaptured)
	}
}

func parkedInJoin(t *testing.T, what string, judge func() bool) <-chan bool {
	t.Helper()
	ids, answer := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		answer <- judge()
	}()
	header := fmt.Sprintf("goroutine %d [", testwait.Receive(t, what+" to start", ids))
	testwait.Until(t, what+" to wait in rereadForTransport for the read it joined", func() (string, bool) {
		select {
		case got := <-answer:
			t.Fatalf("%s answered %t before it waited for the read in flight", what, got)
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) {
				return trace, strings.HasPrefix(trace, header+"select") && strings.Contains(trace, ".(*Client).rereadForTransport(")
			}
		}
		return "no trace of its goroutine", false
	})
	return answer
}

func TestAnEnsureKeepsItsSubjectsOverAReadAnsweredBeforeItsUpdate(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, _, _ := freshSubjectsClient(t)
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	cfg.Subjects = append(slices.Clone(streamCarriedSubjects), newerSubject)
	client.streamConfig = &cfg
	var r *subjectsRead
	interleaved := &interleavedJetStream{JetStreamContext: client.JS(), beforeUpdate: func() {
		own := client.subjectsReadSeq.Load() + 1
		if !client.readDeployedSubjects(context.Background(), conn, testwait.UntilGiveUp(t)) {
			t.Fatal("the read inside the ensure was refused")
		}
		r = client.deployedSubjects.Load()
		if r.seq != own {
			t.Fatalf("after the read inside the ensure, numbered %d, the client keeps read %d: that read's answer was not kept", own, r.seq)
		}
	}}
	if err := client.ensureStream(t.Context(), interleaved, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure the stream with notifications.x.>: %v", err)
	}
	if r == nil {
		t.Fatal("the ensure sent no update; the row needs one that adds notifications.x.>")
	}
	if slices.Contains(r.subjects, newerSubject) {
		t.Fatalf("the read inside the ensure kept %v, with notifications.x.> before the ensure's update added it", r.subjects)
	}
	kept := client.deployedSubjects.Load()
	if kept == r || !slices.Contains(kept.subjects, newerSubject) {
		t.Fatalf("after the ensure that added notifications.x.> ended, the client keeps %v (read %d), the read answered before the ensure's update, not the subjects the ensure left",
			kept.subjects, kept.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after the ensure that added notifications.x.>", topic)
	}
}
