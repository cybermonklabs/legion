package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleturn"
)

const (
	roleServiceSender = "ses_role_service_sender"
	roleServiceHolder = "ses_role_service_holder"
	roleServiceRole   = "INFRA.reviewer"
	roleServiceTopic  = contracts.RoleTopicPrefix + roleServiceRole
)

func roleServiceAnswer[T any](t *testing.T, recorder *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var answer T
	if recorder.Code != status {
		t.Fatalf("answer = %d %s, want %d", recorder.Code, recorder.Body.String(), status)
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	return answer
}

func (r *roleServiceRig) settledRolePublish(t *testing.T, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.Until(t, "the role service to settle the publish", func() (*httptest.ResponseRecorder, bool) {
		recorder := r.publish(t, token, body)
		return recorder, recorder.Code != http.StatusServiceUnavailable
	})
}

func requireProtectedCopy(t *testing.T, stored bus.StoredMessage) {
	t.Helper()
	if stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(roleServiceRole) ||
		stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) == "" || stored.Headers.Get(native.HeaderPublicationDigest) == "" {
		t.Fatalf("the copy on %s was written outside the executor's turn: %+v", stored.Subject, stored.Headers)
	}
}

func TestARolePublishAfterTheCutoverReachesItsHolderThroughTheRoleService(t *testing.T) {
	for _, kind := range []config.NATSServiceKind{config.NATSWebhookListener, config.NATSDispatch} {
		t.Run(string(kind), func(t *testing.T) {
			r := newRoleServiceRig(t, kind, true)
			r.serve(t)
			claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, roleServiceRole, nil)
			frames := startStandIn(t, r.adminURL, roleServiceHolder)
			token := r.admit(sessionAnswer(roleServiceSender, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA")

			impostor := r.publish(t, token, roleServiceBody(t, map[string]any{
				"topic": roleServiceTopic, "source_session": "ses_role_service_other", "message": "as another session", "idempotency_key": "review-1",
			}))
			roleServiceAnswer[listenerwire.APIError](t, impostor, http.StatusForbidden)
			r.noCall(t)

			body := func(message string) string {
				return roleServiceBody(t, map[string]any{
					"topic": roleServiceTopic, "source_session": roleServiceSender, "message": message, "idempotency_key": "review-1",
				})
			}
			first := roleServiceAnswer[listenerwire.PublishResponse](t, r.settledRolePublish(t, token, body("please review")), http.StatusOK)
			if first.Holder != roleServiceHolder || first.HolderState != session.Live || first.Kept || first.PayloadSummary != "please review" || first.Topic != roleServiceTopic {
				t.Fatalf("answer = %+v, want the live holder's delivery of this message", first)
			}
			call := r.answeredCall(t)
			if call.caller.Kind != "listener" || call.caller.Identity != "example%2E"+string(kind) {
				t.Fatalf("the send came from %+v, want this listener", call.caller)
			}
			ceiling := &native.CanonicalScope{Scope: "all", Projects: []string{}}
			delegated := &native.VerifiedDelegatedCaller{
				Kind: "session", Identity: roleServiceSender, Session: roleServiceSender,
				Scope: native.CanonicalScope{Scope: "person", Projects: []string{"INFRA"}},
			}
			if want := (native.RoleRequestAuthority{Ceiling: ceiling, Delegated: delegated}); !reflect.DeepEqual(call.request.Authority, want) {
				t.Fatalf("authority = %+v delegating %+v, want the listener's ceiling and the token's session", call.request.Authority, call.request.Authority.Delegated)
			}
			if call.request.PublicationID != "review-1" || call.request.Role != "reviewer" || call.request.Project != "INFRA" || call.request.DeliveryMode != "ordinary" {
				t.Fatalf("send request = %+v", call.request)
			}
			if got := expectFrames(t, frames, 1)[0]; got.EventID != first.EventID || got.PayloadSummary != "please review" || got.SourceSession != roleServiceSender {
				t.Fatalf("the holder got %+v, want event %s", got, first.EventID)
			}
			stored, err := r.owner.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(roleServiceHolder))
			if err != nil {
				t.Fatal(err)
			}
			requireProtectedCopy(t, stored)

			again := roleServiceAnswer[listenerwire.PublishResponse](t, r.settledRolePublish(t, token, body("a second text")), http.StatusOK)
			if !again.Duplicate || again.EventID != first.EventID || again.PayloadSummary != "please review" || again.Holder != roleServiceHolder {
				t.Fatalf("the repeat answered %+v, want the first answer of event %s", again, first.EventID)
			}
			expectFrames(t, frames, 0)
			after, err := r.owner.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(roleServiceHolder))
			if err != nil || after.Sequence != stored.Sequence {
				t.Fatalf("the repeat stored another copy at %d (%v), want only %d", after.Sequence, err, stored.Sequence)
			}
		})
	}
}

func TestARolePublishWithNoLiveHolderAfterTheCutoverKeepsTodaysAnswers(t *testing.T) {
	r := newRoleServiceRig(t, config.NATSWebhookListener, true)
	r.serve(t)
	token := r.admit(sessionAnswer(roleServiceSender, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA", "OPS")
	kept := bus.KeptRoleSubject(roleServiceRole)

	refused := roleServiceAnswer[listenerwire.RoleRefusal](t, r.settledRolePublish(t, token, roleServiceBody(t, map[string]any{
		"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "only now", "idempotency_key": "keep-false", "keep": false,
	})), http.StatusNotFound)
	if refused.Reason != "unclaimed" || refused.Holder != "" {
		t.Fatalf("a publish that keeps nothing was refused %+v, want unclaimed", refused)
	}
	roleServiceAnswer[listenerwire.APIError](t, r.settledRolePublish(t, token, roleServiceBody(t, map[string]any{
		"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "only running", "idempotency_key": "connected", "connected_only": true,
	})), http.StatusConflict)
	unaddressed := roleServiceAnswer[listenerwire.RoleRefusal](t, r.settledRolePublish(t, token, roleServiceBody(t, map[string]any{
		"topic": roleServiceTopic, "message": "from nobody", "idempotency_key": "no-source",
	})), http.StatusNotFound)
	if unaddressed.Reason != "unclaimed" || !strings.Contains(unaddressed.Error, "names no source_session") {
		t.Fatalf("a publish with no source session was refused %+v", unaddressed)
	}
	r.nothingStored(t, kept)

	body := func(message string) string {
		return roleServiceBody(t, map[string]any{
			"topic": roleServiceTopic, "source_session": roleServiceSender, "message": message, "idempotency_key": "kept",
		})
	}
	before := time.Now()
	first := roleServiceAnswer[listenerwire.PublishResponse](t, r.settledRolePublish(t, token, body("for the next holder")), http.StatusAccepted)
	if !first.Kept || first.KeptReason != "unclaimed" || first.Holder != "" || first.PayloadSummary != "for the next holder" {
		t.Fatalf("kept answer = %+v", first)
	}
	if until := time.UnixMilli(first.KeptUntil); until.Before(before.Add(59*time.Minute)) || until.After(time.Now().Add(61*time.Minute)) {
		t.Fatalf("the copy is kept until %s, want one hour from its store", until)
	}
	stored, err := r.owner.client.LastStoredMessage(testwait.Context(t), kept)
	if err != nil {
		t.Fatal(err)
	}
	requireProtectedCopy(t, stored)
	again := roleServiceAnswer[listenerwire.PublishResponse](t, r.settledRolePublish(t, token, body("another text")), http.StatusAccepted)
	if !again.Duplicate || again.EventID != first.EventID || again.KeptUntil != first.KeptUntil || again.PayloadSummary != "for the next holder" {
		t.Fatalf("the repeat answered %+v, want the first kept copy %+v", again, first)
	}

	if err := r.owner.sessions.Put(roleServiceHolder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatal(err)
	}
	const lapsedRole = "OPS.reviewer"
	claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, lapsedRole, nil)
	if err := r.owner.sessions.Delete(testwait.Context(t), roleServiceHolder); err != nil {
		t.Fatal(err)
	}
	lapsed := roleServiceAnswer[listenerwire.RoleRefusal](t, r.settledRolePublish(t, token, roleServiceBody(t, map[string]any{
		"topic": contracts.RoleTopicPrefix + lapsedRole, "source_session": roleServiceSender, "message": "only now", "idempotency_key": "lapsed", "keep": false,
	})), http.StatusNotFound)
	if lapsed.Reason != "holder_lapsed" || lapsed.Holder != roleServiceHolder || lapsed.HolderState != session.Gone {
		t.Fatalf("a publish to a lapsed holder was refused %+v", lapsed)
	}
	r.nothingStored(t, bus.KeptRoleSubject(lapsedRole), contracts.LegacyAgentSubject(roleServiceHolder))
}

func TestARolePublishTheListenerSettlesItselfAsksTheRoleServiceForNothing(t *testing.T) {
	r := newRoleServiceRig(t, config.NATSWebhookListener, true)
	r.respond(t, func(native.RoleServiceCaller, native.VerifiedDelegatedCaller, native.RoleSendRequest) (native.RoleSendAnswer, error) {
		return native.RoleSendAnswer{}, errors.New("not expected")
	}, nil)
	claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, roleServiceRole, []string{"aside"})
	token := r.admit(sessionAnswer(roleServiceSender, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA")
	refused := roleServiceAnswer[listenerwire.CapabilityRefusal](t, r.publish(t, token, roleServiceBody(t, map[string]any{
		"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "turn left", "payload": `{"delivery":{"mode":"steer"}}`,
	})), http.StatusForbidden)
	if refused.Reason != "capability" || refused.Holder != roleServiceHolder {
		t.Fatalf("a mode that the holder does not advertise was refused %+v", refused)
	}
	holder := r.admit(sessionAnswer(roleServiceHolder, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA")
	echo := roleServiceAnswer[listenerwire.PublishResponse](t, r.publish(t, holder, roleServiceBody(t, map[string]any{
		"topic": roleServiceTopic, "source_session": roleServiceHolder, "message": "to myself",
	})), http.StatusOK)
	if echo.Holder != roleServiceHolder {
		t.Fatalf("the holder's own message was answered %+v", echo)
	}
	withFinishedHandoff(t, r.deps)
	handed := roleServiceAnswer[listenerwire.PublishResponse](t, r.publish(t, token, roleServiceBody(t, map[string]any{
		"topic": contracts.RoleTopicPrefix + "INFRA." + finishedLegionRole, "source_session": roleServiceSender, "message": "what did the review find?",
	})), http.StatusOK)
	if handed.Recipient != finishedRoleSession || handed.Kept {
		t.Fatalf("a publish to a stopped agent's role was answered %+v, want a hand-off to its Legion daemon", handed)
	}
	for name, row := range map[string]struct {
		key, payload string
		status       int
	}{
		"past the request bound": {"large", strings.Repeat(`"`, 300_000), http.StatusRequestEntityTooLarge},
		"past the key bound":     {strings.Repeat("k", 4097), "small", http.StatusBadRequest},
	} {
		answer := roleServiceAnswer[listenerwire.APIError](t, r.publish(t, token, roleServiceBody(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + "INFRA.unheld", "source_session": roleServiceSender, "message": "too long", "payload": row.payload, "idempotency_key": row.key,
		})), row.status)
		if answer.Code != "" {
			t.Fatalf("a message %s was answered %+v, want a refusal", name, answer)
		}
	}
	r.noCall(t)
	r.nothingStored(t, contracts.LegacyAgentSubject(roleServiceHolder), bus.KeptRoleSubject(roleServiceRole))
}

func TestTheRoleServicesAnswersKeepTheirHTTPMeaning(t *testing.T) {
	holder := &native.RoleSendHolder{Session: roleServiceHolder, HolderState: "unresponsive"}
	refuse := func(reason string, holder *native.RoleSendHolder) native.RoleSendAnswer {
		return native.RoleSendAnswer{Outcome: "refused", Reason: reason, Holder: holder}
	}
	unavailable := func(reason string, wait uint64) native.RoleSendAnswer {
		return native.RoleSendAnswer{Outcome: "unavailable", Reason: reason, RetryAfterMS: wait}
	}
	for _, row := range []struct {
		name       string
		answer     native.RoleSendAnswer
		rejected   int
		status     int
		code       string
		reason     string
		holder     string
		retryAfter string
	}{
		{name: "unclaimed", answer: refuse("unclaimed", nil), status: 404, reason: "unclaimed"},
		{name: "holder_lapsed", answer: refuse("holder_lapsed", holder), status: 404, reason: "holder_lapsed", holder: roleServiceHolder},
		{name: "session_stopped", answer: refuse("session_stopped", holder), status: 409},
		{name: "lost", answer: refuse("lost", nil), status: 409},
		{name: "sender_mismatch", answer: refuse("sender_mismatch", nil), status: 403},
		{name: "forbidden_caller", answer: refuse("forbidden_caller", nil), status: 403},
		{name: "forbidden_mode", answer: refuse("forbidden_mode", nil), status: 403},
		{name: "too_large", answer: refuse("too_large", nil), status: 413},
		{name: "unavailable", answer: unavailable("", 1000), status: 503, code: "maybe_stored", retryAfter: "1"},
		{name: "mailbox_full", answer: unavailable("mailbox_full", 1000), status: 503, code: "maybe_stored", retryAfter: "1"},
		{name: "sender_rate_limited", answer: unavailable("sender_rate_limited", 2500), status: 429, reason: "sender_rate_limited", retryAfter: "3"},
		{name: "request refused", rejected: 400, status: 400},
		{name: "listener refused", rejected: 403, status: 403},
		{name: "service failed", rejected: 503, status: 503, code: "maybe_stored", retryAfter: "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRoleServiceRig(t, config.NATSWebhookListener, true)
			r.respond(t, func(_ native.RoleServiceCaller, _ native.VerifiedDelegatedCaller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
				if row.rejected != 0 {
					return native.RoleSendAnswer{}, &roleservice.RequestError{Status: row.rejected, Message: "not this one"}
				}
				answer := row.answer
				answer.PublicationID = request.PublicationID
				return answer, nil
			}, nil)
			token := r.admit(sessionAnswer(roleServiceSender, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA")
			recorder := r.publish(t, token, roleServiceBody(t, map[string]any{
				"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "please review", "idempotency_key": "review-1",
			}))
			var body struct{ Code, Reason, Holder string }
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != row.status || body.Code != row.code || body.Reason != row.reason || body.Holder != row.holder || recorder.Header().Get("Retry-After") != row.retryAfter {
				t.Fatalf("answer = %d, Retry-After %q, %s; want %+v", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), row)
			}
			r.nothingStored(t, contracts.LegacyAgentSubject(roleServiceHolder), bus.KeptRoleSubject(roleServiceRole))
		})
	}
}

func TestARolePublishWithNoRoleServiceIsRetryableAndStoresNothing(t *testing.T) {
	r := newRoleServiceRig(t, config.NATSWebhookListener, true)
	claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, roleServiceRole, nil)
	token := r.admit(sessionAnswer(roleServiceSender, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA", "OPS")
	for _, topic := range []string{roleServiceTopic, contracts.RoleTopicPrefix + "OPS.reviewer"} {
		recorder := r.publish(t, token, roleServiceBody(t, map[string]any{
			"topic": topic, "source_session": roleServiceSender, "message": "please review", "idempotency_key": "review-1",
		}))
		answer := roleServiceAnswer[listenerwire.APIError](t, recorder, http.StatusServiceUnavailable)
		if answer.Code != listenerwire.CodeMaybeStored || recorder.Header().Get("Retry-After") != "1" {
			t.Fatalf("answer = %+v, Retry-After %q, want the retryable maybe_stored answer", answer, recorder.Header().Get("Retry-After"))
		}
	}
	r.nothingStored(t, contracts.LegacyAgentSubject(roleServiceHolder), bus.KeptRoleSubject(roleServiceRole), bus.KeptRoleSubject("OPS.reviewer"))
}

func TestARoleSendTheListenerCannotDelegateWritesNothingAfterTheCutover(t *testing.T) {
	r := newRoleServiceRig(t, config.NATSDispatch, true)
	r.respond(t, func(native.RoleServiceCaller, native.VerifiedDelegatedCaller, native.RoleSendRequest) (native.RoleSendAnswer, error) {
		return native.RoleSendAnswer{}, errors.New("not expected")
	}, nil)
	useDispatchPrincipal(r.deps, rigDispatchPrincipal)
	const markedRole = "marked-reviewer"
	claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, roleServiceRole, nil)
	claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, markedRole, nil)
	serve := func(handler http.HandlerFunc, path, principal string, body map[string]any) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(roleServiceBody(t, body)))
		request = request.WithContext(withVerifiedPrincipal(testwait.Context(t), principal))
		recorder := httptest.NewRecorder()
		handler(recorder, request)
		return recorder
	}
	post := map[string]any{"kind": "comment", "id": "123e4567-e89b-42d3-a456-426614174000"}
	for _, row := range []struct {
		name    string
		handler http.HandlerFunc
		path    string
		body    map[string]any
	}{
		{"publish to a held role", publishHandler(r.deps, r.deps.delivery.logger), publishRoute, map[string]any{
			"topic": roleServiceTopic, "source": "dispatch", "message": "a mention", "idempotency_key": "mention-1", "dispatch_post": post}},
		{"publish to an unheld role", publishHandler(r.deps, r.deps.delivery.logger), publishRoute, map[string]any{
			"topic": contracts.RoleTopicPrefix + "OPS.reviewer", "source": "dispatch", "message": "a mention", "idempotency_key": "mention-2", "dispatch_post": post}},
		{"direct send to the holder", sendHandler(r.deps, r.deps.delivery.logger), sendRoute, map[string]any{
			"target_session": roleServiceHolder, "role": markedRole, "source": "dispatch", "message": "a mention", "idempotency_key": "mention-3"}},
		{"direct send to a former holder", sendHandler(r.deps, r.deps.delivery.logger), sendRoute, map[string]any{
			"target_session": "ses_role_service_former", "role": markedRole, "source": "dispatch", "message": "a mention", "idempotency_key": "mention-4"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := serve(row.handler, row.path, rigDispatchPrincipal, row.body)
			answer := roleServiceAnswer[listenerwire.APIError](t, recorder, http.StatusServiceUnavailable)
			if answer.Code != "" || recorder.Header().Get("Retry-After") != "1" {
				t.Fatalf("answer = %+v, Retry-After %q, want the retryable answer of a message never sent", answer, recorder.Header().Get("Retry-After"))
			}
		})
	}
	unverified := serve(publishHandler(r.deps, r.deps.delivery.logger), publishRoute, "", map[string]any{
		"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "no credential", "idempotency_key": "open-1"})
	roleServiceAnswer[listenerwire.APIError](t, unverified, http.StatusForbidden)
	r.noCall(t)
	r.nothingStored(t, contracts.LegacyAgentSubject(roleServiceHolder), contracts.LegacyAgentSubject("ses_role_service_former"),
		bus.KeptRoleSubject(roleServiceRole), bus.KeptRoleSubject("OPS.reviewer"), bus.KeptRoleSubject(markedRole))
}

func TestADaemonsRolePublishIsDelegatedAsItsDaemon(t *testing.T) {
	r := newRoleServiceRig(t, config.NATSWebhookListener, true)
	r.serve(t)
	token := r.admit(daemonAnswer("INFRA", "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopeNamed, "INFRA")
	refused := roleServiceAnswer[listenerwire.RoleRefusal](t, r.settledRolePublish(t, token, roleServiceBody(t, map[string]any{
		"topic": roleServiceTopic, "message": "a notice", "dedupe_key": "legion-outbox:7", "keep": true, "handoff": false,
	})), http.StatusNotFound)
	if refused.Reason != "unclaimed" {
		t.Fatalf("a daemon's notice to an unheld role was refused %+v", refused)
	}
	call := r.answeredCall(t)
	want := &native.VerifiedDelegatedCaller{Kind: "daemon", Identity: "legion-daemon:INFRA", Scope: native.CanonicalScope{Scope: "named", Projects: []string{"INFRA"}}}
	if !reflect.DeepEqual(call.request.Authority.Delegated, want) || call.request.PublicationID != "legion-outbox:7" {
		t.Fatalf("send %q delegates %+v, want %+v", call.request.PublicationID, call.request.Authority.Delegated, want)
	}
	r.nothingStored(t, bus.KeptRoleSubject(roleServiceRole))
}

func TestBeforeTheCutoverARolePublishIsStoredByItsListener(t *testing.T) {
	for _, kind := range []config.NATSServiceKind{config.NATSWebhookListener, config.NATSDispatch} {
		t.Run(string(kind), func(t *testing.T) {
			r := newRoleServiceRig(t, kind, false)
			r.respond(t, func(native.RoleServiceCaller, native.VerifiedDelegatedCaller, native.RoleSendRequest) (native.RoleSendAnswer, error) {
				return native.RoleSendAnswer{}, errors.New("not expected")
			}, nil)
			claimRoleFor(t, r.owner.registry, r.owner.sessions, roleServiceHolder, roleServiceRole, nil)
			frames := startStandIn(t, r.adminURL, roleServiceHolder)
			token := r.admit(sessionAnswer(roleServiceSender, "ada@example.com", r.caller.JKT()), ciphertoken.ProjectScopePerson, "INFRA")
			answer := roleServiceAnswer[listenerwire.PublishResponse](t, r.publish(t, token, roleServiceBody(t, map[string]any{
				"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "please review", "idempotency_key": "review-1",
			})), http.StatusOK)
			if got := expectFrames(t, frames, 1)[0]; answer.Holder != roleServiceHolder || got.EventID != answer.EventID {
				t.Fatalf("the holder got %+v for answer %+v", got, answer)
			}
			r.noCall(t)
			stored, err := r.owner.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(roleServiceHolder))
			if err != nil || stored.Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != "" {
				t.Fatalf("the listener's own copy carries a turn: %+v, %v", stored.Headers, err)
			}
			r.nothingStored(t, roleturn.FenceSubject(roleServiceRole))
		})
	}
}

func TestTheCutoverSettingStopsAListenerProcessFromWritingARolePublish(t *testing.T) {
	for _, row := range []struct {
		name   string
		env    []string
		status int
	}{
		{"unset", nil, http.StatusAccepted},
		{"true", []string{bus.RoleControlCutoverEnvVar + "=true"}, http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			started := listenertest.Start(t, listenertest.Options{NATSURL: uri, MachineID: "role-cutover-" + row.name, Token: listenerTestToken, Env: row.env})
			started.WaitForOutput(t, readyLine)
			status, body := callListener(t, started.Port, http.MethodPost, publishRoute, roleServiceBody(t, map[string]any{
				"topic": roleServiceTopic, "source_session": roleServiceSender, "message": "under the shared bearer", "idempotency_key": "process-1",
			}))
			if status != row.status {
				t.Fatalf("the publish answered %d %s, want %d", status, body, row.status)
			}
			stored, err := setupPublishTestClientOn(t, uri).LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(roleServiceRole))
			if kept := err == nil; kept != (row.status == http.StatusAccepted) || err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("the kept lane holds %q (%v) after a %d", stored.Data, err, status)
			}
		})
	}
}

func TestARolePayloadIsWrittenAfterTheCutoverOnlyInATurnOrAtTheEdge(t *testing.T) {
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.roleControlCutover = true
	ctx := testwait.Context(t)
	const role = "INFRA.turnless"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "turnless")
	subject := contracts.LegacyAgentSubject(roleServiceHolder)
	_, kept := storeKeptRoleCopy(ctx, cfg, role, item, cfg.keepPublish, bus.Keep{})
	_, forwarded := cfg.forwardAndWait(ctx, subject, item, "turnless-forward", listenerLaneForwardTimeout, bus.Keep{})
	for step, err := range map[string]error{"keep": kept, "forward": forwarded} {
		if !errors.Is(err, errRoleTurnNotAcquired) || mayHaveStored(err) || forwardMayHaveStored(err) || forwardRefused(err) {
			t.Fatalf("a %s with no turn = %v, want a failure that stored nothing and refuses nothing", step, err)
		}
	}
	for _, unwritten := range []string{subject, bus.KeptRoleSubject(role)} {
		if stored, err := harness.client.LastStoredMessage(ctx, unwritten); err == nil {
			t.Fatalf("a payload with no turn was stored on %s at %d", unwritten, stored.Sequence)
		}
	}
	cfg.edge = &edgeGrant{}
	written := false
	if err := withRolePayload(ctx, cfg, role, func(context.Context) error { written = true; return nil }); err != nil || !written {
		t.Fatalf("an edge listener's own write after the cutover ran %t: %v", written, err)
	}
}
