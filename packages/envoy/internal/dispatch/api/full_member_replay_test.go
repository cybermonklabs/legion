package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAFormerFullMembersKeyedRepeatIsRefusedBeforeItsKeyIsJudged(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	for _, id := range []string{"renamed-v1", "renamed-v2", "ended-v2"} {
		createTestPriority(t, f.handler, map[string]any{"id": id, "title": "A priority to write"}, accessOwner)
	}
	writes := []struct {
		key, method, path string
		body              any
		malformed         map[string]any
		status            int
		first             *httptest.ResponseRecorder
	}{
		{key: "create-v1", method: http.MethodPost, path: "/api/v1/priorities", status: http.StatusCreated,
			body: map[string]any{"id": "created-v1", "title": "Created"}, malformed: map[string]any{"title": 5}},
		{key: "create-v2", method: http.MethodPost, path: "/api/v2/priorities", status: http.StatusCreated,
			body: map[string]any{"id": "created-v2", "title": "Created"}, malformed: map[string]any{"title": 5}},
		{key: "rename-v1", method: http.MethodPatch, path: "/api/v1/priorities/renamed-v1", status: http.StatusOK,
			body: map[string]any{"title": "Renamed"}, malformed: map[string]any{"title": 5}},
		{key: "rename-v2", method: http.MethodPatch, path: "/api/v2/priorities/renamed-v2", status: http.StatusOK,
			body: map[string]any{"title": "Renamed"}, malformed: map[string]any{"title": 5}},
		{key: "end-v2", method: http.MethodDelete, path: "/api/v2/priorities/ended-v2", status: http.StatusNoContent,
			malformed: map[string]any{"actor": 5}},
		{key: "deploy-v1", method: http.MethodPost, path: "/api/v1/deploys", status: http.StatusCreated,
			body: deployBody("former-v1", afterMergeC1), malformed: map[string]any{"repo": 5}},
		{key: "deploy-v2", method: http.MethodPost, path: "/api/v2/deploys", status: http.StatusCreated,
			body: deployBody("former-v2", afterMergeC1), malformed: map[string]any{"repo": 5}},
	}
	state := func() string {
		t.Helper()
		var value string
		if err := f.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
			'priorities', (select coalesce(jsonb_agg(to_jsonb(n) order by n.kind, n.id), '[]'::jsonb) from priority_nodes n),
			'deploys', (select coalesce(jsonb_agg(to_jsonb(d) order by d.id), '[]'::jsonb) from deploys d),
			'keys', (select coalesce(jsonb_agg(to_jsonb(k) order by k.login, k.idempotency_key), '[]'::jsonb) from request_keys k)
		)::text`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	requireSaved := func() {
		t.Helper()
		for _, sent := range writes {
			before := state()
			keyedReplaySameAnswer(t, sent.first, keyedRequest(t, f.handler, sent.method, sent.path, sent.body, accessFull, sent.key), []string{"write_recipients"})
			if state() != before {
				t.Errorf("the full member's repeat under %s wrote again", sent.key)
			}
		}
	}
	for index := range writes {
		sent := &writes[index]
		sent.first = keyedRequest(t, f.handler, sent.method, sent.path, sent.body, accessFull, sent.key)
		wantStatus(t, "the full member's write under "+sent.key, sent.first, sent.status)
	}
	requireSaved()

	f.makeRestricted(t, accessFull)
	before := state()
	for _, sent := range writes {
		for what, body := range map[string]any{"the same body": sent.body, "a malformed body": sent.malformed} {
			refused := keyedRequest(t, f.handler, sent.method, sent.path, body, accessFull, sent.key)
			wantAccess(t, "the former full member's repeat under "+sent.key+" with "+what, refused, http.StatusForbidden, apicode.RestrictedMember)
			if refused.Header().Get(contracts.IdempotencyKeyHeader) != "" || replayed(refused) {
				t.Errorf("the refusal under %s with %s names its key: %v", sent.key, what, refused.Header())
			}
		}
	}
	if state() != before {
		t.Error("the former full member's repeats changed a priority, a deploy or a saved key")
	}

	accessWrite(t, f.database, "make "+accessFull+" full again", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, accessFull, model.MemberFull, noWaitRestriction)
		return err
	})
	requireSaved()
}
