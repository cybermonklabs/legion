package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The rule tests of WB-67, WB-68 and WB-71 to WB-75, B'' 298a7f84's entries. No census has recorded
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

	// A keyed mint stores its answer in its key's row on each side, W's token with no projects.
	keyed := func(stored map[string]any) identifierWToBCase {
		const key = "k-68"
		c := build(wtobTestKeyed(http.MethodPost, "/api/v2/me/agent-tokens", "/api/v2/me/agent-tokens", key).with(func(r *wtobTestRequest) { r.body = `{"name":"idref-t-1"}` }),
			http.StatusCreated, token("t-1", nil), token("t-1", projects()))
		c.Request.IdempotencyKey = key
		row := func(v any) []r4TableRow {
			return []r4TableRow{wtobTestKeyRow(key, map[string]any{"status": wtobFxNum(http.StatusCreated), "response": identifierEffectPayload([]byte(text(v)))})}
		}
		c.W.RequestEffects.Tables["request_keys"], c.B.RequestEffects.Tables["request_keys"] = row(token("t-1", nil)), row(stored)
		return c
	}
	wtobFxExpect(t, "a keyed mint's stored answer", true, wtobFxAnswers(compareWToB, keyed(token("t-1", projects())), wtobWB68Answer))
	wtobV3ExpectNamed(t, "a stored token with a project its mint did not name", `B's stored answer: B's token lists projects ["P1"], where its mint's body names []`,
		wtobFxAnswers(compareWToB, keyed(token("t-1", projects("P1"))), wtobWB68Answer))

	// A HEAD's tokens are in its paired GET, compared under the HEAD's rules; each HEAD names its
	// own GET's length.
	head := func(items ...any) identifierWToBCase {
		c := build(wtobTestUnkeyed(http.MethodHead, "/api/v2/me/agent-tokens", "/api/v2/me/agent-tokens"), http.StatusOK, map[string]any{}, map[string]any{})
		get := func(side identifierObservedAnswer, items []any) *identifierObservedAnswer {
			side.Method, side.Body, side.Header = http.MethodGet, []byte(text(map[string]any{"items": items})), side.Header.Clone()
			side.Header.Set("Content-Length", strconv.Itoa(len(side.Body)))
			return &side
		}
		c.W.PairedGET, c.B.PairedGET = get(c.W, []any{token("t-1", nil)}), get(c.B, items)
		c.W.Body, c.B.Body = nil, nil
		c.W.Header, c.B.Header = c.W.PairedGET.Header.Clone(), c.B.PairedGET.Header.Clone()
		return c
	}
	wtobFxExpect(t, "a HEAD's paired GET", true, wtobFxAnswers(compareWToB, head(token("t-1", projects())), wtobWB68Answer))
	wtobV3ExpectNamed(t, "a paired GET listing a project", `B's token lists projects ["P1"], where the case's mints name none`,
		wtobFxAnswers(compareWToB, head(token("t-1", projects("P1"))), wtobWB68Answer))
}

// wtobV3TestWB71 holds B's daemon_proven on a role-holder publication's rows to the request's
// credential: false on the shared agent token, true on a broker token proving the daemon's session;
// each near miss fails by name.
func wtobV3TestWB71(t *testing.T) {
	row := func(extra map[string]any) map[string]any {
		out := map[string]any{"issue_key": "K7-1", "role": "architect", "session": "legion-daemon:K7", "claim": "", "works_step": false, "recorded_at": "2026-12-17T12:01:00.5+00:00"}
		maps.Copy(out, extra)
		return out
	}
	build := func(pattern string, cred identifierCredentialKind, proved string, wExtra, bExtra map[string]any) identifierWToBCase {
		tables := func(extra map[string]any) map[string][]r4TableRow {
			return map[string][]r4TableRow{"issue_role_session_holders": {wtobFxRow("issue_key=K7-1,role=architect,session=legion-daemon:K7", "added", nil, row(extra))}}
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: pattern, Credential: cred, ProvedSession: proved},
			W:       wtobFxNeutral(wtobFxDelta(wtobFxLWin, tables(wExtra), nil, nil), nil),
			B:       wtobFxNeutral(wtobFxDelta(wtobFxRWin, tables(bExtra), nil, nil), nil)}
	}
	const set = "/api/v2/issues/{key}/role-holder-set"
	proof := func(v bool) map[string]any { return map[string]any{"daemon_proven": v} }
	recorded := build(set, credSharedAgent, "", nil, proof(false))
	wtobFxExpect(t, "the shared token's publication", true, wtobFxEffects(compareWToB, recorded, wtobWB71Answer))
	wtobFxExpect(t, "the daemon's proved publication", true, wtobFxEffects(compareWToB, build("/api/v1/issues/{key}/role-holders", credBrokerPerson, "legion-daemon:K7", nil, proof(true)), wtobWB71Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB71Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	wtobFxExpect(t, "another route", false, wtobFxEffects(compareWToB, build("/api/v2/issues/{key}/role-holders-other", credSharedAgent, "", nil, proof(false)), wtobWB71Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"true on a shared token":                    {build(set, credSharedAgent, "", nil, proof(true)), "daemon_proven is true, where the request's credential proves false"},
		"false on the daemon's proof":               {build(set, credBrokerPerson, "legion-daemon:K7", nil, proof(false)), "daemon_proven is false, where the request's credential proves true"},
		"the member on W":                           {build(set, credSharedAgent, "", proof(false), proof(false)), "W's issue_role_session_holders row holds daemon_proven"},
		"a credential the entry names no proof for": {build(set, credPersonalPerson, "", nil, proof(false)), "WB-71 states no proof for a personal-person credential"},
		"another new member":                        {build(set, credSharedAgent, "", nil, map[string]any{"daemon_proven": false, "proof_at": nil}), "proof_at unexpected member on right"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB71Answer))
	}
}

// wtobV3TestWB72 holds B's release_pass_receipts to the boot of a process the window launched: its
// own build's receipts of the boot's passes, completed inside the window, taken out whole; each near
// miss fails by name.
func wtobV3TestWB72(t *testing.T) {
	const own, other = "298a7f84cee49e726c8f0e7f85faaa7d3b083517", "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	in := wtobFxRWin.Start.Add(500 * time.Millisecond).Format(time.RFC3339Nano)
	receipt := func(pass, build, at string) map[string]any {
		return map[string]any{"pass": pass, "build": build, "completed_at": at}
	}
	build := func(launched int, rows ...r4TableRow) identifierWToBCase {
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"release_pass_receipts": rows}, nil, nil)
		b.Launched, b.BuildCommit = launched, own
		return identifierWToBCase{Mode: compareWToB, Answer: "window:restart",
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{}, nil, nil), nil), B: wtobFxNeutral(b, nil)}
	}
	added := func(pass, build, at string) r4TableRow {
		return wtobFxRow("pass="+pass+",build="+build, "added", nil, receipt(pass, build, at))
	}
	recorded := build(1, added("version-counts-fill", own, in), added("decisions-phase-1", own, in))
	wtobFxExpect(t, "a launched process's receipts", true, wtobFxEffects(compareWToB, recorded, wtobWB72Answer))
	renewed := build(1, wtobFxRow("pass=version-counts-fill,build="+own, "changed", receipt("version-counts-fill", own, wtobFxStart.Format(time.RFC3339Nano)), receipt("version-counts-fill", own, in)))
	wtobFxExpect(t, "a restart of the same build renewing its receipt", true, wtobFxEffects(compareWToB, renewed, wtobWB72Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, recorded, wtobWB72Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, recorded))
	onW := recorded
	onW.W = wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"release_pass_receipts": {added("version-counts-fill", own, in)}}, nil, nil), nil)
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"another build's receipt":     {build(1, added("version-counts-fill", other, in)), "names build " + other + ", not " + own},
		"no process start":            {build(0, added("version-counts-fill", own, in)), "where it launched no process whose boot records one"},
		"another pass":                {build(1, added("document-search", own, in)), "names pass document-search, which a boot does not record"},
		"another column changed":      {build(1, wtobFxRow("pass=version-counts-fill,build="+own, "changed", receipt("version-counts-fill", other, in), receipt("version-counts-fill", own, in))), "changed build"},
		"a receipt before the window": {build(1, added("version-counts-fill", own, wtobFxStart.Format(time.RFC3339Nano))), "is outside the window"},
		"a deleted receipt":           {build(1, wtobFxRow("pass=version-counts-fill,build="+own, "deleted", receipt("version-counts-fill", own, in), nil)), "was deleted, where a boot only upserts a receipt"},
		"the table on W":              {onW, "W's window holds release_pass_receipts"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB72Answer))
	}
}

// wtobV3TestWB74 holds B's CI intake gauges on a case's metrics scrape: the four, each with no
// label, held messages, lag and oldest pending at 0 and bound 0 or 1, taken out where W's scrape
// holds none; each near miss fails by name.
func wtobV3TestWB74(t *testing.T) {
	const held, lag, oldest, bound = "envoy_dispatch_ci_intake_held_messages", "envoy_dispatch_ci_intake_lag_messages",
		"envoy_dispatch_ci_intake_oldest_pending_seconds", "envoy_dispatch_ci_intake_bound"
	gauges := func(edit func(map[string]any)) map[string]any {
		out := map[string]any{held: "0", lag: "0", oldest: "0", bound: "1"}
		if edit != nil {
			edit(out)
		}
		return out
	}
	scrape := func(edit func(map[string]any)) identifierWToBObservationCase {
		return wtobV3Scrape(wtobV3ScrapeCommon, wtobV3Series(wtobV3ScrapeCommon, gauges(edit)))
	}
	wtobFxExpect(t, "the holder's gauges", true, wtobFxR4(compareWToB, scrape(nil), wtobWB74Observation))
	wtobFxExpect(t, "a standby's gauges", true, wtobFxR4(compareWToB, scrape(func(s map[string]any) { s[bound] = "0" }), wtobWB74Observation))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxR4(compareBToH, scrape(nil), wtobWB74Observation))
	wtobFxExpect(t, "no rule", false, wtobFxR4(compareWToB, scrape(nil), func(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }))
	for name, tc := range map[string]struct {
		c    identifierWToBObservationCase
		want string
	}{
		"a held message":    {scrape(func(s map[string]any) { s[held] = "1" }), "B's " + held + " is 1, where a quiet CI intake gives it [0]"},
		"bound 2":           {scrape(func(s map[string]any) { s[bound] = "2" }), "B's " + bound + " is 2, where a quiet CI intake gives it [0 1]"},
		"a label":           {scrape(func(s map[string]any) { delete(s, lag); s[lag+`{durable="dispatch-ci"}`] = "0" }), "has the labels"},
		"a gauge missing":   {scrape(func(s map[string]any) { delete(s, oldest) }), "B's scrape lacks " + oldest},
		"an intake counter": {scrape(func(s map[string]any) { s[`envoy_dispatch_ci_intake_applied_total{kind="check_run"}`] = "1" }), "a CI intake series no quiet intake serves"},
		"the gauges on W":   {wtobV3Scrape(wtobV3Series(wtobV3ScrapeCommon, gauges(nil)), wtobV3Series(wtobV3ScrapeCommon, gauges(nil))), "W's scrape holds"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxR4(compareWToB, tc.c, wtobWB74Observation))
	}
}

// wtobV3TestWB75 holds B's call times to the request that made each call: a definition answer's and
// its row's within the request's window, a reply case's definition row's within its seed's POST,
// a rewrite's row's within the request's window, and a read's within one call's bound; each near
// miss fails by name.
func wtobV3TestWB75(t *testing.T) {
	call := func(extra map[string]any) map[string]any {
		out := map[string]any{"purpose": "define", "deployment": "define", "served": "stand-in", "input_tokens": wtobFxNum(12), "output_tokens": wtobFxNum(3),
			"cache_write_tokens": wtobFxNum(0), "cache_read_tokens": wtobFxNum(0)}
		maps.Copy(out, extra)
		return out
	}
	timed := func(queued, elapsed int64) map[string]any {
		return map[string]any{"queued_ms": wtobFxNum(queued), "elapsed_ms": wtobFxNum(elapsed)}
	}
	body := func(c map[string]any) string {
		raw, err := json.Marshal(map[string]any{"id": "d-1", "term": "SLA", "calls": []any{c}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	define := func(pattern, method string, wCall, bCall map[string]any, fixture identifierWToBFixture) identifierWToBCase {
		sent := &identifierSentRequest{Method: method, Pattern: pattern, Path: pattern, Credential: credPersonCookie}
		rows := func(win identifierTimeWindow, c map[string]any) *identifierRequestEffectDelta {
			return wtobFxDelta(win, map[string][]r4TableRow{"definitions": {wtobFxRow("id=d-1", "added", nil, map[string]any{"id": "d-1", "calls": []any{c}})}}, nil, nil)
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Fixture: fixture,
			Request: identifierWToBRequest{Method: method, Pattern: pattern, Path: pattern, Credential: credPersonCookie},
			W:       wtobFxAnswer(method, http.StatusOK, body(wCall), wtobV3JSONHeader(), rows(wtobFxLWin, wCall), sent),
			B:       wtobFxAnswer(method, http.StatusOK, body(bCall), wtobV3JSONHeader(), rows(wtobFxRWin, bCall), sent)}
	}
	const posts, read = "/api/v1/definitions", "/api/v2/definitions/{id}"
	recorded := define(posts, http.MethodPost, call(nil), call(timed(0, 40)), identifierWToBFixture{})
	wtobFxExpect(t, "a define's answer and row", true, wtobFxAnswers(compareWToB, recorded, wtobWB75Answer))
	seed := &identifierWToBDefinitionSeed{Span: identifierTimeWindow{Start: wtobFxStart.Add(-time.Minute), End: wtobFxStart.Add(-time.Minute + 4*time.Second)}}
	wtobFxExpect(t, "a reply case's row within its seed's POST", true,
		wtobFxAnswers(compareWToB, define(read, http.MethodGet, call(nil), call(timed(0, 3500)), identifierWToBFixture{DefinitionSeed: seed}), wtobWB75Answer))
	wtobFxExpect(t, "a read of a seeded definition within one call's bound", true,
		wtobFxAnswers(compareWToB, define(read, http.MethodGet, call(nil), call(timed(100, 60000)), identifierWToBFixture{}), wtobWB75Answer))
	rewrite := func(wCall, bCall map[string]any) identifierWToBCase {
		const pattern = "/api/v2/asks/{id}/rewrites"
		rows := func(win identifierTimeWindow, c map[string]any) *identifierRequestEffectDelta {
			return wtobFxDelta(win, map[string][]r4TableRow{"ask_rewrites": {wtobFxRow("ask_id=a-1", "added", nil, map[string]any{"ask_id": "a-1", "calls": []any{c}})}}, nil, nil)
		}
		return identifierWToBCase{Mode: compareWToB, Answer: "answer",
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: pattern, Path: "/api/v2/asks/a-1/rewrites", Credential: credPersonCookie},
			W:       wtobFxNeutral(rows(wtobFxLWin, wCall), nil), B: wtobFxNeutral(rows(wtobFxRWin, bCall), nil)}
	}
	rewriteCall := func(extra map[string]any) map[string]any {
		out := call(extra)
		out["purpose"], out["deployment"] = "rewrite", "rewrite"
		return out
	}
	wtobFxExpect(t, "a rewrite run's row", true, wtobFxAnswers(compareWToB, rewrite(rewriteCall(nil), rewriteCall(timed(5, 900))), wtobWB75Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB75Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a negative wait":         {define(posts, http.MethodPost, call(nil), call(timed(-1, 40)), identifierWToBFixture{}), "B's model call queued_ms is -1, no whole number of milliseconds of 0 or more"},
		"a time past the request": {define(posts, http.MethodPost, call(nil), call(timed(0, 2500)), identifierWToBFixture{}), "B's model call elapsed_ms 2500 ms is longer than 2s"},
		"a time past the seed's POST": {define(read, http.MethodGet, call(nil), call(timed(0, 4500)), identifierWToBFixture{DefinitionSeed: seed}),
			"B's model call elapsed_ms 4500 ms is longer than 4s"},
		"a read's time past one call's bound": {define(read, http.MethodGet, call(nil), call(timed(0, 121000)), identifierWToBFixture{}), "is longer than 2m0s"},
		"a member on W":                       {define(posts, http.MethodPost, call(timed(0, 40)), call(timed(0, 40)), identifierWToBFixture{}), "W's model call holds queued_ms"},
		"one member missing on B":             {define(posts, http.MethodPost, call(nil), call(map[string]any{"queued_ms": wtobFxNum(0)}), identifierWToBFixture{}), "B's model call lacks elapsed_ms"},
		"a fractional time":                   {define(posts, http.MethodPost, call(nil), call(map[string]any{"queued_ms": json.Number("0.5"), "elapsed_ms": wtobFxNum(1)}), identifierWToBFixture{}), "queued_ms is 0.5"},
		"another new member":                  {define(posts, http.MethodPost, call(nil), call(map[string]any{"queued_ms": wtobFxNum(0), "elapsed_ms": wtobFxNum(1), "first_piece_ms": wtobFxNum(1)}), identifierWToBFixture{}), "first_piece_ms unexpected member on right"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB75Answer))
	}
	// W's stand-in got 11 runes, 2 tokens; B's the same text in two parts joined by a line feed, 12
	// runes, 3 tokens. Each side's count is held to its own text.
	counted := func(in int64, extra map[string]any) map[string]any {
		out := map[string]any{"input_tokens": wtobFxNum(in)}
		maps.Copy(out, extra)
		return out
	}
	texts := identifierWToBFixture{ModelTexts: &[2][]string{{"abcdefghijk"}, {"abcdefghij\nk"}}}
	stood := define(posts, http.MethodPost, call(counted(2, nil)), call(counted(3, timed(0, 40))), texts)
	wtobFxExpect(t, "each side's count of its own stand-in text", true, wtobFxAnswers(compareWToB, stood, wtobWB75Answer))
	wtobFxExpect(t, "the counts with no stand-in text read", false, wtobFxAnswers(compareWToB,
		define(posts, http.MethodPost, call(counted(2, nil)), call(counted(3, timed(0, 40))), identifierWToBFixture{}), wtobWB75Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"B's count of W's text": {define(posts, http.MethodPost, call(counted(2, nil)), call(counted(2, timed(0, 40))), texts),
			"B's model call 0 counts input_tokens 2, where its stand-in counts 3 of the text it got"},
		"W's count of B's text": {define(posts, http.MethodPost, call(counted(3, nil)), call(counted(3, timed(0, 40))), texts),
			"W's model call 0 counts input_tokens 3, where its stand-in counts 2 of the text it got"},
		"a call its stand-in got no text for": {define(posts, http.MethodPost, call(counted(2, nil)), call(counted(3, timed(0, 40))),
			identifierWToBFixture{ModelTexts: &[2][]string{{"abcdefghijk"}, {}}}), "B's 1 model calls are not the 0 requests its stand-in got"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB75Answer))
	}
}

// wtobV3TestWB73 holds B's claimed_at and holder_epoch to B's record of the answer's role: a lapsed
// holder's 404 of a record the case wrote itself carries its claimed_at alone, and a granted
// claim's 200 its holder epoch alone. Each near miss fails by name, and the same rule in B-to-H, no
// rule and an answer the case names no record for fail. The epoch is read as the listener reads it.
func wtobV3TestWB73(t *testing.T) {
	const claimedAt, epoch = int64(1766491200123), uint64(1766491200123456)
	build := func(name string, status int, wBody, bBody string, claims map[string]identifierWToBRoleClaim) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, Answer: name, Fixture: identifierWToBFixture{RoleClaims: claims},
			W: wtobFxAnswer(http.MethodGet, status, wBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxLWin, nil, nil, nil), nil),
			B: wtobFxAnswer(http.MethodGet, status, bBody+"\n", wtobV3JSONHeader(), wtobFxDelta(wtobFxRWin, nil, nil, nil), nil)}
	}
	const lapsed = `{"code":"role_holder_lapsed","error":"role r4-slotd-read-role holder lapsed","reason":"lapsed","holder":"ses-h","claim_revision":7`
	const granted = `{"session_id":"ses-a","role":"r4-roster-role","subjects":["notifications.role.r4-roster-role"]`
	record := map[string]identifierWToBRoleClaim{"role_get": {ClaimedAt: claimedAt}}
	set := map[string]identifierWToBRoleClaim{"role:clean": {ClaimedAt: claimedAt, HolderEpoch: epoch}}
	held := build("role_get", http.StatusNotFound, lapsed+"}", lapsed+`,"claimed_at":1766491200123}`, record)
	claim := build("role:clean", http.StatusOK, granted+"}", granted+`,"holder_epoch":1766491200123456}`, set)
	wtobFxExpect(t, "a lapsed holder's 404", true, wtobFxAnswers(compareWToB, held, wtobWB73Answer))
	wtobFxExpect(t, "a granted claim's 200", true, wtobFxAnswers(compareWToB, claim, wtobWB73Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, held, wtobWB73Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, held))
	wtobFxExpect(t, "an answer with no record named", false, wtobFxAnswers(compareWToB,
		build("envoy_404", http.StatusNotFound, lapsed+"}", lapsed+`,"claimed_at":1766491200123}`, record), wtobWB73Answer))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"the member on W": {build("role_get", http.StatusNotFound, lapsed+`,"claimed_at":1766491200123}`, lapsed+`,"claimed_at":1766491200123}`, record),
			"W's answer carries claimed_at"},
		"another claimed_at": {build("role_get", http.StatusNotFound, lapsed+"}", lapsed+`,"claimed_at":1766491200124}`, record), "B's claimed_at is 1766491200124, not its record's 1766491200123"},
		"a holder epoch over a record with none": {build("role_get", http.StatusNotFound, lapsed+"}", lapsed+`,"claimed_at":1766491200123,"holder_epoch":3}`, record),
			"B's answer carries holder_epoch 3, where B's record of the role holds none"},
		"claimed_at missing": {build("role_get", http.StatusNotFound, lapsed+"}", lapsed+"}", record), "B's answer lacks claimed_at, where B's record of the role holds 1766491200123"},
		"another epoch":      {build("role:clean", http.StatusOK, granted+"}", granted+`,"holder_epoch":1766491200123457}`, set), "B's holder_epoch is 1766491200123457"},
		"claimed_at on a 200": {build("role:clean", http.StatusOK, granted+"}", granted+`,"holder_epoch":1766491200123456,"claimed_at":1766491200123}`, set),
			"claimed_at unexpected member on right"},
		"a 404 naming no holder": {build("role_get", http.StatusNotFound, `{"error":"no holder for role r"}`, `{"error":"no holder for role r","claimed_at":1766491200123}`, record),
			"B's 404 names no holder"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB73Answer))
	}
	hex := "0123456789abcdef0123456789abcdef"
	for name, tc := range map[string]struct {
		record string
		want   identifierWToBRoleClaim
	}{
		"a raw claim":                {`{"holder_session_id":"ses-h","claimed_at":1766491200123}`, identifierWToBRoleClaim{ClaimedAt: claimedAt}},
		"a grant id with an epoch":   {`{"claimed_at":5,"grant_id":"1766491200123456-` + hex + `"}`, identifierWToBRoleClaim{ClaimedAt: 5, HolderEpoch: epoch}},
		"a leading zero":             {`{"claimed_at":5,"grant_id":"0123-` + hex + `","holder_epoch":9,"holder_epoch_grant_id":"0123-` + hex + `"}`, identifierWToBRoleClaim{ClaimedAt: 5, HolderEpoch: 9}},
		"upper-case hex":             {`{"claimed_at":5,"grant_id":"12-` + strings.ToUpper(hex) + `"}`, identifierWToBRoleClaim{ClaimedAt: 5}},
		"a bound epoch of its grant": {`{"claimed_at":5,"grant_id":"g-1","holder_epoch":9,"holder_epoch_grant_id":"g-1"}`, identifierWToBRoleClaim{ClaimedAt: 5, HolderEpoch: 9}},
		"a bound epoch of another":   {`{"claimed_at":5,"grant_id":"g-2","holder_epoch":9,"holder_epoch_grant_id":"g-1"}`, identifierWToBRoleClaim{ClaimedAt: 5}},
		"a short random part":        {`{"claimed_at":5,"grant_id":"12-abc"}`, identifierWToBRoleClaim{ClaimedAt: 5}},
	} {
		got, err := identifierRoleClaimOf([]byte(tc.record))
		if err != nil || got != tc.want {
			t.Errorf("%s: read %+v (%v), want %+v", name, got, err, tc.want)
		}
	}
}
