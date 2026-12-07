//go:build natslive

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/listenerwire"
)

// The projects of the binding rows: the tokens see boundSeen and boundAlsoSeen, and none sees
// boundUnseen, which only an in-house session follows.
const (
	boundSeen     = "PBOUND"
	boundAlsoSeen = "QBOUND"
	boundUnseen   = "RBOUND"
)

// TestEdgeSessionBoundRefusesAnotherTokensSession holds the binding on a shared listener: token T1
// registered session S through the edge, and an in-house session H registered on the shared
// token. Every edge-forwarded request of T2, another token of the same person seeing the same
// project, that acts as S or as H is refused 403 session_not_bound - its registration, its edge
// check, a send and a publish naming the session, an unsubscribe, a role claim, a delete and a
// read of the session's interests - and so is every such request of T1 on H. Afterwards S's record
// still names T1 and H's names no token.
func TestEdgeSessionBoundRefusesAnotherTokensSession(t *testing.T) {
	t.Parallel()
	const s, h = "ses_bound_refuses_s", "ses_bound_refuses_h"
	rig := newBoundRig(t, edgeAgentShared)
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	t1 := newEdgeAgentCredential(t, "ada", "tok-refuses-one", boundSeen)
	t2 := newEdgeAgentCredential(t, "ada", "tok-refuses-two", boundSeen)
	rig.dispatch.live(t, t1)
	rig.dispatch.live(t, t2)
	rig.mustRegister(t, shared, t1, s, "epoch-s", issueTopic(boundSeen, boundSeen+"-1"))
	rig.mustRegisterInHouse(t, shared, h, "epoch-h", issueTopic(boundSeen, boundSeen+"-2"))

	for _, row := range []struct {
		credential edgeAgentCredential
		sessionID  string
	}{{t2, s}, {t2, h}, {t1, h}} {
		who := fmt.Sprintf("token %s acting as %s", row.credential.id, row.sessionID)
		for _, request := range []struct{ method, path, body string }{
			{http.MethodPost, "/v1/interests/subscribe", consumerRegistration(row.sessionID, "epoch-other", issueTopic(boundSeen, boundSeen+"-3"))},
			{http.MethodPost, "/v1/sessions/" + row.sessionID + "/edge-check", ""},
			{http.MethodPost, "/v1/messages/send", fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from another token","source":"agent"}`, s, row.sessionID)},
			{http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":"notifications.role.%s.watch","source_session":%q,"message":"from another token","source":"agent"}`, boundSeen, row.sessionID)},
			{http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, row.sessionID, issueTopic(boundSeen, boundSeen+"-1"))},
			{http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"legion-pbound-pbound-1-1-reviewer"}`, row.sessionID)},
			{http.MethodDelete, "/v1/sessions/" + row.sessionID, ""},
			{http.MethodGet, "/v1/interests/" + row.sessionID, ""},
		} {
			status, body := rig.edge(t, shared, row.credential, request.method, request.path, request.body)
			requireNotBound(t, status, body, who+": "+request.method+" "+request.path)
		}
	}
	rig.requireBoundTo(t, s, t1, "after another token's requests on it")
	rig.requireUnbound(t, h, "after edge-forwarded requests on the in-house session")
	rig.requireServed(t, shared, t1, s, "after another token's requests on it")
}

// TestEdgeSessionBoundSurvivesEveryWrite holds what each writer of a session's record does to its
// binding, one row each, on one shared listener:
//
//   - the bound token's second registration, its heartbeat, its role claim and its renewal (a later
//     answer of Dispatch naming other projects, which its edge check writes), and a write by a
//     build that knows none of the three fields and so writes them back as keys it does not know:
//     after each the record still names the token and its next request is served;
//   - an in-house registration, heartbeat and role claim of the session: after each the three
//     fields are gone, the token's connection receives none of the session's frames, a frame of a
//     project the token does not see among them, while the in-house client on the plain subject
//     receives them, and the token's next request is refused session_not_bound;
//   - an edge registration of an id whose known-session record names an in-house principal:
//     refused, and a message to that session reaches no edge connection of the token;
//   - a refused token, revoked or seeing no project, whose requests name the bound session and an
//     in-house session: refused 401, both records and consumers stay, and the bound session keeps
//     receiving;
//   - the edge check of an id nobody registered: answered not bound with nothing written; the
//     first token then registers it, and its frames reach that token's connection and none of a
//     second token's connection for the same id.
//
// The rows that need the edge's own relay socket are
// TestEdgeSessionBoundSocketsAreTheRegisteringTokens': a second token's socket on the
// session, and on an in-house session's id, refused at its open; a new session's first socket
// opened before any record, which the registration then binds; and a second token's socket on an
// id nobody registered, closed 4403 at its next check once the first token registers the id.
func TestEdgeSessionBoundSurvivesEveryWrite(t *testing.T) {
	t.Parallel()
	rig := newBoundRig(t, edgeAgentShared)
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-survives", boundSeen, boundAlsoSeen)
	rig.dispatch.live(t, token)
	n := 0
	// bound registers a session of its own for token, following an issue of boundSeen, and opens
	// its edge connection, which receives a frame of that issue before the row's write.
	bound := func(t *testing.T) (string, string, *frameTap) {
		t.Helper()
		n++
		sessionID, issue := fmt.Sprintf("ses_survives_%d", n), fmt.Sprintf("%s-%d", boundSeen, n)
		rig.mustRegister(t, shared, token, sessionID, "epoch-"+sessionID, issueTopic(boundSeen, issue))
		tap := rig.edgeConn(t, token, sessionID)
		item := rig.storeComment(t, boundSeen, issue)
		tap.await(t, "the frame of "+sessionID+" before the write", item.EventID)
		return sessionID, issue, tap
	}
	// stillReceives stores a frame of issue and waits for tap to receive it.
	stillReceives := func(t *testing.T, sessionID, issue string, tap *frameTap, after string) {
		t.Helper()
		item := rig.storeComment(t, boundSeen, issue)
		tap.await(t, after+": the next frame of "+sessionID+" on its token's connection", item.EventID)
	}

	for _, row := range []struct {
		name  string
		write func(t *testing.T, sessionID, issue string)
	}{
		{"its second registration", func(t *testing.T, sessionID, issue string) {
			rig.mustRegister(t, shared, token, sessionID, "epoch-second-"+sessionID, issueTopic(boundSeen, issue))
		}},
		{"its heartbeat", func(t *testing.T, sessionID, issue string) {
			rig.mustRegister(t, shared, token, sessionID, "epoch-"+sessionID, issueTopic(boundSeen, issue))
		}},
		{"its role claim", func(t *testing.T, sessionID, _ string) {
			if status, body := rig.edge(t, shared, token, http.MethodPost, "/v1/roles/set",
				fmt.Sprintf(`{"session_id":%q,"role":"legion-pbound-pbound-90-1-reviewer"}`, sessionID)); status != http.StatusOK {
				t.Fatalf("the bound token's role claim of %s was answered %d %s", sessionID, status, body)
			}
		}},
		{"its renewal", func(t *testing.T, sessionID, _ string) {
			rig.dispatch.sees(t, token, boundSeen)
			t.Cleanup(func() { rig.dispatch.live(t, token) })
			if status, body := rig.check(t, shared, token, sessionID); status != http.StatusOK {
				t.Fatalf("the bound token's edge check of %s was answered %d %s", sessionID, status, body)
			}
			if entry, _ := rig.record(t, sessionID); !slices.Equal(entry.Projects, []string{boundSeen}) {
				t.Errorf("the renewal wrote projects %v on %s's record, want %v", entry.Projects, sessionID, []string{boundSeen})
			}
			rig.dispatch.live(t, token)
		}},
		{"a write by a build that knows none of the three fields", func(t *testing.T, sessionID, _ string) {
			kv, err := rig.hub.js.KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the session bucket: %v", err)
			}
			stored, err := kv.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's record: %v", sessionID, err)
			}
			// An earlier build decodes the record's known fields and keeps every other key as it
			// read it (store.DecodeKeeping), so its heartbeat writes the three back untouched.
			var record map[string]json.RawMessage
			if err := json.Unmarshal(stored.Value(), &record); err != nil {
				t.Fatalf("decode %s's record: %v", sessionID, err)
			}
			record["updated_at"] = json.RawMessage(strconv.FormatInt(time.Now().UnixMilli(), 10))
			value, err := json.Marshal(record)
			if err != nil {
				t.Fatalf("encode %s's record: %v", sessionID, err)
			}
			if _, err := kv.Update(sessionID, value, stored.Revision()); err != nil {
				t.Fatalf("write %s's record as an earlier build: %v", sessionID, err)
			}
		}},
	} {
		t.Run("the bound token's own write keeps the binding: "+row.name, func(t *testing.T) {
			sessionID, issue, tap := bound(t)
			row.write(t, sessionID, issue)
			rig.requireBoundTo(t, sessionID, token, "after "+row.name)
			rig.requireServed(t, shared, token, sessionID, "after "+row.name)
			stillReceives(t, sessionID, issue, tap, "after "+row.name)
		})
	}

	// Each in-house write ends the binding. A registration or heartbeat also follows a topic of
	// boundUnseen, a project the token does not see, whose frame the token's connection must not
	// receive either; a role claim changes no topic, so its row weighs the session's own frames.
	for _, row := range []struct {
		name          string
		followsUnseen bool
		write         func(t *testing.T, sessionID string, topics ...string)
	}{
		{"an in-house registration", true, func(t *testing.T, sessionID string, topics ...string) {
			rig.mustRegisterInHouse(t, shared, sessionID, "epoch-in-house-"+sessionID, topics...)
		}},
		{"an in-house heartbeat", true, func(t *testing.T, sessionID string, topics ...string) {
			rig.mustRegisterInHouse(t, shared, sessionID, "epoch-"+sessionID, topics...)
		}},
		{"an in-house role claim", false, func(t *testing.T, sessionID string, _ ...string) {
			if status, body := rig.inHouse(t, shared, http.MethodPost, "/v1/roles/set",
				fmt.Sprintf(`{"session_id":%q,"role":"legion-rbound-rbound-91-1-reviewer"}`, sessionID)); status != http.StatusOK {
				t.Fatalf("the in-house role claim of %s was answered %d %s", sessionID, status, body)
			}
		}},
	} {
		t.Run(row.name+" ends the binding", func(t *testing.T) {
			sessionID, issue, tap := bound(t)
			unseenIssue := boundUnseen + "-" + strings.TrimPrefix(sessionID, "ses_survives_")
			plain := rig.tapPlain(t, sessionID)
			row.write(t, sessionID, issueTopic(boundSeen, issue), issueTopic(boundUnseen, unseenIssue))
			rig.requireUnbound(t, sessionID, "after "+row.name)
			status, body := rig.check(t, shared, token, sessionID)
			requireNotBound(t, status, body, "token "+token.id+"'s next request on "+sessionID+" after "+row.name)
			seen := rig.storeComment(t, boundSeen, issue)
			events := []string{seen.EventID}
			if row.followsUnseen {
				unseen := rig.storeComment(t, boundUnseen, unseenIssue)
				events = append(events, unseen.EventID)
			}
			plain.await(t, "the in-house client of "+sessionID+" to receive its frames after "+row.name, events...)
			requireNone(t, tap, "token "+token.id+"'s connection of "+sessionID+" after "+row.name, events...)
		})
	}

	t.Run("an edge registration of an id an in-house principal registered is refused", func(t *testing.T) {
		const known = "ses_survives_known"
		rig.mustRegisterInHouse(t, shared, known, "epoch-"+known, issueTopic(boundSeen, boundSeen+"-80"))
		if status, body := rig.inHouse(t, shared, http.MethodDelete, "/v1/sessions/"+known, ""); status/100 != 2 {
			t.Fatalf("the in-house stop of %s was answered %d %s", known, status, body)
		}
		if _, found := rig.record(t, known); found {
			t.Fatalf("session %s's record stands after its stop; the row needs its known-session record alone", known)
		}
		tap := rig.edgeConn(t, token, known)
		status, body := rig.register(t, shared, token, known, "epoch-edge-"+known, issueTopic(boundSeen, boundSeen+"-80"))
		requireNotBound(t, status, body, "token "+token.id+"'s registration of "+known+", which an in-house principal registered")
		if _, found := rig.record(t, known); found {
			t.Errorf("the refused edge registration of %s left a record", known)
		}
		message, _ := rig.hub.storeEvent(t, "agent", contracts.AgentSubject(boundSeen, known))
		testwait.Span(t, relayReceiptWait+time.Second, "a message that must reach no edge connection leaves no event to wait for")
		requireNone(t, tap, "token "+token.id+"'s connection of "+known, message.EventID)
	})

	t.Run("a refused token's requests change nothing", func(t *testing.T) {
		sessionID, issue, tap := bound(t)
		const inHouse = "ses_survives_in_house"
		rig.mustRegisterInHouse(t, shared, inHouse, "epoch-"+inHouse, issueTopic(boundSeen, boundSeen+"-81"))
		revoked := newEdgeAgentCredential(t, "ada", "tok-survives-revoked", boundSeen)
		rig.dispatch.live(t, revoked)
		rig.dispatch.revoke(revoked)
		none := newEdgeAgentCredential(t, "ada", "tok-survives-no-project")
		rig.dispatch.live(t, none)
		for _, refused := range []edgeAgentCredential{revoked, none} {
			for _, target := range []string{sessionID, inHouse} {
				for _, request := range []struct{ method, path, body string }{
					{http.MethodPost, "/v1/interests/subscribe", consumerRegistration(target, "epoch-refused", issueTopic(boundSeen, issue))},
					{http.MethodPost, "/v1/sessions/" + target + "/edge-check", ""},
					{http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q}`, target)},
					{http.MethodDelete, "/v1/sessions/" + target, ""},
				} {
					status, body := rig.edge(t, shared, refused, request.method, request.path, request.body)
					requireUnknownCredential(t, status, body, "token "+refused.id+": "+request.method+" "+request.path)
				}
			}
		}
		rig.requireBoundTo(t, sessionID, token, "after the refused tokens' requests")
		rig.requireUnbound(t, inHouse, "after the refused tokens' requests")
		rig.hub.consumerOf(t, sessionID)
		rig.hub.consumerOf(t, inHouse)
		stillReceives(t, sessionID, issue, tap, "after the refused tokens' requests")
	})

	t.Run("an id nobody registered is bound by its first registration alone", func(t *testing.T) {
		const fresh = "ses_survives_fresh"
		second := newEdgeAgentCredential(t, "ada", "tok-survives-second", boundSeen)
		rig.dispatch.live(t, second)
		status, body := rig.check(t, shared, second, fresh)
		if status != http.StatusOK || !strings.Contains(body, `"bound":false`) {
			t.Errorf("token %s's edge check of %s, which nobody registered, was answered %d %s, want 200 not bound", second.id, fresh, status, body)
		}
		if _, found := rig.record(t, fresh); found {
			t.Fatalf("the edge check of %s, which nobody registered, wrote a record", fresh)
		}
		stranger := rig.edgeConn(t, second, fresh)
		rig.mustRegister(t, shared, token, fresh, "epoch-"+fresh, issueTopic(boundSeen, boundSeen+"-82"))
		own := rig.edgeConn(t, token, fresh)
		item := rig.storeComment(t, boundSeen, boundSeen+"-82")
		own.await(t, "the frame of "+fresh+" on its registering token's connection", item.EventID)
		requireNone(t, stranger, "token "+second.id+"'s connection of "+fresh, item.EventID)
	})
}

// TestEdgeSessionBoundRelaysOnTheRegisteringTokensSubject holds the one source of an edge-bound
// session's relay subject: each writer of it spells it from the session's record
// (deliverySubjectOf), notifications.envoy.deliver.<token id>.<session>. The registration's answer
// names it; a frame of the session's consumer and the connection probe of a send to the session
// each arrive on it at the token's edge connection, and none of them on the session's plain subject
// (bus.DeliverSubject).
//
// A task frame goes to neither subject. The session claims a role of P while its token sees P and
// Q, P is then taken off the token and the session's edge check writes that answer on its record,
// and the role's task value is stored: the task relay withholds it from the session, whose record
// binds it to the token, whatever this replica's admission of the session still lists, since the
// edge's relay socket hands its client no frame without the session's receipt subject
// (sessionRelays.taskVerdict, relaySocket.forward). The relay's line for the value is the event the
// row reads the absence after, and the connection probe of a later send arriving on the token's
// subject shows that connection was subscribed. Control: taskVerdict judging an edge-bound session
// by this replica's admission alone; the value of P goes out on the token's subject and the row
// fails naming it.
func TestEdgeSessionBoundRelaysOnTheRegisteringTokensSubject(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_relays"
		claim     = "legion-pbound-pbound-70-1-implementer"
	)
	rig := newBoundRig(t, edgeAgentShared)
	// The task relay reads the Legion daemons' task bucket, which it looks up at its start.
	tasks, err := rig.hub.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: legiontasks.Bucket, History: 1})
	if err != nil {
		t.Fatalf("create the task bucket: %v", err)
	}
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-relays", boundSeen, boundAlsoSeen)
	rig.dispatch.live(t, token)
	want := relayFrameSubject(t, token, sessionID)
	plain := rig.tapPlain(t, sessionID)
	edge := rig.edgeConn(t, token, sessionID)

	answer := rig.mustRegister(t, shared, token, sessionID, "epoch-"+sessionID, issueTopic(boundSeen, boundSeen+"-70"))
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal([]byte(answer), &registered); err != nil || registered.Delivery == nil {
		t.Fatalf("read the registration's answer %s: %v", answer, err)
	}
	if registered.Delivery.Subject != want {
		t.Errorf("the registration's answer names the relay subject %q, want %q", registered.Delivery.Subject, want)
	}

	item := rig.storeComment(t, boundSeen, boundSeen+"-70")
	edge.await(t, "the frame of "+sessionID+" on "+want, item.EventID)

	if status, body := rig.edge(t, shared, token, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, claim)); status != http.StatusOK {
		t.Fatalf("the role claim of %s was answered %d %s", claim, status, body)
	}
	rig.dispatch.sees(t, token, boundAlsoSeen)
	if status, body := rig.check(t, shared, token, sessionID); status != http.StatusOK {
		t.Fatalf("the edge check of %s after %s was taken off token %s was answered %d %s", sessionID, boundSeen, token.id, status, body)
	}
	if entry, _ := rig.record(t, sessionID); !slices.Equal(entry.Projects, []string{boundAlsoSeen}) {
		t.Fatalf("the edge check wrote projects %v on %s's record, want %v", entry.Projects, sessionID, []string{boundAlsoSeen})
	}
	value, err := legiontasks.Value{Task: 7}.Encode()
	if err != nil {
		t.Fatalf("encode a task value: %v", err)
	}
	if _, err := tasks.Put(claim, value); err != nil {
		t.Fatalf("store the task of %s: %v", claim, err)
	}
	ofTheClaim := func(record map[string]any) bool { return record["claim"] == claim && record["session_id"] == sessionID }
	testwait.Until(t, "the task relay to weigh the value of "+claim+" for "+sessionID, func() ([]string, bool) {
		withheld := countRecords(shared, taskRelayEdgeBoundLine, ofTheClaim)
		relayed := countRecords(shared, taskRelayRelayedLine, ofTheClaim)
		return []string{fmt.Sprintf("%d withheld, %d relayed", withheld, relayed)}, withheld+relayed > 0
	})
	if relayed := countRecords(shared, taskRelayRelayedLine, ofTheClaim); relayed > 0 {
		t.Errorf("the task relay relayed the value of %s, a role of %s, to %s %d times after %s was taken off token %s, want it withheld from the edge-bound session",
			claim, boundSeen, sessionID, relayed, boundSeen, token.id)
	}

	if status, body := rig.inHouse(t, shared, http.MethodPost, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source_session":"ses_bound_relays_sender","message":"a message that probes first","source":"agent"}`, sessionID)); status/100 != 2 {
		t.Fatalf("the in-house send to %s was answered %d %s", sessionID, status, body)
	}
	testwait.Until(t, "a connection probe on "+want, func() ([]string, bool) {
		for _, frame := range edge.received() {
			if frame.probe && frame.subject == want {
				return nil, true
			}
		}
		return []string{"connection probe"}, false
	})
	for _, frame := range edge.received() {
		if frame.subject != want {
			t.Errorf("the token's connection received a message on %q, want every one on %q", frame.subject, want)
		}
		if !frame.probe && frame.eventID == "" {
			t.Errorf("the token's connection received a task frame on %q after %s was taken off token %s, want none", frame.subject, boundSeen, token.id)
		}
	}
	if got := plain.received(); len(got) > 0 {
		t.Errorf("the plain relay subject of %s carried %d messages of an edge-bound session, want none: %v", sessionID, len(got), got)
	}
}

// TestEdgeSessionBoundFirstRegistrationIsFencedAcrossReplicas holds that the binding comes before
// every side effect of a registration, and that competing first registrations are fenced by the
// bucket's revision, not by a lock of one listener. Two shared listeners serve one hub, each
// through a proxy of its own (testnats.Proxy.Withhold), and tokens T1 and T2 of one person register
// the same new id S, T1 through replica B and T2 through replica A, so that both creates of S's
// record are in flight at once:
//
//   - A's create for T2 is held back at A's proxy, sent once A's leader read found no record, so A
//     has decided to bind S to T2;
//   - B's registration for T1 then creates the record and is paused after its binding, by holding
//     back its interest row's write at B's proxy. While it is paused the record that holds the
//     binding is no session to any reader: GET /v1/sessions on either replica lists no S, and GET
//     /v1/registry/S is the 404 of a session no listener has heard of;
//   - A's create is released. Its write is fenced on the revision A read, so it loses to B's, and
//     T2's registration reads T1's record and is refused 403 session_not_bound, with S's record as
//     T1's create left it. A binding that read the record and then wrote it unconditionally would
//     land here over T1's record, and T2's registration would be served.
//
// Once B's write is released its registration is answered 200, and nothing of S belongs to T2: the
// record names T1, the interest row and the consumer's filter hold T1's topic and not T2's, the
// known-session record names T1's principal, and a frame of S reaches T1's connection and none of
// T2's.
func TestEdgeSessionBoundFirstRegistrationIsFencedAcrossReplicas(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_bound_race"
		replicaA  = "example-shared"
		replicaB  = "example-shared-b"
	)
	rig := newBoundRig(t, replicaA, replicaB)
	proxyA, proxyB := testnats.StartProxy(t, rig.hub.url), testnats.StartProxy(t, rig.hub.url)
	a := rig.startShared(t, replicaA, proxyA.URL())
	b := rig.startShared(t, replicaB, proxyB.URL())
	t1 := newEdgeAgentCredential(t, "ada", "tok-race-one", boundSeen)
	t2 := newEdgeAgentCredential(t, "ada", "tok-race-two", boundSeen)
	rig.dispatch.live(t, t1)
	rig.dispatch.live(t, t2)
	winnerTopic, loserTopic := issueTopic(boundSeen, boundSeen+"-60"), issueTopic(boundSeen, boundSeen+"-61")
	own, other := rig.edgeConn(t, t1, sessionID), rig.edgeConn(t, t2, sessionID)

	create := proxyA.Withhold("$KV."+bus.SessionBucket+"."+sessionID, `"edge_token":"`+t2.id+`"`)
	loser := rig.registerAsync(t, a, t2, sessionID, "epoch-loser", loserTopic)
	awaitHeld(t, create, "replica A's create of "+sessionID+"'s record for token "+t2.id)

	paused := proxyB.Withhold("$KV."+bus.InterestBucket+"."+sessionID, "")
	winner := rig.registerAsync(t, b, t1, sessionID, "epoch-winner", winnerTopic)
	awaitHeld(t, paused, "replica B's interest row write of "+sessionID+" for token "+t1.id)
	entry, found := rig.record(t, sessionID)
	if !found || !entry.BoundTo(t1.id) || entry.Delivery != "" {
		t.Fatalf("while B's registration is paused the record of %s (found %v) names token %q and delivery %q, want the binding of %s and no delivery", sessionID, found, entry.Edge.Token(), entry.Delivery, t1.id)
	}
	created := rig.revisionOf(t, sessionID)
	for _, replica := range []*listenerProcess{a, b} {
		if _, listed := rig.inHouse(t, replica, http.MethodGet, "/v1/sessions", ""); strings.Contains(listed, sessionID) {
			t.Errorf("GET /v1/sessions on the replica at port %d lists %s while only its binding stands: %s", replica.port, sessionID, listed)
		}
	}
	if status, body := rig.inHouse(t, a, http.MethodGet, "/v1/registry/"+sessionID, ""); status != http.StatusNotFound {
		t.Errorf("GET /v1/registry/%s while only its binding stands was answered %d %s, want 404", sessionID, status, body)
	}

	create.Release()
	lost := awaitAnswer(t, loser, "token "+t2.id+"'s registration of "+sessionID+" through replica A")
	requireNotBound(t, lost.status, lost.body, "token "+t2.id+"'s registration of "+sessionID+" through replica A, whose create was in flight beside T1's")
	entry, found = rig.record(t, sessionID)
	if revision := rig.revisionOf(t, sessionID); !found || revision != created || !entry.BoundTo(t1.id) || entry.Delivery != "" {
		t.Fatalf("after T2's refused registration the record of %s (found %v) stands at revision %d naming token %q and delivery %q, want T1's create at revision %d untouched",
			sessionID, found, revision, entry.Edge.Token(), entry.Delivery, created)
	}

	paused.Release()
	if won := awaitAnswer(t, winner, "token "+t1.id+"'s registration of "+sessionID+" through replica B"); won.status != http.StatusOK {
		t.Fatalf("replica B's paused registration of %s with token %s was answered %d %s", sessionID, t1.id, won.status, won.body)
	}

	entry = rig.requireBoundTo(t, sessionID, t1, "after both registrations")
	if entry.Delivery != session.DeliveryConsumer {
		t.Errorf("the record of %s names delivery %q after the winner's registration, want consumer", sessionID, entry.Delivery)
	}
	interests, err := rig.hub.js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	row, err := interests.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row: %v", sessionID, err)
	}
	var stored struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(row.Value(), &stored); err != nil {
		t.Fatalf("decode %s's interest row: %v", sessionID, err)
	}
	if !slices.Contains(stored.Topics, winnerTopic) || slices.Contains(stored.Topics, loserTopic) {
		t.Errorf("the interest row of %s holds %v, want %s and not %s", sessionID, stored.Topics, winnerTopic, loserTopic)
	}
	filter := rig.hub.consumerOf(t, sessionID).Config.FilterSubjects
	if !slices.Contains(filter, winnerTopic) || slices.Contains(filter, loserTopic) {
		t.Errorf("the consumer of %s filters on %v, want %s and not %s", sessionID, filter, winnerTopic, loserTopic)
	}
	known, err := rig.hub.js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if record, err := known.Get(sessionID); err != nil || !strings.Contains(string(record.Value()), `"principal":"edge-token:`+t1.id+`"`) {
		t.Errorf("the known-session record of %s does not name the principal edge-token:%s (%v)", sessionID, t1.id, err)
	}
	item := rig.storeComment(t, boundSeen, boundSeen+"-60")
	own.await(t, "the frame of "+sessionID+" on the winning token's connection", item.EventID)
	requireNone(t, other, "the losing token's connection of "+sessionID, item.EventID)
}
