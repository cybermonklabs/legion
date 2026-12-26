package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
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

func TestPushSubscriptionRejectsInvalidKeyAndLongEndpoint(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: pushTestPublicKey})
	badKey := pushTestBody(pushTestEndpoint, "Phone")
	badKey["keys"].(map[string]string)["p256dh"] = base64.RawURLEncoding.EncodeToString(make([]byte, 65))
	for _, body := range []map[string]any{badKey, pushTestBody(pushTestEndpoint+strings.Repeat("a", 2048), "Phone")} {
		requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, body), http.StatusBadRequest, "INVALID_BODY")
	}
	if got := pushEndpoints(t, database, "alice"); len(got) != 0 {
		t.Errorf("registered %d invalid endpoints, want none", len(got))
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
	const bobKey = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	const bobAuth = "BTBZMqHH6r4Tts7J_aSIgg"
	const bobLabel = "Tablet"
	bobBody := pushTestBody(pushTestEndpoint, bobLabel)
	bobBody["keys"] = map[string]string{"p256dh": bobKey, "auth": bobAuth}
	requirePushAnswer(t, pushTestRequest(t, rig.handler, http.MethodPost, pushSubscriptionsPath, "bob", testServerURL, bobBody), 200, "")
	var login, origin, label, key, auth string
	var generation int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select login, origin, device_label, p256dh, auth, session_generation from push_subscriptions where endpoint = $1`, pushTestEndpoint).Scan(&login, &origin, &label, &key, &auth, &generation); err != nil {
		t.Fatal(err)
	}
	if login != "bob" || origin != testServerURL || generation != 7 {
		t.Errorf("subscription's owner, origin or generation did not match Bob's POST: login=%q origin=%q generation=%d", login, origin, generation)
	}
	if label != bobLabel || key != bobKey || auth != bobAuth {
		t.Error("reassignment did not replace the device label and both keys")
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

func TestFirstPushRegistrationBaselinesOnlyTheCallersCurrentWaits(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: pushTestPublicKey})
	const aliceAsk = "70000000-0000-0000-0000-000000000001"
	const bobAsk = "70000000-0000-0000-0000-000000000002"
	pushSQL(t, database, `insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', 'alice')`)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"bob"}', 'U')`)
	pushSQL(t, database, `insert into asks (id, issue_key, author, question, asked_of)
		values ($1, 'PUSH-1', '{"kind":"user","id":"bob"}', 'Ship it?', 'alice'),
		($2, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Check it?', 'bob')`, aliceAsk, bobAsk)

	requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath,
		"alice", testServerURL, pushTestBody(pushTestEndpoint, "Phone")), http.StatusOK, "")
	var count, deliveries int
	var baselinedAsk, login string
	err := database.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(ask_id::text), ''), coalesce(min(login), ''),
		(select count(*) from push_deliveries) from push_waits`).Scan(&count, &baselinedAsk, &login, &deliveries)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || baselinedAsk != aliceAsk || login != "alice" || deliveries != 0 {
		t.Fatalf("enrollment left %d waits (first %s for %s) and %d deliveries; want only Alice's baseline and no deliveries", count, baselinedAsk, login, deliveries)
	}
}

func TestStalePushRegistrationDoesNotReplaceNewerSession(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: pushTestPublicKey})
	pushSQL(t, database, `insert into user_sessions (login, generation) values ('alice', 7)`)
	register := func(login string) {
		t.Helper()
		response := pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, login, testServerURL, pushTestBody(pushTestEndpoint, "Phone"))
		requirePushAnswer(t, response, http.StatusOK, "")
	}
	requireGeneration := func(login string, generation int64) {
		t.Helper()
		var gotLogin string
		var gotGeneration int64
		if err := database.Pool.QueryRow(t.Context(), `select login, session_generation from push_subscriptions where endpoint = $1`, pushTestEndpoint).Scan(&gotLogin, &gotGeneration); err != nil {
			t.Fatal(err)
		}
		if gotLogin != login || gotGeneration != generation {
			t.Fatalf("subscription = %q generation %d, want %q generation %d", gotLogin, gotGeneration, login, generation)
		}
	}

	register("alice")
	requireGeneration("alice", 7)

	pushSQL(t, database, `update user_sessions set generation = 8 where login = 'alice'`)
	register("alice")
	requireGeneration("alice", 8)
	if err := pushstore.Put(t.Context(), database.Pool, pushstore.Subscription{
		Endpoint: pushTestEndpoint, Login: "alice", SessionGeneration: 7, Origin: testServerURL,
	}, testServerURL, nil, pushWaitingIDs); err != nil {
		t.Fatal(err)
	}
	requireGeneration("alice", 8)

	register("bob")
	requireGeneration("bob", 0)
}

func TestPushSubscriptionStorageErrorsDoNotDiscloseDeviceCredentials(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	pushSQL(t, database, `create function refuse_push_registration() returns trigger language plpgsql as $$
		begin raise exception 'device fields: % % %', new.endpoint, new.p256dh, new.auth; end
	$$`)
	pushSQL(t, database, `create trigger refuse_registration before insert on push_subscriptions
		for each row execute function refuse_push_registration()`)
	subscription := pushstore.Subscription{
		Endpoint: "https://fcm.googleapis.com/push/error-test", Login: "alice",
		P256dh: "test-public-key", Auth: "test-auth-secret", Origin: testServerURL,
	}
	err := pushstore.Put(t.Context(), database.Pool, subscription, testServerURL, nil, pushWaitingIDs)
	if err == nil || !store.ReadSQLState(err).Is("P0001") {
		t.Fatal("expected the test trigger's error with SQLSTATE P0001")
	}
	for _, value := range []string{subscription.Endpoint, subscription.P256dh, subscription.Auth} {
		if strings.Contains(err.Error(), value) {
			t.Fatal("the returned storage error disclosed a device credential")
		}
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAPushSubscriptionWriteRunsAgainAfterItsOwnConflictAndLogsNoDeviceCredential(t *testing.T) {
	body := pushTestBody(pushTestEndpoint, "Phone")
	keys := body["keys"].(map[string]string)
	serve := func(t *testing.T) (http.Handler, *store.Store, *logBuffer) {
		t.Helper()
		logged := captureLog(t)
		handler, database, _ := newTestServer(t, testServerOptions{pushPublicKey: pushTestPublicKey, logger: slog.Default()})
		pushSQL(t, database, `create sequence push_conflicts`)
		return handler, database, logged
	}
	conflictOn := func(t *testing.T, database *store.Store, event, row, sqlState string, attempts int) {
		t.Helper()
		pushSQL(t, database, fmt.Sprintf(`create function conflict_on_push() returns trigger language plpgsql as $$
			begin
				if nextval('push_conflicts') <= %d then
					raise exception using errcode = '%s', message = 'device ' || %s.endpoint, detail = %s.p256dh || ' ' || %s.auth;
				end if;
				return %s;
			end
		$$`, attempts, sqlState, row, row, row, row))
		pushSQL(t, database, `create trigger conflict_on_push before `+event+` on push_subscriptions for each row execute function conflict_on_push()`)
	}
	ran := func(t *testing.T, database *store.Store) int {
		t.Helper()
		var calls int
		if err := database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from push_conflicts`).Scan(&calls); err != nil {
			t.Fatal(err)
		}
		return calls
	}
	requireNoDeviceText := func(t *testing.T, logged *logBuffer) {
		t.Helper()
		if !strings.Contains(logged.String(), "write attempt conflicted") {
			t.Fatalf("the log holds no conflicted attempt:\n%s", logged.String())
		}
		for _, value := range []string{pushTestEndpoint, keys["p256dh"], keys["auth"]} {
			if strings.Contains(logged.String(), value) {
				t.Errorf("the log holds the device's text %q:\n%s", value, logged.String())
			}
		}
	}
	t.Run("POST registers on the next attempt", func(t *testing.T) {
		handler, database, logged := serve(t)
		conflictOn(t, database, "insert", "new", "40001", 1)
		response := pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, body)
		if response.Code != http.StatusOK || ran(t, database) != 2 {
			t.Fatalf("POST answered %d %s after %d attempts, want 200 on the second", response.Code, response.Body.String(), ran(t, database))
		}
		if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, []string{pushTestEndpoint}) {
			t.Errorf("stored endpoints = %v, want the registered one", got)
		}
		requireNoDeviceText(t, logged)
	})
	t.Run("DELETE answers WRITE_CONFLICT when every attempt conflicts", func(t *testing.T) {
		handler, database, logged := serve(t)
		requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, body), http.StatusOK, "")
		conflictOn(t, database, "delete", "old", "40P01", maxWriteAttempts)
		response := pushTestRequest(t, handler, http.MethodDelete, pushSubscriptionsPath+"/"+pushTestEndpointID, "alice", testServerURL, nil)
		requireWriteConflict(t, response, "")
		if calls := ran(t, database); calls != maxWriteAttempts {
			t.Fatalf("DELETE ran %d attempts, want %d", calls, maxWriteAttempts)
		}
		if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, []string{pushTestEndpoint}) {
			t.Errorf("stored endpoints = %v, want the subscription every conflicted attempt left", got)
		}
		requireNoDeviceText(t, logged)
	})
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
				shortPublicKey := pushTestBody(pushTestEndpoint, "Phone")
				shortPublicKey["keys"].(map[string]string)["p256dh"] = "AA"
				shortAuth := pushTestBody(pushTestEndpoint, "Phone")
				shortAuth["keys"].(map[string]string)["auth"] = "AA"
				malformedAuth := pushTestBody(pushTestEndpoint, "Phone")
				malformedAuth["keys"].(map[string]string)["auth"] = strings.Repeat("+", 22)
				missingEndpoint := pushTestBody(pushTestEndpoint, "Phone")
				delete(missingEndpoint, "endpoint")
				missingKeys := pushTestBody(pushTestEndpoint, "Phone")
				delete(missingKeys, "keys")
				for _, row := range []struct {
					name string
					body any
				}{
					{"long label", pushTestBody(pushTestEndpoint, strings.Repeat("é", 65))},
					{"short public key", shortPublicKey},
					{"short auth key", shortAuth},
					{"malformed auth encoding", malformedAuth},
					{"missing endpoint", missingEndpoint},
					{"missing keys", missingKeys},
				} {
					t.Run(version+" "+row.name, func(t *testing.T) {
						requirePushAnswer(t, pushTestRequest(t, handler, http.MethodPost, path, "alice", testServerURL, row.body), 400, "INVALID_BODY")
					})
				}
			}
			if got := pushEndpoints(t, database, "alice"); len(got) != 0 {
				t.Errorf("refused registration stored endpoints: %v", got)
			}
		})
	}
}
