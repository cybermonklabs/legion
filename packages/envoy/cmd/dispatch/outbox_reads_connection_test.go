package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const readsRole, readsHolder = "outbox-reads", "ses_outbox_reads"

type outboxReadsPair struct {
	server        *testnats.Granted
	admin         *natsgo.Conn
	envoy         *busEnvoy
	database      *store.Store
	broker        *events.Broker
	outbox        *testnats.Proxy
	shared        *testnats.Proxy
	sharedClient  *envoybustest.Client
	first, second *startupState
}

func startOutboxReadsPair(t *testing.T, machine string) *outboxReadsPair {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.FamilyDeny(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch))})
	envoybustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := envoybustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	pair := &outboxReadsPair{
		server: server, admin: admin, envoy: serveBusEnvoy(t, server.AdminURL), database: storetest.Open(t), broker: events.NewBroker(),
		outbox: testnats.StartProxy(t, server.URL()), shared: testnats.StartProxy(t, server.URL()),
	}
	seedIssues(t, pair.database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+readsRole+`', '{"kind":"user","id":"alice"}', 'U')`,
	)

	path := dialOutboxAs(t, pair.outbox.URL(), seed, machine, envoybustest.WithPublishAcknowledgementClock(answeredAcknowledgements{}))
	awaitReplyPath(t, path, "the first process's reply path confirmed", confirmedAndOpen)
	pair.sharedClient = sharedClientAs(t, pair.shared.URL(), seed)
	withBackground := func(process *startupState) {
		process.background = registeredBackground(t, process.database, process.broker)
	}
	pair.first = runOutboxOn(t, path, pair.sharedClient, pair.database, pair.broker, 200, rolesOf(t, pair.envoy), withBackground)
	awaitPublishing(t, "the first process taking the publisher hold", pair.first)

	standby := dialOutboxAs(t, server.URL(), seed, machine)
	awaitReplyPath(t, standby, "the second process's reply path confirmed", confirmedAndOpen)
	pair.second = runOutboxOn(t, standby, sharedClientAs(t, server.URL(), seed), storetest.SecondProcess(t, pair.database), events.NewBroker(), 200, rolesOf(t, pair.envoy), withBackground)
	return pair
}

func awaitPublishing(t *testing.T, what string, process *startupState) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		publishing := process.outboxPublisher.Publishing()
		return publishing, publishing
	})
}

func (p *outboxReadsPair) write(t *testing.T, label string) model.Event {
	t.Helper()
	written := []model.Event{{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: label}}}}
	appendEvents(t, p.database, p.broker, written)
	return written[0]
}

func (p *outboxReadsPair) withholdRead(t *testing.T, named string) *testnats.Withheld {
	t.Helper()
	read := p.outbox.Withhold("$JS.API.STREAM.MSG.GET."+testnatsstream.NotificationsStream, named)
	t.Cleanup(read.Drop)
	return read
}

func (p *outboxReadsPair) awaitPublished(t *testing.T, written ...model.Event) {
	t.Helper()
	testwait.Until(t, "the events published", func() ([]int64, bool) {
		published := publishedOf(t, p.database, written)
		return published, len(published) == len(written)
	})
}

func (p *outboxReadsPair) requireSent(t *testing.T, when string, written ...model.Event) {
	t.Helper()
	want, sent := make([]string, len(written)), []string{}
	for i, event := range written {
		want[i] = fmt.Sprint(event.ID)
	}
	for _, item := range p.envoy.Forwards(readsRole) {
		sent = append(sent, item.SourceEventID)
	}
	if !slices.Equal(sent, want) {
		t.Fatalf("%s, role %s was sent events %v, want each once in order %v", when, readsRole, sent, want)
	}
}

func TestTheOutboxReadsExpiriesOnItsOwnConnectionWhileDispatchsSharedConnectionIsCut(t *testing.T) {
	t.Parallel()
	const machine = "outbox-reads-shared-cut"
	pair := startOutboxReadsPair(t, machine)
	stored := pair.write(t, "first")
	pair.awaitPublished(t, stored)
	pair.shared.Cut()
	testwait.Until(t, "Dispatch's shared client reporting itself disconnected", func() (bool, bool) {
		connected := pair.sharedClient.Connected()
		return connected, !connected
	})
	before := len(pair.outbox.Traffic().APIRequests)
	pair.envoy.noticeThatNobodyTook(t, readsRole, pair.envoy.Forwards(readsRole)[0])
	next := pair.write(t, "after the notice")
	testwait.Until(t, "the end of the message that nobody took recorded", func() (int, bool) {
		var ends int
		if err := pair.database.Pool.QueryRow(t.Context(),
			`select count(*) from outbox_role_copy_expiries where event_id = $1 and role = $2`, stored.ID, readsRole).Scan(&ends); err != nil {
			t.Fatalf("read the expiries of event %d: %v", stored.ID, err)
		}
		return ends, ends == 1
	})
	pair.awaitPublished(t, next)
	pair.requireSent(t, "once the next event is published", stored, next)
	inbox := natsgrant.DispatchOutboxInbox(machine)
	if !slices.ContainsFunc(pair.outbox.Traffic().APIRequests[before:], func(request testnats.APIRequest) bool {
		return request.Get != nil && strings.HasPrefix(request.Get.NextBySubject, envoybustest.KeptExpiredSubjectPrefix) && strings.HasPrefix(request.Reply, inbox+".")
	}) {
		t.Fatalf("the outbox's connection sent no read of the notices that is answered under %s", inbox)
	}
	if pair.sharedClient.Connected() {
		t.Fatal("control: Dispatch's shared client is connected again, want it cut until the events are sent and the end is recorded")
	}
	if first, second := pair.first.outboxPublisher.Publishing(), pair.second.outboxPublisher.Publishing(); !first || second {
		t.Fatalf("publishing: the process whose shared connection is cut %t, the standby %t; want the first alone", first, second)
	}
}

func TestAProcessWhoseOutboxConnectionFailsInAPassGivesThePublisherToTheOther(t *testing.T) {
	t.Parallel()
	for _, loss := range []struct {
		name string
		of   func(*testnats.Proxy)
	}{
		{name: "cut", of: (*testnats.Proxy).Cut},
		{name: "silent", of: (*testnats.Proxy).Freeze},
	} {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			pair := startOutboxReadsPair(t, "outbox-reads-expiry")
			t.Cleanup(pair.outbox.Restore)
			pair.envoy.Set(envoytest.Live(readsHolder, "holder"))
			pair.envoy.Hold(readsRole, readsHolder)
			read := pair.withholdRead(t, envoybustest.KeptExpiredSubjectPrefix)
			interrupted := pair.write(t, "first")
			testwait.Receive(t, "a read of the expiry pass held on the outbox's connection", read.Held())
			loss.of(pair.outbox)

			awaitPublishing(t, "the standby taking the publisher hold", pair.second)
			if first, connected := pair.first.outboxPublisher.Publishing(), pair.sharedClient.Connected(); first || !connected {
				t.Fatalf("after the take-over the first process publishes %t and its shared client is connected %t, want it to publish nothing with that client connected", first, connected)
			}
			next := pair.write(t, "next")
			pair.awaitPublished(t, interrupted, next)
			pair.requireSent(t, "after the take-over", interrupted, next)
			requireStoredOnceInOrder(t, pair.server.AdminURL, "T-1", []model.Event{interrupted, next})
		})
	}
}
