package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"
)

// The rule tests of WB-67, WB-68 and WB-71 to WB-78, B'' 298a7f84's entries. No census has recorded
// them yet: each case is built from the values 298a7f84 writes, as the entry states them.

// wtobV3TestWB67 holds B's github_rate_limits columns to Record and the table's revision trigger: a
// row the window inserted, a row it updated whose shared end the window's limit moves, and one whose
// shared end stays past the limit's end pass; each near miss fails by name.
func wtobV3TestWB67(t *testing.T) {
	at := func(d time.Duration) string { return wtobFxStart.Add(d).Format(time.RFC3339Nano) }
	row := func(until string, extra map[string]any) map[string]any {
		out := map[string]any{"scope": "app", "until": until, "updated_at": at(time.Minute + time.Second)}
		maps.Copy(out, extra)
		return out
	}
	columns := func(shared any, writes, revision int64) map[string]any {
		return map[string]any{"shared_until": shared, "shared_until_writes": wtobFxNum(writes), "revision": wtobFxNum(revision)}
	}
	build := func(wRow, bRow r4TableRow) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"github_rate_limits": {wRow}}, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"github_rate_limits": {bRow}}, nil, nil), nil)}
	}
	inserted := func(wExtra, bExtra map[string]any) identifierWToBCase {
		return build(wtobFxRow("scope=app", "added", nil, row(at(time.Hour), wExtra)), wtobFxRow("scope=app", "added", nil, row(at(time.Hour), bExtra)))
	}
	updated := func(priorUntil, until string, bBefore, bAfter map[string]any) identifierWToBCase {
		return build(wtobFxRow("scope=app", "changed", row(priorUntil, nil), row(until, nil)),
			wtobFxRow("scope=app", "changed", row(priorUntil, bBefore), row(until, bAfter)))
	}
	recorded := inserted(nil, columns(nil, 1, 7))
	wtobFxExpect(t, "a limit the window inserted", true, wtobFxEffects(compareWToB, recorded, wtobWB67Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB67Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "a limit moved past a row with no shared end", true,
		wtobFxEffects(compareWToB, updated(at(time.Hour), at(2*time.Hour), columns(nil, 1, 7), columns(at(2*time.Hour), 2, 9)), wtobWB67Answer))
	wtobFxExpect(t, "a limit moved past an earlier shared end", true,
		wtobFxEffects(compareWToB, updated(at(time.Hour), at(2*time.Hour), columns(at(90*time.Minute), 1, 7), columns(at(2*time.Hour), 2, 9)), wtobWB67Answer))
	wtobFxExpect(t, "a limit short of a later shared end", true,
		wtobFxEffects(compareWToB, updated(at(time.Hour), at(time.Hour), columns(at(3*time.Hour), 1, 7), columns(at(3*time.Hour), 2, 9)), wtobWB67Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"the columns on W":                    {inserted(columns(nil, 1, 7), columns(nil, 1, 7)), "W's github_rate_limits row holds shared_until, a column W's schema lacks"},
		"a shared end on an inserted row":     {inserted(nil, columns(at(time.Hour), 1, 7)), "row the window inserted holds shared_until"},
		"two writes on an inserted row":       {inserted(nil, columns(nil, 2, 7)), "row the window inserted holds shared_until_writes 2, where Record inserts 1"},
		"no revision":                         {inserted(nil, columns(nil, 1, 0)), "revision 0 is no positive integer"},
		"a column missing on B":               {inserted(nil, map[string]any{"shared_until": nil, "shared_until_writes": wtobFxNum(1)}), "row lacks revision, a column B's schema adds"},
		"a shared end other than the limit's": {updated(at(time.Hour), at(2*time.Hour), columns(nil, 1, 7), columns(at(time.Hour), 2, 9)), "is not " + wtobFxStart.Add(2*time.Hour).Format(time.RFC3339Nano)},
		"a write count off by one":            {updated(at(time.Hour), at(2*time.Hour), columns(nil, 1, 7), columns(at(2*time.Hour), 1, 9)), "shared_until_writes 1 is not one more than its before's 1"},
		"a revision not above its before's":   {updated(at(time.Hour), at(2*time.Hour), columns(nil, 1, 7), columns(at(2*time.Hour), 2, 7)), "revision 7 is not above its before's 7"},
		"a shared end below its before's":     {updated(at(time.Hour), at(time.Hour), columns(at(3*time.Hour), 1, 7), columns(at(2*time.Hour), 2, 9)), "is outside its before's shared end"},
		"another column of the table on B":    {inserted(nil, map[string]any{"shared_until": nil, "shared_until_writes": wtobFxNum(1), "revision": wtobFxNum(7), "extra": nil}), "extra unexpected member on right"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB67Answer))
	}
}

// wtobV3TestWB68 holds the projects B's agent-token answers carry: a mint's root lists its body's
// projects, sorted and each once, and every other token of a mint, a list or a scope change lists
// none; each near miss fails by name.
func wtobV3TestWB68(t *testing.T) {
	token := func(id string, extra map[string]any) map[string]any {
		out := map[string]any{"id": id, "name": "idref-" + id, "prefix": "dsp_" + id, "scopes": []any{"person"}, "created_at": "2026-12-17T12:01:00.5Z",
			"last_used_at": nil, "revoked_at": nil}
		maps.Copy(out, extra)
		return out
	}
	text := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	projects := func(list ...any) map[string]any { return map[string]any{"projects": append([]any{}, list...)} }
	build := func(r wtobTestRequest, status int, w, b any) identifierWToBCase {
		sent := &identifierSentRequest{Method: r.method, Pattern: r.pattern, Path: r.path, Body: []byte(r.body), Credential: credPersonCookie}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: r.method, Pattern: r.pattern, Path: r.path, Body: []byte(r.body), Credential: credPersonCookie},
			W:       wtobFxAnswer(r.method, status, text(w), wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, nil, nil, nil), sent),
			B:       wtobFxAnswer(r.method, status, text(b), wtobV3JSONHeader(), wtobFxDelta(wtobFxRWin, nil, nil, nil), sent)}
	}
	mint := func(body string) wtobTestRequest {
		return wtobTestUnkeyed(http.MethodPost, "/api/v1/me/agent-tokens", "/api/v1/me/agent-tokens").with(func(r *wtobTestRequest) { r.body = body })
	}
	list := wtobTestUnkeyed(http.MethodGet, "/api/v2/me/agent-tokens", "/api/v2/me/agent-tokens")
	change := wtobTestUnkeyed(http.MethodPatch, "/api/v1/me/agent-tokens/{id}", "/api/v1/me/agent-tokens/t-1")
	minted := build(mint(`{"name":"idref-t-1"}`), http.StatusCreated, token("t-1", nil), token("t-1", projects()))
	wtobFxExpect(t, "a mint naming no projects", true, wtobFxAnswers(compareWToB, minted, wtobWB68Answer))
	wtobFxExpect(t, "a mint naming projects", true, wtobFxAnswers(compareWToB,
		build(mint(`{"name":"idref-t-1","projects":["P2","P1","P2"]}`), http.StatusCreated, token("t-1", nil), token("t-1", projects("P1", "P2"))), wtobWB68Answer))
	listed := build(list, http.StatusOK, map[string]any{"items": []any{token("t-1", nil), token("t-2", nil)}},
		map[string]any{"items": []any{token("t-1", projects()), token("t-2", projects())}})
	wtobFxExpect(t, "a list", true, wtobFxAnswers(compareWToB, listed, wtobWB68Answer))
	wtobFxExpect(t, "a scope change", true, wtobFxAnswers(compareWToB, build(change, http.StatusOK, token("t-1", nil), token("t-1", projects())), wtobWB68Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, minted, wtobWB68Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, minted))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"projects on W": {build(mint(`{"name":"idref-t-1"}`), http.StatusCreated, token("t-1", projects()), token("t-1", projects())),
			"W's token carries projects, which W's answers never carry"},
		"a project the mint did not name": {build(mint(`{"name":"idref-t-1"}`), http.StatusCreated, token("t-1", nil), token("t-1", projects("P1"))),
			`B's token lists projects ["P1"], where its mint's body names []`},
		"a mint's projects in another order": {build(mint(`{"name":"idref-t-1","projects":["P2","P1"]}`), http.StatusCreated, token("t-1", nil), token("t-1", projects("P2", "P1"))),
			`B's token lists projects ["P2","P1"], where its mint's body names ["P1","P2"]`},
		"a listed token with a project": {build(list, http.StatusOK, map[string]any{"items": []any{token("t-1", nil)}}, map[string]any{"items": []any{token("t-1", projects("P1"))}}),
			`B's token lists projects ["P1"], where the case's mints name none`},
		"another member": {build(mint(`{"name":"idref-t-1"}`), http.StatusCreated, token("t-1", nil), token("t-1", map[string]any{"projects": []any{}, "members": nil})),
			"members unexpected member on right"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB68Answer))
	}
	wtobFxExpect(t, "beside WB-55's expiry", true, wtobFxAnswers(compareWToB,
		build(mint(`{"name":"idref-t-1"}`), http.StatusCreated, token("t-1", nil),
			token("t-1", map[string]any{"projects": []any{}, "expires_at": "2027-03-17T12:01:00.5Z"})), wtobWB55Answer, wtobWB68Answer))
}
