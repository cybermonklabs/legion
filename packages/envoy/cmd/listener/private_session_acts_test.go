package main

// private_session_acts_test.go holds a request with no broker token to the sessions of a closing
// or private project (sessionNotBound) and a repeated publish to the words of such a project's
// stored copy (requestSender.mayRead), on the private rig (private_rig_test.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	actsPriv   = "PRIV"
	actsPub    = "PUB"
	actsPerson = "member@example.com"
	actsTopic  = "notifications.team.session-acts"
)

// actsBody is fields encoded as a request body.
func actsBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode %v: %v", fields, err)
	}
	return string(body)
}

// With PRIV's key in envoy_private_projects, a caller on the shared token, with no broker token,
// that acts as a session whose recorded registration lists PRIV is refused 403
// session_token_required on each route sessionNotBound guards, one row for each route, with an
// error that names no project. On each route the same caller acting as a session whose
// registration lists only the public project PUB, and as a session that registered with no broker
// token, is answered as on main (the route's own success), and so is a caller with the broker token
// of its own session, the session of PRIV. A request from Dispatch's own principal
// (ENVOY_DISPATCH_PRINCIPAL) that unsubscribes a session of PRIV passes, while another platform
// identity token is refused 403. With the view failed closed, the shared-token caller acting as a
// session that lists any project is answered 503 private_projects_unconfirmed (with Retry-After),
// not 403, and is answered as on main again once the view is current. A last row has a second
// listener register a session listing PRIV while this listener's copy of the session bucket no
// longer follows it: a publish as that session on the shared token, whose record only the bucket
// holds, is refused 403 too.
//
// The negative control drops the refusal from sessionNotBound for a caller with no broker token:
// the arm for the session of PRIV fails on the first route. Dropping the Dispatch principal check
// fails dispatch_principal_unsubscribes. Returning 403 for an unknown project fails
// fail_closed_503. Dropping the read-through of a miss fails uncached_session.
func TestACallerWithNoBrokerTokenCannotActAsAPrivateProjectsSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, knownSessions: true, bearers: true})
	rig.deps.dispatchPrincipal = listenerListedSubject
	revision := rig.putValue(t, privatebucket.NewProject(actsPriv, nil, []string{actsPerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	// as is a request of method to path with body, under token, or under the shared token where
	// token is "".
	as := func(t *testing.T, token, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		if token == "" {
			return rig.callBearer(t, method, privateRigSharedToken, path, body)
		}
		return rig.call(t, method, token, path, body)
	}
	registerOpen := func(t *testing.T, session string) {
		t.Helper()
		requireStatus(t, as(t, "", http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", actsTopic)),
			http.StatusOK, "the registration of "+session+" on the shared token")
	}

	// Each route acts as session under token; target is a session of no project that registered
	// on the shared token, which the send is addressed to.
	for _, route := range []struct {
		name string
		act  func(t *testing.T, token, session, target string) *httptest.ResponseRecorder
		want int
	}{
		{"send", func(t *testing.T, token, session, target string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodPost, "/v1/messages/send", actsBody(t, sendFields(session, target, "a send as "+session, "")))
		}, http.StatusOK},
		{"publish", func(t *testing.T, token, session, _ string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodPost, "/v1/messages/publish", actsBody(t, publishFields(session, actsTopic, "a publish as "+session)))
		}, http.StatusOK},
		{"subscribe", func(t *testing.T, token, session, _ string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-2", actsTopic))
		}, http.StatusOK},
		{"unsubscribe", func(t *testing.T, token, session, _ string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodPost, "/v1/interests/unsubscribe", actsBody(t, map[string]any{"session_id": session, "topics": []string{actsTopic}}))
		}, http.StatusOK},
		{"role_claim", func(t *testing.T, token, session, _ string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodPost, "/v1/roles/set", actsBody(t, map[string]any{"session_id": session, "role": "acts-" + session[strings.LastIndex(session, "_")+1:]}))
		}, http.StatusOK},
		{"deregistration", func(t *testing.T, token, session, _ string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodDelete, "/v1/sessions/"+session, "")
		}, http.StatusOK},
		{"interests_removal", func(t *testing.T, token, session, _ string) *httptest.ResponseRecorder {
			return as(t, token, http.MethodDelete, "/v1/interests/"+session, "")
		}, http.StatusNoContent},
	} {
		t.Run(route.name, func(t *testing.T) {
			priv, pub, open, target := "ses_acts_"+route.name+"_priv", "ses_acts_"+route.name+"_pub", "ses_acts_"+route.name+"_open", "ses_acts_"+route.name+"_target"
			privToken := rig.token(priv, actsPerson, actsPriv)
			rig.register(t, privToken, priv, actsTopic)
			rig.register(t, rig.token(pub, actsPerson, actsPub), pub, actsTopic)
			registerOpen(t, open)
			registerOpen(t, target)

			refused := route.act(t, "", priv, target)
			if refused.Code != http.StatusForbidden {
				t.Fatalf("%s as the session of %s on the shared token: status %d (%s), want 403 %s",
					route.name, actsPriv, refused.Code, strings.TrimSpace(refused.Body.String()), sessionTokenRequired)
			}
			requireEdgeRefusal(t, refused, http.StatusForbidden, sessionTokenRequired, route.name+" as the session of "+actsPriv+" on the shared token")
			if strings.Contains(refused.Body.String(), actsPriv) {
				t.Errorf("the refusal of %s names the project: %s", route.name, refused.Body.String())
			}
			for _, arm := range []struct {
				what, token, session string
			}{
				{"the session of " + actsPub + " on the shared token", "", pub},
				{"a session that registered with no broker token, on the shared token", "", open},
				{"the session of " + actsPriv + " on its own broker token", privToken, priv},
			} {
				requireStatus(t, route.act(t, arm.token, arm.session, target), route.want, fmt.Sprintf("%s as %s", route.name, arm.what))
			}
		})
	}

	// Dispatch's own principal (ENVOY_DISPATCH_PRINCIPAL) sees every project and removes a
	// subscriber for a session of PRIV; another platform identity token is still refused 403.
	t.Run("dispatch_principal_unsubscribes", func(t *testing.T) {
		const (
			priv         = "ses_acts_dispatch_unsub_priv"
			otherSubject = "system:serviceaccount:dispatch:other-caller"
		)
		rig.register(t, rig.token(priv, actsPerson, actsPriv), priv, actsTopic)
		body := actsBody(t, map[string]any{"session_id": priv, "topics": []string{actsTopic}})
		refused := rig.callBearer(t, http.MethodPost, rig.cluster.token(t, otherSubject), "/v1/interests/unsubscribe", body)
		requireEdgeRefusal(t, refused, http.StatusForbidden, sessionTokenRequired, "unsubscribe as "+priv+" from another platform principal")
		allowed := rig.callBearer(t, http.MethodPost, rig.cluster.token(t, listenerListedSubject), "/v1/interests/unsubscribe", body)
		requireStatus(t, allowed, http.StatusOK, "unsubscribe as "+priv+" from Dispatch's own principal")
	})

	// With the view failed closed, a shared-token caller acting as a session that lists any
	// project is answered 503 private_projects_unconfirmed (with Retry-After), not 403, and is
	// answered as on main again once the view is current.
	t.Run("fail_closed_503", func(t *testing.T) {
		const (
			priv = "ses_acts_fail_closed_priv"
			pub  = "ses_acts_fail_closed_pub"
		)
		rig.register(t, rig.token(priv, actsPerson, actsPriv), priv, actsTopic)
		rig.register(t, rig.token(pub, actsPerson, actsPub), pub, actsTopic)

		release := rig.failClosed(t)
		for _, tc := range []struct {
			what, session string
		}{
			{"the session of " + actsPriv, priv},
			{"the session of " + actsPub, pub},
		} {
			ans := as(t, "", http.MethodPost, "/v1/messages/publish", actsBody(t, publishFields(tc.session, actsTopic, "a publish while failed closed")))
			requireStatus(t, ans, http.StatusServiceUnavailable, "publish as "+tc.what+" while the view has failed closed")
			if code := answerCode(ans); code != privateProjectsUnconfirmedCode {
				t.Fatalf("publish as %s while failed closed answered code %q (%s), want %q", tc.what, code, strings.TrimSpace(ans.Body.String()), privateProjectsUnconfirmedCode)
			}
			if got := ans.Header().Get("Retry-After"); got != "2" {
				t.Fatalf("publish as %s while failed closed answered Retry-After %q, want 2", tc.what, got)
			}
		}
		// A non-record route (unsubscribe) also answers 503 private_projects_unconfirmed with Retry-After.
		unsub := as(t, "", http.MethodPost, "/v1/interests/unsubscribe", actsBody(t, map[string]any{"session_id": pub, "topics": []string{actsTopic}}))
		requireStatus(t, unsub, http.StatusServiceUnavailable, "unsubscribe as the session of "+actsPub+" while failed closed")
		if code := answerCode(unsub); code != privateProjectsUnconfirmedCode || unsub.Header().Get("Retry-After") != "2" {
			t.Fatalf("unsubscribe as %s while failed closed answered code %q Retry-After %q, want %q and 2", pub, answerCode(unsub), unsub.Header().Get("Retry-After"), privateProjectsUnconfirmedCode)
		}

		release()
		rig.awaitCurrent(t)
		requireStatus(t, as(t, "", http.MethodPost, "/v1/messages/publish", actsBody(t, publishFields(pub, actsTopic, "a publish after recovery"))),
			http.StatusOK, "publish as the session of "+actsPub+" once the view is current again")
		requireEdgeRefusal(t, as(t, "", http.MethodPost, "/v1/messages/publish", actsBody(t, publishFields(priv, actsTopic, "a publish after recovery"))),
			http.StatusForbidden, sessionTokenRequired, "publish as the session of "+actsPriv+" once the view is current again")
	})

	// The last row: a session whose record the bucket holds and this listener's copy has not read.
	// A second listener's registry writes it while the rig's copy no longer follows the bucket, as
	// a registration a moment ago on another listener is to this one, so the refusal is the
	// bucket's record read through.
	t.Run("uncached_session", func(t *testing.T) {
		const uncached = "ses_acts_uncached_priv"
		other, err := session.OpenSessionRegistry(t.Context(), rig.admin, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open a second listener's session registry: %v", err)
		}
		t.Cleanup(other.StopWatch)
		rig.deps.sessions.StopWatch()
		if err := other.Put(uncached, session.SessionEntry{MachineID: "other-listener", SelfSubscribed: true, Projects: []string{actsPriv}, Person: actsPerson}); err != nil {
			t.Fatalf("register %s on the second listener: %v", uncached, err)
		}
		if _, err := rig.deps.sessions.Get(uncached); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("this listener's copy reads %s (%v); want no record of it, which only the bucket holds", uncached, err)
		}
		refused := as(t, "", http.MethodPost, "/v1/messages/publish", actsBody(t, publishFields(uncached, actsTopic, "a publish as "+uncached)))
		if refused.Code != http.StatusForbidden {
			t.Fatalf("a publish as %s, whose record only the bucket holds, on the shared token: status %d (%s), want 403 %s",
				uncached, refused.Code, strings.TrimSpace(refused.Body.String()), sessionTokenRequired)
		}
		requireEdgeRefusal(t, refused, http.StatusForbidden, sessionTokenRequired, "a publish as "+uncached+" on the shared token")
	})
}

// A message of PRIV is stored, published by a session whose broker token lists PRIV and whose
// person PRIV's value names, and a second publish repeats its message id. A caller with no broker
// token (the shared token) that names the copy's source and source_session, a caller with a
// platform identity token that names them, a caller whose broker token of that session does not
// list PRIV, and one whose token lists PRIV for a person PRIV's value does not name, each get their
// own envelope, a duplicate, which holds no word of the stored message. The publisher's own token
// gets the stored copy whole. A repeated publish of a public project's message, by the caller with
// no broker token, is answered as on main: the stored copy whole.
//
// The negative control lets requestSender.mayRead answer a held copy of PRIV whole on its source
// and source_session alone: the arm for the caller with no broker token fails.
func TestARepeatedPublishShowsAPrivateCopyOnlyToATokenThatSeesItsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, knownSessions: true, bearers: true})
	revision := rig.putValue(t, privatebucket.NewProject(actsPriv, nil, []string{actsPerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)

	const sender = "ses_stored_copy_sender"
	seeing := rig.token(sender, actsPerson, actsPriv, actsPub)
	// repeated is a publish's answer: its body as it was written, and the event_id and duplicate
	// it names.
	type repeated struct {
		raw, eventID string
		duplicate    bool
	}
	publish := func(t *testing.T, call func(body string) *httptest.ResponseRecorder, topic, key, message, what string) repeated {
		t.Helper()
		fields := publishFields(sender, topic, message)
		fields["idempotency_key"] = key
		answer := call(actsBody(t, fields))
		requireStatus(t, answer, http.StatusOK, what)
		var published listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil {
			t.Fatalf("%s: decode %s: %v", what, answer.Body.String(), err)
		}
		return repeated{raw: answer.Body.String(), eventID: published.EventID, duplicate: published.Duplicate}
	}
	byToken := func(token string) func(string) *httptest.ResponseRecorder {
		return func(body string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, token, "/v1/messages/publish", body)
		}
	}
	byBearer := func(bearer string) func(string) *httptest.ResponseRecorder {
		return func(body string) *httptest.ResponseRecorder {
			return rig.callBearer(t, http.MethodPost, bearer, "/v1/messages/publish", body)
		}
	}
	// holds reports whether answer carries any word of words.
	holds := func(answer repeated, words ...string) bool {
		for _, word := range words {
			if strings.Contains(answer.raw, word) {
				return true
			}
		}
		return false
	}

	// A key the stream dedupes on is one a client mints (contracts.MintedDedupeKeyPattern).
	const (
		privTopic = "notifications.legion.priv.PRIV-1"
		privWords = "quartz lantern"
	)
	privKey := uuid.NewString()
	held := publish(t, byToken(seeing), privTopic, privKey, privWords, "the first publish of a message of PRIV")
	for _, arm := range []struct {
		what string
		call func(string) *httptest.ResponseRecorder
	}{
		{"a caller with no broker token", byBearer(privateRigSharedToken)},
		{"a caller with a platform identity token", byBearer(rig.cluster.token(t, listenerListedSubject))},
		{"a caller whose broker token does not list PRIV", byToken(rig.tokenAs("pub-only-token-of-"+sender, sender, actsPerson, actsPub))},
		{"a caller whose broker token lists PRIV for a person PRIV's value does not name", byToken(rig.tokenAs("outsider-token-of-"+sender, sender, "outsider@example.com", actsPriv))},
	} {
		answer := publish(t, arm.call, privTopic, privKey, "a repeat's own words", "a repeat by "+arm.what)
		if holds(answer, strings.Fields(privWords)...) || !answer.duplicate || answer.eventID == held.eventID {
			t.Fatalf("a repeat by %s was answered %s; want its own envelope, a duplicate, with no word of the stored message", arm.what, answer.raw)
		}
	}
	whole := publish(t, byToken(seeing), privTopic, privKey, "a repeat's own words", "a repeat by the publisher's own token")
	if !holds(whole, privWords) || whole.eventID != held.eventID {
		t.Fatalf("a repeat by the publisher's own token, which lists PRIV for a person PRIV's value names, was answered %s; want the stored copy %s whole",
			whole.raw, held.eventID)
	}

	// Repeated sends, hand-offs, role publishes and role-marked sends carry the same rule
	// (requestSender.ofProject on every call site in api.go): a caller that does not see PRIV gets
	// no word of the stored copy, while a token that sees PRIV gets it whole.
	t.Run("send_repeat", func(t *testing.T) {
		const (
			target    = "ses_stored_copy_target"
			sendWords = "cobalt compass"
		)
		rig.register(t, rig.token(target, actsPerson, actsPriv, actsPub), target, actsTopic)
		send := func(t *testing.T, call func(body string) *httptest.ResponseRecorder, key, message, what string) repeated {
			t.Helper()
			fields := sendFields(sender, target, message, actsPriv)
			fields["idempotency_key"] = key
			answer := call(actsBody(t, fields))
			requireStatus(t, answer, http.StatusOK, what)
			var sent listenerwire.SendResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil {
				t.Fatalf("%s: decode %s: %v", what, answer.Body.String(), err)
			}
			return repeated{raw: answer.Body.String(), eventID: sent.EventID, duplicate: sent.Duplicate}
		}
		bySendToken := func(token string) func(string) *httptest.ResponseRecorder {
			return func(body string) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodPost, token, "/v1/messages/send", body)
			}
		}
		bySendBearer := func(bearer string) func(string) *httptest.ResponseRecorder {
			return func(body string) *httptest.ResponseRecorder {
				return rig.callBearer(t, http.MethodPost, bearer, "/v1/messages/send", body)
			}
		}
		key := uuid.NewString()
		held := send(t, bySendToken(seeing), key, sendWords, "the first send naming PRIV")
		for _, arm := range []struct {
			what string
			call func(string) *httptest.ResponseRecorder
		}{
			{"a caller with no broker token", bySendBearer(privateRigSharedToken)},
			{"a caller whose broker token does not list PRIV", bySendToken(rig.tokenAs("send-pub-only-of-"+sender, sender, actsPerson, actsPub))},
			{"a caller whose broker token lists PRIV for a person PRIV's value does not name", bySendToken(rig.tokenAs("send-outsider-of-"+sender, sender, "outsider@example.com", actsPriv))},
		} {
			answer := send(t, arm.call, key, "a repeat's own words", "a send repeat by "+arm.what)
			if holds(answer, strings.Fields(sendWords)...) || !answer.duplicate || answer.eventID == held.eventID {
				t.Fatalf("a send repeat by %s was answered %s; want its own envelope, a duplicate, with no word of the stored message", arm.what, answer.raw)
			}
		}
		whole := send(t, bySendToken(seeing), key, "a repeat's own words", "a send repeat by the sender's own token")
		if !holds(whole, sendWords) || whole.eventID != held.eventID {
			t.Fatalf("a send repeat by the sender's own token was answered %s; want the stored copy %s whole", whole.raw, held.eventID)
		}
	})

	t.Run("send_handoff_repeat", func(t *testing.T) {
		const (
			stopped      = "ses_stored_copy_stopped"
			handoffWords = "velvet sextant"
		)
		rig.withLegionAgent(t, legionagents.Entry{
			SessionID: stopped, LegionProject: "priv", Issue: "PRIV-77", Role: "implementer",
			RoleToken: legionagents.RoleToken("priv", "PRIV-77", "implementer"), Title: "Legion implementer · PRIV-77",
			Harness: "omp", StartedAt: "2026-11-28T03:00:00Z",
		})
		send := func(t *testing.T, call func(body string) *httptest.ResponseRecorder, key, message, what string) repeated {
			t.Helper()
			fields := sendFields(sender, stopped, message, actsPriv)
			fields["idempotency_key"] = key
			answer := call(actsBody(t, fields))
			requireStatus(t, answer, http.StatusOK, what)
			var sent listenerwire.SendResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil {
				t.Fatalf("%s: decode %s: %v", what, answer.Body.String(), err)
			}
			return repeated{raw: answer.Body.String(), eventID: sent.EventID, duplicate: sent.Duplicate}
		}
		key := uuid.NewString()
		held := send(t, func(body string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodPost, seeing, "/v1/messages/send", body)
		}, key, handoffWords, "the first handed-off send naming PRIV")
		repeat := send(t, func(body string) *httptest.ResponseRecorder {
			return rig.callBearer(t, http.MethodPost, privateRigSharedToken, "/v1/messages/send", body)
		}, key, "a repeat's own words", "a handed-off send repeat with no broker token")
		if holds(repeat, strings.Fields(handoffWords)...) || !repeat.duplicate || repeat.eventID == held.eventID {
			t.Fatalf("a handed-off send repeat with no broker token was answered %s; want its own envelope, a duplicate, with no word of the stored message", repeat.raw)
		}
	})

	t.Run("role_publish_repeat", func(t *testing.T) {
		const (
			roleTopic = contracts.RoleTopicPrefix + "legion-priv-priv-88-reviewer"
			roleWords = "saffron astrolabe"
		)
		publishRole := func(t *testing.T, call func(body string) *httptest.ResponseRecorder, key, message, what string) repeated {
			t.Helper()
			fields := publishFields(sender, roleTopic, message)
			fields["idempotency_key"] = key
			answer := call(actsBody(t, fields))
			requireStatus(t, answer, http.StatusAccepted, what)
			var published listenerwire.PublishResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil {
				t.Fatalf("%s: decode %s: %v", what, answer.Body.String(), err)
			}
			return repeated{raw: answer.Body.String(), eventID: published.EventID, duplicate: published.Duplicate}
		}
		key := uuid.NewString()
		held := publishRole(t, byToken(seeing), key, roleWords, "the first kept role publish of PRIV")
		repeat := publishRole(t, byBearer(privateRigSharedToken), key, "a repeat's own words", "a kept role publish repeat with no broker token")
		if holds(repeat, strings.Fields(roleWords)...) || !repeat.duplicate || repeat.eventID == held.eventID {
			t.Fatalf("a role publish repeat with no broker token was answered %s; want its own envelope, a duplicate, with no word of the stored message", repeat.raw)
		}
	})

	t.Run("role_send_repeat", func(t *testing.T) {
		const (
			role          = "legion-priv-priv-89-reviewer"
			staleTarget   = "ses_stored_copy_stale_target"
			roleSendWords = "obsidian sundial"
		)
		rig.deps.dispatchPrincipal = listenerListedSubject
		dispatchToken := rig.cluster.token(t, listenerListedSubject)
		// First send: Dispatch keeps the role-marked send of PRIV under its own principal and a
		// source_session so the copy is kept. A repeat with no broker token (or Dispatch's own
		// identity token, which is no broker token) must not see the stored words.
		sendMarked := func(t *testing.T, bearer, key, message, what string) repeated {
			t.Helper()
			fields := sendFields(sender, staleTarget, message, actsPriv)
			fields["role"] = role
			fields["idempotency_key"] = key
			answer := rig.callBearer(t, http.MethodPost, bearer, "/v1/messages/send", actsBody(t, fields))
			requireStatus(t, answer, http.StatusAccepted, what)
			var kept listenerwire.KeptSendResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil {
				t.Fatalf("%s: decode %s: %v", what, answer.Body.String(), err)
			}
			return repeated{raw: answer.Body.String(), eventID: kept.EventID, duplicate: kept.Duplicate}
		}
		key := uuid.NewString()
		held := sendMarked(t, dispatchToken, key, roleSendWords, "the first kept role-marked send naming PRIV")
		repeat := sendMarked(t, dispatchToken, key, "a repeat's own words", "a kept role-marked send repeat with no broker token")
		if holds(repeat, strings.Fields(roleSendWords)...) || !repeat.duplicate || repeat.eventID == held.eventID {
			t.Fatalf("a role-marked send repeat with no broker token was answered %s; want its own envelope, a duplicate, with no word of the stored message", repeat.raw)
		}
	})

	const (
		pubTopic = "notifications.legion.pub.PUB-1"
		pubWords = "amber kettle"
	)
	pubKey := uuid.NewString()
	pubHeld := publish(t, byToken(seeing), pubTopic, pubKey, pubWords, "the first publish of a message of PUB")
	pubRepeat := publish(t, byBearer(privateRigSharedToken), pubTopic, pubKey, "a repeat's own words", "a repeat of PUB's message with no broker token")
	if !holds(pubRepeat, pubWords) || pubRepeat.eventID != pubHeld.eventID {
		t.Fatalf("a repeat of PUB's message with no broker token was answered %s; want the stored copy %s whole, as on main",
			pubRepeat.raw, pubHeld.eventID)
	}
}
