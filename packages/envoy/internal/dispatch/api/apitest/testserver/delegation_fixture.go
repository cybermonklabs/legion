//go:build testhooks

package testserver

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testwait"
)

type DelegationAPIRig struct {
	*BrokerTokenRig
	BrokerFixture *ciphertest.DelegationRig
	Caller        *BrokerCaller
	Token         string
	Subject       string
	Person        string
	Service       string
	Sends         *atomic.Int64
}

func NewDelegationAPIRig(t *testing.T) *DelegationAPIRig {
	t.Helper()
	return NewDelegationAPIRigOn(t, nil, TestServerOptions{})
}

func NewDelegationAPIRigWithRoles(t *testing.T, roles *apitest.RoleRouteListener) *DelegationAPIRig {
	t.Helper()
	return NewDelegationAPIRigOn(t, roles, TestServerOptions{})
}

func NewDelegationAPIRigOn(t *testing.T, roles *apitest.RoleRouteListener, serving TestServerOptions) *DelegationAPIRig {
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
	listenerURL, sends := apitest.DelegationListener(t, roles)
	serving.EnvoyURL, serving.TestHooks = listenerURL, true
	serving.BrokerTokens = func(database *store.Store) *ciphertoken.Verifier {
		options := ciphertoken.Options{
			BrokerURL: fixture.Broker.URL,
			Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, fixture.Broker.UIToken)),
			Origins:   []string{apitest.TestServerURL}, Replay: dpopreplay.NewPatientDPoPProofsForTest(database.Pool), Address: auth.ForwardedAddress,
			ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true,
		}
		apitest.ServeDelegationForTest(&options)
		verifier, err := ciphertoken.New(options)
		if err != nil {
			t.Fatalf("real broker verifier: %v", err)
		}
		return verifier
	}
	handler, database, deps, served := NewRegisteredTestServer(t, serving)
	apitest.SeedPeople(t, database, ciphertest.DelegationPerson)
	return &DelegationAPIRig{
		BrokerTokenRig: &BrokerTokenRig{Handler: handler, Database: database, Deps: deps, Served: served},
		BrokerFixture:  fixture, Caller: DelegationCaller(t, fixture.Daemon.Key), Token: fixture.Response.AccessToken,
		Subject: fixture.Subject.Session, Person: issued.Person, Service: issued.Service, Sends: sends,
	}
}

func DelegationCaller(t *testing.T, key *ecdsa.PrivateKey) *BrokerCaller {
	t.Helper()
	caller := ciphertokentest.NewCallerWith(t, key)
	return &BrokerCaller{Caller: caller, Jkt: caller.JKT()}
}

func (rig *DelegationAPIRig) Send(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.Caller.Presenting(t, method, path, rig.Token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.Serve(request)
}

func (rig *DelegationAPIRig) RequireActor(t *testing.T, what string, actor model.Actor) {
	t.Helper()
	if actor.Kind != "session" || actor.ID != rig.Subject || !actor.Proven || actor.Project == nil || *actor.Project != "ACME" ||
		actor.Act == nil || actor.Act.Session != "legion-daemon:ACME" || !actor.Act.SessionProven || actor.Act.TokenID != "" || len(actor.Act.Scopes) != 0 {
		t.Fatalf("%s actor = %+v act=%+v; want proven subject %q in ACME and proven daemon act with no authority", what, actor, actor.Act, rig.Subject)
	}
	if rig.Person != "" {
		if actor.Owner == nil || *actor.Owner != rig.Person || actor.Service != nil {
			t.Fatalf("%s owner/service = %v/%v; want subject owner %q only", what, actor.Owner, actor.Service, rig.Person)
		}
	} else if actor.Owner != nil || actor.Service == nil || *actor.Service != rig.Service {
		t.Fatalf("%s owner/service = %v/%v; want subject service %q only", what, actor.Owner, actor.Service, rig.Service)
	}
}

// DeliveredMessage returns the post that create writes once its first delivery has made its last row: the
// outbox records the post's delivered_to edge after it published the receipt.
func (rig *DelegationAPIRig) DeliveredMessage(t *testing.T, create func() string) string {
	t.Helper()
	published, stop := rig.Deps.Events.Subscribe()
	defer stop()
	RelayBesideOnce(t, rig.Database)
	id := create()
	for {
		event := testwait.Receive(t, "the relay's comment.delivery receipt for "+id, published)
		if event.Type == "" {
			t.Fatalf("the event subscription closed before post %s was delivered", id)
		}
		if receipt, ok := event.Payload.(model.CommentDeliveryEventPayload); ok &&
			event.Type == "comment.delivery" && receipt.CommentID == id && receipt.Attempt == 1 {
			ctx := testwait.ReadingContext(t)
			testwait.Until(t, "the delivered_to edge of "+id, func() (written, ready bool) {
				if err := rig.Database.Pool.QueryRow(ctx, `
					select exists (select from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'delivered_to')`, id).Scan(&written); err != nil {
					t.Fatalf("read the delivered_to edge of %s: %v", id, err)
				}
				return written, written
			})
			return id
		}
	}
}

func (rig *DelegationAPIRig) Scene(t *testing.T, project apitest.ProjectFixture) apitest.DelegationScene {
	t.Helper()
	return rig.sceneOf(t, project, func(string) bool { return true })
}

var sceneParts = apitest.DelegationScene{
	ProjectFixture:  apitest.ProjectFixture{Comment: "part-comment", Message: "part-message", Ask: "part-ask"},
	DocumentComment: "part-document-comment", Mentioned: "part-mentioned", Delivered: "part-delivered", Conversation: "part-conversation",
}

// OperationScene creates only the parts of a Scene that the path or the body of the operation names.
func (rig *DelegationAPIRig) OperationScene(
	t *testing.T, project apitest.ProjectFixture, operation func(apitest.DelegationScene) apitest.DelegationOperation,
) apitest.DelegationScene {
	t.Helper()
	named := operation(sceneParts)
	text, err := json.Marshal([]any{named.Path, named.Body})
	if err != nil {
		t.Fatalf("encode the operation %s: %v", named.Name, err)
	}
	return rig.sceneOf(t, project, func(part string) bool { return bytes.Contains(text, []byte(part)) })
}

func (rig *DelegationAPIRig) sceneOf(t *testing.T, project apitest.ProjectFixture, wanted func(part string) bool) apitest.DelegationScene {
	t.Helper()
	scene := apitest.DelegationScene{ProjectFixture: project}
	if wanted(sceneParts.Comment) {
		scene.Comment = SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+project.Issue+"/comments", map[string]any{"body": "A remark on " + project.Key + "."})
	}
	if wanted(sceneParts.Message) {
		scene.Message = apitest.CreateIssueMessage(t, rig.Handler, project.Issue, map[string]any{"body": "A note on " + project.Key + "."}, "alice").ID
	}
	if wanted(sceneParts.Ask) {
		scene.Ask = SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+project.Issue+"/asks", map[string]any{"question": "Which answer for " + project.Key + "?"})
	}
	if wanted(sceneParts.DocumentComment) {
		scene.DocumentComment = SeededID(t, rig.BrokerTokenRig, "document comment", "/api/v1/artifacts/"+project.Document+"/comments", map[string]any{"body": "A project remark."})
	}
	if wanted(sceneParts.Mentioned) {
		scene.Mentioned = SeededID(t, rig.BrokerTokenRig, "mentioned comment", "/api/v1/issues/"+project.Issue+"/comments", map[string]any{
			"body": "Can you answer?", "mentions": []map[string]any{{"target": "session:" + rig.Subject}},
		})
		SettledCommentDeliveries(t, rig.Database, scene.Mentioned)
	}
	if wanted(sceneParts.Delivered) {
		scene.Delivered = rig.DeliveredMessage(t, func() string {
			return apitest.CreateIssueMessage(t, rig.Handler, project.Issue, map[string]any{
				"body": "An issue delivery.", "target": "session:" + rig.Subject, "delivery": "btw",
			}, "alice").ID
		})
	}
	if wanted(sceneParts.Conversation) {
		scene.Conversation = rig.DeliveredMessage(t, func() string {
			return CreatedID(t, apitest.PostAgentMessage(t, rig.Handler, rig.Subject, map[string]any{"body": "A conversation question.", "delivery": "btw"}, "alice"))
		})
	}
	return scene
}

func (rig *DelegationAPIRig) EventActor(t *testing.T, eventType, id string) model.Actor {
	t.Helper()
	return apitest.ScanEventActor(t, rig.Database, `select actor from events where type = $1 and (payload->>'id' = $2 or payload->>'comment_id' = $2 or payload->>'message_id' = $2) order by id desc limit 1`, eventType, id)
}
