package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestAPointerToAHiddenRoleIsRefusedAsOneThatNobodyWrote: a visible issue is routed to a role of the hidden project, and
// a comment on it mentions another one, a role that only a session of the hidden project holds, and a role that nobody
// holds. The outbox writes each role's node. A risk's pointer names any node by its address, so its answer must not tell
// a full member outside the project which of these roles there are.
func TestAPointerToAHiddenRoleIsRefusedAsOneThatNobodyWrote(t *testing.T) {
	t.Parallel()
	const routed, mentioned, unwritten = "legion-priv-worker", "legion-priv-tester", "role-that-nobody-wrote"
	rig, f := newHiddenReadsRig(t)
	issue := rig.issue(t, brokerTestProject, "Routed to a role of the hidden project", nil)
	requireTaken(t, "route the issue", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"route": "role:" + routed}), http.StatusOK)
	requireTaken(t, "mention three roles", postMentionedComment(t, rig.handler, issue, map[string]any{
		"body": "Three roles.", "mentions": []map[string]any{{"target": "role:" + mentioned}, {"target": "role:" + readHiddenRole}, {"target": "role:" + readNobodysRole}},
	}), http.StatusCreated)
	f.publishOutboxItself(t)
	if written := countRows(t, rig.database, `select count(*) from graph_nodes where kind = 'role' and id = any($1)`,
		[]string{routed, mentioned, readHiddenRole, readNobodysRole}); written != 4 {
		t.Fatalf("the outbox wrote the nodes of %d roles, want 4", written)
	}
	post := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+path, body)
		requireTaken(t, "post "+path, response, http.StatusCreated)
		return response
	}
	premortem := decodeBody[lensInvoked](t, post("/lenses", map[string]any{"on": "dispatch://" + issue, "kind": graphstore.LensKindPreMortem}))
	risk := decodeBody[riskWritten](t, post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A role is lost.", "early_warning": "Nobody answers.", "prevention": "Name a second one.",
	}))
	rig.makePrivate(t)
	seedExec(t, rig.database, "the hidden holder of two roles", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'role', role, 'held_by', 'session', $1, now(), '{"kind":"system","id":"test"}', 1 from unnest($2::text[]) role`,
		readHidden, []string{mentioned, readHiddenRole})
	seedExec(t, rig.database, "a policy that hides what names a hidden session", `alter table graph_tuples enable row level security;
		create policy names_a_seen_session on graph_tuples using
			(to_kind <> 'session' or exists (select from public.agent_sessions seen where seen.id = to_id))`)

	for _, addressed := range []func(string) string{
		func(role string) string { return graphstore.KindRole + "/" + role },
		func(role string) string { return graphstore.KindPage + "/" + graphstore.RolePageID(role) },
	} {
		point := func(login, role string) *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+nodePath(risk.Address, "pointers"),
				map[string]any{"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": addressed(role)}, login)
		}
		for _, reader := range followerReaders {
			if reader.kind != "full" {
				continue
			}
			for _, role := range []string{routed, mentioned, readHiddenRole} {
				requireNobodysAnswer(t, reader.login+" points at "+addressed(role), point(reader.login, role), point(reader.login, unwritten), role, unwritten)
			}
			if seen := point(reader.login, readNobodysRole); seen.Code == http.StatusNotFound {
				t.Errorf("%s points at %s, which nobody holds: %s", reader.login, addressed(readNobodysRole), seen.Body.String())
			}
		}
		for _, role := range []string{routed, mentioned, readHiddenRole} {
			if seen := point(brokerTestPerson, role); seen.Code == http.StatusNotFound {
				t.Errorf("a member of the hidden project points at %s: %s", addressed(role), seen.Body.String())
			}
		}
	}
}
