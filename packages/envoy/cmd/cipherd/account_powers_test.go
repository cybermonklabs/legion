package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	listenerAccount = "system:serviceaccount:example-ns:example-listener"
	reviewAccount   = "system:serviceaccount:example-ns:example-access-review"
	dispatchCaller  = "dispatch"
	listenerCaller  = "listener"
	reviewCaller    = "access-review"
	introspection   = "/v1/oauth/introspect"
	grantLogRoute   = "/v1/grant-log"
	grantLogQuery   = grantLogRoute + "?since=2026-01-01T00:00:00Z&until=2026-01-02T00:00:00Z"
	powersApprover  = "ada@example.com"
	unknownID       = "00000000-0000-4000-8000-000000000000"
	unknownRecord   = "0000000000000000000000000000000000000000000000000000000000000000"
	lacksPower      = "ACCOUNT_LACKS_POWER"

	sessionTokensRoute = "/v1/session-tokens"
)

func TestAListedAccountReachesOnlyItsOwnRoutes(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "signing-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount + " listener=" + listenerAccount + " access-review=" + reviewAccount,
	}})
	live := newPlainBroker(broker.Addr)
	callers := []struct{ name, token string }{
		{dispatchCaller, accountToken(t, cluster, clusterKey, apiAccount)},
		{listenerCaller, accountToken(t, cluster, clusterKey, listenerAccount)},
		{reviewCaller, accountToken(t, cluster, clusterKey, reviewAccount)},
	}

	for _, route := range []struct {
		method, pattern, path, contentType, body string
		caller                                   string
	}{
		{method: http.MethodPost, pattern: introspection, path: introspection,
			contentType: "application/x-www-form-urlencoded", body: "token=a-token-nobody-issued", caller: listenerCaller},
		{method: http.MethodPost, pattern: "/v1/oauth/revoke", path: "/v1/oauth/revoke",
			contentType: "application/x-www-form-urlencoded", body: "token=a-token-nobody-issued", caller: dispatchCaller},
		{method: http.MethodGet, pattern: "/v1/pending", path: "/v1/pending?approver=" + powersApprover, caller: dispatchCaller},
		{method: http.MethodGet, pattern: "/v1/pending/count", path: "/v1/pending/count?approver=" + powersApprover, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/credential-requests/{record}/approve", path: "/v1/credential-requests/" + unknownRecord + "/approve",
			contentType: "application/json", body: `{"approver":"` + powersApprover + `"}`, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/credential-requests/{record}/deny", path: "/v1/credential-requests/" + unknownRecord + "/deny",
			contentType: "application/json", body: `{"approver":"` + powersApprover + `"}`, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/credential-requests/{record}/dismiss", path: "/v1/credential-requests/" + unknownRecord + "/dismiss",
			contentType: "application/json", body: `{"approver":"` + powersApprover + `"}`, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/machine-logins/lookup", path: "/v1/machine-logins/lookup",
			contentType: "application/json", body: `{"code":"EXAM-PLE1"}`, caller: dispatchCaller},
		{method: http.MethodGet, pattern: "/v1/launcher-credentials", path: "/v1/launcher-credentials?approver=" + powersApprover, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/launcher-credentials/{id}/revoke-by-approver", path: "/v1/launcher-credentials/" + unknownID + "/revoke-by-approver",
			contentType: "application/json", body: `{"approver":"` + powersApprover + `"}`, caller: dispatchCaller},
		{method: http.MethodGet, pattern: "/v1/grants", path: "/v1/grants?approver=" + powersApprover, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/grants/{id}/revoke-by-approver", path: "/v1/grants/" + unknownID + "/revoke-by-approver",
			contentType: "application/json", body: `{"approver":"` + powersApprover + `"}`, caller: dispatchCaller},
		{method: http.MethodGet, pattern: "/v1/person-signins", path: "/v1/person-signins?person=" + powersApprover, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/person-signins/{id}/revoke", path: "/v1/person-signins/" + unknownID + "/revoke",
			contentType: "application/json", body: `{"person":"` + powersApprover + `"}`, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/person-subjects/revoke", path: "/v1/person-subjects/revoke",
			contentType: "application/json", body: `{"person":"` + powersApprover + `","issuer":"https://accounts.google.com","subject":"1","holder_subject":"1"}`, caller: dispatchCaller},
		{method: http.MethodPost, pattern: "/v1/access-losses", path: "/v1/access-losses",
			contentType: "application/json", body: `{}`, caller: dispatchCaller},
		{method: http.MethodPost, pattern: sessionTokensRoute, path: sessionTokensRoute,
			contentType: "application/json", body: `{}`, caller: dispatchCaller},
		{method: http.MethodGet, pattern: grantLogRoute, path: grantLogQuery, caller: reviewCaller},
	} {
		for _, who := range callers {
			t.Run("as "+who.name+": "+route.method+" "+route.pattern, func(t *testing.T) {
				status, body := live.callAs(t, route.method, route.path, who.token, route.contentType, route.body)
				if who.name != route.caller && !(route.pattern == introspection && who.name == dispatchCaller) {
					if status != http.StatusForbidden || body["code"] != lacksPower {
						t.Fatalf("%s %s as %s = %d %v, want 403 %s: a listed caller reaches the routes its own name carries and no others",
							route.method, route.pattern, who.name, status, body, lacksPower)
					}
					refusal, _ := body["error"].(string)
					for _, want := range []string{who.name, route.method + " " + route.pattern} {
						if !strings.Contains(refusal, want) {
							t.Errorf("the refusal reads %q, which does not name %q: it must say which caller was refused which route", refusal, want)
						}
					}
					if strings.Contains(refusal, who.token) {
						t.Error("the refusal repeats the caller's ServiceAccount token")
					}
					return
				}
				switch route.pattern {
				case sessionTokensRoute:
					if status != http.StatusConflict || body["code"] != "NATIVE_PATH_REQUIRED" {
						t.Fatalf("%s %s as %s = %d %v, want 409 NATIVE_PATH_REQUIRED: the broker has no BROKER_AGENT_TOKEN_SESSIONS",
							route.method, route.pattern, who.name, status, body)
					}
				case introspection:
					if status != http.StatusOK || body["active"] != false {
						t.Fatalf("%s %s as %s = %d %v, want 200 and an inactive token: a caller listed to read a token back must reach it",
							route.method, route.pattern, who.name, status, body)
					}
				case grantLogRoute:
					if status != http.StatusOK || body["events"] == nil {
						t.Fatalf("%s %s as %s = %d %v, want 200 and a page of events: the review reads the closed period it asked for",
							route.method, route.pattern, who.name, status, body)
					}
				default:
					if code, _ := body["code"].(string); status == http.StatusForbidden && (code == lacksPower || code == "ACCOUNT_NOT_LISTED") {
						t.Fatalf("%s %s as %s = %d %v, want anything but the authority's refusal: this route is the caller's own",
							route.method, route.pattern, who.name, status, body)
					}
				}
			})
		}
	}
}

// With its setting on, the broker reads a request for a session's token, and refuses an empty one for what
// it lacks.
func TestTheSettingTurnsTheSessionTokensOn(t *testing.T) {
	t.Parallel()
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "signing-key")
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": []}`)),
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount,
		"BROKER_PROJECT_ACCESS_URL=" + dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n")),
		"BROKER_AGENT_TOKEN_SESSIONS=true",
	}})
	broker.AwaitRecord(t, "tokens for sessions with an agent token", map[string]any{"state": "on"})
	status, body := newPlainBroker(broker.Addr).callAs(t, http.MethodPost, sessionTokensRoute, accountToken(t, cluster, clusterKey, apiAccount), "application/json", `{}`)
	if status != http.StatusBadRequest || body["code"] != "SESSION_TOKEN_INVALID" {
		t.Errorf("POST %s with an empty request = %d %v, want 400 SESSION_TOKEN_INVALID", sessionTokensRoute, status, body)
	}
}

func (l *liveBroker) callAs(t *testing.T, method, path, bearer, contentType, body string) (int, map[string]any) {
	t.Helper()
	status, answer := l.send(t, l.plain, brokerCall{
		method: method, path: path, contentType: contentType,
		body: body, bearer: bearer, shown: body + " (as <account-token>)",
	})
	var decoded map[string]any
	if err := json.Unmarshal(answer, &decoded); err != nil {
		t.Fatalf("%s %s answered %d %s, which is not JSON: %v", method, path, status, answer, err)
	}
	return status, decoded
}
