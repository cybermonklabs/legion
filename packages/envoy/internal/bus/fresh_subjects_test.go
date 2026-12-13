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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freshSubjectsClient creates ENVOY_NOTIFICATIONS with this build's subjects, as a deployment of
// this build left it, and connects a client that owns no stream to it, whose own refresh of the
// deployed subjects is an hour away: every read of them the row sees after the connect's is one
// the row makes itself or a judgement or publish of the row makes. Its JetStream requests and
// start wait to the test's give-up (answered). Caller options follow those defaults.
// It returns the client and a raw JetStream context the row plays another build's process with.
func freshSubjectsClient(t *testing.T, options ...ConnectOption) (*Client, nats.JetStreamContext, string) {
	t.Helper()
	uri := testnats.URL(t)
	client, js := freshSubjectsClientVia(t, uri, uri, answered(t, options...)...)
	return client, js, uri
}

// freshSubjectsClientVia is freshSubjectsClient on the server at uri, whose client dials dial
// instead, uri itself or a relay to it, with options in place of answered: a row whose read of the
// subjects is to go unanswered passes no request wait (WithRequestWait), so the read keeps the
// bus's own bound (subjectsRereadWait, firstStreamSubjectsRead for a client that set no request
// wait). A custom client clock stays held while ConnectLettingRetries guards construction.
func freshSubjectsClientVia(t *testing.T, uri, dial string, options ...ConnectOption) (*Client, nats.JetStreamContext) {
	t.Helper()
	js := rawJetStream(t, uri, nats.FlusherTimeout(UntilGiveUp(t)))
	current := *streamCfg
	current.Replicas = 1
	current.Metadata = map[string]string{generationKey: "1"}
	if _, err := js.AddStream(&current); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	client, err := ConnectLettingRetries(t, Connect, []string{dial}, append([]ConnectOption{WithStreamSubjectsRefresh(time.Hour), WithWriteDeadline(UntilGiveUp(t))}, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client, js
}

// streamInfoReads subscribes a connection of the row's own, the watcher, to the subject a read of
// the stream's subjects is sent on (streamInfoSubject) and returns a func that answers how many
// such reads reached the watcher since it last answered: the wire's count, whatever sent them.
// Each count first sends a marker on the connection client's reads go out on (ConnectedConn) and
// waits for it at the watcher, so every read client sent on that connection before the count is
// in it; a read another connection sent is in it only if it reached the watcher first. The count
// rests on this rule: nats-server takes one connection's messages in the order they were sent and
// hands each to every subscriber of its subject before it takes the next (processMsgResults), and
// the watcher's connection puts what the server hands it on its subscriptions in the order it was
// handed. A flush of the watcher proves nothing of the kind: the server hands a read to the
// JetStream API's queue before it hands it to the watcher, and that queue's goroutines can answer
// the read, and the watcher's flush come back, before the read reaches the watcher. The watcher's
// dial and each take of a counted read wait to the test's give-up (UntilGiveUp, testwait.Context),
// not a span of the row's own.
func streamInfoReads(t *testing.T, client *Client, uri string) func() int {
	t.Helper()
	watcher, err := nats.Connect(uri, nats.Name("stream-info-watcher"), nats.Timeout(UntilGiveUp(t)), nats.FlusherTimeout(UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the watcher: %v", err)
	}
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
	taken := testwait.Context(t)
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
			if _, err := reads.NextMsgWithContext(taken); err != nil {
				t.Fatalf("take a counted read: %v", err)
			}
		}
		return pending
	}
}

// judgeAtOnce has n goroutines judge topic at the same moment, each under an ask of its own taken
// before any of them is released (AskDeployedSubjects), and returns a channel for their answers.
// ctx bounds every judgement, and the caller may move its clock while the burst waits.
func judgeAtOnce(ctx context.Context, client *Client, topic string, n int) <-chan []bool {
	release := make(chan struct{})
	answers := make([]bool, n)
	done := make(chan []bool, 1)
	var wg sync.WaitGroup
	for i := range n {
		ask := client.AskDeployedSubjects()
		wg.Go(func() {
			<-release
			answers[i] = ask.Uncaptured(ctx, topic)
		})
	}
	close(release)
	go func() {
		wg.Wait()
		done <- answers
	}()
	return done
}

// lastReread is when the client's last read of the subjects again started
// (subjectsRereadStarted) and when the last one ended (subjectsRereadAt), on its WithClock clock.
func lastReread(client *Client) (started, ended time.Time) {
	client.subjectsRereadMu.Lock()
	defer client.subjectsRereadMu.Unlock()
	return client.subjectsRereadStarted, client.subjectsRereadAt
}

// A burst of judgements of a topic no stream captures, asked before any read of the deployed
// stream's subjects started, costs the server one read, which every judgement of the burst shares.
// A burst asked right after that read ended waits out streamSubjectsRereadGap from its end and
// shares one read again: no judgement answers on a read that started before it asked. A topic the
// stream captures is answered with no read at all.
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
	ctx := testwait.Context(t)
	fake := movedAtTheGiveUp(t, clocktest.New(time.Time{}))
	uri := testnats.URL(t)
	client, _ := freshSubjectsClientVia(t, uri, uri, answered(t, WithClock(fake))...)
	reads := streamInfoReads(t, client, uri)

	answers := testwait.Receive(t, "the captured burst's judgements", judgeAtOnce(ctx, client, captured, burst))
	if slices.Contains(answers, true) {
		t.Fatalf("judgements of %s answered %v, want none uncaptured", captured, answers)
	}
	if n := reads(); n != 0 {
		t.Fatalf("%d judgements of %s, which the stream captures, sent %d reads of the stream's subjects, want none", burst, captured, n)
	}

	// The first reread starts without moving the fake, even at its zero moment.
	answers = testwait.Receive(t, "the first uncaptured burst's judgements", judgeAtOnce(ctx, client, uncaptured, burst))
	if slices.Contains(answers, false) {
		t.Fatalf("judgements of %s answered %v, want all uncaptured", uncaptured, answers)
	}
	if n := reads(); n != 1 {
		t.Fatalf("%d judgements of %s at once sent %d reads of the stream's subjects, want 1", burst, uncaptured, n)
	}
	_, ended := lastReread(client)

	waiting := judgeAtOnce(ctx, client, uncaptured, burst)
	gapEnd := ended.Add(streamSubjectsRereadGap)
	fake.AwaitArmedCountAt(t, "every judgement's reread gap", gapEnd, burst)
	standJustBefore(t, fake, gapEnd, "the shared reread gap")
	requireNothingYet(t, waiting, "the burst asked inside the gap")
	if n := reads(); n != 0 {
		t.Fatalf("%d judgements of %s asked inside the gap sent %d reads before the gap ended, want none", burst, uncaptured, n)
	}
	fake.Set(gapEnd)
	answers = testwait.Receive(t, "the burst's judgements once the gap ends", waiting)
	if slices.Contains(answers, false) {
		t.Fatalf("judgements of %s asked inside the gap answered %v, want all uncaptured", uncaptured, answers)
	}
	if n := reads(); n != 1 {
		t.Fatalf("%d judgements of %s asked inside %s of the last read sent %d reads, want 1, which they share", burst, uncaptured, streamSubjectsRereadGap, n)
	}
	started, _ := lastReread(client)
	if gap := started.Sub(ended); gap != streamSubjectsRereadGap {
		t.Fatalf("the shared read started %s after the last one ended, want %s on the client's clock", gap, streamSubjectsRereadGap)
	}
}

// A judgement of a topic only a subject added since the client last read the stream's subjects
// captures - a newer build's start adding its own during a roll - reads them again and answers
// captured, and keeps what it read, so DeployedStreamCaptures answers captured from then on too.
func TestAnUncapturedJudgementReadsASubjectAddedSinceTheLastRead(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, _ := freshSubjectsClient(t)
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
	// newerSubject is the subject a newer build's start adds to the stream during a roll
	// (addNewerSubject).
	newerSubject = "notifications.x.>"
	// newerTopic is a topic only newerSubject captures (requireOnlyNewerCaptures).
	newerTopic = "notifications.x.y"
)

// requireOnlyNewerCaptures fails the row when a subject this build compiles captures newerTopic:
// the row needs a topic only a newer build's subject captures.
func requireOnlyNewerCaptures(t *testing.T) {
	t.Helper()
	if StreamCaptures(newerTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic only a newer build's subject captures", newerTopic)
	}
}

// addNewerSubject plays a newer build's start during a roll: it adds newerSubject to the stream
// freshSubjectsClient created, through js.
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

// A read of the deployed stream's subjects that started before another and ends after it keeps
// nothing over it. R1, the periodic read (followDeployedSubjects' readDeployedSubjects), reads the
// subjects and is held once it has them and before it keeps them (beforeSubjectsKept); a newer
// build adds its subject; R2, a judgement of a topic only that subject captures
// (SubjectsAsk.Uncaptured), reads the subjects again and keeps them; R1 then ends. The client
// keeps R2's read, with the newer build's subject, and judges the topic captured.
//
// Before a read kept its answer only over one that started before it (keepSubjects), each read
// kept its answer when it ended, so R1 put back the subjects as they stood before the newer
// build's start, and the client judged the topic uncaptured until its next read.
func TestASubjectsReadThatEndsAfterALaterOneKeepsTheLaterOnesSubjects(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	client, js, _ := freshSubjectsClient(t)
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	held, release := make(chan struct{}), make(chan struct{})
	releaseR1 := sync.OnceFunc(func() { close(release) })
	var holding atomic.Bool
	holding.Store(true)
	client.beforeSubjectsKept = func() {
		if holding.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
	}
	r1Ctx, cancelR1 := context.WithCancel(testwait.Context(t))
	r1 := make(chan struct{})
	t.Cleanup(func() {
		releaseR1()
		cancelR1()
		// Join even after the shared wait's give-up, before the client fixture closes.
		<-r1
	})
	go func() {
		defer close(r1)
		client.readDeployedSubjects(r1Ctx, conn, streamSubjectsRead)
	}()
	testwait.Receive(t, "the periodic read of the stream's subjects to reach the moment before it keeps them", held)

	addNewerSubject(t, js)
	previous := client.deployedSubjects.Load()
	ask := client.AskDeployedSubjects()
	if ask.Uncaptured(context.Background(), topic) {
		t.Fatalf("Uncaptured(%s) = true after the newer build added notifications.x.>", topic)
	}
	r2 := client.deployedSubjects.Load()
	// Uncaptured also answers false when its read fails; require R2's new snapshot.
	if r2 == nil || r2 == previous || r2.seq <= ask.seq {
		t.Fatalf("the fresh judgement (R2) kept no new subject snapshot after ask %d: previous %+v, kept %+v",
			ask.seq, previous, r2)
	}
	if !slices.Contains(r2.subjects, newerSubject) {
		t.Fatalf("the fresh read kept %v, without notifications.x.>", r2.subjects)
	}

	releaseR1()
	testwait.Receive(t, "the periodic read to end once released", r1)
	if kept := client.deployedSubjects.Load(); kept != r2 {
		if kept == nil {
			t.Fatal("after the periodic read (R1) ended, the client keeps no subject snapshot instead of R2's")
		}
		t.Fatalf("after the periodic read that started first ended last, the client keeps %v (read %d), not the fresh read's %v (read %d)",
			kept.subjects, kept.seq, r2.subjects, r2.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after the periodic read that started first ended last", topic)
	}
}

// A read of the deployed stream's subjects that starts after the read the client keeps has ended
// replaces it: no read is ever discarded as older than one that started before it. R1 reads the
// subjects and keeps them; a newer build adds its subject; R2, started after R1 ended, keeps the
// subjects with it.
func TestASubjectsReadThatStartsAfterTheKeptOneReplacesIt(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, js, _ := freshSubjectsClient(t, WithClock(fake))
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	ctx := testwait.Context(t)
	previous := client.deployedSubjects.Load()
	beforeR1 := client.subjectsReadSeq.Load()
	if !client.readDeployedSubjects(ctx, conn, streamSubjectsRead) {
		t.Fatal("the first read of the stream's subjects was refused")
	}
	r1 := client.deployedSubjects.Load()
	// A true return only rules out a permission refusal; require this read's new snapshot.
	if r1 == nil || r1 == previous || r1.seq <= beforeR1 {
		t.Fatalf("the first read (R1) kept no new subject snapshot after read %d: previous %+v, kept %+v",
			beforeR1, previous, r1)
	}
	if slices.Contains(r1.subjects, newerSubject) {
		t.Fatalf("the first read kept %v before the newer build added notifications.x.>", r1.subjects)
	}

	addNewerSubject(t, js)
	beforeR2 := client.subjectsReadSeq.Load()
	if !client.readDeployedSubjects(ctx, conn, streamSubjectsRead) {
		t.Fatal("the second read of the stream's subjects was refused")
	}
	r2 := client.deployedSubjects.Load()
	if r2 == nil || r2 == r1 || r2.seq <= beforeR2 {
		t.Fatalf("the second read (R2) kept no new subject snapshot after read %d: previous %+v, kept %+v",
			beforeR2, r1, r2)
	}
	if !slices.Contains(r2.subjects, newerSubject) {
		t.Fatalf("the read that started after the kept one (read %d) ended keeps %v (read %d), without notifications.x.>",
			r1.seq, r2.subjects, r2.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after a read that started after the kept one", topic)
	}
}

// A publish on a topic only a subject added since the client last read the stream's subjects
// captures - a newer build's start adding its own during a roll - goes through JetStream: with no
// read of the subjects in flight and none ended within streamSubjectsRereadGap, the publish reads
// them again before it judges its transport (PublishReportingDuplicateWithin,
// PublishTakesJetStream), not on the subjects the client holds, which the row proves stale right
// before the publish, with no read of them since the newer build added its subject. Inside that
// gap, or while a read younger than firstStreamSubjectsRead is in flight, the transport reads
// nothing and answers on the subjects held. The stream stores the envelope under its Nats-Msg-Id,
// and keeps one copy of a repeat of the publish, which it reports a duplicate.
//
// Before a publish read the subjects again before judging a topic core, it sent this one over core
// NATS on the stale subjects (UsesCoreTransport): the stream stored that copy too, as it stores
// any publish on a subject it captures, but under no Nats-Msg-Id and with no acknowledgement, so
// the repeat was stored again and neither store was confirmed to the publisher.
func TestAPublishJudgesItsTransportOnAFreshReadOfTheSubjects(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	// Hold the initial read's bound while the constructor obtains the snapshot checked below.
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, js, uri := freshSubjectsClient(t, WithClock(fake))
	reads := streamInfoReads(t, client, uri)
	addNewerSubject(t, js)
	kept := client.deployedSubjects.Load()
	if kept == nil {
		t.Fatal("the client holds no read of the stream's subjects; the row needs the one it made at its connect")
	}
	if slices.Contains(kept.subjects, newerSubject) || !client.UsesCoreTransport(topic) {
		t.Fatalf("the client holds %v and judges %s core %t before the publish; the row needs the subjects it read at its connect, without notifications.x.>",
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
		// The publish, its read of the subjects among it, waits to the test's give-up, not a span of
		// the row's own, and its own bound (publishBound) runs on the acknowledgement clock answered
		// gives the client: an answer can come late on a loaded machine with nothing wrong.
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

// A publish's transport answers on the subjects the client holds while a read of them is in flight
// and unanswered, and does not wait for that read (PublishTakesJetStream): a fresh judgement
// (SubjectsAsk.Uncaptured) of a topic no stream captures starts a read, which the relay leaves
// unanswered for its whole firstStreamSubjectsRead (2 s); a publish of that topic then returns
// within 100 ms, sending no read of its own, while that judgement still waits. The judgement whose
// read went unanswered answers the topic captured: no read made after it asked said otherwise.
//
// Before the transport answered on the subjects held during a read in flight, it joined that read
// as every other fresh judgement does, so a core publish of a topic no stream captures - a delivery
// exception on a github, dispatch, slack or legion lane - waited the read out, up to 2 s.
func TestAPublishsTransportDoesNotWaitOnAnUnansweredSubjectsRead(t *testing.T) {
	// Not parallel: it requires the publish to return within 100 ms while a read of the stream's
	// subjects is in flight.
	const (
		uncaptured = "notifications.nostream.inflight"
		bound      = 100 * time.Millisecond
	)
	if StreamCaptures(uncaptured) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream captures", uncaptured)
	}
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	// The client's dial, handshake and core publish wait to the test's give-up. It sets no request
	// wait or client clock, so the unanswered read keeps firstStreamSubjectsRead on the real clock.
	client, _ := freshSubjectsClientVia(t, uri, relay.URL(), WithCorePublishWait(UntilGiveUp(t)), WithConnectTimeout(UntilGiveUp(t)))
	relay.Arm(1)
	// judgement is the answer of the judgement that starts the read the relay leaves unanswered,
	// and when it came.
	type judgement struct {
		uncaptured bool
		at         time.Time
	}
	waiting := make(chan judgement, 1)
	go func() {
		answer := client.AskDeployedSubjects().Uncaptured(context.Background(), uncaptured)
		waiting <- judgement{uncaptured: answer, at: time.Now()}
	}()
	awaitRelaySent(t, relay, 1)

	envelope := contracts.Envelope{
		EventID:        "evt-transport-in-flight",
		Source:         "dispatch",
		Topic:          uncaptured,
		DedupeKey:      "dispatch.transport-in-flight.1",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a topic no stream captures, published while a read of the subjects goes unanswered",
		TraceID:        "trace-transport-in-flight",
	}
	// The publish waits to the test's give-up, not a bound of the row's own: what the row requires of
	// how soon it answers is the bound below.
	ctx := testwait.Context(t)
	began := time.Now()
	if _, err := client.PublishReportingDuplicateWithin(ctx, envelope); err != nil {
		t.Fatalf("publish on %s: %v", uncaptured, err)
	}
	if took := time.Since(began); took > bound {
		t.Fatalf("the publish on %s took %s, over %s: its transport waited on the unanswered read of the stream's subjects in flight", uncaptured, took.Round(time.Millisecond), bound)
	}
	select {
	case judged := <-waiting:
		t.Fatalf("the judgement that started the read answered %t before the publish returned; the row needs that read still in flight", judged.uncaptured)
	default:
	}
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the stream's subjects were read %d times, want only the one in flight: the publish's transport read them again", sent)
	}
	// The judgement ends at its read's own bound, and the row requires it within twice that bound of
	// this moment; the wait for it is the shared one, which takes no span of the row's own.
	waited := time.Now()
	judged := testwait.Receive(t, "the judgement of "+uncaptured+" whose read went unanswered to end", waiting)
	if took := judged.at.Sub(waited); took > 2*firstStreamSubjectsRead {
		t.Fatalf("the judgement of %s did not end within twice the read's own bound of %s: it ended %s after the row began to wait for it", uncaptured, firstStreamSubjectsRead, took.Round(time.Millisecond))
	}
	if judged.uncaptured {
		t.Fatalf("the judgement of %s whose read went unanswered answered uncaptured, on no read made after it asked", uncaptured)
	}
}

// A read of the deployed stream's subjects that a judgement starts while nats.go holds its
// connection lock, as a reconnect's handshake holds it, waits for the lock before its bound
// starts, so it lands once the lock is let go, and a publish's transport that joined it takes
// JetStream on what it read (startRereadLocked, rereadForTransport).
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
	fake := movedAtTheGiveUp(t, clocktest.New(time.Time{}))
	client, js := freshSubjectsClientVia(t, uri, hold.URL(), WithClock(fake), WithConnectTimeout(UntilGiveUp(t)), WithWriteDeadline(UntilGiveUp(t)))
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
	ids := make(chan uint64, 1)
	go func() {
		ids <- goroutinetest.ID()
		judged <- client.AskDeployedSubjects().Uncaptured(ctx, uncaptured)
	}()
	judging := testwait.Receive(t, "the judgement to start", ids)
	held := testwait.Until(t, "the judgement's read of the stream's subjects to start", func() (reread, bool) {
		read := inFlight()
		return read, read.reading != nil
	})
	testwait.Until(t, "the judgement's worker or its request to wait for nats.go's connection lock", func() (string, bool) {
		traces := goroutinetest.Traces()
		family := map[uint64]bool{judging: true}
		last := "no trace of the judgement's worker"
		for grew := true; grew; {
			grew = false
			for _, trace := range traces {
				var id, parent uint64
				var function string
				_, creator, found := strings.Cut(trace, "\ncreated by ")
				if !found {
					continue
				}
				if _, err := fmt.Sscanf(trace, "goroutine %d [", &id); err != nil {
					continue
				}
				if _, err := fmt.Sscanf(creator, "%s in goroutine %d\n", &function, &parent); err != nil {
					continue
				}
				if family[id] || !family[parent] {
					continue
				}
				family[id], grew = true, true
				last = trace
				if _, waiting := waitsForConnLock(traces, id); waiting {
					return trace, true
				}
			}
		}
		return last, false
	})
	fake.Set(held.started.Add(firstStreamSubjectsRead))
	ending, end := context.WithCancel(ctx)
	defer end()
	ended := parkedInJoin(t, "the transport of the publish whose context ends", func() bool { return client.PublishTakesJetStream(ending, topic) })
	bounded, cancel := clock.WithShownTimeout(fake, ctx, publishBound)
	defer cancel()
	joined := parkedInJoin(t, "the transport of the publish that waits", func() bool { return client.PublishTakesJetStream(bounded, topic) })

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
			topic, bounded.Err(), kept.subjects, kept.seq, held.seq)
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

// An ensure keeps the subjects as it leaves them over a read of them that started inside it and
// was answered before its write landed. The client's ensure reads the stream, which lacks
// notifications.x.>, and is about to send the update that adds it; just before it does
// (interleavedJetStream.beforeUpdate), R, a read of the client's, runs to its end and keeps the
// subjects without it; the update lands and the ensure ends. The client keeps the subjects the
// ensure left, notifications.x.> among them, read back once its write has landed (ensureStream),
// and judges a topic under it captured.
//
// Before the ensure kept that read-back, it kept the list it wrote numbered as the ensure started,
// before R did, so R's older list, kept first, stood over it, and the client judged a topic under
// the subject its own ensure had added uncaptured until its next read.
func TestAnEnsureKeepsItsSubjectsOverAReadAnsweredBeforeItsUpdate(t *testing.T) {
	t.Parallel()
	const topic = newerTopic
	requireOnlyNewerCaptures(t)
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, _, _ := freshSubjectsClient(t, WithClock(fake))
	conn := client.ConnectedConn()
	if conn == nil {
		t.Fatal("the client is not connected")
	}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	cfg.Subjects = append(slices.Clone(streamCarriedSubjects), newerSubject)
	client.streamConfig = &cfg
	ctx := testwait.Context(t)
	type interleavedRead struct {
		previous *subjectsRead
		before   uint64
		readable bool
		kept     *subjectsRead
	}
	read := make(chan interleavedRead, 1)
	interleaved := &interleavedJetStream{JetStreamContext: client.JS(), beforeUpdate: func() {
		previous := client.deployedSubjects.Load()
		before := client.subjectsReadSeq.Load()
		readable := client.readDeployedSubjects(ctx, conn, streamSubjectsRead)
		read <- interleavedRead{previous: previous, before: before, readable: readable, kept: client.deployedSubjects.Load()}
	}}
	if err := client.ensureStream(ctx, interleaved, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure the stream with notifications.x.>: %v", err)
	}
	var result interleavedRead
	select {
	case result = <-read:
	default:
		t.Fatal("the ensure sent no update; the row needs one that adds notifications.x.>")
	}
	if !result.readable {
		t.Fatal("the read inside the ensure was refused")
	}
	r := result.kept
	// A true return only rules out a permission refusal; require the interleaved read's snapshot.
	if r == nil || r == result.previous || r.seq <= result.before {
		t.Fatalf("the read inside the ensure kept no new subject snapshot after read %d: previous %+v, kept %+v",
			result.before, result.previous, r)
	}
	if slices.Contains(r.subjects, newerSubject) {
		t.Fatalf("the read inside the ensure kept %v, with notifications.x.> before the ensure's update added it", r.subjects)
	}
	kept := client.deployedSubjects.Load()
	if kept == nil {
		t.Fatal("after the ensure that added notifications.x.> ended, the client keeps no subject snapshot")
	}
	if kept == r || !slices.Contains(kept.subjects, newerSubject) {
		t.Fatalf("after the ensure that added notifications.x.> ended, the client keeps %v (read %d), the read answered before the ensure's update, not the subjects the ensure left",
			kept.subjects, kept.seq)
	}
	if !client.DeployedStreamCaptures(topic) {
		t.Fatalf("DeployedStreamCaptures(%s) = false after the ensure that added notifications.x.>", topic)
	}
}
