//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type IdentityRig struct {
	BrokerTokenRig
	admission *envoybustest.Client
}

func NewIdentityListener(t *testing.T) string {
	t.Helper()
	const sessions = `[{"session_id":"` + apitest.BrokerTestSession + `","title":"alice's agent","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+apitest.BrokerTestSession:
			apitest.WriteSessionRecord(t, w, sessions, apitest.BrokerTestSession)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"identity-envelope","recipient":"` + apitest.BrokerTestSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func NewIdentityRigOn(t *testing.T, envoyURL string) *IdentityRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	handler, database, deps := NewTestServer(t, TestServerOptions{
		EnvoyURL: envoyURL,
		BrokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: broker.Server.URL,
				Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, apitest.CredentialTestAccountToken)),
				Origins:   []string{apitest.TestServerURL},
				Replay:    dpopreplay.NewArmedDPoPProofs(database.Pool, apitest.StubBrokerArm(t)),
				Address:   auth.ForwardedAddress,
				WaitArm:   apitest.StubBrokerArm(t),
			})
			if err != nil {
				t.Fatalf("build the broker token verifier: %v", err)
			}
			return verifier
		},
	})
	return &IdentityRig{BrokerTokenRig: BrokerTokenRig{Handler: handler, Deps: deps, Database: database, Broker: broker}}
}

func (r *IdentityRig) SeedRoutedIssue(t *testing.T) string {
	t.Helper()
	if created := r.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := r.AsPerson(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Who is who", "spec": "# Spec\n\nA passage.",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", issue.Code, issue.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
	if routed := r.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"route": "role:" + apitest.IdentityRole}); routed.Code != http.StatusOK {
		t.Fatalf("route the issue to the role: status=%d body=%s", routed.Code, routed.Body.String())
	}
	return key
}

func (r *IdentityRig) Created(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func (r *IdentityRig) StoredAuthor(t *testing.T, comment string) model.Actor {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodGet, "/api/v1/comments/"+comment, nil, apitest.BrokerTestPerson)
	if response.Code != http.StatusOK {
		t.Fatalf("read comment %s: status=%d body=%s", comment, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Comment struct {
			Author model.Actor `json:"author"`
		} `json:"comment"`
	}](t, response).Comment.Author
}

func (r *IdentityRig) Page(t *testing.T, person, login string) graph.PersonNodesForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodGet, "/api/v1/people/"+url.PathEscape(person)+"/nodes", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read the page of %q as %s: status=%d body=%s", person, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[graph.PersonNodesForTest](t, response)
}

func (r *IdentityRig) AliasOf(t *testing.T, session string) string {
	t.Helper()
	aliases := r.CurrentOut(t, graphstore.KindSession, session, graphstore.TupleAliasOf)
	if len(aliases) != 1 || aliases[0].ToKind != graphstore.KindPerson {
		t.Fatalf("the session %s is an alias of %+v, want one person", session, aliases)
	}
	return aliases[0].ToID
}

func (r *IdentityRig) CurrentOut(t *testing.T, kind, id, tuple string) []graphstore.Tuple {
	t.Helper()
	tuples, err := graphstore.CurrentOut(context.Background(), r.Database.Pool, kind, id, []string{tuple})
	if err != nil {
		t.Fatalf("read the %s tuples out of %s %s: %v", tuple, kind, id, err)
	}
	return tuples
}

func (r *IdentityRig) CurrentIn(t *testing.T, kind, id, tuple string) []graphstore.Tuple {
	t.Helper()
	tuples, err := graphstore.CurrentIn(context.Background(), r.Database.Pool, kind, id, []string{tuple})
	if err != nil {
		t.Fatalf("read the %s tuples into %s %s: %v", tuple, kind, id, err)
	}
	return tuples
}

func (r *IdentityRig) Publish(t *testing.T, issue string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	holder := apitest.ProvedSessionHoldsTheRole{}
	if r.admission == nil {
		r.admission = ControllerDeliveryAdmission(t, r.Database)
	}
	publisher := AdmittedOutboxPublisher{Publisher: apitest.AcceptingPublisher{}, Admission: r.admission}
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: r.Database, Publisher: publisher, Broker: r.Deps.Events,
			Listen:     r.Database.Pool.Listener,
			Intents:    RelayOf(r.Deps),
			RoleClaims: holder, Sessions: holder,
			ControllerDeliveryGate: true,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once publish cancelled it", stopped)
	}()
	testwait.Until(t, fmt.Sprintf("the outbox to publish every event of %s (the count unpublished)", issue), func() (int, bool) {
		unpublished := apitest.UnpublishedEvents(t, r.Database, issue)
		return unpublished, unpublished == 0
	})
}
