package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	pushSubscriptionsPath = "/api/v2/me/push-subscriptions"
	pushTestFormerOrigin  = "https://old.dispatch.example"
	pushTestPublicKey     = "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
	pushTestEndpoint      = "https://fcm.googleapis.com/push/device"
	pushTestEndpointID    = "o0uE4eG8czKPNNXIEtalb0tbLRy0-kA2voU1i2qon1A"
)

func pushTestBody(endpoint, label string) map[string]any {
	return map[string]any{
		"endpoint":     endpoint,
		"keys":         map[string]string{"p256dh": pushTestPublicKey, "auth": "AAECAwQFBgcICQoLDA0ODw"},
		"device_label": label,
	}
}

func pushTestRequest(t *testing.T, handler http.Handler, method, path, login, origin string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, path, body, login)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requirePushAnswer(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("push response = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	if code != "" && decodeBody[refusalAnswer](t, response).Code != code {
		t.Fatalf("push response = %s, want refusal %s", response.Body.String(), code)
	}
}

func pushSQL(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func pushEndpoints(t *testing.T, database *store.Store, login string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select endpoint from push_subscriptions where login = $1 order by endpoint`, login)
	if err != nil {
		t.Fatal(err)
	}
	endpoints, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return endpoints
}

func TestPushSubscriptionRefusesAnUnknownEndpoint(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{
		pushPublicKey:       pushTestPublicKey,
		pushEndpointOrigins: []string{"http://127.0.0.1:17117", "http://other.example.test"},
	})
	for _, row := range []struct {
		name, endpoint, label string
		want                  int
	}{
		{"known service with an empty device label", pushTestEndpoint, "", 200},
		{"unknown host", "https://other.example.test/device", "Device", 400},
		{"plain HTTP at push service", "http://fcm.googleapis.com/device", "Device", 400},
		{"configured loopback with a 64-character label", "http://127.0.0.1:17117/device", strings.Repeat("é", 64), 200},
		{"configured HTTP outside loopback", "http://other.example.test/device", "Device", 400},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := ""
			if row.want == 400 {
				code = "PUSH_ENDPOINT_REFUSED"
			}
			requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, pushTestBody(row.endpoint, row.label)), row.want, code)
		})
	}
	if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, []string{"http://127.0.0.1:17117/device", pushTestEndpoint}) {
		t.Errorf("stored endpoints = %v, want only the two allowed endpoints", got)
	}
}

func TestPushSubscriptionBelongsToTheSignedInPerson(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{pushPublicKey: pushTestPublicKey})
	body := pushTestBody(pushTestEndpoint, "Phone")
	caller := newBrokerCaller(t)
	const token = "push-test-person-scoped-broker-token"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	for _, row := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v2/me/push", nil},
		{http.MethodPost, pushSubscriptionsPath, body},
		{http.MethodDelete, pushSubscriptionsPath + "/" + pushTestEndpointID, nil},
	} {
		agent := newDispatchRequest(t, row.method, row.path, row.body, "alice")
		agent.Header.Set("Authorization", "Bearer agent-token")
		agent.Header.Set("Origin", testServerURL)
		requirePushAnswer(t, rig.serve(agent), 403, "BROWSER_SIGN_IN_REQUIRED")
		broker := caller.presenting(t, row.method, row.path, token, row.body)
		broker.Header.Set("Origin", testServerURL)
		requirePushAnswer(t, rig.serve(broker), 403, "BROWSER_SIGN_IN_REQUIRED")
	}
	if got := pushEndpoints(t, rig.database, "alice"); len(got) != 0 {
		t.Fatalf("a token stored endpoints: %v", got)
	}

	registered := pushTestRequest(t, rig.handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, body)
	requirePushAnswer(t, registered, 200, "")
	answer := decodeBody[map[string]json.RawMessage](t, registered)
	delete(answer, "write_recipients")
	if len(answer) != 1 || string(answer["id"]) != fmt.Sprintf("%q", pushTestEndpointID) {
		t.Fatalf("subscription registration answers %s, want only the base64url SHA-256 endpoint id besides write metadata", registered.Body.String())
	}
	del := pushSubscriptionsPath + "/" + pushTestEndpointID
	requirePushAnswer(t, pushTestRequest(t, rig.handler, http.MethodDelete, del, "bob", testServerURL, nil), 404, "PUSH_SUBSCRIPTION_NOT_FOUND")
	if got := pushEndpoints(t, rig.database, "alice"); !slices.Equal(got, []string{pushTestEndpoint}) {
		t.Fatalf("Bob's DELETE changed Alice's endpoints: %v", got)
	}

	issue := createInteractionIssue(t, rig.handler, "PUSH", "Notifications", "A spec")
	ask := createPartAsk(t, rig.handler, issue.Key, "Can we ship?")
	pushSQL(t, rig.database, `insert into push_waits (ask_id, login, found_at) values ($1, 'alice', now())`, ask.ID)
	pushSQL(t, rig.database, `insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at) values ($1, 'alice', $2, now(), now())`, ask.ID, pushTestEndpoint)
	pushSQL(t, rig.database, `insert into user_sessions (login, generation) values ('bob', 7)`)
	requirePushAnswer(t, pushTestRequest(t, rig.handler, http.MethodPost, pushSubscriptionsPath, "bob", testServerURL, body), 200, "")
	var login, origin, label, key, auth string
	var generation int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select login, origin, device_label, p256dh, auth, session_generation from push_subscriptions where endpoint = $1`, pushTestEndpoint).Scan(&login, &origin, &label, &key, &auth, &generation); err != nil {
		t.Fatal(err)
	}
	if login != "bob" || origin != testServerURL || label != "Phone" || key != pushTestPublicKey || auth != "AAECAwQFBgcICQoLDA0ODw" || generation != 7 {
		t.Errorf("subscription's owner, origin, label, keys or generation did not match Bob's POST: login=%q origin=%q label=%q generation=%d", login, origin, label, generation)
	}
	var stale bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists(select 1 from push_deliveries where login = 'alice' and endpoint = $1)`, pushTestEndpoint).Scan(&stale); err != nil || stale {
		t.Fatalf("the endpoint retained Alice's delivery after reassignment: exists=%t err=%v", stale, err)
	}
	requirePushAnswer(t, pushTestRequest(t, rig.handler, http.MethodDelete, del, "bob", testServerURL, nil), 204, "")
	if got := pushEndpoints(t, rig.database, "bob"); len(got) != 0 {
		t.Errorf("Bob's DELETE left endpoints: %v", got)
	}
}

func TestACanonicalSubscriptionReplacesTheFormerOne(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: pushTestPublicKey, formerOrigins: []string{pushTestFormerOrigin}})
	const old = "https://fcm.googleapis.com/push/old"
	const other = "https://fcm.googleapis.com/push/other"
	const bobs = "https://fcm.googleapis.com/push/bobs"
	pushSQL(t, database, `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, 'alice', 'key', 'auth', $4, 0, 'Phone'), ($2, 'alice', 'key', 'auth', $4, 0, 'Tablet'), ($3, 'bob', 'key', 'auth', $4, 0, 'Phone')`, old, other, bobs, pushTestFormerOrigin)
	body := pushTestBody(pushTestEndpoint, "Phone")
	requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, body), 200, "")
	if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, []string{pushTestEndpoint, other}) {
		t.Errorf("canonical registration left endpoints %v, want the new Phone and old Tablet", got)
	}
	if got := pushEndpoints(t, database, "bob"); !slices.Equal(got, []string{bobs}) {
		t.Errorf("Alice's registration changed Bob's endpoints: %v", got)
	}
}

func TestPushSubscriptionKeepsTheNewDeviceAndEvictsTheLeastRecentSuccess(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: pushTestPublicKey})
	const prefix = "https://fcm.googleapis.com/push/earlier-"
	pushSQL(t, database, `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label, last_success_at)
		select $1 || n, 'alice', 'key', 'auth', $2, 0, 'Phone', now() - n * interval '1 hour' from generate_series(1, 20) n`, prefix, testServerURL)
	requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, pushTestBody(pushTestEndpoint, "Phone")), 200, "")
	if got := pushEndpoints(t, database, "alice"); len(got) != 20 || slices.Contains(got, prefix+"20") || !slices.Contains(got, pushTestEndpoint) {
		t.Errorf("stored endpoints after 21st registration = %v, want the new endpoint and the 19 most recent successes", got)
	}
	const newest = "https://fcm.googleapis.com/push/newest"
	requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, pushTestBody(newest, "Phone")), 200, "")
	if got := pushEndpoints(t, database, "alice"); len(got) != 20 || slices.Contains(got, pushTestEndpoint) || !slices.Contains(got, newest) {
		t.Errorf("stored endpoints after 22nd registration = %v, want the new endpoint and the 19 successes, not the untried device", got)
	}
}

func TestPushSubscriptionCannotInheritTheGenerationThatRevokedItsCookie(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const login = "push-cookie@example.test"
	seedPeople(t, database, login)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	revoke := false
	handler, _, _ := newTestServer(t, testServerOptions{
		store: database, pushPublicKey: pushTestPublicKey,
		identity: identity.CookieIdentity{
			SigningKey: testSigningKey, Sessions: sessions,
			RecordRequest: func(ctx context.Context, login string) error {
				if revoke {
					return sessions.RevokeSessions(ctx, login)
				}
				return nil
			},
		},
	})
	register := func(endpoint string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPost, pushSubscriptionsPath, pushTestBody(endpoint, "Phone"), "")
		request.Header.Set("Origin", testServerURL)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	requirePushAnswer(t, register(pushTestEndpoint), 200, "")
	revoke = true
	requirePushAnswer(t, register(pushTestEndpoint+"-after-logout"), 401, "NO_IDENTITY")
	if got := pushEndpoints(t, database, login); !slices.Equal(got, []string{pushTestEndpoint}) {
		t.Errorf("a request authenticated before logout registered for new pushes: %v", got)
	}
}

func TestPushChecksItsOriginAndDeviceLabelAndAnswersWithItsConfiguredKey(t *testing.T) {
	t.Parallel()
	for _, publicKey := range []string{"", pushTestPublicKey} {
		t.Run(fmt.Sprintf("key configured: %t", publicKey != ""), func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: publicKey})
			for _, version := range []string{"v1", "v2"} {
				get := pushTestRequest(t, handler, http.MethodGet, "/api/"+version+"/me/push", "alice", "", nil)
				requirePushAnswer(t, get, 200, "")
				got := decodeBody[map[string]*string](t, get)
				if key, present := got["public_key"]; !present || (publicKey == "" && key != nil) || (publicKey != "" && (key == nil || *key != publicKey)) {
					t.Fatalf("GET me/push = %s, does not answer the configured key or explicit null", get.Body.String())
				}
				path := "/api/" + version + "/me/push-subscriptions"
				good := pushTestBody(pushTestEndpoint, "Phone")
				if publicKey == "" {
					requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, path, "alice", testServerURL, good), 404, "PUSH_OFF")
					continue
				}
				requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, path, "alice", "", good), 403, "ORIGIN_REFUSED")
				long := pushTestBody(pushTestEndpoint, strings.Repeat("é", 65))
				requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, path, "alice", testServerURL, long), 400, "INVALID_QUERY")
			}
			if got := pushEndpoints(t, database, "alice"); len(got) != 0 {
				t.Errorf("refused registration stored endpoints: %v", got)
			}
		})
	}
}
