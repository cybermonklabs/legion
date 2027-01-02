package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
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

const readsRole, readsHolder, readsHost = "outbox-reads", "ses_outbox_reads", "outbox-reads-host"

type outboxReadsPair struct {
	server        *testnats.Granted
	admin         *natsgo.Conn
	database      *store.Store
	broker        *events.Broker
	outbox        *testnats.Proxy
	shared        *testnats.Proxy
	sharedClient  *envoybustest.Client
	first, second *startupState
}

func startOutboxReadsPair(t *testing.T, machine string, gated bool) *outboxReadsPair {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.FamilyDeny(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch))})
	envoybustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := envoybustest.Fixture(testnats.Connect(t, server.AdminURL, natsgo.CustomInboxPrefix("_TEST_ADMIN")))
	t.Cleanup(admin.Close)
	if gated {
		takeNoAtomicBatches(t, admin)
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

	run := func(path *envoybustest.ReplyPath, shared *envoybustest.Client, database *store.Store, broker *events.Broker) *startupState {
		if gated {
			return runGuardedOutboxOn(t, path, shared, database, broker, 200, server.URL(), seed)
		}
		return runOutboxOn(t, path, shared, database, broker, 200)
	}
	path := dialOutboxAs(t, pair.outbox.URL(), seed, machine, envoybustest.WithPublishAcknowledgementClock(answeredAcknowledgements{}))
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
		Payload: model.MessageEventPayload{Message: model.Message{ID: "T-1-" + label, IssueKey: new("T-1"), Body: label}}}}
	appendEvents(t, p.database, p.broker, written)
	return written[0]
}

func (p *outboxReadsPair) claimUnderAHeldKeep(t *testing.T) (model.Event, *testnats.Withheld) {
	t.Helper()
	keep := p.outbox.Withhold(envoybustest.KeptRoleSubject(readsRole), "")
	t.Cleanup(keep.Drop)
	kept := p.write(t, "first")
	testwait.Receive(t, "the event's keep for the unclaimed role held on its way to the stream", keep.Held())
	seedRoleHolder(t, p.admin, readsHolder, readsHost, readsRole)
	return kept, keep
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

func (p *outboxReadsPair) noticeExpiries(t *testing.T, kept model.Event) (held, removed uint64) {
	t.Helper()
	js, err := p.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	lane, otherLane := envoybustest.KeptRoleSubject(readsRole), envoybustest.KeptRoleSubject("another-role")
	copied, err := js.GetLastMsg(testnatsstream.NotificationsStream, lane)
	if err != nil {
		t.Fatalf("read the copy the outbox kept on %s: %v", lane, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(copied.Data, &item); err != nil || item.SourceEventID != fmt.Sprint(kept.ID) {
		t.Fatalf("%s ends with %s (%v), want the outbox's copy of event %d", lane, copied.Data, err, kept.ID)
	}
	put := func(subject string, data []byte) uint64 {
		t.Helper()
		ack, err := js.Publish(subject, data)
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	put(otherLane, copied.Data)
	removed = put(lane, copied.Data)
	put(otherLane, copied.Data)
	if err := js.DeleteMsg(testnatsstream.NotificationsStream, removed); err != nil {
		t.Fatalf("remove the copy at %d: %v", removed, err)
	}
	for _, seq := range []uint64{removed, copied.Sequence} {
		notice, err := json.Marshal(envoybustest.KeptCopyExpiry{
			EventID: item.EventID, SourceEventID: item.SourceEventID, Role: readsRole, Attempt: 1, DedupeKey: item.DedupeKey,
			Sequence: seq, KeptAt: copied.Time.UnixMilli(), DroppedAt: copied.Time.Add(time.Hour).UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		put(envoybustest.KeptExpiredSubject(readsRole), notice)
	}
	return copied.Sequence, removed
}

func (p *outboxReadsPair) awaitExpiredCopies(t *testing.T, event model.Event) []int64 {
	t.Helper()
	return testwait.Until(t, "the expiry of the copy the stream still holds recorded", func() ([]int64, bool) {
		var sequences []int64
		if err := p.database.Pool.QueryRow(t.Context(),
			`select coalesce(array_agg(copy_sequence order by keep_attempt), '{}') from outbox_role_copy_expiries where event_id = $1 and role = $2`,
			event.ID, readsRole).Scan(&sequences); err != nil {
			t.Fatalf("read the expiries of event %d: %v", event.ID, err)
		}
		return sequences, len(sequences) > 0
	})
}

func TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut(t *testing.T) {
	t.Parallel()
	const machine = "outbox-reads-shared-cut"
	pair := startOutboxReadsPair(t, machine, true)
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

	inbox := natsgrant.DispatchOutboxInbox(machine)
	answers, err := pair.admin.SubscribeSync(inbox + ".>")
	if err != nil {
		t.Fatal(err)
	}
	if err := pair.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	before := len(pair.outbox.Traffic().APIRequests)
	held, removed := pair.noticeExpiries(t, kept)
	pair.write(t, "after the notices")
	if expired := pair.awaitExpiredCopies(t, kept); !slices.Equal(expired, []int64{int64(held)}) {
		t.Fatalf("event %d's expiries are recorded for the copies at %v, want the one the stream holds at %d and none for the one removed at %d", kept.ID, expired, held, removed)
	}
	asked := pair.outbox.Traffic().APIRequests[before:]
	for _, seq := range []uint64{held, removed} {
		if !slices.ContainsFunc(asked, func(request testnats.APIRequest) bool {
			return request.Get != nil && *request.Get == testnats.StoredMessageGet{Seq: seq} && strings.HasPrefix(request.Reply, inbox+".")
		}) {
			t.Fatalf("the outbox's connection sent no read of sequence %d alone that is answered under %s", seq, inbox)
		}
	}
	for listed := false; !listed; {
		msg, err := answers.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("no stream state that lists the copy removed at %d arrived under %s: %v", removed, inbox, err)
		}
		var info struct {
			State struct {
				Deleted []uint64 `json:"deleted"`
			} `json:"state"`
		}
		listed = json.Unmarshal(msg.Data, &info) == nil && slices.Contains(info.State.Deleted, removed)
	}
	if pair.sharedClient.Connected() {
		t.Fatal("control: Dispatch's shared client is connected again, want it cut until the events are sent and the expiry is recorded")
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
				read := pair.withholdRead(t, envoybustest.KeptRoleSubject(readsRole))
				keep.Release()
				return kept, read
			},
		},
		{
			name: "the expiry pass", machine: "outbox-reads-expiry",
			enter: func(t *testing.T, pair *outboxReadsPair) (model.Event, *testnats.Withheld) {
				t.Helper()
				seedRoleHolder(t, pair.admin, readsHolder, readsHost, readsRole)
				read := pair.withholdRead(t, envoybustest.KeptExpiredSubjectPrefix)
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
			`select published_at is null and next_attempt_at is not null from event_delivery where id = $1`, written[0].ID).Scan(&waiting); err != nil {
			t.Fatalf("read the pending feed: %v", err)
		}
		return waiting, waiting
	})
	if _, err := p.database.Pool.Exec(t.Context(),
		`update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1`, written[0].ID); err != nil {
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
