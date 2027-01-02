//go:build testhooks

package testserver

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func LiveDaemonToken(jkt string) ciphertoken.Introspection {
	token := apitest.LiveNamedToken(jkt)
	token.Session, token.Scope = core.LegionDaemonSessionPrefixForTest+apitest.BrokerTestProject, cipheroauth.ScopeLegionStatus
	return token
}

func LiveDaemonTokenOf(jkt, key string) ciphertoken.Introspection {
	token := apitest.LiveNamedToken(jkt)
	token.Session, token.Scope, token.Projects = core.LegionDaemonSessionPrefixForTest+key, cipheroauth.ScopeLegionStatus, []string{key}
	return token
}

type BrokerCaller struct {
	Caller *ciphertokentest.Caller
	Jkt    string
	key    *ecdsa.PrivateKey
}

func NewBrokerCaller(t *testing.T) *BrokerCaller {
	t.Helper()
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatalf("mint the caller's key: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	if *apitest.SideBySideRecord != "" {
		apitest.KeepSideBySideKey(key)
	}
	return &BrokerCaller{Caller: caller, Jkt: caller.JKT(), key: key}
}

func (c *BrokerCaller) WriteCLIKey(t *testing.T, path string) {
	t.Helper()
	encoded, err := x509.MarshalPKCS8PrivateKey(c.key)
	if err != nil {
		t.Fatalf("encode the fixture worker's proof key: %v", err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0o600); err != nil {
		t.Fatalf("write the fixture worker's proof key: %v", err)
	}
}

func (c *BrokerCaller) Presenting(t *testing.T, method, path, token string, body any) *http.Request {
	t.Helper()
	signed := c.Caller.Signed(t, method, apitest.TestServerURL+path, token)
	return apitest.BrokerRequest(t, method, path, body, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

func (c *BrokerCaller) PresentingUpload(t *testing.T, path, token, filename, contentType string, content []byte) *http.Request {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": filename}, filename, contentType, content)
	if err != nil {
		t.Fatalf("build the upload: %v", err)
	}
	signed := c.Caller.Signed(t, http.MethodPost, apitest.TestServerURL+path, token)
	request := httptest.NewRequest(http.MethodPost, path, body)
	request.RemoteAddr = apitest.BrokerTestAddress
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	return request
}

type BrokerTokenRig struct {
	Handler  http.Handler
	Deps     core.Deps
	Database *store.Store
	Broker   *ciphertokentest.StubBroker
	Served   *api.ServerForTest
}

func NewBrokerTokenRig(t *testing.T, options ...func(*ciphertoken.Options)) *BrokerTokenRig {
	t.Helper()
	return NewBrokerTokenRigOn(t, TestServerOptions{}, options...)
}

func NewBrokerTokenRigOn(t *testing.T, serving TestServerOptions, options ...func(*ciphertoken.Options)) *BrokerTokenRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	options = append([]func(*ciphertoken.Options){func(opts *ciphertoken.Options) {
		opts.Origins = slices.Concat(opts.Origins, serving.ServedOrigins)
	}}, options...)
	serving.BrokerTokens = apitest.StubBrokerTokens(t, broker, options...)
	handler, database, deps, served := NewRegisteredTestServer(t, serving)
	return &BrokerTokenRig{Handler: handler, Deps: deps, Database: database, Broker: broker, Served: served}
}

// AgentOf gives the requests of an agent that acts for person, with a token of the secrets broker that
// lists projects: the form of token an agent's session holds.
func (r *BrokerTokenRig) AgentOf(t *testing.T, person string, projects ...string) func(method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "an-agent-of-" + person + "-for-" + strings.Join(projects, "-") + "-" + caller.Jkt
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Projects = person, projects
	r.Broker.Says(token, answer)
	return func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return r.Serve(caller.Presenting(t, method, path, token, body))
	}
}

// DaemonOf gives the requests of the Legion daemon of project, on its own token of the secrets broker.
func (r *BrokerTokenRig) DaemonOf(t *testing.T, project string) func(method, path string, body any) *http.Request {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "the-daemon-of-" + project + "-" + caller.Jkt
	r.Broker.Says(token, LiveDaemonTokenOf(caller.Jkt, project))
	return func(method, path string, body any) *http.Request {
		t.Helper()
		return caller.Presenting(t, method, path, token, body)
	}
}

// DesignGatesRequest publishes the design gates of an issue as the Legion daemon of its project.
func (r *BrokerTokenRig) DesignGatesRequest(t *testing.T, issue string, body any) *http.Request {
	t.Helper()
	return r.DaemonOf(t, core.LegionProjectOfForTest(issue))(http.MethodPut, "/api/v1/issues/"+issue+"/design-gates", body)
}

func (r *BrokerTokenRig) Agent(t *testing.T, session, person, token string) apitest.Sender {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Person = session, person
	r.Broker.Says(token, answer)
	return func(method, path string, body any) *httptest.ResponseRecorder {
		return r.Serve(caller.Presenting(t, method, path, token, body))
	}
}

func (r *BrokerTokenRig) Serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	return response
}
