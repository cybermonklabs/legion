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

// freshSubjectsClient creates ENVOY_NOTIFICATIONS with this build's subjects, as a deployment of
// this build left it, and connects a client that owns no stream to it, whose own refresh of the
// deployed subjects is an hour away: every read of them the row sees after the connect's is one
// the row makes itself or a judgement or publish of the row makes. The client holds a read of them
// made once its connect has returned: freshSubjectsClientVia reads them once more on the client's
// connection, waiting for the answer up to the test's give-up (untilGiveUp), since the start's own
// read ends at firstStreamSubjectsRead (2 s) on the wall clock and keeps nothing a loaded server
// answers later. It returns the client and a raw JetStream context the row plays another build's
// process with.
func freshSubjectsClient(t *testing.T, options ...ConnectOption) (*Client, nats.JetStreamContext, string) {
	t.Helper()
	uri := testnats.URL(t)
	client, js := freshSubjectsClientVia(t, uri, uri, options...)
	return client, js, uri
}

// freshSubjectsClientVia is freshSubjectsClient on the server at uri, whose client dials dial
// instead: uri itself, or a relay to it.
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
// the read, and the watcher's flush come back, before the read reaches the watcher.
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

// judgeAtOnce has n goroutines judge topic at the same moment, each under an ask of its own taken
// before any of them is released (AskDeployedSubjects), and returns each answer of Uncaptured and
// how long the burst took, from its release to its last answer.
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

// lastReread is when the client's last read of the subjects again started
// (subjectsRereadStarted) and when the last one ended (subjectsRereadAt).
func lastReread(client *Client) (started, ended time.Time) {
	client.subjectsRereadMu.Lock()
	defer client.subjectsRereadMu.Unlock()
	return client.subjectsRereadStarted, client.subjectsRereadAt
}

// rereadInFlight is the channel the end of the client's read of the subjects again in flight
// closes (subjectsRereading, startRereadLocked), nil when none is in flight.
func rereadInFlight(client *Client) chan struct{} {
	client.subjectsRereadMu.Lock()
	defer client.subjectsRereadMu.Unlock()
	return client.subjectsRereading
}

// A burst of judgements of a topic no stream captures, asked before any read of the deployed
// stream's subjects started, costs the server one read, which every judgement of the burst shares.
// A burst asked right after that read ended waits out streamSubjectsRereadGap from its end and
// shares one read again: no judgement answers on a read that started before it asked. A topic the
// stream captures is answered with no read at all. Each read waits for its answer up to the test's
// give-up (answered sets the client's request wait, which bounds a judgement's read,
// subjectsRereadWait).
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

// A judgement of a topic only a subject added since the client last read the stream's subjects
// captures - a newer build's start adding its own during a roll - reads them again and answers
// captured, and keeps what it read, so DeployedStreamCaptures answers captured from then on too.
// The read waits for its answer up to the test's give-up (answered).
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
// keeps R2's read, with the newer build's subject, and judges the topic captured. R2 waits for its
// answer up to the test's give-up (answered).
//
// Before a read kept its answer only over one that started before it (keepSubjects), each read
// kept its answer when it ended, so R1 put back the subjects as they stood before the newer
// build's start, and the client judged the topic uncaptured until its next read.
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
	go func() {
		defer close(r1)
		client.readDeployedSubjects(context.Background(), conn, streamSubjectsRead)
	}()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the periodic read of the stream's subjects did not reach the moment before it keeps them")
	}

	addNewerSubject(t, js)
	if client.AskDeployedSubjects().Uncaptured(context.Background(), topic) {
		t.Fatalf("Uncaptured(%s) = true after the newer build added notifications.x.>", topic)
	}
	r2 := client.deployedSubjects.Load()
	if !slices.Contains(r2.subjects, newerSubject) {
		t.Fatalf("the fresh read kept %v, without notifications.x.>", r2.subjects)
	}

	releaseR1()
	select {
	case <-r1:
	case <-time.After(10 * time.Second):
		t.Fatal("the periodic read did not end once released")
	}
	if kept := client.deployedSubjects.Load(); kept != r2 {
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
// subjects with it. Each read waits for its answer up to the test's give-up, and the row requires
// R1's own answer to be the one the client keeps: a read that ended before its answer came keeps
// nothing, and leaves the client on an older read.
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

// A publish on a topic only a subject added since the client last read the stream's subjects
// captures - a newer build's start adding its own during a roll - goes through JetStream: with no
// read of the subjects in flight and none ended within streamSubjectsRereadGap, the publish reads
// them again before it judges its transport (PublishReportingDuplicateWithin,
// PublishTakesJetStream), not on the subjects the client holds, which the row proves stale right
// before the publish, with no read of them since the newer build added its subject. Inside that
// gap, or while a read younger than subjectsRereadWait is in flight, the transport reads nothing
// and answers on the subjects held. The stream stores the envelope under its Nats-Msg-Id, and
// keeps one copy of a repeat of the publish, which it reports a duplicate.
//
// A publish that judged its transport on the stale subjects would go over core NATS
// (UsesCoreTransport): the stream stores that copy too, as it stores any publish on a subject it
// captures, but under no Nats-Msg-Id, and the row fails at the stored copy's id. Each publish
// waits for its answer up to the test's give-up: its context is the give-up's (testwait.Context),
// its acknowledgement deadline runs on a fake moved there, and its read of the subjects waits the
// client's request wait (subjectsRereadWait), which answered sets there too.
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

// A publish's transport answers on the subjects the client holds while a read of them is in flight
// and unanswered, and does not wait for that read (PublishTakesJetStream): a fresh judgement
// (SubjectsAsk.Uncaptured) of a topic no stream captures starts a read, which the relay leaves
// unanswered; a publish of that topic then returns while that read is still in flight, sending no
// read of its own, and while that judgement still waits. The read's bound, firstStreamSubjectsRead
// (2 s), runs on the client's reread clock (WithSubjectsRereadClock), a fake the row holds, so the
// read stays in flight however late the machine runs the publish; once the row has read that, it
// moves the fake past the bound, and the judgement whose read went unanswered answers the topic
// captured: no read made after it asked said otherwise.
//
// A transport that joined that read, as a fresh judgement does, would return only once the read
// had ended, and the row fails naming it. The publish waits for its answer up to the test's
// give-up: its context is the give-up's (testwait.Context), and its bound runs on the client's
// clock, a fake moved there.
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

// A read of the deployed stream's subjects that a judgement starts while nats.go holds its
// connection lock, as a reconnect's handshake holds it, waits for the lock before its bound
// starts, so it lands once the lock is let go, and a publish's transport that joined it takes
// JetStream on what it read (startRereadLocked, rereadForTransport).
//
// The read's age and its bound run on the client's reread clock (WithSubjectsRereadClock), a fake
// the row moves once, by firstStreamSubjectsRead, while the read waits for the lock: past that age
// a publish's transport joins the read, and the read's bound, armed only once the lock is let go,
// stays ahead of the fake, so the read waits for its answer up to the test's give-up. Each
// publish's transport waits for the read it joined up to the test's give-up too
// (testwait.Context).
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

// An ensure keeps the subjects as it leaves them over a read of them that started inside it and
// was answered before its write landed. The client's ensure reads the stream, which lacks
// notifications.x.>, and is about to send the update that adds it; just before it does
// (interleavedJetStream.beforeUpdate), R, a read of the client's, runs to its end and keeps the
// subjects without it; the update lands and the ensure ends. The client keeps the subjects the
// ensure left, notifications.x.> among them, read back once its write has landed (ensureStream),
// and judges a topic under it captured. R waits for its answer up to the test's give-up, and the
// row requires R's own answer to be the one the client keeps when R ends.
//
// Before the ensure kept that read-back, it kept the list it wrote numbered as the ensure started,
// before R did, so R's older list, kept first, stood over it, and the client judged a topic under
// the subject its own ensure had added uncaptured until its next read.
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
