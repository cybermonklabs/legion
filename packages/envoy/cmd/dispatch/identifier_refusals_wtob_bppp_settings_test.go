package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

// The entries of the W-to-B list for the settings scope 05bd599272 (#12195) adds at B''' d00d0711:
// WB-84, WB-87, WB-88, WB-89 and WB-91. Each cite "at B" is a line of d00d0711, each "at W" one of
// 6cece6d2.

// wtobFxSettingsToken is the personal token the settings writes' rows present, minted with the
// person scope on W and with person and settings on B (identifierSettingsTokenScopes).
const wtobFxSettingsToken = "idref-settings"

var (
	wtobFxPersonScopes   = []any{"person"}
	wtobFxSettingsScopes = []any{"person", "settings"}
)

// wtobFxCutScopes walks l and r, W's and B's value at one place, in step, and takes scopes out of
// both copies of each pair of objects pick chooses, once judge holds the pair's scopes to the
// entry's; an object of one side alone, or a pair pick does not choose, keeps its scopes. JSON held
// as text, a stored answer's bytes ({raw, json}) or an envelope's payload, is walked as JSON, and
// where it loses a member both sides' texts are written again from what is left, so the two still
// compare member for member. It answers both copies and whether it took any.
func wtobFxCutScopes(l, r any, at string, pick func(l, r map[string]any) bool, judge func(at string, l, r any) error) (any, any, bool, error) {
	switch rv := r.(type) {
	case map[string]any:
		lv, ok := l.(map[string]any)
		if !ok {
			return l, r, false, nil
		}
		if rRaw, isRaw := identifierEffectBytes(rv["raw"]); isRaw {
			if lRaw, lIsRaw := identifierEffectBytes(lv["raw"]); lIsRaw && rv["json"] != nil && lv["json"] != nil {
				lj, rj, cut, err := wtobFxCutScopes(lv["json"], rv["json"], at+".json", pick, judge)
				if err != nil || !cut {
					return l, r, false, err
				}
				lText, lErr := json.Marshal(lj)
				rText, rErr := json.Marshal(rj)
				if lErr != nil || rErr != nil || len(lRaw) == 0 || len(rRaw) == 0 {
					return nil, nil, false, fmt.Errorf("%s: the text that held the scopes cannot be written again", at)
				}
				lo, ro := maps.Clone(lv), maps.Clone(rv)
				lo["json"], lo["raw"] = lj, identifierRawJSONBytes(lText)
				ro["json"], ro["raw"] = rj, identifierRawJSONBytes(rText)
				return lo, ro, true, nil
			}
		}
		lo, ro := lv, rv
		took := false
		if pick(lv, rv) {
			if err := judge(at, lv["scopes"], rv["scopes"]); err != nil {
				return nil, nil, false, err
			}
			lo, ro = maps.Clone(lv), maps.Clone(rv)
			delete(lo, "scopes")
			delete(ro, "scopes")
			took = true
		}
		for _, k := range slices.Sorted(maps.Keys(ro)) {
			le, both := lo[k]
			if !both {
				continue
			}
			nl, nr, cut, err := wtobFxCutScopes(le, ro[k], at+"."+k, pick, judge)
			if err != nil {
				return nil, nil, false, err
			}
			if !cut {
				continue
			}
			if !took {
				lo, ro = maps.Clone(lv), maps.Clone(rv)
				took = true
			}
			lo[k], ro[k] = nl, nr
		}
		return lo, ro, took, nil
	case []any:
		la, ok := l.([]any)
		if !ok || len(la) != len(rv) {
			return l, r, false, nil
		}
		var lo, ro []any
		for i := range rv {
			nl, nr, cut, err := wtobFxCutScopes(la[i], rv[i], fmt.Sprintf("%s[%d]", at, i), pick, judge)
			if err != nil {
				return nil, nil, false, err
			}
			if !cut {
				continue
			}
			if lo == nil {
				lo, ro = slices.Clone(la), slices.Clone(rv)
			}
			lo[i], ro[i] = nl, nr
		}
		if lo == nil {
			return l, r, false, nil
		}
		return lo, ro, true, nil
	case string:
		ls, ok := l.(string)
		if !ok || !strings.HasPrefix(strings.TrimSpace(rv), "{") || !strings.HasPrefix(strings.TrimSpace(ls), "{") {
			return l, r, false, nil
		}
		lj, lErr := decodeStrictJSON([]byte(ls))
		rj, rErr := decodeStrictJSON([]byte(rv))
		if lErr != nil || rErr != nil {
			return l, r, false, nil
		}
		nl, nr, cut, err := wtobFxCutScopes(lj, rj, at, pick, judge)
		if err != nil || !cut {
			return l, r, false, err
		}
		lText, lErr := json.Marshal(nl)
		rText, rErr := json.Marshal(nr)
		if lErr != nil || rErr != nil {
			return nil, nil, false, fmt.Errorf("%s: the text that held the scopes cannot be written again", at)
		}
		return string(lText), string(rText), true, nil
	}
	return l, r, false, nil
}

// wtobFxHoldsScopes reports whether v holds an object pick chooses as both sides' own, walked as
// wtobFxCutScopes walks it.
func wtobFxHoldsScopes(v any, pick func(l, r map[string]any) bool) bool {
	_, _, cut, _ := wtobFxCutScopes(v, v, "$", pick, func(string, any, any) error { return nil })
	return cut
}

// wtobFxScopesJudge holds W's scopes at one place to exactly ["person"] and B's to exactly
// ["person","settings"], naming what at holds for entry.
func wtobFxScopesJudge(entry, what string) func(at string, l, r any) error {
	return func(at string, l, r any) error {
		if wScopes, _ := wtobFxStrings(l); slices.Contains(wScopes, "settings") {
			return fmt.Errorf("%s: W's %s at %s holds scopes %s, naming settings, which W's mint refuses", entry, what, at, wtobFxShownJSON(l))
		}
		if !jsonEqualExact(l, wtobFxPersonScopes) {
			return fmt.Errorf("%s: W's %s at %s holds scopes %s, where the entry states %s", entry, what, at, wtobFxShownJSON(l), wtobFxShownJSON(wtobFxPersonScopes))
		}
		if !jsonEqualExact(r, wtobFxSettingsScopes) {
			return fmt.Errorf("%s: B's %s at %s holds scopes %s, where the entry permits only %s", entry, what, at, wtobFxShownJSON(r), wtobFxShownJSON(wtobFxSettingsScopes))
		}
		return nil
	}
}

// wtobFxScopesPath is the path rule that takes the scopes out of each pair pick chooses at its
// place, held by judge.
func wtobFxScopesPath(entry, at string, pick func(l, r map[string]any) bool, judge func(at string, l, r any) error) identifierWToBPathRule {
	return wtobFxPath(entry, at, func(left, right any) (any, any, bool, error) {
		nl, nr, _, err := wtobFxCutScopes(left, right, at, pick, judge)
		return nl, nr, false, err
	})
}

// ---- WB-84: B records the settings scope in the act of the settings-route rows' fixture token ----

// wtobWB84Routes are the settings writes B puts behind the settings scope where W puts them behind
// the person's (api/route_api_v1_projects_{key}_default-assignee+put.go:22,
// api/route_api_v1_projects_{key}_proven-sessions+delete.go:20,
// api/route_api_v1_projects_{key}_spec-sources_{owner}_{repo}+delete.go:15 and
// api/route_api_v2_projects_{key}+patch.go:55,57 at B).
var wtobWB84Routes = []identifierWToBRouteKey{
	{Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/default-assignee"},
	{Method: http.MethodDelete, Pattern: "/api/v1/projects/{key}/proven-sessions"},
	{Method: http.MethodDelete, Pattern: "/api/v1/projects/{key}/spec-sources/{owner}/{repo}"},
	{Method: http.MethodPatch, Pattern: "/api/v2/projects/{key}"},
}

// wtobWB84Writes reports whether c is one of the settings writes: a PATCH of the project only where
// its body names default_assignee or sets proven_sessions false (api/v2_projects.go:166-167 at B).
func wtobWB84Writes(c *identifierWToBCase) bool {
	if !wtobOnRoutes(c, wtobWB84Routes) {
		return false
	}
	if c.Request.Pattern != "/api/v2/projects/{key}" {
		return true
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(c.Request.Body, &body) != nil {
		return false
	}
	_, assignee := body["default_assignee"]
	return assignee || string(body["proven_sessions"]) == "false"
}

// wtobWB84Act picks a pair of acts of the fixture token, the act actingPerson records for it with
// its whole scope set (actingPersonWithCredential, api/server.go:3161-3169 at B, :2405-2413 at W).
func wtobWB84Act(l, r map[string]any) bool {
	_, lHas := l["scopes"]
	_, rHas := r["scopes"]
	return lHas && rHas && l["token_name"] == wtobFxSettingsToken && r["token_name"] == wtobFxSettingsToken
}

// wtobWB84Answer takes the scopes out of each act of the fixture token the window records on a
// settings write, in the answer, a row (an event's actor, a request key's stored answer) or a
// stream message, once W's are ["person"] and B's ["person","settings"]: B's mint takes the word
// settings and W's refuses it (tokenWords, api/agent_tokens.go:340 at B, :273 at W). It names each
// place where B holds such an act.
func wtobWB84Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobWB84Writes(c) {
		return nil
	}
	judge := wtobFxScopesJudge("WB-84", "act of "+wtobFxSettingsToken)
	if body, err := decodeStrictJSON(c.B.Body); err == nil && wtobFxHoldsScopes(body, wtobWB84Act) {
		out.Paths = append(out.Paths, wtobFxScopesPath("WB-84", "$", wtobWB84Act, judge))
	}
	_, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	for _, table := range slices.Sorted(maps.Keys(b.Tables)) {
		for _, image := range []string{"before", "after"} {
			if slices.ContainsFunc(b.Tables[table], func(row r4TableRow) bool {
				return wtobFxHoldsScopes(wtobFxImage(row, image), wtobWB84Act)
			}) {
				out.Paths = append(out.Paths, wtobFxScopesPath("WB-84", "table:"+table+"[*]."+image, wtobWB84Act, judge))
			}
		}
	}
	if slices.ContainsFunc(b.Calls["nats"], func(call map[string]any) bool { return wtobFxHoldsScopes(call["data"], wtobWB84Act) }) {
		out.Paths = append(out.Paths, wtobFxScopesPath("WB-84", "effect:nats-calls[*].data", wtobWB84Act, judge))
	}
	return nil
}

func wtobWB84Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-91: B lists the settings fixture token with the settings scope ----

// wtobWB91Routes are the token list reads (api/route_api_v1_me_agent-tokens+get.go:11 and
// api/route_api_v2_me_agent-tokens+get.go:11 at B).
var wtobWB91Routes = []identifierWToBRouteKey{
	{Method: http.MethodGet, Pattern: "/api/v1/me/agent-tokens"}, {Method: http.MethodGet, Pattern: "/api/v2/me/agent-tokens"},
}

// wtobWB91Item picks a pair of token list items of the fixture token (model.AgentToken,
// model/model.go:476-484 at B): a token carries its prefix.
func wtobWB91Item(l, r map[string]any) bool {
	_, lHas := l["scopes"]
	_, rHas := r["scopes"]
	return lHas && rHas && l["prefix"] != nil && r["prefix"] != nil && l["name"] == wtobFxSettingsToken && r["name"] == wtobFxSettingsToken
}

// wtobWB91Answer takes the scopes out of the fixture token's item of a token list read the harness
// person sent, whose list is the person's own tokens (listAgentTokens, api/agent_tokens.go:86-110 at
// B), once W's are ["person"] and B's ["person","settings"].
func wtobWB91Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobOnRoutes(c, wtobWB91Routes) || !slices.Contains([]identifierCredentialKind{credPersonCookie, credPersonalPerson, credPersonalRead, credPersonalSettings}, c.Request.Credential) {
		return nil
	}
	body, err := decodeStrictJSON(c.B.Body)
	if err != nil || !wtobFxHoldsScopes(body, wtobWB91Item) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxScopesPath("WB-91", "$", wtobWB91Item, wtobFxScopesJudge("WB-91", "item of "+wtobFxSettingsToken)))
	return nil
}

func wtobWB91Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-87: B takes a settings writer's session from ?session where the credential holds no person scope ----

const (
	// wtobWB87PersonText is W's refusal of these writes to a credential without the person scope
	// (refuseMissingScope, api/server.go:1960-1963,1983-2000 at W); a PATCH names its rule in place
	// of the route (gateV2Authorities, api/authorities_v2.go:127-131 at W).
	wtobWB87PersonText = "this request's credential does not hold the person scope, which this route requires"
	// wtobFxActorKindText is bearerSessionActor's refusal of a bearer that names no session
	// (api/server.go:2556-2558 at B, :1864-1866 at W).
	wtobFxActorKindText = "bearer callers require actor.kind session"
	// wtobFxActorMismatchText is bearerSessionActor's refusal of a body actor that names another
	// writer than the session the credential proved (api/server.go:2511-2554 at B).
	wtobFxActorMismatchText = "this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session"
)

// wtobFxPersonChallenge is the challenge a refusal of the person scope carries
// (insufficientScopeChallenge, api/server.go at W and B).
var wtobFxPersonChallenge = []string{`Bearer error="insufficient_scope", scope="person"`}

// wtobWB87Refused reports whether W refused c 403 OAUTH_SCOPE_REQUIRED for the person scope: the
// callers WB-87 names, which hold no person scope.
func wtobWB87Refused(c *identifierWToBCase) bool {
	if c.W.Status != http.StatusForbidden || identifierWToBAnswerCode(c.W) != "OAUTH_SCOPE_REQUIRED" {
		return false
	}
	obj, _ := identifierDecodedBody(c.W).(map[string]any)
	text := wtobFxText(obj["error"])
	if c.Request.Pattern == "/api/v2/projects/{key}" {
		return strings.HasPrefix(text, "this request's credential does not hold the person scope, which ") && strings.HasSuffix(text, " requires")
	}
	return text == wtobWB87PersonText
}

// wtobWB87BodyActor is the writer a PATCH's body actor names, nil where none: settingsWriter keeps a
// body actor that names a writer, and only PATCH hands it one (api/server.go:3190-3202 at B).
func wtobWB87BodyActor(c *identifierWToBCase) map[string]any {
	if c.Request.Pattern != "/api/v2/projects/{key}" {
		return nil
	}
	var body struct {
		Actor map[string]any `json:"actor"`
	}
	if json.Unmarshal(c.Request.Body, &body) != nil || body.Actor == nil || wtobFxText(body.Actor["kind"]) == "" && wtobFxText(body.Actor["id"]) == "" {
		return nil
	}
	return body.Actor
}

// wtobWB87Writer is B's writer of a settings write c's credential, holding no person scope, sent,
// or B's refusal: (a) a credential that proves no session writes as the session the PATCH's body
// actor names, its id as sent, else as the trimmed ?session, with the token's owner, no act and no
// Proven mark, and is 400 ACTOR_KIND where neither names one; (b) a credential that proves a session
// writes as that session where ?session is empty or names it and no body actor names another
// writer, and is 403 ACTOR_SESSION_MISMATCH otherwise (settingsWriter and bearerSessionActor,
// api/server.go:2511-2572,3190-3202 at B).
func wtobWB87Writer(c *identifierWToBCase, b *identifierRequestEffectDelta) (map[string]any, int, func(any) error, error) {
	named := wtobAbsentSession(c)
	actor := wtobWB87BodyActor(c)
	if c.Request.Credential == credBrokerPerson {
		proved := c.Request.ProvedSession
		other := named != "" && named != proved ||
			actor != nil && (wtobFxText(actor["kind"]) != "session" || strings.TrimSpace(wtobFxText(actor["id"])) != proved)
		if other {
			return nil, http.StatusForbidden, wtobAbsentRefusal("ACTOR_SESSION_MISMATCH", wtobFxActorMismatchText), nil
		}
		return map[string]any{"kind": "session", "id": proved}, 0, nil, nil
	}
	id := named
	if actor != nil {
		if wtobFxText(actor["kind"]) != "session" || strings.TrimSpace(wtobFxText(actor["id"])) == "" {
			return nil, http.StatusBadRequest, wtobAbsentRefusal("ACTOR_KIND", wtobFxActorKindText), nil
		}
		id = wtobFxText(actor["id"])
	}
	if id == "" {
		return nil, http.StatusBadRequest, wtobAbsentRefusal("ACTOR_KIND", wtobFxActorKindText), nil
	}
	token, ok := wtobFxNamedToken(b, wtobFxSettingsToken)
	if !ok {
		return nil, 0, nil, fmt.Errorf("B's window holds no row of %s, whose owner the writer carries", wtobFxSettingsToken)
	}
	writer := map[string]any{"kind": "session", "id": id, "owner": token.Owner}
	if actor != nil {
		origin, err := wtobFxBodyOrigin(c.Request.Body)
		if err != nil {
			return nil, 0, nil, err
		}
		if origin != nil {
			writer["origin"] = origin
		}
	}
	return writer, 0, nil, nil
}

// wtobFxNamedToken is B's window's row of the harness person's personal token name.
func wtobFxNamedToken(b *identifierRequestEffectDelta, name string) (identifierWindowToken, bool) {
	i := slices.IndexFunc(b.Tokens, func(t identifierWindowToken) bool { return t.Name == name && t.Owner == wtobFxPersonLogin })
	if i < 0 {
		return identifierWindowToken{}, false
	}
	return b.Tokens[i], true
}

// wtobWB87Answer holds a settings write W refused 403 for the person scope (wtobWB87Refused) and B
// answered as its writer rule gives (wtobWB87Writer): W's window changes no row; a refusal of B's
// changes none either; a B write records the writer at each events row it appends, as its actor and
// with no act or Proven mark where the credential proves no session. B's rows, calls and request key
// are then taken out of B's side, and the two answers' bodies and statuses set aside.
func wtobWB87Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobWB84Writes(c) || !wtobWB87Refused(c) {
		return nil
	}
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return errors.New("WB-87: a side's request effects were not observed")
	}
	for _, table := range slices.Sorted(maps.Keys(w.Tables)) {
		if rows := w.Tables[table]; len(rows) > 0 && !wtobWB87Authentication[table] {
			return fmt.Errorf("WB-87: W's refusal changed %s row %s", table, rows[0].Key)
		}
	}
	writer, status, refusal, err := wtobWB87Writer(c, b)
	if err != nil {
		return fmt.Errorf("WB-87: %w", err)
	}
	if refusal != nil {
		if c.B.Status != status {
			return fmt.Errorf("WB-87: B answers %d, where the entry states %d for this caller", c.B.Status, status)
		}
		for _, table := range slices.Sorted(maps.Keys(b.Tables)) {
			if rows := b.Tables[table]; len(rows) > 0 && table != "request_keys" && !wtobWB87Authentication[table] {
				return fmt.Errorf("WB-87: B's refusal changed %s row %s", table, rows[0].Key)
			}
		}
		if err := wtobFxTakeKeyRow("WB-87", c, b, out); err != nil {
			return fmt.Errorf("WB-87: %w", err)
		}
		out.Answer = append(out.Answer, wtobWB87Rule(c, refusal))
		return nil
	}
	if !wtobFxSucceeded(c.B) {
		return fmt.Errorf("WB-87: B answers %d, where the entry states the write's answer to this caller", c.B.Status)
	}
	for _, row := range wtobFxAdded(b, "events") {
		actor, _ := wtobFxImage(row, "after")["actor"].(map[string]any)
		if wtobFxText(actor["kind"]) != "session" || wtobFxText(actor["id"]) != wtobFxText(writer["id"]) {
			return fmt.Errorf("WB-87: B's event %s names the writer %s, where the entry states %s", row.Key, wtobFxShownJSON(actor), wtobFxShownJSON(writer))
		}
		if c.Request.Credential != credBrokerPerson && !jsonEqualExact(actor, writer) {
			return fmt.Errorf("WB-87: B's event %s names the writer %s, where the entry states %s, with no act and no Proven mark", row.Key, wtobFxShownJSON(actor), wtobFxShownJSON(writer))
		}
	}
	if err := wtobFxTakeKeyRow("WB-87", c, b, out); err != nil {
		return fmt.Errorf("WB-87: %w", err)
	}
	for _, table := range slices.Sorted(maps.Keys(b.Tables)) {
		if table == "request_keys" && c.Request.IdempotencyKey != "" || wtobWB87Authentication[table] {
			continue
		}
		if rows := b.Tables[table]; len(rows) > 0 {
			out.TakeOuts = append(out.TakeOuts, wtobFxTakeRows("WB-87", "the rows of B's write for the caller W refused", table, rows))
		}
	}
	for _, log := range slices.Sorted(maps.Keys(b.Calls)) {
		if calls := b.Calls[log]; len(calls) > 0 && !wtobWB87Authentication[log] {
			out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-87", "the calls of B's write for the caller W refused", 1, log, wtobFxIndexes(len(calls)), b, wtobFxCallProbes[log]...))
		}
	}
	out.Answer = append(out.Answer, wtobWB87Rule(c, func(any) error { return nil }))
	return nil
}

// wtobWB87Authentication are the rows and calls of the authentication both builds make of a broker
// token before either answers, its DPoP proof and its introspection, which stay compared side to
// side.
var wtobWB87Authentication = map[string]bool{"dpop_proofs": true, "broker-introspection": true}

// wtobFxCallProbes are the counters each call log's calls move (identifierRequestEffectDelta.Probes).
var wtobFxCallProbes = map[string][]string{"nats": {"nats_stream_head"}, "listener": {"listener_requests"}}

// wtobFxTakeRows takes rows of table, by their keys, out of B's side.
func wtobFxTakeRows(entry, source, table string, rows []r4TableRow) identifierWToBTakeOut {
	keys := make([]string, len(rows))
	for i, row := range rows {
		keys[i] = row.Key
	}
	return identifierWToBTakeOut{Entry: entry, Source: source, Side: 1, Table: table, Rows: keys}
}

// wtobFxIndexes is 0 to n-1.
func wtobFxIndexes(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// wtobWB87Rule sets W's 403 for the person scope beside B's answer, held by judge: W's body exactly
// the refusal, with its challenge.
func wtobWB87Rule(c *identifierWToBCase, judge func(any) error) identifierCompatibilityRule {
	rule := wtobRule("WB-87")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: c.B.Status}
	rule.UnwrapBody = func(_, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if err := judge(right); err != nil {
			return nil, nil, false, fmt.Errorf("WB-87: %w", err)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-87"})
		return nil, nil, true, nil
	}
	var bChallenge []string
	if c.B.Header.Get("Www-Authenticate") != "" {
		bChallenge = c.B.Header.Values("Www-Authenticate")
	}
	rule.HeaderChecks["Www-Authenticate"] = wtobHeader("WB-87", "Www-Authenticate", wtobFxPersonChallenge, bChallenge)
	return rule
}

func wtobWB87Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-88: the new-issue setting writes W does not mount ----

// wtobWB88Routes are the new-issue setting writes, each one row mounted at both versions
// (api/route_api_v2_settings_new-issue+put.go:11 and api/route_api_v2_settings_new-issue+delete.go:7
// at B), which W's router answers 404.
var wtobWB88Routes = []identifierWToBRouteKey{
	{Method: http.MethodPut, Pattern: "/api/v1/settings/new-issue"}, {Method: http.MethodPut, Pattern: "/api/v2/settings/new-issue"},
	{Method: http.MethodDelete, Pattern: "/api/v1/settings/new-issue"}, {Method: http.MethodDelete, Pattern: "/api/v2/settings/new-issue"},
}

const (
	// wtobFxSettingsScopeText is B's refusal of a settings write to a credential without the
	// settings scope (gateRouteScopes, api/server.go:2680-2700 at B).
	wtobFxSettingsScopeText = "this request's credential does not hold the settings scope, which this route requires"
	// The PUT's refusals of its body (putNewIssueSettings, api/new_issue_settings.go:131-146 at B).
	wtobWB88RequiredText = "label and session are required; send an empty string to clear either"
	wtobWB88LabelText    = "label must be a label an issue may carry, or empty for none"
	wtobWB88SessionText  = "session must be a session id, or empty for no conversation"
	// wtobWB88LabelMax is the most UTF-16 units an issue label holds (contracts.IssueLabelMax at B).
	wtobWB88LabelMax = 40
)

// wtobWB88Session is a session id as a session route names one (sessionRoutePattern,
// model/model.go:5302 at B).
var wtobWB88Session = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// wtobFxSettingsChallenge is the challenge B's refusal of the settings scope carries.
var wtobFxSettingsChallenge = []string{`Bearer error="insufficient_scope", scope="settings"`}

// wtobWB88Put is what B's PUT answers its body: the trimmed label and session it stores, or the
// refusal's code and text (newIssueSettingsFrom and putNewIssueSettings,
// api/new_issue_settings.go:23-34,127-172 at B).
func wtobWB88Put(body []byte) (label, session, code, text string) {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil {
		return "", "", "INVALID_JSON", ""
	}
	l, hasLabel := members["label"]
	s, hasSession := members["session"]
	if !hasLabel || !hasSession || string(l) == "null" || string(s) == "null" {
		return "", "", "INVALID_BODY", wtobWB88RequiredText
	}
	if json.Unmarshal(l, &label) != nil || json.Unmarshal(s, &session) != nil {
		return "", "", "INVALID_JSON", ""
	}
	label, session = strings.TrimSpace(label), strings.TrimSpace(session)
	if len(utf16.Encode([]rune(label))) > wtobWB88LabelMax {
		return "", "", "INVALID_BODY", wtobWB88LabelText
	}
	if session != "" && !wtobWB88Session.MatchString(session) {
		return "", "", "INVALID_BODY", wtobWB88SessionText
	}
	return label, session, "", ""
}

// wtobWB88Answer holds a new-issue setting write to W's router 404 (wtobAbsentW) and B to the answer
// the entry states for its credential and body: a credential without settings 403
// OAUTH_SCOPE_REQUIRED; a personal token that names no session actor 400 ACTOR_KIND; a PUT's body
// refusal 400; any other PUT 200 with the trimmed label and session, stored on the one
// new_issue_settings row with updated_by the writer (wtobAbsentWriter) and updated_at inside B's
// window; any other DELETE 204, deleting the row where there was one. A refusal changes no row. The
// row and B's request key are taken out of B's side.
func wtobWB88Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobOnRoutes(c, wtobWB88Routes) {
		return nil
	}
	if err := wtobAbsentW("WB-88", c); err != nil {
		return err
	}
	b := c.B.RequestEffects
	put := strings.EqualFold(c.Request.Method, http.MethodPut)
	var judge func(any) error
	var challenge []string
	status := http.StatusOK
	switch c.Request.Credential {
	case credPersonalPerson, credPersonalRead, credBrokerPerson:
		status, judge, challenge = http.StatusForbidden, wtobAbsentRefusal("OAUTH_SCOPE_REQUIRED", wtobFxSettingsScopeText), wtobFxSettingsChallenge
	case credPersonalSettings:
	default:
		return fmt.Errorf("WB-88: a %s credential's write is one the entry states no answer for", c.Request.Credential)
	}
	session := strings.TrimSpace(wtobFxBodySession(c.Request.Body))
	label, stored, code, text := wtobWB88Put(c.Request.Body)
	switch {
	case judge != nil:
	case session == "":
		status, judge = http.StatusBadRequest, wtobAbsentRefusal("ACTOR_KIND", wtobFxActorKindText)
	case put && code == "INVALID_JSON":
		status, judge = http.StatusBadRequest, func(right any) error {
			if obj, _ := right.(map[string]any); obj["code"] != "INVALID_JSON" {
				return fmt.Errorf("B's answer is %s, where the entry states the code INVALID_JSON", wtobFxShownJSON(right))
			}
			return nil
		}
	case put && code != "":
		status, judge = http.StatusBadRequest, wtobAbsentRefusal(code, text)
	case !put:
		status = http.StatusNoContent
	}
	if c.B.Status != status {
		return fmt.Errorf("WB-88: B answers %d, where the entry states %d for this request", c.B.Status, status)
	}
	rows := b.Tables["new_issue_settings"]
	switch {
	case judge != nil && len(rows) > 0:
		return fmt.Errorf("WB-88: B's refusal changed new_issue_settings row %s", rows[0].Key)
	case judge != nil:
	case len(rows) > 1:
		return fmt.Errorf("WB-88: B's window changed %d new_issue_settings rows, where there is one", len(rows))
	case put:
		writer, err := wtobAbsentWriter(c, b)
		if err != nil {
			return fmt.Errorf("WB-88: %w", err)
		}
		if len(rows) != 1 || wtobFxOperation(rows[0]) == "deleted" {
			return errors.New("WB-88: B's PUT left no new_issue_settings row")
		}
		after := wtobFxImage(rows[0], "after")
		at, inside := wtobFxTime(after["updated_at"])
		switch {
		case after["singleton"] != true || wtobFxText(after["label"]) != label || wtobFxText(after["session"]) != stored:
			return fmt.Errorf("WB-88: B stored label %s and session %s, where the body's trimmed are %q and %q", wtobFxShownJSON(after["label"]), wtobFxShownJSON(after["session"]), label, stored)
		case !jsonEqualExact(after["updated_by"], writer):
			return fmt.Errorf("WB-88: B stored updated_by %s, not the writer %s B resolved", wtobFxShownJSON(after["updated_by"]), wtobFxShownJSON(writer))
		case !inside || at.Before(b.Window.Start) || at.After(b.Window.End):
			return fmt.Errorf("WB-88: B stored updated_at %s outside its window", wtobFxShownJSON(after["updated_at"]))
		}
		want := map[string]any{"label": label, "session": stored}
		judge = func(right any) error {
			if !jsonEqualExact(right, want) {
				return fmt.Errorf("B's answer is %s, where the entry states %s", wtobFxShownJSON(right), wtobFxShownJSON(want))
			}
			return nil
		}
	case len(rows) == 1 && wtobFxOperation(rows[0]) != "deleted":
		return fmt.Errorf("WB-88: B's DELETE left new_issue_settings row %s", rows[0].Key)
	}
	if judge == nil {
		judge = func(right any) error {
			if right != nil {
				return fmt.Errorf("B's 204 carries %s", wtobFxShownJSON(right))
			}
			return nil
		}
	}
	for _, table := range slices.Sorted(maps.Keys(b.Tables)) {
		if table != "new_issue_settings" && table != "request_keys" && len(b.Tables[table]) > 0 {
			return fmt.Errorf("WB-88: B's write changed %s row %s, which the entry does not state", table, b.Tables[table][0].Key)
		}
	}
	if len(rows) > 0 {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeRows("WB-88", "the new-issue setting's row", "new_issue_settings", rows))
	}
	var err error
	switch {
	case c.Request.Credential == credBrokerPerson:
		err = wtobFxBrokerProof("WB-88", c, b, out)
	case challenge == nil:
		err = wtobFxTakeKeyRow("WB-88", c, b, out)
	}
	if err != nil {
		return fmt.Errorf("WB-88: %w", err)
	}
	rule := wtobAbsentRule("WB-88", c, judge)
	if challenge != nil {
		rule.HeaderChecks["Www-Authenticate"] = wtobHeader("WB-88", "Www-Authenticate", nil, challenge)
	}
	if c.B.Status == http.StatusNoContent {
		wtobFxEmpty204("WB-88", &rule)
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

// wtobFxEmpty204 permits B's empty 204 beside W's JSON answer: no body, so no trailing LF, and no
// Content-Type.
func wtobFxEmpty204(entry string, rule *identifierCompatibilityRule) {
	rule.AllowCanonicalEnvelope = true
	rule.WireCheck = func(_, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if len(right.Body) != 0 {
			return fmt.Errorf("%s requires B's 204 to carry no body, where it carries %d bytes", entry, len(right.Body))
		}
		return nil
	}
	rule.HeaderChecks["Content-Type"] = wtobHeader(entry, "Content-Type", wtobJSONLine, nil)
}

// wtobFxTakeKeyRow takes out, for entry, the new request_keys row of a keyed write whose stored
// status and response are B's answer, and permits the answer's echo of the key: the scope gate
// refuses ahead of the keyed layer, so only an answer of the handler's has a row (gateRouteScopes,
// api/server.go:2665-2700 at B). The stored headers are not held: a write whose answer no
// recipients writer frames stores the handler's own.
func wtobFxTakeKeyRow(entry string, c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) error {
	key := c.Request.IdempotencyKey
	if key == "" {
		return nil
	}
	var rows []r4TableRow
	for _, row := range wtobFxAdded(b, "request_keys") {
		if wtobFxText(wtobFxImage(row, "after")["idempotency_key"]) == key {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("B stored %d request_keys rows for the request's key", len(rows))
	}
	after := wtobFxImage(rows[0], "after")
	response, _ := after["response"].(map[string]any)
	if status, _ := wtobFxInt(after["status"]); int(status) != c.B.Status {
		return fmt.Errorf("B's stored status %d is not its answer's %d", status, c.B.Status)
	}
	if raw, _ := identifierEffectBytes(response["raw"]); !bytes.Equal(raw, c.B.Body) {
		return errors.New("B's stored response is not its answer's body")
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: entry, Source: "the write's request key", Side: 1, Table: "request_keys", Rows: []string{rows[0].Key}})
	out.Answer = append(out.Answer, identifierCompatibilityRule{ID: entry, HeaderChecks: map[string]identifierCompatHeaderCheck{
		"Idempotency-Key": func(_ []string, lPresent bool, rVals []string, rPresent bool, _ *identifierComparisonResult) bool {
			return !lPresent && rPresent && slices.Equal(rVals, []string{key})
		},
	}})
	return nil
}

// wtobAbsentWriter is the writer B records for a write a personal token sent, which proves no
// session: the session the body's actor names, its id as sent, with its origin and the token's
// owner (bearerSessionActor, api/server.go:2556-2572 at B).
func wtobAbsentWriter(c *identifierWToBCase, b *identifierRequestEffectDelta) (map[string]any, error) {
	token, ok := wtobFxNamedToken(b, wtobFxSettingsToken)
	if !ok {
		return nil, fmt.Errorf("B's window holds no row of %s, whose owner the writer carries", wtobFxSettingsToken)
	}
	writer := map[string]any{"kind": "session", "id": wtobFxBodySession(c.Request.Body), "owner": token.Owner}
	origin, err := wtobFxBodyOrigin(c.Request.Body)
	if err != nil {
		return nil, err
	}
	if origin != nil {
		writer["origin"] = origin
	}
	return writer, nil
}

func wtobWB88Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-89: B takes the session of a bearer's legion-daemon removal from its body ----

// wtobWB89Routes are the daemon setting's removal, one row mounted at both versions
// (api/route_api_v2_projects_{key}_legion_daemon+delete.go:9,20 at B).
var wtobWB89Routes = []identifierWToBRouteKey{
	{Method: http.MethodDelete, Pattern: "/api/v1/projects/{key}/legion/daemon"}, {Method: http.MethodDelete, Pattern: "/api/v2/projects/{key}/legion/daemon"},
}

// wtobWB89Tables are the tables B's removal writes for its project: the setting's row it deletes,
// and the cursor settingWritten resets with its parts (legion.DeleteSettings and settingWritten,
// legion/store.go:241-275 at B; resetCursor, legion/cursor.go:722-733).
var wtobWB89Tables = []string{"legion_settings", "legion_event_cursors", "legion_event_parts"}

// wtobWB89NoDaemonText is B's 404 for a project that names no daemon (api/settings_legion.go:116-119
// at B).
const wtobWB89NoDaemonText = "this project has no Legion daemon configured"

// wtobWB89Applies reports whether c is a removal WB-89 names: the fixture token, which proves no
// session, with a body whose actor is a session with a non-blank id.
func wtobWB89Applies(c *identifierWToBCase) bool {
	return wtobOnRoutes(c, wtobWB89Routes) && c.Request.Credential == credPersonalSettings && identifierWToBBodyActorKind(c.Request.Body) == "session" &&
		strings.TrimSpace(identifierWToBBodyActorID(c.Request.Body)) != ""
}

// wtobWB89Answer holds W's removal to its 400 ACTOR_KIND, W reading no body actor
// (api/settings_legion.go:115 at W), and B's to 204 with B's window deleting the path's project's
// legion_settings row and writing that project's cursor rows alone, or 404 where the project names
// no daemon, with no row; B's rows are taken out of B's side.
func wtobWB89Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobWB89Applies(c) {
		return nil
	}
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return errors.New("WB-89: a side's request effects were not observed")
	}
	switch {
	case c.W.Status != http.StatusBadRequest || identifierWToBAnswerCode(c.W) != "ACTOR_KIND":
		return fmt.Errorf("WB-89: W answers %d %s, where the entry states 400 ACTOR_KIND", c.W.Status, identifierWToBAnswerCode(c.W))
	case c.B.Status != http.StatusNoContent && c.B.Status != http.StatusNotFound:
		return fmt.Errorf("WB-89: B answers %d %s, where the entry states 204, or 404 for a project that names no daemon", c.B.Status, identifierWToBAnswerCode(c.B))
	}
	for _, table := range slices.Sorted(maps.Keys(w.Tables)) {
		if rows := w.Tables[table]; len(rows) > 0 {
			return fmt.Errorf("WB-89: W's refusal changed %s row %s", table, rows[0].Key)
		}
	}
	project, _ := wtobFxParam(c.Request, "key")
	deleted := 0
	for _, table := range slices.Sorted(maps.Keys(b.Tables)) {
		for _, row := range b.Tables[table] {
			switch {
			case !slices.Contains(wtobWB89Tables, table):
				return fmt.Errorf("WB-89: B's removal changed %s row %s, beyond the project's setting and its cursor", table, row.Key)
			case c.B.Status == http.StatusNotFound:
				return fmt.Errorf("WB-89: B's 404 changed %s row %s", table, row.Key)
			case wtobFxText(wtobFxRowImage(row)["project"]) != project:
				return fmt.Errorf("WB-89: B's removal changed %s row %s of another project than %s", table, row.Key, project)
			case table == "legion_settings" && wtobFxOperation(row) == "deleted":
				deleted++
			case table == "legion_settings":
				return fmt.Errorf("WB-89: B's removal %s legion_settings row %s, where it deletes it", wtobFxOperation(row), row.Key)
			}
		}
	}
	if c.B.Status == http.StatusNoContent && deleted != 1 {
		return fmt.Errorf("WB-89: B's 204 deleted %d legion_settings rows, where it deletes the project's one", deleted)
	}
	for _, table := range wtobWB89Tables {
		if len(b.Tables[table]) > 0 {
			out.TakeOuts = append(out.TakeOuts, wtobFxTakeRows("WB-89", "the rows of B's removal of the project's daemon setting", table, b.Tables[table]))
		}
	}
	rule := wtobRule("WB-89")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: c.B.Status}
	wWant := map[string]any{"code": "ACTOR_KIND", "error": wtobFxActorKindText}
	bWant := any(nil)
	if c.B.Status == http.StatusNotFound {
		bWant = map[string]any{"code": "NOT_FOUND", "error": wtobWB89NoDaemonText}
	}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		switch {
		case !jsonEqualExact(left, wWant):
			return nil, nil, false, fmt.Errorf("WB-89: W's answer is %s, where the entry states %s", wtobFxShownJSON(left), wtobFxShownJSON(wWant))
		case !jsonEqualExact(right, bWant):
			return nil, nil, false, fmt.Errorf("WB-89: B's answer is %s, where the entry states %s", wtobFxShownJSON(right), wtobFxShownJSON(bWant))
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-89"})
		return nil, nil, true, nil
	}
	if c.B.Status == http.StatusNoContent {
		wtobFxEmpty204("WB-89", &rule)
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

// wtobWB89Observation takes status, caller and caller_kind out of both access lines of a removal
// WB-89 names, once B's names the body's actor.id as its caller with caller_kind session
// (api/server.go:2556-2560 at B) and W's names no session, since W refuses before
// bearerSessionActor notes one (api/server.go:1864-1868 at W).
func wtobWB89Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		name, isAccess := strings.CutPrefix(stream, "access/")
		if !isAccess {
			name, isAccess = strings.CutPrefix(stream, "access|")
		}
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if !isAccess || len(w) != 1 || len(b) != 1 {
			continue
		}
		answer, ok := identifierWToBObservationAnswer(*c, name)
		if !ok || !wtobWB89Applies(&answer) {
			continue
		}
		id := identifierWToBBodyActorID(answer.Request.Body)
		switch {
		case wtobFxText(b[0].Attrs["caller_kind"]) != "session" || wtobFxText(b[0].Attrs["caller"]) != id:
			return fmt.Errorf("WB-89: log:%s: B's line names caller_kind %q caller %q, not the session %q the body's actor names", stream,
				wtobFxText(b[0].Attrs["caller_kind"]), wtobFxText(b[0].Attrs["caller"]), id)
		case wtobFxText(w[0].Attrs["caller_kind"]) == "session":
			return fmt.Errorf("WB-89: log:%s: W's line names the session %q, which W's refusal notes none of", stream, wtobFxText(w[0].Attrs["caller"]))
		}
		for _, side := range []int{0, 1} {
			line := w[0]
			if side == 1 {
				line = b[0]
			}
			var attrs []string
			for _, attr := range []string{"caller", "caller_kind", "status"} {
				if _, has := line.Attrs[attr]; has {
					attrs = append(attrs, attr)
				}
			}
			if len(attrs) > 0 {
				out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-89", Source: "the removal's caller and status", Side: side, Stream: stream, Lines: []int{0}, Attrs: attrs})
			}
		}
	}
	return nil
}
