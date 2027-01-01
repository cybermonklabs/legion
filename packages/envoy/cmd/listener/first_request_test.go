package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (tap *pullTap) requestsSince(t *testing.T) []*natsgo.Msg {
	t.Helper()
	if err := tap.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the tap: %v", err)
	}
	var requests []*natsgo.Msg
	for {
		waiting, _, err := tap.sub.Pending()
		if err != nil {
			t.Fatalf("count the requests the tap holds: %v", err)
		}
		if waiting == 0 {
			return requests
		}
		requests = append(requests, tap.next(t, "a request the tap holds"))
	}
}

func batchesOf(t *testing.T, requests []*natsgo.Msg) []int {
	t.Helper()
	batches := make([]int, 0, len(requests))
	for _, request := range requests {
		batches = append(batches, batchOf(t, request))
	}
	return batches
}

func (tap *pullTap) requireBatches(t *testing.T, what string, want ...int) {
	t.Helper()
	if got := batchesOf(t, tap.requestsSince(t)); !slices.Equal(got, want) {
		t.Fatalf("%s: the relay's requests asked for %v messages, want %v", what, got, want)
	}
}

func (tap *pullTap) requireEachBatch(t *testing.T, what string, want int) {
	t.Helper()
	requests := tap.requestsSince(t)
	got := batchesOf(t, requests)
	if len(got) == 0 || slices.ContainsFunc(got, func(batch int) bool { return batch != want }) {
		t.Fatalf("%s: the relay's requests asked for %v messages, want %d in each", what, got, want)
	}
	pulls := map[string]bool{}
	for _, request := range requests {
		if pulls[request.Reply] {
			t.Fatalf("%s: a pull sent more than one of the relay's %d requests, want one from each pull", what, len(requests))
		}
		pulls[request.Reply] = true
	}
}

func batchOf(t *testing.T, request *natsgo.Msg) int {
	t.Helper()
	var body struct {
		Batch int `json:"batch"`
	}
	if err := json.Unmarshal(request.Data, &body); err != nil {
		t.Fatalf("decode the pull request on %s: %v", request.Subject, err)
	}
	return body.Batch
}

func (rig *relayRig) storeEvents(t *testing.T, sessionID string, n int) []contracts.Envelope {
	t.Helper()
	items := make([]contracts.Envelope, 0, n)
	for range n {
		item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		items = append(items, item)
	}
	return items
}

func leaveUnconfirmed(t *testing.T, consumers *bus.SessionConsumers, sessionID string, n int) {
	t.Helper()
	info, err := consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	ended, err := consumers.Pull(testwait.Context(t), sessionID, info.Name, nil, bus.PullRequeued(n))
	if err != nil {
		t.Fatalf("pull as a listener that ends: %v", err)
	}
	defer ended.Stop()
	for i := range n {
		if _, err := ended.Next(testwait.Context(t)); err != nil {
			t.Fatalf("the listener that ends takes message %d of %d: %v", i+1, n, err)
		}
	}
}

func (rig *relayRig) answerFirst(t *testing.T, standIn *sessionStandIn, sessionID string) {
	t.Helper()
	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	standIn.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, seq)
}

func (rig *relayRig) requireProbeOf(t *testing.T, fake *clocktest.Fake, standIn *sessionStandIn, oldest contracts.Envelope) {
	t.Helper()
	fake.Set(expireReceiptWaitIntoPause(t, fake, relayPauseFirst))
	requireFrames(t, standIn.receive(t, 1), oldest)
}

func (rig *relayRig) requireNoRequestWaits(t *testing.T, sessionID string, unconfirmed int) {
	t.Helper()
	if info := rig.sessionConsumer(t, sessionID); info.NumWaiting != 0 || info.NumAckPending != unconfirmed {
		t.Fatalf("the consumer of %s holds %d requests and %d unconfirmed messages, want no request and %d", sessionID, info.NumWaiting, info.NumAckPending, unconfirmed)
	}
}

func TestARelayAsksForOneMessageOfASilentSessionAndLeavesNoRequestWaiting(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	sessionID := "ses_first_request_silent_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	unread := rig.storeEvents(t, sessionID, 5)
	made := rig.sessionConsumer(t, sessionID)
	tap := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))

	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 1), unread[0])
	rig.requireNoRequestWaits(t, sessionID, 1)
	rig.requireProbeOf(t, fake, standIn, unread[0])
	tap.requireBatches(t, "a silent session's first pull", 1)

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFrames(t, standIn.receive(t, 1), unread[0])
	rig.requireNoRequestWaits(t, sessionID, 1)
	rig.requireProbeOf(t, fake, standIn, unread[0])
	tap.requireEachBatch(t, "the pull after the restart, which put one message back", 1)
	requireSameConsumer(t, "the restart of a silent session's relay", made, rig.sessionConsumer(t, sessionID))
}

func TestARelayAsksForExactlyTheMessagesItsRestartPutBack(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	sessionID := "ses_first_request_put_back_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	const putBack = 20
	unread := rig.storeEvents(t, sessionID, putBack+5)
	leaveUnconfirmed(t, rig.consumers, sessionID, putBack)
	made := rig.sessionConsumer(t, sessionID)
	tap := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))

	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, putBack), unread[:putBack]...)
	rig.requireNoRequestWaits(t, sessionID, putBack)
	rig.requireProbeOf(t, fake, standIn, unread[0])
	tap.requireEachBatch(t, fmt.Sprintf("the pull after a restart that put %d messages back", putBack), putBack)
	requireSameConsumer(t, "the restart", made, rig.sessionConsumer(t, sessionID))
}

func TestARelayAsksForAFullBatchOnceItsSessionAnswers(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = time.Hour
	sessionID := "ses_first_request_answers_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	unread := rig.storeEvents(t, sessionID, 40)
	tap := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))

	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, len(unread)), unread...)
	rig.noneThroughMarker(t, standIn, sessionID)
	tap.requireBatches(t, "an awake session's pull", 1, bus.SessionConsumerMaxAckPending)
}

func TestARelayAsksForAFullBatchAfterAnyWordOfItsSession(t *testing.T) {
	t.Parallel()
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak} {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			rig.relays.receiptWait, rig.relays.nakDelay = time.Hour, relayNakDelayMax
			sessionID := "ses_first_request_word_" + id.New()
			standIn := startSessionStandIn(t, rig.url, sessionID, nil)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			unread := rig.storeEvents(t, sessionID, 2)
			tap := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))

			rig.relays.setOwned(endlessTerm())
			first := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{first}, unread[0])
			standIn.reply(first, word)
			requireFrames(t, standIn.receive(t, 1), unread[1])
			tap.requireBatches(t, "a pull whose first message the session answered "+word, 1, bus.SessionConsumerMaxAckPending)
		})
	}
}

func TestARelayAsksForTwiceAsManyWhileItSettlesEveryMessageItself(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = time.Hour
	rig.relays.privateWithheld = newPrivateWithheldCounter(metrics.New())
	sessionID := "ses_first_request_withheld_" + id.New()
	const othersForm = "notifications.dispatch.agent.PRIV.ses_first_request_other"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.>"))
	for range 1 + 2 + 3 {
		rig.storeEvent(t, othersForm)
	}
	shown := rig.storeEvents(t, sessionID, 1)[0]
	tap := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))

	rig.relays.setOwned(endlessTerm())
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, shown)
	standIn.reply(frame, bus.RelayReplyReceived)
	rig.noneThroughMarker(t, standIn, sessionID)
	tap.requireBatches(t, "a pull whose first six messages the listener settles", 1, 2, 4, bus.SessionConsumerMaxAckPending)
}

func TestAnIdleSessionsSmallRequestIsSentAgainAndBringsALaterMessage(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, []bus.ConnectOption{bus.WithPullExpires(time.Second)}), url, relayPauseFirst, relayPauseMax, nil)
	sessionID := "ses_first_request_idle_" + id.New()
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	tap := tapPullRequests(t, url, fixedConsumerName(t, sessionID))

	rig.relays.setOwned(endlessTerm())
	for _, what := range []string{"the first request", "the request after the first ran out"} {
		if batch := batchOf(t, tap.next(t, what)); batch != 1 {
			t.Fatalf("%s of an idle session's relay asked for %d messages, want 1", what, batch)
		}
	}
	later := rig.storeEvents(t, sessionID, 1)[0]
	requireFrames(t, standIn.receive(t, 1), later)
}

func TestAPullAfterALostConnectionStartsSmallThoughTheSessionAnsweredBefore(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, dial), url, relayPauseFirst, relayPauseMax, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	holdRouteBounds(rig.deps)
	sessionID := "ses_first_request_lost_" + id.New()
	standIn := startSessionStandIn(t, url, sessionID, answerReceived)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	tap := tapPullRequests(t, url, fixedConsumerName(t, sessionID))
	rig.relays.setOwned(endlessTerm())
	held := rig.storeEvents(t, sessionID, 1)[0]
	requireFrames(t, standIn.receive(t, 1), held)
	testwait.Until(t, "the relay's full request to wait at the server", func() (int, bool) {
		info := rig.sessionConsumer(t, sessionID)
		return info.NumWaiting, info.NumWaiting == 1
	})
	tap.requireBatches(t, "the pull the session answered", 1, bus.SessionConsumerMaxAckPending)

	standIn.silent.Store(true)
	cid, err := consumersClient.Connection().GetClientID()
	if err != nil {
		t.Fatalf("read the client id of the session-consumer connection: %v", err)
	}
	server.CloseConnection(t, cid)
	requireFrames(t, standIn.receive(t, 1), held)
	rig.storeEvents(t, sessionID, 3)
	rig.requireProbeOf(t, fake, standIn, held)
	tap.requireEachBatch(t, "the pull after the lost connection, which put one message back", 1)
}

func TestAWithheldAnswerFreesTheNextRequestAndIsNoAnswerOfTheSession(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, testEdgeGrant(t, metrics.New()))
	rig.relays.receiptWait = time.Hour
	sessionID := "ses_first_request_withheld_answer_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	unread := rig.storeEvents(t, sessionID, 4)
	tap := tapPullRequests(t, rig.url, fixedConsumerName(t, sessionID))

	rig.relays.setOwned(endlessTerm())
	first := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{first}, unread[0])
	withheld := natsgo.NewMsg(first.msg.Reply)
	withheld.Data = []byte(bus.RelayReplyDone)
	withheld.Header.Set(relayHeaderWithheld, "true")
	if err := standIn.conn.PublishMsg(withheld); err != nil {
		t.Fatalf("answer the first frame withheld: %v", err)
	}
	requireFrames(t, standIn.receive(t, 2), unread[1:3]...)
	tap.requireBatches(t, "a pull whose only answer was withheld", 1, 2)
}

// A role that a session claims straight from another gets the role messages its previous holder did
// not read. A role claimed after its holder gave it up, or after the reaper took it, has no takeover
// record. Of the messages stored on the former holder's own subject, its new holder then gets only
// those that a relay of the former holder reads. Until the former holder answers, that relay reads no
// further than the messages that its pull has asked for by then.
func TestARoleMessageBehindAnAnsweredOneReachesTheRolesNewHolder(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = time.Hour
	const role = "first-request-role"
	former, next := "ses_first_request_former_"+id.New(), "ses_first_request_next_"+id.New()
	standIn := startSessionStandIn(t, rig.url, former, nil)
	rig.subscribe(t, consumerRegistration(former, "epoch-1"))
	claimRoles(t, rig.harness.registry, former, role)
	unread := rig.storeEvents(t, former, 1)[0]
	toRole := listenerTestEnvelope(contracts.LegacyAgentSubject(former), "relay-test-"+id.New())
	toRole.Role = role
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(former), marshalListenerEnvelope(t, toRole)); err != nil {
		t.Fatalf("store the role message behind the unread one: %v", err)
	}
	rig.post(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, former, contracts.RoleTopicPrefix+role))
	claimRoles(t, rig.harness.registry, next, role)

	rig.relays.setOwned(endlessTerm())
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, unread)
	standIn.reply(frame, bus.RelayReplyDone)
	testwait.Until(t, "the role message to reach the lane of the role's new holder", func() (int, bool) {
		copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), toRole.EventID)
		return copies, copies == 1
	})
	rig.noneThroughMarker(t, standIn, former)
}
