package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type actorDiagnosticFixture struct {
	enabled bool
	calls   int
}

func (f *actorDiagnosticFixture) ActorDiagnosticsEnabled() bool { return f.enabled }
func (f *actorDiagnosticFixture) ActorStoreCheck(context.Context, string, string, bool, []string) error {
	f.calls++
	return nil
}
func (f *actorDiagnosticFixture) ActorRebind(context.Context, string, string) error {
	f.calls++
	return nil
}

func TestActorDiagnosticsRefuseProductionEvenWithOperatorBearer(t *testing.T) {
	for _, path := range []string{ActorStoreCheckPath, ActorRebindPath} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				enabled bool
				auth    string
				want    int
				calls   int
			}{
				{enabled: false, auth: "Bearer known-operator", want: 403},
				{enabled: true, auth: "Bearer not-the-operator", want: 403},
				{enabled: true, auth: "Bearer known-operator", want: 204, calls: 1},
			} {
				f := &actorDiagnosticFixture{enabled: tc.enabled}
				server := NewServer("127.0.0.1", 0, Options{OperatorToken: "known-operator", ActorDiagnostics: f})
				req := httptest.NewRequest(http.MethodPost, "https://test.project.invalid"+path, strings.NewReader(`{"issue":"INFRA-1","role":"reviewer"}`))
				req.Header.Set("Authorization", tc.auth)
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				server.Handler.ServeHTTP(w, req)
				if w.Code != tc.want || f.calls != tc.calls {
					t.Fatalf("enabled=%t status=%d calls=%d, want %d/%d: %s", tc.enabled, w.Code, f.calls, tc.want, tc.calls, w.Body.String())
				}
			}
		})
	}
}
