package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	natsgo "github.com/nats-io/nats.go"
)

const (
	rollNewerSubject = "notifications.x.>"
	rollTopic        = "notifications.x.roll"
	rollRereadGap    = 250 * time.Millisecond
	rollPull         = 300 * time.Millisecond
)

func rollWindowRig(t *testing.T, url, dial string, options ...bus.ConnectOption) (*sessionConsumerRig, natsgo.JetStreamContext) {
	t.Helper()
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the rows need a topic only a newer build's subject captures", rollTopic)
	}
	deployNewerBuildsStream(t, url)
	client, err := bus.ConnectOwningStream([]string{dial}, append([]bus.ConnectOption{bus.WithReplicas(1)}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigOn(t, client, url)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	return rig, js
}

func addStreamSubject(t *testing.T, js natsgo.JetStreamContext, subject string) {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := info.Config
	config.Subjects = append(slices.Clone(config.Subjects), subject)
	if _, err := js.UpdateStream(&config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("the newer build adds %s: %v", subject, err)
	}
}

func publishOn(handler http.Handler, topic string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish",
		strings.NewReader(`{"topic":"`+topic+`","message":"hello"}`)))
	return recorder
}

func requireStored(t *testing.T, js natsgo.JetStreamContext, topic string) {
	t.Helper()
	testwait.Until(t, "the stream to hold the message published on "+topic, func() (string, bool) {
		_, err := js.GetLastMsg(bus.Stream, topic, testnats.MaxWait(t))
		if err != nil {
			return err.Error(), false
		}
		return "stored", true
	})
}

func TestAPublishOnATopicASubjectAddedInsideTheRereadGapCapturesIsNotRefused(t *testing.T) {
	t.Parallel()
	const uncaptured = "notifications.lxspec.probe.gap"
	url := testnats.URL(t)
	rereads := clocktest.New(time.Now())
	rig, js := rollWindowRig(t, url, url, bus.WithSubjectsRereadClock(rereads), bus.WithStreamSubjectsRefresh(24*time.Hour))
	onStillClock(rig.deps, clocktest.New(time.Now()))
	if ended := rig.deps.client.SubjectsRereadEnded(); !ended.IsZero() {
		t.Fatalf("a read of the stream's subjects ended at %s before the row's first publish, on a reread clock that stands still: that publish would wait out a gap the clock never ends", ended)
	}

	if answer := publishOn(rig.mux, uncaptured); answer.Code != http.StatusBadRequest {
		t.Fatalf("a publish on %s, which no stream captures, was answered %d %s, want 400", uncaptured, answer.Code, answer.Body.String())
	}
	read := rig.deps.client.SubjectsRereadEnded()
	if read.IsZero() {
		t.Fatal("the refused publish ended no read of the stream's subjects; the row needs the read whose end the gap runs from")
	}
	addStreamSubject(t, js, rollNewerSubject)
	if rig.deps.client.DeployedStreamCaptures(rollTopic) {
		t.Fatalf("the listener judged %s captured before reading the subjects again; the row needs the subjects it read before the newer build's start", rollTopic)
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- publishOn(rig.mux, rollTopic) }()
	gapEnd := read.Add(rollRereadGap)
	testwait.Until(t, "the publish to arm its wait out of the rest of the reread gap, to "+gapEnd.String(), func() ([]time.Time, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("a publish on %s asked inside %s of the listener's last read was answered %d %s before that gap ended: it did not wait out the gap",
				rollTopic, rollRereadGap, answer.Code, answer.Body.String())
		default:
		}
		armed := rereads.Armed()
		return armed, slices.ContainsFunc(armed, gapEnd.Equal)
	})
	rereads.Set(gapEnd)
	answer := testwait.Receive(t, "the publish on "+rollTopic+" to answer once the reread gap has passed", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("a publish on %s, which the subject the newer build added inside %s of the listener's last read captures, was answered %d %s: refused on the subjects that read held",
			rollTopic, rollRereadGap, answer.Code, answer.Body.String())
	}
	requireStored(t, js, rollTopic)
}

func TestAPublishWhoseReadOfTheSubjectsGoesUnansweredIsNotRefused(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	rig, js := rollWindowRig(t, url, relay.URL(), heldClient(t, bus.WithRequestWait(0), bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld))...)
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
	admin, err := bus.ConnectOwningStream([]string{granted.AdminURL}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	registry, err := store.Open(t.Context(), bustest.Fixture(admin.Conn), store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(admin.Conn), session.WithSessionReplicas(1))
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

func pullOnce(t *testing.T, js natsgo.JetStreamContext, sessionID string) []string {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	pull, err := js.PullSubscribe("", name, natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("bind the consumer of %s: %v", sessionID, err)
	}
	defer func() { _ = pull.Unsubscribe() }()
	messages, err := pull.Fetch(10, natsgo.MaxWait(rollPull))
	if err != nil && !errors.Is(err, natsgo.ErrTimeout) {
		t.Fatalf("pull the consumer of %s: %v", sessionID, err)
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

//nolint:paralleltest // its pull waits 300 ms (rollPull) for a message handed it at once.
func TestATopicAddedAfterItsRegistrationIsDeliveredAcrossAnEmptyPull(t *testing.T) {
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

//nolint:paralleltest // its pull waits 300 ms (rollPull) for a message handed it at once.
func TestATopicAddedAfterItsRegistrationIsDeliveredAcrossAMessageDeliveredBeforeTheNextRegistration(t *testing.T) {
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
		if want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), []string{topic}); !slices.Equal(rig.filters(t, sessionID), want) {
			t.Fatalf("registration %d left the consumer of %s filtering on %v, want %v", registration+1, sessionID, rig.filters(t, sessionID), want)
		}
		if want := []string{listenerwire.UncapturedTopicWarning(topic, sessionID)}; !slices.Equal(answer.Warnings, want) {
			t.Fatalf("registration %d warnings = %q, want only %q", registration+1, answer.Warnings, want)
		}
	}

	if err := rig.harness.client.Conn.Publish(topic, []byte("stored by no stream")); err != nil {
		t.Fatalf("publish on %s: %v", topic, err)
	}
	if err := rig.harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if delivered := pullOnce(t, js, sessionID); len(delivered) != 0 {
		t.Fatalf("the consumer of %s delivered %v, want nothing: no stream stores %s", sessionID, delivered, topic)
	}
}

func TestAStoppedRowKeepsAnUncapturedTopicAndWakesOnceASubjectCapturesIt(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_roll_stopped_follower"
	url := testnats.URL(t)
	rig, js := rollWindowRig(t, url, url)

	releaseFollowedSession(t, rig, sessionID, rollTopic)
	reapFollowedSession(t, rig, sessionID)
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

//nolint:paralleltest // its pull waits 300 ms (rollPull) for a message handed it at once.
func TestAFollowedTopicWhoseSecondFormOnlyANewerSubjectCapturesKeepsBothFormsInTheFilter(t *testing.T) {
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
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	if !client.DeployedStreamCaptures(followed) || client.DeployedStreamCaptures(second) {
		t.Fatalf("the listener judges %s captured %t and %s captured %t; the row needs the first form captured and the second not",
			followed, client.DeployedStreamCaptures(followed), second, client.DeployedStreamCaptures(second))
	}
	rig := newSessionConsumerRigOn(t, client, url)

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
