//go:build testhooks

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func holdReplies(t *testing.T, rig *relayRig) (arrived, reading <-chan struct{}, letGo func()) {
	t.Helper()
	first, waiting, let := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var arriving, reached, letting sync.Once
	rig.relays.beforeReply = func() {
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
	arrived, reading, letGo := holdReplies(t, rig)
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
	arrived, reading, letGo := holdReplies(t, rig)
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
