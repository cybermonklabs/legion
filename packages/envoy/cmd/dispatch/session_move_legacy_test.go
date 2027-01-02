package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	legacyWatchSetting     = "DISPATCH_SESSION_MOVE_LEGACY_WATCH"
	legacyAccountSetting   = "DISPATCH_SESSION_MOVE_LEGACY_ACCOUNT"
	testLegacyWatch        = "system:serviceaccount:example-control:watch"
	testAlternateWatch     = "system:serviceaccount:example-control:other"
	testLegacyAccount      = "system:serviceaccount:example-source:runner"
	testLegacyPrincipal    = "service:" + testLegacyAccount
	testLegacyThumbprint   = "3KSy30IGJXL8ty5KnGwnWJFJpv7sAf5HkwYd0HIp42I"
	testLegacyPerson       = "alice@example.com"
	testLegacyGeneration   = "2026-12-21T14:25:00.123456789Z"
	testLegacySource       = "019a0000-1234-7000-8000-000000000001"
	testDifferentLegacyUID = "019a0000-1234-7000-8000-000000000002"
)

func TestLegacySessionMoveAssign(t *testing.T) {
	t.Parallel()
	central, other := oidctest.New(t), oidctest.New(t)
	centralKey, otherKey := central.PublishKey(t, "central"), other.PublishKey(t, "other")
	const audience = "dispatch"
	centralWatch := central.Mint(t, centralKey, central.Claims(testLegacyWatch, audience))
	wrongSubject := central.Mint(t, centralKey, central.Claims(testAlternateWatch, audience))
	wrongIssuer := other.Mint(t, otherKey, other.Claims(testLegacyWatch, audience))
	issuers := "central=" + central.URL() + ",other=" + other.URL()
	verifier := oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: central.URL()}, {Name: "other", URL: other.URL()}}, audience)
	database := storetest.Open(t)
	type registryResponse struct {
		status int
		id     string
		body   string
		before func(context.Context)
	}
	var stopped atomic.Pointer[registryResponse]
	var stoppedReads atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-dispatch-listener" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("view") != "stopped-move-registration" {
			http.NotFound(w, r)
			return
		}
		stoppedReads.Add(1)
		answer := stopped.Load()
		if answer.id != "" && r.URL.Path != "/v1/registry/"+answer.id {
			http.NotFound(w, r)
			return
		}
		if answer.before != nil {
			answer.before(r.Context())
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(listener.Close)
	config := func(enabled bool) bootConfig {
		t.Helper()
		settings := map[string]string{
			"DISPATCH_OIDC_ISSUER":            issuers,
			"DISPATCH_OIDC_AUDIENCE":          audience,
			"DISPATCH_SESSION_MOVE_CONSUMERS": testLegacyWatch + "=central " + testLegacyWatch + "=other " + testAlternateWatch + "=central",
			"ENVOY_URL":                       listener.URL,
			"ENVOY_TOKEN":                     "test-dispatch-listener",
		}
		if enabled {
			settings[legacyWatchSetting], settings[legacyAccountSetting] = testLegacyWatch+"=central", testLegacyAccount
		}
		return resolveWith(t, settings)
	}
	options := routes.AppContextOptions{Store: database, OIDC: verifier}
	handler := routerFor(t, config(true), options)
	assign := func(t *testing.T, handler http.Handler, body map[string]string, token string) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v2/session-moves/assign", bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	uids := func(index int) string {
		return fmt.Sprintf("019a0000-1234-7000-8000-%012x", 100+index)
	}
	input := func(id, target string) map[string]string {
		return map[string]string{
			"session_id": id, "person": testLegacyPerson, "sandbox_uid": target,
			"legacy_source_sandbox_uid": testLegacySource, "generation": testLegacyGeneration,
		}
	}
	registration := func(id, principal, key string) *registryResponse {
		return &registryResponse{status: http.StatusOK, id: id,
			body: fmt.Sprintf(`{"session_id":%q,"principal":%q,"key_thumbprint":%q}`, id, principal, key)}
	}
	assertResponse := func(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status || (code != "" && errorCode(response) != code) {
			t.Fatalf("assign returned %d %s, want %d %s", response.Code, response.Body.String(), status, code)
		}
	}
	assertAbsent := func(t *testing.T, target string) {
		t.Helper()
		var exists bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from session_moves where sandbox_uid = $1)`, target).Scan(&exists); err != nil || exists {
			t.Fatalf("refused assignment to %q left a row: exists=%v, err=%v", target, exists, err)
		}
	}
	seedMove := func(t *testing.T, target, id, person string, assigned bool) {
		t.Helper()
		var at *time.Time
		if assigned {
			old := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
			at = &old
		}
		_, err := database.Pool.Exec(t.Context(), `
			insert into session_moves (sandbox_uid, session_id, person, source_machine, expires_at, consumed_at, generation)
			values ($1, $2, $3, 'box', clock_timestamp() + interval '15 minutes', $4, $4)`,
			target, id, person, at)
		if err != nil {
			t.Fatal(err)
		}
	}

	for i, tc := range []struct {
		name, login, principal, key, source, code string
		wrongWatch, registryProblem               string
		status                                    int
	}{
		{name: "other issuer of listed subject", wrongWatch: "issuer", status: 403, code: "SESSION_MOVE_CONSUMER_REQUIRED"},
		{name: "other listed subject of same issuer", wrongWatch: "subject", status: 403, code: "SESSION_MOVE_CONSUMER_REQUIRED"},
		{name: "owner label is not a full login", login: "alice", status: 400, code: "INVALID_ASK"},
		{name: "noncanonical owner", login: "Alice@EXAMPLE.com", status: 400, code: "INVALID_ASK"},
		{name: "malformed source UID", source: "not-a-uuid", status: 400, code: "INVALID_ASK"},
		{name: "source and destination are identical", source: "destination", status: 400, code: "INVALID_ASK"},
		{name: "listener returns wrong session", registryProblem: "session", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "no stopped record", registryProblem: "missing", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "registry unavailable", registryProblem: "unavailable", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "old listener response", registryProblem: "old", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "missing principal", registryProblem: "principal", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "missing key", registryProblem: "key", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "null key", registryProblem: "null", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "source still registered", registryProblem: "registered", status: 409, code: "SESSION_MOVE_SOURCE_REGISTERED"},
		{name: "conflict without the listener's code", registryProblem: "uncoded conflict", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "earlier listener's 404 for a source still registered", registryProblem: "earlier registered", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "malformed key", principal: testLegacyPrincipal, key: " ", status: 503, code: "ENVOY_UNAVAILABLE"},
		{name: "untagged record has a key", key: testLegacyThumbprint, status: 403, code: "NOT_AUTHOR"},
		{name: "person registration", principal: "person:" + testLegacyPerson, status: 403, code: "NOT_AUTHOR"},
		{name: "other person's keyed registration", principal: "person:bob@example.com", key: testLegacyThumbprint, status: 403, code: "NOT_AUTHOR"},
		{name: "unrelated service", principal: "service:system:serviceaccount:other:runner", key: testLegacyThumbprint, status: 403, code: "NOT_AUTHOR"},
		{name: "tagged legacy service has no key", principal: testLegacyPrincipal, status: 403, code: "NOT_AUTHOR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, target := uids(i*2), uids(i*2+1)
			body, token := input(id, target), centralWatch
			if tc.login != "" {
				body["person"] = tc.login
			}
			if tc.source != "" {
				body["legacy_source_sandbox_uid"] = tc.source
				if tc.source == "destination" {
					body["legacy_source_sandbox_uid"] = target
				}
			}
			answer := registration(id, tc.principal, tc.key)
			switch tc.registryProblem {
			case "session":
				answer.body = fmt.Sprintf(`{"session_id":%q,"principal":"","key_thumbprint":""}`, uids(95))
			case "missing":
				answer = &registryResponse{status: 404}
			case "unavailable":
				answer = &registryResponse{status: 503}
			case "old":
				answer.body = fmt.Sprintf(`{"session_id":%q,"person":%q}`, id, testLegacyPerson)
			case "principal":
				answer.body = fmt.Sprintf(`{"session_id":%q,"key_thumbprint":""}`, id)
			case "key":
				answer.body = fmt.Sprintf(`{"session_id":%q,"principal":""}`, id)
			case "null":
				answer.body = fmt.Sprintf(`{"session_id":%q,"principal":"","key_thumbprint":null}`, id)
			case "registered":
				answer = &registryResponse{status: http.StatusConflict, body: `{"code":"still_registered","error":"the session still has a registration"}`}
			case "uncoded conflict":
				answer = &registryResponse{status: http.StatusConflict, body: `{"error":"the session still has a registration"}`}
			case "earlier registered":
				answer = &registryResponse{status: http.StatusNotFound, body: `{"error":"the session still has a registration"}`}
			}
			stopped.Store(answer)
			if tc.wrongWatch == "issuer" {
				token = wrongIssuer
			} else if tc.wrongWatch == "subject" {
				token = wrongSubject
			}
			assertResponse(t, assign(t, handler, body, token), tc.status, tc.code)
			assertAbsent(t, target)
		})
	}

	for i, tc := range []struct {
		name, principal, key string
	}{
		{name: "keyless"},
		{name: "keyed", principal: testLegacyPrincipal, key: testLegacyThumbprint},
	} {
		t.Run(tc.name+" receipt survives restart and leader changes", func(t *testing.T) {
			id, target := uids(50+i*2), uids(51+i*2)
			body := input(id, target)
			body["generation"] = "2026-12-21T14:25:00.123456789+00:00"
			stopped.Store(registration(id, tc.principal, tc.key))
			before := stoppedReads.Load()
			first := assign(t, handler, body, centralWatch)
			assertResponse(t, first, 200, "")
			var receipt map[string]json.RawMessage
			if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			delete(receipt, "write_recipients")
			for field, want := range map[string]string{
				"session_id": id, "sandbox_uid": target, "legacy_source_sandbox_uid": testLegacySource,
				"person": testLegacyPerson, "generation": testLegacyGeneration,
			} {
				if got := string(receipt[field]); got != fmt.Sprintf("%q", want) {
					t.Errorf("receipt %s = %s, want %q", field, got, want)
				}
			}
			extra := 0
			if tc.key != "" {
				extra++
				var prior map[string]string
				if err := json.Unmarshal(receipt["prior_registration"], &prior); err != nil || len(prior) != 2 || prior["principal"] != tc.principal || prior["key_thumbprint"] != tc.key {
					t.Fatalf("wrong prior registration in receipt: %s (%v)", receipt["prior_registration"], err)
				}
			}
			if len(receipt) != 5+extra || stoppedReads.Load() != before+1 {
				t.Fatalf("receipt %s after %d leader reads, want %d fields and one read", first.Body.String(), stoppedReads.Load()-before, 5+extra)
			}
			restarted := routerFor(t, config(true), options)
			body["generation"] = testLegacyGeneration
			for _, answer := range []*registryResponse{
				registration(id, "person:"+testLegacyPerson, testLegacyThumbprint),
				{status: 503},
			} {
				stopped.Store(answer)
				retry := assign(t, restarted, body, centralWatch)
				assertResponse(t, retry, 200, "")
				if retry.Body.String() != first.Body.String() || stoppedReads.Load() != before+1 {
					t.Fatalf("repeat returned %s after %d leader reads, want persisted %s after one read", retry.Body.String(), stoppedReads.Load()-before, first.Body.String())
				}
			}
			for _, mismatch := range []struct {
				field, value, code string
				status             int
			}{
				{"legacy_source_sandbox_uid", testDifferentLegacyUID, "ALREADY_ACTIONED", 409},
				{"sandbox_uid", uids(85 + i), "ALREADY_ACTIONED", 409},
				{"session_id", uids(87 + i), "ALREADY_ACTIONED", 409},
				{"person", "bob@example.com", "NOT_AUTHOR", 403},
				{"generation", "2026-12-21T14:25:00.123456788Z", "ALREADY_ACTIONED", 409},
			} {
				previous := body[mismatch.field]
				body[mismatch.field] = mismatch.value
				assertResponse(t, assign(t, restarted, body, centralWatch), mismatch.status, mismatch.code)
				body[mismatch.field] = previous
			}
			delete(body, "legacy_source_sandbox_uid")
			assertResponse(t, assign(t, restarted, body, centralWatch), 409, "ALREADY_ACTIONED")

			next := input(id, uids(92+i))
			delete(next, "legacy_source_sandbox_uid")
			next["person"], next["generation"] = "ALICE", "2026-12-21T14:26:00Z"
			ordinary := assign(t, restarted, next, wrongSubject)
			assertResponse(t, ordinary, 200, "")
			var ordinaryReply map[string]json.RawMessage
			if err := json.Unmarshal(ordinary.Body.Bytes(), &ordinaryReply); err != nil {
				t.Fatal(err)
			}
			delete(ordinaryReply, "write_recipients")
			if len(ordinaryReply) != 2 || string(ordinaryReply["session_id"]) != fmt.Sprintf("%q", id) ||
				string(ordinaryReply["person"]) != fmt.Sprintf("%q", testLegacyPerson) {
				t.Fatalf("ordinary assignment changed its wire response: %s", ordinary.Body.String())
			}
			body["legacy_source_sandbox_uid"] = testLegacySource
			assertResponse(t, assign(t, restarted, body, centralWatch), 409, "ALREADY_ACTIONED")
		})
	}

	t.Run("disabled legacy mode", func(t *testing.T) {
		id, target := uids(56), uids(57)
		stopped.Store(registration(id, "", ""))
		disabled := routerFor(t, config(false), options)
		assertResponse(t, assign(t, disabled, input(id, target), centralWatch), 403, "SESSION_MOVE_CONSUMER_REQUIRED")
		assertAbsent(t, target)
	})
	t.Run("legacy request cannot repeat an ordinary assignment", func(t *testing.T) {
		id, source, target := uids(58), uids(59), uids(60)
		seedMove(t, source, id, testLegacyPerson, true)
		body := input(id, target)
		delete(body, "legacy_source_sandbox_uid")
		assertResponse(t, assign(t, handler, body, wrongSubject), 200, "")
		body["legacy_source_sandbox_uid"] = source
		stopped.Store(registration(id, "", ""))
		assertResponse(t, assign(t, handler, body, centralWatch), 409, "ALREADY_ACTIONED")
	})
	t.Run("source must match the current assignment", func(t *testing.T) {
		id, source, target := uids(61), uids(62), uids(63)
		seedMove(t, source, id, testLegacyPerson, true)
		stopped.Store(registration(id, "", ""))
		body := input(id, target)
		assertResponse(t, assign(t, handler, body, centralWatch), 409, "ALREADY_ACTIONED")
		assertAbsent(t, target)
		body["legacy_source_sandbox_uid"] = source
		body["generation"] = "2026-12-21T13:59:59Z"
		assertResponse(t, assign(t, handler, body, centralWatch), 409, "ALREADY_ACTIONED")
		assertAbsent(t, target)
		body["generation"] = testLegacyGeneration
		assertResponse(t, assign(t, handler, body, centralWatch), 200, "")
	})
	t.Run("legacy owner must match the current assignment", func(t *testing.T) {
		id, source, target := uids(64), uids(65), uids(66)
		seedMove(t, source, id, "bob@example.com", true)
		stopped.Store(registration(id, "", ""))
		body := input(id, target)
		body["legacy_source_sandbox_uid"] = source
		assertResponse(t, assign(t, handler, body, centralWatch), 403, "NOT_AUTHOR")
		assertAbsent(t, target)
	})
	t.Run("destination held by another session's box reservation", func(t *testing.T) {
		id, target, reserved := uids(67), uids(68), uids(69)
		seedMove(t, target, reserved, testLegacyPerson, false)
		stopped.Store(registration(id, "", ""))
		assertResponse(t, assign(t, handler, input(id, target), centralWatch), 409, "ALREADY_ACTIONED")
		var holder string
		if err := database.Pool.QueryRow(t.Context(), `select session_id from session_moves where sandbox_uid = $1 and consumed_at is null`, target).Scan(&holder); err != nil || holder != reserved {
			t.Fatalf("box reservation holder = %q (%v), want %q", holder, err, reserved)
		}
	})
	t.Run("a box reservation is not evidence of a stopped legacy registration", func(t *testing.T) {
		id, reserved, target := uids(70), uids(71), uids(72)
		seedMove(t, reserved, id, testLegacyPerson, false)
		stopped.Store(&registryResponse{status: 404})
		assertResponse(t, assign(t, handler, input(id, target), centralWatch), 503, "ENVOY_UNAVAILABLE")
		assertAbsent(t, target)
		stopped.Store(registration(id, "", ""))
		assertResponse(t, assign(t, handler, input(id, target), centralWatch), 409, "ALREADY_ACTIONED")
		assertAbsent(t, target)
	})
	t.Run("a source that still has a registration is refused until it stops", func(t *testing.T) {
		id, target := uids(76), uids(77)
		stopped.Store(&registryResponse{status: http.StatusConflict, body: `{"code":"still_registered","error":"the session still has a registration"}`})
		refused := assign(t, handler, input(id, target), centralWatch)
		assertResponse(t, refused, 409, "SESSION_MOVE_SOURCE_REGISTERED")
		assertAbsent(t, target)
		stopped.Store(registration(id, "", ""))
		assertResponse(t, assign(t, handler, input(id, target), centralWatch), 200, "")
	})
	t.Run("a new current assignment wins during the registry read", func(t *testing.T) {
		id, target, otherTarget := uids(73), uids(74), uids(75)
		answer := registration(id, "", "")
		answer.before = func(ctx context.Context) {
			var applied bool
			err := database.Pool.QueryRow(ctx, `
				with move_lock as materialized (
					select pg_try_advisory_xact_lock(hashtextextended('session-moves:' || $2, 0)) as acquired
				), competing as (
					insert into session_moves (sandbox_uid, session_id, person, source_machine, expires_at, consumed_at, generation)
					select $1::uuid, $2, $3, 'watch', clock_timestamp(), clock_timestamp(), '2026-12-21T14:00:00Z'::timestamptz
					from move_lock where acquired returning 1
				)
				select exists (select 1 from competing)`, otherTarget, id, testLegacyPerson).Scan(&applied)
			if err != nil || !applied {
				t.Errorf("registry read must not hold the move lock: competing assignment applied=%t (%v)", applied, err)
			}
		}
		stopped.Store(answer)
		assertResponse(t, assign(t, handler, input(id, target), centralWatch), 409, "ALREADY_ACTIONED")
		assertAbsent(t, target)
	})
}

func TestLegacySessionMoveSettings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, watch, account, consumers, issuer, refusal string }{
		{"missing watch", "", testLegacyAccount, testLegacyWatch + "=central", "named", legacyWatchSetting},
		{"missing account", testLegacyWatch + "=central", "", testLegacyWatch + "=central", "named", legacyAccountSetting},
		{"prefixed account", testLegacyWatch + "=central", "account:" + testLegacyAccount, testLegacyWatch + "=central", "named", legacyAccountSetting},
		{"two watches", testLegacyWatch + "=central " + testAlternateWatch + "=central", testLegacyAccount, testLegacyWatch + "=central", "named", legacyWatchSetting},
		{"not a consumer", testLegacyWatch + "=central", testLegacyAccount, testLegacyWatch + "=other", "named", legacyWatchSetting},
		{"unnamed issuer", testLegacyWatch, testLegacyAccount, testLegacyWatch, "https://watch.example", legacyWatchSetting},
		{"unknown issuer", testLegacyWatch + "=unknown", testLegacyAccount, testLegacyWatch + "=central", "named", legacyWatchSetting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := tc.issuer
			if issuer == "named" {
				issuer = "central=https://watch.example,other=https://other.example"
			}
			refusedWith(t, map[string]string{
				legacyWatchSetting: tc.watch, legacyAccountSetting: tc.account, "DISPATCH_SESSION_MOVE_CONSUMERS": tc.consumers,
				"DISPATCH_OIDC_ISSUER": issuer, "DISPATCH_OIDC_AUDIENCE": "dispatch",
			}, tc.refusal)
		})
	}
}

// TestLegacySessionMoveSettingsWithRoleFront proves that enforce mode starts with only
// the legacy account and accepts a well-formed watch without a configured match. Off
// mode refuses both inputs. A malformed watch or account remains invalid in enforce mode.
func TestLegacySessionMoveSettingsWithRoleFront(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mode, watch, account, consumers, refusal string
	}{
		{name: "enforce account only", mode: "enforce", account: testLegacyAccount},
		{name: "enforce watch not listed", mode: "enforce", watch: testAlternateWatch + "=central", account: testLegacyAccount, consumers: testLegacyWatch + "=central"},
		{name: "enforce watch issuer need not be configured", mode: "enforce", watch: testLegacyWatch + "=retired", account: testLegacyAccount},
		{name: "enforce malformed watch", mode: "enforce", watch: testLegacyWatch + "=invalid=name", account: testLegacyAccount, refusal: legacyWatchSetting},
		{name: "enforce malformed account", mode: "enforce", account: "account:" + testLegacyAccount, refusal: legacyAccountSetting},
		{name: "off account only", mode: "off", account: testLegacyAccount, refusal: legacyWatchSetting},
		{name: "off watch not listed", mode: "off", watch: testAlternateWatch + "=central", account: testLegacyAccount, consumers: testLegacyWatch + "=central", refusal: legacyWatchSetting},
	} {
		t.Run(row.name, func(t *testing.T) {
			settings := map[string]string{
				roleFrontSetting: row.mode, roleGroupSetting: "access-dispatch-{role}@example.com", rolePrincipalPrefixSetting: "wp-",
				legacyWatchSetting: row.watch, legacyAccountSetting: row.account, "DISPATCH_SESSION_MOVE_CONSUMERS": row.consumers,
				"DISPATCH_OIDC_ISSUER": "central=https://watch.example", "DISPATCH_OIDC_AUDIENCE": "dispatch",
			}
			if row.refusal != "" {
				refusedWith(t, settings, row.refusal)
				return
			}
			config := resolveWith(t, settings)
			if got := config.SessionMoveLegacy; !config.RoleFront.Enforced() || got.Account != testLegacyAccount || got.Watch.Subject != "" || got.Watch.Issuer != "" {
				t.Fatalf("resolved legacy settings = %+v with front enforced = %t, want only account %q and enforce", got, config.RoleFront.Enforced(), testLegacyAccount)
			}
		})
	}
}
