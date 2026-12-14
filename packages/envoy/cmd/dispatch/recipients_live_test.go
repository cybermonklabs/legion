package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The subjects, sessions and roles of l-v-recipients.
const (
	recipientsToken         = "recipients-test-token"
	recipientsWebhookSecret = "recipients-webhook-secret"
	// recipientsBulk is the team subject of the sets P, B, C and D, which no session follows.
	recipientsBulk = "notifications.team.recip-bulk"
	// recipientsTeam is A's team subject, which the two readers follow.
	recipientsTeam = "notifications.team.recip-a"
	recipientsRole = "recip-role"
	// The subjects of the stored-row fixtures (cmd/listener's judgedTopicRows): a team topic, the
	// controller notice lane of a role, and the subject a pair of wildcards merges over.
	judgedTeam      = "notifications.team.judged-squad"
	controllerRole  = "legion-pub-controller"
	controllerLane  = "notifications.legion.pub.controller"
	pairFoo         = "notifications.envoy.exceptions.foo.*"
	pairBar         = "notifications.envoy.exceptions.*.bar"
	pairSubject     = "notifications.envoy.exceptions.foo.bar"
	recipientsOther = "census.recip.other"
	// recipientsService is the service durable the test makes: it takes every team subject.
	recipientsService = "recip-team-svc"
)

// The census's recipient kinds (cmd/listener's censusKind names).
var recipientKinds = []string{"session", "role", "service_durable"}

// recipientsCount is a message's eligible recipients by kind: sessions, roles and service durables.
type recipientsCount [3]float64

// l-v-recipients (docs/architecture.md, "Recipients of a stored message", "Each batch", "The start
// rule"): every message the notification stream stores is counted once with its eligible
// recipients by kind, whichever producer stored it and whichever listener counts it, across a clean
// stop, a kill and a pause of the counting listener, on a NATS server of the test's own, two
// listener executables of the observation build, the listener's webhook route and Dispatch's server
// with a Postgres of its own. C0 first: a first deployment over a stream whose prefix and one
// interior message were removed before any listener ran, and the stored-row fixtures, whose
// excluded rows count as no recipient while each positive control counts one. Then A through every
// producer to every family, C1 the clean stop, C2 the kill, C3 the pause, and the window steps of
// the recipients' maximum gauge on the build's 10-second window.
func TestEveryStoredMessageIsCountedOnceWithItsRecipientsAcrossATakeOver(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	dispatch := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL})
	dispatch.waitHealthy(t)
	r := newRecipientsRig(t, natsURL)

	// C0: P stored before any listener runs, its first three removed from the stream's start and
	// one removed from inside it.
	p := r.storeN(t, recipientsBulk, 12)
	r.purgedTo(t, p[3])
	r.deleted(t, p[7])
	a, b := r.start(t, "recip-a"), r.start(t, "recip-b")
	held := len(p) - 3 - 1
	last := r.caughtUp(t)
	if got := a.Stored(t, "team") + b.Stored(t, "team"); got != held {
		t.Fatalf("the first deployment counted %d team messages between the listeners, want each of the %d P holds once", got, held)
	}
	for _, listener := range []*listenertest.Listener{a, b} {
		served := testwait.Until(t, fmt.Sprintf("the listener at %s to serve the census record through %d", listener.URL, last), func() (*listenertest.CensusFrontier, bool) {
			record := listener.Control.CensusRecord(t).Record
			return record, record != nil && record.Frontier >= last
		})
		if got, _ := listener.Sample(t, listenertest.CensusUncountedSeries); served.Uncounted != 1 || got != 1 {
			t.Fatalf("the first deployment's record counts %d uncounted and the listener at %s serves %v, want 1: the message removed from inside P, and none of the removed prefix", served.Uncounted, listener.URL, got)
		}
	}
	t.Logf("C0, after P:\n%s\n%s", censusLines(a.Metrics(t)), censusLines(b.Metrics(t)))

	// The stored-row fixtures: every session registered normally through a, its older row then
	// written straight into the interest bucket.
	readers := map[string][]string{
		"ses_recip_reader":  {recipientsTeam, "notifications.github.acme.>", "notifications.slack.recip.>"},
		"ses_recip_reader2": {recipientsTeam},
		"ses_recip_holder":  nil,
	}
	fixtures := []recipientsFixture{
		{subject: judgedTeam, positive: "ses_recip_team", positiveTopics: []string{judgedTeam},
			excluded: map[string][]string{"ses_recip_all": {"notifications.>"}, "ses_recip_dotteam": {"*.team.>"}}},
		{subject: controllerLane, positive: "ses_recip_controller", positiveTopics: []string{controllerLane},
			excluded: map[string][]string{"ses_recip_lost": {controllerLane}}},
		{subject: pairSubject, positive: "ses_recip_pair", positiveTopics: []string{pairSubject},
			excluded: map[string][]string{"ses_recip_merge": {pairFoo, pairBar}}},
	}
	for session, topics := range readers {
		registerRecipientSession(t, a, session, topics...)
	}
	rows := map[string][]string{}
	for _, fixture := range fixtures {
		registerRecipientSession(t, a, fixture.positive)
		rows[fixture.positive] = fixture.positiveTopics
		for session, topics := range fixture.excluded {
			registerRecipientSession(t, a, session)
			rows[session] = topics
			for _, topic := range topics {
				if !bus.SubjectContains(topic, fixture.subject) {
					t.Fatalf("UNKNOWN: the seeded topic %s of %s does not match its subject %s", topic, session, fixture.subject)
				}
			}
		}
	}
	claimRecipientRole(t, a, "ses_recip_controller", controllerRole)
	claimRecipientRole(t, a, "ses_recip_holder", recipientsRole)
	for session, topics := range rows {
		r.seedRow(t, session, topics...)
	}
	for _, listener := range []*listenertest.Listener{a, b} {
		awaitRowsHeld(t, listener, rows)
	}
	// The production delivery filter of each row: a's relays build every session's consumer filter
	// from its stored row when they start, so a is started again and each consumer's filter read
	// from the server once the positive controls' filters hold their subjects.
	a.Stopped(t)
	a = r.start(t, "recip-a")
	for _, fixture := range fixtures {
		r.awaitFilter(t, fixture.positive, fixture.subject, true)
		for session := range fixture.excluded {
			r.awaitFilter(t, session, fixture.subject, false)
		}
	}
	for _, fixture := range fixtures {
		family := bus.SubjectFamily(fixture.subject)
		before := recipientsAcross(t, family, a, b)
		r.store(t, fixture.subject)
		r.caughtUp(t)
		after := recipientsAcross(t, family, a, b)
		if observed, sessions := after.count[0]-before.count[0], after.sum[0]-before.sum[0]; observed != 1 || sessions != 1 {
			t.Fatalf("the fixture message on %s was observed %v times with %v eligible sessions, want once with the 1 positive control %s and none of the excluded rows %v",
				fixture.subject, observed, sessions, fixture.positive, slices.Sorted(maps.Keys(fixture.excluded)))
		}
	}

	// A, through every producer to every family. The service durable takes the team subjects; the
	// counting listener reads the consumer list once it exists.
	holder, other := r.holderOf(t, a, b)
	r.makeServiceDurable(t)
	holder.ListReadNow(t)
	r.requireServiceDurables(t, bus.ListenerDurable("recip-a"), bus.ListenerDurable("recip-b"), bus.DispatchLegionStateDurable, recipientsService)
	head := r.caughtUp(t)
	holderBefore, otherBefore := holder.Metrics(t), other.Metrics(t)
	stated := r.storeA(t, a, dispatch)
	waitForEveryEventPublished(t, database)
	last = r.caughtUp(t)
	families := r.familiesBetween(t, head, last)
	holderAfter, otherAfter := holder.Metrics(t), other.Metrics(t)
	t.Logf("A, stored as %v, on the counting listener:\n%s", families, censusLines(holderAfter))
	for family, n := range families {
		want := stated[family]
		if family == "dispatch" {
			want = recipientsCount{0, 0, 2 * float64(n)}
		}
		requireRecipients(t, family, holderBefore, holderAfter, n, want)
		requireRecipients(t, family, otherBefore, otherAfter, 0, recipientsCount{})
	}
	for _, family := range []string{"github", "dispatch"} {
		if families[family] == 0 {
			t.Fatalf("the stream holds no message of A in the family %s, want its producer's", family)
		}
	}
	for family := range stated {
		if family != "dispatch" && families[family] == 0 {
			t.Fatalf("the stream holds no message of A in the family %s, want the one stored there", family)
		}
	}

	// C1, a clean stop: the counting listener stopped with SIGTERM, B stored, and the survivor's
	// growth read alone.
	holder.Stopped(t)
	setB := r.storeN(t, recipientsBulk, 5)
	r.caughtUp(t)
	survivor := other.Metrics(t)
	for family := range families {
		if grown := stored(t, survivor, family) - stored(t, otherAfter, family); family != "team" && grown != 0 {
			t.Fatalf("the survivor counted %v messages of the family %s after the stop, want none of A again", grown, family)
		}
	}
	if kept, grown := stored(t, holderAfter, "team")-stored(t, holderBefore, "team"), stored(t, survivor, "team")-stored(t, otherAfter, "team"); kept != float64(families["team"]) || grown != float64(len(setB)) {
		t.Fatalf("the stopped listener kept %v team messages of A and the survivor grew by %v, want A's %d and B's %d, each once", kept, grown, families["team"], len(setB))
	}

	// C2, a kill: the stopped listener started again, the prefix of C counted and acknowledged by
	// the survivor, which then counts the batch after it, is held before its record and killed.
	restarted := r.start(t, r.ids[holder])
	r.caughtUp(t)
	counting := other
	prefix, batch, rest := r.killedBatch(t, counting)
	from := restarted.Stored(t, "team")
	r.caughtUp(t)
	if grown := restarted.Stored(t, "team") - from; grown != len(batch)+len(rest) {
		t.Fatalf("the successor counted %d messages of C, want the killed batch's %d and the rest's %d, and none of the %d of the acknowledged prefix", grown, len(batch), len(rest), len(prefix))
	}

	// C3, a pause: the killed listener started again, both ready and one holding the count, which
	// counts and acknowledges a prefix of D, counts the batch after it and is stopped with SIGSTOP
	// at its record, past its pin, until the other has counted the rest of D and the batch again.
	again := r.start(t, r.ids[counting])
	restarted.AwaitHealthy(t)
	again.AwaitHealthy(t)
	paused, taker := r.holderOf(t, restarted, again)
	r.pausedBatch(t, paused, taker)

	// The window steps on the listener that holds the count now, on the build's 10-second window.
	window := recipientsMax("team", "session")
	r.store(t, recipientsTeam)
	r.caughtUp(t)
	if got, _ := taker.Sample(t, window); got != 2 {
		t.Fatalf("%s is %v inside the window of a message with 2 eligible sessions, want 2", window, got)
	}
	testwait.Span(t, 11*time.Second, "the gauge's window, 10 s in this build, must pass with no message, and no state of the listener's shows its sliding maximum leave it but the gauge itself")
	r.store(t, judgedTeam)
	r.caughtUp(t)
	if got, _ := taker.Sample(t, window); got != 1 {
		t.Fatalf("%s is %v at the read just after a message with 1 eligible session, past the window of the larger one, want 1", window, got)
	}
	testwait.Span(t, 11*time.Second, "the gauge's window, 10 s in this build, must pass with no message, and no state of the listener's shows its sliding maximum leave it but the gauge itself")
	if got, _ := taker.Sample(t, window); got != 0 {
		t.Fatalf("%s is %v past a window with no message, want 0", window, got)
	}
}

// recipientsFixture is one stored-row fixture: the subject its message is stored on, the positive
// control whose stored row keeps that subject, with its topics, and each excluded session with the
// older topics its stored row holds, which match the subject and which the delivery filter drops.
type recipientsFixture struct {
	subject        string
	positive       string
	positiveTopics []string
	excluded       map[string][]string
}

// recipientsRig is the test's view of the notification stream and the listeners' build.
type recipientsRig struct {
	url    string
	js     jetstream.JetStream
	stream jetstream.Stream
	binary string
	// ids is the machine id each listener the rig started runs as.
	ids map[*listenertest.Listener]string
}

// newRecipientsRig waits for the notification stream Dispatch's server makes, adds the two
// subjects the fixtures need that no stream subject of this build carries (pairSubject and
// recipientsOther), and builds the listeners' observation build with a census PinnedTTL of 3 s
// and a maximum gauge window of 10 s.
func newRecipientsRig(t *testing.T, url string) *recipientsRig {
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	stream := testwait.Until(t, "the notification stream Dispatch's server makes", func() (jetstream.Stream, bool) {
		stream, err := js.Stream(ctx, bus.Stream)
		return stream, err == nil
	})
	config := stream.CachedInfo().Config
	config.Subjects = append(config.Subjects, pairSubject, recipientsOther)
	if stream, err = js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("add %s and %s to the notification stream: %v", pairSubject, recipientsOther, err)
	}
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.censusPinnedTTLBuild=3s",
		"github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=10s",
	}})
	return &recipientsRig{url: url, js: js, stream: stream, binary: binary, ids: map[*listenertest.Listener]string{}}
}

// start starts the listener machineID of the rig's build, with its webhook route, a list interval
// of 2 s on its controlled clock, its control server, and a process group of its own, and waits
// until it answers 200 on /healthz.
func (r *recipientsRig) start(t *testing.T, machineID string) *listenertest.Listener {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{
		Binary: r.binary, NATSURL: r.url, MachineID: machineID, Token: recipientsToken, Observe: true, OwnProcessGroup: true,
		Env: []string{
			"ENVOY_STREAM_CENSUS_LIST_INTERVAL=2s",
			"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + recipientsWebhookSecret, "ENVOY_REVIEWER_APP_ID=1",
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener %s:\n%s", machineID, listener.Output.String())
		}
	})
	listener.AwaitHealthy(t)
	listener.WaitForOutput(t, `"msg":"legion wake report published"`)
	r.ids[listener] = machineID
	return listener
}

// store stores one envelope on subject straight into the stream and answers its sequence, which
// the server's acknowledgement proves stored.
func (r *recipientsRig) store(t *testing.T, subject string) uint64 {
	t.Helper()
	data, err := json.Marshal(contracts.Envelope{EventID: "recip-" + time.Now().Format(time.RFC3339Nano), Source: "test", Topic: subject, PayloadSummary: "l-v-recipients on " + subject})
	if err != nil {
		t.Fatalf("encode a message on %s: %v", subject, err)
	}
	ack, err := r.js.Publish(testwait.Context(t), subject, data)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

// storeN stores n messages on subject and answers their sequences.
func (r *recipientsRig) storeN(t *testing.T, subject string, n int) []uint64 {
	t.Helper()
	sequences := make([]uint64, n)
	for i := range sequences {
		sequences[i] = r.store(t, subject)
	}
	return sequences
}

// deleted removes each of sequences from inside the stream.
func (r *recipientsRig) deleted(t *testing.T, sequences ...uint64) {
	t.Helper()
	for _, sequence := range sequences {
		if err := r.stream.DeleteMsg(testwait.Context(t), sequence); err != nil {
			t.Fatalf("delete the stored message %d: %v", sequence, err)
		}
	}
}

// purgedTo removes every message below sequence from the stream's start.
func (r *recipientsRig) purgedTo(t *testing.T, sequence uint64) {
	t.Helper()
	if err := r.stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(sequence)); err != nil {
		t.Fatalf("purge the stream below %d: %v", sequence, err)
	}
}

// caughtUp waits until the census has acknowledged every message the stream holds.
func (r *recipientsRig) caughtUp(t *testing.T) uint64 {
	t.Helper()
	return listenertest.CensusCaughtUp(t, r.stream)
}

// holderOf answers the listener of a and b that holds the count, and the other: it stores one
// message and reads which of them counts it.
func (r *recipientsRig) holderOf(t *testing.T, a, b *listenertest.Listener) (*listenertest.Listener, *listenertest.Listener) {
	t.Helper()
	fromA, fromB := a.Stored(t, "team"), b.Stored(t, "team")
	r.store(t, recipientsBulk)
	testwait.Until(t, "one of the two listeners to count the probe", func() (string, bool) {
		x, y := a.Stored(t, "team")-fromA, b.Stored(t, "team")-fromB
		return fmt.Sprintf("%d and %d", x, y), x+y == 1
	})
	r.caughtUp(t)
	if a.Stored(t, "team") > fromA {
		return a, b
	}
	return b, a
}

// seedRow adds topics to sessionID's interest row straight in the bucket, as an earlier build's
// write left them (cmd/listener's storeRawRow).
func (r *recipientsRig) seedRow(t *testing.T, sessionID string, topics ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	interests, err := r.js.KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	entry, err := interests.Get(ctx, sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row: %v", sessionID, err)
	}
	var row envoystore.Interest
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatalf("decode %s's interest row: %v", sessionID, err)
	}
	row.Topics = append(row.Topics, topics...)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's row: %v", sessionID, err)
	}
	if _, err := interests.Put(ctx, sessionID, value); err != nil {
		t.Fatalf("store %s's row naming %v: %v", sessionID, topics, err)
	}
}

// awaitFilter waits until sessionID's consumer filters on the server keep subject, where keeps,
// or until they are read once a consumer exists where it does not, and fails where a filter that
// must drop subject keeps it.
func (r *recipientsRig) awaitFilter(t *testing.T, sessionID, subject string, keeps bool) {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("UNKNOWN: %s names no session consumer", sessionID)
	}
	filters := testwait.Until(t, fmt.Sprintf("the consumer of %s to filter as its stored row says", sessionID), func() ([]string, bool) {
		consumer, err := r.stream.Consumer(testwait.Context(t), name)
		if err != nil {
			return nil, false
		}
		filters := consumer.CachedInfo().Config.FilterSubjects
		if subject := consumer.CachedInfo().Config.FilterSubject; subject != "" {
			filters = append(filters, subject)
		}
		return filters, !keeps || filterKeeps(filters, subject)
	})
	if !keeps && filterKeeps(filters, subject) {
		t.Fatalf("the consumer of %s, built from its stored row, filters on %v, which keeps %s; want the row's topics dropped", sessionID, filters, subject)
	}
}

// filterKeeps reports whether one of filters takes subject.
func filterKeeps(filters []string, subject string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, subject) })
}

// makeServiceDurable makes the test's service durable, a pull durable that takes the team subjects.
func (r *recipientsRig) makeServiceDurable(t *testing.T) {
	t.Helper()
	if _, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{
		Durable: recipientsService, FilterSubject: "notifications.team.>", AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("make the service durable %s: %v", recipientsService, err)
	}
}

// requireServiceDurables fails unless the stream's durables other than the session consumers and
// the census's own are names.
func (r *recipientsRig) requireServiceDurables(t *testing.T, names ...string) {
	t.Helper()
	var durables []string
	list := r.stream.ListConsumers(testwait.Context(t))
	for info := range list.Info() {
		if info.Config.Durable == "" || info.Name == bus.CensusDurable || strings.HasPrefix(info.Name, "s-") {
			continue
		}
		durables = append(durables, info.Name)
	}
	if err := list.Err(); err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	slices.Sort(durables)
	if want := slices.Sorted(slices.Values(names)); !slices.Equal(durables, want) {
		t.Fatalf("the stream's service durables are %v, want %v", durables, want)
	}
}

// storeA stores A, through every producer to every family, and answers its stated recipients by
// family: a publish to the team subject both readers follow, a send to a reader's inbox, a publish
// to a role its holder forwards, a webhook push to the github subject a reader follows, a Dispatch
// outbox event, and a message straight into each other family. The team message is the last.
func (r *recipientsRig) storeA(t *testing.T, listener *listenertest.Listener, dispatch *dispatchProcess) map[string]recipientsCount {
	t.Helper()
	recipientsCall(t, listener, "/v1/messages/send", `{"target_session":"ses_recip_reader","message":"A's send"}`)
	recipientsCall(t, listener, "/v1/messages/publish", `{"topic":"notifications.role.`+recipientsRole+`","message":"A's role message"}`)
	webhookPush(t, listener, "recip-a-push")
	dispatch.call(t, http.MethodPost, "/api/v1/projects", `{"key":"RECIP","name":"Recipients"}`, http.StatusCreated)
	dispatch.call(t, http.MethodPost, "/api/v1/issues", `{"project":"RECIP","title":"A's outbox event","spec":"A"}`, http.StatusCreated)
	for _, subject := range []string{
		"notifications.slack.recip.channel",
		"notifications.whatsapp.recip",
		"notifications.ghostwispr.recip",
		"notifications.legion.recip.state",
		bus.ExceptionTopicPrefix + recipientsTeam,
		bus.SessionResumeSubject("ses_recip_reader"),
		bus.TakeoverSubject(recipientsRole, "ses_recip_reader", "1"),
		recipientsOther,
	} {
		r.store(t, subject)
	}
	// The kept sample starts a real drain; its cursor writes and inbox copy belong to A,
	// not to the next takeover batch.
	kept := r.store(t, bus.KeptRoleSubject(recipientsRole))
	claimRecipientRole(t, listener, "ses_recip_holder", recipientsRole)
	testwait.Until(t, "the kept sample's drain cursor to confirm its inbox copy", func() (string, bool) {
		message, err := r.stream.GetLastMsgForSubject(testwait.Context(t), bus.KeptRoleCursorSubject(recipientsRole))
		if err != nil {
			return err.Error(), false
		}
		var cursor bus.KeptRoleCursor
		if err := json.Unmarshal(message.Data, &cursor); err != nil {
			t.Fatalf("decode the kept sample's drain cursor at %d: %v", message.Sequence, err)
		}
		return fmt.Sprintf("%+v", cursor), cursor.Kept == kept && cursor.Claiming == 0
	})
	recipientsCall(t, listener, "/v1/messages/publish", `{"topic":"`+recipientsTeam+`","message":"A's team message"}`)
	// The kept sample's envelope names its storage lane, not a role topic or role mark,
	// so the inbox copy adds a session recipient, not another role recipient.
	return map[string]recipientsCount{
		"team":             {2, 0, 3},
		"agent":            {2, 1, 6},
		"github":           {1, 0, 2},
		"dispatch":         {},
		"slack":            {1, 0, 2},
		"whatsapp":         {0, 0, 2},
		"ghostwispr":       {0, 0, 2},
		"legion":           {0, 0, 3},
		"envoy_exceptions": {0, 0, 2},
		"envoy_kept":       {0, 1, 0},
		"envoy_resume":     {0, 0, 0},
		"envoy_takeover":   {0, 0, 0},
		"other":            {0, 0, 0},
	}
}

// familiesBetween is how many messages of each family the stream holds past head and through last.
func (r *recipientsRig) familiesBetween(t *testing.T, head, last uint64) map[string]int {
	t.Helper()
	families := map[string]int{}
	for sequence := head + 1; sequence <= last; sequence++ {
		message, err := r.stream.GetMsg(testwait.Context(t), sequence)
		if err != nil {
			continue
		}
		families[bus.SubjectFamily(message.Subject)]++
	}
	return families
}

// killedBatch is C2 on counting, the listener that holds the count: held before a fetch, it is
// handed a prefix of C, which it counts, records and acknowledges, and the test confirms at the
// server that the census durable's floor reached the prefix's end; held before its next fetch, the
// batch after the prefix is stored, which it counts and holds before its record; the rest of C is
// stored meanwhile, the listener's /metrics read, and it is killed there. It answers the three parts
// of C.
func (r *recipientsRig) killedBatch(t *testing.T, counting *listenertest.Listener) (prefix, batch, rest []uint64) {
	t.Helper()
	fetch, _ := counting.Control.HeldAt(t, listenertest.BarrierCensusBeforeFetch)
	prefix = r.storeN(t, recipientsBulk, 100)
	seq := counting.Control.Seq(t)
	recordPrefix := counting.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	counting.Control.Release(t, fetch.ID)
	requireHeldBatch(t, counting.Control.AwaitReached(t, seq, recordPrefix).Census, prefix)
	seq = counting.Control.Seq(t)
	next := counting.Control.Arm(t, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
	counting.Control.Release(t, recordPrefix.ID)
	counting.Control.AwaitReached(t, seq, next)
	r.requireFloor(t, prefix[len(prefix)-1])

	batch = r.storeN(t, recipientsBulk, 150)
	seq = counting.Control.Seq(t)
	recordBatch := counting.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	counting.Control.Release(t, next.ID)
	requireHeldBatch(t, counting.Control.AwaitReached(t, seq, recordBatch).Census, batch)
	rest = r.storeN(t, recipientsBulk, 60)
	t.Logf("C2, the counting listener held before the batch's record:\n%s", censusLines(counting.Metrics(t)))
	counting.Killed(t)
	return prefix, batch, rest
}

// pausedBatch is C3: paused, the listener that holds the count, counts and acknowledges a prefix
// of D, counts the batch after it, is read, and is stopped with SIGSTOP at its record while the
// rest of D is stored; past its pin, taker holds the count and counts the rest and the batch
// again. Resumed and released, paused finishes with its batch, its commit refused, and pulls
// again, its count unchanged since before the stop; it is then stopped with SIGTERM.
func (r *recipientsRig) pausedBatch(t *testing.T, paused, taker *listenertest.Listener) {
	t.Helper()
	pausedFrom := paused.Stored(t, "team")
	fetch, _ := paused.Control.HeldAt(t, listenertest.BarrierCensusBeforeFetch)
	prefix := r.storeN(t, recipientsBulk, 100)
	seq := paused.Control.Seq(t)
	recordPrefix := paused.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	paused.Control.Release(t, fetch.ID)
	requireHeldBatch(t, paused.Control.AwaitReached(t, seq, recordPrefix).Census, prefix)
	seq = paused.Control.Seq(t)
	next := paused.Control.Arm(t, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
	paused.Control.Release(t, recordPrefix.ID)
	paused.Control.AwaitReached(t, seq, next)
	r.requireFloor(t, prefix[len(prefix)-1])

	batch := r.storeN(t, recipientsBulk, 150)
	seq = paused.Control.Seq(t)
	recordBatch := paused.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	paused.Control.Release(t, next.ID)
	requireHeldBatch(t, paused.Control.AwaitReached(t, seq, recordBatch).Census, batch)
	before, takerFrom := paused.Stored(t, "team"), taker.Stored(t, "team")
	rest := r.storeN(t, recipientsBulk, 60)
	paused.Signal(t, syscall.SIGSTOP)
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			paused.Signal(t, syscall.SIGCONT)
		}
	})
	r.caughtUp(t)
	t.Logf("C3, the listener that took over:\n%s", censusLines(taker.Metrics(t)))

	paused.Signal(t, syscall.SIGCONT)
	resumed = true
	seq = paused.Control.Seq(t)
	paused.Control.Release(t, recordBatch.ID)
	settled := paused.Control.SettledAfter(t, seq)
	paused.Control.Await(t, settled.Seq, "the resumed listener to pull again", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	if got := paused.Stored(t, "team"); got != before {
		t.Fatalf("the resumed listener counted %d team messages once it finished with its batch (%+v), want the %d it had counted before SIGSTOP", got, *settled.Census, before)
	}
	if grown := taker.Stored(t, "team") - takerFrom; grown != len(rest)+len(batch) {
		t.Fatalf("the listener that took over counted %d messages of D, want the rest's %d and the paused batch's %d, and none of the %d of the acknowledged prefix", grown, len(rest), len(batch), len(prefix))
	}
	if counted, want := before-pausedFrom+taker.Stored(t, "team")-takerFrom, len(prefix)+len(batch)+len(rest)+len(batch); counted != want {
		t.Fatalf("the two listeners counted %d messages of D between them, want D's %d and the paused batch's %d again", counted, len(prefix)+len(batch)+len(rest), len(batch))
	}
	paused.Stopped(t)
}

// requireFloor waits until the census durable's acknowledgement floor, read at the server, is at
// floor, the acknowledged prefix's end, and fails where it never gets there: an acknowledgement is
// a publish with no reply, so the server can take it after the listener has gone on to its next
// fetch, and a census that acknowledges nothing never moves the floor.
func (r *recipientsRig) requireFloor(t *testing.T, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the census durable's acknowledgement floor to reach the acknowledged prefix's end %d", floor), func() (string, bool) {
		durable, err := r.stream.Consumer(testwait.Context(t), bus.CensusDurable)
		if err != nil {
			return err.Error(), false
		}
		got := durable.CachedInfo().AckFloor.Stream
		return fmt.Sprintf("the floor at %d", got), got == floor
	})
}

// requireHeldBatch fails unless census-before-commit held the batch of the sequences want.
func requireHeldBatch(t *testing.T, held *listenertest.CensusReport, want []uint64) {
	t.Helper()
	if held == nil || held.FirstSeq != want[0] || held.LastSeq != want[len(want)-1] {
		t.Fatalf("census-before-commit held %+v, want the batch of %d through %d", held, want[0], want[len(want)-1])
	}
}

// registerRecipientSession registers sessionID through the listener's /v1/interests/subscribe, as
// an agent session's extension does, with its own consumer and topics.
func registerRecipientSession(t *testing.T, listener *listenertest.Listener, sessionID string, topics ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id": sessionID, "self_subscribed": true, "topics": append([]string{}, topics...),
		"delivery": map[string]any{"consumer": true, "epoch": "recip-1"},
	})
	if err != nil {
		t.Fatalf("encode %s's registration: %v", sessionID, err)
	}
	recipientsCall(t, listener, "/v1/interests/subscribe", string(body))
}

// claimRecipientRole claims role for sessionID through the listener's /v1/roles/set.
func claimRecipientRole(t *testing.T, listener *listenertest.Listener, sessionID, role string) {
	t.Helper()
	recipientsCall(t, listener, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"`+role+`"}`)
}

// recipientsCall posts body to path on the listener and fails unless it answers 200.
func recipientsCall(t *testing.T, listener *listenertest.Listener, path, body string) {
	t.Helper()
	if status, answer := listener.Call(t, http.MethodPost, path, body); status != http.StatusOK {
		t.Fatalf("POST %s with %s answered %d: %s", path, body, status, answer)
	}
}

// awaitRowsHeld waits until the listener's copy of the interest rows holds each session's topics.
func awaitRowsHeld(t *testing.T, listener *listenertest.Listener, rows map[string][]string) {
	t.Helper()
	testwait.Until(t, "the listener at "+listener.URL+" to hold every seeded row", func() (string, bool) {
		status, body := listener.Call(t, http.MethodGet, "/v1/interests/", "")
		var held []envoystore.Interest
		if status != http.StatusOK || json.Unmarshal([]byte(body), &held) != nil {
			return fmt.Sprintf("%d %s", status, body), false
		}
		for session, topics := range rows {
			i := slices.IndexFunc(held, func(row envoystore.Interest) bool { return row.SessionID == session })
			if i < 0 || slices.ContainsFunc(topics, func(topic string) bool { return !slices.Contains(held[i].Topics, topic) }) {
				return fmt.Sprintf("%s missing from %s", session, body), false
			}
		}
		return "", true
	})
}

// webhookPush delivers one GitHub push to the listener's /webhook/github, signed with the
// listener's webhook secret, for acme/recip's main branch.
func webhookPush(t *testing.T, listener *listenertest.Listener, delivery string) {
	t.Helper()
	body := `{"ref":"refs/heads/main","after":"` + strings.Repeat("b", 40) + `","before":"` + strings.Repeat("a", 40) + `",` +
		`"pusher":{"name":"example-author"},"sender":{"login":"example-author","type":"User"},` +
		`"repository":{"name":"recip","owner":{"login":"acme"},"full_name":"acme/recip"}}`
	mac := hmac.New(sha256.New, []byte(recipientsWebhookSecret))
	mac.Write([]byte(body))
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, listener.URL+"/webhook/github", strings.NewReader(body))
	if err != nil {
		t.Fatalf("webhook request: %v", err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", "push")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("deliver the webhook: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the webhook delivery answered %d, want 200", response.StatusCode)
	}
}

// recipientsReading is a listener's envoy_stream_message_recipients of one family: its
// observations and the sum of their recipients, by kind.
type recipientsReading struct {
	count, sum recipientsCount
}

// recipientsOf reads the recipients of family from a /metrics body.
func recipientsOf(t *testing.T, body, family string) recipientsReading {
	t.Helper()
	var reading recipientsReading
	for i, kind := range recipientKinds {
		labels := fmt.Sprintf("{family=%q,kind=%q}", family, kind)
		reading.count[i], _ = listenertest.SampleOf(t, body, listenertest.CensusRecipientsSeries+"_count"+labels)
		reading.sum[i], _ = listenertest.SampleOf(t, body, listenertest.CensusRecipientsSeries+"_sum"+labels)
	}
	return reading
}

// recipientsAcross is the recipients of family summed across the listeners' /metrics.
func recipientsAcross(t *testing.T, family string, listeners ...*listenertest.Listener) recipientsReading {
	t.Helper()
	var total recipientsReading
	for _, listener := range listeners {
		reading := recipientsOf(t, listener.Metrics(t), family)
		for i := range recipientKinds {
			total.count[i] += reading.count[i]
			total.sum[i] += reading.sum[i]
		}
	}
	return total
}

// requireRecipients fails unless, between the two /metrics bodies, family's stored count grew by
// n and its recipients by n observations of each kind adding up to want.
func requireRecipients(t *testing.T, family, before, after string, n int, want recipientsCount) {
	t.Helper()
	if grown := stored(t, after, family) - stored(t, before, family); grown != float64(n) {
		t.Fatalf("the family %s's stored count grew by %v, want %d", family, grown, n)
	}
	from, to := recipientsOf(t, before, family), recipientsOf(t, after, family)
	for i, kind := range recipientKinds {
		if observed, sum := to.count[i]-from.count[i], to.sum[i]-from.sum[i]; observed != float64(n) || sum != want[i] {
			t.Fatalf("the family %s's %s recipients grew by %v observations adding up to %v, want %d adding up to %v", family, kind, observed, sum, n, want[i])
		}
	}
}

// stored is envoy_stream_messages_stored_total of family in a /metrics body.
func stored(t *testing.T, body, family string) float64 {
	t.Helper()
	value, _ := listenertest.SampleOf(t, body, recipientsStored(family))
	return value
}

// recipientsStored is the series of the stored count of family.
func recipientsStored(family string) string {
	return fmt.Sprintf("%s{family=%q}", listenertest.CensusStoredSeries, family)
}

// recipientsMax is the series of the recipients' maximum gauge of family and kind.
func recipientsMax(family, kind string) string {
	return fmt.Sprintf("%s{family=%q,kind=%q}", listenertest.CensusRecipientsMaxSeries, family, kind)
}

// censusLines is the census's lines of a /metrics body that hold a count: its stored totals,
// recipient sums and counts, uncounted total and resets, with every zero left out.
func censusLines(body string) string {
	var lines []string
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if strings.HasSuffix(line, " 0") || strings.HasPrefix(line, "#") {
			continue
		}
		for _, series := range []string{listenertest.CensusStoredSeries, listenertest.CensusRecipientsSeries + "_sum", listenertest.CensusRecipientsSeries + "_count",
			listenertest.CensusUncountedSeries, listenertest.CensusResetsSeries} {
			if strings.HasPrefix(line, series) {
				lines = append(lines, line)
			}
		}
	}
	return strings.Join(lines, "\n")
}
