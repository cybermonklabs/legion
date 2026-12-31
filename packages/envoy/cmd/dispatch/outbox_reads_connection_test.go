package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

const readsRole, readsHolder, readsHost = "outbox-reads", "ses_outbox_reads", "outbox-reads-host"

type outboxReadsPair struct {
	server        *testnats.Granted
	admin         *natsgo.Conn
	database      *store.Store
	broker        *events.Broker
	outbox        *testnats.Proxy
	shared        *testnats.Proxy
	sharedClient  *bus.Client
	first, second *startupState
}

func startOutboxReadsPair(t *testing.T, machine string, gated bool) *outboxReadsPair {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.FamilyDeny(natsgrant.Dispatch(machine), natsgrant.FamilyGrantListener))})
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := bustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	if gated {
		allowAtomicPublish(t, admin)
	}
	seedRoleHolder(t, admin, "ses_another_holder", readsHost, "another-role")
	pair := &outboxReadsPair{
		server: server, admin: admin, database: storetest.Open(t), broker: events.NewBroker(),
		outbox: testnats.StartProxy(t, server.URL()), shared: testnats.StartProxy(t, server.URL()),
	}
	seedIssues(t, pair.database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('T-1', 'TT', 1, 'Routed issue', 'role:`+readsRole+`', '{"kind":"user","id":"alice"}', 'U')`,
	)

	run := func(path *bus.ReplyPath, shared *bus.Client, database *store.Store, broker *events.Broker) *startupState {
		if gated {
			return runGuardedOutboxOn(t, path, shared, database, broker, 200, server.URL(), seed)
		}
		return runOutboxOn(t, path, shared, database, broker, 200)
	}
	path := dialOutboxAs(t, pair.outbox.URL(), seed, machine, bus.WithPublishAcknowledgementClock(answeredAcknowledgements{}))
	awaitReplyPath(t, path, "the first process's reply path confirmed", confirmedAndOpen)
	pair.sharedClient = sharedClientAs(t, pair.shared.URL(), seed)
	pair.first = run(path, pair.sharedClient, pair.database, pair.broker)
	awaitPublishing(t, "the first process taking the publisher hold", pair.first)

	standby := dialOutboxAs(t, server.URL(), seed, machine)
	awaitReplyPath(t, standby, "the second process's reply path confirmed", confirmedAndOpen)
	pair.second = run(standby, sharedClientAs(t, server.URL(), seed), storetest.SecondProcess(t, pair.database), events.NewBroker())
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
		Payload: model.Message{ID: "T-1-" + label, IssueKey: new("T-1"), Body: label}}}
	appendEvents(t, p.database, p.broker, written)
	return written[0]
}

func (p *outboxReadsPair) claimUnderAHeldKeep(t *testing.T) (model.Event, *testnats.Withheld) {
	t.Helper()
	keep := p.outbox.Withhold(bus.KeptRoleSubject(readsRole), "")
	t.Cleanup(keep.Drop)
	kept := p.write(t, "first")
	testwait.Receive(t, "the event's keep for the unclaimed role held on its way to the stream", keep.Held())
	seedRoleHolder(t, p.admin, readsHolder, readsHost, readsRole)
	return kept, keep
}

func (p *outboxReadsPair) withholdRead(t *testing.T, named string) *testnats.Withheld {
	t.Helper()
	read := p.outbox.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, named)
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

func (p *outboxReadsPair) requireHolderSent(t *testing.T, when string, written ...model.Event) {
	t.Helper()
	want := make([]string, len(written))
	for i, event := range written {
		want[i] = fmt.Sprint(event.ID)
	}
	if sent := streamBySubject(t, p.server.AdminURL)[contracts.LegacyAgentSubject(readsHolder)]; !slices.Equal(sent, want) {
		t.Fatalf("%s, role %s's holder was sent events %v, want each once in order %v", when, readsRole, sent, want)
	}
}

func TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut(t *testing.T) {
	t.Parallel()
	pair := startOutboxReadsPair(t, "outbox-reads-shared-cut", true)
	kept, keep := pair.claimUnderAHeldKeep(t)
	pair.shared.Cut()
	testwait.Until(t, "Dispatch's shared client reporting itself disconnected", func() (bool, bool) {
		connected := pair.sharedClient.Connected()
		return connected, !connected
	})
	keep.Release()

	pair.awaitPublished(t, kept)
	pair.requireHolderSent(t, "once the kept event is published", kept)
	next := pair.write(t, "next")
	pair.awaitPublished(t, next)
	pair.requireHolderSent(t, "once the next event is published", kept, next)
	if pair.sharedClient.Connected() {
		t.Fatal("control: Dispatch's shared client is connected again, want it cut until both events are sent")
	}
	if first, second := pair.first.outboxPublisher.Publishing(), pair.second.outboxPublisher.Publishing(); !first || second {
		t.Fatalf("publishing: the process whose shared connection is cut %t, the standby %t; want the first alone", first, second)
	}
}

func TestAProcessWhoseOutboxConnectionFailsInAPassGivesThePublisherToTheOther(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name, machine string
		enter         func(t *testing.T, pair *outboxReadsPair) (model.Event, *testnats.Withheld)
	}{
		{
			name: "a keep's handover", machine: "outbox-reads-handover",
			enter: func(t *testing.T, pair *outboxReadsPair) (model.Event, *testnats.Withheld) {
				t.Helper()
				kept, keep := pair.claimUnderAHeldKeep(t)
				read := pair.withholdRead(t, bus.KeptRoleSubject(readsRole))
				keep.Release()
				return kept, read
			},
		},
		{
			name: "the expiry pass", machine: "outbox-reads-expiry",
			enter: func(t *testing.T, pair *outboxReadsPair) (model.Event, *testnats.Withheld) {
				t.Helper()
				seedRoleHolder(t, pair.admin, readsHolder, readsHost, readsRole)
				read := pair.withholdRead(t, bus.KeptExpiredSubjectPrefix)
				return pair.write(t, "first"), read
			},
		},
	} {
		for _, loss := range []struct {
			name string
			of   func(*testnats.Proxy)
		}{
			{name: "cut", of: (*testnats.Proxy).Cut},
			{name: "silent", of: (*testnats.Proxy).Freeze},
		} {
			t.Run(pass.name+", "+loss.name, func(t *testing.T) {
				t.Parallel()
				pair := startOutboxReadsPair(t, pass.machine, true)
				t.Cleanup(pair.outbox.Restore)
				interrupted, read := pass.enter(t, pair)
				testwait.Receive(t, "a read of "+pass.name+" held on the outbox's connection", read.Held())
				loss.of(pair.outbox)

				awaitPublishing(t, "the standby taking the publisher hold", pair.second)
				if first, connected := pair.first.outboxPublisher.Publishing(), pair.sharedClient.Connected(); first || !connected {
					t.Fatalf("after the take-over the first process publishes %t and its shared client is connected %t, want it to publish nothing with that client connected", first, connected)
				}
				next := pair.write(t, "next")
				pair.awaitPublished(t, interrupted, next)
				pair.requireHolderSent(t, "after the take-over", interrupted, next)
				requireStoredOnceInOrder(t, pair.server.AdminURL, "T-1", []model.Event{interrupted, next})
			})
		}
	}
}

const gatedCopyHandOverBound = 10 * time.Second

func TestAGatedCopyWhoseCommitIsCutReachesItsHolderOnceInOrder(t *testing.T) {
	t.Parallel()
	for _, loss := range []struct {
		name, machine string
		handOver      bool
	}{
		{name: "a blip the connection comes back from", machine: "outbox-reads-commit-blip"},
		{name: "a cut that lasts", machine: "outbox-reads-commit-cut", handOver: true},
	} {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			pair := startOutboxReadsPair(t, loss.machine, true)
			t.Cleanup(pair.outbox.Restore)
			seedRoleHolder(t, pair.admin, readsHolder, readsHost, readsRole)
			commit := pair.outbox.Withhold(contracts.LegacyAgentSubject(readsHolder), "")
			t.Cleanup(commit.Drop)
			interrupted := pair.write(t, "first")
			testwait.Receive(t, "the gated copy's commit held on the outbox's connection", commit.Held())
			cut := time.Now()
			pair.outbox.Cut()
			commit.Drop()
			if loss.handOver {
				awaitPublishing(t, "the standby taking the publisher hold", pair.second)
				if took := time.Since(cut); took > gatedCopyHandOverBound {
					t.Errorf("the standby took the publisher hold %s after the cut in the gated copy's commit, past the %s bound", took, gatedCopyHandOverBound)
				}
			} else {
				pair.outbox.Restore()
			}
			next := pair.write(t, "next")
			pair.awaitPublished(t, interrupted, next)
			pair.requireHolderSent(t, "after "+loss.name, interrupted, next)
			requireStoredOnceInOrder(t, pair.server.AdminURL, "T-1", []model.Event{interrupted, next})
			if first, second := pair.first.outboxPublisher.Publishing(), pair.second.outboxPublisher.Publishing(); first == loss.handOver || second != loss.handOver {
				t.Fatalf("publishing: the process whose commit was cut %t, the standby %t; want the standby alone %t", first, second, loss.handOver)
			}
		})
	}
}

func (p *outboxReadsPair) feedAnHourFromItsRetry(t *testing.T) []model.Event {
	t.Helper()
	written := []model.Event{{ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{Project: "TT", Text: "a feed waiting for its controller"}}}
	appendEvents(t, p.database, p.broker, written)
	testwait.Until(t, "the feed of an unclaimed controller role waiting for a retry", func() (bool, bool) {
		var waiting bool
		if err := p.database.Pool.QueryRow(t.Context(),
			`select published_at is null and next_attempt_at is not null from events where id = $1`, written[0].ID).Scan(&waiting); err != nil {
			t.Fatalf("read the pending feed: %v", err)
		}
		return waiting, waiting
	})
	if _, err := p.database.Pool.Exec(t.Context(),
		`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, written[0].ID); err != nil {
		t.Fatalf("move the feed's retry an hour away: %v", err)
	}
	return written
}

func TestAControllersClaimWakesItsPendingFeedOnDispatchsOwnWiring(t *testing.T) {
	t.Parallel()
	pair := startOutboxReadsPair(t, "outbox-reads-claim-watch", false)
	written := pair.feedAnHourFromItsRetry(t)
	seedRoleHolder(t, pair.admin, readsHolder, readsHost, "legion-tt-controller")
	pair.awaitPublished(t, written...)
}

func TestAControllersClaimWakesItsPendingFeedAfterDispatchsSharedConnectionIsReplaced(t *testing.T) {
	t.Parallel()
	pair := startOutboxReadsPair(t, "outbox-reads-claim-watch-replaced", false)
	written := pair.feedAnHourFromItsRetry(t)
	closed := pair.sharedClient.Connection()
	closed.Close()
	testwait.Until(t, "Dispatch's shared client serving on another connection", func() (bool, bool) {
		now := pair.sharedClient.Connection()
		replaced := now != closed && now.IsConnected()
		return replaced, replaced
	})
	seedRoleHolder(t, pair.admin, readsHolder, readsHost, "legion-tt-controller")
	pair.awaitPublished(t, written...)
	if first, second := pair.first.outboxPublisher.Publishing(), pair.second.outboxPublisher.Publishing(); !first || second {
		t.Fatalf("publishing: the process whose shared connection was replaced %t, the standby %t; want the first alone, in the same turn", first, second)
	}
}
