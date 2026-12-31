package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const deliveryProofOrigin = "https://dispatch.example"

type dispatchListenerReplyRig struct {
	*roleRouteRig
	gate *gateRig
	key  string
}

func newDispatchListenerReplyRig(t *testing.T) *dispatchListenerReplyRig {
	t.Helper()
	gate := newGateRig(t)
	listener, account := dispatchsListener(t, gate.deps, gate.mux)
	sends := &sendWatch{}
	front := httptest.NewServer(sends.wrap(listener))
	t.Cleanup(front.Close)
	verifier := listenerBrokerTokensOver(t, gate.broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) {
		options.Origins = []string{deliveryProofOrigin}
	}).verifier.Load()
	dispatch := &dispatchRig{warm: gate.deps, database: migratedDispatchDatabase(t)}
	dispatch.dispatch = roleRouteDispatchMux(t, dispatch.database, front.URL, gate.harness.client, func(in *dispatchapi.DepsInput) {
		presentAccountToken(in, account)
		in.BrokerTokens = verifier
	})
	return &dispatchListenerReplyRig{
		roleRouteRig: &roleRouteRig{dispatchRig: dispatch, sends: sends},
		gate:         gate, key: dispatch.issueKey(t, "Dispatch replies after listener delivery"),
	}
}

func (rig *dispatchListenerReplyRig) token(id, person string) string {
	name := "delivery-" + id + "-" + person
	answer := sessionAnswer(id, person, rig.gate.caller.JKT())
	answer.ProjectScope, answer.Projects, answer.Scope = ciphertoken.ProjectScopeNamed, []string{"TEST"}, "dispatch.write"
	rig.gate.broker.Says(name, answer)
	return name
}

func (rig *dispatchListenerReplyRig) receiver(t *testing.T, id, person string) (*rigSession, string) {
	t.Helper()
	token := rig.token(id, person)
	standIn := startCopiesStandIn(t, rig.gate.url, id, answerDone)
	registration := mustJSON(t, map[string]any{
		"session_id": id, "title": id, "self_subscribed": true, "topics": []string{},
		"capabilities": []string{"btw", "steer", "aside"},
		"delivery":     map[string]any{"consumer": true, "epoch": "epoch-" + id},
	})
	requireStatus(t, rig.gate.postOn(t, token, "/v1/interests/subscribe", string(registration)),
		http.StatusOK, "register a receiver that advertises the message's delivery mode")
	return &rigSession{id: id, standIn: standIn}, token
}

func (rig *dispatchListenerReplyRig) claimAs(t *testing.T, id, token, role, previous string) *httptest.ResponseRecorder {
	t.Helper()
	fields := map[string]string{"session_id": id, "role": role}
	if previous != "" {
		fields["previous_session_id"] = previous
	}
	return rig.gate.postOn(t, token, "/v1/roles/set", string(mustJSON(t, fields)))
}

func (rig *dispatchListenerReplyRig) message(t *testing.T, target, text string) (string, string) {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+rig.key+"/messages", map[string]string{
		"target": target, "delivery": "btw", "body": text,
	})
	requireStatus(t, created, http.StatusCreated, "post the issue message")
	message := decodeRigBody[rigMessage](t, created)
	try := rig.awaitTry(t, "the original attempt to settle", messageTry, settled, message.ID)
	if try.attempt.Error != nil || try.attempt.SessionID == nil {
		t.Fatalf("original message attempt: %s, want a settled send", try.String())
	}
	var state string
	var receipt int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select state, receipt_event_id from delivery_intents
		where post_kind = 'message' and post_id = $1 and target = $2 and attempt = 1
	`, message.ID, target).Scan(&state, &receipt); err != nil || receipt <= 0 {
		t.Fatalf("the settled delivery of %s has receipt %d state %q: %v", message.ID, receipt, state, err)
	}
	t.Logf("Dispatch message %s attempt 1 recorded %s for %s at receipt event %d", message.ID, state, *try.attempt.SessionID, receipt)
	return message.ID, *try.attempt.SessionID
}

func (rig *dispatchListenerReplyRig) v2Reply(t *testing.T, message, session, token string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v2/messages/" + message + "/replies"
	body := map[string]any{"attempt": 1, "body": "Use release 4.",
		"actor": map[string]string{"kind": "session", "id": session}}
	signed := rig.gate.caller.Signed(t, http.MethodPost, deliveryProofOrigin+path, token)
	req := httptest.NewRequest(http.MethodPost, deliveryProofOrigin+path, strings.NewReader(string(mustJSON(t, body))))
	req.Header = signed.Header.Clone()
	req.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(answer, req)
	return answer
}

func (rig *dispatchListenerReplyRig) requireReply(t *testing.T, message, id string, response *httptest.ResponseRecorder) {
	t.Helper()
	requireStatus(t, response, http.StatusCreated, "the actual receiver replies to the original attempt")
	reply := decodeRigBody[model.Message](t, response)
	if reply.Author.ID != id || !reply.Author.Proven {
		t.Fatalf("reply author = %+v, want proven %s", reply.Author, id)
	}
	var held *string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select reply_id::text from message_deliveries where message_id = $1 and attempt = 1
	`, message).Scan(&held); err != nil || held == nil || *held != reply.ID {
		t.Fatalf("original attempt reply = %v, %v, want %s", held, err, reply.ID)
	}
}

func TestDispatchReplyFollowsActualListenerDelivery(t *testing.T) {
	t.Parallel()
	t.Run("role changes before send", func(t *testing.T) {
		rig := newDispatchListenerReplyRig(t)
		const role, text = "reply-parity-role", "Current holder receives the kept issue message"
		old, oldToken := rig.receiver(t, "ses_parity_role_old", "alice")
		next, nextToken := rig.receiver(t, "ses_parity_role_next", "alice")
		other, otherToken := rig.receiver(t, "ses_parity_role_other", "bob")
		requireStatus(t, rig.claimAs(t, old.id, oldToken, role, ""), http.StatusOK, "claim the generic role")
		claimed := make(chan *httptest.ResponseRecorder, 1)
		rig.sends.beforeNextSend(func() {
			claimed <- rig.claimAs(t, next.id, nextToken, role, "")
		})
		message, pinned := rig.message(t, "role:"+role, text)
		requireStatus(t, testwait.Receive(t, "move the role between lookup and send", claimed), http.StatusOK, "the new role claim")
		if pinned != old.id {
			t.Fatalf("original attempt was pinned to %q, want %q before the role moved", pinned, old.id)
		}
		frames := rig.heard(t, next, []string{text})
		receivedOnce(t, next, role, frames, text)
		if !strings.Contains(frames[text][0].item.Payload, message) {
			t.Fatalf("the role frame carries no original Dispatch message %s", message)
		}
		for _, negative := range []*rigSession{old, other} {
			if got := rig.heard(t, negative, nil, text)[text]; len(got) != 0 {
				t.Errorf("%s received %d copies of the moved role message", negative.id, len(got))
			}
		}
		requireStatus(t, rig.v2Reply(t, message, other.id, otherToken), http.StatusForbidden, "an unrelated session cannot reply")
		rig.requireReply(t, message, next.id, rig.v2Reply(t, message, next.id, nextToken))
	})

	t.Run("principal-checked successor", func(t *testing.T) {
		rig := newDispatchListenerReplyRig(t)
		const role, text = "reply-parity-replaced", "The successor receives this unread issue message"
		old, oldToken := rig.receiver(t, "ses_parity_direct_old", "alice")
		requireStatus(t, rig.claimAs(t, old.id, oldToken, role, ""), http.StatusOK, "claim the role before the source stops")
		rig.gate.crash(t, old.id, old.standIn)
		rig.gate.sessionClock.advance(session.LiveWindow + 30*time.Second)
		message, pinned := rig.message(t, "session:"+old.id, text)
		if pinned != old.id {
			t.Fatalf("direct attempt was pinned to %q, want the original %q", pinned, old.id)
		}
		oldSubject := contracts.LegacyAgentSubject(old.id)
		oldCopies := rig.storedWith(t, oldSubject, text)
		if oldCopies != 1 {
			t.Fatalf("the original subject has %d copies before handover, want 1", oldCopies)
		}
		next, nextToken := rig.receiver(t, "ses_parity_direct_next", "alice")
		other, otherToken := rig.receiver(t, "ses_parity_direct_other", "bob")
		claim := rig.claimAs(t, next.id, nextToken, role, old.id)
		requireStatus(t, claim, http.StatusOK, "claim the role with its same-principal predecessor")
		for _, warning := range decodeRigBody[roleSetResponse](t, claim).Warnings {
			if strings.Contains(warning, old.id) {
				t.Fatalf("listener warned about handing over %s: %s", old.id, warning)
			}
		}
		read, res := readSuccessorsAs(t, rig.gate.mux, old.id, rigDispatchPrincipal)
		requireStatus(t, res, http.StatusOK, "read the listener's successors")
		if !slices.Equal(read.Successors, []string{next.id}) || read.Principal != "named:TEST:alice" {
			t.Fatalf("the listener proves %+v, want exactly %s under its original principal", read, next.id)
		}
		frames := rig.heard(t, next, []string{text})
		receivedOnce(t, next, "", frames, text)
		copy := frames[text][0].item
		if !strings.Contains(copy.Payload, message) || copy.Topic != contracts.LegacyAgentSubject(next.id) {
			t.Fatalf("the copied frame has subject %q and payload %s, want original message %s on %s", copy.Topic, copy.Payload, message, next.id)
		}
		if got := rig.heard(t, other, nil, text)[text]; len(got) != 0 {
			t.Errorf("the unrelated session received %d copies of the direct message", len(got))
		}
		for _, stored := range rig.stored(t, oldSubject) {
			if strings.Contains(string(stored.Data), copy.DedupeKey) {
				t.Errorf("the successor's copied frame is also on the original subject %s", oldSubject)
			}
		}
		requireStatus(t, rig.v2Reply(t, message, other.id, otherToken), http.StatusForbidden, "an unrelated session cannot reply")
		wrong := rig.token(next.id, "bob")
		requireStatus(t, rig.v2Reply(t, message, next.id, wrong), http.StatusForbidden, "the receiving session's token must hold the original principal")
		rig.requireReply(t, message, next.id, rig.v2Reply(t, message, next.id, nextToken))
	})
}
