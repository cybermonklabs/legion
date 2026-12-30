//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type outageRig struct {
	*BrokerTokenRig
	caller   *BrokerCaller
	path     string
	Embedder *apitest.FakeEmbedder
}

func NewOutageRig(t *testing.T) *outageRig {
	t.Helper()
	embedder := &apitest.FakeEmbedder{}
	rig := NewBrokerTokenRigOn(t, TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{IssueCreateScope: true, OutageIssueProjects: []string{apitest.BrokerTestProject}},
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
	})
	if got := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Outage"}); got.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", got.Code, got.Body.String())
	}
	caller := NewBrokerCaller(t)
	rig.Broker.Says("daemon", LiveDaemonToken(caller.Jkt))
	return &outageRig{BrokerTokenRig: rig, caller: caller, path: "/api/v2/projects/" + apitest.BrokerTestProject + "/legion-outages", Embedder: embedder}
}

func (r *outageRig) Send(t *testing.T, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return r.SendTo(t, http.MethodPost, r.path, key, body)
}

func (r *outageRig) SendTo(t *testing.T, method, path, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.Presenting(t, method, path, "daemon", body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return r.Serve(request)
}
