package intake

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type keptNoticeCase struct{ name, subject, id, body string }

func keptNoticeCases() []keptNoticeCase {
	return []keptNoticeCase{
		{"expired", "notifications.envoy.kept.daemon.INFRA.legion-infra-infra-12-architect", "a-stored-notice-of-row-41", `{"original_topic":"notifications.role.INFRA.legion-infra-infra-12-architect",` +
			`"event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21041","reason":"expired","payload_summary":"design-approved on INFRA-12","payload":"{\"kind\":\"design-approved\",\"version\":3}",` +
			`"dedupe_key":"legion-outbox:41","source":"agent","source_session":""}`},
		{"refused", "notifications.envoy.kept.daemon.INFRA.legion-infra-infra-12-architect", "a-stored-notice-of-row-49", `{"original_topic":"notifications.role.INFRA.legion-infra-infra-12-architect",` +
			`"event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21049","reason":"recipient_refused","recipient_session":"ses_infra_architect","payload_summary":"design-approved on INFRA-12",` +
			`"payload":"{\"kind\":\"design-approved\",\"version\":3}","dedupe_key":"legion-outbox:49","source":"agent","source_session":""}`},
		{"expired of another project", "notifications.envoy.kept.daemon.PRIV.legion-priv-priv-3-architect", "a-stored-notice-of-row-7", `{"original_topic":"notifications.role.PRIV.legion-priv-priv-3-architect",` +
			`"event_id":"6f1d2a9c4e8b40f7a3d5c1e9b7f21007","reason":"expired","payload_summary":"design-approved on PRIV-3","payload":"{\"kind\":\"design-approved\",\"version\":3}",` +
			`"dedupe_key":"legion-outbox:7","source":"agent","source_session":""}`},
	}
}

func expiredKeptNotice() keptNoticeCase { return keptNoticeCases()[0] }

func keptNoticeProject(t *testing.T, c keptNoticeCase) string {
	t.Helper()
	project, _, ok := strings.Cut(strings.TrimPrefix(c.subject, keptNoticePrefix), ".")
	if !ok || !strings.HasPrefix(c.subject, keptNoticePrefix) {
		t.Fatalf("the subject %q is no stored notice to a project's daemon", c.subject)
	}
	return project
}

func keptNoticeOn(t *testing.T, c keptNoticeCase, project string) string {
	t.Helper()
	return keptNoticePrefix + project + strings.TrimPrefix(c.subject, keptNoticePrefix+keptNoticeProject(t, c))
}

func publishKeptNotice(t *testing.T, js jetstream.JetStream, subject, id string, body []byte) *jetstream.PubAck {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	ack, err := js.PublishMsg(ctx, &nats.Msg{Subject: subject, Header: nats.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
	if err != nil {
		t.Fatalf("publish the stored notice %s on %s: %v", id, subject, err)
	}
	return ack
}

type keptNoticeRecorder struct {
	mu      sync.Mutex
	notices []KeptNotice
}

func (r *keptNoticeRecorder) Apply(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
	if notice, ok := fact.(KeptNotice); ok {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.notices = append(r.notices, notice)
	}
	return Result{}, nil
}

func (r *keptNoticeRecorder) recorded() []KeptNotice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.notices)
}

// A stored notice whose stream metadata cannot be read still applies, under the id its header carries.
func TestAStoredNoticeWithNoStreamMetadataApplies(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	notice := expiredKeptNotice()
	delivery := newDelivery(t, keptConsumerName("CAPTURE"), keptNoticeOn(t, notice, "CAPTURE"), []byte(notice.body), 1, time.Now())
	delivery.headers = nats.Header{jetstream.MsgIDHeader: []string{notice.id}}
	logs, recorder := &lockedBuffer{}, &keptNoticeRecorder{}
	run := productionRun(t, pool, logs, clocktest.New(time.Now()))
	if !consumeMessage(t.Context(), delivery, nil, run, []Handler{recorder}) {
		t.Fatalf("the notice was not handled:\n%s", logs)
	}
	if got := recorder.recorded(); len(got) != 1 || got[0].ID != notice.id {
		t.Errorf("applied %+v, want the one notice %s:\n%s", got, notice.id, logs)
	}
	if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
		t.Errorf("asked %d acks, %d terms and naks %v of JetStream, want one ack", acks, terms, naks)
	}
}

// Two projects' daemons on one hub each read their own project's stored notices and no other's: each
// daemon's kept durable, filtered as OpenConsumers configures it, counts and applies exactly the
// notices on its own project's subjects, each under its whole id and with its body as it was
// stored. The grant would let either daemon read both projects' notices (natsgrant.Daemon); the
// filter is what keeps them apart.
func TestEachDaemonReadsOnlyItsOwnProjectsKeptNotices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	js, stream := testJetStream(t)
	cases := keptNoticeCases()
	bodies := map[string]listenerwire.RoleLaneException{}
	stored := map[string][]string{}
	var projects []string
	for _, c := range cases {
		project := keptNoticeProject(t, c)
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
		var body listenerwire.RoleLaneException
		if err := json.Unmarshal([]byte(c.body), &body); err != nil {
			t.Fatalf("decode the body of %s: %v", c.name, err)
		}
		stored[project], bodies[c.id] = append(stored[project], c.id), body
	}
	if len(projects) != 2 {
		t.Fatalf("the notices name the projects %q, want two that share the hub", projects)
	}

	type daemonOf struct {
		consumers *Consumers
		recorder  *keptNoticeRecorder
		last      uint64
	}
	daemons := map[string]*daemonOf{}
	for _, project := range projects {
		conn := testnats.Connect(t, js.Conn().ConnectedUrl())
		own, err := jetstream.New(conn)
		if err != nil {
			t.Fatalf("open JetStream for %s's daemon: %v", project, err)
		}
		spec := consumerSpec(&lockedBuffer{})
		spec.Project = project
		consumers, err := OpenConsumers(ctx, own, testpg.ForProject(migratedPool(t)), spec)
		if err != nil {
			t.Fatalf("OpenConsumers of %s: %v", project, err)
		}
		consumer, err := stream.Consumer(ctx, keptConsumerName(project))
		if err != nil {
			t.Fatalf("%s's daemon opened no kept durable: %v", project, err)
		}
		config := consumer.CachedInfo().Config
		if config.FilterSubject != keptNoticeFilter(project) || len(config.FilterSubjects) != 0 || config.AckPolicy != jetstream.AckExplicitPolicy {
			t.Fatalf("%s's kept durable filters %q %q with ack policy %s, want %q alone, acknowledged one by one",
				project, config.FilterSubject, config.FilterSubjects, config.AckPolicy, keptNoticeFilter(project))
		}
		daemons[project] = &daemonOf{consumers: consumers, recorder: &keptNoticeRecorder{}}
	}

	for _, c := range cases {
		daemons[keptNoticeProject(t, c)].last = publishKeptNotice(t, js, c.subject, c.id, []byte(c.body)).Sequence
	}
	for _, project := range projects {
		awaitWaiting(t, stream, keptConsumerName(project), uint64(len(stored[project])))
	}
	for _, project := range projects {
		d := daemons[project]
		runConsumers(t, d.consumers, d.recorder)
	}
	for _, project := range projects {
		d := daemons[project]
		waitAcknowledged(t, stream, keptConsumerName(project), d.last)
		var got []string
		for _, notice := range d.recorder.recorded() {
			got = append(got, notice.ID)
			if !reflect.DeepEqual(notice.Exception, bodies[notice.ID]) {
				t.Errorf("%s's daemon read the notice %s as %+v, want its body as it was stored, %+v", project, notice.ID, notice.Exception, bodies[notice.ID])
			}
		}
		if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(stored[project]))) {
			t.Errorf("%s's daemon applied the notices %q, want its own project's alone, %q", project, got, stored[project])
		}
	}
}

// The kept durable runs under each grant the real NATS auth service answers a daemon with, on a
// connection natsauth.ConnectService makes with the daemon's service token: the one of a daemon/-/*
// entry (natsgrant.Daemon), and the one of a daemon/-/- entry with scoped intake, which holds only
// the consumers of natsgrant.DaemonConsumers, each with its own filter:
//
//   - OpenConsumers creates it, filtered to its project's notices and acknowledged one by one, and
//     the stored notice published to it waits there, Lag reading it with its time.
//   - A second OpenConsumers on a new connection, a restarted daemon, keeps it and its position: the
//     notice still waits.
//   - Run, with a handler that fails its first call, naks the notice, is delivered it again under
//     the same id and applies it, and the durable's acknowledgement floor reaches it.
//
// Nothing is refused but each start's delete of the consumer its earlier releases made: no
// "NATS refused the daemon a permission" line in the daemon's log, and no "Publish Violation" or
// "Subscription Violation" in the hub's. The scoped grant then refuses the daemon a kept durable on
// another project's notices, under that project's name and under its own.
func TestTheKeptDurableRunsUnderTheAuthServicesDaemonGrant(t *testing.T) {
	t.Parallel()
	for _, scoped := range []bool{false, true} {
		t.Run(map[bool]string{false: "a daemon/-/* entry", true: "a daemon/-/- entry"}[scoped], func(t *testing.T) {
			t.Parallel()
			keptDurableRunsUnderTheDaemonGrant(t, scoped)
		})
	}
}

func keptDurableRunsUnderTheDaemonGrant(t *testing.T, scoped bool) {
	t.Helper()
	ctx := context.Background()
	notice := expiredKeptNotice()
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clocktest.New(time.Now())
	spec.Project = keptNoticeProject(t, notice)
	name := keptConsumerName(spec.Project)
	spec.Scoped = scoped
	entry, projects := "daemon/-/*=", []testnatscallout.Option(nil)
	connection := []nats.Option{nats.Timeout(10 * time.Second), natsauth.LogEvents(spec.Logger), natsauth.ReconnectForever()}
	if scoped {
		entry, projects = "daemon/-/-=", []testnatscallout.Option{testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project)}
		connection = append(connection, nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
	}
	hub := testnatscallout.Start(t, entry+daemonGrantAccount, readDaemonGrantToken, projects...)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	file := daemonGrantTokenFile(t)
	pool := migratedPool(t)
	refusals := func() string { return daemonGrantRefusals(logs, hub, spec.Project) }
	connect := func(which string) jetstream.JetStream {
		t.Helper()
		conn, err := natsauth.ConnectService([]string{hub.URL()}, file, natsauth.ServiceTokenFileKey, t.Name()+" "+which, connection...)
		if err != nil {
			t.Fatalf("connect the %s daemon through the auth service: %v\nthe auth service's log:\n%s", which, err, hub.ServiceLog())
		}
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatalf("open JetStream on the %s daemon's connection: %v", which, err)
		}
		return js
	}

	first := connect("first")
	if _, err := OpenConsumers(ctx, first, testpg.ForProject(pool), spec); err != nil {
		t.Fatalf("OpenConsumers under the auth service's daemon grant: %v\n%s", err, refusals())
	}
	created, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatalf("the first OpenConsumers created no %s: %v\n%s", name, err, refusals())
	}
	if config := created.CachedInfo().Config; config.FilterSubject != keptNoticeFilter(spec.Project) || config.AckPolicy != jetstream.AckExplicitPolicy {
		t.Fatalf("%s filters %q with ack policy %s, want %q, acknowledged one by one", name, config.FilterSubject, config.AckPolicy, keptNoticeFilter(spec.Project))
	}
	sent := publishKeptNotice(t, admin, notice.subject, notice.id, []byte(notice.body))
	awaitWaiting(t, stream, name, 1)
	first.Conn().Close()

	restarted := connect("restarted")
	consumers, err := OpenConsumers(ctx, restarted, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers on a new connection, over the durable the first made: %v\n%s", err, refusals())
	}
	awaitWaiting(t, stream, name, 1)
	if lag := lagNamed(t, consumers.Lag(ctx), name); lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
		t.Fatalf("the lag of %s after the restart = %+v, want the stored notice still waiting with its time and nothing unavailable\n%s", name, lag, refusals())
	}

	var mu sync.Mutex
	var delivered []string
	runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		kept, ok := fact.(KeptNotice)
		if !ok {
			return Result{}, errors.New("a fact of another durable")
		}
		mu.Lock()
		defer mu.Unlock()
		if delivered = append(delivered, kept.ID); len(delivered) == 1 {
			return Result{}, errors.New("fail the first delivery, so the durable naks it")
		}
		return Result{}, nil
	}))
	assertAcknowledgedThrough(t, stream, name, sent)
	mu.Lock()
	got := slices.Clone(delivered)
	mu.Unlock()
	if len(got) < 2 || slices.ContainsFunc(got, func(id string) bool { return id != notice.id }) {
		t.Fatalf("the handler was given the notice under the ids %q, want it naked and then applied, each delivery under the id %s", got, notice.id)
	}
	if lines := refusals(); lines != "" {
		t.Fatalf("the daemon's connection was refused a permission under the auth service's daemon grant:\n%s", lines)
	}
	if !scoped {
		return
	}
	const other = "PRIV"
	for _, durable := range []string{keptConsumerName(other), name} {
		asked := daemonGrantCreate(durable, keptNoticeFilter(other))
		create, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := restarted.CreateOrUpdateConsumer(create, notificationStream, jetstream.ConsumerConfig{
			Durable: durable, FilterSubject: keptNoticeFilter(other), AckPolicy: jetstream.AckExplicitPolicy})
		cancel()
		if err == nil {
			t.Fatalf("the scoped grant let the daemon of %s make %s on another project's notices, %s", spec.Project, durable, keptNoticeFilter(other))
		}
		testwait.Eventually(t, "the hub refusing "+asked, func() bool { return strings.Contains(refusals(), asked) })
	}
	if _, err := stream.Consumer(ctx, keptConsumerName(other)); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("reading %s after its refused create = %v, want no such consumer", keptConsumerName(other), err)
	}
	if kept, err := stream.Consumer(ctx, name); err != nil || kept.CachedInfo().Config.FilterSubject != keptNoticeFilter(spec.Project) {
		t.Errorf("%s after the refused change of its filter: %v, want it still on %s", name, err, keptNoticeFilter(spec.Project))
	}
}

func daemonGrantCreate(durable, filter string) string {
	return "$JS.API.CONSUMER.CREATE." + notificationStream + "." + durable + "." + filter
}

// The failure sweep reads the kept durable as it reads the other three: a stored notice whose
// handling fails, and whose durable is then made again at the next message, is never delivered
// again, and the sweep gives it up at its second pass that finds it below the durable's ack floor,
// because its consumer moved past it.
func TestTheSweepGivesUpAFailingStoredNoticeItsDurableWasMadeAgainPast(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	clock := newSweepClock()
	notice := expiredKeptNotice()
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock, spec.Project = clock, keptNoticeProject(t, notice)
	name := keptConsumerName(spec.Project)
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stop := runConsumers(t, consumers, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		return Result{}, errors.New("the stored notice cannot be applied")
	}))
	failing := publishKeptNotice(t, js, notice.subject, notice.id, []byte(notice.body))
	waitOpenFailures(t, pool, name, failing.Sequence)
	stop()

	config := consumerInfo(t, stream, name).Config
	if err := stream.DeleteConsumer(context.Background(), name); err != nil {
		t.Fatalf("delete %s: %v", name, err)
	}
	config.DeliverPolicy = jetstream.DeliverNewPolicy
	if _, err := stream.CreateConsumer(context.Background(), config); err != nil {
		t.Fatalf("make %s again at the next message: %v", name, err)
	}
	waitAckFloor(t, stream, name, failing.Sequence)

	sweep := consumers.failureSweep()
	clock.step()
	sweep.pass(context.Background())
	if f, _ := intakeRecordOf(t, pool, name, failing.Sequence); f.GivenUp() {
		t.Fatalf("the record of the stored notice = %+v after the first pass that found it below the floor, want it open", f)
	}
	clock.step()
	sweep.pass(context.Background())
	if given, _ := intakeRecordOf(t, pool, name, failing.Sequence); given.GiveUpReason != record.GiveUpConsumerMovedPast {
		t.Fatalf("the record of the stored notice = %+v after the second pass, want it given up because its durable moved past it", given)
	}
}
