package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/servicedurables"
)

// The listener, the sessions, the subjects and the build flags of l-v-acks.
const (
	acksMachine = "acks-box"
	acksToken   = "acks-test-token"
	// acksNakSession follows acksNakTopic with a live record that names no way of receiving, so
	// the listener's fan-out NAKs every delivery of a message there until the durable's limit ends
	// it (fanoutDelivery, session.Resolve's ErrNoSessionRecord).
	acksNakSession = "ses_acks_nak"
	acksNakTopic   = "notifications.team.acks-nak"
	// acksQuietTopic is a team subject no session follows: the listener acknowledges each message
	// on it unread (durableNeedsDelivery).
	acksQuietTopic = "notifications.team.acks-quiet"
	// acksSession is a session in consumer delivery that follows acksSessionTopic. The listener
	// relays each message there from the session's own consumer to the session's stand-in and,
	// once the stand-in answers done, acknowledges it on that consumer, which is no service durable
	// (bus.IsServiceDurable). The listener's durable acknowledges the same message unread, since
	// the session's consumer holds it (durableNeedsDelivery). The listener runs the fixed naming
	// mode (ENVOY_CONSUMER_NAMES unset), so the consumer is s-<session id> (bus.SessionConsumerName).
	acksSession      = "ses_acks_consumer"
	acksSessionTopic = "notifications.team.acks-consumer"
	// acksLimit is the listener durable's delivery limit (main.consumerMaxDeliverBuild) and
	// Dispatch's bound on the deliveries of an envelope whose head row cannot be stored
	// (delivery.headWriteMaxDeliveriesBuild) in this test's builds.
	acksLimit = 3
)

// l-v-acks (docs/architecture.md, "Service durables"): each acknowledgement a program sends a
// service durable of its own is counted where it is sent, under the durable's value, on a NATS
// server of the test's own, the listener built with a delivery limit of 3 and a retry delay of 1 s
// (main.consumerMaxDeliverBuild, main.durableRetryDelayBuild), and Dispatch's server, with a
// Postgres of its own and a GitHub App, built with an intake bound of 3 deliveries for a head row
// (delivery.headWriteMaxDeliveriesBuild). Its first subtest holds every durable the stream holds to
// its value. A session in consumer delivery, registered through the listener with a stand-in that
// answers each frame done, takes its messages from its own consumer and acknowledges them there.
// Each step then stores a stated set of messages, waits until the server holds each durable's and
// the session consumer's messages answered, and reads both programs' /metrics against the baseline
// read before any of them: the listener's acked count grows by the messages its durable
// acknowledged, those no session needs and those the session's consumer holds among them, and the
// message the limit ended counts once as terminal and in no acknowledgement; each of Dispatch's
// three durables' acked count grows by the messages it acknowledged, the given-up envelope among
// them, which also counts once as a give-up; nothing else moves, so no acknowledgement the server
// shows taken on the session's consumer counts in either program's series; and no sample of either
// series names a session's consumer or the census.
func TestEachAcknowledgementIsCountedWhereItIsSent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedDeliverySettings(t, database)
	// The App's GitHub: every read the server makes answers an empty list (the shape
	// TestAProcessStartedWhileNATSIsDownServesAndConnectsLater gives it); no measured message
	// reads GitHub.
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	}))
	t.Cleanup(github.Close)
	_, natsURL := testnats.Start(t)
	dispatchBinary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch-acks", Flags: []string{
		"-ldflags", fmt.Sprintf("-X github.com/sjawhar/envoy/internal/dispatch/delivery.headWriteMaxDeliveriesBuild=%d", acksLimit),
	}})
	dispatch := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, Binary: dispatchBinary, Env: githubAppEnv(t, github.URL),
	})
	dispatch.waitHealthy(t)
	r := newAcksRig(t, natsURL, dispatch)
	r.listener = listenertest.Start(t, listenertest.Options{
		Binary: listenertest.Binary(t, listenertest.Build{X: []string{
			fmt.Sprintf("main.consumerMaxDeliverBuild=%d", acksLimit),
			"main.durableRetryDelayBuild=1s",
		}}),
		NATSURL: natsURL, MachineID: acksMachine, Token: acksToken,
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener:\n%s", r.listener.Output.String())
		}
	})
	r.listener.AwaitHealthy(t)
	r.bound(t)

	t.Run("TestEveryDurableOnTheStreamHasItsValue", r.everyDurableHasItsValue)

	// The nak target: a live session of the listener's machine following acksNakTopic, whose record
	// names no way of receiving (no consumer delivery), written straight into the buckets the
	// listener watches, and held by the listener before any measured message.
	r.writeNakTarget(t)
	r.registerSession(t)
	r.quiet(t)
	listenerBefore, dispatchBefore := r.listener.Metrics(t), r.dispatchMetrics(t)

	// Step 1: messages no session needs, which the listener acknowledges unread.
	r.step(t, "messages no session needs", 0, r.store(t, acksQuietTopic, ""), r.store(t, acksQuietTopic, ""), r.store(t, acksQuietTopic, ""))
	// Step 2: messages the session's consumer holds: the listener relays each to the session and
	// acknowledges it on that consumer once the session answers done, and its durable acknowledges
	// each unread.
	r.step(t, "the session's messages", 0, r.store(t, acksSessionTopic, ""), r.store(t, acksSessionTopic, ""))
	// Step 3: a message the fan-out NAKs at every delivery until the limit ends it.
	r.step(t, "the message the limit ends", 1, r.store(t, acksNakTopic, ""))
	// Step 4: Dispatch's durables' messages, each also on the listener's: two pull request events
	// no route handles, a job event of a repository the settings do not deploy, which both
	// delivery durables take, and two state messages of a project with no Legion setting.
	r.step(t, "Dispatch's messages", 0,
		r.store(t, contracts.GithubResourceSubject("acme", "widgets", "pr", "9301"), `{"kind":"review","repo":"acme/widgets","number":"9301"}`),
		r.store(t, contracts.GithubResourceSubject("acme", "widgets", "pr", "9302"), `{"kind":"checks","repo":"acme/widgets","number":"9302"}`),
		r.store(t, "notifications.github.acme.elsewhere.job.700.completed", `{"kind":"job","repo":"acme/elsewhere","run_id":"700"}`),
		r.store(t, contracts.LegionStateSubject("acks"), acksStatePayload(1)),
		r.store(t, contracts.LegionStateSubject("acks"), acksStatePayload(2)),
	)
	// Step 5: a merged pull request whose head row Dispatch cannot store: branch_commits is dropped
	// on its database, as delivery's withoutBranchCommits drops it, so the intake hands the envelope
	// back until its bound and then gives it up and acknowledges it.
	if _, err := database.Pool.Exec(testwait.Context(t), "drop table branch_commits"); err != nil {
		t.Fatalf("drop branch_commits on Dispatch's database: %v", err)
	}
	r.step(t, "the envelope Dispatch gives up", 0, r.store(t, contracts.GithubResourceSubject("acme", "widgets", "pr", "9303"),
		`{"kind":"pr","action":"closed","merged":"true","repo":"acme/widgets","number":"9303","author":"octocat","base_ref":"integration/x",`+
			`"head_sha":"1111111111111111111111111111111111111111","merge_commit_sha":"2222222222222222222222222222222222222222"}`))

	r.requireStreamHoldsOnlyTheSteps(t)
	r.requireSessionAcknowledged(t)
	r.requireCounts(t, listenerBefore, dispatchBefore)
}

// acksRig is l-v-acks's view of the stream, the two programs and what the test stored.
type acksRig struct {
	url      string
	js       jetstream.JetStream
	legacy   natsgo.JetStreamContext
	stream   jetstream.Stream
	dispatch *dispatchProcess
	listener *listenertest.Listener
	// filters is each measured durable's filter subjects, and the session consumer's, as the server
	// holds them.
	filters map[string][]string
	// head is the stream's last sequence before the first measured message, and stored every
	// message the test stored from then on, by sequence.
	head   uint64
	stored map[uint64]string
	// ended is how many of the stored messages the listener durable's limit ends.
	ended int
	// session is acksSession, in consumer delivery (registerSession).
	session *acksConsumerSession
}

// acksConsumerSession is acksSession's consumer on the stream and its stand-in; before and frames
// are the consumer's state at the server and the frames the stand-in received at the baseline, and
// acked the acknowledgements the consumer took from then on (requireSessionAcknowledged).
type acksConsumerSession struct {
	consumer string
	standIn  *listenertest.StandIn
	before   *natsgo.ConsumerInfo
	frames   int
	acked    int
}

// The durables l-v-acks measures: the listener's machine durable and Dispatch's three.
var acksDispatchDurables = []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable}

// newAcksRig waits for the notification stream Dispatch's server makes.
func newAcksRig(t *testing.T, url string, dispatch *dispatchProcess) *acksRig {
	t.Helper()
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open the legacy JetStream context: %v", err)
	}
	ctx := testwait.Context(t)
	stream := testwait.Until(t, "the notification stream Dispatch's server makes", func() (jetstream.Stream, bool) {
		stream, err := js.Stream(ctx, bus.Stream)
		return stream, err == nil
	})
	return &acksRig{url: url, js: js, legacy: legacy, stream: stream, dispatch: dispatch, filters: map[string][]string{}, stored: map[uint64]string{}}
}

// measured is the names of the four durables the test measures.
func (r *acksRig) measured() []string {
	return append([]string{bus.ListenerDurable(acksMachine)}, acksDispatchDurables...)
}

// answering is the consumers whose answers the test waits for and reads at the server: the
// measured durables and the session's consumer.
func (r *acksRig) answering() []string {
	return append(r.measured(), r.session.consumer)
}

// consumerInfo is durable's state at the server. The measured durables are push consumers, which
// nats.go's jetstream package refuses to open (jetstream.ErrNotPullConsumer), so it reads them
// through the legacy context.
func (r *acksRig) consumerInfo(durable string) (*natsgo.ConsumerInfo, error) {
	return r.legacy.ConsumerInfo(bus.Stream, durable)
}

// bound waits until each measured durable is bound to its program, and keeps its filters.
func (r *acksRig) bound(t *testing.T) {
	t.Helper()
	for _, durable := range r.measured() {
		info := testwait.Until(t, durable+" to be bound to its program", func() (*natsgo.ConsumerInfo, bool) {
			info, err := r.consumerInfo(durable)
			return info, err == nil && info.PushBound
		})
		r.filters[durable] = acksFilters(info)
	}
}

// acksFilters is info's filter subjects.
func acksFilters(info *natsgo.ConsumerInfo) []string {
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	return filters
}

// takes reports whether durable's filters take subject.
func (r *acksRig) takes(durable, subject string) bool {
	return slices.ContainsFunc(r.filters[durable], func(filter string) bool { return bus.SubjectContains(filter, subject) })
}

// everyDurableHasItsValue is TestEveryDurableOnTheStreamHasItsValue: with the daemon's three
// durables of a project and the OSS Verify Job's made beside the programs' own, every consumer of
// the stream that is a service durable (bus.IsServiceDurable) has a value other than other, and
// every value but other names one of them.
func (r *acksRig) everyDurableHasItsValue(t *testing.T) {
	ctx := testwait.Context(t)
	for _, name := range []string{"legion-go-acme-wake", "legion-go-acme-dispatch", "legion-go-acme-github", "ossv-find-builder"} {
		if _, err := r.stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
			Durable: name, FilterSubject: "notifications.legion.acme.durables." + name, AckPolicy: jetstream.AckExplicitPolicy,
		}); err != nil {
			t.Fatalf("make the durable %s: %v", name, err)
		}
	}
	taken := map[string]bool{}
	list := r.stream.ListConsumers(ctx)
	for info := range list.Info() {
		if !bus.IsServiceDurable(info) {
			continue
		}
		value := servicedurables.Label(info.Name)
		if value == "other" {
			t.Errorf("the service durable %s on the stream has the value other", info.Name)
		}
		taken[value] = true
	}
	if err := list.Err(); err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	for _, value := range servicedurables.Values() {
		if value != "other" && !taken[value] {
			t.Errorf("no durable on the stream has the value %s", value)
		}
	}
}

// writeNakTarget writes acksNakSession's interest row and record, as a session registered through
// the listener's machine on the core path left them, and waits for the listener to hold both.
func (r *acksRig) writeNakTarget(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, r.url)
	interests, err := envoystore.Open(ctx, conn, envoystore.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(interests.StopWatch)
	if _, err := interests.UpsertWithin(ctx, envoystore.Interest{SessionID: acksNakSession, MachineID: acksMachine}, []string{acksNakTopic}); err != nil {
		t.Fatalf("write %s's interest row: %v", acksNakSession, err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if _, _, err := sessions.PutWithin(ctx, acksNakSession, session.SessionEntry{SelfSubscribed: true, MachineID: acksMachine}); err != nil {
		t.Fatalf("write %s's record: %v", acksNakSession, err)
	}
	testwait.Until(t, "the listener to hold "+acksNakSession+"'s row and record", func() (string, bool) {
		_, rows := r.listener.Call(t, http.MethodGet, "/v1/interests/", "")
		_, records := r.listener.Call(t, http.MethodGet, "/v1/sessions", "")
		return rows + "\n" + records, strings.Contains(rows, acksNakTopic) && strings.Contains(records, acksNakSession)
	})
}

// registerSession registers acksSession through the listener's /v1/interests/subscribe in consumer
// delivery, following acksSessionTopic, with a stand-in that answers each frame received and done,
// as a plugin that wrote it does (listenertest.Done), and keeps its consumer's filters. It then
// stores one message on that topic, outside the messages the test counts, and waits until the
// server holds it acknowledged on the session's consumer: the listener holds the session and
// relays to it before any measured message.
func (r *acksRig) registerSession(t *testing.T) {
	t.Helper()
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, r.url), acksSession, listenertest.Done)
	register(t, r.listener, trafficSession{id: acksSession, plugin: trafficPiNew, topics: []string{acksSessionTopic}})
	consumer, _ := bus.SessionConsumerName(acksSession)
	info := testwait.Until(t, consumer+", "+acksSession+"'s consumer, on the stream", func() (*natsgo.ConsumerInfo, bool) {
		info, err := r.consumerInfo(consumer)
		return info, err == nil
	})
	r.filters[consumer] = acksFilters(info)
	if !r.takes(consumer, acksSessionTopic) {
		t.Fatalf("UNKNOWN: %s's filters %v leave out %s, the topic its session follows", consumer, r.filters[consumer], acksSessionTopic)
	}
	seq := r.publish(t, acksSessionTopic, "")
	testwait.Until(t, consumer+" to hold the message stored before the baseline acknowledged", func() (string, bool) {
		state, err := r.consumerInfo(consumer)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor %d, ack pending %d, frames %d", state.AckFloor.Stream, state.NumAckPending, standIn.Frames()),
			state.AckFloor.Stream >= seq && state.NumAckPending == 0
	})
	r.session = &acksConsumerSession{consumer: consumer, standIn: standIn}
}

// quiet waits until every measured durable and the session's consumer hold nothing to deliver and
// nothing unacknowledged, so the baseline read after it is read before any measured message, and
// keeps the session consumer's state at the server and its stand-in's frames as their baseline.
func (r *acksRig) quiet(t *testing.T) {
	t.Helper()
	for _, durable := range r.answering() {
		testwait.Until(t, durable+" to hold nothing pending", func() (string, bool) {
			state, err := r.consumerInfo(durable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("pending %d, ack pending %d", state.NumPending, state.NumAckPending), state.NumPending == 0 && state.NumAckPending == 0
		})
	}
	info, err := r.stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	r.head = info.State.LastSeq
	before, err := r.consumerInfo(r.session.consumer)
	if err != nil {
		t.Fatalf("read %s: %v", r.session.consumer, err)
	}
	r.session.before, r.session.frames = before, r.session.standIn.Frames()
}

// store stores one envelope on subject with payload as publish does, and keeps it among the
// messages the test stored.
func (r *acksRig) store(t *testing.T, subject, payload string) uint64 {
	t.Helper()
	seq := r.publish(t, subject, payload)
	r.stored[seq] = subject
	return seq
}

// publish stores one envelope on subject with payload, straight into the stream, and answers its
// sequence, which the server's acknowledgement proves stored. The envelope validates, as the
// listener's decode requires, so the listener reaches its delivery decision for it.
func (r *acksRig) publish(t *testing.T, subject, payload string) uint64 {
	t.Helper()
	id := fmt.Sprintf("acks-%d", time.Now().UnixNano())
	envelope := contracts.Envelope{
		EventID: id, Source: "agent", SourceEventID: id, Topic: subject, Payload: payload, DedupeKey: id,
		PayloadSummary: "l-v-acks on " + subject, TraceID: id, IssuedAt: contracts.NowMillis(),
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("UNKNOWN: the envelope the test stores on %s does not validate: %v", subject, err)
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode a message on %s: %v", subject, err)
	}
	ack, err := r.js.Publish(testwait.Context(t), subject, data)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

// step is one step of stored messages, ended of which the listener durable's limit ends: it waits
// until each measured durable, and the session's consumer, that takes one of them holds nothing
// pending or unacknowledged, its delivered position past the last it takes, and logs both
// programs' counts.
func (r *acksRig) step(t *testing.T, what string, ended int, sequences ...uint64) {
	t.Helper()
	r.ended += ended
	for _, durable := range r.answering() {
		last := uint64(0)
		for _, seq := range sequences {
			if r.takes(durable, r.stored[seq]) {
				last = max(last, seq)
			}
		}
		if last == 0 {
			continue
		}
		testwait.Until(t, fmt.Sprintf("%s to have answered every message of %s through %d", durable, what, last), func() (string, bool) {
			state, err := r.consumerInfo(durable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("delivered %d, pending %d, ack pending %d, ack floor %d", state.Delivered.Stream, state.NumPending, state.NumAckPending, state.AckFloor.Stream),
				state.Delivered.Stream >= last && state.NumPending == 0 && state.NumAckPending == 0
		})
	}
	t.Logf("after %s:\nlistener:\n%s\nDispatch:\n%s", what, acksLines(r.listener.Metrics(t)), acksLines(r.dispatchMetrics(t)))
}

// requireStreamHoldsOnlyTheSteps fails where the filters of a measured durable or of the session's
// consumer take a message stored past the baseline that the test did not store, which would make
// the counts below no count of the test's own, and requires the acknowledgement floor at the server
// of each of them past the last message it acknowledged.
func (r *acksRig) requireStreamHoldsOnlyTheSteps(t *testing.T) {
	t.Helper()
	info, err := r.stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	for seq := r.head + 1; seq <= info.State.LastSeq; seq++ {
		if _, stored := r.stored[seq]; stored {
			continue
		}
		message, err := r.stream.GetMsg(testwait.Context(t), seq)
		if err != nil {
			continue
		}
		for _, durable := range r.answering() {
			if r.takes(durable, message.Subject) {
				t.Fatalf("UNKNOWN: the stream holds %s at %d, which %s takes and the test did not store", message.Subject, seq, durable)
			}
		}
	}
	for _, durable := range r.answering() {
		last := uint64(0)
		for seq, subject := range r.stored {
			if r.takes(durable, subject) && subject != acksNakTopic {
				last = max(last, seq)
			}
		}
		state, err := r.consumerInfo(durable)
		if err != nil {
			t.Fatalf("read %s: %v", durable, err)
		}
		if floor := state.AckFloor.Stream; floor < last {
			t.Errorf("%s's acknowledgement floor at the server is %d, want at least %d, the last message it acknowledged", durable, floor, last)
		}
	}
}

// requireSessionAcknowledged requires, from the server and the stand-in, that the session took
// every stored message its consumer takes and acknowledged each there: from the baseline, the
// stand-in received one frame of each, and the consumer's acknowledgement floor, a consumer
// sequence, grew by as many, with every delivery acknowledged and nothing pending. It keeps that
// count, the acknowledgements requireCounts holds out of every count of either series.
func (r *acksRig) requireSessionAcknowledged(t *testing.T) {
	t.Helper()
	s := r.session
	taken := 0
	for _, subject := range r.stored {
		if r.takes(s.consumer, subject) {
			taken++
		}
	}
	if taken == 0 {
		t.Fatalf("UNKNOWN: %s takes none of the messages the test stored, so no acknowledgement of a session's consumer is measured", s.consumer)
	}
	state, err := r.consumerInfo(s.consumer)
	if err != nil {
		t.Fatalf("read %s: %v", s.consumer, err)
	}
	if acked := state.AckFloor.Consumer - s.before.AckFloor.Consumer; acked != uint64(taken) || state.Delivered.Consumer != state.AckFloor.Consumer || state.NumAckPending != 0 || state.NumPending != 0 {
		t.Errorf("%s at the server acknowledged %d deliveries from the baseline (ack floor %d, delivered %d, ack pending %d, pending %d), want %d, one of each message it takes, each acknowledged",
			s.consumer, acked, state.AckFloor.Consumer, state.Delivered.Consumer, state.NumAckPending, state.NumPending, taken)
	}
	if frames := s.standIn.Frames() - s.frames; frames != taken {
		t.Errorf("%s's stand-in received %d frames from the baseline, want %d, one of each message its consumer takes", acksSession, frames, taken)
	}
	s.acked = taken
}

// requireCounts holds the growth of both programs' counts from the baseline bodies to what the
// test stored: for each measured durable, acked grows by the stored messages its filters take, less
// those the listener's limit ended, which grow its terminal count instead; Dispatch's give-ups grow
// by the one envelope it gave up; nothing else of either series moves, so each program's answers
// over every sample grow by its own durables' answers alone and by none of the acknowledgements
// the session's consumer took (requireSessionAcknowledged); and each sample of either series holds
// its series' own labels, each with a value of its list and none naming a consumer that is no
// service durable, the session or the census (excluded). A program counts an answer once it has
// sent it, so the server can hold an answer a moment before the program's count shows it: the
// bodies compared are read once every count has grown at least as far as the test expects, and
// then must have grown exactly that far.
//
// The counts are exact because each durable's acknowledgement window is far above its handling and
// its acknowledgement's trip (docs/testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md):
// the listener's durable waits consumerAckWait, 60 s in this build, and Dispatch's intake durables
// intakeTuning.ackWait, a message timeout for each outstanding message plus a minute. Each handling
// here takes milliseconds, and an acknowledgement's trip to the server was measured at 517 ms at its
// largest, so a repeat the counts would see needs a whole window to pass before the acknowledgement
// lands. The limit's repeated deliveries are the NAKs the test makes, counted as the terminal end.
func (r *acksRig) requireCounts(t *testing.T, listenerBefore, dispatchBefore string) {
	t.Helper()
	want := map[[3]string]float64{}
	machineDurable := bus.ListenerDurable(acksMachine)
	listenerValue := servicedurables.Label(machineDurable)
	for _, subject := range r.stored {
		if r.takes(machineDurable, subject) {
			want[[3]string{"listener", listenerValue, bus.DurableAcked}]++
		}
	}
	want[[3]string{"listener", listenerValue, bus.DurableAcked}] -= float64(r.ended)
	want[[3]string{"listener", listenerValue, bus.DurableTerminal}] = float64(r.ended)
	for _, durable := range acksDispatchDurables {
		for _, subject := range r.stored {
			if r.takes(durable, subject) {
				want[[3]string{"dispatch", durable, bus.DurableAcked}]++
			}
		}
	}
	grown := func(before, after, series string) float64 {
		was, _ := listenertest.SampleOf(t, before, series)
		is, served := listenertest.SampleOf(t, after, series)
		if !served {
			t.Fatalf("no sample of %s", series)
		}
		return is - was
	}
	// The wait reads each durable's answers of both outcomes together, so an answer counted under
	// the wrong outcome ends the wait as a right one does, and the comparison below names it.
	totals := map[[2]string]float64{}
	for key, expected := range want {
		totals[[2]string{key[0], key[1]}] += expected
	}
	giveUps := fmt.Sprintf("%s{durable=%q}", delivery.IntakeGiveUpsMetric, bus.DispatchDeliveryDurable)
	programs := testwait.Until(t, "every durable's answers to grow as far as the test expects", func() (map[string][2]string, bool) {
		programs := map[string][2]string{"listener": {listenerBefore, r.listener.Metrics(t)}, "dispatch": {dispatchBefore, r.dispatchMetrics(t)}}
		for key, expected := range totals {
			answered := 0.0
			for _, outcome := range []string{bus.DurableAcked, bus.DurableTerminal} {
				series := fmt.Sprintf("%s{durable=%q,outcome=%q}", bus.DurableAcksMetric, key[1], outcome)
				answered += grown(programs[key[0]][0], programs[key[0]][1], series)
			}
			if answered < expected {
				return programs, false
			}
		}
		return programs, grown(dispatchBefore, programs["dispatch"][1], giveUps) >= 1
	})
	dispatchAfter := programs["dispatch"][1]
	excluded := r.excluded(t)
	for program, bodies := range programs {
		for _, value := range servicedurables.Values() {
			for _, outcome := range []string{bus.DurableAcked, bus.DurableTerminal} {
				series := fmt.Sprintf("%s{durable=%q,outcome=%q}", bus.DurableAcksMetric, value, outcome)
				if got, expected := grown(bodies[0], bodies[1], series), want[[3]string{program, value, outcome}]; got != expected {
					t.Errorf("%s's %s grew by %v, want %v", program, series, got, expected)
				}
			}
		}
		answered, own := 0.0, 0.0
		for _, sample := range acksSamples(t, bodies[1], bus.DurableAcksMetric) {
			answered += sample.value
		}
		for _, sample := range acksSamples(t, bodies[0], bus.DurableAcksMetric) {
			answered -= sample.value
		}
		for key, expected := range want {
			if key[0] == program {
				own += expected
			}
		}
		if answered != own {
			t.Errorf("%s's %s grew by %v over every sample, want %v, its own durables' answers alone, with none of the %d acknowledgements %s took at the server",
				program, bus.DurableAcksMetric, answered, own, r.session.acked, r.session.consumer)
		}
		requireAcksLabels(t, program, bodies[1], excluded)
	}
	for _, value := range servicedurables.Values() {
		series := fmt.Sprintf("%s{durable=%q}", delivery.IntakeGiveUpsMetric, value)
		expected := 0.0
		if value == bus.DispatchDeliveryDurable {
			expected = 1
		}
		if got := grown(dispatchBefore, dispatchAfter, series); got != expected {
			t.Errorf("Dispatch's %s grew by %v, want %v", series, got, expected)
		}
	}
}

// excluded is the names no sample of either series may hold: the session's id, the census's durable
// and every consumer of the stream that is no service durable (bus.IsServiceDurable), among which
// the session's consumer must be.
func (r *acksRig) excluded(t *testing.T) []string {
	t.Helper()
	names := []string{acksSession, bus.CensusDurable}
	list := r.stream.ListConsumers(testwait.Context(t))
	for info := range list.Info() {
		if !bus.IsServiceDurable(info) {
			names = append(names, info.Name)
		}
	}
	if err := list.Err(); err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	if !slices.Contains(names[2:], r.session.consumer) {
		t.Errorf("the stream's consumers that are no service durable, %v, leave out %s, the session's consumer", names[2:], r.session.consumer)
	}
	return names
}

// acksLabels is the labels each series l-v-acks reads declares, each with the list of its values.
var acksLabels = map[string]map[string][]string{
	bus.DurableAcksMetric:        {"durable": servicedurables.Values(), "outcome": {bus.DurableAcked, bus.DurableTerminal, metrics.Other}},
	delivery.IntakeGiveUpsMetric: {"durable": servicedurables.Values()},
}

// requireAcksLabels fails where a sample of either series in program's body holds other labels
// than its series declares, a value off its label's list, or a value that holds any name of
// excluded: a series names a service durable by its value alone (servicedurables.Label), so
// neither a session's consumer nor the census shows in it. Each program serves the acknowledgement
// series.
func requireAcksLabels(t *testing.T, program, body string, excluded []string) {
	t.Helper()
	for metric, labels := range acksLabels {
		samples := acksSamples(t, body, metric)
		if metric == bus.DurableAcksMetric && len(samples) == 0 {
			t.Errorf("%s serves no sample of %s", program, metric)
		}
		declared := slices.Sorted(maps.Keys(labels))
		for _, sample := range samples {
			if held := slices.Sorted(maps.Keys(sample.labels)); !slices.Equal(held, declared) {
				t.Errorf("%s's sample %s holds the labels %v, want %v", program, sample.line, held, declared)
			}
			for label, value := range sample.labels {
				if !slices.Contains(labels[label], value) {
					t.Errorf("%s's sample %s holds %s=%q, a value off the list %v", program, sample.line, label, value, labels[label])
				}
				for _, name := range excluded {
					if strings.Contains(value, name) {
						t.Errorf("%s's sample %s names %s, which is no service durable", program, sample.line, name)
					}
				}
			}
		}
	}
}

// acksSample is one sample of a /metrics body: its line, its labels and its value.
type acksSample struct {
	line   string
	labels map[string]string
	value  float64
}

// acksSamples is every sample of metric in body, each line read as the text format writes it:
// name{label="value",...} value, each value quoted with its backslash escapes. A line of metric
// that does not read so fails the test.
func acksSamples(t *testing.T, body, metric string) []acksSample {
	t.Helper()
	var samples []acksSample
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, metric+"{")
		if !ok {
			continue
		}
		sample := acksSample{line: line, labels: map[string]string{}}
		for rest != "" && rest[0] != '}' {
			label, quoted, ok := strings.Cut(rest, "=")
			prefix, err := strconv.QuotedPrefix(quoted)
			if !ok || err != nil {
				t.Fatalf("a sample of %s holds no label=\"value\" where %q begins: %s", metric, rest, line)
			}
			value, err := strconv.Unquote(prefix)
			if err != nil {
				t.Fatalf("a sample of %s holds a label value %s that does not unquote: %v", metric, prefix, err)
			}
			sample.labels[label] = value
			rest = strings.TrimPrefix(quoted[len(prefix):], ",")
		}
		if rest == "" {
			t.Fatalf("a sample of %s does not close its labels: %s", metric, line)
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(rest[1:]), 64)
		if err != nil {
			t.Fatalf("a sample of %s holds no value: %s", metric, line)
		}
		sample.value = value
		samples = append(samples, sample)
	}
	return samples
}

// dispatchMetrics is Dispatch's /metrics, which must answer 200.
func (r *acksRig) dispatchMetrics(t *testing.T) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.dispatch.url("/metrics"), nil)
	if err != nil {
		t.Fatalf("Dispatch's /metrics: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read Dispatch's /metrics: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("Dispatch's /metrics answered %d: %v\n%s", response.StatusCode, err, body)
	}
	return string(body)
}

// acksLines is the lines of a /metrics body of the two series l-v-acks reads that hold a count.
func acksLines(body string) string {
	var lines []string
	for line := range strings.Lines(body) {
		if (strings.HasPrefix(line, bus.DurableAcksMetric+"{") || strings.HasPrefix(line, delivery.IntakeGiveUpsMetric+"{")) && !strings.HasSuffix(strings.TrimSpace(line), " 0") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return strings.Join(lines, "\n")
}

// acksStatePayload is a state message of the project ACKS, which has no Legion setting, so the
// Legion state intake drops it and acknowledges it: one change event at seq.
func acksStatePayload(seq int) string {
	payload, _ := json.Marshal(map[string]any{
		"project": "ACKS", "run": "5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80", "stateId": "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47",
		"firstSeq": seq, "seq": seq, "at": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
		"events": []map[string]any{{"seq": seq, "kind": "change", "issue": "ACKS-1", "changes": []map[string]any{{"field": "phase", "new": "design"}}}},
	})
	return string(payload)
}
