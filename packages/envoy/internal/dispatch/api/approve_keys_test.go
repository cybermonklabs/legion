package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAnApproveOnlyTokensKeyedAnswerItsGateRefusesCarriesNoKeyAndKeepsNone(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seeds := &unreadableRowSeeds{t: t, rig: rig}
	routes := []struct {
		label, method, path, code string
		body                      map[string]any
		approval                  string
	}{
		{label: "v1-answer", method: http.MethodPost, path: "/api/v1/asks/{id}/answer", code: "NOT_FOUND",
			body: map[string]any{"selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}},
		{label: "v2-answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state", code: "ASK_NOT_FOUND",
			body: map[string]any{"state": "answered", "selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}},
	}
	for index := range routes {
		routes[index].approval, _ = seeds.approvalRequest("An approval request answered under a key, "+routes[index].label)(t, unreadableRowPlace{project: privateTestProject})
	}
	rig.makePrivate(t)
	const approveOnly = "the owner's approve-only token"
	rig.broker.Says(approveOnly, approveOnlyAnswer(rig.caller.jkt))
	missing := uuid.NewString()
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			if read := rig.asPerson(t, http.MethodGet, "/api/v1/asks/"+route.approval, nil); read.Code != http.StatusOK {
				t.Fatalf("the approve-only token's person reads the approval request %s of %s: %d %s, want 200", route.approval, privateTestProject, read.Code, read.Body)
			}
			missingKey, rowKey := "approve-only-"+route.label+"-missing", "approve-only-"+route.label+"-row"
			held := requestKeyCount(t, rig.database)
			for _, sent := range []struct{ what, id, key string }{
				{"a full id no row holds", missing, missingKey},
				{"the approval request " + route.approval + " of " + privateTestProject + ", which its person reads", route.approval, rowKey},
			} {
				request := rig.caller.presenting(t, route.method, strings.Replace(route.path, "{id}", sent.id, 1), approveOnly, route.body)
				request.Header.Set(contracts.IdempotencyKeyHeader, sent.key)
				answer := rig.serve(request)
				if code, _ := unreadableRowRefusal(answer); answer.Code != http.StatusNotFound || code != route.code {
					t.Errorf("%s on %s, under the key %q: %d %s, want 404 %s, the approve-only gate's answer",
						approveOnly, sent.what, sent.key, answer.Code, strings.TrimSpace(answer.Body.String()), route.code)
				}
				if key, replayed := answer.Header().Get(contracts.IdempotencyKeyHeader), answer.Header().Get(contracts.IdempotencyReplayedHeader); key != "" || replayed != "" {
					t.Errorf("%s on %s, under the key %q: answered Idempotency-Key %q and Idempotency-Replayed %q, want neither: the approve-only gate answers before the keyed layer",
						approveOnly, sent.what, sent.key, key, replayed)
				}
			}
			if named := requestKeysNaming(t, rig.database, missingKey, rowKey); len(named) != 0 {
				t.Errorf("request_keys holds rows naming the approve-only token's keys %q and %q: %v, want none: the approve-only gate answers before the keyed layer keeps a key",
					missingKey, rowKey, named)
			}
			if kept := requestKeyCount(t, rig.database); kept != held {
				t.Errorf("request_keys held %d rows before the approve-only token's two keyed requests and %d after, want no new row", held, kept)
			}
		})
	}
}

func requestKeysNaming(t *testing.T, database *store.Store, keys ...string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select idempotency_key, string_agg(row_to_json(k)::text, E'\n' order by login)
		from request_keys k where idempotency_key = any($1) group by idempotency_key`, keys)
	if err != nil {
		t.Fatalf("read the request_keys rows naming %q: %v", keys, err)
	}
	named := map[string]string{}
	var key, held string
	if _, err := pgx.ForEachRow(rows, []any{&key, &held}, func() error {
		named[key] = held
		return nil
	}); err != nil {
		t.Fatalf("read the request_keys rows naming %q: %v", keys, err)
	}
	return named
}

func requestKeyCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys`).Scan(&count); err != nil {
		t.Fatalf("count the request_keys rows: %v", err)
	}
	return count
}
