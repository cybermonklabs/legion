package intake

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestEachDaemonReadsOnlyItsOwnProjectsKeptNotices publishes the subjects and bodies internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (keptNoticeCases, os.ReadFile, ../../../contracts/fixtures/role-notices)
//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestTheKeptDurableRunsUnderTheAuthServicesDaemonGrant publishes one of those notices (keptNoticeCases)
//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestTheSweepGivesUpAFailingStoredNoticeItsDurableWasMadeAgainPast publishes one of those notices (keptNoticeCases)

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// keptNoticeFixture is the producer-written fixture of the notices Envoy stores for a project's
// daemon, which envoy's internal/bus TestWriteTheKeptDaemonNoticeFixture writes from
// bus.KeptDaemonSubject and bus.KeptDaemonNotice.
const keptNoticeFixture = "../../../contracts/fixtures/role-notices/daemon.json"

// keptNoticeCase is one notice of keptNoticeFixture: the subject Envoy stores it on, the complete
// id its Nats-Msg-Id header carries, and its body as the producer encoded it. Facts names the
// controlled facts a recovered notice stands for, "" for the others.
type keptNoticeCase struct {
	Name      string `json:"name"`
	Facts     string `json:"facts"`
	Subject   string `json:"subject"`
	NatsMsgID string `json:"nats_msg_id"`
	Body      string `json:"body"`
}

// keptNoticeCases is every notice of keptNoticeFixture, in its order.
func keptNoticeCases(t *testing.T) []keptNoticeCase {
	t.Helper()
	raw, err := os.ReadFile(keptNoticeFixture)
	if err != nil {
		t.Fatalf("read %s: %v", keptNoticeFixture, err)
	}
	var fixture struct {
		Cases []keptNoticeCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", keptNoticeFixture, err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatalf("%s holds no notice", keptNoticeFixture)
	}
	return fixture.Cases
}

// keptNoticeNamed is the notice of keptNoticeFixture named name.
func keptNoticeNamed(t *testing.T, name string) keptNoticeCase {
	t.Helper()
	for _, c := range keptNoticeCases(t) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("%s holds no notice named %q", keptNoticeFixture, name)
	return keptNoticeCase{}
}

// keptNoticeProject is the project token c's subject names, the token after keptNoticePrefix.
func keptNoticeProject(t *testing.T, c keptNoticeCase) string {
	t.Helper()
	project, _, ok := strings.Cut(strings.TrimPrefix(c.Subject, keptNoticePrefix), ".")
	if !ok || !strings.HasPrefix(c.Subject, keptNoticePrefix) {
		t.Fatalf("the fixture's subject %q is no stored notice to a project's daemon", c.Subject)
	}
	return project
}

// keptNoticeOn is c's subject with its project token replaced by project, for a row whose daemon
// is of another project than the fixture's: the role and the body stay the producer's.
func keptNoticeOn(t *testing.T, c keptNoticeCase, project string) string {
	t.Helper()
	return keptNoticePrefix + project + strings.TrimPrefix(c.Subject, keptNoticePrefix+keptNoticeProject(t, c))
}

// publishKeptNotice publishes body on subject with id as its Nats-Msg-Id header, as Envoy stores a
// notice, and returns the stream's acknowledgement. The publish waits as publish's does, until the
// row's hang guards end (testwait.Remaining).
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

// keptNoticeRecorder is a handler that records each stored notice it is given, and applies every
// fact.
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

// Two projects' daemons on one hub each read their own project's stored notices and no other's:
// every notice of the producer-written fixture is published, of the projects INFRA and PRIV it
// names, and each daemon's kept durable, filtered as OpenConsumers configures it, counts and
// applies exactly the notices on its own project's subjects, each under its complete id and with
// its body as the producer wrote it. The stream keeps one copy of a notice published again under
// the same id within its duplicate window, so each daemon is counted the distinct ids of its
// project. The grant would let either daemon read both projects' notices (natsgrant.Daemon); the
// filter is what keeps them apart.
func TestEachDaemonReadsOnlyItsOwnProjectsKeptNotices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	js, stream := testJetStream(t)
	cases := keptNoticeCases(t)
	bodies := map[string]listenerwire.RoleLaneException{}
	stored := map[string][]string{}
	var projects []string
	for _, c := range cases {
		project := keptNoticeProject(t, c)
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
		var body listenerwire.RoleLaneException
		if err := json.Unmarshal([]byte(c.Body), &body); err != nil {
			t.Fatalf("decode the body of %s: %v", c.Name, err)
		}
		if _, seen := bodies[c.NatsMsgID]; !seen {
			stored[project] = append(stored[project], c.NatsMsgID)
		}
		bodies[c.NatsMsgID] = body
	}
	if len(projects) != 2 {
		t.Fatalf("the fixture names the projects %q, want two that share the hub", projects)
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
		ack := publishKeptNotice(t, js, c.Subject, c.NatsMsgID, []byte(c.Body))
		if !ack.Duplicate {
			daemons[keptNoticeProject(t, c)].last = ack.Sequence
		}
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
				t.Errorf("%s's daemon read the notice %s as %+v, want its body as the producer wrote it, %+v", project, notice.ID, notice.Exception, bodies[notice.ID])
			}
		}
		if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(stored[project]))) {
			t.Errorf("%s's daemon applied the notices %q, want its own project's alone, %q", project, got, stored[project])
		}
	}
}

// The kept durable runs under the grant the real NATS auth service answers a daemon with
// (natsgrant.Daemon), on a connection natsauth.ConnectService makes with the daemon's service
// token:
//
//   - OpenConsumers creates it, filtered to its project's notices and acknowledged one by one, and
//     the stored notice published to it waits there, Lag reading it with its time.
//   - A second OpenConsumers on a new connection, a restarted daemon, keeps it and its position: the
//     notice still waits.
//   - Run, with a handler that fails its first call, naks the notice, is delivered it again under
//     the same complete id and applies it, and the durable's acknowledgement floor reaches it.
//
// Nothing is refused but each start's delete of the consumer its earlier releases made: no
// "NATS refused the daemon a permission" line in the daemon's log, and no "Publish Violation" or
// "Subscription Violation" in the hub's.
func TestTheKeptDurableRunsUnderTheAuthServicesDaemonGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	notice := keptNoticeNamed(t, "lost-read-state-unknown")
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	// Lag's reads are bounded on the spec's clock (consumerLagBound, consumerOldestBound): the test's
	// clock never moves, so no bound passes, whatever the load beside the test.
	spec.Clock = clocktest.New(time.Now())
	spec.Project = keptNoticeProject(t, notice)
	name := keptConsumerName(spec.Project)
	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, readDaemonGrantToken)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	file := daemonGrantTokenFile(t)
	pool := migratedPool(t)
	refusals := func() string { return daemonGrantRefusals(logs, hub, spec.Project) }
	connect := func(which string) jetstream.JetStream {
		t.Helper()
		conn, err := natsauth.ConnectService([]string{hub.URL()}, file, natsauth.ServiceTokenFileKey, t.Name()+" "+which,
			nats.Timeout(10*time.Second), natsauth.LogEvents(spec.Logger), natsauth.ReconnectForever())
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
	sent := publishKeptNotice(t, admin, notice.Subject, notice.NatsMsgID, []byte(notice.Body))
	awaitWaiting(t, stream, name, 1)
	first.Conn().Close()

	consumers, err := OpenConsumers(ctx, connect("restarted"), testpg.ForProject(pool), spec)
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
	if len(got) < 2 || slices.ContainsFunc(got, func(id string) bool { return id != notice.NatsMsgID }) {
		t.Fatalf("the handler was given the notice under the ids %q, want it naked and then applied, each delivery under the complete id %s", got, notice.NatsMsgID)
	}
	if lines := refusals(); lines != "" {
		t.Fatalf("the daemon's connection was refused a permission under the auth service's daemon grant:\n%s", lines)
	}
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
	notice := keptNoticeNamed(t, "expired")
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
	failing := publishKeptNotice(t, js, notice.Subject, notice.NatsMsgID, []byte(notice.Body))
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
