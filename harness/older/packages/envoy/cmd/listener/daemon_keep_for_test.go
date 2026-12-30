package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const daemonSession = "legion-daemon:EXAMPLE"

func TestADaemonsTokenAsksForAKeepTime(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-keeping-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	publish := func(t *testing.T, token string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"message": "a notice for the role's next holder", "keep_for": "60m", "source_session": daemonSession}
		for key, value := range fields {
			if value == nil {
				delete(body, key)
				continue
			}
			body[key] = value
		}
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, messageJSON(t, body, nil)))
		return recorder
	}
	topic := func(role string) map[string]any { return map[string]any{"topic": contracts.RoleTopicPrefix + role} }
	with := func(fields map[string]any, key string, value any) map[string]any {
		fields[key] = value
		return fields
	}
	kept := func(t *testing.T, role string) (bus.StoredMessage, bool) {
		t.Helper()
		stored, err := rig.deps.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleForSubject(time.Hour, role))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return bus.StoredMessage{}, false
		}
		if err != nil {
			t.Fatalf("read role %s's 60-minute kept lane: %v", role, err)
		}
		return stored, true
	}
	refused := func(t *testing.T, answer *httptest.ResponseRecorder, status int, field, role string) {
		t.Helper()
		requireFieldRefusal(t, answer, status, field)
		if _, ok := kept(t, role); ok {
			t.Fatalf("role %s's 60-minute lane holds a copy after a refused keep time", role)
		}
		assertNothingKept(t, rig.deps.client, role)
	}

	t.Run("the daemon's notice is kept for the time it asks", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon"
		answer := publish(t, daemonToken, topic(role))
		var body hourAnswer
		if err := json.Unmarshal(answer.Body.Bytes(), &body); answer.Code != http.StatusAccepted || err != nil || !body.Kept {
			t.Fatalf("the daemon's publish with keep_for 60m = %d %s (%v), want 202 kept", answer.Code, answer.Body.String(), err)
		}
		stored, ok := kept(t, role)
		if !ok || stored.Keep.For != time.Hour {
			t.Fatalf("role %s's 60-minute lane holds %+v (%t), want the daemon's notice kept for an hour", role, stored.Keep, ok)
		}
	})
	t.Run("the daemon's keep time takes no source dispatch", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon-as-dispatch"
		refused(t, publish(t, daemonToken, with(topic(role), "source", "dispatch")), http.StatusBadRequest, "source", role)
	})
	t.Run("the daemon's keep time is held to Envoy's hour", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon-past-the-hour"
		refused(t, publish(t, daemonToken, with(topic(role), "keep_for", "61m")), http.StatusBadRequest, "keep_for", role)
	})
	t.Run("the daemon's keep time reaches no other project's role", func(t *testing.T) {
		const role = "legion-other-keep-for-daemon"
		refused(t, publish(t, daemonToken, topic(role)), http.StatusForbidden, "keep_for", role)
	})
	t.Run("the daemon's keep time with no sender session tells nobody and is refused", func(t *testing.T) {
		const role = "legion-example-keep-for-daemon-untold"
		answer := publish(t, daemonToken, with(topic(role), "source_session", nil))
		if answer.Code != http.StatusNotFound {
			t.Fatalf("the daemon's publish with keep_for and no source_session = %d %s, want 404: its copy would end telling no one", answer.Code, answer.Body.String())
		}
		if _, ok := kept(t, role); ok {
			t.Fatalf("role %s's 60-minute lane holds a copy of a publish no sender would hear the end of", role)
		}
		assertNothingKept(t, rig.deps.client, role)
	})
	for token := range controls {
		t.Run("a keep time under "+token+" is refused", func(t *testing.T) {
			role := "keep-for-control-" + token
			refused(t, publish(t, token, with(topic(role), "source_session", nil)), http.StatusForbidden, "keep_for", role)
		})
	}
}

func TestADaemonsKeptCopyEndsWithItsOwnDeadLetter(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	listener := rig.listeners[0]
	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), rig.client().Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	caller := ciphertokentest.NewCaller(t)
	const daemonToken = "access-token-of-the-keeping-daemon"
	broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", caller.JKT()))
	mux := messageRoutesMux(t, listener.route, newClusterIssuer(t), tokens)
	rig.moveClock(0)

	const role = "legion-example-keep-for-daemon-end"
	body := mustJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "message": "a notice for the role's next holder",
		"keep_for": "60m", "source_session": daemonSession})
	answer := httptest.NewRecorder()
	mux.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", daemonToken, string(body)))
	var kept hourAnswer
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted || !kept.Kept {
		t.Fatalf("the daemon's publish with keep_for 60m = %d %s (%v), want 202 kept", answer.Code, answer.Body.String(), err)
	}
	copies := rig.stored("notifications.envoy.kept.for.60.role." + role)
	if len(copies) != 1 {
		t.Fatalf("the 60-minute lane holds %d copies, want the daemon's one", len(copies))
	}
	rig.settle(role)
	rig.holdClock(copies[0].Time.Add(time.Hour + time.Minute))
	sweepAgain(t, listener.cfg, newKeptRoleSweep())

	if notices := rig.expiryNotices(role); len(notices) != 0 {
		t.Fatalf("the expiry subject holds %d notices for the daemon's copy, want none: Dispatch answers for no copy of a daemon's", len(notices))
	}
	if letters := rig.deadLetters(daemonSession, kept.EventID); len(letters) != 1 {
		t.Fatalf("%s's report subject holds %d dead letters of event %s, want one: the copy is the daemon's own", daemonSession, len(letters), kept.EventID)
	}
	drops := rig.lines(hourDropLine, map[string]any{"role": role})
	if len(drops) != 1 || drops[0]["level"] != "WARN" || drops[0]["kept_by"] != "listener" || drops[0]["source_session"] != daemonSession {
		t.Fatalf("the drop lines are %v, want one at WARN kept by the listener for sender %s", drops, daemonSession)
	}
	if untold := rig.count(hourExpiredUnaccounted); untold != 0 {
		t.Fatalf("%s is %d, want 0: the daemon's session is told of the copy's end", hourExpiredUnaccounted, untold)
	}
}

func controllerRetentionPublishers(t *testing.T, listener *hourListener, sender string) (
	agent func(role, text, key string) listenerwire.PublishResponse,
	dispatch func(role string) listenerwire.PublishResponse,
) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-of-role-sender"
	broker.Says(token, sessionAnswer(sender, "ada@example.com", caller.JKT()))
	issuer := newClusterIssuer(t)
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	mux := messageRoutesMux(t, listener.route, issuer, listenerBrokerTokens(t, broker))
	dispatchToken := issuer.token(t, rigDispatchPrincipal)
	kept := func(role string, answer *httptest.ResponseRecorder) listenerwire.PublishResponse {
		t.Helper()
		var receipt listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &receipt); err != nil || answer.Code != http.StatusAccepted || !receipt.Kept || receipt.EventID == "" {
			t.Fatalf("publish to vacant role %s returned %d %s (%v), want 202 kept with an event ID", role, answer.Code, answer.Body.String(), err)
		}
		return receipt
	}
	agent = func(role, text, key string) listenerwire.PublishResponse {
		t.Helper()
		fields := roleMessage(role, sender, text)
		fields["idempotency_key"] = key
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, string(mustJSON(t, fields))))
		return kept(role, answer)
	}
	dispatch = func(role string) listenerwire.PublishResponse {
		t.Helper()
		return kept(role, postMessage(mux, "publish", dispatchToken, mustJSON(t, dispatchRolePublish(role))))
	}
	return agent, dispatch
}

func controllerRetentionCopy(rig *hourRig, role, eventID string) (laneCopy, string) {
	rig.t.Helper()
	for _, stored := range rig.stored("notifications.envoy.kept.for.180.role." + role) {
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			rig.t.Fatalf("decode copy at %d of role %s: %v", stored.Sequence, role, err)
		}
		if item.EventID == eventID {
			return laneCopy{sequence: stored.Sequence, stored: stored.Time, item: item}, "notifications.envoy.kept.for.180.cursor." + role
		}
	}
	return rig.copyOf(role, eventID), bus.KeptRoleCursorSubject(role)
}

func assertControllerRetentionPassed(rig *hourRig, role, cursorSubject string, held laneCopy) {
	rig.t.Helper()
	cursor, err := rig.client().ReadKeptRoleCursorAt(rig.ctx, role, cursorSubject)
	if err != nil || cursor.Cursor.Kept < held.sequence || cursor.Cursor.Claiming != 0 {
		rig.t.Fatalf("cursor %s = %+v (%v), want it past copy %d with no claim outstanding", cursorSubject, cursor.Cursor, err, held.sequence)
	}
}

func TestADirectMessageToAControllerSurvivesAnOrdinaryRolesExpiry(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const sender, controllerSession = "ses_role_sender", "ses_role_controller"
	const controllerRole, ordinaryRole = "legion-tt-controller", "legion-tt-tt-1-implementer"
	const controllerKey = "direct-to-controller"
	const controllerText = "One message addressed directly to the controller"
	publishAgent, publishDispatch := controllerRetentionPublishers(t, rig.listeners[0], sender)
	senderFrames := rig.senderReceives(sender)
	ordinary := rig.copyOf(ordinaryRole, publishAgent(ordinaryRole, "One message addressed to the unheld implementer", "direct-to-implementer").EventID)
	receipt := publishAgent(controllerRole, controllerText, controllerKey)
	controller, cursorSubject := controllerRetentionCopy(rig, controllerRole, receipt.EventID)
	dispatch := rig.copyOf(controllerRole, publishDispatch(controllerRole).EventID)
	if controller.sequence >= dispatch.sequence {
		t.Fatalf("the direct copy at %d must precede the Dispatch post at %d", controller.sequence, dispatch.sequence)
	}
	rig.settle(controllerRole)
	rig.settle(ordinaryRole)
	at := dispatch.stored.Add(time.Hour + time.Minute)
	rig.holdClock(at)
	rig.sweep()
	rig.waitDeadLetter(ordinary)
	rig.waitPassed(ordinaryRole, ordinary.sequence)
	if letters := rig.deadLetters(sender, controller.item.EventID); len(letters) != 0 {
		t.Fatalf("the directly addressed controller copy %s expired with the ordinary copy %s: %+v",
			controller.item.EventID, ordinary.item.EventID, letters)
	}
	notices := rig.expiryNotices(controllerRole)
	assertDeliveryNoticeOf(t, notices, controllerRole, dispatch, false)
	if notice := notices[0].notice; notice.KeepFor != "" || notice.DroppedAt != at.UnixMilli() {
		t.Fatalf("the Dispatch post's expiry notice is %+v, want the default keep ending by the sweep at %v", notice, at)
	}
	rig.waitPassed(controllerRole, dispatch.sequence)
	letters := rig.deadLetters(sender, ordinary.item.EventID)
	if len(letters) != 1 || !strings.Contains(letters[0].Payload, hourExpiryExplained) {
		t.Fatalf("ordinary role expiry left %+v for %s, want one dead letter with the hour explanation", letters, ordinary.item.EventID)
	}
	senderFrames.receivedDeadLetter(t, letters[0], ordinary)
	rig.checkNoLateExpiryDelivery(ordinaryRole, "ses_role_late_implementer")

	repeat := publishAgent(controllerRole, controllerText, controllerKey)
	wantUntil := controller.stored.Add(3 * time.Hour).UnixMilli()
	if !repeat.Duplicate || repeat.EventID != receipt.EventID || repeat.DedupeKey != receipt.DedupeKey ||
		repeat.PayloadSummary != receipt.PayloadSummary || receipt.KeptUntil != wantUntil || repeat.KeptUntil != wantUntil {
		t.Fatalf("the original and repeated receipts are %+v and %+v, want the original event and its kept_until %d in the duplicate receipt", receipt, repeat, wantUntil)
	}
	if cursorSubject != "notifications.envoy.kept.for.180.cursor."+controllerRole {
		t.Fatalf("the direct controller copy used cursor %s, want its 180-minute cursor", cursorSubject)
	}
	rig.settle(controllerRole)
	controllerFrames := startStandIn(t, rig.uri, controllerSession)
	rig.claim(rig.listeners[1], controllerSession, controllerRole, liveRoleActEntry)
	if got := expectFrames(t, controllerFrames, 1)[0]; got.EventID != controller.item.EventID || got.KeptAt == nil || *got.KeptAt != controller.stored.UnixMilli() {
		t.Fatalf("the late controller received %+v, want original event %s kept at %v", got, controller.item.EventID, controller.stored)
	}
	rig.settle(controllerRole)
	assertControllerRetentionPassed(rig, controllerRole, cursorSubject, controller)
	rig.sweep()
	if got := rig.envelopesOn(contracts.LegacyAgentSubject(controllerSession)); len(got) != 1 || got[0].EventID != controller.item.EventID {
		t.Fatalf("the controller's subject holds %+v, want its direct message once", got)
	}
	assertDeliveryNoticeOf(t, rig.expiryNotices(controllerRole), controllerRole, dispatch, false)
	noFurtherFrame(t, rig.client().Conn, controllerSession, controllerFrames)
}

func TestAProjectQualifiedDirectControllerMessageGetsTheLongerKeep(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "legion-tt-controller"
	publishAgent, _ := controllerRetentionPublishers(t, rig.listeners[0], "ses_role_sender")
	receipt := publishAgent("TT."+role, "Direct message to the project's controller", "qualified-controller")
	held, _ := controllerRetentionCopy(rig, role, receipt.EventID)
	if want := held.stored.Add(3 * time.Hour).UnixMilli(); receipt.KeptUntil != want {
		t.Fatalf("the project-qualified controller receipt keeps until %d, want %d", receipt.KeptUntil, want)
	}
}

func TestAnUnclaimedDirectControllerCopyTellsItsSenderWhenThreeHoursEnd(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const sender, role = "ses_role_sender", "legion-rr-controller"
	publishAgent, _ := controllerRetentionPublishers(t, rig.listeners[0], sender)
	senderFrames := rig.senderReceives(sender)
	receipt := publishAgent(role, "One message whose controller remains vacant", "unclaimed-controller")
	held, cursorSubject := controllerRetentionCopy(rig, role, receipt.EventID)
	rig.settle(role)
	deadline := held.stored.Add(3 * time.Hour)
	rig.holdClock(deadline.Add(-time.Nanosecond))
	rig.sweep()
	if letters := rig.deadLetters(sender, receipt.EventID); len(letters) != 0 {
		t.Fatalf("the direct controller copy ended before its three-hour deadline: %+v", letters)
	}
	rig.holdClock(deadline.Add(time.Nanosecond))
	rig.sweep()
	assertControllerRetentionPassed(rig, role, cursorSubject, held)
	rig.sweep()
	letters := rig.deadLetters(sender, receipt.EventID)
	if len(letters) != 1 {
		t.Fatalf("the vacant controller's copy %s left %d dead letters after its deadline, want one", receipt.EventID, len(letters))
	}
	const wantSummary = "Envoy dropped your message to role legion-rr-controller: Envoy found no live session that holds the role after its three hours ended."
	const wantExplanation = "Envoy found no live session that holds the role after the three hours ended."
	if letters[0].PayloadSummary != wantSummary || !strings.Contains(letters[0].Payload, wantExplanation) {
		t.Fatalf("the controller's expiry reports the wrong retention period: %s\n%s", letters[0].PayloadSummary, letters[0].Payload)
	}
	senderFrames.receivedDeadLetter(t, letters[0], held)
	if notices, expired := rig.expiryNotices(role), rig.count(hourExpired); len(notices) != 0 || expired != 1 {
		t.Fatalf("the sender's copy left %+v Dispatch notices and %d listener-owned expiries, want no notices and one listener-owned expiry", notices, expired)
	}
}
