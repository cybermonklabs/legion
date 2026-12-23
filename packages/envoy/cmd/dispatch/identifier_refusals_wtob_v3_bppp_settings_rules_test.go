package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"
)

// The rule tests of WB-84, WB-87, WB-88, WB-89, WB-90 and WB-91, B''' d00d0711's entries. No census
// has recorded them yet: each case is built from the values d00d0711 writes, as the entry states
// them.

// wtobV3Text is v's JSON text and a line feed, as an answer carries it.
func wtobV3Text(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

// wtobV3TestWB84 holds the scopes of the fixture token's act on a settings write: W's ["person"]
// and B's ["person","settings"] taken out of the event's actor, its stream copy and the answer;
// each near miss fails by name.
func wtobV3TestWB84(t *testing.T) {
	const tokenID, subject = "0195d1a0-3242-7000-8000-0000000000e4", "notifications.dispatch.project.P7.project.updated"
	act := func(name string, scopes ...any) map[string]any {
		return map[string]any{"token_id": tokenID, "token_name": name, "scopes": scopes}
	}
	actor := func(a map[string]any) map[string]any {
		return map[string]any{"kind": "user", "id": wtobFxPersonLogin, "proven": true, "act": a}
	}
	side := func(win identifierTimeWindow, a map[string]any) *identifierRequestEffectDelta {
		event := map[string]any{"id": wtobFxNum(41), "type": "project.updated", "project_key": "P7", "issue_key": nil, "artifact_id": nil, "seq": wtobFxNum(3),
			"actor": actor(a), "payload": map[string]any{"key": "P7", "default_assignee": "ada"}}
		text, err := json.Marshal(map[string]any{"id": 41, "type": "project.updated", "project": "P7", "seq": 3, "actor": actor(a)})
		if err != nil {
			t.Fatal(err)
		}
		return wtobFxDelta(win, map[string][]r4TableRow{"events": {wtobFxRow("id=41", "added", nil, event)}},
			map[string][]map[string]any{"nats": {wtobFxOutboxNote(9, 41, subject, subject, string(text))}}, map[string]int64{"nats_stream_head": 9})
	}
	put := identifierWToBRequest{Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/default-assignee", Path: "/api/v1/projects/P7/default-assignee",
		Body: []byte(`{"assignee":"ada"}`), Credential: credPersonalSettings}
	build := func(req identifierWToBRequest, w, b map[string]any, withBody bool) identifierWToBCase {
		body := func(a map[string]any) string {
			if !withBody {
				return "{}\n"
			}
			return wtobV3Text(t, map[string]any{"key": "P7", "default_assignee": "ada", "by": actor(a)})
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			W: wtobFxAnswer(req.Method, http.StatusOK, body(w), wtobV3JSONHeader(), side(wtobFxLWin, w), nil),
			B: wtobFxAnswer(req.Method, http.StatusOK, body(b), wtobV3JSONHeader(), side(wtobFxRWin, b), nil)}
	}
	wAct, bAct := act(wtobFxSettingsToken, "person"), act(wtobFxSettingsToken, "person", "settings")
	recorded := build(put, wAct, bAct, false)
	wtobFxExpect(t, "the act in the event and its stream copy", true, wtobFxEffects(compareWToB, recorded, wtobWB84Answer))
	wtobFxExpect(t, "the act in the answer too", true, wtobFxAnswers(compareWToB, build(put, wAct, bAct, true), wtobWB84Answer))
	patch := put
	patch.Method, patch.Pattern, patch.Path, patch.Body = http.MethodPatch, "/api/v2/projects/{key}", "/api/v2/projects/P7", []byte(`{"proven_sessions":false}`)
	wtobFxExpect(t, "a PATCH that sets proven_sessions false", true, wtobFxEffects(compareWToB, build(patch, wAct, bAct, false), wtobWB84Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB84Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	unnamed := patch
	unnamed.Body = []byte(`{"name":"Seven"}`)
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"settings in W's act": {build(put, act(wtobFxSettingsToken, "person", "settings"), bAct, false), "naming settings, which W's mint refuses"},
		"B's act of person alone": {build(put, wAct, act(wtobFxSettingsToken, "person"), false),
			`where the entry permits only ["person","settings"]`},
		"B's act in another order": {build(put, wAct, act(wtobFxSettingsToken, "settings", "person"), false),
			`where the entry permits only ["person","settings"]`},
		"the take-out at an act of another token": {build(put, act("idref-person", "person"), act("idref-person", "person", "settings"), false), "act.scopes"},
		"a PATCH that writes no setting":          {build(unnamed, wAct, bAct, false), "act.scopes"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB84Answer))
	}
}

// wtobV3TestWB91 holds the fixture token's item of the harness person's token list: W's scopes
// ["person"] and B's ["person","settings"] taken out of that item alone; each near miss fails by
// name.
func wtobV3TestWB91(t *testing.T) {
	item := func(name string, scopes ...any) map[string]any {
		return map[string]any{"id": "0195d1a0-3242-7000-8000-0000000000" + name[6:8], "name": name, "prefix": "dsp_" + name[6:], "scopes": scopes,
			"created_at": "2026-12-17T11:00:00Z", "last_used_at": nil, "expires_at": nil}
	}
	list := func(items ...any) string { return wtobV3Text(t, map[string]any{"items": items}) }
	build := func(cred identifierCredentialKind, w, b string) identifierWToBCase {
		req := identifierWToBRequest{Method: http.MethodGet, Pattern: "/api/v2/me/agent-tokens", Path: "/api/v2/me/agent-tokens", Credential: cred}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			W: wtobFxAnswer(http.MethodGet, http.StatusOK, w, wtobV3JSONHeader(), nil, nil), B: wtobFxAnswer(http.MethodGet, http.StatusOK, b, wtobV3JSONHeader(), nil, nil)}
	}
	person := item("idref-person", "person")
	w, b := list(person, item(wtobFxSettingsToken, "person")), list(person, item(wtobFxSettingsToken, "person", "settings"))
	recorded := build(credPersonCookie, w, b)
	wtobFxExpect(t, "the fixture token's item", true, wtobFxAnswers(compareWToB, recorded, wtobWB91Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB91Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"settings in W's item": {build(credPersonCookie, list(person, item(wtobFxSettingsToken, "person", "settings")), b), "naming settings, which W's mint refuses"},
		"B's item of person alone": {build(credPersonCookie, w, list(person, item(wtobFxSettingsToken, "person"))),
			`where the entry permits only ["person","settings"]`},
		"B's item in another order": {build(credPersonCookie, w, list(person, item(wtobFxSettingsToken, "settings", "person"))),
			`where the entry permits only ["person","settings"]`},
		"the take-out at an item of another name": {build(credPersonCookie, list(item("idref-read", "person"), item(wtobFxSettingsToken, "person")),
			list(item("idref-read", "person", "settings"), item(wtobFxSettingsToken, "person", "settings"))), "scopes"},
		"a list another owner read": {build(credBrokerPerson, w, b), "scopes"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB91Answer))
	}
}

// wtobV3TestWB87 holds a settings write W refuses for the person scope to B's answer by caller: a
// personal token naming ?session writes as that session with the token's owner and no act, one
// naming none is 400 ACTOR_KIND, and a broker token naming another session is 403
// ACTOR_SESSION_MISMATCH; each near miss fails by name.
func wtobV3TestWB87(t *testing.T) {
	const subject = "notifications.dispatch.project.P7.project.updated"
	tokens := []identifierWindowToken{{ID: "t-s", Owner: wtobFxPersonLogin, Name: wtobFxSettingsToken}}
	writer := map[string]any{"kind": "session", "id": "ses-a", "owner": wtobFxPersonLogin}
	request := func(cred identifierCredentialKind, query string) identifierWToBRequest {
		r := identifierWToBRequest{Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/default-assignee", Path: "/api/v1/projects/P7/default-assignee",
			RawQuery: query, Body: []byte(`{"assignee":"ada"}`), Credential: cred}
		if cred == credBrokerPerson {
			r.ProvedSession = wtobFxBrokerSession
		}
		return r
	}
	refusedW := wtobV3Text(t, map[string]any{"code": "OAUTH_SCOPE_REQUIRED", "error": wtobWB87PersonText})
	wHeader := http.Header{"Content-Type": {"application/json"}, "Www-Authenticate": wtobFxPersonChallenge}
	type bSide struct {
		status int
		body   string
		actor  map[string]any
		wRow   bool
	}
	build := func(req identifierWToBRequest, wStatus int, wBody string, s bSide) identifierWToBCase {
		wTables := map[string][]r4TableRow{"events": {}, "projects": {}}
		if s.wRow {
			wTables["projects"] = []r4TableRow{wtobFxRow("key=P7", "changed", map[string]any{"key": "P7", "default_assignee": nil}, map[string]any{"key": "P7", "default_assignee": "ada"})}
		}
		w := wtobFxDelta(wtobFxLWin, wTables, map[string][]map[string]any{"nats": {}}, map[string]int64{"nats_stream_head": 8})
		bTables := map[string][]r4TableRow{"events": {}, "projects": {}}
		bCalls := map[string][]map[string]any{"nats": {}}
		head := int64(8)
		if s.actor != nil {
			event := map[string]any{"id": wtobFxNum(41), "type": "project.updated", "project_key": "P7", "seq": wtobFxNum(3), "actor": s.actor}
			bTables["events"] = []r4TableRow{wtobFxRow("id=41", "added", nil, event)}
			bTables["projects"] = []r4TableRow{wtobFxRow("key=P7", "changed", map[string]any{"key": "P7", "default_assignee": nil}, map[string]any{"key": "P7", "default_assignee": "ada"})}
			bCalls["nats"] = []map[string]any{wtobFxOutboxNote(9, 41, subject, subject, `{"id":41}`)}
			head = 9
		}
		b := wtobFxDelta(wtobFxRWin, bTables, bCalls, map[string]int64{"nats_stream_head": head})
		b.Tokens = tokens
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			W: wtobFxAnswer(req.Method, wStatus, wBody, wHeader, w, nil), B: wtobFxAnswer(req.Method, s.status, s.body, wtobV3JSONHeader(), b, nil)}
	}
	written := wtobV3Text(t, map[string]any{"key": "P7", "default_assignee": "ada"})
	recorded := build(request(credPersonalSettings, "session=ses-a"), http.StatusForbidden, refusedW, bSide{status: http.StatusOK, body: written, actor: writer})
	wtobFxExpect(t, "a token naming ?session writes as that session", true, wtobFxAnswers(compareWToB, recorded, wtobWB87Answer))
	unnamed := wtobV3Text(t, map[string]any{"code": "ACTOR_KIND", "error": wtobFxActorKindText})
	wtobFxExpect(t, "a token naming no session", true, wtobFxAnswers(compareWToB,
		build(request(credPersonalSettings, "session=%20"), http.StatusForbidden, refusedW, bSide{status: http.StatusBadRequest, body: unnamed}), wtobWB87Answer))
	mismatch := wtobV3Text(t, map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobFxActorMismatchText})
	wtobFxExpect(t, "a broker token naming another session", true, wtobFxAnswers(compareWToB,
		build(request(credBrokerPerson, "session=ses-other"), http.StatusForbidden, refusedW, bSide{status: http.StatusForbidden, body: mismatch}), wtobWB87Answer))
	wtobFxExpect(t, "a broker token naming its own session", true, wtobFxAnswers(compareWToB,
		build(request(credBrokerPerson, ""), http.StatusForbidden, refusedW, bSide{status: http.StatusOK, body: written,
			actor: map[string]any{"kind": "session", "id": wtobFxBrokerSession, "proven": true}}), wtobWB87Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB87Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	otherScope := wtobV3Text(t, map[string]any{"code": "OAUTH_SCOPE_REQUIRED", "error": wtobFxSettingsScopeText})
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a W 2xx": {build(request(credPersonalSettings, "session=ses-a"), http.StatusOK, written, bSide{status: http.StatusOK, body: written, actor: writer}),
			"table:projects[key=P7] unexpected extra row on right"},
		"a W refusal naming another scope": {build(request(credPersonalSettings, "session=ses-a"), http.StatusForbidden, otherScope,
			bSide{status: http.StatusOK, body: written, actor: writer}), "status"},
		"a W row": {build(request(credPersonalSettings, "session=ses-a"), http.StatusForbidden, refusedW, bSide{status: http.StatusOK, body: written, actor: writer, wRow: true}),
			"W's refusal changed projects row key=P7"},
		"a B writer other than the one named": {build(request(credPersonalSettings, "session=ses-a"), http.StatusForbidden, refusedW,
			bSide{status: http.StatusOK, body: written, actor: map[string]any{"kind": "session", "id": "ses-b", "owner": wtobFxPersonLogin}}), "names the writer"},
		"an act on the token's writer": {build(request(credPersonalSettings, "session=ses-a"), http.StatusForbidden, refusedW,
			bSide{status: http.StatusOK, body: written, actor: map[string]any{"kind": "session", "id": "ses-a", "owner": wtobFxPersonLogin, "act": map[string]any{"token_name": wtobFxSettingsToken}}}),
			"with no act and no Proven mark"},
		"a B refusal the entry does not state": {build(request(credPersonalSettings, "session=ses-a"), http.StatusForbidden, refusedW,
			bSide{status: http.StatusForbidden, body: otherScope}), "B answers 403"},
		"a row beside a refusal": {func() identifierWToBCase {
			c := build(request(credPersonalSettings, "session=%20"), http.StatusForbidden, refusedW, bSide{status: http.StatusBadRequest, body: unnamed})
			c.B.RequestEffects.Tables["projects"] = []r4TableRow{wtobFxRow("key=P7", "changed", map[string]any{"key": "P7", "default_assignee": nil}, map[string]any{"key": "P7", "default_assignee": "ada"})}
			return c
		}(), "B's refusal changed projects row key=P7"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB87Answer))
	}
}

// wtobV3TestWB88 holds the new-issue setting writes to W's router 404 and B's answers: a PUT stores
// the trimmed label and session with the writer the body's actor names, a DELETE removes the row, a
// token without the settings scope is refused at the gate, and a PUT naming no session actor is 400
// ACTOR_KIND; each near miss fails by name.
func wtobV3TestWB88(t *testing.T) {
	const key = "k-88"
	tokens := []identifierWindowToken{{ID: "t-s", Owner: wtobFxPersonLogin, Name: wtobFxSettingsToken}}
	writer := map[string]any{"kind": "session", "id": "ses-w", "owner": wtobFxPersonLogin}
	updated := wtobFxRWin.Start.Add(time.Second).Format("2006-01-02T15:04:05.999999-07:00")
	setting := func(label, session string, by map[string]any, at string) map[string]any {
		return map[string]any{"singleton": true, "label": label, "session": session, "updated_by": by, "updated_at": at}
	}
	put := func(cred identifierCredentialKind, body string) identifierWToBRequest {
		return identifierWToBRequest{Method: http.MethodPut, Pattern: "/api/v2/settings/new-issue", Path: "/api/v2/settings/new-issue", Body: []byte(body),
			IdempotencyKey: key, Credential: cred, Replay: wtobReplayFresh}
	}
	window := func(rows []r4TableRow, status int, body string, keyed bool) *identifierRequestEffectDelta {
		tables := map[string][]r4TableRow{"new_issue_settings": rows, "request_keys": {}}
		if keyed {
			tables["request_keys"] = []r4TableRow{wtobV3AbsentKeyRow(key, status, body, wtobLinkV2ServiceDesc)}
		}
		d := wtobFxDelta(wtobFxRWin, tables, nil, nil)
		d.Tokens = tokens
		return d
	}
	const body = `{"label":"  triage ","session":" ses-n ","actor":{"kind":"session","id":"ses-w"}}`
	answer := wtobV3Text(t, map[string]any{"label": "triage", "session": "ses-n"})
	stored := func(row r4TableRow) identifierWToBCase {
		return wtobV3AbsentCase(put(credPersonalSettings, body), http.StatusOK, answer, wtobV3AbsentHeader(key), window([]r4TableRow{row}, http.StatusOK, answer, true))
	}
	inserted := stored(wtobFxRow("singleton=true", "added", nil, setting("triage", "ses-n", writer, updated)))
	wtobFxExpect(t, "a PUT stores the trimmed setting", true, wtobFxAnswers(compareWToB, inserted, wtobWB88Answer))
	wtobFxExpect(t, "a PUT replaces the setting", true, wtobFxAnswers(compareWToB,
		stored(wtobFxRow("singleton=true", "changed", setting("old", "", writer, "2026-12-17T11:00:00+00:00"), setting("triage", "ses-n", writer, updated))), wtobWB88Answer))
	del := identifierWToBRequest{Method: http.MethodDelete, Pattern: "/api/v1/settings/new-issue", Path: "/api/v1/settings/new-issue",
		Body: []byte(`{"actor":{"kind":"session","id":"ses-w"}}`), Credential: credPersonalSettings}
	deleted := func(rows []r4TableRow) identifierWToBCase {
		c := wtobV3AbsentCase(del, http.StatusNoContent, "", http.Header{}, window(rows, 0, "", false))
		c.B.Header.Set("Link", wtobV1Successor(&c))
		c.B.Header["Vary"] = wtobVaryLines
		return c
	}
	removed := deleted([]r4TableRow{wtobFxRow("singleton=true", "deleted", setting("triage", "ses-n", writer, updated), nil)})
	wtobFxExpect(t, "a DELETE removes the setting", true, wtobFxAnswers(compareWToB, removed, wtobWB88Answer))
	wtobFxExpect(t, "a DELETE of no setting", true, wtobFxAnswers(compareWToB, deleted(nil), wtobWB88Answer))
	scope := wtobV3Text(t, map[string]any{"code": "OAUTH_SCOPE_REQUIRED", "error": wtobFxSettingsScopeText})
	refusedHeader := http.Header{"Content-Type": {"application/json"}, "Link": {wtobLinkV2ServiceDesc}, "Vary": wtobVaryMerged, "Www-Authenticate": wtobFxSettingsChallenge}
	gated := wtobV3AbsentCase(put(credPersonalPerson, body), http.StatusForbidden, scope, refusedHeader, window(nil, 0, "", false))
	wtobFxExpect(t, "a token without settings, refused at the gate", true, wtobFxAnswers(compareWToB, gated, wtobWB88Answer))
	actorKind := wtobV3Text(t, map[string]any{"code": "ACTOR_KIND", "error": wtobFxActorKindText})
	const noActor = `{"label":"triage","session":"ses-n"}`
	wtobFxExpect(t, "a PUT naming no session actor", true, wtobFxAnswers(compareWToB,
		wtobV3AbsentCase(put(credPersonalSettings, noActor), http.StatusBadRequest, actorKind, wtobV3AbsentHeader(key), window(nil, http.StatusBadRequest, actorKind, true)), wtobWB88Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, inserted, wtobWB88Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, inserted))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"W's 405": {func() identifierWToBCase {
			c := maps.Clone(map[string]identifierWToBCase{"c": inserted})["c"]
			c.W.Status = http.StatusMethodNotAllowed
			return c
		}(), "not the router's 404"},
		"a W row": {func() identifierWToBCase {
			c := stored(wtobFxRow("singleton=true", "added", nil, setting("triage", "ses-n", writer, updated)))
			c.W.RequestEffects.Tables["new_issue_settings"] = []r4TableRow{wtobFxRow("singleton=true", "added", nil, setting("triage", "ses-n", writer, updated))}
			return c
		}(), "W's router 404 changed new_issue_settings row"},
		"B's router 404": {wtobV3AbsentCase(put(credPersonalSettings, body), http.StatusNotFound, `{"code":"NO_ROUTE"}`, wtobV3AbsentHeader(key), window(nil, http.StatusNotFound, `{"code":"NO_ROUTE"}`, true)),
			"B answers 404, where the entry states 200"},
		"a 500": {wtobV3AbsentCase(put(credPersonalSettings, body), http.StatusInternalServerError, `{"code":"INTERNAL"}`, wtobV3AbsentHeader(key), window(nil, http.StatusInternalServerError, `{"code":"INTERNAL"}`, true)),
			"B answers 500, where the entry states 200"},
		"a second row": {wtobV3AbsentCase(put(credPersonalSettings, body), http.StatusOK, answer, wtobV3AbsentHeader(key), window([]r4TableRow{
			wtobFxRow("singleton=true", "added", nil, setting("triage", "ses-n", writer, updated)), wtobFxRow("singleton=false", "added", nil, setting("triage", "ses-n", writer, updated))}, http.StatusOK, answer, true)),
			"changed 2 new_issue_settings rows"},
		"a row beside a refusal": {wtobV3AbsentCase(put(credPersonalSettings, noActor), http.StatusBadRequest, actorKind, wtobV3AbsentHeader(key), window(
			[]r4TableRow{wtobFxRow("singleton=true", "added", nil, setting("triage", "ses-n", writer, updated))}, http.StatusBadRequest, actorKind, true)), "B's refusal changed new_issue_settings row"},
		"a stored label other than the body's trimmed":   {stored(wtobFxRow("singleton=true", "added", nil, setting("  triage ", "ses-n", writer, updated))), "where the body's trimmed are"},
		"a stored session other than the body's trimmed": {stored(wtobFxRow("singleton=true", "added", nil, setting("triage", " ses-n ", writer, updated))), "where the body's trimmed are"},
		"an updated_by other than the writer": {stored(wtobFxRow("singleton=true", "added", nil, setting("triage", "ses-n",
			map[string]any{"kind": "session", "id": "ses-w"}, updated))), "not the writer"},
		"a DELETE that leaves the row": {deleted([]r4TableRow{wtobFxRow("singleton=true", "changed", setting("triage", "ses-n", writer, updated),
			setting("triage", "ses-n", writer, updated))}), "B's DELETE left new_issue_settings row"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB88Answer))
	}
}

// wtobV3TestWB89 holds a bearer's legion-daemon removal naming a session to W's 400 ACTOR_KIND and
// B's 204 deleting the project's setting and resetting its cursor, or B's 404 where the project
// names no daemon, and the removal's access lines to B's caller of the body's session; each near
// miss fails by name.
func wtobV3TestWB89(t *testing.T) {
	const project = "P9"
	req := identifierWToBRequest{Method: http.MethodDelete, Pattern: "/api/v1/projects/{key}/legion/daemon", Path: "/api/v1/projects/" + project + "/legion/daemon",
		Body: []byte(`{"actor":{"kind":"session","id":"ses-d"}}`), Credential: credPersonalSettings}
	refused := wtobV3Text(t, map[string]any{"code": "ACTOR_KIND", "error": wtobFxActorKindText})
	setting := wtobFxRow("project="+project, "deleted", map[string]any{"project": project, "state_url": "http://daemon.example/state"}, nil)
	cursor := wtobFxRow("project="+project, "changed", map[string]any{"project": project, "state_url": "http://daemon.example/state"}, map[string]any{"project": project, "state_url": nil})
	build := func(bStatus int, bBody string, bTables map[string][]r4TableRow, wTables map[string][]r4TableRow) identifierWToBCase {
		tables := map[string][]r4TableRow{"legion_settings": {}, "legion_event_cursors": {}, "legion_event_parts": {}}
		if wTables == nil {
			wTables = maps.Clone(tables)
		}
		maps.Copy(tables, bTables)
		bHeader := http.Header{}
		if bBody != "" {
			bHeader = wtobV3JSONHeader()
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			W: wtobFxAnswer(http.MethodDelete, http.StatusBadRequest, refused, wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, wTables, nil, nil), nil),
			B: wtobFxAnswer(http.MethodDelete, bStatus, bBody, bHeader, wtobFxDelta(wtobFxRWin, tables, nil, nil), nil)}
	}
	removed := build(http.StatusNoContent, "", map[string][]r4TableRow{"legion_settings": {setting}, "legion_event_cursors": {cursor}}, nil)
	wtobFxExpect(t, "B removes the project's setting and resets its cursor", true, wtobFxAnswers(compareWToB, removed, wtobWB89Answer))
	none := wtobV3Text(t, map[string]any{"code": "NOT_FOUND", "error": wtobWB89NoDaemonText})
	wtobFxExpect(t, "a project that names no daemon", true, wtobFxAnswers(compareWToB, build(http.StatusNotFound, none, nil, nil), wtobWB89Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, removed, wtobWB89Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, removed))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a W 204": {func() identifierWToBCase {
			c := build(http.StatusNoContent, "", map[string][]r4TableRow{"legion_settings": {setting}}, nil)
			c.W.Status, c.W.Body = http.StatusNoContent, nil
			return c
		}(), "W answers 204"},
		"a W row": {build(http.StatusNoContent, "", map[string][]r4TableRow{"legion_settings": {setting}},
			map[string][]r4TableRow{"legion_settings": {setting}, "legion_event_cursors": {}, "legion_event_parts": {}}), "W's refusal changed legion_settings row"},
		"a B 400 ACTOR_KIND for a body that names a session": {build(http.StatusBadRequest, refused, nil, nil), "B answers 400 ACTOR_KIND"},
		"a B row beyond the setting and its cursor": {build(http.StatusNoContent, "", map[string][]r4TableRow{"legion_settings": {setting},
			"events": {wtobFxRow("id=41", "added", nil, map[string]any{"id": wtobFxNum(41)})}}, nil), "beyond the project's setting and its cursor"},
		"a row of another project": {build(http.StatusNoContent, "", map[string][]r4TableRow{"legion_settings": {setting},
			"legion_event_parts": {wtobFxRow("project=P1,part=1", "deleted", map[string]any{"project": "P1"}, nil)}}, nil), "of another project than P9"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB89Answer))
	}

	t.Run("access-line", func(t *testing.T) {
		const stream = "access/answer"
		line := func(caller, kind, status string) r4LogEntry {
			attrs := []string{"status", status}
			if caller != "" {
				attrs = append(attrs, "caller", caller, "caller_kind", kind)
			}
			return wtobFxLogLine("INFO", identifierAccessLogMessage, attrs...)
		}
		sent := &identifierSentRequest{Method: req.Method, Pattern: req.Pattern, Path: req.Path, Body: req.Body, Credential: req.Credential}
		observe := func(w, b r4LogEntry) identifierWToBObservationCase {
			return identifierWToBObservationCase{Mode: compareWToB, CaseID: "refusal-build/r01-delete-api-v1-projects-key-legion-daemon-actor-id",
				W: r4Observation{Logs: map[string][]r4LogEntry{stream: {w}}, Answers: map[string]identifierObservedAnswer{"answer": wtobFxAnswer(req.Method, http.StatusBadRequest, refused, nil, nil, sent)}},
				B: r4Observation{Logs: map[string][]r4LogEntry{stream: {b}}, Answers: map[string]identifierObservedAnswer{"answer": wtobFxAnswer(req.Method, http.StatusNoContent, "", nil, nil, sent)}}}
		}
		recorded := observe(line("", "", "400"), line("ses-d", "session", "204"))
		wtobFxExpect(t, "B's line names the body's session", true, wtobFxR4(compareWToB, recorded, wtobWB89Observation))
		wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB89Observation))
		wtobV3ExpectNamed(t, "B's line naming another caller", `not the session "ses-d"`,
			wtobFxR4(compareWToB, observe(line("", "", "400"), line("ses-x", "session", "204")), wtobWB89Observation))
	})
}

// wtobV3TestWB90 holds W's API held-delivery warning and W's two held-send gauges taken out of W's
// copy where B has neither, the outbox's line and gauges staying compared; each near miss fails by
// name.
func wtobV3TestWB90(t *testing.T) {
	const comment, stream = "0195d1a0-3242-7000-8000-0000000000c9", "held_warn"
	const outbox = "dispatch outbox: a fallback copy of a mention waits behind an earlier event of its owner"
	api := func(c string) r4LogEntry {
		return wtobFxLogLine("WARN", wtobWB90HeldWarning, "owner", "issue:K-1", "comment", c, "target", "session:ses-a", "held_for", "2s")
	}
	box := wtobFxLogLine("WARN", outbox, "comment_id", comment, "held_for", "2s")
	setup := wtobFxAnswer(http.MethodPost, http.StatusCreated, wtobV3Text(t, map[string]any{"id": comment}), nil, nil, nil)
	observe := func(w, b []r4LogEntry, wMetrics, bMetrics map[string]any) identifierWToBObservationCase {
		side := func(lines []r4LogEntry, metrics map[string]any) r4Observation {
			return r4Observation{Answers: map[string]identifierObservedAnswer{"setup:comment": setup},
				Logs: map[string][]r4LogEntry{stream: lines, wtobFxMetricsStream: {{Attrs: metrics}}}}
		}
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/outputs/held/ordinary", W: side(w, wMetrics), B: side(b, bMetrics)}
	}
	gauges := map[string]any{"envoy_dispatch_mention_sends_held": "1", "envoy_dispatch_mention_send_held_oldest_seconds": "2"}
	recorded := observe([]r4LogEntry{api(comment), box}, []r4LogEntry{box}, wtobV3Series(wtobV3ScrapeCommon, gauges), wtobV3ScrapeCommon)
	wtobFxExpect(t, "W's API line and gauges", true, wtobFxR4(compareWToB, recorded, wtobWB90Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB90Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, recorded, func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }))
	for name, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"the API line on B": {observe([]r4LogEntry{api(comment), box}, []r4LogEntry{api(comment), box}, wtobV3Series(wtobV3ScrapeCommon, gauges), wtobV3ScrapeCommon),
			"B wrote the API held-delivery warning"},
		"a W API line naming another comment": {observe([]r4LogEntry{api("0195d1a0-3242-7000-8000-0000000000ff"), box}, []r4LogEntry{box},
			wtobV3Series(wtobV3ScrapeCommon, gauges), wtobV3ScrapeCommon), "no comment of the case's"},
		"a gauge on B": {observe([]r4LogEntry{api(comment), box}, []r4LogEntry{box}, wtobV3Series(wtobV3ScrapeCommon, gauges),
			wtobV3Series(wtobV3ScrapeCommon, map[string]any{"envoy_dispatch_mention_sends_held": "0"})), "which B does not register"},
		"a gauge with a label on W": {observe([]r4LogEntry{api(comment), box}, []r4LogEntry{box}, wtobV3Series(wtobV3ScrapeCommon,
			map[string]any{`envoy_dispatch_mention_sends_held{role="r"}`: "1", "envoy_dispatch_mention_send_held_oldest_seconds": "2"}), wtobV3ScrapeCommon), "carries a label"},
		"a gauge value that is no whole number on W": {observe([]r4LogEntry{api(comment), box}, []r4LogEntry{box}, wtobV3Series(wtobV3ScrapeCommon,
			map[string]any{"envoy_dispatch_mention_sends_held": "1", "envoy_dispatch_mention_send_held_oldest_seconds": "2.5"}), wtobV3ScrapeCommon), "no whole number of 0 or more"},
		"the outbox's line taken out": {observe([]r4LogEntry{api(comment), box}, nil, wtobV3Series(wtobV3ScrapeCommon, gauges), wtobV3ScrapeCommon), "log:" + stream},
		"the outbox's gauges taken out": {observe([]r4LogEntry{api(comment), box}, []r4LogEntry{box},
			wtobV3Series(wtobV3ScrapeCommon, gauges, map[string]any{"envoy_dispatch_outbox_fallback_copies_held": "1"}), wtobV3ScrapeCommon), "envoy_dispatch_outbox_fallback_copies_held"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB90Observation))
	}
}
