package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestDefinitionTransportUsesCurrentReceivingCredential(t *testing.T) {
	t.Parallel()
	var registration atomic.Int32
	var mu sync.Mutex
	var received []listenerwire.SendRequest
	var resolverErrors []error
	var refused int
	database := storetest.Open(t)
	upstream, _ := newFakeListener(t, nil, nil)
	forward := standInProxy(t, upstream)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+askWriter:
			if r.URL.Query().Get("view") != listenerwire.SessionAccessView {
				WriteJSON(w, http.StatusOK, map[string]any{
					"session_id": askWriter, "state": "live", "machine_id": "m1", "host": "m1",
					"capabilities": []string{"btw", "steer"}, "roles": []string{},
				})
				return
			}
			projects := []string{"RWD"}
			generation := "permitted-registration"
			switch registration.Load() {
			case 1:
				projects = []string{}
				generation = "replacement-registration"
			case 2:
				w.WriteHeader(http.StatusForbidden)
				return
			}
			WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
				SessionID: askWriter, Registration: generation,
				Credential: &envoybus.SessionCredential{Person: "bob", Projects: projects, Broker: true},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			received = append(received, send)
			mu.Unlock()
			if send.Payload == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			actor := access.RecipientActor(askWriter, "bob", []string{"RWD"}, true, "")
			allowed, err := withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(r.Context(), database.Pool, actor, contracts.Envelope{
				Source: "dispatch", SourceEventID: send.IdempotencyKey, Payload: *send.Payload,
			})
			if err != nil || !allowed {
				mu.Lock()
				resolverErrors = append(resolverErrors, err)
				refused++
				mu.Unlock()
				w.WriteHeader(http.StatusForbidden)
				return
			}
			WriteJSON(w, http.StatusOK, map[string]any{"event_id": "definition-envelope", "recipient": send.TargetSession})
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	stand := modeltest.New(t, modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`,
	}})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		store:         database, envoyURL: listener.URL, envoyTimeout: 2 * time.Second, relay: true,
	})
	rig := &rewriteRig{t: t, handler: handler, database: database, served: served, stand: stand}
	rig.issue = createInteractionIssue(t, handler, "RWD", "Rewrite issue", "The store holds the held texts.\n").Key
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	seedExec(t, database, "make the definition private", `update projects set visibility = 'private', owner = 'alice' where key = 'RWD'`)
	seedExec(t, database, "restrict the receiving person", `update people set member_kind = 'restricted' where email = 'bob'`)
	grant := func(t *testing.T) {
		t.Helper()
		seedExec(t, database, "grant the receiving person access", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('RWD', 'person', 'bob', '{"kind":"user","id":"alice"}') on conflict do nothing`)
	}
	grant(t)
	seedExec(t, database, "keep a different historical session owner", `insert into agent_sessions (id, person) values ($1, 'alice')
		on conflict (id) do update set person = excluded.person`, askWriter)

	sendCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(received)
	}
	defined := rig.define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	question := defined.Agent.Question
	if defined.Agent.State != definitionAgentWaiting || question == "" || sendCount() != 1 {
		t.Fatalf("private permitted definition: agent=%+v sends=%d, want one waiting question", defined.Agent, sendCount())
	}
	resume := func(t *testing.T, wantError bool, wantSends int) {
		t.Helper()
		err := rig.served.resumeSideQuestion(store.WithSystemWork(t.Context()), defined.ID)
		if (err != nil) != wantError {
			t.Fatalf("resume definition: %v, want error=%t", err, wantError)
		}
		if got := sendCount(); got != wantSends {
			t.Fatalf("definition sends = %d, want %d", got, wantSends)
		}
	}

	t.Run("private_permitted_recipient_and_canonical_identity", func(t *testing.T) {
		mu.Lock()
		send, denied, failures := received[0], refused, append([]error(nil), resolverErrors...)
		mu.Unlock()
		if denied != 0 {
			t.Fatalf("the listener's canonical resolver refused the permitted definition: %v", failures)
		}
		var frame struct {
			DefinitionID string `json:"definition_id"`
			Event        struct {
				Type    string `json:"type"`
				Payload struct {
					ID   string `json:"id"`
					Body string `json:"body"`
				} `json:"payload"`
			} `json:"event"`
			Delivery struct {
				Mode string `json:"mode"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.DefinitionID != defined.ID || frame.Event.Type != "message.created" || frame.Event.Payload.ID != defined.ID ||
			frame.Event.Payload.Body != question || frame.Delivery.Mode != "btw" || send.TargetSession != askWriter ||
			send.IdempotencyKey != "definition:"+defined.ID || string(send.ExpectsReply) != `"required"` {
			t.Fatalf("definition transport changed its identity or client body: frame=%+v send=%+v", frame, send)
		}
		if messages := countRows(t, database, `select count(*) from messages where id = $1::uuid`, defined.ID); messages != 0 {
			t.Fatalf("definition transport inserted %d message rows, want none", messages)
		}
	})

	t.Run("revoked_access_keeps_the_question_pending", func(t *testing.T) {
		rig.oweSideQuestion(defined.ID)
		seedExec(t, database, "revoke current receiving access", `delete from project_access where project_key = 'RWD' and principal_kind = 'person' and principal = 'bob'`)
		resume(t, true, 1)
		if stored := rig.storedSideQuestion(defined.ID); !stored.owed || !stored.asks(askWriter, question) {
			t.Fatalf("revocation lost the pending side question: %v", stored)
		}
		grant(t)
	})

	t.Run("replaced_registration_does_not_inherit_history", func(t *testing.T) {
		registration.Store(1)
		resume(t, true, 1)
		if stored := rig.storedSideQuestion(defined.ID); !stored.owed || !stored.asks(askWriter, question) {
			t.Fatalf("replacement lost the pending side question: %v", stored)
		}
	})

	t.Run("unread_registration_recovers_without_losing_the_question", func(t *testing.T) {
		registration.Store(2)
		resume(t, true, 1)
		if stored := rig.storedSideQuestion(defined.ID); !stored.owed || !stored.asks(askWriter, question) {
			t.Fatalf("lookup failure lost the pending side question: %v", stored)
		}
		registration.Store(0)
		resume(t, false, 2)
		if stored := rig.storedSideQuestion(defined.ID); stored.owed || !stored.asks(askWriter, question) {
			t.Fatalf("recovery did not settle the permitted question: %v", stored)
		}
	})

	t.Run("definition_write_refuses_only_when_it_gives_the_recipient_an_item", func(t *testing.T) {
		registration.Store(1)
		for _, version := range []string{"v1", "v2"} {
			before := countRows(t, database, `select count(*) from definitions`)
			beforeWords := countRows(t, database, `select count(*) from word_questions where source = 'define'`)
			response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/definitions",
				map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
			if response.Code != http.StatusForbidden || responseCode(t, response) != "SESSION_OUTSIDE_PROJECT" {
				t.Fatalf("%s definition giving a hidden recipient an item: %d %s, want 403 SESSION_OUTSIDE_PROJECT", version, response.Code, response.Body.String())
			}
			if after := countRows(t, database, `select count(*) from definitions`); after != before {
				t.Fatalf("%s refused definition changed stored definitions: %d -> %d", version, before, after)
			}
			if after := countRows(t, database, `select count(*) from word_questions where source = 'define'`); after != beforeWords {
				t.Fatalf("%s refused definition changed stored word questions: %d -> %d", version, beforeWords, after)
			}
		}
		withoutRecipient := rig.define("alice", map[string]any{"ask_id": askID, "words": []string{"Rewrite issue"}})
		if withoutRecipient.Agent.State != definitionAgentNone || sendCount() != 2 {
			t.Fatalf("definition giving no item to the differently credentialed writer: agent=%+v sends=%d", withoutRecipient.Agent, sendCount())
		}
	})
}
