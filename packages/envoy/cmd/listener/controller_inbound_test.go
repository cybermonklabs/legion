package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAControllerIsRefusedAFollowedIssueTopic(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_controller_topic_refusal"
	const role = "legion-acme-controller"
	claimRoles(t, rig.harness.registry, sessionID, role)

	for _, topic := range []string{
		"notifications.dispatch.issue.ACME-41.>",
		"notifications.dispatch.project.ACME.>",
		"notifications.github.acme.widgets.push.branch.lock",
		"notifications.slack.*.C12345678.message",
		"notifications.slack.*.*.mention",
		"notifications.slack.*.C12345678.>",
		"notifications.legion.acme.controller",
	} {
		req := controllerInboundRegistration(t, sessionID, topic)
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(req)))
		var got struct {
			Reason  string   `json:"reason"`
			Refused []string `json:"refused"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode registration for %s: %v", topic, err)
		}
		if answer.Code != http.StatusForbidden || got.Reason != "topic_not_in_project" || !slices.Equal(got.Refused, []string{topic}) {
			t.Errorf("registration for %s returned %d %s, want the topic refusal naming only that topic", topic, answer.Code, answer.Body.String())
		}
	}

	control := "ses_ordinary_topic_registration"
	topic := "notifications.dispatch.issue.ACME-41.>"
	rig.subscribe(t, controllerInboundRegistration(t, control, topic))
	if got := rig.filters(t, control); !slices.Contains(got, topic) {
		t.Fatalf("ordinary session filters %v, want %s present", got, topic)
	}
}

func TestAControllerKeepsItsAgentSubjectRoleLaneAndMentionTopics(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_controller_allowed_topics"
	const role = "legion-acme-controller"
	const lane = "notifications.role.ACME.legion-acme-controller"
	const mentions = "notifications.slack.*.C12345678.mention"
	const subject = "notifications.slack.T87654321.C12345678.mention"
	const other = "ses_ordinary_slack_mentions"
	controller := startSessionStandIn(t, rig.url, sessionID, answerDone)
	ordinary := startSessionStandIn(t, rig.url, other, answerDone)
	rig.subscribe(t, controllerInboundRegistration(t, other, mentions))
	claimRoles(t, rig.harness.registry, sessionID, role)
	own := contracts.LegacyAgentSubject(sessionID)
	rig.subscribe(t, controllerInboundRegistration(t, sessionID, own, lane, mentions))
	if got := rig.filters(t, sessionID); !slices.Contains(got, own) || !slices.Contains(got, mentions) {
		t.Fatalf("controller filters %v, want own subject %s and mention topic %s", got, own, mentions)
	}
	forged := httptest.NewRecorder()
	body := fmt.Sprintf(`{"topic":%q,"source":"slack","message":"unsigned mention","payload":"{\"event_type\":\"app_mention\",\"user_id\":\"U87654321\"}"}`, subject)
	rig.mux.ServeHTTP(forged, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body)))
	if forged.Code != http.StatusBadRequest {
		t.Errorf("generic publish of a Slack app mention = %d %s; want the webhook-only topic refused", forged.Code, forged.Body.String())
	}
	sendMention := func(key, user, bot string) contracts.Envelope {
		t.Helper()
		item := contracts.SlackEnvelope(contracts.SlackEnvelopeInput{
			EventID: key, TraceID: key,
			Body: map[string]any{
				"team_id": "T87654321", "event_id": key,
				"event": map[string]any{"type": "app_mention", "channel": "C12345678", "user": user, "bot_id": bot, "text": key},
			},
		})
		if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatal(err)
		}
		return item
	}
	bot := sendMention("bot-mention", "U87654321", "B87654321")
	noUser := sendMention("no-user-mention", "", "")
	person := sendMention("person-mention", "U87654321", "")
	controller.noneBefore(t, person)
	frames := ordinary.receive(t, 3)
	if frames[0].item.EventID != bot.EventID || frames[1].item.EventID != noUser.EventID || frames[2].item.EventID != person.EventID {
		t.Fatalf("ordinary subscriber got %v, want bot, absent user and person mentions", frameEvents(frames))
	}
	direct, _ := rig.storeEvent(t, own)
	controller.noneBefore(t, direct)
	row, err := rig.harness.registry.Get(t.Context(), sessionID)
	if err != nil || !slices.Contains(row.Topics, lane) {
		t.Fatalf("controller interest = %+v, %v, want role lane %s", row, err, lane)
	}
	rig.deps.confirmed = newConfirmedRecord(t)
	published := rig.post(t, "/v1/messages/publish", `{"topic":"notifications.role.ACME.legion-acme-controller","source":"agent","source_session":"ses_other_sender","message":"A message to the role."}`)
	var reply struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(published), &reply); err != nil || reply.EventID == "" {
		t.Fatalf("role publish response = %s, %v, want an event ID", published, err)
	}
	if next := controller.receive(t, 1)[0]; next.item.EventID != reply.EventID {
		t.Fatalf("received %s, want role message %s", next.item.EventID, reply.EventID)
	}
}

func TestTheRefusalEndsWhenTheRoleEnds(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_controller_switching_roles"
	const role = "legion-acme-controller"
	const issue = "notifications.dispatch.issue.ACME-41.>"
	const event = "notifications.dispatch.issue.ACME-41.comment.created"
	rig.subscribe(t, controllerInboundRegistration(t, sessionID, issue))
	before, err := rig.consumers.Info(t.Context(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.filters(t, sessionID); !slices.Contains(got, issue) {
		t.Fatalf("before the role claim, filters = %v, want %s present", got, issue)
	}
	requireControllerInterestAudience(t, rig, event, sessionID)
	rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"controller-inbound"}`, sessionID, role))
	if got := rig.filters(t, sessionID); slices.Contains(got, issue) {
		t.Fatalf("role claim returned with filters %v, want no %s", got, issue)
	}
	requireControllerInterestAudience(t, rig, event)
	if row := controllerInterestRow(t, rig, sessionID, ""); !slices.Contains(row.Topics, issue) {
		t.Fatalf("unfiltered administrative read lost the stored follow: %+v", row)
	}
	if row := controllerInterestRow(t, rig, sessionID, event); len(row.Topics) != 0 {
		t.Fatalf("subject-filtered administrative read exposes a suppressed follow: %+v", row)
	}
	const newIssue = "notifications.dispatch.issue.ACME-42.>"
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(controllerInboundRegistration(t, sessionID, issue, newIssue))))
	var refusal struct {
		Refused []string `json:"refused"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil ||
		recorder.Code != http.StatusForbidden || !slices.Equal(refusal.Refused, []string{newIssue}) {
		t.Errorf("request for a saved and a new follow = %d %s; want refusal naming only %s", recorder.Code, recorder.Body.String(), newIssue)
	}
	recorder = httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(controllerInboundRegistration(t, sessionID, issue))))
	var heartbeat struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &heartbeat); err != nil ||
		recorder.Code != http.StatusOK || !slices.ContainsFunc(heartbeat.Warnings, func(w string) bool {
		return strings.Contains(w, issue) && strings.Contains(w, "muted")
	}) {
		t.Errorf("heartbeat with a saved follow = %d %s; want 200 with a warning that it is muted", recorder.Code, recorder.Body.String())
	}
	if got := rig.filters(t, sessionID); slices.Contains(got, issue) || slices.Contains(got, newIssue) {
		t.Fatalf("heartbeat restored an ambient filter while the controller claim stood: %v", got)
	}
	denied := rig.store(t, event)
	marker := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	controllerInboundNext(t, rig, sessionID, marker)
	rig.post(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":"another-process"}`, sessionID, contracts.RoleTopicPrefix+role))
	if got := rig.filters(t, sessionID); slices.Contains(got, issue) {
		t.Fatalf("the wrong process restored %s while the controller claim stood: %v", issue, got)
	}

	rig.post(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":"controller-inbound"}`, sessionID, contracts.RoleTopicPrefix+role))
	after, err := rig.consumers.Info(t.Context(), sessionID)
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("consumer after release = %+v, %v, want original creation %s", after, err, before.Created)
	}
	if got := rig.filters(t, sessionID); !slices.Contains(got, issue) {
		t.Fatalf("after role release, filters = %v, want %s present without re-registering", got, issue)
	}
	allowed := rig.store(t, event)
	if allowed <= denied {
		t.Fatalf("stream sequence after release = %d, want after rejected sequence %d", allowed, denied)
	}
	controllerInboundNext(t, rig, sessionID, allowed)

	const successor = "ses_controller_successor"
	rig.subscribe(t, controllerInboundRegistration(t, successor, issue))
	rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
	rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, successor, role))
	if got := rig.filters(t, sessionID); !slices.Contains(got, issue) {
		t.Fatalf("the former holder did not regain %s after replacement: %v", issue, got)
	}
	if got := rig.filters(t, successor); slices.Contains(got, issue) {
		t.Fatalf("the successor retained %s after replacement: %v", issue, got)
	}
	requireControllerInterestAudience(t, rig, event, sessionID)
	refuseRoleClaimView(t, rig.harness.registry)
	requireControllerInterestAudience(t, rig, event, sessionID)
	recorder = httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(controllerInboundRegistration(t, "ses_cold_claim_authority", issue))))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("new follow without a role watch or an interest row = %d %s, want 503", recorder.Code, recorder.Body.String())
	}
}

func TestAStoppedInterestDoesNotClearControllerAuthority(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_stopped_controller"
	const role = "legion-acme-controller"
	const topic = "notifications.dispatch.issue.ACME-41.comment.created"
	rig := newRoleClaimRenewalRigOn(t)
	rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
	if _, err := rig.registry.UpsertWithin(t.Context(),
		store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}, nil); err != nil {
		t.Fatal(err)
	}
	rig.clock.Advance(store.InterestReapAllowance(0) + time.Second)
	sweep, err := rig.registry.Reap(t.Context(), func(string) (bool, error) { return false, nil }, func(string) int64 { return 0 }, 0)
	if err != nil || sweep.Stopped != 1 {
		t.Fatalf("stop the gone controller's interest: %+v, %v; want one stopped row", sweep, err)
	}
	row, readable, err := rig.registry.InterestFromLeader(t.Context(), sessionID)
	if err != nil || !readable || !row.Stopped || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("stopped interest = %+v, %t, %v; want the ambient follow and no role marker", row, readable, err)
	}
	if err := controllerFramePermission(t.Context(), rig.registry, sessionID, topic, false); !errors.Is(err, errControllerFrameRefused) {
		t.Fatalf("control: the watch saw the standing controller claim, but the frame returned %v", err)
	}
	refuseRoleClaimView(t, rig.registry)
	if err := controllerFramePermission(t.Context(), rig.registry, sessionID, topic, false); !errors.Is(err, store.ErrRoleViewNotReady) {
		t.Fatalf("frame for the stopped row with no role watch = %v; want unknown authority, not permission", err)
	}
}

func requireControllerInterestAudience(t *testing.T, rig *sessionConsumerRig, subject string, want ...string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/interests/?subject="+url.QueryEscape(subject), nil))
	var rows []struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); recorder.Code != http.StatusOK || err != nil {
		t.Fatalf("audience of %s = %d %s (%v)", subject, recorder.Code, recorder.Body.String(), err)
	}
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.SessionID)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("audience of %s = %v, want %v", subject, got, want)
	}
}

func controllerInterestRow(t *testing.T, rig *sessionConsumerRig, sessionID, subject string) (row struct {
	Topics []string `json:"topics"`
}) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/interests/"+sessionID+"?subject="+url.QueryEscape(subject), nil))
	if err := json.Unmarshal(recorder.Body.Bytes(), &row); recorder.Code != http.StatusOK || err != nil {
		t.Fatalf("interest read for %s = %d %s (%v)", sessionID, recorder.Code, recorder.Body.String(), err)
	}
	return row
}

func controllerInboundNext(t *testing.T, rig *sessionConsumerRig, sessionID string, want uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID))
	if err != nil {
		t.Fatal(err)
	}
	defer pull.Stop()
	msg, err := pull.Next(ctx)
	if err != nil || msg.StreamSeq != want {
		t.Fatalf("next message for %s = %d, %v, want sequence %d", sessionID, msg.StreamSeq, err, want)
	}
	if err := msg.Ack(); err != nil {
		t.Fatal(err)
	}
}

func TestAStaleRelayDoesNotReplayAnIssueToANewController(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	const sessionID = "ses_controller_stale_relay"
	const issue = "notifications.dispatch.issue.ACME-41.comment.created"
	rig.subscribe(t, controllerInboundRegistration(t, sessionID, issue))
	peer := newSessionConsumerRigOn(t, relayRigClient(t, rig.url), rig.url)

	ctx := testwait.Context(t)
	run := &relayRun{sessionID: sessionID}
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID))
	if err != nil {
		t.Fatal(err)
	}
	defer pull.Stop()
	rig.storeEvent(t, issue)
	allowed, err := pull.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.relays.publishFrame(ctx, run, allowed, rig.streamID(t), false, "", ""); err != nil {
		t.Fatalf("ordinary session's control frame: %v", err)
	}
	if got := standIn.receive(t, 1)[0].seq; got != allowed.StreamSeq {
		t.Fatalf("ordinary session got sequence %d, want %d", got, allowed.StreamSeq)
	}
	if err := allowed.Ack(); err != nil {
		t.Fatal(err)
	}

	rig.storeEvent(t, issue)
	stale, err := pull.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rig.harness.registry.RoleClaimCache().StopWatch()
	peer.post(t, "/v1/roles/set", `{"session_id":"ses_controller_stale_relay","role":"legion-acme-controller"}`)
	if got := rig.relays.publishFrame(ctx, run, stale, rig.streamID(t), false, "", ""); !errors.Is(got, errControllerFrameRefused) {
		t.Fatalf("a frame pulled before the role grant was not refused after it: %v", got)
	}
	peer.post(t, "/v1/interests/unsubscribe", `{"session_id":"ses_controller_stale_relay","client_instance_id":"some-other-process"}`)
	if got := rig.relays.publishFrame(ctx, run, stale, rig.streamID(t), false, "", ""); !errors.Is(got, errControllerFrameRefused) {
		t.Fatalf("a frame pulled before the role grant was not refused after it: %v", got)
	}
	mention := contracts.SlackEnvelope(contracts.SlackEnvelopeInput{
		EventID: "unfollowed-mention", TraceID: "unfollowed-mention",
		Body: map[string]any{
			"team_id": "T87654321", "event_id": "unfollowed-mention",
			"event": map[string]any{"type": "app_mention", "channel": "C12345678", "user": "U87654321", "text": "not a requested mention"},
		},
	})
	staleMention := bus.SessionMessage{Subject: mention.Topic, Data: marshalListenerEnvelope(t, mention), StreamSeq: stale.StreamSeq}
	if got := rig.relays.publishFrame(ctx, run, staleMention, rig.streamID(t), false, "", ""); !errors.Is(got, errControllerFrameRefused) {
		t.Fatalf("a Slack mention that the controller did not follow passed the stale relay: %v", got)
	}
	marker, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	msg := bus.SessionMessage{Subject: marker.Topic, Data: marshalListenerEnvelope(t, marker), StreamSeq: seq}
	if err := rig.relays.publishFrame(ctx, run, msg, rig.streamID(t), false, "", ""); err != nil {
		t.Fatalf("controller's direct frame: %v", err)
	}
	standIn.noneBefore(t, marker)
}

func controllerInboundRegistration(t *testing.T, sessionID string, topics ...string) string {
	t.Helper()
	encoded, err := json.Marshal(topics)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":%s,"delivery":{"consumer":true,"epoch":"controller-inbound"}}`, sessionID, encoded)
}

func TestAnExpiredKeptMessageOfAControllerReachesNoController(t *testing.T) {
	t.Parallel()
	testExpiredKeptControllerInbound(t, true)
}

func TestAnExpiredKeptMessageOfAnAgentStillReachesItsSender(t *testing.T) {
	t.Parallel()
	testExpiredKeptControllerInbound(t, false)
}

func testExpiredKeptControllerInbound(t *testing.T, controller bool) {
	t.Helper()
	rig := newHourRig(t)
	const role = "inbound-expiry-destination"
	const sender = "ses_controller_inbound_expiry_sender"
	if controller {
		claimRoles(t, rig.listeners[0].harness.registry, sender, "legion-acme-controller")
	}
	copy := rig.keep(role, listenerCopy(role, sender, "This message has no holder."))
	rig.holdClock(copy.stored.Add(time.Hour + time.Minute))
	rig.sweep()
	rig.waitPassed(role, copy.sequence)
	rig.waitReported(role, hourDropLine, 1)
	letters := rig.deadLetters(sender, copy.item.EventID)
	wantLetters := 1
	if controller {
		wantLetters = 0
	}
	if len(letters) != wantLetters {
		t.Fatalf("controller claim = %t, dead letters = %v", controller, letters)
	}
	if drops := rig.lines(hourDropLine, map[string]any{"role": role, "event_id": copy.item.EventID, "source_session": sender}); len(drops) != 1 {
		t.Fatalf("drop log records for %s = %d, want one", copy.item.EventID, len(drops))
	}
	if dropped := rig.count(hourExpired); dropped != 1 {
		t.Fatalf("expired copy count = %d, want 1", dropped)
	}
}

func TestAControllerDropResumedFromTheCursorStillHasARecord(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "inbound-cursor-destination"
	const sender = "ses_controller_inbound_cursor_sender"
	claimRoles(t, rig.listeners[0].harness.registry, sender, "legion-acme-controller")
	copy := rig.keep(role, listenerCopy(role, sender, "An earlier drain rejected the delivery mode."))
	writeCursor(t, rig.client(), role, bus.KeptRoleCursor{Claiming: copy.sequence, DeadLetter: "delivery_mode"}, 0)
	rig.holdClock(copy.stored.Add(time.Hour + time.Minute))
	rig.sweep()
	rig.waitPassed(role, copy.sequence)
	if letters := rig.deadLetters(sender, copy.item.EventID); len(letters) != 0 {
		t.Errorf("controller received a dead letter: %v", letters)
	}
	if dropped := rig.lines("listener dropped a kept role message without waking its controller sender",
		map[string]any{"role": role, "event_id": copy.item.EventID, "source_session": sender, "reason": "delivery_mode"}); len(dropped) != 1 {
		t.Fatalf("resumed drop %s produced %d records naming its delivery-mode failure; want one", copy.item.EventID, len(dropped))
	}
}
