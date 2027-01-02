//go:build testhooks

package testserver

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const DelegationProject = "ACME"

// DelegationAPIRig is Dispatch in front of the secrets broker's fake, with the token of a session
// that the Legion daemon of DelegationProject acts for. The daemon's key is Caller's, and its own
// token is DaemonToken.
type DelegationAPIRig struct {
	*BrokerTokenRig
	Fake        *cipherfake.Broker
	DaemonToken string
	Caller      *BrokerCaller
	Token       string
	Subject     string
	Person      string
	Service     string
	Sends       *atomic.Int64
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
	fake := cipherfake.New()
	brokerServer := httptest.NewServer(fake)
	testcleanup.Add(t, brokerServer.Close)
	caller := NewBrokerCaller(t)
	listenerURL, sends := apitest.DelegationListener(t, roles)
	serving.EnvoyURL, serving.TestHooks = listenerURL, true
	serving.BrokerTokens = apitest.StubBrokerTokensAt(t, brokerServer.URL, apitest.ServeDelegationForTest)
	handler, database, deps, served := NewRegisteredTestServer(t, serving)
	daemon := LiveDaemonTokenOf(caller.Jkt, DelegationProject)
	daemon.Person = "daemon@example.com"
	subject := cipherfake.Token{Session: "acme-agent", Person: "agent@example.com"}
	apitest.SeedPeople(t, database, subject.Person)
	rig := &DelegationAPIRig{
		BrokerTokenRig: &BrokerTokenRig{Handler: handler, Database: database, Deps: deps, Served: served},
		Fake:           fake, DaemonToken: fake.MintToken(daemon), Caller: caller, Sends: sends,
	}
	return rig.ActingFor(subject)
}

// ActingFor is the rig with the daemon's token for another session, whose name and whose person or
// service subject holds.
func (rig *DelegationAPIRig) ActingFor(subject cipherfake.Token) *DelegationAPIRig {
	acting := *rig
	acting.Token = rig.Fake.MintDelegatedToken(rig.DaemonToken, subject)
	acting.Subject, acting.Person, acting.Service = subject.Session, subject.Person, subject.Service
	return &acting
}

// SubjectsOwnToken is the token that the session holds itself, with the caller whose key it is bound
// to.
func (rig *DelegationAPIRig) SubjectsOwnToken(t *testing.T) (string, *BrokerCaller) {
	t.Helper()
	caller := NewBrokerCaller(t)
	return rig.Fake.MintToken(cipherfake.Token{
		Session: rig.Subject, Person: rig.Person, Service: rig.Service,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{DelegationProject}, Thumbprint: caller.Jkt,
	}), caller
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
// outbox writes what the receipt states in the transaction that records the receipt as published.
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
			testwait.Until(t, "the outbox's record of the receipt for "+id, func() (recorded, ready bool) {
				if err := rig.Database.Pool.QueryRow(ctx, `select published_at is not null from event_delivery where id = $1`, event.ID).Scan(&recorded); err != nil {
					t.Fatalf("read the outbox's record of the receipt for %s: %v", id, err)
				}
				return recorded, recorded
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
