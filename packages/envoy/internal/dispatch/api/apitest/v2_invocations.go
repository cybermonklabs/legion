//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type InvocationReadForTest struct {
	ID     string  `json:"id"`
	Digest *string `json:"digest"`
	Steps  []struct {
		Key    string `json:"key"`
		State  string `json:"state"`
		Status *int   `json:"status"`
	} `json:"steps"`
}

func InvocationRequest(t *testing.T, handler http.Handler, method, target string, body any, login, id, digest, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := JsonRequest(t, method, target, body, nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if id != "" {
		request.Header.Set("Dispatch-Invocation-Id", id)
	}
	if digest != "" {
		request.Header.Set("Dispatch-Invocation-Digest", digest)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func SeedInvocationReadOwner(t *testing.T, database *store.Store, owner, id, digest string) {
	t.Helper()
	var generation string
	if err := database.Pool.QueryRow(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest) values ($1, $2, gen_random_uuid(), $3) returning generation::text`, owner, id, digest).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		key, lease, status, recovery, committed string
	}{
		{"answered", "null", "201", `'{"message_id":"10000000-0000-4000-8000-000000000001"}'::jsonb`, "now()"},
		{"committed", "null", "null", "null", "now()"},
		{"in-flight", "now() + interval '1 hour'", "null", "null", "now()"},
		{"lapsed", "now() - interval '2 minutes'", "null", "null", "null"},
		{"recovered", "null", "null", `'{"message_id":"10000000-0000-4000-8000-000000000002"}'::jsonb`, "now()"},
		{"refused", "null", "403", "null", "null"},
		{"resumable", "null", "null", `'{"finished":false}'::jsonb`, "now()"},
	} {
		physical := "/" + generation + "/" + row.key
		_, err := database.Pool.Exec(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, recovery, committed_at, headers, response)
			values ($1, $2, 'step-digest', 'POST', '/api/v1/agents/s1/messages', `+row.lease+`, `+row.status+`, `+row.recovery+`, `+row.committed+`,
			case when `+row.status+` is null then null else '{"X-Private-Answer":["private-header"]}'::jsonb end,
			case when `+row.status+` is null then null else convert_to('{"body":"private-response"}', 'UTF8') end)`, owner, physical)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into request_invocation_steps (login, generation, step_key, physical_key) values ($1, $2::uuid, $3, $4)`, owner, generation, row.key, physical); err != nil {
			t.Fatal(err)
		}
	}
}
