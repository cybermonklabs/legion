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
// of its own session, the session of PRIV. A last row has a second listener register a session
// listing PRIV while this listener's copy of the session bucket no longer follows it: a publish as
// that session on the shared token, whose record only the bucket holds, is refused 403 too.
//
// The negative control drops the refusal from sessionNotBound for a caller with no broker token:
// the arm for the session of PRIV fails on the first route. A second one drops the read-through of
// a miss: the last row fails.
func TestACallerWithNoBrokerTokenCannotActAsAPrivateProjectsSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, knownSessions: true, bearers: true})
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
