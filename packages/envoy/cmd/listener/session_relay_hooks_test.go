//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	natsgo "github.com/nats-io/nats.go"
)

func TestARestartWhoseSettleOutlivesItsCallBudgetStillPulls(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, hub.URL()), url, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	sessionID := "ses_restart_settle_budget_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	rowReads := "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + sessionID
	withheld := make(chan *testnats.Withheld, 1)
	var once sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		once.Do(func() { withheld <- hub.Withhold(rowReads, "") })
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })

	type restarted struct {
		pull    *bus.SessionPull
		outcome relayOutcome
	}
	done := make(chan restarted, 1)
	run := &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
	ctx := testwait.Context(t)
	go func() {
		_, pull, outcome := rig.relays.restart(ctx, run)
		if pull != nil || !testwait.PastGiveUp(ctx) {
			done <- restarted{pull: pull, outcome: outcome}
		}
	}()
	settle := testwait.Receive(t, "the restart's consumer read of "+sessionID, withheld)
	defer settle.Release()
	testwait.Receive(t, "the proxy to withhold the restart's settle read of the interest row of "+sessionID, settle.Held())
	fake.Advance(relayRestartCallBudget())
	got := testwait.Receive(t, "the restart of "+sessionID+" to return", done)
	if got.pull == nil {
		t.Fatalf("the restart whose settle read outlived its %s call budget started no pull (outcome %d), want it to pull the consumer it kept:\n%s", relayRestartCallBudget(), got.outcome, rig.harness.logs.String())
	}
	got.pull.Stop()
	if lines := linesIn(rig.harness.logs.String(), fenceReadFailureLine, map[string]any{"session_id": sessionID}); len(lines) != 1 {
		t.Fatalf("the listener logged %d lines of a settle left unjudged for %s, want 1: the budget did not end the settle's read, so the row tested nothing:\n%s", len(lines), sessionID, rig.harness.logs.String())
	}
}

// A restart whose settle reads the session's interest row as missing after the restart's write -
// deleted, or a newer row this build cannot decode - and then cannot read that row from the
// leaders, starts no pull and logs no line of a newer row: nothing judged the row, so the filter
// the restart wrote may be an older row's than one the bucket lost, and the relay retries. Pulling,
// the restart moved the consumer past every message of a topic only the lost row named. The
// boundary is the settle's sight of a missing row: a settle whose own read fails, having seen
// nothing, still pulls (TestARestartWhoseSettleOutlivesItsCallBudgetStillPulls).
//
// The listener's main connection goes through a proxy. At the restart's consumer read
// (SetInfoFault), which comes after its read of the session's stored topics, the row loses the
// session's row and has the proxy withhold the leader reads of it. The settle's own read after the
// write is a direct get, which reads a value that is no row of the session again from the leader
// (store.Registry.RefreshAt, bus.KeyValue.ReadStored). The undecodable case lets that read through,
// so the next leader read is the judgement of the missing row; the unread case withholds that
// read itself, after the direct get met the value it refused (store.ErrInterestRefusedUnread). Once
// a leader read is held, the row moves the relay's clock to the end of the restart's call budget,
// which ends the read.
func TestARestartWhoseSettleCannotJudgeTheRowItFoundGoneStartsNoPull(t *testing.T) {
	t.Parallel()
	undecodable := func(kv natsgo.KeyValue, sessionID string) error {
		_, err := kv.Put(sessionID, []byte("{no interest row"))
		return err
	}
	for _, loss := range []struct {
		name string
		lose func(kv natsgo.KeyValue, sessionID string) error
		own  int
	}{
		{"deleted", func(kv natsgo.KeyValue, sessionID string) error { return kv.Delete(sessionID) }, 0},
		{"undecodable", undecodable, 1},
		{"undecodable_unread", undecodable, 0},
	} {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			hub := testnats.StartProxy(t, url)
			rig := newRelayRigUnownedOn(t, relayRigClient(t, hub.URL()), url, relayPauseFirst, relayPauseMax)
			fake := clocktest.New(time.Unix(0, 0))
			rig.relays.clock = fake
			sessionID := "ses_restart_settle_unjudged_" + loss.name + "_" + id.New()
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.team.settleunjudged.all"))

			leaderReads := "$JS.API.STREAM.MSG.GET.KV_" + bus.InterestBucket
			withheld := make(chan *testnats.Withheld, 1)
			var once sync.Once
			rig.deps.consumers.consumers.SetInfoFault(func(string) error {
				once.Do(func() {
					if err := loss.lose(interestBucket(t, rig.sessionConsumerRig), sessionID); err != nil {
						t.Errorf("lose %s's interest row under the restart: %v", sessionID, err)
					}
					withheld <- hub.Withhold(leaderReads, sessionID)
				})
				return nil
			})
			t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })

			type restarted struct {
				pull    *bus.SessionPull
				outcome relayOutcome
			}
			done := make(chan restarted, 1)
			run := &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
			ctx := testwait.Context(t)
			go func() {
				_, pull, outcome := rig.relays.restart(ctx, run)
				done <- restarted{pull: pull, outcome: outcome}
			}()
			judged := testwait.Receive(t, "the restart's consumer read of "+sessionID, withheld)
			defer func() { judged.Release() }()
			for range loss.own {
				testwait.Receive(t, "the proxy to withhold the settle's own leader read of the interest row of "+sessionID, judged.Held())
				next := hub.Withhold(leaderReads, sessionID)
				judged.Release()
				judged = next
			}
			testwait.Receive(t, "the proxy to withhold the judgement's leader read of the interest row of "+sessionID, judged.Held())
			fake.Advance(relayRestartCallBudget())
			got := testwait.Receive(t, "the restart of "+sessionID+" to return", done)
			logs := rig.harness.logs.String()
			if got.pull != nil {
				got.pull.Stop()
				t.Fatalf("the restart whose settle found the row %s and could not read it from the leaders started a pull (outcome %d), want none:\n%s", loss.name, got.outcome, logs)
			}
			if got.outcome != relayRetry {
				t.Errorf("the restart whose settle found the row %s and could not read it from the leaders returned outcome %d, want relayRetry (%d)", loss.name, got.outcome, relayRetry)
			}
			if lines := linesIn(logs, fenceReadFailureLine, map[string]any{"session_id": sessionID}); len(lines) != 1 {
				t.Fatalf("the listener logged %d lines of a settle left unjudged for %s, want 1: the budget did not end the leader read, so the row tested nothing:\n%s", len(lines), sessionID, logs)
			}
			if lines := linesIn(logs, fenceExhaustionLine, map[string]any{"session_id": sessionID}); len(lines) != 0 {
				t.Errorf("the listener logged a filter left on an older interest row for %s, whose bucket holds no row it can read:\n%s", sessionID, logs)
			}
		})
	}
}

func TestReplacedRelayRecordsFirstHandlingForTheSameReceiver(t *testing.T) {
	testReplacedRelayReceipt(t, true, true)
}

func TestReplacedRelayRefusesFirstHandlingForADifferentReceiver(t *testing.T) {
	testReplacedRelayReceipt(t, false, true)
}

func TestReplacedRelayRefusesRetiredFirstHandlingAfterReplacementReplies(t *testing.T) {
	testReplacedRelayReceipt(t, true, false)
}

func testReplacedRelayReceipt(t *testing.T, sameReceiver, originalFirst bool) {
	t.Helper()
	t.Parallel()
	rig, _ := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	sessionID := "ses_replaced_receipt_" + id.New()
	const receiver = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e"
	const initialEpoch = receiver + ".09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	reconnectEpoch := receiver + ".4a9e7c2e-677f-4244-ac4d-077c607e7ecf"
	if !sameReceiver {
		reconnectEpoch = "receipt-v1-6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4e.4a9e7c2e-677f-4244-ac4d-077c607e7ecf"
	}
	const claimKey = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, initialEpoch))
	send := rig.storeEnrolledSend(t, sessionID, initialEpoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4e", contracts.LegacyAgentSubject(sessionID))
	rig.relays.setOwned(endlessTerm())
	original := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, send.item)
	if original.msg.Header.Get(relayHeaderFirstHandling) != initialEpoch {
		t.Fatal("the Send did not offer first handling for the original connection")
	}
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	var run *relayRun
	withHeldRelayFrame(t, rig, original, func(frame *relayFrame) { run = frame.run })

	restarting, release := make(chan struct{}), make(chan struct{})
	var held, released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		select {
		case <-run.done:
			held.Do(func() { close(restarting) })
			<-release
		default:
		}
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
	registered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, reconnectEpoch))))
		registered <- answer
	}()
	testwait.Receive(t, "the first consumer read after the original relay ended", restarting)

	if originalFirst {
		standIn.claim(original, claimKey)
	}
	wantProof := sameReceiver && originalFirst
	if wantProof {
		token := replyLastToken(original.proofSubject())
		at, event, err := rig.harness.client.DirectSendReceivedAt(testwait.Context(t), sessionID, send.message, 1, claimKey, token)
		if err != nil || at.IsZero() || event != send.item.EventID {
			t.Fatalf("first handling proof missing after the same receiver reconnected at sequence %d: event %q, error %v", send.seq, event, err)
		}
	}
	letGo()
	if answer := testwait.Receive(t, "the reconnected session's registration to be answered", registered); answer.Code != http.StatusOK {
		t.Fatalf("the reconnected session's registration: status %d: %s", answer.Code, answer.Body.String())
	}
	replacement := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{replacement}, send.item)
	if replacement.msg.Reply == original.msg.Reply {
		t.Fatal("the replacement run reused the original reply subject")
	}
	if !sameReceiver {
		if replacement.proofSubject() != "" {
			t.Fatal("the different receiver was offered a first-handling proof")
		}
		standIn.reply(replacement, relayFirstHandlingPrefix+claimKey)
	} else if !originalFirst {
		standIn.reply(replacement, bus.RelayReplyReceived)
		standIn.claim(original, claimKey)
	}
	standIn.reply(replacement, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, send.seq)
	if !wantProof {
		rig.requireNoRelayHandling(t, sessionID, original, send)
	}
}

func TestARelayWhosePullEndedThenRestartedHandsOverOnlyWhatTheNewPullHeld(t *testing.T) {
	t.Parallel()
	rig := newRelayRigReceipt(t, relayPauseFirst, relayPauseMax, 30*time.Second)
	sessionID := "ses_relay_restart_handover_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 5*time.Second), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullLost, func() bool {
		return len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID})) > 0
	})
	requireFrames(t, standIn.collect(t, 1, 30*time.Second), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.relays.clearOwned(nil)

	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	awaitLogLine(t, rig, whole)
	logs := rig.harness.logs.String()
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a hand-over of session %s, want exactly 1: the restart forgot the first pull's frame, so only the new pull is handed over:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 1 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 1:\n%v", sessionID, reports[0]["returned"], reports[0])
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the restart holds its calls to sessionConsumerCallTimeout (5 s) and the server holds the old pull request for the 30 s a pull request lasts, both across the row's waits, and the row must store its second message within 15 s of the registration.
func TestARelayWhosePullLostWhileItsConnectionWasDownLeavesNoMessageToTheAckWait(t *testing.T) {
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection through its proxy: %v", err)
	}
	t.Cleanup(client.Close)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, link.URL(), link.URL(), nil, dial), link.URL(), relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(func() {
		hub.Restore()
		link.Restore()
	})
	observer, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the row's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	direct := testnats.Connect(t, url)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the row's connection: %v", err)
	}
	sessionID := "ses_relay_pull_lost_down_" + id.New()
	waiting := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id == sessionID {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	rig.relays.setOwned(endlessTerm())
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	registered := time.Now()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)
	awaitAcked(t, observer, sessionID, firstSeq)
	kept, err := observer.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}

	rowReads := "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + sessionID
	reads := make(chan *natsgo.Subscription, 1)
	var faulted sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		faulted.Do(func() {
			sub, err := direct.SubscribeSync(rowReads)
			if err == nil {
				err = direct.Flush()
			}
			if err != nil {
				t.Errorf("watch the reads of the interest row of %s: %v", sessionID, err)
				sub = nil
			}
			hub.FreezeServerReplies()
			reads <- sub
		})
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })

	conn := consumersClient.Connection()
	onDisconnect := conn.DisconnectErrHandler()
	held := make(chan struct{})
	var heldOnce sync.Once
	letDisconnectGo := func() { heldOnce.Do(func() { close(held) }) }
	t.Cleanup(letDisconnectGo)
	conn.SetDisconnectErrHandler(func(nc *natsgo.Conn, err error) {
		<-held
		onDisconnect(nc, err)
	})
	pullSubject := "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + fixedConsumerName(t, sessionID)
	var inbox string
	for _, request := range link.Traffic().PullRequests {
		if request.Subject == pullSubject {
			inbox = request.Inbox
		}
	}
	if inbox == "" {
		t.Fatalf("the proxy of the session-consumer connection read no pull request on %s", pullSubject)
	}
	if listed := testnats.Subscriptions(t, direct, inbox); len(listed) != 1 {
		t.Fatalf("the server lists %v on the inbox %s of the relay's pull, want its one subscription on the session-consumer connection", listed, inbox)
	}
	reconnects := conn.Stats().Reconnects
	link.Cut()
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("have nats.go reconnect the session-consumer connection: %v", err)
	}
	waitFor(t, "the session-consumer connection's reconnect count to move while its proxy is cut", func() bool {
		return conn.Stats().Reconnects > reconnects
	})
	if conn.IsConnected() {
		t.Fatal("the session-consumer connection is connected while its proxy is cut")
	}
	letDisconnectGo()
	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullLost, func() bool {
		return len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID})) > 0
	})
	testwait.Receive(t, "the relay to enter its reconnect wait after relayNATS returned", waiting)
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while waiting for the session-consumer connection, want 0", held)
	}
	testnats.AwaitNoSubscription(t, direct, inbox)
	link.Restore()
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("have nats.go reconnect the session-consumer connection: %v", err)
	}

	var sub *natsgo.Subscription
	select {
	case sub = <-reads:
	case <-time.After(30 * time.Second):
		t.Fatalf("the restart of session %s did not read its consumer within 30s of the reconnect", sessionID)
	}
	if sub == nil {
		t.FailNow()
	}
	if _, err := sub.NextMsg(30 * time.Second); err != nil {
		t.Fatalf("the restart of session %s did not read its interest row after it read the consumer: %v", sessionID, err)
	}
	if took := time.Since(registered); took >= 15*time.Second {
		t.Fatalf("the row reached the store of the second message %s after the registration of session %s, at or past the 15 s heartbeat tick of its pull request: the server may have dropped that request during the cut, so this run cannot show the order it is about", took.Round(time.Millisecond), sessionID)
	}
	second := listenerTestEnvelope(agent, "relay-test-"+id.New())
	if _, err := js.Publish(agent, marshalListenerEnvelope(t, second), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store a message on %s: %v", agent, err)
	}
	waitFor(t, "the server to deliver the message on the old pull request or leave it for the next pull", func() bool {
		info, err := observer.Info(context.Background(), sessionID)
		return err == nil && (info.NumAckPending == 1 || (info.NumWaiting == 0 && info.NumPending == 1))
	})
	now, err := observer.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if !now.Created.Equal(kept.Created) {
		t.Fatalf("the consumer of %s was created at %v, after the one the row read before the cut (%v): the restart did not keep it, so the row did not force the order it is about", sessionID, now.Created, kept.Created)
	}
	hub.Restore()

	select {
	case frame := <-standIn.frames:
		requireFrames(t, []relayedFrame{frame}, second)
	case <-time.After(15 * time.Second):
		t.Fatalf("session %s was not sent the message stored after the restart read its consumer within 15s: the restart had it delivered into the lost pull it then stopped, so it waits out bus.SessionConsumerAckWait (%s)", sessionID, bus.SessionConsumerAckWait)
	}
}

// A relay whose frame publish failed on its connection (bus.ErrReconnecting or
// nats.ErrConnectionClosed) before it lost its session still keeps its pull and its frames
// (relayRun.lost) and hands them over once the session goes: one hand-over line naming every frame
// given back, the unanswered frame sent before the failure and the failed frame itself, which
// publishFrame put in run.outstanding before it published. The row holds the relay on the second
// message's publish through sessionRelays.publish while it takes the listener's main connection
// off NATS, then fails that publish with bus.ErrReconnecting. The restart after it reads the
// session's interests on the main connection that is down, a read that answers the loss at once,
// unsent, so the relay waits for that connection holding neither the session's lock nor its
// restart turn (relayReconnected) and starts no next pull before the row takes the session away.
// Once the relay waits so, the row takes the session away, and the hand-over gives both frames
// back on the live session-consumer connection, each naked once. A run that forgot its frames at
// the failed publish held nothing once the session went: it wrote no hand-over line, and both
// messages waited out bus.SessionConsumerAckWait (60 s).
func TestARelayWhoseFramePublishFailedOnItsConnectionBeforeItLostTheSessionStillSaysItsHandOver(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection through its proxy: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	t.Cleanup(hub.Restore)
	rig.relays.receiptWait = 10 * time.Minute
	sessionID := "ses_relay_fp_conn_handover_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	_, secondSeq := rig.storeEvent(t, agent)

	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	realPublish := rig.relays.delivery.consumers.Publish
	var published atomic.Int32
	rig.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
		if msg.Subject == bus.DeliverSubject(sessionID) && published.Add(1) == 2 {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return fmt.Errorf("bus: %w", bus.ErrReconnecting)
		}
		return realPublish(ctx, msg, bound)
	}

	waiting := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id == sessionID && strings.Contains(rig.harness.logs.String(), "session relay lost its NATS connection to read the session's interests") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	rig.relays.setOwned(endlessTerm())
	frames := standIn.collect(t, 1, 10*time.Second)
	requireFrames(t, frames, first)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	testwait.Receive(t, "the relay of session "+sessionID+" to reach its second frame's publish", reached)
	awaitAckState(t, rig.consumers, sessionID, 2, 0)

	hub.Cut()
	waitFor(t, "the listener's main connection to be down", func() bool { return !client.Connected() })
	letGo()

	const publishFailed = "session relay could not publish a frame; restarting at the ack floor"
	var failedLogs []map[string]any
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+publishFailed, func() bool {
		failedLogs = linesIn(rig.harness.logs.String(), publishFailed, map[string]any{"session_id": sessionID})
		return len(failedLogs) > 0
	})
	if failure, _ := failedLogs[0]["error"].(string); !strings.Contains(failure, bus.ErrReconnecting.Error()) {
		t.Fatalf("the frame publish of session %s failed with error %q, want %q:\n%v", sessionID, failure, bus.ErrReconnecting, failedLogs[0])
	}
	testwait.Receive(t, "the relay of session "+sessionID+" to wait for the main connection after its restart", waiting)
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while it waits for the main connection, want 0", held)
	}
	if client.Connected() {
		t.Fatal("the main connection is back while its proxy is cut, so a restart could have started the next pull")
	}

	rig.relays.clearOwned(nil)

	whole, failed := relayHandOverLines(relayCancelTermEnded)
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the relay of session "+sessionID+" to log "+whole, func() bool {
		return strings.Contains(rig.harness.logs.String(), whole)
	})
	logs := rig.harness.logs.String()
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			t.Fatalf("the run of session %s wrote the failed hand-over line, want the whole one:\n%v", sessionID, record)
		}
	}
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a whole hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 2 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 2 (the unanswered frame and the frame whose publish failed):\n%v", sessionID, reports[0]["returned"], reports[0])
	}
	nextPull, err := rig.consumers.Pull(context.Background(), sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the consumer of %s after hand-over: %v", sessionID, err)
	}
	defer nextPull.Stop()
	gotSeqs := make([]uint64, 0, 2)
	for range 2 {
		pullCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		msg, err := nextPull.Next(pullCtx)
		cancel()
		if err != nil {
			t.Fatalf("read returned message %d of %s: %v", len(gotSeqs)+1, sessionID, err)
		}
		if msg.Delivered != 2 {
			t.Fatalf("returned message seq %d of %s has delivery count %d, want 2 (naked once by hand-over)", msg.StreamSeq, sessionID, msg.Delivered)
		}
		gotSeqs = append(gotSeqs, msg.StreamSeq)
	}
	slices.Sort(gotSeqs)
	if wantSeqs := []uint64{firstSeq, secondSeq}; !slices.Equal(gotSeqs, wantSeqs) {
		t.Fatalf("returned messages of %s carry seqs %v, want %v", sessionID, gotSeqs, wantSeqs)
	}
}

// A relay whose pull ends at its term's bound while its session-consumer connection is down, and
// which loses its session once that connection is back, says its hand-over was whole. When the
// term's bound ends a pull whose connection is down, the relay does not detach it: it keeps it
// subscribed for the restart's or the hand-over's detach (relayNATS), here the hand-over's, on the
// connection that came back. A run that detached it while the connection was down would wait out
// the drain (bus.SessionPull.Detach), keep the drain's failure, and write the failed hand-over line
// although it gave its frame back.
// The row forces that order. The term's context stays live, and its bound (untilLoss) stays a
// minute away until the row runs it out, once the run waits in its pull for its next message and
// just before it cuts the session-consumer link: the pull waits with that minute armed, the cut
// wakes it (nats.go's report of the drop), and each pass of the pull reads its bound before its
// connection (bus.SessionPull.take), so the bound, not the drop, ends it
// (bus.ErrSessionConsumerBound) with its connection down. The link stays cut until the run waits in
// its term poll, which it reaches only once a detach where the bound ended the pull has returned.
// Only then does the link come back, and once the connection has reconnected the row ends the
// term.
func TestARelayWhosePullEndedAtItsBoundWhileItsConnectionWasDownHandsOverWholeAfterTheReconnect(t *testing.T) {
	// Not parallel: it reads every goroutine's trace to see the run wait in its term poll
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection: %v", err)
	}
	t.Cleanup(client.Close)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, link.URL(), link.URL(), nil, dial), link.URL(), relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(link.Restore)
	observer, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the row's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	rig.relays.receiptWait = 10 * time.Minute
	sessionID := "ses_relay_bound_down_handover_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, agent)

	termCtx, cancelTerm := context.WithCancel(context.Background())
	t.Cleanup(cancelTerm)
	var boundOver atomic.Bool
	rig.relays.setOwned(&relayTerm{
		ctx: termCtx,
		untilLoss: func() time.Duration {
			if boundOver.Load() {
				return 0
			}
			return time.Minute
		},
		handedOver: func() time.Duration { return time.Minute },
	})
	frames := standIn.collect(t, 1, 10*time.Second)
	requireFrames(t, frames, stored)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	awaitAckState(t, observer, sessionID, 1, 0)

	testwait.Until(t, "the relay of session "+sessionID+" to wait in its pull for its next message", func() (string, bool) {
		if !relayPullWaits() {
			return "no relay waits in its pull", false
		}
		return "the relay waits in its pull", true
	})
	conn := consumersClient.Connection()
	boundOver.Store(true)
	link.Cut()
	waitFor(t, "the listener's session-consumer connection to be disconnected", func() bool {
		return !conn.IsConnected()
	})
	testwait.Until(t, "the relay of session "+sessionID+" to wait in its term poll", func() (string, bool) {
		if !relayInTermPoll() {
			return "no relay waits in its term poll", false
		}
		return "the relay waits in its term poll", true
	})

	link.Restore()
	consumerCall := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
		return err
	}
	waitFor(t, "the listener's session-consumer connection to reconnect", func() bool { return consumerCall() == nil })
	rig.relays.clearOwned(nil)

	whole, failed := relayHandOverLines(relayCancelTermEnded)
	var logs string
	testwait.Eventually(t, "the relay of session "+sessionID+" to write its hand-over line", func() bool {
		logs = rig.harness.logs.String()
		return len(linesIn(logs, whole, map[string]any{"session_id": sessionID}))+len(linesIn(logs, failed, map[string]any{"session_id": sessionID})) > 0
	})
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			t.Fatalf("the run of session %s wrote the failed hand-over line, want the whole one: it gave its frame back on the connection that came back:\n%v", sessionID, record)
		}
	}
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a whole hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 1 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 1, the frame the stand-in took with a receipt and never settled:\n%v", sessionID, reports[0]["returned"], reports[0])
	}
}

// A relay whose own lookup finds the term ended before the loop cancels it settles its frames
// before it hands them over, as a run the term's end cancelled does (endFrames,
// settleStoppedFrames): a frame the session answers done inside relaySettleGrace is acked and not
// naked, and no in-doubt line names it. The run holds a pull the reconnect of its connection ended,
// with the frame that pull published (relayRun.lost). The row holds the relay loop in its lookup of
// another session (relayLoopGate), so the loop cancels no run, and holds the run's restart after
// the lost pull in its read of the session's row; it ends the term there (clearOwned), with the
// run's context still live. The restart then finds no current term (termContext), the run waits
// out its retry, and its own lookup reads the term ended (sessionRelays.wanted) and hands the kept
// pull over (sessionRelays.relay). The session answers done once the run is settling, which only
// the goroutines' stacks show (relaySettling), or once a run that settles nothing has written its
// hand-over line, so the done always comes after the hand-over began. A run that settled only once
// its context was cancelled forgot the frame at its own lookup and naked it at once: its hand-over
// line counted 1 returned, the done found no frame to ack, and the session's next holder was sent
// the message again.
func TestARelayThatFindsTheTermEndedByItsOwnLookupSettlesItsFramesBeforeItHandsThemOver(t *testing.T) {
	// Not parallel: it reads every goroutine's stack to see the run settle (relaySettling), and the
	gate := &relayLoopGate{held: make(chan struct{}, 1)}
	url := testnats.URL(t)
	rig := relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, url), url, session.WithSessionClock(gate.now)), url, relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(gate.open)
	rig.relays.receiptWait = 30 * time.Second
	var armed atomic.Bool
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	rig.deps.consumers.afterStoredRowRead = func() {
		if armed.CompareAndSwap(true, false) {
			reached <- struct{}{}
			<-release
		}
	}
	rig.relays.setOwned(endlessTerm())
	sessionID := "ses_relay_lookup_term_ended_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.collect(t, 1, 5*time.Second)
	requireFrames(t, frames, stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	gate.shut()
	rig.relays.enqueue("ses_relay_lookup_term_ended_held_loop_"+id.New(), relayCheck, 0, relayConsumerFloor{})
	testwait.Receive(t, "the relay loop to read the session cache's clock in its lookup of a session", gate.held)

	armed.Store(true)
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	testwait.Receive(t, "the relay's restart after its lost pull to read the session's row", reached)
	rig.relays.clearOwned(nil)
	letGo()

	whole, failed := relayHandOverLines(relayCancelTermEnded)
	handOvers := func() []map[string]any {
		logs := rig.harness.logs.String()
		return append(linesIn(logs, whole, map[string]any{"session_id": sessionID}), linesIn(logs, failed, map[string]any{"session_id": sessionID})...)
	}
	testwait.Until(t, "the relay of session "+sessionID+" to settle its frame or hand it over", func() (string, bool) {
		if len(handOvers()) > 0 {
			return "the run wrote its hand-over line", true
		}
		if relaySettling() {
			return "the run settles its frame", true
		}
		return "the run neither settles nor wrote its hand-over line", false
	})
	standIn.reply(frames[0], bus.RelayReplyDone)
	testwait.Eventually(t, "the relay of session "+sessionID+" to write its hand-over line", func() bool {
		return len(handOvers()) > 0
	})
	gate.open()

	logs := rig.harness.logs.String()
	reports := handOvers()
	if len(reports) != 1 || reports[0]["msg"] != whole {
		t.Fatalf("%d records report a hand-over of session %s, want exactly 1, the whole one:\n%s", len(reports), sessionID, logs)
	}
	report := reports[0]
	if report["reason"] != relayCancelTermEnded.String() {
		t.Fatalf("the hand-over line of session %s names reason %#v, want %s:\n%v", sessionID, report["reason"], relayCancelTermEnded, report)
	}
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 0: the session answered the frame done inside the settle grace, so the run acks it and naks nothing, where a run that forgot the frame at its own lookup naked it at once:\n%v", sessionID, report["returned"], report)
	}
	if inDoubt := linesIn(logs, relayFrameInDoubtLine, map[string]any{"session_id": sessionID, "event_id": stored.EventID}); len(inDoubt) != 0 {
		t.Fatalf("the relay of session %s logged the frame the session answered done inside the settle grace in doubt:\n%v", sessionID, inDoubt)
	}
	awaitAcked(t, rig.consumers, sessionID, seq)
}

func holdReplies(t *testing.T, rig *relayRig, passing int32) (arrived, reading <-chan struct{}, letGo func()) {
	t.Helper()
	first, waiting, let := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var arriving, reached, letting sync.Once
	var passed atomic.Int32
	rig.relays.beforeReply = func() {
		if passed.Add(1) <= passing {
			return
		}
		arriving.Do(func() { close(first) })
		<-let
	}
	rig.relays.delivery.consumers.SetReadObserver(func() { reached.Do(func() { close(waiting) }) })
	letGo = func() { letting.Do(func() { close(let) }) }
	t.Cleanup(letGo)
	return first, waiting, letGo
}

func TestARelayReadsAnAnswerHeldUnreadBeforeItPausesOnTheReceiptWait(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_unread_wait_" + id.New()
	arrived, reading, letGo := holdReplies(t, rig, 0)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	now := fake.Now()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
	testwait.Receive(t, "the session's answer to reach the listener's reply handler", arrived)
	fake.AwaitArmedAt(t, "the pull's receipt deadline", now.Add(relayReceiptWait))
	fake.Advance(relayReceiptWait)
	testwait.Receive(t, "the relay, past its receipt wait, to read the replies its connection holds", reading)
	letGo()

	awaitAckState(t, rig.consumers, sessionID, 0, seq)
	if cause := relayCopyCause(rig.harness.logs.String(), sessionID); cause != "" {
		t.Fatalf("the relay logged %q for a frame whose answer it held unread", cause)
	}
	fake.Advance(relayPauseFirst)
	standIn.none(t, 2*time.Second)
}

func TestARelayReadsAnAnswerHeldUnreadBeforeItHandsItsFramesBack(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_unread_handback_" + id.New()
	arrived, reading, letGo := holdReplies(t, rig, 0)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
	testwait.Receive(t, "the session's answer to reach the listener's reply handler", arrived)
	rig.relays.clearOwned(nil)
	testwait.Receive(t, "the relay's hand-over to read the replies its connection holds", reading)
	letGo()

	awaitLogLine(t, rig, "session relay stopped;")
	if record := handOverLineNaming(t, rig.harness.logs.String(), sessionID); record["returned"] != float64(0) {
		t.Fatalf("the relay handed back a frame whose answer it held unread: %v", record)
	}
	awaitAckState(t, rig.consumers, sessionID, 0, seq)
	rig.relays.setOwned(endlessTerm())
	standIn.none(t, 3*time.Second)
}

// A relay whose session moved to another machine passes on none of the session's naks or progress,
// only its done: from the move the session's consumer is the other machine's relay's to act on
// (relayCancelNotOurs), and that relay's restart at the ack floor can have created the consumer
// again under the same name, where a nak of the deleted consumer's delivery names that relay's own
// delivery of the message (nats-server v2.15.1 server/consumer.go:3254-3261, processNak) and has it
// sent to the session again, behind later messages; a progress would hold back that relay's
// redelivery. A done is acked as it is past any bound (onReply). The row moves the session by
// writing its entry for another machine, in each of the two cases relayAnswersOnceTheSessionLeft
// runs: the session answers once the relay loop has stopped the run for the move ("stopped"), or
// its answers are held unread until the run's hand-over reads them ("handing over"). A relay that
// judged the session's nak and progress by its machine's receive term alone (handOverLeft) passed
// both on in either case.
func TestARelayWhoseSessionMovedToAnotherMachinePassesOnOnlyTheSessionsDone(t *testing.T) {
	t.Parallel()
	moveAway := func(t *testing.T, rig *relayRig, sessionID string) {
		t.Helper()
		entry, err := rig.harness.sessions.Get(sessionID)
		if err != nil {
			t.Fatalf("read the entry of %s: %v", sessionID, err)
		}
		entry.MachineID = "another-machine"
		if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
			t.Fatalf("move %s to another machine: %v", sessionID, err)
		}
	}
	for _, answered := range []string{"stopped", "handing over"} {
		t.Run(answered, func(t *testing.T) {
			t.Parallel()
			got, seqs, record := relayAnswersOnceTheSessionLeft(t, answered, "ses_moved_answers_", "the move", moveAway, nil)
			want := []watchedAnswer{{kind: "+ACK", seq: seqs[2]}}
			if !slices.Equal(got, want) {
				t.Fatalf("the relay of the session that moved to another machine answered the consumer %v, want %v: the session's done for seq %d acked, and neither its nak for seq %d nor its progress for seq %d passed on", got, want, seqs[2], seqs[0], seqs[1])
			}
			whole, _ := relayHandOverLines(relayCancelNotOurs)
			if record["msg"] != whole || record["reason"] != relayCancelNotOurs.String() || record["returned"] != float64(0) {
				t.Fatalf("the hand-over line of the session is %v; want the line of a session no longer this listener's, for %s, with nothing returned", record, relayCancelNotOurs)
			}
		})
	}
}

// A relay whose session's record went gives back nothing it held and passes on none of the
// session's naks or progress, only its done, as a relay whose session moved does: no listener
// relays a session with no record (relayCancelSessionGone), so the relay that takes the session
// next is that of the listener it registers through again, which can be another machine's, whose
// restart at the ack floor can have created the consumer again under the same name before a nak of
// this relay's lands there (processNak, as above). The row deletes the session's record, as a lapse
// or a clean stop takes it, and once the relay loop has stopped the run for that ("stopped"), or
// once the run's hand-over reads the answers its connection holds ("handing over"), writes the
// session's entry again for another machine, as that machine's listener writes it at the session's
// registration there, and waits until this listener's cache holds it. The session's answers and
// the run's hand-over then reach this relay after the session registered on that machine. A relay
// that judged them by its machine's receive term alone passed the nak and the progress on and gave
// the frames still unanswered back with naks.
func TestARelayWhoseSessionLostItsRecordPassesOnOnlyTheSessionsDone(t *testing.T) {
	t.Parallel()
	for _, answered := range []string{"stopped", "handing over"} {
		t.Run(answered, func(t *testing.T) {
			t.Parallel()
			var entry session.SessionEntry
			dropRecord := func(t *testing.T, rig *relayRig, sessionID string) {
				t.Helper()
				var err error
				if entry, err = rig.harness.sessions.Get(sessionID); err != nil {
					t.Fatalf("read the entry of %s: %v", sessionID, err)
				}
				if err := rig.harness.sessions.Delete(context.Background(), sessionID); err != nil {
					t.Fatalf("delete the record of %s, as its lapse or a clean stop takes it: %v", sessionID, err)
				}
			}
			registerElsewhere := func(t *testing.T, rig *relayRig, sessionID string) {
				t.Helper()
				entry.MachineID = "another-machine"
				if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
					t.Fatalf("register %s again on another machine: %v", sessionID, err)
				}
				testwait.Until(t, "this listener's session cache to hold "+sessionID+" on another machine", func() (string, bool) {
					held, err := rig.harness.sessions.Get(sessionID)
					if err != nil {
						return err.Error(), false
					}
					return "machine " + held.MachineID, held.MachineID == "another-machine"
				})
			}
			got, seqs, record := relayAnswersOnceTheSessionLeft(t, answered, "ses_gone_answers_", "the record's delete", dropRecord, registerElsewhere)
			want := []watchedAnswer{{kind: "+ACK", seq: seqs[2]}}
			if !slices.Equal(got, want) {
				t.Fatalf("the relay of the session whose record went answered the consumer %v once the session registered on another machine, want %v: the session's done for seq %d acked, neither its nak for seq %d nor its progress for seq %d passed on, and nothing given back", got, want, seqs[2], seqs[0], seqs[1])
			}
			whole, _ := relayHandOverLines(relayCancelSessionGone)
			if record["msg"] != whole || record["reason"] != relayCancelSessionGone.String() || record["returned"] != float64(0) {
				t.Fatalf("the hand-over line of the session is %v; want the line of a session with no record, for %s, with nothing returned", record, relayCancelSessionGone)
			}
		})
	}
}

func relayAnswersOnceTheSessionLeft(t *testing.T, answered, prefix, why string, leave, left func(t *testing.T, rig *relayRig, sessionID string)) (got []watchedAnswer, seqs []uint64, record map[string]any) {
	t.Helper()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := prefix + id.New()
	var arrived, reading <-chan struct{}
	letReplies := func() {}
	if answered == "handing over" {
		arrived, reading, letReplies = holdReplies(t, rig, 1)
	}
	var armed atomic.Bool
	reached, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	realPublish := rig.relays.delivery.consumers.Publish
	rig.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
		if msg.Subject == bus.DeliverSubject(sessionID) && armed.CompareAndSwap(true, false) {
			close(reached)
			<-ctx.Done()
			close(cancelled)
			<-release
			return ctx.Err()
		}
		return realPublish(ctx, msg, bound)
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	answers := watchConsumerAnswers(t, rig, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	agent := contracts.LegacyAgentSubject(sessionID)
	items := make([]contracts.Envelope, 0, 3)
	seqs = make([]uint64, 0, 3)
	for range 3 {
		item, seq := rig.storeEvent(t, agent)
		items, seqs = append(items, item), append(seqs, seq)
	}
	frames := standIn.receive(t, 1)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	frames = append(frames, standIn.receive(t, 2)...)
	requireFrames(t, frames, items...)
	awaitAckState(t, rig.consumers, sessionID, 3, 0)
	answer := func() {
		standIn.reply(frames[0], bus.RelayReplyNak)
		standIn.reply(frames[1], bus.RelayReplyProgress)
		standIn.reply(frames[2], bus.RelayReplyDone)
	}
	afterLeaving := func() {
		if left != nil {
			left(t, rig, sessionID)
		}
	}

	switch answered {
	case "stopped":
		armed.Store(true)
		rig.storeEvent(t, agent)
		testwait.Receive(t, "the relay of "+sessionID+" to reach its fourth frame's publish", reached)
		leave(t, rig, sessionID)
		testwait.Receive(t, "the relay loop to stop the run of "+sessionID+" for "+why, cancelled)
		afterLeaving()
		answer()
		if err := rig.relays.delivery.consumers.ReadDelivered(testwait.Context(t)); err != nil {
			t.Fatalf("read the session's answers on the relay's session-consumer connection: %v", err)
		}
		letGo()
	case "handing over":
		answer()
		testwait.Receive(t, "the session's first answer to reach the relay's reply handler", arrived)
		leave(t, rig, sessionID)
		testwait.Receive(t, "the run's hand-over to read the answers its connection holds", reading)
		afterLeaving()
		letReplies()
	}

	awaitLogLine(t, rig, "session relay stopped;")
	record = handOverLineNaming(t, rig.harness.logs.String(), sessionID)
	got = answers()
	t.Logf("the relay answered the consumer %v after %s", got, why)
	return got, seqs, record
}
