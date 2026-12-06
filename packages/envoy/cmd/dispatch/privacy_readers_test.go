package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// A DISPATCH_PRIVACY_READERS subject is held to its own project's three reads by the router main
// serves (routes.New, built through the settings read and appContextOptions), on the fixture
// issuer's correctly signed projected tokens: a method or a path no row of the route table serves,
// which the router answers in front of the API, is refused it as every other route and HEAD are,
// and another subject, and a router with the setting unset, are answered as before.
func TestAPrivacyReaderIsHeldToItsReadsAtTheRouter(t *testing.T) {
	t.Parallel()
	const reader = "system:serviceaccount:legion-ownk-sessions:agent-session-watch"
	const stranger = "system:serviceaccount:legion-ownk-sessions:other-watch"
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "service-token-key")
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('OWNK', 'Own', 'alice'), ('PUBK', 'Public', 'alice'), ('PRVK', 'Private', 'alice')`,
		`update projects set visibility='private' where key='PRVK'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	router := func(t *testing.T, readers string) http.Handler {
		t.Helper()
		values := map[string]string{"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": "dispatch"}
		if readers != "" {
			values["DISPATCH_PRIVACY_READERS"] = readers
		}
		boot := resolveWith(t, values)
		return routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot)})
	}
	send := func(t *testing.T, handler http.Handler, method, target, subject, audience string, status int, code string) {
		t.Helper()
		request := httptest.NewRequest(method, target, nil)
		request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, signing, issuer.Claims(subject, audience)))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != status || (code != "" && method != http.MethodHead && refusal.Code != code) {
			t.Errorf("%s %s as %s: %d %s, want %d %s", method, target, subject, response.Code, response.Body, status, code)
		}
	}
	own := []string{"/api/v1/projects/OWNK/privacy", "/api/v2/projects/OWNK/privacy", "/api/v1/access/projects/OWNK/admitted-repositories"}
	elsewhere := []string{
		"/api/v2", "/api/v1", "/api/v2/projects", "/api/v1/access/projects/OWNK/repositories", "/api/v2/no-such-route",
		"/api/v1/no-such-route", "/v1/projects", "/auth/whoami", "/ws/live", "/api/github/rest/repos/acme/widgets", "/",
	}

	t.Run("reader", func(t *testing.T) {
		handler := router(t, reader+"=OWNK")
		for _, path := range own {
			send(t, handler, http.MethodGet, path, reader, "dispatch", http.StatusOK, "")
			send(t, handler, http.MethodHead, path, reader, "dispatch", http.StatusForbidden, "PRIVACY_READER_ROUTE")
			for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				send(t, handler, method, path, reader, "dispatch", http.StatusForbidden, "PRIVACY_READER_ROUTE")
			}
		}
		for _, path := range []string{
			"/api/v1/projects/PUBK/privacy", "/api/v2/projects/PUBK/privacy", "/api/v1/access/projects/PUBK/admitted-repositories",
			"/api/v1/projects/PRVK/privacy", "/api/v2/projects/PRVK/privacy", "/api/v1/access/projects/PRVK/admitted-repositories",
		} {
			send(t, handler, http.MethodGet, path, reader, "dispatch", http.StatusNotFound, "PROJECT_NOT_FOUND")
		}
		for _, path := range elsewhere {
			send(t, handler, http.MethodGet, path, reader, "dispatch", http.StatusForbidden, "PRIVACY_READER_ROUTE")
		}
		// A token the verifier refuses proves no reader: the router answers it as before.
		send(t, handler, http.MethodGet, "/api/v2/no-such-route", reader, "envoy", http.StatusNotFound, "NO_ROUTE")
	})
	t.Run("anotherSubjectUnchanged", func(t *testing.T) {
		handler := router(t, reader+"=OWNK")
		send(t, handler, http.MethodGet, "/api/v2/projects/OWNK/privacy", stranger, "dispatch", http.StatusOK, "")
		send(t, handler, http.MethodGet, "/api/v2/projects/PUBK/privacy", stranger, "dispatch", http.StatusOK, "")
		send(t, handler, http.MethodHead, "/api/v2/projects/OWNK/privacy", stranger, "dispatch", http.StatusOK, "")
		send(t, handler, http.MethodDelete, "/api/v2/projects/OWNK/privacy", stranger, "dispatch", http.StatusNotFound, "NO_ROUTE")
		send(t, handler, http.MethodGet, "/api/v2/no-such-route", stranger, "dispatch", http.StatusNotFound, "NO_ROUTE")
		send(t, handler, http.MethodGet, "/api/v1/access/projects/OWNK/admitted-repositories", stranger, "dispatch", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		send(t, handler, http.MethodGet, "/api/v2/projects/PRVK/privacy", stranger, "dispatch", http.StatusNotFound, "PROJECT_NOT_FOUND")
	})
	t.Run("unsetSettingChangesNothing", func(t *testing.T) {
		handler := router(t, "")
		send(t, handler, http.MethodGet, "/api/v2/projects/OWNK/privacy", reader, "dispatch", http.StatusOK, "")
		send(t, handler, http.MethodGet, "/api/v2/projects/PUBK/privacy", reader, "dispatch", http.StatusOK, "")
		send(t, handler, http.MethodHead, "/api/v2/projects/OWNK/privacy", reader, "dispatch", http.StatusOK, "")
		send(t, handler, http.MethodDelete, "/api/v2/projects/OWNK/privacy", reader, "dispatch", http.StatusNotFound, "NO_ROUTE")
		send(t, handler, http.MethodGet, "/api/v2/no-such-route", reader, "dispatch", http.StatusNotFound, "NO_ROUTE")
		send(t, handler, http.MethodGet, "/api/v1/access/projects/OWNK/admitted-repositories", reader, "dispatch", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	})
}
