package bus

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// capsAnUnsetStream is what a test tells a start (ensureStreamWithConfig) or a keeper pass
// (keepStream) about the server it writes to, which a deployed program reads off its connection
// (serverDefaultsAnUnsetCap): that this server caps a stream carrying no consumer cap at a
// default of its own, rather than leaving such a stream unlimited. Every server a test of this
// package runs in process is the module's nats-server, v2.15.1 (go.mod), which caps such a
// stream at JSDefaultMaxConsumersPerStream, 1000, so a test of anything but the cap hands this.
// A test of the cap itself names a server version and reads the answer from the predicate
// (TestOwnedStreamRaisesTheConsumerCapWhereItBindsAndKeepsAHigherDeployedOne).
const capsAnUnsetStream = true

type streamInfoJetStream struct {
	nats.JetStreamContext
	config                    nats.StreamConfig
	purgedSubjects            []string
	roleMessages              int
	injectRoleMessageOnUpdate bool
	updateErr                 error
}

func (js *streamInfoJetStream) StreamInfo(_ string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	return &nats.StreamInfo{Config: js.config}, nil
}

func (js *streamInfoJetStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	if js.updateErr != nil {
		return nil, js.updateErr
	}
	if js.injectRoleMessageOnUpdate {
		js.roleMessages++
		js.injectRoleMessageOnUpdate = false
	}
	js.config = *cfg
	return &nats.StreamInfo{Config: js.config}, nil
}

func (js *streamInfoJetStream) PurgeStream(_ string, opts ...nats.JSOpt) error {
	for _, opt := range opts {
		request, ok := opt.(*nats.StreamPurgeRequest)
		if !ok || request.Subject == "" {
			continue
		}
		js.purgedSubjects = append(js.purgedSubjects, request.Subject)
		if request.Subject == "notifications.role.>" || request.Subject == "notifications.envoy.exceptions.notifications.role.>" {
			js.roleMessages = 0
		}
	}
	return nil
}

func (js *streamInfoJetStream) ConsumerNames(_ string, _ ...nats.JSOpt) <-chan string {
	names := make(chan string)
	close(names)
	return names
}

// silentServers is how many listeners TestConnectWithContextBoundsMultipleUnresponsiveServers
// walks: each accepts and never answers, so nats.go waits its whole per-server timeout at each,
// the 5 s the outer deadline cuts connectTimeout to, and a walk of them all takes about 30 s.
const silentServers = 6

// A connect whose outer deadline passes while nats.go walks silent servers returns that deadline,
// and returns it while the walk is still under way. The row tells the two apart by the order of two
// facts, not by a time: the connect's return against the walk reaching the last of silentServers
// listeners. A connect that waited out its attempt, as one that no longer selects on its context
// during the attempt does, returns only after the walk has dialed every server, the last of them
// about 25 s after the first, and then still returns context.DeadlineExceeded from its later
// checks; so the deadline's error alone cannot tell it from a bounded one.
func TestConnectWithContextBoundsMultipleUnresponsiveServers(t *testing.T) {
	t.Parallel()
	accepted := make(chan net.Conn, 4*silentServers)
	var reached atomic.Int32
	urls := make([]string, 0, silentServers)
	for range silentServers {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for first := true; ; first = false {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				if first {
					reached.Add(1)
				}
				accepted <- conn
			}
		}()
		urls = append(urls, "nats://"+listener.Addr().String())
	}
	t.Cleanup(func() {
		for {
			select {
			case conn := <-accepted:
				_ = conn.Close()
			default:
				return
			}
		}
	})

	// The bound under test, not a wait: the connect must end at this outer deadline, given it as a
	// real context over a dial that reaches real sockets, and not with its ten attempts run out,
	// which the row asserts below.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type ended struct {
		err     error
		reached int32
	}
	result := make(chan ended, 1)
	go func() {
		conn, err := connectWithContext(ctx, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", urls, nil, nil, clock.Real(), connectCallbacks{}, nil)
		reachedAtReturn := reached.Load()
		if conn != nil {
			conn.Close()
		}
		result <- ended{err, reachedAtReturn}
	}()
	got := testwait.Receive(t, "the connect against unresponsive servers to end at its deadline", result)
	if got.err == nil {
		t.Fatal("connect unexpectedly succeeded against unresponsive servers")
	}
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("connect against unresponsive servers = %v, want its outer deadline", got.err)
	}
	if got.reached >= silentServers {
		t.Fatalf("connect returned its deadline only once the walk had reached all %d silent servers: it waited out the attempt, not its outer deadline", silentServers)
	}
}

func TestConnectWithContextDoesNotPoisonAutomaticReconnect(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)

	// The property under test is that a connect context that is done by the time the server
	// drops the connection does not poison automatic reconnect; cancel it explicitly instead of
	// racing a short dial deadline against the freshly started server.
	// It has no span of its own either: the dial can be answered late on a loaded machine with
	// nothing wrong.
	connectCtx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	reconnected := make(chan struct{}, 1)
	conn, err := connectWithContext(connectCtx, newCallbackLines(slog.Default(), "reconnect-dialer-test"), "reconnect-dialer-test", []string{uri}, nil, nil, clock.Real(), connectCallbacks{
		reconnected: func(*nats.Conn) { reconnected <- struct{}{} },
	}, nil)
	if err != nil {
		t.Fatalf("connect with deadline: %v", err)
	}
	defer conn.Close()
	cancel()
	<-connectCtx.Done()

	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	testwait.Receive(t, "the connection to reconnect on its own after its initial context expired", reconnected)
}

func TestEnsureStreamWithConfig_updatesMaxAgeWhenExistingStreamDiffers(t *testing.T) {
	t.Parallel()
	// Given
	oldConfig := *streamCfg
	oldConfig.MaxAge = time.Minute
	js := &streamInfoJetStream{config: oldConfig}
	desiredConfig := oldConfig
	desiredConfig.MaxAge = 72 * time.Hour

	// When
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, &desiredConfig, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	// Then
	if js.config.MaxAge != desiredConfig.MaxAge {
		t.Fatalf("stream MaxAge = %s, want %s", js.config.MaxAge, desiredConfig.MaxAge)
	}
}

func TestConnectOwningStreamMigratesExistingStreamDuplicatesWindow(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	legacyConn := testnats.Connect(t, uri)
	t.Cleanup(legacyConn.Close)
	legacyJS, err := legacyConn.JetStream()
	if err != nil {
		t.Fatalf("open legacy JetStream: %v", err)
	}
	legacyConfig := *streamCfg
	legacyConfig.Duplicates = 0
	if _, err := legacyJS.AddStream(&legacyConfig); err != nil {
		t.Fatalf("create legacy stream: %v", err)
	}

	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect and migrate stream: %v", err)
	}
	t.Cleanup(client.Close)
	info, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read migrated stream: %v", err)
	}
	if info.Config.Duplicates != 72*time.Hour {
		t.Fatalf("stream duplicate window = %s, want 72h", info.Config.Duplicates)
	}
}

func TestEnsureStreamWithConfigPurgesLegacyRoleMessages(t *testing.T) {
	t.Parallel()
	oldConfig := *streamCfg
	oldConfig.Subjects = []string{"notifications.>"}
	js := &streamInfoJetStream{config: oldConfig}

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	wantPurgedSubjects := []string{
		"notifications.role.>",
		"notifications.envoy.exceptions.notifications.role.>",
		"private.*.notifications.role.>",
		"private.*.notifications.envoy.exceptions.notifications.role.>",
		"notifications.role.>",
		"notifications.envoy.exceptions.notifications.role.>",
		"private.*.notifications.role.>",
		"private.*.notifications.envoy.exceptions.notifications.role.>",
	}
	if !reflect.DeepEqual(js.purgedSubjects, wantPurgedSubjects) {
		t.Fatalf("purged subjects = %v, want %v", js.purgedSubjects, wantPurgedSubjects)
	}
}

func TestEnsureStreamWithConfigPurgesRoleMessagesPublishedDuringMigration(t *testing.T) {
	t.Parallel()
	oldConfig := *streamCfg
	oldConfig.Subjects = []string{"notifications.>"}
	js := &streamInfoJetStream{
		config:                    oldConfig,
		injectRoleMessageOnUpdate: true,
	}

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}
	if js.roleMessages != 0 {
		t.Fatalf("legacy role messages published during migration remained: %d", js.roleMessages)
	}
	wantPurges := []string{
		"notifications.role.>",
		"notifications.envoy.exceptions.notifications.role.>",
		"private.*.notifications.role.>",
		"private.*.notifications.envoy.exceptions.notifications.role.>",
		"notifications.role.>",
		"notifications.envoy.exceptions.notifications.role.>",
		"private.*.notifications.role.>",
		"private.*.notifications.envoy.exceptions.notifications.role.>",
	}
	if !reflect.DeepEqual(js.purgedSubjects, wantPurges) {
		t.Fatalf("purged subjects = %v, want %v", js.purgedSubjects, wantPurges)
	}
}

func TestConnectOwningStreamPurgesLegacyRoleMessagesBeforeDurableConsumerRestart(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	legacyConn := testnats.Connect(t, uri)
	legacyJS, err := legacyConn.JetStream()
	if err != nil {
		t.Fatalf("open legacy JetStream: %v", err)
	}
	if _, err := legacyJS.AddStream(&nats.StreamConfig{
		Name:      Stream,
		Subjects:  []string{"notifications.>"},
		Retention: nats.LimitsPolicy,
		MaxAge:    72 * time.Hour,
		Storage:   nats.FileStorage,
		Replicas:  1,
	}); err != nil {
		t.Fatalf("create legacy stream: %v", err)
	}

	var legacyDelivery atomic.Int32
	legacySub, err := legacyJS.Subscribe("notifications.>", func(*nats.Msg) {
		legacyDelivery.Add(1)
	}, nats.Durable("legacy-role-replay"), nats.DeliverAll(), nats.AckExplicit(), nats.ManualAck())
	if err != nil {
		t.Fatalf("start legacy durable consumer: %v", err)
	}
	if err := legacyConn.Flush(); err != nil {
		t.Fatalf("flush legacy durable consumer: %v", err)
	}
	if _, err := legacyJS.Publish("notifications.role.legion-replay", []byte("legacy role message")); err != nil {
		t.Fatalf("publish legacy role message: %v", err)
	}
	// The delivery and, below, the server's release of the binding each end their wait, bounded
	// only by the test binary's deadline (testwait.Until): a loaded machine delays both without
	// anything being wrong, and a fixed span (5 s and 10 s, before) failed the row when they came
	// late.
	if delivered := testwait.Until(t, "the legacy durable consumer to receive the role message", func() (int32, bool) {
		delivered := legacyDelivery.Load()
		return delivered, delivered != 0
	}); delivered != 1 {
		t.Fatalf("the legacy durable consumer received the role message %d times, want once", delivered)
	}
	_ = legacySub
	legacyConn.Close()

	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("migrate stream: %v", err)
	}
	t.Cleanup(client.Close)
	info, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read migrated stream: %v", err)
	}
	if info.State.Msgs != 0 {
		t.Fatalf("legacy role messages remained in stream after migration: %d", info.State.Msgs)
	}

	// nats-server releases a push binding on the consumer's own goroutine, after the client's
	// Close is answered, so only the consumer's own report tells this test that the durable may
	// be bound again; Client.Subscribe does not retry a "consumer is already bound" refusal.
	testwait.Until(t, "the server to report the legacy durable consumer unbound after the legacy connection closed", func() (bool, bool) {
		consumer, err := client.JS().ConsumerInfo(Stream, "legacy-role-replay")
		if err != nil {
			t.Fatalf("read the legacy durable consumer: %v", err)
		}
		return consumer.PushBound, !consumer.PushBound
	})

	restartedSub, err := client.Subscribe("notifications.>", func(*nats.Msg) {}, nats.Durable("legacy-role-replay"), nats.AckExplicit(), nats.ManualAck())
	if err != nil {
		t.Fatalf("restart durable consumer: %v", err)
	}
	t.Cleanup(func() { _ = restartedSub.Unsubscribe() })

	// The row's proof of the purge is the empty stream read above (:335), before the durable comes
	// back: a redelivery needs the stream's copy. The restart itself shows nothing more. The legacy
	// message was delivered once and never acknowledged, so the server would send it again only once
	// its ack wait (30 s by default) had passed, which the 500 ms window this row once watched after
	// the restart could never see; and the durable's count of messages left to deliver (NumPending)
	// is 0 whether or not the purge ran, since the message was delivered before it.
}

// The stream carries each notification subject and each lane of the listener's own in both forms,
// the public one and the private one under any project (private.*.<subject>), and no role
// lane in either form: a role message travels over core NATS, in a private project's form too.
func TestStreamConfigExcludesRoleLanes(t *testing.T) {
	t.Parallel()
	wantSubjects := []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"notifications.github.>",
		"notifications.slack.>",
		"notifications.legion.>",
		"notifications.ghostwispr.>",
		"notifications.whatsapp.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
		"private.*.notifications.agent.>",
		"private.*.notifications.dispatch.>",
		"private.*.notifications.github.>",
		"private.*.notifications.slack.>",
		"private.*.notifications.legion.>",
		"private.*.notifications.ghostwispr.>",
		"private.*.notifications.whatsapp.>",
		"private.*.notifications.team.>",
		"private.*.notifications.envoy.exceptions.notifications.agent.>",
		"private.*.notifications.envoy.exceptions.notifications.team.>",
		"private.*.notifications.envoy.kept.>",
		"private.*.notifications.envoy.resume.>",
		"private.*.notifications.envoy.takeover.>",
	}
	if !reflect.DeepEqual(streamCfg.Subjects, wantSubjects) {
		t.Fatalf("stream subjects = %v, want %v", streamCfg.Subjects, wantSubjects)
	}
	for _, streamSubject := range streamCfg.Subjects {
		if subjectCapturesRoleLanes(streamSubject) {
			t.Fatalf("stream subject %q captures a role lane", streamSubject)
		}
	}
}

// privateStreamFormPrefix is the one wildcard token a stream subject carries, the private form
// of a notification subject under any project (private.*.<subject>), written out here rather than
// read from the code under test.
const privateStreamFormPrefix = "private.*."

// The inventory of the families the stream stores: for every subject the stream carries in
// the public form it carries the private form too, which a private project's message of that
// family is stored under, the listener's own lanes included; it carries the private form of no
// role lane, which travels over core NATS in either form (roleLaneSubjects); and a consumer's
// filter over the stream's subjects (consumerFilterSubjects) keeps the private form of no lane of
// the listener's own, as it keeps none of their public forms. The consumer list
// (StreamSubjects) is each consumer subject in both forms, so the listener's durable reads a
// private project's messages as it reads the rest.
func TestTheStreamCarriesThePrivateFormOfEachFamilyItStores(t *testing.T) {
	t.Parallel()
	var public []string
	for _, subject := range streamCarriedSubjects {
		if !strings.HasPrefix(subject, "private.") {
			public = append(public, subject)
		}
	}
	if len(public) < 13 {
		t.Fatalf("the stream carries %d subjects in the public form, want at least 13: an inventory over a handful covers nothing", len(public))
	}
	for _, subject := range public {
		if private := privateStreamFormPrefix + subject; !slices.Contains(streamCarriedSubjects, private) {
			t.Errorf("the stream carries %q and not its private form %q, so a private project's message of that family is stored nowhere", subject, private)
		}
	}
	for _, roleLane := range []string{contracts.RoleTopicPrefix + ">", ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"} {
		private := privateStreamFormPrefix + roleLane
		for _, subject := range streamCarriedSubjects {
			if subjectsOverlap(subject, private) {
				t.Errorf("the stream subject %q captures the private role lane %q, which travels over core NATS", subject, private)
			}
		}
		if !RoleLane(contracts.PrivateSubject("PRIV", strings.TrimSuffix(roleLane, ">")+"reviewer")) {
			t.Errorf("a private project's message on %s is no role lane, so it would not travel over core NATS", private)
		}
	}
	filtered := consumerFilterSubjects(streamCarriedSubjects)
	for _, lane := range listenerOwnStreamLanes {
		if private := privateStreamFormPrefix + lane; slices.Contains(filtered, private) {
			t.Errorf("a consumer's filter over the stream's subjects keeps %q, the private form of the listener's own lane %q", private, lane)
		}
	}
	if want := slices.Concat(streamSubjects, prefixed(privateStreamFormPrefix, streamSubjects)); !slices.Equal(StreamSubjects(), want) {
		t.Errorf("StreamSubjects() = %q, want each consumer subject in both forms: %q", StreamSubjects(), want)
	}
	if !slices.Equal(filtered, StreamSubjects()) {
		t.Errorf("a consumer's filter over the stream's subjects = %q, want the consumer list %q", filtered, StreamSubjects())
	}
}

// prefixed is each of subjects with prefix before it.
func prefixed(prefix string, subjects []string) []string {
	out := make([]string, len(subjects))
	for i, subject := range subjects {
		out[i] = prefix + subject
	}
	return out
}

// An exception's subject keeps the form of the message it reports on (ExceptionSubject): a
// private project's message's exception is private.<P>.notifications.envoy.exceptions.<S>. The
// stream stores it exactly where it stores the public form's, and classifies it the same way: an
// agent subject's and a team topic's exceptions are stored and private stream subjects, a role
// lane's travels over core NATS as a role lane, and any other topic's is stored by no subject.
func TestAnExceptionKeepsTheFormOfTheMessageItReportsOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		subject, want string
		stored        bool
	}{
		{contracts.LegacyAgentSubject("ses_a"), "notifications.envoy.exceptions.notifications.agent.ses_a", true},
		{contracts.PrivateSubject("PRIV", contracts.AgentSubject("PRIV", "ses_a")), "private.PRIV.notifications.envoy.exceptions.notifications.agent.PRIV.ses_a", true},
		{"notifications.team.deploy-squad", "notifications.envoy.exceptions.notifications.team.deploy-squad", true},
		{contracts.PrivateSubject("PRIV", "notifications.team.deploy-squad"), "private.PRIV.notifications.envoy.exceptions.notifications.team.deploy-squad", true},
		{contracts.PrivateSubject("PRIV", contracts.RoleTopicPrefix+"reviewer"), "private.PRIV.notifications.envoy.exceptions.notifications.role.reviewer", false},
		{contracts.PrivateSubject("PRIV", "notifications.github.acme.widgets.pr.1"), "private.PRIV.notifications.envoy.exceptions.notifications.github.acme.widgets.pr.1", false},
	} {
		got := ExceptionSubject(tc.subject)
		if got != tc.want {
			t.Errorf("ExceptionSubject(%q) = %q, want %q", tc.subject, got, tc.want)
			continue
		}
		if StreamCaptures(got) != tc.stored {
			t.Errorf("StreamCaptures(%q) = %t, want %t", got, !tc.stored, tc.stored)
		}
		if tc.stored && !OverlapsPrivateStreamSubject(got) {
			t.Errorf("%q overlaps no private stream subject, so a session could register an interest in another session's failed delivery", got)
		}
	}
	if role := ExceptionSubject(contracts.PrivateSubject("PRIV", contracts.RoleTopicPrefix+"reviewer")); !RoleLane(role) {
		t.Errorf("%q is no role lane, so it would not travel over core NATS", role)
	}
}

// A reader of a list in both forms weighs a topic against the forms it can meet (formsInReach): a
// topic in the public form against the public subjects alone, which is what keeps a session's
// consumer filter from comparing every topic with twice the subjects it did before the private
// form. Each list it cuts is laid out as InEitherForm lays it out, the public subjects then the
// private form of each, and over every subject of those lists, as a pattern and as a literal topic
// under it, in both forms, and over wildcards in every leading token, RoleLane and
// OverlapsPrivateStreamSubject answer what weighing the whole list answers.
func TestWeighingATopicAgainstTheFormsItCanMeetAnswersAsTheWholeList(t *testing.T) {
	t.Parallel()
	lists := map[string][]string{"roleLaneSubjects": roleLaneSubjects, "privateStreamSubjects": privateStreamSubjects}
	topics := []string{"", ">", "*", "*.>", "*.*.>", "*.*.notifications.agent.ses_a", "notifications", "notifications.>", "notifications.*.ses_a", "notifications.role.*", "private.>", "private.*.>", "private.PRIV.notifications.>", "_INBOX.x", "foo.bar"}
	for name, both := range lists {
		public := both[:len(both)/2]
		if len(public) == 0 {
			t.Fatalf("%s is empty: a census over no subject covers nothing", name)
		}
		if want := slices.Concat(public, prefixed(privateStreamFormPrefix, public)); !slices.Equal(both, want) {
			t.Errorf("%s = %q, want each public subject then the private form of each, %q, the layout formsInReach cuts", name, both, want)
		}
		if got := formsInReach(both, public[0]); !slices.Equal(got, public) {
			t.Errorf("formsInReach(%s, %q) = %q, want the public subjects alone, %q", name, public[0], got, public)
		}
		for _, subject := range both {
			prefix := strings.TrimSuffix(subject, ">")
			topics = append(topics, subject, prefix+"x", prefix+"*", prefix+"x.y", prefix+"*.>", contracts.PrivateSubject("PRIV", prefix+"x"), contracts.PrivateSubject("*", prefix+"x"), "*.PRIV."+prefix+"x", "*.*."+prefix+"*")
		}
	}
	for _, topic := range topics {
		if got, want := RoleLane(topic), subjectsCapture(roleLaneSubjects, topic); got != want {
			t.Errorf("RoleLane(%q) = %t, want %t, what the whole list roleLaneSubjects answers", topic, got, want)
		}
		if got, want := OverlapsPrivateStreamSubject(topic), slices.ContainsFunc(privateStreamSubjects, func(private string) bool { return subjectsOverlap(topic, private) }); got != want {
			t.Errorf("OverlapsPrivateStreamSubject(%q) = %t, want %t, what the whole list privateStreamSubjects answers", topic, got, want)
		}
	}
}

// streamGenerations pins the settings of every stream generation a build has shipped. A row is
// never edited once a build carries it: a build that changes MaxAge, Duplicates or Subjects ships
// a new generation (streamConfigGeneration) and a new row, so a running older build, which leaves a
// stream of a higher generation alone, never reverts the change.
var streamGenerations = map[int]struct {
	maxAge, duplicates time.Duration
	subjects           []string
}{
	1: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.envoy.exceptions.notifications.agent.>",
		},
	},
	// Generation 2 adds the listener's kept lane (streamCarriedSubjects).
	2: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.kept.>",
		},
	},
	// Generation 3 adds the listener's resume lane, the subject the stream carries the floor each
	// deleted session consumer stopped at (SessionResumeSubjectPrefix, listenerOwnStreamLanes),
	// which main's #3417 added to the stream's subjects.
	3: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.kept.>",
			"notifications.envoy.resume.>",
		},
	},
	// Generation 4 adds a team's own topic and its exception lane, the one namespace an agent
	// names itself (notifications.team.deploy-squad), which main's #2603 added to the stream's
	// subjects: that is a change of Subjects, so under the rule above it ships as a generation
	// of its own rather than as an edit of generation 3's row, and an older build that finds
	// generation 4 deployed leaves those subjects alone instead of reverting them.
	4: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.team.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.exceptions.notifications.team.>",
			"notifications.envoy.kept.>",
			"notifications.envoy.resume.>",
		},
	},
	// Generation 5 adds the listener's takeover lane, the subject the stream carries each role a
	// session took from another on, with how far the copy of the other's role messages has read
	// (TakeoverSubjectPrefix, listenerOwnStreamLanes).
	5: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.team.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.exceptions.notifications.team.>",
			"notifications.envoy.kept.>",
			"notifications.envoy.resume.>",
			"notifications.envoy.takeover.>",
		},
	},
	// Generation 6 adds the private form of every subject generation 5 carries,
	// private.*.<subject>, which a private project's message of that family is stored under
	// (streamCarriedSubjects); a role lane stays off the stream in either form (roleLaneSubjects).
	6: {
		maxAge:     72 * time.Hour,
		duplicates: 72 * time.Hour,
		subjects: []string{
			"notifications.agent.>",
			"notifications.dispatch.>",
			"notifications.github.>",
			"notifications.slack.>",
			"notifications.legion.>",
			"notifications.ghostwispr.>",
			"notifications.whatsapp.>",
			"notifications.team.>",
			"notifications.envoy.exceptions.notifications.agent.>",
			"notifications.envoy.exceptions.notifications.team.>",
			"notifications.envoy.kept.>",
			"notifications.envoy.resume.>",
			"notifications.envoy.takeover.>",
			"private.*.notifications.agent.>",
			"private.*.notifications.dispatch.>",
			"private.*.notifications.github.>",
			"private.*.notifications.slack.>",
			"private.*.notifications.legion.>",
			"private.*.notifications.ghostwispr.>",
			"private.*.notifications.whatsapp.>",
			"private.*.notifications.team.>",
			"private.*.notifications.envoy.exceptions.notifications.agent.>",
			"private.*.notifications.envoy.exceptions.notifications.team.>",
			"private.*.notifications.envoy.kept.>",
			"private.*.notifications.envoy.resume.>",
			"private.*.notifications.envoy.takeover.>",
		},
	},
}

// The stream this build ensures has exactly the settings pinned for its generation: a change to
// them without a new generation and a new row fails here.
func TestTheStreamConfigEqualsItsGenerationsPinnedRow(t *testing.T) {
	t.Parallel()
	row, ok := streamGenerations[streamConfigGeneration]
	if !ok {
		t.Fatalf("generation %d has no pinned row; add one with the settings it ships", streamConfigGeneration)
	}
	if streamCfg.MaxAge != row.maxAge || streamCfg.Duplicates != row.duplicates || !slices.Equal(streamCfg.Subjects, row.subjects) {
		t.Fatalf("generation %d ships MaxAge=%s Duplicates=%s Subjects=%v, but its pinned row is MaxAge=%s Duplicates=%s Subjects=%v; a changed setting takes a new generation",
			streamConfigGeneration, streamCfg.MaxAge, streamCfg.Duplicates, streamCfg.Subjects, row.maxAge, row.duplicates, row.subjects)
	}
}

// Every subject of the stream's configuration is classified by whether a topic under it ever
// carries one agent session's private payload: a private one is in privateStreamSubjects, which
// POST /v1/interests/subscribe reads (ReachesPrivateStreamSubject) to refuse a session an
// interest over another session's messages, and every other is named here with the reason its
// publisher gives. Only privateStreamSubjects is production code, read by that one route, so the
// subjects deliberately left out of it live here, where they only have to force the decision. A
// subject added to the stream without one fails here, one in both lists fails, and a private
// subject the stream does not carry is a stale classification and fails too.
func TestEveryStreamSubjectIsClassifiedForInterestRegistration(t *testing.T) {
	t.Parallel()
	notPrivate := []string{
		// Dispatch's outbox: an issue's, a document's or a project's events
		// (internal/dispatch/outbox envelope), each readable on its owner in Dispatch, and
		// Dispatch's start (startup.Subject); a copy for one session goes to that session's agent
		// subject, and an issue-less message has no owner and is not published (outbox publish).
		"notifications.dispatch.>",
		// A repository's GitHub webhook events (internal/webhook github, contracts.GithubEnvelopes)
		// and the CI settlements derived from them (internal/cistore).
		"notifications.github.>",
		// A Slack channel's or thread's messages and app mentions (internal/webhook slack,
		// contracts.SlackEnvelopes).
		"notifications.slack.>",
		// A Ghost Wispr recording's events, under its recording id, not an agent session's
		// (the recorder's publishes through the listener's publish route, source ghostwispr).
		"notifications.ghostwispr.>",
		// A WhatsApp chat's messages the MCP bridge relays (internal/mcpbridge BuildEnvelope).
		"notifications.whatsapp.>",
		// A team's own topic, published by the listener's route for whoever registered it
		// (cmd/listener publishHandler): a group's lane carries no one session's private payload,
		// as its sender names the team and not a session.
		"notifications.team.>",
	}
	// A private project's message of a family is stored under the family's private form
	// by the same publisher, writing the form of its message's project, and carries what the
	// public form carries: each private form is classified with its public twin, so the private
	// forms of the subjects above are not private, and every other private form is in
	// privateStreamSubjects.
	notPrivate = append(notPrivate, prefixed(privateStreamFormPrefix, notPrivate)...)
	for _, subject := range streamCfg.Subjects {
		private, shared := slices.Contains(privateStreamSubjects, subject), slices.Contains(notPrivate, subject)
		switch {
		case !private && !shared:
			t.Errorf("stream subject %q is classified neither way: add it to privateStreamSubjects when a topic under it carries one session's payload, and to notPrivate here with the reason its publisher gives otherwise", subject)
		case private && shared:
			t.Errorf("stream subject %q is both private and not private", subject)
		}
	}
	for _, subject := range slices.Concat(privateStreamSubjects, notPrivate) {
		if !slices.Contains(streamCfg.Subjects, subject) {
			t.Errorf("the classification names %q, which is no subject of the stream", subject)
		}
	}
}

// The legacy notifications.> catch-all captured the role lanes, so it is the one deployed subject
// start-up replaces outright with the binary's own list.
func TestEnsureStreamWithConfigReplacesTheLegacyRoleLaneCatchAll(t *testing.T) {
	t.Parallel()
	oldConfig := *streamCfg
	oldConfig.Subjects = []string{"notifications.>"}
	js := &streamInfoJetStream{config: oldConfig}
	desiredConfig := oldConfig
	desiredConfig.Subjects = []string{"notifications.github.>"}

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, &desiredConfig, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}
	if !reflect.DeepEqual(js.config.Subjects, desiredConfig.Subjects) {
		t.Fatalf("stream subjects = %v, want %v", js.config.Subjects, desiredConfig.Subjects)
	}
}

// Several deployments ensure one stream: the listener and Dispatch run from one image but deploy
// separately, and a rollback or a restart during a rollout starts a binary compiled with a
// different subject list. Whichever starts must leave every subject the other still needs.
func TestConnectOwningStreamKeepsTheSubjectsAnotherDeploymentOfTheStreamNeeds(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	// The other deployment was compiled before notifications.legion.> existed and carries a
	// subject this binary does not know.
	other := *streamCfg
	other.Subjects = []string{"notifications.retired.>"}
	for _, subject := range streamCfg.Subjects {
		if subject != "notifications.legion.>" {
			other.Subjects = append(other.Subjects, subject)
		}
	}
	otherConn := testnats.Connect(t, uri)
	t.Cleanup(otherConn.Close)
	otherJS, err := otherConn.JetStream()
	if err != nil {
		t.Fatalf("open the other deployment's JetStream: %v", err)
	}
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), otherJS, &other, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the other deployment creates the stream: %v", err)
	}

	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("this binary connects: %v", err)
	}
	t.Cleanup(client.Close)
	assertStreamSubjectsInclude(t, client.JS(), append([]string{"notifications.retired.>"}, streamCfg.Subjects...))

	// The other deployment restarts while this binary is still live.
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), otherJS, &other, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the other deployment restarts: %v", err)
	}
	assertStreamSubjectsInclude(t, client.JS(), append([]string{"notifications.retired.>"}, streamCfg.Subjects...))
	notice := contracts.Envelope{
		EventID:        "notice-skew",
		Source:         "agent",
		SourceEventID:  "notice-skew",
		Topic:          "notifications.legion.omp.LEGION-208",
		DedupeKey:      "legion-outbox:skew",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "notice published after the other deployment restarted",
		TraceID:        "notice-skew",
	}
	if err := client.Publish(notice); err != nil {
		t.Fatalf("publish a Legion notice after the other deployment restarted: %v", err)
	}
}

func assertStreamSubjectsInclude(t *testing.T, js nats.JetStreamContext, want []string) {
	t.Helper()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	for _, subject := range want {
		if !slices.Contains(info.Config.Subjects, subject) {
			t.Fatalf("stream subjects = %v, missing %q", info.Config.Subjects, subject)
		}
	}
}

// JetStream refuses two overlapping subjects in one stream. When one deployment widens, narrows or
// splits a subject another deployment still holds, each start (and a rollback's) must still
// succeed, with the starting binary's shape of that subject in the stream.
//
// Each subtest takes its own testnats.URL, inside the subtest, so each runs in an account of its
// own. Its reset deletes Stream: in a fresh account there is nothing to delete, but in one account
// shared by both, the second subtest's reset would delete the stream the first left, emptying the
// account, and its recreate of that name would race the background removal of the account's
// streams directory that nats-server schedules on every stream delete and that succeeds once that
// directory is empty. The deleted stream's own directory is not what a recreate races:
// nats-server renames it aside and removes the renamed copy, which a recreate never meets.
func TestEnsureStreamWithConfigStartsWhenADeployedSubjectOverlapsItsOwn(t *testing.T) {
	t.Parallel()
	shaped := func(legion string) nats.StreamConfig {
		cfg := *streamCfg
		cfg.Subjects = nil
		for _, subject := range streamCfg.Subjects {
			if subject == "notifications.legion.>" {
				subject = legion
			}
			cfg.Subjects = append(cfg.Subjects, subject)
		}
		return cfg
	}
	wide, narrow := shaped("notifications.legion.>"), shaped("notifications.legion.*.*")

	for _, tc := range []struct {
		name            string
		deployed, start nats.StreamConfig
	}{
		{name: "widen", deployed: narrow, start: wide},
		{name: "narrow", deployed: wide, start: narrow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			conn := testnats.Connect(t, uri)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream()
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if err := js.DeleteStream(Stream); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
				t.Fatalf("reset stream: %v", err)
			}
			if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, &tc.deployed, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("the deployed binary creates the stream: %v", err)
			}
			for _, step := range []struct {
				name string
				cfg  nats.StreamConfig
			}{
				{name: "the new binary starts", cfg: tc.start},
				{name: "the rollback starts", cfg: tc.deployed},
				{name: "the new binary starts again", cfg: tc.start},
			} {
				if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, &step.cfg, capsAnUnsetStream, atStart); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				info, err := js.StreamInfo(Stream)
				if err != nil {
					t.Fatalf("%s: read stream: %v", step.name, err)
				}
				got, want := slices.Clone(info.Config.Subjects), slices.Clone(step.cfg.Subjects)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("%s: stream subjects = %v, want the starting binary's %v", step.name, info.Config.Subjects, step.cfg.Subjects)
				}
			}
		})
	}
}

// capturedLogs collects the JSON records one test's own logger writes (captureLogs). Its writes and
// reads share a lock because the components the test gives the logger write from goroutines of
// their own while the test reads: nats.go v1.55.0 queues the disconnected and closed callbacks on
// its async dispatcher and returns without waiting for them.
type capturedLogs struct {
	logtest.Buffer
	// logger writes its records into the buffer. The test gives it to each component whose lines
	// it reads: a client (WithLogger), and a helper that takes a logger.
	logger *slog.Logger
}

// records decodes every JSON record logged so far.
func (l *capturedLogs) records(t *testing.T) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// recordsWithMsg decodes every JSON record logged so far whose msg is message.
func (l *capturedLogs) recordsWithMsg(t *testing.T, message string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, record := range l.records(t) {
		if record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

// captureLogs is a logger of the test's own, writing JSON records into the returned logs. Only the
// components the test gives logs.logger write there, so the test reads their lines alone and can
// run in parallel with the package's other tests.
func captureLogs() *capturedLogs {
	logs := &capturedLogs{}
	logs.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// Every subject that can capture a role lane leaves the stream, whichever role it names and in
// either form, a private project's (private.<P>.<role lane>) included: the role lanes travel
// over core NATS and a retained copy would be delivered twice.
func TestEnsureStreamWithConfigDropsEveryRoleLaneSubject(t *testing.T) {
	t.Parallel()
	for _, roleSubject := range []string{
		"notifications.role.sre",
		"notifications.role.*",
		"notifications.envoy.exceptions.notifications.role.sre",
		"private.ACME.notifications.role.sre",
		"private.*.notifications.role.>",
		"private.*.notifications.envoy.exceptions.notifications.role.>",
	} {
		t.Run(roleSubject, func(t *testing.T) {
			deployed := *streamCfg
			deployed.Subjects = append(slices.Clone(streamCfg.Subjects), roleSubject)
			js := &streamInfoJetStream{config: deployed}
			if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("ensure stream: %v", err)
			}
			if slices.Contains(js.config.Subjects, roleSubject) {
				t.Fatalf("stream subjects = %v, still capturing the role lane %q", js.config.Subjects, roleSubject)
			}
			if !slices.Contains(js.purgedSubjects, "notifications.role.>") {
				t.Fatalf("purged subjects = %v, want the role lanes purged", js.purgedSubjects)
			}
		})
	}
}

// A deployed subject split into several of the binary's own names every one it was replaced by.
func TestEnsureStreamWithConfigNamesEverySubjectThatReplacedAnOverlappingOne(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	deployed := *streamCfg
	deployed.Subjects = []string{"notifications.agent.>", "notifications.legion.>"}
	own := *streamCfg
	own.Subjects = []string{"notifications.agent.>", "notifications.legion.*", "notifications.legion.*.*"}
	js := &streamInfoJetStream{config: deployed}
	if _, err := ensureStreamWithConfig(t.Context(), logs.logger, js, &own, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}
	records := logs.recordsWithMsg(t, "envoy nats stream subject replaced by an overlapping one")
	if len(records) != 1 {
		t.Fatalf("replacement records = %v, want one for notifications.legion.>", records)
	}
	if records[0]["dropped"] != "notifications.legion.>" {
		t.Fatalf("dropped = %v, want notifications.legion.>", records[0]["dropped"])
	}
	kept, _ := records[0]["kept"].([]any)
	if !reflect.DeepEqual(kept, []any{"notifications.legion.*", "notifications.legion.*.*"}) {
		t.Fatalf("kept = %v, want both subjects that replaced it", records[0]["kept"])
	}
}

// A start that keeps deployed subjects it does not compile names them, so the retire step can find
// them; it names them on every start that keeps them, whether or not the stream changed.
func TestEnsureStreamWithConfigNamesTheDeployedSubjectsItKeepsWithoutCompilingThem(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	deployed := *streamCfg
	deployed.Subjects = append(slices.Clone(streamCfg.Subjects), "notifications.retired.>")
	js := &streamInfoJetStream{config: deployed}
	for _, start := range []string{"the stream is already reconciled", "a second start"} {
		if _, err := ensureStreamWithConfig(t.Context(), logs.logger, js, streamCfg, capsAnUnsetStream, atStart); err != nil {
			t.Fatalf("%s: ensure stream: %v", start, err)
		}
	}
	records := logs.recordsWithMsg(t, "envoy nats stream keeps subjects this binary does not compile")
	if len(records) != 2 {
		t.Fatalf("records = %v, want one per start", records)
	}
	for _, record := range records {
		if subjects, _ := record["subjects"].([]any); !reflect.DeepEqual(subjects, []any{"notifications.retired.>"}) {
			t.Fatalf("subjects = %v, want [notifications.retired.>]", record["subjects"])
		}
	}
}

// Nothing is reported as replaced or kept when the update that would install it fails.
func TestEnsureStreamWithConfigLogsNoReconciliationWhenTheUpdateFails(t *testing.T) {
	t.Parallel()
	logs := captureLogs()
	deployed := *streamCfg
	deployed.Subjects = []string{"notifications.retired.>", "notifications.legion.>"}
	own := *streamCfg
	own.Subjects = []string{"notifications.legion.*"}
	js := &streamInfoJetStream{config: deployed, updateErr: errors.New("update refused")}
	if _, err := ensureStreamWithConfig(t.Context(), logs.logger, js, &own, capsAnUnsetStream, atStart); err == nil {
		t.Fatal("ensure stream succeeded, want the update's error")
	}
	for _, message := range []string{
		"envoy nats stream subject replaced by an overlapping one",
		"envoy nats stream keeps subjects this binary does not compile",
	} {
		if records := logs.recordsWithMsg(t, message); len(records) != 0 {
			t.Fatalf("%q logged %v although the update failed", message, records)
		}
	}
}

// streamTestJetStream is a JetStream context in an account of the test's own, with no stream yet.
func streamTestJetStream(t *testing.T) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func deployedStream(t *testing.T, js nats.JetStreamContext) *nats.StreamInfo {
	t.Helper()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	return info
}

// A stream a start creates carries an id of its own: two streams, each in an account of its own,
// get different ones.
func TestEnsureStreamWithConfigCreatesTheStreamWithAFreshID(t *testing.T) {
	t.Parallel()
	var ids []string
	for _, name := range []string{"first stream", "second stream"} {
		t.Run(name, func(t *testing.T) {
			js := streamTestJetStream(t)
			if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
				t.Fatalf("create stream: %v", err)
			}
			id := deployedStream(t, js).Config.Metadata[StreamIDMetadataKey]
			if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
				t.Fatalf("stream id = %q, want 32 hex digits", id)
			}
			ids = append(ids, id)
		})
	}
	if len(ids) == 2 && ids[0] == ids[1] {
		t.Fatalf("both streams got id %q", ids[0])
	}
}

// A deployed stream without an id gets one on the next start, even when nothing else about it
// differs from the binary's configuration, and keeps the rest of its configuration and metadata:
// settings the binary's configuration does not choose (here the message limits and a description;
// in a cluster, the stream's placement) stay as deployed, and so do the ones it would only keep (a
// byte limit, with no limit of its own set) or already matches (DiscardNew, the replicas). The
// start stamps its generation beside the id.
func TestEnsureStreamWithConfigGivesADeployedStreamWithoutAnIDOne(t *testing.T) {
	t.Parallel()
	js := streamTestJetStream(t)
	deployed := *streamCfg
	deployed.Description = "deployed by operations"
	deployed.MaxMsgs = 100_000
	deployed.MaxBytes = 64 << 20
	deployed.MaxMsgsPerSubject = 1_000
	deployed.Metadata = map[string]string{"owner": "operations"}
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("create the stream without an id: %v", err)
	}
	before := deployedStream(t, js).Config

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	info := deployedStream(t, js)
	id := info.Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		t.Fatalf("stream metadata = %v, want an id", info.Config.Metadata)
	}
	want := before
	want.Metadata = maps.Clone(before.Metadata)
	want.Metadata[StreamIDMetadataKey] = id
	want.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
	if !reflect.DeepEqual(info.Config, want) {
		t.Fatalf("stream config = %+v, want the deployed one with only the id and the generation added: %+v", info.Config, want)
	}
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if again := deployedStream(t, js).Config.Metadata[StreamIDMetadataKey]; again != id {
		t.Fatalf("stream id = %q after a second start, want %q", again, id)
	}
}

// A start that changes the deployed stream's subjects and retention writes the stream's whole
// configuration, and keeps its id and the rest of its metadata in it.
func TestEnsureStreamWithConfigKeepsTheIDAndMetadataWhenItReconcilesTheStream(t *testing.T) {
	t.Parallel()
	js := streamTestJetStream(t)
	deployed := *streamCfg
	deployed.MaxAge = time.Hour
	deployed.Duplicates = time.Hour
	deployed.Subjects = slices.DeleteFunc(slices.Clone(streamCfg.Subjects), func(subject string) bool {
		return subject == "notifications.legion.>"
	})
	deployed.Metadata = map[string]string{StreamIDMetadataKey: "deployed-id", "owner": "operations"}
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("create the deployed stream: %v", err)
	}

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("ensure stream: %v", err)
	}

	info := deployedStream(t, js)
	if info.Config.MaxAge != streamCfg.MaxAge || !slices.Contains(info.Config.Subjects, "notifications.legion.>") {
		t.Fatalf("stream config = %+v, want the binary's retention and subjects", info.Config)
	}
	if info.Config.Metadata[StreamIDMetadataKey] != "deployed-id" || info.Config.Metadata["owner"] != "operations" {
		t.Fatalf("stream metadata = %v, want the id deployed-id and owner kept", info.Config.Metadata)
	}
}

// The id a start gives the stream is never replaced: not by the same binary's next start, not by
// another deployment's start that changes the stream's subjects, and not by a start that found no
// stream and created it after another start already had.
func TestEnsureStreamWithConfigNeverReplacesTheStreamsID(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("this binary connects: %v", err)
	}
	t.Cleanup(client.Close)
	id := deployedStream(t, client.JS()).Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		t.Fatal("the created stream has no id")
	}

	otherConn := testnats.Connect(t, uri)
	t.Cleanup(otherConn.Close)
	otherJS, err := otherConn.JetStream()
	if err != nil {
		t.Fatalf("open the other deployment's JetStream: %v", err)
	}
	other := *streamCfg
	other.Subjects = append(slices.Clone(streamCfg.Subjects), "notifications.retired.>")
	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), otherJS, &other, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("the other deployment starts: %v", err)
	}
	if got := deployedStream(t, otherJS).Config.Metadata[StreamIDMetadataKey]; got != id {
		t.Fatalf("stream id = %q after the other deployment's start, want %q", got, id)
	}

	restarted, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("this binary restarts: %v", err)
	}
	t.Cleanup(restarted.Close)
	if got := deployedStream(t, restarted.JS()).Config.Metadata[StreamIDMetadataKey]; got != id {
		t.Fatalf("stream id = %q after a restart, want %q", got, id)
	}

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), &createdMeanwhileJetStream{JetStreamContext: otherJS}, streamCfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start that found no stream before another created it: %v", err)
	}
	if got := deployedStream(t, otherJS).Config.Metadata[StreamIDMetadataKey]; got != id {
		t.Fatalf("stream id = %q after a start that found no stream, want %q", got, id)
	}
}

// createdMeanwhileJetStream answers its first StreamInfo with no stream, as a start sees it when
// another start creates the stream between this one's read and its create.
type createdMeanwhileJetStream struct {
	nats.JetStreamContext
	answered bool
}

func (js *createdMeanwhileJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !js.answered {
		js.answered = true
		return nil, nats.ErrStreamNotFound
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

// staleStreamInfoJetStream answers every StreamInfo with the stream as it stood before any update,
// as two starts see it when both read the stream before either writes.
type staleStreamInfoJetStream struct {
	nats.JetStreamContext
	read    nats.StreamInfo
	updates []nats.StreamConfig
}

func (js *staleStreamInfoJetStream) StreamInfo(_ string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	info := js.read
	return &info, nil
}

func (js *staleStreamInfoJetStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.updates = append(js.updates, *cfg)
	return &nats.StreamInfo{Config: *cfg}, nil
}

// Two starts that both find the deployed stream without an id, before either writes one, write the
// same id, so the later write does not replace the earlier one.
func TestEnsureStreamWithConfigRacingStartsWriteOneID(t *testing.T) {
	t.Parallel()
	js := &staleStreamInfoJetStream{read: nats.StreamInfo{
		Config:  *streamCfg,
		Created: time.Date(2026, 10, 27, 9, 30, 0, 123456789, time.UTC),
	}}
	for _, start := range []string{"the listener", "Dispatch's server"} {
		if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), js, streamCfg, capsAnUnsetStream, atStart); err != nil {
			t.Fatalf("%s starts: %v", start, err)
		}
	}
	if len(js.updates) != 2 {
		t.Fatalf("updates = %d, want one per start", len(js.updates))
	}
	first, second := js.updates[0].Metadata[StreamIDMetadataKey], js.updates[1].Metadata[StreamIDMetadataKey]
	if first == "" || first != second {
		t.Fatalf("racing starts wrote ids %q and %q, want one id", first, second)
	}
}

// The stream this binary compiles carries the consumer cap the issue sizes it at, so a stream it
// creates holds 24000 consumers rather than the 1000 nats-server 2.15 and later apply to a stream
// that sets none, the default the hub's stream filled, after which every new session was refused
// its own consumer and fell back to core delivery.
func TestTheCompiledStreamCarriesTheConsumerCap(t *testing.T) {
	t.Parallel()
	if streamCfg.MaxConsumers != 24000 {
		t.Fatalf("streamCfg.MaxConsumers = %d, want 24000", streamCfg.MaxConsumers)
	}
}

// ListenerOwnLaneOf answers for every lane the stream carries for the listener itself, over the
// exported list of them rather than over the lanes a caller happens to remember: a lane added to
// listenerOwnStreamLanes is on ListenerOwnLanes, and so covered here and wherever a caller asks
// (the publish route's refusal, cmd/listener/api.go). The lane a topic lies under is named as
// every topic of that lane begins, which is what a refusal puts in front of its reader, and a
// topic under no lane is named "". A notification topic, and a wildcard wider than any lane, are
// no lane of the listener's.
func TestListenerOwnLaneCoversEveryLaneTheListenerOwns(t *testing.T) {
	t.Parallel()
	lanes := ListenerOwnLanes()
	if len(lanes) != len(listenerOwnStreamLanes) {
		t.Fatalf("ListenerOwnLanes() = %q, want one entry for each of %q", lanes, listenerOwnStreamLanes)
	}
	for _, lane := range lanes {
		if strings.HasSuffix(lane, ">") || !strings.HasSuffix(lane, ".") {
			t.Fatalf("the listener's lane %q is not the prefix every topic of it begins with", lane)
		}
		for _, topic := range []string{lane + ">", lane + "a-topic", lane + "a.deeper.topic", lane + "*"} {
			if got := ListenerOwnLaneOf(topic); got != lane {
				t.Errorf("ListenerOwnLaneOf(%q) = %q, want the listener's own lane %q it lies under", topic, got, lane)
			}
		}
	}
	for _, topic := range []string{
		"notifications.agent.ses_a",
		"notifications.dispatch.issue.KEY-1.ask.answered",
		ExceptionTopicPrefix + contracts.LegacyAgentSubject("ses_a"),
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.>",
		"notifications.>",
	} {
		if lane := ListenerOwnLaneOf(topic); lane != "" {
			t.Errorf("ListenerOwnLaneOf(%q) = %q, want \"\": no lane of the listener's holds every subject it matches", topic, lane)
		}
	}
}
