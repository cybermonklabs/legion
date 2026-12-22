package api

import (
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const delegationOnlyCode = "DELEGATION_ONLY_TOKEN"

// Reflection keeps the same handler assertions runnable before the verifier gains its opt-in.
func serveDelegationForTest(options *ciphertoken.Options) {
	field := reflect.ValueOf(options).Elem().FieldByName("ServesDelegation")
	if field.IsValid() && field.CanSet() && field.Kind() == reflect.Bool {
		field.SetBool(true)
	}
}

func delegationWireAnswer(t *testing.T, jkt, session string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"active": true, "sub": session, "session": session,
		"act":    map[string]any{"sub": "legion-daemon:ACME"},
		"person": "alice", "project_scope": "delegated", "projects": []string{"ACME"},
		"scope": "", "exp": time.Now().Add(time.Hour).Unix(),
		"client_id": ciphertoken.ExchangeClientID, "jkt": jkt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

type delegationAPIRig struct {
	*brokerTokenRig
	brokerFixture *ciphertest.DelegationRig
	caller        *brokerCaller
	token         string
	subject       string
	person        string
	service       string
	sends         *atomic.Int64
}

func delegationListener(t *testing.T, roles *roleRouteListener) (string, *atomic.Int64) {
	t.Helper()
	sends := new(atomic.Int64)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case roles != nil && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			roles.serve(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": session, "title": "agent", "machine_id": "test-machine", "dir": "/workspace",
				"roles": []string{}, "capabilities": []string{"aside", "btw", "steer"}, "last_seen": time.Now().UnixMilli(),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener delivery: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sequence := sends.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": fmt.Sprintf("delegation-delivery-%d", sequence), "recipient": input["target_session"]})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL, sends
}

func newDelegationAPIRig(t *testing.T) *delegationAPIRig {
	t.Helper()
	return newDelegationAPIRigWithRoles(t, nil)
}

func newDelegationAPIRigWithRoles(t *testing.T, roles *roleRouteListener) *delegationAPIRig {
	t.Helper()
	fixture := ciphertest.NewDelegationRig(t)
	if fixture.Response.Status != http.StatusOK || fixture.Response.AccessToken == "" {
		t.Fatalf("real broker delegation issuance = %d %s; want 200 and an access token before Dispatch proof", fixture.Response.Status, fixture.Response.Body)
	}
	var issued struct {
		Active       bool     `json:"active"`
		Subject      string   `json:"sub"`
		Session      string   `json:"session"`
		ProjectScope string   `json:"project_scope"`
		Projects     []string `json:"projects"`
		Person       string   `json:"person"`
		Service      string   `json:"service"`
		Act          struct {
			Subject string `json:"sub"`
		} `json:"act"`
	}
	raw := fixture.Broker.RawIntrospect(t, fixture.Response.AccessToken)
	if err := json.Unmarshal(raw, &issued); err != nil {
		t.Fatalf("decode real authenticated introspection: %v", err)
	}
	if !issued.Active || issued.Subject != fixture.Subject.Session || issued.Session != fixture.Subject.Session ||
		issued.Act.Subject != "legion-daemon:ACME" || issued.ProjectScope != "delegated" ||
		len(issued.Projects) != 1 || issued.Projects[0] != "ACME" || issued.Person != ciphertest.DelegationPerson {
		t.Fatalf("real issued delegation introspection = %s; want subject, daemon act and subject's ACME owner", raw)
	}
	listenerURL, sends := delegationListener(t, roles)
	serving := testServerOptions{
		envoyURL: listenerURL, testHooks: true,
		brokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			options := ciphertoken.Options{
				BrokerURL: fixture.Broker.URL,
				Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, fixture.Broker.UIToken)),
				Origins:   []string{testServerURL}, Replay: dpopreplay.NewDPoPProofs(database.Pool), Address: auth.ForwardedAddress,
				ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true,
			}
			serveDelegationForTest(&options)
			verifier, err := ciphertoken.New(options)
			if err != nil {
				t.Fatalf("real broker verifier: %v", err)
			}
			return verifier
		},
	}
	handler, database, deps, served := newRegisteredTestServer(t, serving)
	seedPeople(t, database, ciphertest.DelegationPerson)
	return &delegationAPIRig{
		brokerTokenRig: &brokerTokenRig{handler: handler, database: database, deps: deps, served: served},
		brokerFixture:  fixture, caller: delegationCaller(t, fixture.Daemon.Key), token: fixture.Response.AccessToken,
		subject: fixture.Subject.Session, person: issued.Person, service: issued.Service, sends: sends,
	}
}

func delegationCaller(t *testing.T, key *ecdsa.PrivateKey) *brokerCaller {
	t.Helper()
	caller := ciphertokentest.NewCallerWith(t, key)
	return &brokerCaller{caller: caller, jkt: caller.JKT()}
}

func (rig *delegationAPIRig) send(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.caller.presenting(t, method, path, rig.token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.serve(request)
}

func requireDelegationStatus(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s = %d %s; want %d", what, response.Code, response.Body.String(), status)
	}
}

func requireDelegationRefusal(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	refusal := gateRefusalOf(response)
	if response.Code != http.StatusForbidden || refusal.Code != delegationOnlyCode ||
		!strings.Contains(strings.ToLower(refusal.Error), "delegat") || response.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("%s = %d %s; want 403 %s naming delegation narrowing without a challenge", what, response.Code, response.Body.String(), delegationOnlyCode)
	}
}

// A keyed replay answers the resource as it now stands (TestAReplayKeepsTheFirstAnswersShape),
// so the record's id and recorded actor, not the bytes, show which write it replayed.
func requireDelegationReplay(t *testing.T, what string, first, again *httptest.ResponseRecorder) {
	t.Helper()
	var original, replay struct {
		ID     string      `json:"id"`
		Author model.Actor `json:"author"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil || original.ID == "" {
		t.Fatalf("%s: the first answer names no record: %v %s", what, err, first.Body.String())
	}
	if err := json.Unmarshal(again.Body.Bytes(), &replay); err != nil || again.Code != first.Code || !replayed(again) ||
		replay.ID != original.ID || !reflect.DeepEqual(replay.Author, original.Author) {
		t.Fatalf("%s = %d %s (replayed %v); want record %s replayed with its original actor", what, again.Code, again.Body.String(), replayed(again), original.ID)
	}
}

func (rig *delegationAPIRig) requireActor(t *testing.T, what string, actor model.Actor) {
	t.Helper()
	if actor.Kind != "session" || actor.ID != rig.subject || !actor.Proven || actor.Project == nil || *actor.Project != "ACME" ||
		actor.Act == nil || actor.Act.Session != "legion-daemon:ACME" || !actor.Act.SessionProven || actor.Act.TokenID != "" || len(actor.Act.Scopes) != 0 {
		t.Fatalf("%s actor = %+v act=%+v; want proven subject %q in ACME and proven daemon act with no authority", what, actor, actor.Act, rig.subject)
	}
	if rig.person != "" {
		if actor.Owner == nil || *actor.Owner != rig.person || actor.Service != nil {
			t.Fatalf("%s owner/service = %v/%v; want subject owner %q only", what, actor.Owner, actor.Service, rig.person)
		}
	} else if actor.Owner != nil || actor.Service == nil || *actor.Service != rig.service {
		t.Fatalf("%s owner/service = %v/%v; want subject service %q only", what, actor.Owner, actor.Service, rig.service)
	}
}

type delegationScene struct {
	projectFixture
	documentComment string
	mentioned       string
	delivered       string
	conversation    string
}

// deliveredMessage waits for the relay's committed receipt before a test reads its effects: the
// comment.delivery of attempt 1 of the post create wrote, since every post a message route writes is
// a comment. Subscribe before the write so a fast relay cannot publish the receipt before the wait
// begins.
func (rig *delegationAPIRig) deliveredMessage(t *testing.T, create func() string) string {
	t.Helper()
	published, stop := rig.deps.Events.Subscribe()
	defer stop()
	relayBesideOnce(t, rig.database)
	id := create()
	for {
		event := testwait.Receive(t, "the relay's comment.delivery receipt for "+id, published)
		if event.Type == "" {
			t.Fatalf("the event subscription closed before post %s was delivered", id)
		}
		if receipt, ok := event.Payload.(model.CommentDeliveryEventPayload); ok &&
			event.Type == "comment.delivery" && receipt.CommentID == id && receipt.Attempt == 1 {
			return id
		}
	}
}

func (rig *delegationAPIRig) scene(t *testing.T, project projectFixture) delegationScene {
	t.Helper()
	scene := delegationScene{projectFixture: project}
	scene.comment = seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+project.issue+"/comments", map[string]any{"body": "A remark on " + project.key + "."})
	scene.message = createIssueMessage(t, rig.handler, project.issue, map[string]any{"body": "A note on " + project.key + "."}, "alice").ID
	scene.ask = seededID(t, rig.brokerTokenRig, "ask", "/api/v1/issues/"+project.issue+"/asks", map[string]any{"question": "Which answer for " + project.key + "?"})
	scene.documentComment = seededID(t, rig.brokerTokenRig, "document comment", "/api/v1/artifacts/"+project.document+"/comments", map[string]any{"body": "A project remark."})
	scene.mentioned = seededID(t, rig.brokerTokenRig, "mentioned comment", "/api/v1/issues/"+project.issue+"/comments", map[string]any{
		"body": "Can you answer?", "mentions": []map[string]any{{"target": "session:" + rig.subject}},
	})
	settledCommentDeliveries(t, rig.database, scene.mentioned)
	scene.delivered = rig.deliveredMessage(t, func() string {
		return createIssueMessage(t, rig.handler, project.issue, map[string]any{
			"body": "An issue delivery.", "target": "session:" + rig.subject, "delivery": "btw",
		}, "alice").ID
	})
	scene.conversation = rig.deliveredMessage(t, func() string {
		return createdID(t, postAgentMessage(t, rig.handler, rig.subject, map[string]any{"body": "A conversation question.", "delivery": "btw"}, "alice"))
	})
	return scene
}

func (rig *delegationAPIRig) eventActor(t *testing.T, eventType, id string) model.Actor {
	t.Helper()
	return scanEventActor(t, rig.database, `select actor from events where type = $1 and (payload->>'id' = $2 or payload->>'comment_id' = $2 or payload->>'message_id' = $2) order by id desc limit 1`, eventType, id)
}

func delegationKeyCount(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func delegationEffectSnapshot(t *testing.T, rig *delegationAPIRig) string {
	t.Helper()
	settlePendingDocuments(t, rig.database, rig.served)
	awaitBackgroundWrites(t, rig.served)
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'comments', (select jsonb_agg(to_jsonb(c) order by c.id) from comments c),
			'messages', (select jsonb_agg(to_jsonb(m) order by m.id) from messages m),
			'comment_deliveries', (select jsonb_agg(to_jsonb(d) order by d.comment_id, d.target, d.attempt) from comment_deliveries d),
			'message_deliveries', (select jsonb_agg(to_jsonb(d) order by d.message_id, d.attempt) from message_deliveries d),
			'asks', (select jsonb_agg(to_jsonb(a) order by a.id) from asks a),
			'issues', (select jsonb_agg(to_jsonb(i) order by i.key) from issues i),
			'artifacts', (select jsonb_agg(to_jsonb(a) order by a.id) from artifacts a),
			'versions', (select jsonb_agg(to_jsonb(v) order by v.artifact_id, v.number) from artifact_versions v),
			'events', (select count(*) from events),
			'keys', (select count(*) from request_keys),
			'tokens', (select count(*) from agent_tokens)
		)::text
	`).Scan(&state); err != nil {
		t.Fatalf("snapshot domain effects: %v", err)
	}
	return fmt.Sprintf("%d:%s", rig.sends.Load(), state)
}
