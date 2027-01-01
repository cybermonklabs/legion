//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type countedServiceVerifier struct {
	core.ServiceTokenVerifier
	Calls atomic.Int64
}

func (v *countedServiceVerifier) VerifyClaims(ctx context.Context, raw string, into ...any) (string, oidc.Claims, error) {
	v.Calls.Add(1)
	return v.ServiceTokenVerifier.VerifyClaims(ctx, raw, into...)
}

func (rig *DocumentSocketTokenRig) Serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	rig.Server.Config.Handler.ServeHTTP(response, request)
	return response
}

func (rig *DocumentSocketTokenRig) AsPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.BrokerRequest(t, method, path, body, "", "")
	request.AddCookie(rig.Cookie)
	return rig.Serve(request)
}

func (rig *DocumentSocketTokenRig) IssueSpec(t *testing.T, project, title, spec string) string {
	t.Helper()
	created := rig.AsPerson(t, http.MethodPost, "/api/v2/issues", map[string]string{"project": project, "title": title, "spec": spec})
	if created.Code != http.StatusCreated {
		t.Fatalf("file %q in %s: status=%d body=%s", title, project, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

func PresentingAt(t *testing.T, caller *BrokerCaller, room, token string) http.Header {
	t.Helper()
	return apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/ws/doc/"+room, token, nil))
}
