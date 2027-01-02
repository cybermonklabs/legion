package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	logTextWords  = "words-of-a-message-that-no-line-holds"
	logTextNumber = "7316529480137.25"
	logTextRune   = "Ж"
)

func logTextMessage(topic string) contracts.Envelope {
	return listenerTestEnvelope(topic, "log-text-"+id.New())
}

func logTextUnreadable(topic, field string) []byte {
	return logTextUnreadableAs(id.New(), topic, field)
}

func logTextUnreadableAs(eventID, topic, field string) []byte {
	return fmt.Appendf(nil, `{"event_id":%q,"source":"agent","topic":%q,"payload_summary":%q,"payload":%q,%s}`,
		eventID, topic, logTextWords, logTextWords, field)
}

func captureLogs(t *testing.T) (*cmdtest.LockedBuffer, *eventlinetest.Lines) {
	t.Helper()
	defaults := &cmdtest.LockedBuffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(defaults, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return defaults, eventlinetest.Install(t, eventline.Listener, "log-text", time.Hour)
}

func requireNoLogText(t *testing.T, logs map[string]string) {
	t.Helper()
	for log, text := range logs {
		for line := range strings.Lines(text) {
			for _, mark := range []string{logTextWords, logTextNumber, logTextRune} {
				if strings.Contains(line, mark) {
					t.Errorf("the listener's %s holds %q of a message: %s", log, mark, line)
				}
			}
		}
	}
}

func requireReason(t *testing.T, line map[string]any, want string) {
	t.Helper()
	if reason, _ := line["error"].(string); !strings.HasSuffix(reason, want) || want == "" && reason != "" {
		t.Errorf("the error of the line %v says %q, want it to end with %q, or no error where that is empty", line, reason, want)
	}
}

// The listener's whole log is its own logger at every level, the process's default logger, which
// the bus client writes to, and its event lines. Marked messages take the listener's ways to
// receive, hand on, keep and refuse one, and the test awaits the frame, the answer or the line that
// each ends with, or the message's settlement where it ends with none of them. A message carries
// three marks: a run of words in its summary and its payload, and, where it does not decode, a number
// or one character that no line of the listener writes, which are what a JSON decoder quotes of the
// text it refuses.
//
//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersLogHoldsTheTextOfAMessage(t *testing.T) {
	const (
		holder, absent, follower = "ses_log_text_holder", "ses_log_text_absent", "ses_log_text_follower"
		held, unheld, unreadable = "log-text-held", "log-text-unheld", "log-text-unreadable"
		relayed                  = "notifications.dispatch.issue.LOGTEXT-1.comment"
		followed                 = "notifications.dispatch.issue.LOGTEXT-2.comment"
		project                  = "LOGTEXT"
	)
	defaults, events := captureLogs(t)

	url := testnats.URL(t)
	client := relayRigClient(t, url)
	harness := newListenerDeliveryHarnessOn(t, client)
	logs := harness.logs
	harness.config.consumerHold = time.Millisecond
	harness.config = wireTestRoleForwarder(t, harness.config)
	rig := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.deps.confirmed = newConfirmedRecord(t)
	rig.relays.receiptWait = math.MaxInt64
	rig.relays.setOwned(endlessTerm())
	cfg := *rig.deps.delivery
	awaitLines := func(line string, where map[string]any, n int) []map[string]any {
		t.Helper()
		return testwait.Until(t, fmt.Sprintf("%d lines %q with %v", n, line, where), func() ([]map[string]any, bool) {
			found := linesIn(logs.String(), line, where)
			return found, len(found) >= n
		})
	}

	standIn := startSessionStandIn(t, url, holder, answerDone)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1", relayed))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+held+`"}`)
	if _, err := harness.registry.Upsert(store.Interest{SessionID: follower, MachineID: cfg.machineID}, []string{followed}); err != nil {
		t.Fatalf("follow %s: %v", followed, err)
	}
	requireRelayed := func(what string, n int) []relayedFrame {
		t.Helper()
		frames := standIn.receive(t, n)
		for _, frame := range frames {
			if !strings.Contains(string(frame.msg.Data), logTextWords) {
				t.Fatalf("UNKNOWN: %s reached the session as %.300s, which holds no mark", what, frame.msg.Data)
			}
		}
		return frames
	}

	receiver := startReceiverRigOnHeldLeaseClock(t, url, cfg.machineID, "pod-a", jetStreamDeliveryHandler(cfg), testReceiveTiming(), testLeaseTiming())
	receiver.awaitState(t, receiveActive, 10*time.Second)
	storeBytes := func(subject string, data []byte) uint64 {
		t.Helper()
		ack, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	storeMessage := func(subject string, item contracts.Envelope) contracts.Envelope {
		t.Helper()
		storeBytes(subject, marshalListenerEnvelope(t, item))
		return item
	}

	own := []contracts.Envelope{
		storeMessage(contracts.LegacyAgentSubject(holder), logTextMessage(contracts.LegacyAgentSubject(holder))),
		storeMessage(formSubject(t, project, holder), logTextMessage(contracts.AgentSubject(project, holder))),
		storeMessage(relayed, logTextMessage(relayed)),
	}
	requireFrames(t, requireRelayed("a message its own consumer holds", len(own)), own...)

	badMode := logTextMessage(followed)
	badMode.Payload = `{"delivery":{"mode":"` + logTextWords + `"}}`
	received := []contracts.Envelope{
		storeMessage(contracts.LegacyAgentSubject(absent), logTextMessage(contracts.LegacyAgentSubject(absent))),
		storeMessage(formSubject(t, project, absent), logTextMessage(contracts.AgentSubject(project, absent))),
		storeMessage(contracts.LegacyAgentSubject(absent), logTextMessage(contracts.RoleTopicPrefix+held)),
		storeMessage(followed, logTextMessage(followed)),
		storeMessage(followed, badMode),
	}

	lane := coreNATSDeliveryHandler(cfg)
	toHeld, toUnheld := logTextMessage(contracts.RoleTopicPrefix+held), logTextMessage(contracts.RoleTopicPrefix+unheld)
	toUnheld.SourceSession = "ses_log_text_sender"
	for _, item := range []contracts.Envelope{toHeld, toUnheld} {
		lane(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
		received = append(received, item)
	}
	requireFrames(t, requireRelayed("a message to a role it holds", 1), toHeld)
	for _, item := range received {
		awaitLines("listener received", map[string]any{"event_id": item.EventID, "topic": item.Topic}, 1)
	}
	awaitLines("listener delivery mode cannot be read unambiguously", map[string]any{"event_id": badMode.EventID, "session_id": follower}, 1)

	for topic, sessionID := range map[string]string{contracts.LegacyAgentSubject(absent): absent, followed: follower} {
		for line, settle := range map[string]func(dedupe.Attempt, ...dedupe.Forward) error{"listener dedupe skip": cfg.ledger.Record, "listener attempt-dedupe skip": nil} {
			repeated := logTextMessage(topic)
			if topic == followed {
				repeated.Payload = badMode.Payload
			}
			attempt, err := cfg.ledger.Attempt(bus.MsgIDKey(repeated).String(), sessionID)
			if err != nil || attempt.Verdict != dedupe.Proceed {
				t.Fatalf("UNKNOWN: the delivery ledger's attempt of %s to %s = %v, %v; want it to proceed", repeated.EventID, sessionID, attempt.Verdict, err)
			}
			if settle != nil {
				if err := settle(attempt); err != nil {
					t.Fatalf("UNKNOWN: record the delivery of %s to %s: %v", repeated.EventID, sessionID, err)
				}
			}
			lane(&natsgo.Msg{Subject: topic, Data: marshalListenerEnvelope(t, repeated)})
			awaitLines(line, map[string]any{"event_id": repeated.EventID, "session_id": sessionID}, 1)
		}
	}

	wild := logTextMessage(contracts.RoleTopicPrefix + "log-text.*")
	lane(&natsgo.Msg{Subject: wild.Topic, Data: marshalListenerEnvelope(t, wild)})
	awaitLines(roleSubjectRefusedLine, map[string]any{"event_id": wild.EventID, "subject": wild.Topic}, 1)

	const earlier, repeated, walked = "ses_log_text_earlier", "log-text-repeated", "log-text-walked"
	claimRoleWith(t, harness, earlier, repeated, liveRoleActEntry)
	again, copied := logTextMessage(contracts.RoleTopicPrefix+repeated), contracts.LegacyAgentSubject(earlier)
	unread, err := client.JS().Publish(copied, logTextUnreadable(copied, `"issued_at":`+logTextNumber), natsgo.MsgId(roleForward{item: again, sessionID: earlier}.msgID(copied)))
	if err != nil {
		t.Fatalf("store the unreadable copy that a forward repeats: %v", err)
	}
	lane(&natsgo.Msg{Subject: again.Topic, Data: marshalListenerEnvelope(t, again)})
	awaitLines("listener could not read the copy that its role forward repeated", map[string]any{"event_id": again.EventID, "session_id": earlier}, 1)

	waiting := logTextMessage(contracts.RoleTopicPrefix + walked)
	if _, err := keepRoleMessage(cfg, walked, waiting, bus.Keep{}); err != nil {
		t.Fatalf("keep a message for role %s: %v", walked, err)
	}
	attempt, err := cfg.ledger.Attempt(bus.MsgIDKey(waiting).String(), earlier)
	if err == nil {
		err = cfg.ledger.Record(attempt)
	}
	if err != nil {
		t.Fatalf("UNKNOWN: record the delivery of %s to %s in the delivery ledger: %v", waiting.EventID, earlier, err)
	}
	recordTestForward(t, cfg.ledger, waiting, waiting, earlier, unread.Sequence)
	claimRoleWith(t, harness, earlier, walked, liveRoleActEntry)
	if err := drainKeptRole(testwait.Context(t), cfg, walked, time.Now); err != nil {
		t.Fatalf("drain past the copy that nobody can read: %v", err)
	}
	if last, err := client.LastStoredMessage(testwait.Context(t), copied); err != nil || !bytes.Contains(last.Data, []byte(waiting.EventID)) {
		t.Fatalf("the holder was last sent %.300s (%v), want the kept message %s", last.Data, err, waiting.EventID)
	}

	refused := logTextMessage(followed)
	refused.DedupeKey = ""
	misnumbered, misnumberedLane := id.New(), id.New()
	storeBytes(followed, logTextUnreadableAs(misnumbered, followed, `"issued_at":`+logTextNumber))
	malformed := logTextUnreadable(followed, logTextRune)
	storeBytes(followed, malformed)
	storeBytes(followed, marshalListenerEnvelope(t, refused))
	lane(&natsgo.Msg{Subject: contracts.RoleTopicPrefix + held, Data: logTextUnreadableAs(misnumberedLane, contracts.RoleTopicPrefix+held, `"holder_epoch":`+logTextNumber)})
	for _, want := range []struct{ topic, event, reason string }{
		{followed, misnumbered, "is no int64"},
		{followed, "", fmt.Sprintf("the JSON is malformed at byte %d", bytes.Index(malformed, []byte(logTextRune))+2)},
		{followed, refused.EventID, "dedupe_key is required"},
		{contracts.RoleTopicPrefix + held, misnumberedLane, "is no int64"},
	} {
		requireReason(t, awaitLines("listener decode failed", map[string]any{"topic": want.topic, "event_id": want.event}, 1)[0], want.reason)
	}

	forged := storeMessage(contracts.AgentSubject(project, holder), logTextMessage(followed))
	doubled := id.New()
	lane(&natsgo.Msg{Subject: contracts.RoleTopicPrefix + held, Data: logTextUnreadableAs(doubled, contracts.RoleTopicPrefix+held, `"Payload":"`+logTextWords+`"`)})
	awaitLines(forgedTopicRefusedLine, map[string]any{"event_id": forged.EventID, "topic": forged.Topic}, 1)
	awaitLines("listener withheld a frame from a session", map[string]any{"session_id": holder, "reason": copyrules.ForgedTopic}, 1)
	awaitLines(forgedTopicRefusedLine, map[string]any{"event_id": doubled, "topic": contracts.RoleTopicPrefix + held}, 1)

	publish := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", string(data)))
		return recorder
	}
	message := func(role string, change map[string]any) map[string]any {
		body := map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "message": logTextWords, "payload": logTextWords}
		for key, value := range change {
			body[key] = value
		}
		return body
	}
	for _, row := range []struct {
		what   string
		body   map[string]any
		status int
	}{
		{"to a held role", message(held, nil), http.StatusOK},
		{"to a role nobody holds", message(unheld, map[string]any{"source_session": "ses_log_text_sender"}), http.StatusAccepted},
		{"too large for the bus", message(held, map[string]any{"payload": logTextWords + strings.Repeat("p", int(client.Conn.MaxPayload()))}), http.StatusRequestEntityTooLarge},
		{"in a delivery mode there is none of", message(held, map[string]any{"payload": badMode.Payload}), http.StatusForbidden},
		{"under a publisher's own source", message(held, map[string]any{"source": "github"}), http.StatusBadRequest},
		{"whose text is a number", message(held, map[string]any{"message": json.Number(logTextNumber)}), http.StatusBadRequest},
	} {
		if answer := publish(row.body); answer.Code != row.status {
			t.Fatalf("UNKNOWN: a publish %s: status %d, body %.300s; want %d", row.what, answer.Code, answer.Body.String(), row.status)
		}
	}
	requireRelayed("a publish to a role it holds", 1)

	storeBytes(bus.KeptRoleSubject(unreadable), []byte(`{"`+logTextWords+`" 1}`))
	for _, role := range []string{unheld, unreadable} {
		rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`)
	}
	requireRelayed("a kept role message handed to the role's next holder", 2)
	awaitLines(hourUndecodableLine, map[string]any{"role": unreadable}, 1)

	large := logTextMessage(contracts.LegacyAgentSubject(holder))
	large.Payload += strings.Repeat("p", int(client.Conn.MaxPayload())-len(marshalListenerEnvelope(t, large)))
	largeData := marshalListenerEnvelope(t, large)
	largeSeq := storeBytes(large.Topic, largeData)
	requireRelayed("the notice of a message too large to relay", 1)
	awaitLines(relayTooLargeLine, map[string]any{"event_id": large.EventID}, 1)

	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	at := time.Now()
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: cfg.logger}, session: holder, admitted: ciphertoken.Caller{Projects: []string{project}},
		repositories: &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{project: {readAt: at}}}}
	socket.forward(1, &natsgo.Msg{
		Subject: bus.DeliverSubject(holder), Reply: relayFrameReceipt(holder),
		Header: bus.RelayFrameHeader(large.Topic, largeSeq, streamID, 1, at, false, bus.RelayGapRetention),
		Data:   []byte(`{"source":"envoy","dedupe_key":"` + relayNoticeDedupePrefix + `x","payload_summary":"` + logTextWords + `","issued_at":` + logTextNumber + `}`),
	})
	awaitLines("listener: the relay socket held a frame it could not verify against the message the stream holds; it answers each such frame nak, unlogged, until it verifies one, which is logged",
		map[string]any{"session_id": holder, "reason": withheldNoticeNotCanonical}, 1)

	wakeKey := "log-text-wake-" + id.New()
	if _, err := client.JS().Publish(bus.LegionWakeTopic, logTextUnreadable(bus.LegionWakeTopic, `"issued_at":`+logTextNumber), natsgo.MsgId(wakeKey)); err != nil {
		t.Fatalf("store the wake report's unreadable copy: %v", err)
	}
	wakeClock := clocktest.New(at)
	keeper := newTestReportKeeper(t, wakeClock)
	publishWakeReport(keeper, client, cfg.logger, wakeReport{Kind: wakeKindAgent, Session: absent}, wakeKey, wakeProject{token: project})
	requireReason(t, awaitLines(reportKeptLine, map[string]any{"dedupe_key": wakeKey}, 1)[0], "is no int64")
	wakeClock.AwaitArmedAt(t, "the wake report's next attempt", wakeClock.Now().Add(reportRetry))
	wakeClock.Advance(reportRetry)
	wakeClock.AwaitArmedAt(t, "the attempt after it", wakeClock.Now().Add(2*reportRetry))
	keeper.terminate()
	requireReason(t, awaitLines(wakeReportLostLine, map[string]any{"dedupe_key": wakeKey, "attempts": float64(2)}, 1)[0], "is no int64")

	closed := relayRigClient(t, url)
	closed.Close()
	raise := func(client *bus.Client, item contracts.Envelope) *reportKeeper {
		rig := newKeptRig(t, client)
		rig.cfg.logger = cfg.logger
		rig.refuseFanout(item, absent)
		return rig.keeper
	}
	raise(client, large)
	awaitLines(exceptionPublishFailedLine, map[string]any{"event_id": large.EventID, "cause": reportDroppedRefused}, 1)
	kept := raise(closed, toUnheld)
	awaitLines(reportKeptLine, map[string]any{"event_id": toUnheld.EventID}, 1)
	kept.terminate()
	awaitLines(exceptionPublishFailedLine, map[string]any{"event_id": toUnheld.EventID, "cause": reportDroppedStopped}, 1)

	endpoints := newEndpointsRig(t)
	endpoints.harness.config.logger = logging.NewWithWriter("test", logs, logging.WithLevel(slog.LevelDebug))
	endpoints.deps.delivery.logger = endpoints.harness.config.logger
	endpoints.serve(t)
	sent := logTextMessage(contracts.LegacyAgentSubject(absent))
	misnumberedSend := asJSON(t, sent).(map[string]any)
	misnumberedSend["issued_at"] = json.Number(logTextNumber)
	for _, row := range []struct {
		endpoint, refusal string
		request           map[string]any
	}{
		{native.DispatchEndpointSendsResolve, "", resolveRequest(sent, absent)},
		{native.DispatchEndpointSendsResolve, "envelope does not decode as a message", resolveRequest(sent, absent, map[string]any{"envelope": misnumberedSend})},
		{native.DispatchEndpointInterestsUnfollow, "asker has a kind that names no form",
			map[string]any{"session_id": absent, "topics": []string{followed}, "asker": map[string]any{"kind": logTextWords}}},
	} {
		answer := endpoints.ask(t, row.endpoint, row.request)
		refusal, _ := answer["error"].(string)
		if refused := answer["outcome"] == listenerwire.DispatchOutcomeBadRequest; refused != (row.refusal != "") || !strings.Contains(refusal, row.refusal) {
			t.Errorf("%s answered %v, want the refusal %q", row.endpoint, answer, row.refusal)
		}
		awaitLines("listener answered a request to an endpoint for Dispatch", map[string]any{"endpoint": row.endpoint, "outcome": answer["outcome"]}, 1)
	}

	stream, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	awaitDurable(t, client, bus.ListenerDurable(cfg.machineID), fmt.Sprintf("the listener's durable to have acknowledged through %d", stream.State.LastSeq), func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= stream.State.LastSeq
	})
	requireNoLogText(t, map[string]string{"own logger": logs.String(), "receiver": receiver.logs.String(), "default logger": defaults.String(), "event lines": string(events.Bytes())})
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersLogHoldsTheTextOfASendHandedOver(t *testing.T) {
	const unheld = "legion-infra-infra-9-tester"
	defaults, events := captureLogs(t)
	rig := newPassRig(t)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs, logging.WithLevel(slog.LevelDebug))
	rig.deps.delivery.logger, rig.pass.logger = logger, logger
	rig.claimed(t, passHolder, passRole, "INFRA")
	caller := passSession(passSender, "INFRA")
	marked := func(role string, change func(*contracts.Envelope)) []byte {
		item := passEnvelope(role, "agent", passSender, "log-text-"+id.New(), "a summary of "+logTextWords)
		item.Payload = "a payload of " + logTextWords
		change(&item)
		return encodedPass(t, passOf(t, caller, item))
	}
	whole := func(*contracts.Envelope) {}
	unreadable := func(value string) []byte {
		return bytes.Replace(marked(passRole, whole), []byte(`\"issued_at\":`), []byte(`\"issued_at\":`+value+`,\"other\":`), 1)
	}
	for _, row := range []struct {
		what   string
		pass   []byte
		status int
	}{
		{"to a held role", marked(passRole, whole), http.StatusOK},
		{"to a role nobody holds", marked(unheld, whole), http.StatusAccepted},
		{"in a delivery mode there is none of", marked(passRole, func(item *contracts.Envelope) { item.Payload = `{"delivery":{"mode":"` + logTextWords + `"}}` }), http.StatusForbidden},
		{"under a publisher's own source", marked(passRole, func(item *contracts.Envelope) { item.Source = "github" }), http.StatusBadRequest},
		{"whose time is no whole number", unreadable(logTextNumber), http.StatusBadRequest},
		{"whose text is malformed", unreadable(logTextRune), http.StatusBadRequest},
	} {
		before := len(linesIn(logs.String(), "listener publish", nil))
		rig.askRaw(t, row.pass).require(t, "a send handed over "+row.what, row.status)
		if after := len(linesIn(logs.String(), "listener publish", nil)); after != before+1 {
			t.Errorf("a send handed over %s wrote %d lines, want 1", row.what, after-before)
		}
	}
	requireNoLogText(t, map[string]string{"own logger": logs.String(), "default logger": defaults.String(), "event lines": string(events.Bytes())})
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersWebhooksHoldsTheTextOfADelivery(t *testing.T) {
	const (
		delivery, redelivery = "log-text-delivery-1", "log-text-delivery-2"
		pullRequest          = "notifications.github.scrubbed-login-1.Hello-World.pr.2"
	)
	defaults, events := captureLogs(t)
	url := testnats.URL(t)
	client, bodies := connectWebhookBus(t, url, append(eventPublisherBounds(t), answeredRequests(t))...), bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	github := webhook.GitHubHandler(webhookSecret, "", "", client, noCI{}, bodies, webhook.WithBodies(true))
	deliver := func(handler http.Handler, request *http.Request) int {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}

	opened := string(bytes.ReplaceAll(recordedDelivery(t, "pull_request-opened"), []byte("Update the README with new information."), []byte(logTextWords)))
	if status := deliver(github, githubDelivery("pull_request", delivery, opened)); status != http.StatusOK {
		t.Fatalf("UNKNOWN: a GitHub delivery was answered %d, want 200: %s", status, defaults.String())
	}
	stored, err := client.JS().GetLastMsg(bus.Stream, pullRequest)
	if err != nil {
		t.Fatalf("read the delivery's stored message: %v", err)
	}
	var next contracts.Envelope
	if err := json.Unmarshal(stored.Data, &next); err != nil || !strings.Contains(next.PayloadSummary, logTextWords) || next.SourceEventID != delivery {
		t.Fatalf("UNKNOWN: the delivery's stored message is %.600s (%v), want a summary with a mark and the delivery's own id", stored.Data, err)
	}
	next.SourceEventID, next.DedupeKey = redelivery, strings.Replace(next.DedupeKey, delivery, redelivery, 1)
	if _, err := client.JS().Publish(pullRequest, logTextUnreadable(pullRequest, `"issued_at":`+logTextNumber), natsgo.MsgId(bus.StoredMsgID(next))); err != nil {
		t.Fatalf("store the next delivery's unreadable copy: %v", err)
	}
	if status := deliver(github, githubDelivery("pull_request", redelivery, opened)); status == http.StatusOK || !strings.Contains(defaults.String(), "decode sequence") {
		t.Fatalf("UNKNOWN: a GitHub delivery whose stored copy does not decode was answered %d, want it failed for that copy: %s", status, defaults.String())
	}

	words := map[string]any{"text": logTextWords}
	for _, row := range []struct {
		event, recorded, delivery, line string
		mark                            func(body map[string]any)
	}{
		{"issue_comment", "issue_comment-created", "log-text-sender", "github sender login=<non-string login: map[string]interface {}> ",
			func(body map[string]any) { body["sender"].(map[string]any)["login"] = words }},
		{contracts.GithubCheckSuite, "check_suite-completed", "log-text-suite", "whose App cannot hold a head suite=not-a-number app_id=not-a-number ",
			func(body map[string]any) {
				suite := body["check_suite"].(map[string]any)
				suite["id"], suite["app"].(map[string]any)["id"] = words, logTextWords
			}},
		{"issue_comment", "issue_comment-created", "log-text-mention", `github mention detected delivery=\"log-text-mention\" `,
			func(body map[string]any) { body["comment"].(map[string]any)["body"] = "@legion " + logTextWords }},
	} {
		var body map[string]any
		if err := json.Unmarshal(recordedDelivery(t, row.recorded), &body); err != nil {
			t.Fatal(err)
		}
		row.mark(body)
		deliver(github, githubDelivery(row.event, row.delivery, string(mustJSON(t, body))))
		if !strings.Contains(defaults.String(), row.line) {
			t.Errorf("no line of the marked delivery %s holds %q: %s", row.delivery, row.line, defaults.String())
		}
	}

	slackBody := string(mustJSON(t, map[string]any{"type": "event_callback", "team_id": "TLOGTEXT", "event_id": "EvLogText", "event": map[string]any{
		"type": "app_mention", "channel": "CLOGTEXT", "user": "ULOGTEXT", "text": logTextWords, "ts": "2.0", "thread_ts": "1.0"}}))
	mention := func(publisher webhook.Publisher) int {
		return deliver(webhook.SlackHandler(webhookSecret, publisher, bodies, webhook.WithSlackAnswerClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))), slackDelivery(time.Now(), slackBody))
	}
	if status := mention(client); status != http.StatusOK {
		t.Fatalf("UNKNOWN: a Slack message was answered %d, want 200: %s", status, defaults.String())
	}
	if stored, err := client.JS().GetLastMsg(bus.Stream, contracts.SlackThreadSubject("TLOGTEXT", "CLOGTEXT", "1.0", "mention")); err != nil || !strings.Contains(string(stored.Data), logTextWords) {
		t.Fatalf("UNKNOWN: the Slack message's stored copy is %v (%v), want one with a mark", stored, err)
	}
	closed := connectWebhookBus(t, url, answeredRequests(t))
	closed.Close()
	if status := mention(closed); status == http.StatusOK || !strings.Contains(defaults.String(), "slack publish failed") {
		t.Fatalf("UNKNOWN: a Slack message that the bus did not take was answered %d, want it failed with its line: %s", status, defaults.String())
	}
	requireNoLogText(t, map[string]string{"default logger": defaults.String(), "event lines": string(events.Bytes())})
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfASourceRefusalHoldsTheTextOfAMessage(t *testing.T) {
	const holder, absent = "ses_log_source_holder", "ses_log_source_absent"
	defaults, events := captureLogs(t)
	url := testnats.URL(t)
	client := sourceRuleClient(t, url, true)
	harness := newListenerDeliveryHarnessOn(t, client)
	harness.config.logger = logging.NewWithWriter("test", harness.logs, logging.WithLevel(slog.LevelDebug))
	rig := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, url, holder, answerDone)
	rig.register(t, holder, nil)
	cfg := *rig.deps.delivery
	receiver := startReceiverRigOnHeldLeaseClock(t, url, cfg.machineID, "pod-a", jetStreamDeliveryHandler(cfg), testReceiveTiming(), testLeaseTiming())
	receiver.awaitState(t, receiveActive, 10*time.Second)
	put := func(subject string, data []byte) {
		t.Helper()
		if _, err := client.JS().Publish(subject, data); err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
	}
	lane, long := coreNATSDeliveryHandler(cfg), "some-tool-"+strings.Repeat("x", 1000)
	for _, way := range []struct {
		path, subject string
		hand          func(subject string, data []byte)
	}{
		{laneRefusedDurable, contracts.LegacyAgentSubject(absent), put},
		{originCopyLane, contracts.RoleTopicPrefix + "log-text-source", func(subject string, data []byte) { lane(&natsgo.Msg{Subject: subject, Data: data}) }},
		{originCopyRelay, contracts.LegacyAgentSubject(holder), put},
	} {
		for _, claim := range []struct{ source, sender, shown string }{
			{`"dispatch"`, `"ses_log_source_sender"`, "dispatch"},
			{`"dispatch"`, logTextNumber, "dispatch"},
			{logTextNumber, `"ses_log_source_sender"`, "other"},
			{`"some-tool"`, `"ses_log_source_sender"`, "some-tool"},
			{`"` + long + `"`, `"ses_log_source_sender"`, long[:159] + "…"},
		} {
			event := id.New()
			way.hand(way.subject, fmt.Appendf(nil, `{"event_id":%q,"source":%s,"source_session":%s,"topic":%q,"payload_summary":%q,"payload":%q}`,
				event, claim.source, claim.sender, way.subject, logTextWords, logTextWords))
			line := testwait.Until(t, fmt.Sprintf("the %s to refuse the source %s", way.path, claim.source), func() (map[string]any, bool) {
				lines := linesIn(harness.logs.String(), sourceRefusedLine, map[string]any{"event_id": event, "path": way.path})
				if len(lines) == 0 {
					return nil, false
				}
				return lines[0], true
			})
			if line["source"] != claim.shown {
				t.Errorf("the line of the %s for the source %s names %q, want %q", way.path, claim.source, line["source"], claim.shown)
			}
		}
	}
	sourceRuleMarker(t, rig, standIn, holder)

	subject := contracts.LegacyAgentSubject(absent)
	unread := bus.StoredMessage{Subject: subject, Sequence: 7, Data: logTextUnreadable(subject, `"issued_at":`+logTextNumber)}
	if _, _, err := storedCopy(testwait.Context(t), oneStoredMessage{unread}, subject, logTextMessage(subject), unread.Sequence); err == nil ||
		!strings.Contains(err.Error(), "is no int64") || strings.Contains(err.Error(), logTextNumber) {
		t.Errorf("a stored copy that does not decode is refused with %v, want the fault without the number it holds", err)
	}
	requireNoLogText(t, map[string]string{"own logger": harness.logs.String(), "receiver": receiver.logs.String(), "default logger": defaults.String(), "event lines": string(events.Bytes())})
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersCIRepairsHoldsTheTextOfAnAnswer(t *testing.T) {
	defaults, events := captureLogs(t)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs, logging.WithLevel(slog.LevelDebug))
	_, uri := testnats.Start(t)
	client, repairTopic := connectWebhookBus(t, uri, answeredRequests(t)), contracts.GithubCIRepairSubject("acme", "widgets")
	repair := func(payload string) []byte {
		item := logTextMessage(repairTopic)
		item.Payload = payload
		return marshalListenerEnvelope(t, item)
	}
	read := func(kind, field string) []byte {
		return repair(`{"repair":true,"kind":"` + kind + `","repo":"acme/widgets","reason":"overdue",` + field + `}`)
	}
	commit := strings.Repeat("ab", 20)
	pastEveryFloat := `{"id":` + logTextNumber + `e999}`
	answers := []struct {
		data    []byte
		outcome eventline.AckOutcome
		error   string
		kind    any
		head    any
		object  any
	}{
		{logTextUnreadable(repairTopic, `"issued_at":`+logTextNumber), eventline.AckGiveUp, "is no int64", nil, nil, nil},
		{repair(logTextRune), eventline.AckGiveUp, "the JSON is malformed at byte 2", nil, nil, nil},
		{repair(`{"repair":true,"kind":"check_run","repo":"` + logTextWords + `"}`), eventline.AckGiveUp, "its repo names no owner", nil, nil, nil},
		{repair(`{"repair":true,"kind":"check_run","repo":"acme/widgets","reason":"` + logTextWords + `"}`), eventline.AckGiveUp, "it was read for no reason a repair has", nil, nil, nil},
		{read(contracts.GithubCheckRun, `"read_at":"`+logTextWords+`"`), eventline.AckGiveUp, "the JSON holds a value that its field does not take", nil, nil, nil},
		{read(contracts.GithubCheckRun, `"body":`+pastEveryFloat), eventline.AckGiveUp, "is no float64", contracts.GithubCheckRun, nil, ""},
		{read(contracts.GithubWorkflowRun, `"body":`+pastEveryFloat), eventline.AckGiveUp, "is no float64", contracts.GithubWorkflowRun, nil, ""},
		{read(contracts.GithubStatusKind, `"body":{"statuses":[`+pastEveryFloat+`]}`), eventline.AckGiveUp, "is no float64", contracts.GithubStatusKind, nil, ""},
		{read(contracts.GithubCheckRun, `"body":{"head_sha":"abc","id":{"text":"`+logTextWords+`"}}`), eventline.AckAck, "", contracts.GithubCheckRun, nil, ""},
		{read(contracts.GithubLaneStartCoverKind, `"head_sha":"`+commit+`","object_name":"`+logTextWords+`","body":{}`), eventline.AckAck, "", contracts.GithubLaneStartCoverKind, commit, nil},
		{read(contracts.GithubStatusKind, `"head_sha":"`+logTextWords+`","object_name":"build"`), eventline.AckAck, "", contracts.GithubStatusKind, nil, "build"},
		{read(logTextWords, `"object_name":"`+logTextWords+`","body":{}`), eventline.AckAck, "", "unknown", nil, nil},
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	stopped := startCIRepairs(ctx, client, nil, "", logger.Slog())
	awaitDurable(t, client, bus.ListenerCIRepairsDurable, "the listener to create its durable for the CI repairs", func(*natsgo.ConsumerInfo) bool { return true })
	last, want := uint64(0), map[float64]string{}
	for _, answer := range answers {
		ack, err := client.JS().Publish(repairTopic, answer.data)
		if err != nil {
			t.Fatalf("publish the CI repair answer %s: %v", answer.data, err)
		}
		last, want[float64(ack.Sequence)] = ack.Sequence, string(answer.outcome)
	}
	awaitDurable(t, client, bus.ListenerCIRepairsDurable, fmt.Sprintf("the durable to have acknowledged through %d", last), func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= last
	})
	cancel()
	testwait.Receive(t, "the repairs fold to stop", stopped)

	settled := map[float64]string{}
	for _, line := range linesOf(events.Entries(t), "envoy.durable_ack", nil) {
		settled[line["stream_seq"].(float64)] = line["outcome"].(string)
	}
	if !maps.Equal(settled, want) {
		t.Fatalf("UNKNOWN: the event lines settle the answers %v, want %v", settled, want)
	}
	for _, answer := range answers {
		var sent struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(answer.data, &sent); err != nil || sent.EventID == "" {
			t.Fatalf("read the event id of the CI repair answer %s: %v", answer.data, err)
		}
		lines := linesIn(logs.String(), "listener ci repairs: acknowledged an answer unread", map[string]any{"topic": repairTopic, "event_id": sent.EventID})
		if len(lines) == 0 {
			t.Errorf("no line says that the CI repair answer %s was acknowledged unread and names its topic and its event: %s", answer.data, logs.String())
		}
		for _, line := range lines {
			requireReason(t, line, answer.error)
			for key, want := range map[string]any{"kind": answer.kind, "head_sha": answer.head, "object_name": answer.object} {
				if got, present := line[key]; got != want || present != (want != nil) {
					t.Errorf("the line of the CI repair answer %s gives the %s %#v (present: %t), want %#v", answer.data, key, got, present, want)
				}
			}
		}
	}
	if !strings.Contains(defaults.String(), "github ci check run skipped") {
		t.Fatalf("UNKNOWN: no line says that a check run without a usable id was left out: %s", defaults.String())
	}
	requireNoLogText(t, map[string]string{"own logger": logs.String(), "default logger": defaults.String(), "event lines": string(events.Bytes())})
}
