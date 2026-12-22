package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	withdrawalProject    = "EXAMPLE"
	withdrawalDaemon     = "legion-daemon:EXAMPLE"
	withdrawalDaemonAuth = "controller-withdrawal-daemon"
	withdrawalAgent      = "ses_withdrawal_agent"
	withdrawalAgentAuth  = "controller-withdrawal-agent"
	withdrawalPublish    = "/v1/messages/publish"
	withdrawalSend       = "/v1/messages/send"
	withdrawalPath       = "/v1/messages/withdraw"
	withdrawalTickKey    = "legion-outbox:41:1796011200000000"
	withdrawalStallKey   = "legion-outbox:42:1796011200000000"
)

type controllerWithdrawalRig struct {
	*brokerRig
	role string
}

func newControllerWithdrawalRig(t *testing.T) *controllerWithdrawalRig {
	t.Helper()
	rig := newBrokerRig(t)
	rig.deps.confirmed = newConfirmedRecord(t)
	rig.deps.delivery.takeoverFaults = &takeoverFaultHooks{}
	withdrawals, err := openMessageWithdrawals(testwait.Context(t), rig.deps.client, 1)
	if err != nil {
		t.Fatalf("open the message withdrawal bucket: %v", err)
	}
	rig.deps.delivery.withdrawals = withdrawals
	jkt := rig.caller.JKT()
	rig.broker.Says(withdrawalDaemonAuth, daemonAnswer(withdrawalProject, "daemon@example.com", jkt))
	agent := sessionAnswer(withdrawalAgent, "agent@example.com", jkt)
	agent.ProjectScope, agent.Projects = ciphertoken.ProjectScopeNamed, []string{withdrawalProject}
	rig.broker.Says(withdrawalAgentAuth, agent)
	return &controllerWithdrawalRig{brokerRig: rig, role: contracts.ControllerRoleToken("example")}
}

func (r *controllerWithdrawalRig) claim(t *testing.T, holder string) {
	t.Helper()
	if err := r.deps.sessions.Put(holder, session.SessionEntry{
		MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"},
	}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	// The predecessor must have a known consumer floor even though no process reads its inbox.
	subjects := []string{contracts.LegacyAgentSubject(holder)}
	if _, err := r.deps.consumers.consumers.Ensure(testwait.Context(t), holder, subjects, 1); err != nil {
		t.Fatalf("create %s's unread inbox: %v", holder, err)
	}
	loopback := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.Host = "127.0.0.1:9020"
		r.open.ServeHTTP(w, req)
	})
	grantRoleClaim(t, loopback, holder, r.role, "", false)
	awaitKeptHandoversIdle(t, r.deps.delivery, r.role)
}

func (r *controllerWithdrawalRig) stageTakeover(t *testing.T, previous, holder string) {
	t.Helper()
	cfg := r.deps.delivery
	// Stop between the takeover's copy and the retained drain so the next claim cannot
	// pass by checking only the predecessor's inbox.
	setTakeoverFaults(t, *cfg, takeoverFaultSet{skipClaimHandover: func(role string) bool { return role == r.role }})
	r.claim(t, holder)
	cfg.takeoverFaults.set.Store(nil)
	ctx := testwait.Context(t)
	records, err := cfg.client.TakeoverRecords(ctx, r.role)
	if err != nil {
		t.Fatalf("read takeover records for %s: %v", r.role, err)
	}
	for _, record := range records {
		if record.Record.Previous == previous {
			if _, err := runTakeoverPasses(ctx, *cfg, []bus.StoredTakeoverRecord{record}); err != nil {
				t.Fatalf("copy unread frames from %s: %v", previous, err)
			}
			return
		}
	}
	t.Fatalf("claim of %s by %s wrote no takeover record for %s", r.role, holder, previous)
}

func withdrawalJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func withdrawalEvent(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	event := eventIDOf(response.Body.Bytes())
	if response.Code != http.StatusOK || event == "" {
		t.Fatalf("%s: status %d, body %s; want 200 with event_id", what, response.Code, response.Body)
	}
	return event
}

func withdrawalNoticePayload(t *testing.T, kind, key string) string {
	t.Helper()
	return withdrawalJSON(t, map[string]string{"kind": kind, "origin": "daemon", "class": "wake", "key": key})
}

func (r *controllerWithdrawalRig) notice(t *testing.T, kind, key string) string {
	t.Helper()
	body := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{
			Message: kind, Payload: new(withdrawalNoticePayload(t, kind, key)), DedupeKey: key, Handoff: new(false),
		},
		Topic: contracts.RoleTopicPrefix + r.role,
		Keep:  new(false),
	}
	return withdrawalEvent(t, kind, r.send(t, withdrawalDaemonAuth, withdrawalPublish, withdrawalJSON(t, body)))
}

func (r *controllerWithdrawalRig) agentPublish(t *testing.T, key, copiedPayload string) string {
	t.Helper()
	body := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{
			Message: "agent message", Payload: &copiedPayload, SourceSession: withdrawalAgent, DedupeKey: key,
		},
		Topic: contracts.RoleTopicPrefix + r.role,
	}
	return withdrawalEvent(t, "agent publish", r.send(t, withdrawalAgentAuth, withdrawalPublish, withdrawalJSON(t, body)))
}

func (r *controllerWithdrawalRig) withdraw(t *testing.T, token, role string, keys ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.send(t, token, withdrawalPath, withdrawalJSON(t, map[string]any{"role": role, "keys": keys}))
}

func withdrawalStatus(t *testing.T, call string, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Errorf("%s: /v1/messages/withdraw returned %d %s; want %d", call, response.Code, response.Body, want)
	}
}

func (r *controllerWithdrawalRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	messages, err := readStoredFrom(testwait.Context(t), r.deps.client, subject, 1)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	return messages
}

func withdrawalFrame(t *testing.T, messages []bus.StoredMessage, event string) bus.StoredMessage {
	t.Helper()
	var found bus.StoredMessage
	for _, message := range messages {
		if eventIDOf(message.Data) == event {
			if found.Sequence != 0 {
				t.Fatalf("event %s has two copies on %s", event, message.Subject)
			}
			found = message
		}
	}
	if found.Sequence == 0 {
		t.Fatalf("event %s has no stored copy among %d frames", event, len(messages))
	}
	return found
}

func withdrawalCount(t *testing.T, messages []bus.StoredMessage, name, event string, want int) {
	t.Helper()
	var count int
	for _, message := range messages {
		if eventIDOf(message.Data) == event {
			count++
		}
	}
	if count != want {
		t.Errorf("successor inbox: %s (event %s) has %d copies, want %d", name, event, count, want)
	}
}

func withdrawalOrigin(t *testing.T, frame bus.StoredMessage, key, session string) {
	t.Helper()
	gotKey, _ := exactField(t, frame.Data, "origin_key")
	gotSession, _ := exactField(t, frame.Data, "origin_session")
	if gotKey != key || gotSession != session {
		t.Errorf("%s at sequence %d: authenticated origin = (%q, %q), want (%q, %q)", frame.Subject, frame.Sequence, gotKey, gotSession, key, session)
	}
}

func TestATakeoverHoldsBackOnlyWithdrawnDaemonNotices(t *testing.T) {
	t.Parallel()
	testControllerWithdrawal(t, false)
}

func TestAClaimDrainHoldsBackOnlyWithdrawnDaemonNotices(t *testing.T) {
	t.Parallel()
	testControllerWithdrawal(t, true)
}

func testControllerWithdrawal(t *testing.T, stage bool) {
	t.Helper()
	rig := newControllerWithdrawalRig(t)
	const old, next = "ses_withdrawal_old", "ses_withdrawal_next"
	rig.claim(t, old)
	tick := rig.notice(t, "tick", withdrawalTickKey)
	stall := rig.notice(t, "tree-stalled", withdrawalStallKey)
	const agentKey = "agent-copy-of-tick"
	tickPayload := withdrawalNoticePayload(t, "tick", withdrawalTickKey)
	agent := rig.agentPublish(t, agentKey, tickPayload)

	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	dispatch := apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "listener auth")}, rig.routes)
	bearer := "Bearer " + issuer.token(t, rigDispatchPrincipal)
	// The role mark lets the ordinary addressed send follow the role after its first recipient.
	const sendID = "addressed-without-sending-session"
	sendRequest := listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{Message: "A message to the controller", IdempotencyKey: sendID},
		TargetSession: old,
		Role:          rig.role,
	}
	request := postMessageCallerJSON(withdrawalSend, withdrawalJSON(t, sendRequest))
	request.Header.Set("Authorization", bearer)
	sendResponse := httptest.NewRecorder()
	dispatch.ServeHTTP(sendResponse, request)
	addressed := withdrawalEvent(t, "sessionless addressed send", sendResponse)
	post := dispatchRolePublish(rig.role)
	wrapper := withdrawalEvent(t, "Dispatch wrapper", publishAs(dispatch, []byte(withdrawalJSON(t, post)), bearer))

	topic := contracts.RoleTopicPrefix + rig.role
	oldSubject := contracts.LegacyAgentSubject(old)
	// Use the same original key and payload as the daemon tick. Only the new listener's
	// authenticated stamp can distinguish it from this unstamped frame.
	legacy := contracts.MessageEnvelope(contracts.Message{Text: "Unstamped tick", Payload: &tickPayload}, topic, contracts.RoleForwardDedupePrefix+withdrawalTickKey)
	if err := rig.deps.client.PublishStoredAs(testwait.Context(t), oldSubject, legacy, bus.ForwardMsgID(legacy.EventID, oldSubject)); err != nil {
		t.Fatalf("store the pre-upgrade forward: %v", err)
	}
	feed, err := outbox.Envelope(model.Event{
		ID: 43, Project: withdrawalProject, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor, CreatedAt: time.Now(),
		Payload: model.ControllerFeedEventPayload{Project: withdrawalProject, Text: "A new issue on the board"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	feed.Topic = topic
	feedKey := feed.DedupeKey
	feed.DedupeKey = contracts.RoleForwardDedupePrefix + feedKey
	if err := rig.deps.client.PublishStoredAs(testwait.Context(t), oldSubject, feed, bus.ForwardMsgID(feed.DedupeKey, oldSubject)); err != nil {
		t.Fatalf("store the Dispatch outbox's controller.feed forward: %v", err)
	}

	controls := []struct{ name, event string }{
		{"sessionless addressed send", addressed},
		{"authenticated agent with the tick payload", agent},
		{"Dispatch wrapper", wrapper},
		{"Dispatch controller.feed", feed.EventID},
		{"unstamped pre-upgrade tick with the same key", legacy.EventID},
		{"unwithdrawn tree-stalled", stall},
	}
	input := rig.stored(t, oldSubject)
	withdrawalFrame(t, input, tick)
	legacyForward := withdrawalFrame(t, input, legacy.EventID)
	withdrawalOrigin(t, legacyForward, "", "")
	for _, control := range controls {
		withdrawalFrame(t, input, control.event)
	}
	if stage {
		rig.stageTakeover(t, old, "ses_withdrawal_middle")
		kept := rig.stored(t, bus.KeptRoleSubject(rig.role))
		withdrawalFrame(t, kept, tick)
		withdrawalOrigin(t, withdrawalFrame(t, kept, legacy.EventID), "", "")
		for _, control := range controls {
			withdrawalFrame(t, kept, control.event)
		}
	}

	// Check the inbox before the HTTP status, so an older listener exposes the leaked tick.
	response := rig.withdraw(t, withdrawalDaemonAuth, rig.role, withdrawalTickKey, agentKey,
		"agent."+old+"."+sendID, bus.PublishDedupePrefix+post.IdempotencyKey, feedKey)
	rig.claim(t, next)
	inbox := rig.stored(t, contracts.LegacyAgentSubject(next))
	withdrawalCount(t, inbox, "withdrawn daemon tick", tick, 0)
	for _, control := range controls {
		withdrawalCount(t, inbox, control.name, control.event, 1)
	}
	withdrawalStatus(t, "own daemon", response, http.StatusOK)
	if !stage {
		withdrawalCount(t, rig.stored(t, bus.KeptRoleSubject(rig.role)), "withdrawn daemon tick copied during takeover", tick, 0)
	}
	if response.Code == http.StatusOK {
		var reports int
		for _, report := range storedEnvelopes(t, rig.deps.client, bus.LegionReportSubject(withdrawalProject)) {
			if report.item.SourceEventID == tick {
				reports++
				if report.item.SourceDedupeKey != withdrawalTickKey {
					t.Errorf("withdrawal report key = %q, want original key %q", report.item.SourceDedupeKey, withdrawalTickKey)
				}
			}
		}
		if reports != 1 {
			t.Errorf("daemon's report subject holds %d reports for withdrawn tick %s, want 1", reports, tick)
		}
	}
}

func TestTheOriginSurvivesForwardsAndTakeovers(t *testing.T) {
	t.Parallel()
	rig := newControllerWithdrawalRig(t)
	const a, b, c, d = "ses_origin_a", "ses_origin_b", "ses_origin_c", "ses_origin_d"
	rig.claim(t, a)
	tick := rig.notice(t, "tick", withdrawalTickKey)
	stall := rig.notice(t, "tree-stalled", withdrawalStallKey)
	first := withdrawalFrame(t, rig.stored(t, contracts.LegacyAgentSubject(a)), tick)
	withdrawalOrigin(t, first, withdrawalTickKey, withdrawalDaemon)

	rig.claim(t, b)
	second := withdrawalFrame(t, rig.stored(t, contracts.LegacyAgentSubject(b)), tick)
	withdrawalOrigin(t, second, withdrawalTickKey, withdrawalDaemon)

	rig.stageTakeover(t, b, c)
	kept, err := readStoredFrom(testwait.Context(t), rig.deps.client, bus.KeptRoleSubject(rig.role), second.Sequence+1)
	if err != nil {
		t.Fatalf("read retained copies after the second forward: %v", err)
	}
	last := withdrawalFrame(t, kept, tick)
	withdrawalOrigin(t, last, withdrawalTickKey, withdrawalDaemon)
	withdrawalFrame(t, kept, stall)
	firstKey, _ := exactField(t, first.Data, "dedupe_key")
	lastKey, _ := exactField(t, last.Data, "dedupe_key")
	if lastKey == "" || lastKey == firstKey || lastKey == withdrawalTickKey {
		t.Errorf("takeover kept dedupe_key = %q, want a new copy key distinct from the first forward and original", lastKey)
	}
	response := rig.withdraw(t, withdrawalDaemonAuth, rig.role, withdrawalTickKey)
	rig.claim(t, d)
	inbox := rig.stored(t, contracts.LegacyAgentSubject(d))
	withdrawalCount(t, inbox, "withdrawn daemon tick", tick, 0)
	withdrawalCount(t, inbox, "unwithdrawn tree-stalled", stall, 1)
	withdrawalStatus(t, "own daemon", response, http.StatusOK)
}

func TestAWithdrawalHoldsBackNoFrameOfAnotherSender(t *testing.T) {
	t.Parallel()
	rig := newControllerWithdrawalRig(t)
	const a, b, c = "ses_same_key_a", "ses_same_key_b", "ses_same_key_c"
	rig.claim(t, a)
	tick := rig.notice(t, "tick", withdrawalTickKey)
	rig.claim(t, b)
	// HTTP role publishes to the same holder deduplicate on key. After the first takeover,
	// the tick's copy has a new delivery key, so the agent can publish under the exact original key.
	agent := rig.agentPublish(t, withdrawalTickKey, withdrawalNoticePayload(t, "tick", withdrawalTickKey))
	if agent == tick {
		t.Fatal("the repeat returned the tick's event ID instead of storing the agent's distinct frame")
	}
	input := rig.stored(t, contracts.LegacyAgentSubject(b))
	withdrawalOrigin(t, withdrawalFrame(t, input, tick), withdrawalTickKey, withdrawalDaemon)
	withdrawalOrigin(t, withdrawalFrame(t, input, agent), withdrawalTickKey, withdrawalAgent)
	response := rig.withdraw(t, withdrawalDaemonAuth, rig.role, withdrawalTickKey)
	rig.claim(t, c)
	inbox := rig.stored(t, contracts.LegacyAgentSubject(c))
	withdrawalCount(t, inbox, "withdrawn daemon tick", tick, 0)
	withdrawalCount(t, inbox, "agent publish under the exact same key", agent, 1)
	withdrawalStatus(t, "own daemon", response, http.StatusOK)
}

func TestAClientCannotSetOriginFields(t *testing.T) {
	t.Parallel()
	const target, publishTopic = "ses_origin_target", "notifications.team.withdrawal-origin"
	for _, mode := range []struct {
		name, route, key, subject string
		address                   map[string]string
	}{
		{"publish", withdrawalPublish, "chosen-publish-key", publishTopic, map[string]string{"topic": publishTopic, "dedupe_key": "chosen-publish-key"}},
		{"send", withdrawalSend, "agent.ses_origin_target.chosen-send-id", contracts.LegacyAgentSubject(target), map[string]string{"target_session": target, "idempotency_key": "chosen-send-id"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			rig := newControllerWithdrawalRig(t)
			rig.register(t, target)
			body := mode.address
			body["message"], body["source_session"] = "a message with caller-supplied origin fields", withdrawalAgent
			body["origin_key"], body["origin_session"] = withdrawalTickKey, withdrawalDaemon
			event := withdrawalEvent(t, mode.name, rig.send(t, withdrawalAgentAuth, mode.route, withdrawalJSON(t, body)))
			frame := withdrawalFrame(t, rig.stored(t, mode.subject), event)
			withdrawalOrigin(t, frame, mode.key, withdrawalAgent)
		})
	}
}

func TestOnlyTheProjectsDaemonMayWithdraw(t *testing.T) {
	t.Parallel()
	rig := newControllerWithdrawalRig(t)
	const old, next = "ses_withdrawal_auth_old", "ses_withdrawal_auth_next"
	const foreign = "other-project-daemon"
	const agentKey, foreignKey = "legion-outbox:51:1796011200000000", "legion-outbox:52:1796011200000000"
	rig.broker.Says(foreign, daemonAnswer("OTHER", "daemon@example.com", rig.caller.JKT()))
	rig.claim(t, old)
	tick := rig.notice(t, "tick", withdrawalTickKey)
	protectedFromAgent := rig.notice(t, "tick", agentKey)
	protectedFromForeign := rig.notice(t, "tick", foreignKey)
	deniedAgent := rig.withdraw(t, withdrawalAgentAuth, rig.role, agentKey)
	deniedForeign := rig.withdraw(t, foreign, rig.role, foreignKey)
	wrongRole := rig.withdraw(t, withdrawalDaemonAuth, "legion-example-example-1-architect", foreignKey)
	accepted := rig.withdraw(t, withdrawalDaemonAuth, rig.role, withdrawalTickKey)
	repeat := rig.withdraw(t, withdrawalDaemonAuth, rig.role, withdrawalTickKey)
	rig.claim(t, next)
	inbox := rig.stored(t, contracts.LegacyAgentSubject(next))
	withdrawalCount(t, inbox, "tick withdrawn twice by its daemon", tick, 0)
	withdrawalCount(t, inbox, "tick targeted by the same-project agent", protectedFromAgent, 1)
	withdrawalCount(t, inbox, "tick targeted by another project's daemon", protectedFromForeign, 1)
	withdrawalStatus(t, "same-project agent", deniedAgent, http.StatusForbidden)
	withdrawalStatus(t, "other project's daemon", deniedForeign, http.StatusForbidden)
	withdrawalStatus(t, "own daemon targeting a non-controller role", wrongRole, http.StatusForbidden)
	withdrawalStatus(t, "own daemon", accepted, http.StatusOK)
	withdrawalStatus(t, "own daemon repeating the withdrawal", repeat, http.StatusOK)
}
