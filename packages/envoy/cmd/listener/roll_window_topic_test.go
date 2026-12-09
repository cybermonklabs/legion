package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The rows here play a roll: this build's listener runs against the stream a deployment of this
// build left, and a newer build's start adds a subject this build does not compile
// (rollNewerSubject) while the listener runs.
const (
	// rollNewerSubject is the subject the newer build adds, and rollTopic a topic only it
	// captures.
	rollNewerSubject = "notifications.x.>"
	rollTopic        = "notifications.x.roll"
	// rollRereadGap is bus.streamSubjectsRereadGap, the least time between the end of one read
	// of the deployed subjects a judgement makes and the start of the next.
	rollRereadGap = 250 * time.Millisecond
)

// rollWindowRig is a listener's /v1 routes whose client dials dial (the server at url, or a relay
// to it) and owns the stream a deployment of this build left there, which it leaves as it is, and
// a raw JetStream context of the row's own on url, which plays the newer build and pulls the
// session consumers as a session's relay does. The client's own bounds are held and its requests
// wait to the shared give-up (heldClient), so a publish the server answers late is not ended by
// the bus's own bound on the machine's clock (the core publish's publishBound among them).
// options are the client's own, applied after heldClient's and its one stream copy
// (bus.WithReplicas(1)): a reread gap's clock (bus.WithRereadClock), which a row drives apart
// from the held bounds, or a request wait of the row's own. The routes' bounds and the
// session-consumer connection's are held (holdRouteBounds), so a registration's budget and its
// consumer calls, a deregistration's consumer delete and a reaper's read of a session's record
// end no work a row needs answered; a row that drives a route's bound puts a fake of its own there.
func rollWindowRig(t *testing.T, url, dial string, options ...bus.ConnectOption) (*sessionConsumerRig, natsgo.JetStreamContext) {
	t.Helper()
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the rows need a topic only a newer build's subject captures", rollTopic)
	}
	deployNewerBuildsStream(t, url)
	client, err := bus.ConnectOwningStream([]string{dial}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(1)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigOn(t, client, url)
	holdRouteBounds(rig.deps)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	return rig, js
}

// addStreamSubject plays the newer build's start: it adds subject to the stream.
func addStreamSubject(t *testing.T, js natsgo.JetStreamContext, subject string) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := info.Config
	config.Subjects = append(slices.Clone(config.Subjects), subject)
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("the newer build adds %s: %v", subject, err)
	}
}

// publishOn posts a publish of topic to handler and returns its answer.
func publishOn(handler http.Handler, topic string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish",
		strings.NewReader(`{"topic":"`+topic+`","message":"hello"}`)))
	return recorder
}

// requireStored fails the row unless the stream holds a message on topic. The publish's 200 says
// the server took it. In the roll window the route can send it over core NATS
// (bus.Client.PublishTakesJetStream), confirmed by a flush alone, and the stream stores it just
// after, so the row waits through the shared wait for the stored copy, which ends where the test
// binary's deadline does and names the stream's last answer.
func requireStored(t *testing.T, js natsgo.JetStreamContext, topic string) {
	t.Helper()
	testwait.Until(t, "the stream to hold a message on "+topic+" after a publish answered 200", func() (error, bool) {
		_, err := js.GetLastMsg(bus.Stream, topic)
		return err, err == nil
	})
}

// A publish through the older pod on a topic only the subject the newer build added captures is
// accepted and stored when the newer build added that subject inside the 250 ms after the pod's
// last read of the stream's subjects ended: the route refuses a topic only on a read that started
// after the publish asked, so it waits out the rest of the gap and reads (bus.SubjectsAsk).
//
// Before that rule, the route judged a topic uncaptured on the subjects it held inside the gap,
// and refused the publish 400, "no stream subject captures", for a topic the stream stores.
//
// The gap runs on a clocktest.Fake of the row's own (bus.WithRereadClock), which only the row
// moves, so the newer build's subject lands inside the gap however long the setup takes. The row
// waits until the publish has armed the rest of the gap (the whole gap, since the clock stands at
// the read's end), fails at once if the publish answers before it, moves the clock to one
// nanosecond short of the gap's end, where the wait is still armed, and then to its end. The
// route's own budget is held (onStillClock), so the route's 3.5 s on the machine's clock decides
// nothing. The client's periodic read clock stays held (bus.WithStreamSubjectsRefreshClock), so
// no read but the ones the row's publishes make ends the view of the subjects that held before
// the newer build's start.
func TestAPublishOnATopicASubjectAddedInsideTheRereadGapCapturesIsNotRefused(t *testing.T) {
	t.Parallel()
	const uncaptured = "notifications.lxspec.probe.gap"
	url := testnats.URL(t)
	gap := clocktest.New(time.Now())
	rig, js := rollWindowRig(t, url, url, bus.WithRereadClock(gap), bus.WithStreamSubjectsRefreshClock(clocktest.New(time.Now())))
	onStillClock(rig.deps, clocktest.New(time.Now()))

	// A publish of a topic no stream captures reads the subjects again, and is refused on that
	// read: the read whose end the gap runs from.
	if answer := publishOn(rig.mux, uncaptured); answer.Code != http.StatusBadRequest {
		t.Fatalf("a publish on %s, which no stream captures, was answered %d %s, want 400", uncaptured, answer.Code, answer.Body.String())
	}
	// The gap runs from that read's end (bus.Client.SubjectsRereadEnded), on the gap's clock.
	read := rig.deps.client.SubjectsRereadEnded()
	if read.IsZero() {
		t.Fatal("the refused publish ended no read of the stream's subjects; the row needs the read whose end the gap runs from")
	}
	addStreamSubject(t, js, rollNewerSubject)
	if rig.deps.client.DeployedStreamCaptures(rollTopic) {
		t.Fatalf("the listener judged %s captured before reading the subjects again; the row needs the subjects it read before the newer build's start", rollTopic)
	}
	if since := gap.Now().Sub(read); since != 0 {
		t.Fatalf("the gap's clock stands %s past the listener's last read; the row adds the newer build's subject inside the %s gap", since, rollRereadGap)
	}

	answered := serveInBackground(rig.mux, httptest.NewRequest(http.MethodPost, "/v1/messages/publish",
		strings.NewReader(`{"topic":"`+rollTopic+`","message":"hello"}`)))
	end := read.Add(rollRereadGap)
	testwait.Until(t, "the publish to wait for the rest of the reread gap", func() (string, bool) {
		select {
		case early := <-answered:
			t.Fatalf("a publish on %s was answered %d %s before it waited out the rest of the %s gap: it judged the topic on the subjects the last read held",
				rollTopic, early.Code, early.Body.String(), rollRereadGap)
		default:
		}
		return strconv.Itoa(len(gap.Armed())), slices.Contains(gap.Armed(), end)
	})
	gap.Set(end.Add(-time.Nanosecond))
	if !slices.Contains(gap.Armed(), end) {
		t.Fatalf("the publish's wait for the gap's end was no longer armed one nanosecond short of it, at %v: %v", end, gap.Armed())
	}
	gap.Set(end)
	answer := testwait.Receive(t, "the publish to answer once the gap ended", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("a publish on %s, which the subject the newer build added inside %s of the listener's last read captures, was answered %d %s: refused on the subjects that read held",
			rollTopic, rollRereadGap, answer.Code, answer.Body.String())
	}
	requireStored(t, js, rollTopic)
}

// A publish through the older pod on a topic only the subject the newer build added captures is
// accepted when the pod's read of the stream's subjects goes unanswered: with no read that started
// after the publish asked, the route refuses nothing (bus.SubjectsAsk), and the publish goes out on
// the subjects the pod holds, over core NATS, where the stream stores it.
//
// Before that rule, a read that failed left the topic judged on the subjects the pod held, and the
// route refused the publish 400 for a topic the stream stores.
//
// The read the relay leaves unanswered ends at its own bound, and the publish waits for that end
// inside the route's budget. Its client's JetStream requests are held by the bus's own request
// wait (bus.WithRequestWait(0), which the row passes after the rig's heldClient options): the
// unanswered read of the subjects ends at the bus's 2 s (firstStreamSubjectsRead, nats.go's wait;
// subjectsRereadWait in internal/bus), where with the give-up's wait the publish would wait until
// the give-up, and the connect's stream ensure waits 10 s a try and is sent again until the server
// answers (readAgain). heldClient's clock fires no bound armed on it before the give-up, and then
// moves past every deadline still armed: the core publish's 5 s bound (publishBound), the start's
// hang guard over the connect's stream ensure and over the three bucket opens the rig makes on this
// connection (store.Open, session.OpenSessionRegistry), and the 10 s bound of each bucket read the
// bus bounds itself (a handle's open, a read of the stream's state). That hang guard is the time
// left to the give-up (startGuardAtGiveUp, from heldClient), so a server that answers no stream
// ensure fails the row by name at the give-up. A stored publish's acknowledgement wait and each
// pull's stall are held by heldClient's still fakes, and the route's budget by onStillClock: on
// the machine's clock a loaded runner could spend the budget on the read's wait and fail the
// publish before its flush, and here the row waits for the read's end and the server's answers
// alone. The client's periodic read clock stays held (bus.WithStreamSubjectsRefreshClock), so
// the publish's read is the one read the relay counts, and no other ends the view of the
// subjects the row needs.
func TestAPublishWhoseReadOfTheSubjectsGoesUnansweredIsNotRefused(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	rig, js := rollWindowRig(t, url, relay.URL(), bus.WithRequestWait(0), bus.WithStreamSubjectsRefreshClock(clocktest.New(time.Now())))
	onStillClock(rig.deps, clocktest.New(time.Now()))
	addStreamSubject(t, js, rollNewerSubject)
	if rig.deps.client.DeployedStreamCaptures(rollTopic) {
		t.Fatalf("the listener judged %s captured before reading the subjects again; the row needs the subjects it read before the newer build's start", rollTopic)
	}

	relay.Arm(1)
	answer := publishOn(rig.mux, rollTopic)
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the publish sent %d reads of the stream's subjects, want the one the relay left unanswered", sent)
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("a publish on %s, which the stream captures, was answered %d %s after its read of the stream's subjects went unanswered: refused on the subjects the pod held",
			rollTopic, answer.Code, answer.Body.String())
	}
	requireStored(t, js, rollTopic)
}

// A publish through a pod whose NATS user may not read the stream is judged on the subjects the pod
// holds, which are this build's: no read will ever come, so a topic only a newer build's subject
// captures is refused 400 though the stream captures it. It is the one exception to refusing only
// on a read that started after the publish asked, and it stands under either rule.
// It must not run in parallel: it sets NATS_NKEY_SEED with t.Setenv.
func TestAPublishByAUserThatMayNotReadTheStreamIsJudgedOnTheSubjectsItHolds(t *testing.T) {
	// Not parallel: it sets NATS_NKEY_SEED with t.Setenv.
	const machineID = "box-no-stream-info"
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, machineID)
	streamInfo := "$JS.API.STREAM.INFO." + bus.Stream
	held := len(grant.Publish.Allow)
	grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool { return subject == streamInfo })
	if len(grant.Publish.Allow) != held-1 {
		t.Fatalf("the listener's grant does not hold %s exactly once: %q", streamInfo, grant.Publish.Allow)
	}
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	deployNewerBuildsStream(t, granted.AdminURL, rollNewerSubject)
	admin, err := bus.ConnectOwningStream([]string{granted.AdminURL}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	registry, err := store.Open(t.Context(), admin.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)), store.WithTimerClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), admin.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}

	t.Setenv("NATS_NKEY_SEED", seed)
	refused, err := bus.Connect([]string{granted.URL()})
	if err != nil {
		t.Fatalf("connect as the user that may not read the stream: %v", err)
	}
	t.Cleanup(refused.Close)
	if !refused.ReachesNoSession(rollTopic) {
		t.Fatalf("the client judged %s as reaching a session; the row needs a client that holds only the subjects this build compiles", rollTopic)
	}
	handler := publishHandler(&listenerDeps{client: refused, registry: registry, sessions: sessions}, logging.New("test"))

	answer := publishOn(handler, rollTopic)
	if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "no stream subject captures") {
		t.Fatalf("a publish on %s by a user that may not read the stream was answered %d %s, want 400 naming that no stream subject captures it",
			rollTopic, answer.Code, answer.Body.String())
	}
}

// pullOnce sends one pull request to sessionID's consumer, as a session's relay does, acks what it
// delivers, and returns the subjects of those messages.
//
// The pull is a waiting one, bound by the shared give-up alone (testnats.Context), and it ends on
// what the server says of the consumer (its info), never on a span with nothing delivered: once
// the consumer has read the stream past the last message the stream held when the pull was sent
// (its delivered stream sequence) and every message it delivered since then (its delivered
// consumer sequence) has arrived. The server's read for a pull moves the consumer past each
// message its filter leaves out as it moves it past each one it delivers, so a pull that delivers
// nothing still moves the consumer on, as the relay's own pull does, and a later message the
// filter takes is the next one it delivers.
func pullOnce(t *testing.T, js natsgo.JetStreamContext, sessionID string) []string {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before the pull of %s's consumer: %v", bus.Stream, sessionID, err)
	}
	through := stream.State.LastSeq
	before, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer of %s before its pull: %v", sessionID, err)
	}
	pull, err := js.PullSubscribe("", name, natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("bind the consumer of %s: %v", sessionID, err)
	}
	defer func() { _ = pull.Unsubscribe() }()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	batch, err := pull.FetchBatch(10, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("pull the consumer of %s: %v", sessionID, err)
	}
	arrivals := batch.Messages()
	var messages []*natsgo.Msg
	testwait.Until(t, fmt.Sprintf("the pull of %s's consumer to read the stream past sequence %d and hand over every message it delivered", sessionID, through), func() (string, bool) {
		for arrivals != nil {
			select {
			case message, open := <-arrivals:
				if !open {
					// The server ended the request at its expiry, past which nothing more
					// arrives; the consumer's state alone decides the wait from here.
					arrivals = nil
					if err := batch.Error(); err != nil {
						t.Fatalf("the pull of %s's consumer ended with %v", sessionID, err)
					}
					continue
				}
				messages = append(messages, message)
				continue
			default:
			}
			break
		}
		info, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			t.Fatalf("read the consumer of %s during its pull: %v", sessionID, err)
		}
		delivered := info.Delivered.Consumer - before.Delivered.Consumer
		return fmt.Sprintf("read through stream sequence %d, %d delivered, %d received", info.Delivered.Stream, delivered, len(messages)),
			info.Delivered.Stream >= through && uint64(len(messages)) == delivered
	})
	cancel()
	// Stop the client reader before dropping its subscription, then send a request on that same
	// connection. Its answer proves the server processed the unsubscribe, so the old pull cannot
	// take a message meant for the next pull after re-registration.
	testwait.Receive(t, "the cancelled pull's client reader to stop", batch.Done())
	if err := batch.Error(); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("finish the pull of %s's consumer: %v", sessionID, err)
	}
	if err := pull.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the finished pull of %s's consumer: %v", sessionID, err)
	}
	if _, err := js.ConsumerInfo(bus.Stream, name); err != nil {
		t.Fatalf("confirm the server processed %s's pull unsubscribe: %v", sessionID, err)
	}
	subjects := make([]string, 0, len(messages))
	for _, message := range messages {
		subjects = append(subjects, message.Subject)
		if err := message.Ack(); err != nil {
			t.Fatalf("ack %s: %v", message.Subject, err)
		}
	}
	return subjects
}

// A session follows a topic no stream subject captures when it registers; the newer build's start
// then adds the subject, a message is stored on the topic, the session's relay sends one pull,
// and only after it does the session register again. The message is delivered: the registration
// kept the topic in the row and in the consumer's filter (bus.CanFilterOn), which
// nats-server takes for a subject no stream subject captures, so the pull hands it over.
//
// Before the filter kept such a topic, the first registration left it out of the row and the
// filter, the pull found nothing under a filter of the agent subject alone and moved the
// consumer past the message (nats-server v2.15.1 consumer.go:5066-5073), and the next
// registration's wider filter kept that position (consumer.go:2695-2754): the message was never
// delivered.
func TestATopicAddedAfterItsRegistrationIsDeliveredAcrossAnEmptyPull(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_roll_empty_pull"
	url := testnats.URL(t)
	rig, js := rollWindowRig(t, url, url)

	rig.subscribe(t, consumerRegistration(sessionID, "e", rollTopic))
	addStreamSubject(t, js, rollNewerSubject)
	sequence := rig.store(t, rollTopic)
	delivered := pullOnce(t, js, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "e", rollTopic))
	delivered = append(delivered, pullOnce(t, js, sessionID)...)

	if !slices.Contains(delivered, rollTopic) {
		t.Fatalf("the message stored on %s at stream sequence %d, after the newer build added %s, was never delivered to %s across one pull and its next registration: the consumer delivered %v, and filters on %v",
			rollTopic, sequence, rollNewerSubject, sessionID, delivered, rig.filters(t, sessionID))
	}
}

// As TestATopicAddedAfterItsRegistrationIsDeliveredAcrossAnEmptyPull, with a message on the
// session's own agent subject stored after the one on the topic and delivered by that pull before
// the next registration. The message on the topic is delivered too, by the same pull.
//
// Before the filter kept such a topic, the pull delivered the agent subject's message alone, which
// moved the consumer past the message on the topic, and the next registration's wider filter kept
// that position: the message on the topic was never delivered.
func TestATopicAddedAfterItsRegistrationIsDeliveredAcrossAMessageDeliveredBeforeTheNextRegistration(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_roll_delivered_between"
	url := testnats.URL(t)
	rig, js := rollWindowRig(t, url, url)
	own := contracts.LegacyAgentSubject(sessionID)

	rig.subscribe(t, consumerRegistration(sessionID, "e", rollTopic))
	addStreamSubject(t, js, rollNewerSubject)
	sequence := rig.store(t, rollTopic)
	rig.store(t, own)
	delivered := pullOnce(t, js, sessionID)
	if !slices.Contains(delivered, own) {
		t.Fatalf("the pull before the next registration delivered %v, want the message on %s among them; the row needs a message delivered in between", delivered, own)
	}
	rig.subscribe(t, consumerRegistration(sessionID, "e", rollTopic))
	delivered = append(delivered, pullOnce(t, js, sessionID)...)

	if !slices.Contains(delivered, rollTopic) {
		t.Fatalf("the message stored on %s at stream sequence %d, after the newer build added %s, was never delivered to %s across a delivery on %s and its next registration: the consumer delivered %v, and filters on %v",
			rollTopic, sequence, rollNewerSubject, sessionID, own, delivered, rig.filters(t, sessionID))
	}
}

// A topic no stream subject ever captures is kept in the session's interest row and in its
// consumer's filter, with the warning that nothing is delivered on it until a stream subject
// captures it. The consumer is created and updated on that filter like any other, and a core
// publish on the topic, which no stream stores, delivers nothing and fails nothing.
func TestATopicNoStreamCapturesIsKeptInTheRowAndTheFilterAndDeliversNothing(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_never_captured"
		topic     = "notifications.lxspec.probe.never"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream captures", topic)
	}
	url := testnats.URL(t)
	rig, js := rollWindowRig(t, url, url)
	own := contracts.LegacyAgentSubject(sessionID)

	for registration := range 2 {
		answer := rig.subscribe(t, consumerRegistration(sessionID, "e", topic))
		stored, _, err := rig.harness.registry.RefreshAt(t.Context(), sessionID)
		if err != nil {
			t.Fatalf("read %s's interest row: %v", sessionID, err)
		}
		if want := []string{own, topic}; !slices.Equal(stored.Topics, want) {
			t.Fatalf("registration %d stored %v, want %v: the topic no stream subject captures is kept", registration+1, stored.Topics, want)
		}
		// The filter carries every form of each subject (bus.SessionConsumerFilters), the kept topic
		// among them.
		if want := bus.SessionConsumerFilters([]string{own, topic}); !slices.Equal(rig.filters(t, sessionID), want) {
			t.Fatalf("registration %d left the consumer of %s filtering on %v, want %v", registration+1, sessionID, rig.filters(t, sessionID), want)
		}
		if want := []string{listenerwire.UncapturedTopicWarning(topic, sessionID)}; !slices.Equal(answer.Warnings, want) {
			t.Fatalf("registration %d warnings = %q, want only %q", registration+1, answer.Warnings, want)
		}
	}

	if err := rig.harness.client.Conn.Publish(topic, []byte("stored by no stream")); err != nil {
		t.Fatalf("publish on %s: %v", topic, err)
	}
	// The marker uses the core publisher's connection, so the stream sees it after the
	// uncaptured publish. The consumer must deliver the marker before anything else.
	marker := id.New()
	if _, err := rig.harness.client.JS().Publish(own, []byte(marker), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", own, err)
	}
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	pull, err := js.PullSubscribe("", name, natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("bind the consumer of %s: %v", sessionID, err)
	}
	defer func() { _ = pull.Unsubscribe() }()
	messages, err := pull.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(messages) != 1 {
		t.Fatalf("pull the marker for %s: %d messages, %v", sessionID, len(messages), err)
	}
	if message := messages[0]; message.Subject != own || string(message.Data) != marker {
		t.Fatalf("the consumer of %s delivered %s %q before the marker, want nothing from the uncaptured publish on %s", sessionID, message.Subject, message.Data, topic)
	}
	if err := messages[0].Ack(); err != nil {
		t.Fatalf("ack the marker: %v", err)
	}
}

// A session follows a topic no stream subject captures yet, its process is released, and the
// reaper stops its row past the grace: the stopped row keeps the topic, which a consumer can filter
// on (store.keptTopics, bus.CanFilterOn). Once the newer build's start adds the subject that
// captures the topic, a message stored on it wakes the session once, on that topic
// (store.Registry.MatchStopped, reportFollowedWakes).
//
// Before the stopped row kept such a topic, the reaper kept only a topic a subject this build
// compiles into the stream captures (bus.StreamCaptures): the row had nothing left to keep, the
// reaper deleted it, and the message stored on the topic once a subject captured it woke no one.
func TestAStoppedRowKeepsAnUncapturedTopicAndWakesOnceASubjectCapturesIt(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_roll_stopped_follower"
	url := testnats.URL(t)
	rig, js := rollWindowRig(t, url, url)
	// The rig's delivery bounds are held before its first request (holdRigDeliveryBounds), so the
	// one stored wake the handler below raises is not ended by its attempt's bound on the
	// machine's clock.
	holdRigDeliveryBounds(t, rig)

	releaseFollowedSession(t, rig, sessionID, rollTopic)
	reapFollowedSession(t, rig, sessionID)
	// Not fatal: the wake below is asked for too, so a run whose reaper deleted the row also shows
	// that no wake came.
	row, held := rig.harness.registry.Cached(sessionID)
	if !held || !row.Stopped || row.MachineID != "" || !slices.Equal(row.Topics, []string{rollTopic}) {
		t.Errorf("past the grace the reaper left %s with row %+v (held %t), want a stopped row naming no listener and keeping %s, which no stream subject captures yet",
			sessionID, row, held, rollTopic)
	}

	addStreamSubject(t, js, rollNewerSubject)
	handler := durableTestHandler(t, wireTestRoleForwarder(t, rig.harness.config))
	conn := rig.harness.client.Conn
	reports := subscribeWakes(t, conn)
	handFollowedMessage(t, rig.harness.client, handler, rig.store(t, rollTopic))
	requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), rollTopic, sessionID)
}

// A followed topic whose second form only a newer build's subject captures is in the session's
// consumer filter in both forms from its registration on, and a message stored on that second form
// once the newer build has added the subject is delivered. The filter is the join of two steps: the
// keep predicate (bus.CanFilterOn) is asked of the topic the session followed
// (sessionConsumerFilter), and the session consumers then filter on every form of each kept topic
// (bus.SessionConsumerFilters, contracts.TopicForms), judging no form. The deployed stream here is
// an older build's whose one issue subject captures the issue's old form,
// notifications.dispatch.issue.INFRA-12.>, and the newer build's start adds
// notifications.dispatch.issue.INFRA.>, which captures the form with the project first that a
// producer moving to the new names publishes on.
//
// A filter that judged each form on the deployed stream's subjects as this listener last read them
// would leave the new form out at the registration, and the consumer, which moves past a message
// its filter does not match, would skip what the stream stores on that form after the newer
// build's start until a later write of the filter took the form in.
func TestAFollowedTopicWhoseSecondFormOnlyANewerSubjectCapturesKeepsBothFormsInTheFilter(t *testing.T) {
	t.Parallel()
	const (
		sessionID   = "ses_roll_second_form"
		olderIssues = "notifications.dispatch.issue.INFRA-12.>"
		newerIssues = "notifications.dispatch.issue.INFRA.>"
	)
	followed := contracts.LegacyDispatchIssueSubject("INFRA-12", ">")
	second := contracts.DispatchIssueSubject("INFRA", "INFRA-12", ">")
	if forms := contracts.TopicForms(followed); !slices.Contains(forms, second) {
		t.Fatalf("the forms of %s are %v, want %s among them", followed, forms, second)
	}
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	// The older build's stream: this build's subjects but its issue subject, and the older one
	// that captures the followed topic's first form alone, under a generation this build leaves as
	// it is (deployNewerBuildsStream).
	subjects := slices.DeleteFunc(bus.StreamCarriedSubjects(), func(subject string) bool {
		return strings.HasPrefix(subject, "notifications.dispatch.")
	})
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name:      bus.Stream,
		Subjects:  append(subjects, olderIssues),
		Retention: natsgo.LimitsPolicy,
		Discard:   natsgo.DiscardNew,
		Storage:   natsgo.FileStorage,
		Metadata:  map[string]string{bus.StreamIDMetadataKey: id.New(), "dispatch.stream-generation": "1000000"},
	}); err != nil {
		t.Fatalf("the older build creates %s: %v", bus.Stream, err)
	}
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	if !client.DeployedStreamCaptures(followed) || client.DeployedStreamCaptures(second) {
		t.Fatalf("the listener judges %s captured %t and %s captured %t; the row needs the first form captured and the second not",
			followed, client.DeployedStreamCaptures(followed), second, client.DeployedStreamCaptures(second))
	}
	rig := newSessionConsumerRigOn(t, client, url)
	holdRouteBounds(rig.deps)

	rig.subscribe(t, consumerRegistration(sessionID, "e", followed))
	filters := rig.filters(t, sessionID)
	for _, form := range []string{followed, second} {
		if !slices.Contains(filters, form) {
			t.Fatalf("the consumer of %s filters on %v after its registration, want %s among them: each form of %s, the one no stream subject captures yet included",
				sessionID, filters, form, followed)
		}
	}
	addStreamSubject(t, js, newerIssues)
	stored := contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created")
	sequence := rig.store(t, stored)
	if delivered := pullOnce(t, js, sessionID); !slices.Contains(delivered, stored) {
		t.Fatalf("the message stored on %s at stream sequence %d, after the newer build added %s, was not delivered to %s: the consumer delivered %v, and filters on %v",
			stored, sequence, newerIssues, sessionID, delivered, rig.filters(t, sessionID))
	}
}
