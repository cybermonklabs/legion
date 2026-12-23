package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestIdentifierWToBListV2Mechanisms holds the W-to-B compatibility list's machinery in the
// comparator to what each entry relies on: the registry and its stamps, path patterns, take-outs,
// marked notifications, path rules on calls and logs and before derived bindings, unused path
// rules, the version gate, the B-to-H refusal, the inventory's label, the keyed-answer table, the
// lone-CR scope rule per difference, listed key columns, the xmin a delta carries, and WB-23.
func TestIdentifierWToBListV2Mechanisms(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	answer := func(win identifierTimeWindow, method string, status int, body string, header http.Header) identifierObservedAnswer {
		h := http.Header{}
		if body != "" {
			h.Set("Content-Type", "application/json")
			h.Set("Content-Length", strconv.Itoa(len(body)))
		}
		for k, v := range header {
			h[http.CanonicalHeaderKey(k)] = v
		}
		return identifierObservedAnswer{Method: method, Status: status, Header: h, Body: []byte(body), Window: win}
	}
	delta := func(win identifierTimeWindow, head int64, calls map[string][]map[string]any, tables map[string][]r4TableRow, probes map[string]int64) *identifierRequestEffectDelta {
		if calls == nil {
			calls = map[string][]map[string]any{}
		}
		if tables == nil {
			tables = map[string][]r4TableRow{}
		}
		if probes == nil {
			probes = map[string]int64{}
		}
		return &identifierRequestEffectDelta{Tables: tables, Probes: probes, Calls: calls, Window: win, StreamHead: head}
	}
	effects := func(win identifierTimeWindow, d *identifierRequestEffectDelta) identifierObservedAnswer {
		a := answer(win, http.MethodPost, http.StatusOK, `{"ok":true}`+"\n", nil)
		a.RequestEffects = d
		return a
	}
	withRules := func(mode identifierComparisonMode, rules identifierWToBRules, loneCR ...string) identifierComparisonConfig {
		cfg := identifierComparisonConfig{Mode: mode, LoneCRValues: loneCR}
		identifierWToBApply(&cfg, rules, nil)
		return cfg
	}
	withR4Rules := func(mode identifierComparisonMode, rules identifierWToBRules, loneCR ...string) r4ComparisonConfig {
		cfg := r4ComparisonConfig{Mode: mode, LoneCRValues: loneCR}
		identifierWToBApplyR4(&cfg, identifierWToBObservationRules{Observation: rules}, nil)
		return cfg
	}
	differsAt := func(res identifierComparisonResult, prefix string) bool {
		return slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool { return strings.HasPrefix(f.Location, prefix) }) ||
			slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, prefix) })
	}
	failsWith := func(res identifierComparisonResult, text string) bool {
		return !res.Equal && slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, text) })
	}
	bound := func(res identifierComparisonResult, path, kind, source string) bool {
		return slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == path && b.Kind == kind && strings.HasPrefix(b.Source, source)
		})
	}
	// dropMember is a path rule's unwrap that permits the right object one member the left lacks,
	// with exactly the value want, and nothing else.
	dropMember := func(id, member string, want any) identifierCompatibilityRule {
		return identifierCompatibilityRule{ID: id, UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			l, lOK := left.(map[string]any)
			r, rOK := right.(map[string]any)
			if !lOK || !rOK {
				return nil, nil, false, fmt.Errorf("%s compares objects, got %T and %T", id, left, right)
			}
			v, has := r[member]
			if _, onLeft := l[member]; onLeft || !has || !jsonEqualExact(v, want) {
				return nil, nil, false, fmt.Errorf("%s permits only the right's %s as %v", id, member, want)
			}
			out := maps.Clone(r)
			delete(out, member)
			return l, out, false, nil
		}}
	}
	// exactPair is a path rule's unwrap that permits exactly left to right at its location.
	exactPair := func(id string, left, right any) identifierCompatibilityRule {
		return identifierCompatibilityRule{ID: id, UnwrapBody: func(l, r any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			if !jsonEqualExact(l, left) || !jsonEqualExact(r, right) {
				return nil, nil, false, fmt.Errorf("%s permits only %v to %v, got %v to %v", id, left, right, l, r)
			}
			return r, r, true, nil
		}}
	}

	t.Run("registry/holds-each-entry-once-in-the-list's-order", func(t *testing.T) {
		want := []string{"WB-1", "WB-2", "WB-3", "WB-4a", "WB-4b", "WB-4c", "WB-4d", "WB-5", "WB-6a", "WB-6b", "WB-6c", "WB-6d", "WB-6f", "WB-6e",
			"WB-7", "WB-8", "WB-9a", "WB-9b", "WB-9c", "WB-9d", "WB-10a", "WB-10b", "WB-10c", "WB-11a", "WB-11b", "WB-11c", "WB-11d",
			"WB-12a", "WB-12b", "WB-12c", "WB-12d", "WB-12e", "WB-13", "WB-14a", "WB-14c", "WB-15", "WB-16", "WB-17", "WB-18", "WB-19",
			"WB-20", "WB-21", "WB-23", "WB-24", "WB-25", "WB-26", "WB-27", "WB-29", "WB-30", "WB-31", "WB-32", "WB-33", "WB-34", "WB-35", "WB-36", "WB-38", "WB-39", "WB-40", "WB-41", "WB-42", "WB-43", "WB-44", "WB-45",
			"WB-48", "WB-49", "WB-50", "WB-51", "WB-52", "WB-53", "WB-54", "WB-55", "WB-56", "WB-57", "WB-58", "WB-59", "WB-60", "WB-61",
			"WB-62", "WB-63", "WB-64", "WB-65", "WB-66", "WB-67", "WB-68", "WB-69", "WB-70", "WB-71", "WB-72", "WB-73", "WB-74", "WB-75", "WB-76", "WB-77", "WB-79",
			"WB-80", "WB-81", "WB-82", "WB-83", "WB-84", "WB-85", "WB-86", "WB-87", "WB-88", "WB-89", "WB-90", "WB-91"}
		var got []string
		for _, entry := range identifierWToBList {
			got = append(got, entry.ID)
			if entry.Answer == nil || entry.Observation == nil {
				t.Errorf("%s lacks a builder", entry.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("registry holds %v, want the list's entries in its order %v", got, want)
		}
		if wToBCompatibilityListVersion != "w-to-b-compatibility-list-md@v2" {
			t.Fatalf("registry version %q, want the list's label w-to-b-compatibility-list-md@v2", wToBCompatibilityListVersion)
		}
	})

	t.Run("registry/stamps-version-and-entry-only-where-empty", func(t *testing.T) {
		rules := identifierWToBRules{
			Answer:   []identifierCompatibilityRule{{}, {ID: "WB-1", Version: "other"}},
			Paths:    []identifierWToBPathRule{{At: "$"}},
			TakeOuts: []identifierWToBTakeOut{{}, {Entry: "WB-1"}},
		}
		identifierWToBStamp("WB-10a", &rules)
		if r := rules.Answer[0]; r.ID != "WB-10a" || r.Version != wToBCompatibilityListVersion {
			t.Errorf("an unstamped rule must take the entry and the list's version, got %+v", r)
		}
		if r := rules.Answer[1]; r.ID != "WB-1" || r.Version != "other" {
			t.Errorf("a stamped rule must keep its own id and version, so the gate sees a stray version, got %+v", r)
		}
		if p := rules.Paths[0].Rule; p.ID != "WB-10a" || p.Version != wToBCompatibilityListVersion {
			t.Errorf("a path rule must be stamped as an answer rule is, got %+v", p)
		}
		if rules.TakeOuts[0].Entry != "WB-10a" || rules.TakeOuts[1].Entry != "WB-1" {
			t.Errorf("take-outs must take the entry only where they name none, got %+v", rules.TakeOuts)
		}
		cfg := identifierComparisonConfig{WToB: &identifierWToBCase{}}
		applied := identifierWToBRules{Answer: []identifierCompatibilityRule{{ID: "WB-2"}}}
		identifierWToBApply(&cfg, applied, []string{"compat rule WB-2: x"})
		if cfg.WToB != nil || len(cfg.CompatRules) != 1 || cfg.CompatRules[0].Version != wToBCompatibilityListVersion || cfg.CompatRules[0].ID != "WB-2" || len(cfg.CompatErrors) != 1 {
			t.Fatalf("applying one builder's rules must stamp the version, keep the errors and run no registry of the config's own: %+v", cfg)
		}
		if applied.Answer[0].Version != "" {
			t.Fatal("applying must leave the caller's rules unstamped")
		}
	})

	t.Run("registry/a-contradicting-replay-state-is-a-difference", func(t *testing.T) {
		_, errs := identifierWToBRulesFor(identifierWToBCase{Mode: compareWToB, CaseID: "mech/replay", Request: identifierWToBRequest{Method: http.MethodGet, Replay: wtobReplayLostAnswer}})
		if !slices.ContainsFunc(errs, func(e string) bool {
			return strings.HasPrefix(e, "compat list keyed-answer table: a lost-answer repeat")
		}) {
			t.Fatalf("a lost-answer repeat naming no key origin must be the registry's error, got %v", errs)
		}
	})

	t.Run("path-matching", func(t *testing.T) {
		for _, c := range []struct {
			pattern, path string
			want          bool
		}{
			{"$.needs", "$.needs", true},
			{"$.needs", "$.need", false},
			{"$.items[*].needs", "$.items[3].needs", true},
			{"$.items[*].needs", "$.items.needs", false},
			{"$.items[*].needs", "$.items[3][4].needs", false},
			{"table:request_keys[*].after.headers", "table:request_keys[idempotency_key=k,login=ada].after.headers", true},
			{"table:request_keys[*].after.headers", "table:request_keys[idempotency_key=k].after.headers.Vary", false},
			{"table:request_keys[*].headers", "table:request_keys[idempotency_key=k].after.headers", false},
			{"table:t[*].c", "table:t[k=[a b]].c", true},
			{"table:t[id=1].c", "table:t[id=2].c", false},
			{"effect:nats-calls[*].headers", "effect:nats-calls[2].headers", true},
			{"effect:nats-calls[*].headers", "effect:listener-calls[2].headers", false},
			{"log:expiry[*].msg", "log:expiry[0].msg", true},
			{"table:events[*].payload", "table:events[id=1].after.payload", false},
		} {
			if got := identifierPathMatches(c.pattern, c.path); got != c.want {
				t.Errorf("identifierPathMatches(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
			}
		}
	})

	t.Run("cut-member", func(t *testing.T) {
		for _, c := range []struct {
			raw, path, want, value string
		}{
			{`{"a":1,"write_recipients":{"x":[1]}}` + "\n", "$.write_recipients", `{"a":1}` + "\n", `{"x":[1]}`},
			{`{"needs":[],"key":"K"}`, "$.needs", `{"key":"K"}`, `[]`},
			{`{"needs":[]}`, "$.needs", `{}`, `[]`},
			{`{"issue":{"key":"K","needs":[]},"x":1}`, "$.issue.needs", `{"issue":{"key":"K"},"x":1}`, `[]`},
			{`{"items":[{"needs":[]},{"key":"K","needs":["a"]}]}`, "$.items[1].needs", `{"items":[{"needs":[]},{"key":"K"}]}`, `["a"]`},
			{`{ "a" : 1 , "b" : "x" }`, "$.b", `{ "a" : 1  }`, `"x"`},
		} {
			cut, value, err := identifierCutMember([]byte(c.raw), c.path)
			if err != nil || string(cut) != c.want || string(value) != c.value {
				t.Errorf("cut %s of %s = %q, %q, %v; want %q, %q", c.path, c.raw, cut, value, err, c.want, c.value)
			}
		}
		for _, c := range []struct{ raw, path string }{
			{`{"a":1}`, "$.b"},
			{`{"a":1}`, "$"},
			{`{"items":[{"a":1}]}`, "$.items[0]"},
			{`[1,2]`, "$.a"},
			{`{"a":1,"a":2}`, "$.a"},
		} {
			if _, _, err := identifierCutMember([]byte(c.raw), c.path); err == nil {
				t.Errorf("cut %s of %s must fail", c.path, c.raw)
			}
		}
	})

	scopeRefusal := func(win identifierTimeWindow, method string) identifierObservedAnswer {
		return answer(win, method, http.StatusForbidden, `{"code":"OAUTH_SCOPE_REQUIRED","error":"`+identifierWToBScopeRefusalText+`"}`+"\n",
			http.Header{"Www-Authenticate": {`Bearer error="insufficient_scope", scope="person"`}})
	}
	routerNotFound := func(win identifierTimeWindow, method, path, code, version string) identifierObservedAnswer {
		decoded := strings.ReplaceAll(path, "%0D", "\r")
		body, _ := json.Marshal(map[string]string{"code": code, "error": "no route for " + method + " " + decoded, "hint": "GET /api/" + version + " lists every route"})
		a := answer(win, method, http.StatusNotFound, string(body)+"\n", nil)
		a.Sent = &identifierSentRequest{Method: method, Path: path}
		return a
	}

	t.Run("witnesses", func(t *testing.T) {
		for _, c := range []struct {
			name string
			a    identifierObservedAnswer
			want bool
		}{
			{"v1-router-404", routerNotFound(lWin, http.MethodPost, "/api/v1/artifacts/d1/restores", "NOT_FOUND", "v1"), true},
			{"v2-router-404", routerNotFound(lWin, http.MethodPost, "/api/v2/artifacts/d1/restores", "NO_ROUTE", "v2"), true},
			{"head-router-404", routerNotFound(lWin, http.MethodHead, "/api/v1/agents/states", "NOT_FOUND", "v1"), true},
			{"decoded-path", routerNotFound(lWin, http.MethodPost, "/api/v1/artifacts/d%0D1/restores", "NOT_FOUND", "v1"), true},
			{"v2-path-with-v1-code", routerNotFound(lWin, http.MethodPost, "/api/v2/artifacts/d1/restores", "NOT_FOUND", "v2"), false},
			{"another-method-named", func() identifierObservedAnswer {
				a := routerNotFound(lWin, http.MethodPost, "/api/v1/artifacts/d1/restores", "NOT_FOUND", "v1")
				a.Method, a.Sent.Method = http.MethodPut, http.MethodPut
				return a
			}(), false},
			{"no-sent-request", func() identifierObservedAnswer {
				a := routerNotFound(lWin, http.MethodPost, "/api/v1/artifacts/d1/restores", "NOT_FOUND", "v1")
				a.Sent = nil
				return a
			}(), false},
			{"extra-member", func() identifierObservedAnswer {
				a := routerNotFound(lWin, http.MethodPost, "/api/v1/artifacts/d1/restores", "NOT_FOUND", "v1")
				a.Body = []byte(strings.Replace(string(a.Body), `{`, `{"x":1,`, 1))
				return a
			}(), false},
		} {
			if got := identifierWToBRouterNotFound(c.a); got != c.want {
				t.Errorf("router 404 %s = %v, want %v", c.name, got, c.want)
			}
		}
		if !identifierWToBScopeRefusal(scopeRefusal(lWin, http.MethodPatch)) {
			t.Error("the scope gate's refusal must be its witness")
		}
		noChallenge := scopeRefusal(lWin, http.MethodPatch)
		noChallenge.Header.Del("Www-Authenticate")
		otherText := answer(lWin, http.MethodPatch, http.StatusForbidden, `{"code":"OAUTH_SCOPE_REQUIRED","error":"another text"}`+"\n",
			http.Header{"Www-Authenticate": {`Bearer error="insufficient_scope", scope="person"`}})
		otherStatus := scopeRefusal(lWin, http.MethodPatch)
		otherStatus.Status = http.StatusUnauthorized
		for name, a := range map[string]identifierObservedAnswer{"no-challenge": noChallenge, "other-text": otherText, "other-status": otherStatus} {
			if identifierWToBScopeRefusal(a) {
				t.Errorf("%s must be no witness of the scope gate", name)
			}
		}
		stateRefusal := func(state, text string) identifierObservedAnswer {
			a := answer(lWin, http.MethodPut, http.StatusForbidden, `{"code":"OAUTH_SCOPE_REQUIRED","error":"`+text+`"}`+"\n",
				http.Header{"Www-Authenticate": {`Bearer error="insufficient_scope", scope="person"`}})
			a.Sent = &identifierSentRequest{Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/state", Body: []byte(`{"actor":{"kind":"session","id":"ses-a"},"state":"` + state + `"}`)}
			return a
		}
		const stateText = "this request's credential does not hold the person scope, which state "
		if !identifierWToBScopeRefusal(stateRefusal("accepted", stateText+"accepted requires")) {
			t.Error("the v2 comment state route's refusal naming the body's state must be the scope gate's witness")
		}
		for name, a := range map[string]identifierObservedAnswer{
			"route-wide-text-on-the-state-route": stateRefusal("accepted", identifierWToBScopeRefusalText),
			"another-state-than-the-body-names":  stateRefusal("accepted", stateText+"open requires"),
		} {
			if identifierWToBScopeRefusal(a) {
				t.Errorf("%s must be no witness of the scope gate", name)
			}
		}
	})

	t.Run("keyed-answer-table", func(t *testing.T) {
		const actorBody = `{"actor":{"kind":"session","id":"ses-a"}}`
		object := func(win identifierTimeWindow) identifierObservedAnswer {
			return answer(win, http.MethodPost, http.StatusOK, `{"id":"d1"}`+"\n", nil)
		}
		noContent := func(win identifierTimeWindow) identifierObservedAnswer {
			return answer(win, http.MethodDelete, http.StatusNoContent, "", nil)
		}
		envelope := answer(rWin, http.MethodDelete, http.StatusOK, `{"value":null,"write_recipients":{"known":true,"items":[],"event_ids":[]}}`+"\n", nil)
		refusal := func(win identifierTimeWindow, status int, code string) identifierObservedAnswer {
			return answer(win, http.MethodPost, status, `{"code":"`+code+`","error":"refused"}`+"\n", nil)
		}
		ownRemoval := identifierWToBRequest{Method: http.MethodDelete, Pattern: "/api/v1/issues/{key}/subscribers/{session_id}",
			Path: "/api/v1/issues/K-1/subscribers/ses-a", Credential: credSharedAgent, ProvedSession: "ses-minted", Body: []byte(actorBody)}
		withRequest := func(r identifierWToBRequest, edit func(*identifierWToBRequest)) identifierWToBRequest {
			edit(&r)
			return r
		}
		rename := identifierWToBRequest{Method: http.MethodPatch, Pattern: "/api/v1/artifacts/{id}", Path: "/api/v1/artifacts/d1", Credential: credSharedAgent}
		restore := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/restores", Path: "/api/v1/artifacts/d1/restores",
			Credential: credSharedAgent, Body: []byte(actorBody)}
		restoreW := routerNotFound(lWin, http.MethodPost, "/api/v1/artifacts/d1/restores", "NOT_FOUND", "v1")
		docDelete := identifierWToBRequest{Method: http.MethodDelete, Pattern: "/api/v1/artifacts/{id}", Path: "/api/v1/artifacts/d1", Credential: credSharedAgent}
		big := `{"blob":"` + strings.Repeat("x", identifierKeyedAnswerKept) + `"}` + "\n"
		for _, c := range []struct {
			name      string
			request   identifierWToBRequest
			w, b      identifierObservedAnswer
			shape     identifierWToBShape
			origin    identifierWToBReplay
			errorText string
		}{
			{name: "a-read-is-in-no-row", request: identifierWToBRequest{Method: http.MethodGet}, w: object(lWin), b: object(rWin), shape: wtobShapeNone},
			{name: "an-unkeyed-object-write", request: identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}"}, w: object(lWin), b: object(rWin), shape: wtobShapeObject},
			{name: "a-fresh-keyed-object-write", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k"}, w: object(lWin), b: object(rWin), shape: wtobShapeObject, origin: wtobReplayFresh},
			{name: "a-204-with-the-preference", request: identifierWToBRequest{Method: http.MethodDelete, Prefer: true}, w: noContent(lWin), b: envelope, shape: wtobShapeEmptyOrArray},
			{name: "a-bare-array", request: identifierWToBRequest{Method: http.MethodPost}, w: answer(lWin, http.MethodPost, http.StatusOK, "[1]\n", nil), b: answer(rWin, http.MethodPost, http.StatusOK, "[1]\n", nil), shape: wtobShapeEmptyOrArray},
			{name: "a-refusal-both-builds-give", request: identifierWToBRequest{Method: http.MethodDelete}, w: refusal(lWin, http.StatusConflict, "NOT_REMOVABLE"), b: refusal(rWin, http.StatusConflict, "NOT_REMOVABLE"), shape: wtobShapeRefusal},
			{name: "b-refusing-a-write-w-handled", request: identifierWToBRequest{Method: http.MethodDelete}, w: noContent(lWin), b: refusal(rWin, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"), shape: wtobShapeRefusal},
			{name: "a-recovered-b-created-repeat", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k", Replay: wtobReplayRecovered, KeyOrigin: wtobReplayBCreated}, w: object(lWin), b: object(rWin), shape: wtobShapeRecovered, origin: wtobReplayBCreated},
			{name: "a-resumed-status-change", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k", Replay: wtobReplayResumed, KeyOrigin: wtobReplayBCreated}, w: object(lWin), b: object(rWin), shape: wtobShapeLostOrResumed, origin: wtobReplayBCreated},
			{name: "a-lost-answer-naming-no-key-origin", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k", Replay: wtobReplayLostAnswer}, w: object(lWin), b: object(rWin), shape: wtobShapeLostOrResumed, origin: wtobReplayFresh, errorText: "lost-answer repeat"},
			{name: "a-w-created-replay", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k", Replay: wtobReplayWCreated, KeyOrigin: wtobReplayWCreated}, w: object(lWin), b: object(rWin), shape: wtobShapeObject, origin: wtobReplayWCreated},
			{name: "contradicting-key-origins", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k", Replay: wtobReplayBCreated, KeyOrigin: wtobReplayWCreated}, w: object(lWin), b: object(rWin), shape: wtobShapeObject, origin: wtobReplayWCreated, errorText: "contradicts"},
			{name: "a-fresh-answer-past-the-kept-limit", request: identifierWToBRequest{Method: http.MethodPost, IdempotencyKey: "k"}, w: object(lWin), b: answer(rWin, http.MethodPost, http.StatusOK, big, nil), shape: wtobShapeGap, origin: wtobReplayFresh},

			{name: "row-1/an-agent's-own-removal", request: ownRemoval, w: scopeRefusal(lWin, http.MethodDelete), b: noContent(rWin), shape: wtobShapeRefusedWrite},
			{name: "row-1/an-own-removal-without-a-session-actor-is-another's", request: withRequest(ownRemoval, func(r *identifierWToBRequest) { r.Body = nil }),
				w: scopeRefusal(lWin, http.MethodDelete), b: noContent(rWin), shape: wtobShapeGap},
			{name: "row-1/its-cr-form-b-refuses-under-the-preference", request: withRequest(ownRemoval, func(r *identifierWToBRequest) {
				r.Path, r.Prefer = "/api/v1/issues/K-1/subscribers/ses-a%0D", true
			}), w: scopeRefusal(lWin, http.MethodDelete), b: refusal(rWin, http.StatusNotFound, "SUBSCRIBER_NOT_FOUND"), shape: wtobShapeRefusedWrite},
			{name: "row-2/the-own-removal-with-the-preference", request: withRequest(ownRemoval, func(r *identifierWToBRequest) { r.Prefer = true }),
				w: scopeRefusal(lWin, http.MethodDelete), b: envelope, shape: wtobShapeGap},
			{name: "another-session's-removal-is-a-refusal", request: withRequest(ownRemoval, func(r *identifierWToBRequest) {
				r.Path = "/api/v1/issues/K-1/subscribers/ses-b"
			}), w: scopeRefusal(lWin, http.MethodDelete), b: refusal(rWin, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"), shape: wtobShapeRefusal},
			{name: "row-1/a-rename-under-the-preference", request: withRequest(rename, func(r *identifierWToBRequest) { r.Prefer = true }),
				w: scopeRefusal(lWin, http.MethodPatch), b: object(rWin), shape: wtobShapeRefusedWrite},
			{name: "row-1/a-session-actor's-restore", request: restore, w: restoreW, b: object(rWin), shape: wtobShapeRefusedWrite},
			{name: "row-1/a-person-token's-restore", request: withRequest(restore, func(r *identifierWToBRequest) { r.Credential, r.Body = credPersonalPerson, []byte(`{}`) }),
				w: restoreW, b: object(rWin), shape: wtobShapeRefusedWrite},
			{name: "a-restore-whose-body-names-no-session-is-in-no-row", request: withRequest(restore, func(r *identifierWToBRequest) { r.Body = []byte(`{"actor":{"kind":"user","id":"ada"}}`) }),
				w: restoreW, b: refusal(rWin, http.StatusBadRequest, "ACTOR_KIND"), shape: wtobShapeRefusal},
			{name: "an-unauthenticated-restore-is-in-no-row", request: withRequest(restore, func(r *identifierWToBRequest) { r.Credential = credUnauthenticated }),
				w: restoreW, b: refusal(rWin, http.StatusUnauthorized, "UNAUTHENTICATED"), shape: wtobShapeRefusal},
			{name: "a-restore-recording-no-credential", request: withRequest(restore, func(r *identifierWToBRequest) { r.Credential = "" }),
				w: restoreW, b: object(rWin), shape: wtobShapeGap, errorText: `case "mech/keyed": the request records no credential`},
			{name: "row-3/a-keyed-actor-kind-object-write-wins-over-row-1", request: withRequest(rename, func(r *identifierWToBRequest) { r.IdempotencyKey = "k" }),
				w: scopeRefusal(lWin, http.MethodPatch), b: refusal(rWin, http.StatusBadRequest, "ACTOR_KIND"), shape: wtobShapeGap, origin: wtobReplayFresh},
			{name: "row-1/a-keyed-actor-kind-restore", request: withRequest(restore, func(r *identifierWToBRequest) { r.IdempotencyKey = "k" }),
				w: restoreW, b: refusal(rWin, http.StatusBadRequest, "ACTOR_KIND"), shape: wtobShapeRefusedWrite, origin: wtobReplayFresh},
			{name: "row-1/the-same-actor-kind-restore-unkeyed", request: restore, w: restoreW, b: refusal(rWin, http.StatusBadRequest, "ACTOR_KIND"), shape: wtobShapeRefusedWrite},
			{name: "the-keyed-delete-both-gates-refuse-is-a-refusal", request: withRequest(docDelete, func(r *identifierWToBRequest) { r.IdempotencyKey = "k" }),
				w: scopeRefusal(lWin, http.MethodDelete), b: scopeRefusal(rWin, http.MethodDelete), shape: wtobShapeRefusal, origin: wtobReplayFresh},
			{name: "b's-204-to-a-delete-w's-gate-refused-is-in-no-row", request: docDelete, w: scopeRefusal(lWin, http.MethodDelete), b: noContent(rWin), shape: wtobShapeGap},
			{name: "row-3-leaves-wb-12b's-keyed-actor-kind-to-row-1", request: withRequest(ownRemoval, func(r *identifierWToBRequest) { r.IdempotencyKey = "k" }),
				w: scopeRefusal(lWin, http.MethodDelete), b: refusal(rWin, http.StatusBadRequest, "ACTOR_KIND"), shape: wtobShapeRefusedWrite, origin: wtobReplayFresh},
			{name: "row-1-needs-no-key-or-a-fresh-one", request: withRequest(rename, func(r *identifierWToBRequest) { r.IdempotencyKey, r.Replay = "k", wtobReplayBCreated }),
				w: scopeRefusal(lWin, http.MethodPatch), b: object(rWin), shape: wtobShapeGap, origin: wtobReplayBCreated},
			{name: "a-refusal-both-builds-give-on-the-document-delete-route", request: docDelete,
				w: refusal(lWin, http.StatusNotFound, "NOT_FOUND"), b: refusal(rWin, http.StatusNotFound, "NOT_FOUND"), shape: wtobShapeRefusal},
			{name: "the-scope-refusal-both-builds-give", request: rename, w: scopeRefusal(lWin, http.MethodPatch), b: scopeRefusal(rWin, http.MethodPatch), shape: wtobShapeRefusal},
			{name: "w's-gate-on-another-route-is-a-gap", request: identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Credential: credSharedAgent},
				w: scopeRefusal(lWin, http.MethodPost), b: object(rWin), shape: wtobShapeGap},
		} {
			t.Run(c.name, func(t *testing.T) {
				cs := identifierWToBCase{CaseID: "mech/keyed", W: c.w, B: c.b, Request: c.request}
				err := identifierWToBClassify(&cs)
				if cs.Shape != c.shape || cs.Origin != c.origin || cs.Preference != c.request.Prefer {
					t.Errorf("shape=%v origin=%v preference=%v, want %v %v %v", cs.Shape, cs.Origin, cs.Preference, c.shape, c.origin, c.request.Prefer)
				}
				switch {
				case c.errorText == "" && err != nil:
					t.Errorf("unexpected classifier error: %v", err)
				case c.errorText != "" && (err == nil || !strings.Contains(err.Error(), c.errorText)):
					t.Errorf("classifier error %v, want one naming %q", err, c.errorText)
				}
			})
		}
	})

	listenerRead := func(host, subject string) map[string]any {
		query := "subject=" + subject
		return identifierProbeCall(http.MethodGet, "/v1/interests/", http.StatusOK, &identifierCapturedRequest{
			Host: host, EscapedPath: "/v1/interests/", RawQuery: query, RequestURI: "/v1/interests/?" + query,
			Query: map[string]any{"subject": []any{subject}}, Header: map[string]any{},
		})
	}

	t.Run("take-outs/answer-effects", func(t *testing.T) {
		row := func(key string, after map[string]any) r4TableRow {
			return r4TableRow{Key: key, Columns: map[string]any{"operation": "added", "after": after}}
		}
		w := effects(lWin, delta(lWin, 0, map[string][]map[string]any{"listener": {}},
			map[string][]r4TableRow{"search_term_queue": {}}, map[string]int64{"listener_requests": 0}))
		b := effects(rWin, delta(rWin, 0, map[string][]map[string]any{"listener": {listenerRead("127.0.0.1:2002", "notifications.dispatch.issue.K-1.issue.created")}},
			map[string][]r4TableRow{
				"search_term_queue":  {row("id=9", map[string]any{"id": json.Number("9"), "term": "x"})},
				"artifact_deletions": {row("artifact_id=d1", map[string]any{"artifact_id": "d1"})},
			}, map[string]int64{"listener_requests": 1}))
		all := []identifierWToBTakeOut{
			{Entry: "WB-14c", Source: "queued term", Side: 1, Table: "search_term_queue", Rows: []string{"id=9"}},
			{Entry: "WB-14c", Source: "deletion mark", Side: 1, Table: "artifact_deletions", WholeTable: true},
			{Entry: "WB-1", Source: "interests read", Side: 1, Log: "listener", Calls: []int{0}, Probes: map[string]int64{"listener_requests": 1}},
		}
		compare := func(takeOuts []identifierWToBTakeOut) identifierComparisonResult {
			return compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToB, identifierWToBRules{TakeOuts: takeOuts}))
		}
		res := compare(all)
		if !res.Equal {
			t.Fatalf("B's own rows, table, call and count, each taken out, must leave the sides equal: %v", res.Differences)
		}
		for _, want := range [][2]string{
			{"table:search_term_queue(right)[id=9]", "WB-14c:queued term"},
			{"table:artifact_deletions(right)", "WB-14c:deletion mark"},
			{"effect:listener-calls(right)[0]", "WB-1:interests read"},
			{"effect:listener_requests(right)", "WB-1:interests read -1"},
		} {
			if !bound(res, want[0], "compat", want[1]) {
				t.Errorf("missing take-out binding %s %s: %v", want[0], want[1], res.Bindings)
			}
		}
		for i := range all {
			if res := compare(slices.Delete(slices.Clone(all), i, i+1)); res.Equal {
				t.Errorf("without take-out %+v the sides must differ", all[i])
			}
		}
		for _, c := range []struct {
			name string
			edit func([]identifierWToBTakeOut) []identifierWToBTakeOut
			text string
		}{
			{"a-row-b-has-not", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[0].Rows = []string{"id=8"}; return o }, "right table search_term_queue holds no row id=8"},
			{"a-row-taken-twice", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { return append(o, o[0]) }, "row id=9 is taken twice"},
			{"a-table-of-the-other-side", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[1].Side = 0; return o }, "left holds no table artifact_deletions"},
			{"rows-and-the-whole-table", func(o []identifierWToBTakeOut) []identifierWToBTakeOut {
				o[1].Rows = []string{"artifact_id=d1"}
				return o
			}, "names rows of table artifact_deletions and the whole table"},
			{"a-call-b-did-not-make", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[2].Calls = []int{1}; return o }, "right listener call 1 is outside its log of 1"},
			{"a-count-below-zero", func(o []identifierWToBTakeOut) []identifierWToBTakeOut {
				o[2].Probes = map[string]int64{"listener_requests": 2}
				return o
			}, "right counter listener_requests of 1 cannot lose 2"},
			{"a-counter-b-has-not", func(o []identifierWToBTakeOut) []identifierWToBTakeOut {
				o[2].Probes = map[string]int64{"nats_stream_head": 1}
				return o
			}, "right holds no counter nats_stream_head"},
			{"a-log-without-calls", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[2].Calls = nil; return o }, "names call log listener and no call"},
			{"log-lines-of-an-answer", func(o []identifierWToBTakeOut) []identifierWToBTakeOut {
				return append(o, identifierWToBTakeOut{Entry: "WB-21", Side: 1, Stream: "loop", Lines: []int{0}})
			}, "log lines belong to an R4 observation"},
			{"a-third-side", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[0].Side = 2; return o }, "side 2 is neither 0 (left) nor 1 (right)"},
		} {
			t.Run(c.name, func(t *testing.T) {
				if res := compare(c.edit(slices.Clone(all))); !failsWith(res, c.text) {
					t.Fatalf("must fail naming %q: %v", c.text, res.Differences)
				}
			})
		}
	})

	t.Run("take-outs/r4-observation", func(t *testing.T) {
		line := func(msg string) r4LogEntry { return r4LogEntry{Attrs: map[string]any{"msg": msg}, Window: lWin} }
		w := r4Observation{Role: "W", Window: lWin,
			Tables: map[string][]r4TableRow{"own_process_changes": {}},
			Logs:   map[string][]r4LogEntry{"loop": {line("a"), line("b")}},
			Probes: map[string]int64{"listener_session_reads": 0},
		}
		b := r4Observation{Role: "B", Window: rWin,
			Tables: map[string][]r4TableRow{
				"own_process_changes": {{Key: "id=1", Columns: map[string]any{"id": json.Number("1"), "text": "released"}}},
				"text_tree_builds":    {{Key: "build_commit=c", Columns: map[string]any{"build_commit": "c"}}},
			},
			Logs:   map[string][]r4LogEntry{"loop": {line("a"), line("b"), line("sweep")}},
			Probes: map[string]int64{"listener_session_reads": 1},
		}
		all := []identifierWToBTakeOut{
			{Entry: "WB-20", Source: "duty hold", Side: 1, Table: "own_process_changes", Rows: []string{"id=1"}},
			{Entry: "WB-18", Source: "build table", Side: 1, Table: "text_tree_builds", WholeTable: true},
			{Entry: "WB-21", Source: "sweep line", Side: 1, Stream: "loop", Lines: []int{2}},
			{Entry: "WB-9c", Source: "session read", Side: 1, Probes: map[string]int64{"listener_session_reads": 1}},
		}
		compare := func(takeOuts []identifierWToBTakeOut) identifierComparisonResult {
			return compareR4WToB(w, b, withR4Rules(compareWToB, identifierWToBRules{TakeOuts: takeOuts}))
		}
		if res := compare(all); !res.Equal || !bound(res, "log:loop(right)[2]", "compat", "WB-21:sweep line") {
			t.Fatalf("B's own row, table, line and count, each taken out, must leave the observations equal: %v %v", res.Differences, res.Bindings)
		}
		for i := range all {
			if res := compare(slices.Delete(slices.Clone(all), i, i+1)); res.Equal {
				t.Errorf("without take-out %+v the observations must differ", all[i])
			}
		}
		if res := compare(all[:3]); !failsWith(res, "effect:listener_session_reads mismatch") {
			t.Errorf("a count left on B must stay a difference: %v", res.Differences)
		}
		if res := compare(append(slices.Clone(all[:2]), all[3])); !failsWith(res, "log:loop line count mismatch: left=2 right=3") {
			t.Errorf("a line left on B must fail the stream's count: %v", res.Differences)
		}
		for _, c := range []struct {
			name string
			edit func([]identifierWToBTakeOut) []identifierWToBTakeOut
			text string
		}{
			{"a-line-taken-twice", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { return append(o, o[2]) }, "right log loop line 2 is taken twice"},
			{"a-line-b-has-not", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[2].Lines = []int{3}; return o }, "right log loop line 3 is outside its stream of 3"},
			{"a-stream-b-has-not", func(o []identifierWToBTakeOut) []identifierWToBTakeOut { o[2].Stream = "expiry"; return o }, "right holds no log stream expiry"},
			{"calls-of-an-observation", func(o []identifierWToBTakeOut) []identifierWToBTakeOut {
				return append(o, identifierWToBTakeOut{Entry: "WB-1", Side: 1, Log: "listener", Calls: []int{0}})
			}, "calls belong to an answer's effects"},
		} {
			t.Run(c.name, func(t *testing.T) {
				if res := compare(c.edit(slices.Clone(all))); !failsWith(res, c.text) {
					t.Fatalf("must fail naming %q: %v", c.text, res.Differences)
				}
			})
		}
	})

	t.Run("take-outs/r4-log-attributes", func(t *testing.T) {
		entry := func(attrs ...string) r4LogEntry {
			out := r4LogEntry{Attrs: map[string]any{"msg": "failed", "error": "e"}, Window: lWin}
			for i := 0; i+1 < len(attrs); i += 2 {
				out.Attrs[attrs[i]] = attrs[i+1]
			}
			return out
		}
		w := r4Observation{Role: "W", Window: lWin, Logs: map[string][]r4LogEntry{"loop": {entry()}}}
		b := r4Observation{Role: "B", Window: rWin, Logs: map[string][]r4LogEntry{"loop": {entry("c", "1", "d", "2")}}}
		attrs := identifierWToBTakeOut{Entry: "WB-21", Source: "costs", Side: 1, Stream: "loop", Lines: []int{0}, Attrs: []string{"c", "d"}}
		compare := func(takeOuts ...identifierWToBTakeOut) identifierComparisonResult {
			return compareR4WToB(w, b, withR4Rules(compareWToB, identifierWToBRules{TakeOuts: takeOuts}))
		}
		if res := compare(attrs); !res.Equal || !bound(res, "log:loop(right)[0].c", "compat", "WB-21:costs") || !bound(res, "log:loop(right)[0].d", "compat", "WB-21:costs") {
			t.Fatalf("B's own attributes, taken out, must leave the line equal: %v %v", res.Differences, res.Bindings)
		}
		if _, kept := b.Logs["loop"][0].Attrs["c"]; !kept {
			t.Fatal("a take-out must not change the observation it compares")
		}
		one := attrs
		one.Attrs = []string{"c"}
		if res := compare(one); !failsWith(res, "log:loop[0].d presence mismatch") {
			t.Errorf("an attribute left on B must stay a difference: %v", res.Differences)
		}
		whole := identifierWToBTakeOut{Entry: "WB-21", Source: "line", Side: 1, Stream: "loop", Lines: []int{0}}
		for _, c := range []struct {
			name     string
			takeOuts []identifierWToBTakeOut
			text     string
		}{
			{"an-attribute-b-has-not", []identifierWToBTakeOut{{Entry: "WB-21", Side: 1, Stream: "loop", Lines: []int{0}, Attrs: []string{"e"}}}, "right log loop line 0 holds no attribute e"},
			{"an-attribute-taken-twice", []identifierWToBTakeOut{attrs, one}, "right log loop line 0 attribute c is taken twice"},
			{"a-line-taken-whole-and-by-attributes", []identifierWToBTakeOut{attrs, whole}, "right log loop line 0 is taken whole and by attributes"},
			{"attributes-of-no-line", []identifierWToBTakeOut{{Entry: "WB-21", Side: 1, Stream: "loop", Attrs: []string{"c"}}}, "names log attributes and no line"},
		} {
			t.Run(c.name, func(t *testing.T) {
				if res := compare(c.takeOuts...); !failsWith(res, c.text) {
					t.Fatalf("must fail naming %q: %v", c.text, res.Differences)
				}
			})
		}
	})

	const keyOnly, projectKeyed = "notifications.dispatch.issue.K-1.issue.created", "notifications.dispatch.issue.P.K-1.issue.created"
	note := func(seq int64, subject string, headers map[string]any) map[string]any {
		if headers == nil {
			headers = map[string]any{}
		}
		return map[string]any{
			"stream": "S", "sequence": json.Number(strconv.FormatInt(seq, 10)), "subject": subject, "headers": headers,
			"data": identifierEffectPayload([]byte(`{"event_id":"dispatch-1","k":"v"}`)),
		}
	}

	t.Run("marked-notifications-keep-the-stream-range-and-places", func(t *testing.T) {
		w := effects(lWin, delta(lWin, 10, map[string][]map[string]any{"nats": {note(11, keyOnly, nil)}}, nil, nil))
		b := effects(rWin, delta(rWin, 40, map[string][]map[string]any{"nats": {note(41, projectKeyed, nil), note(42, keyOnly, nil)}}, nil, nil))
		copyOut := identifierWToBRules{TakeOuts: []identifierWToBTakeOut{{Entry: "WB-10a", Source: "project-keyed copy", Side: 1, Log: "nats", Calls: []int{0}}}}
		res := compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToB, copyOut))
		if !res.Equal || !bound(res, "effect:nats-calls(right)[0]", "compat", "WB-10a:project-keyed copy") {
			t.Fatalf("B's project-keyed copy, marked, must stay in its stream range, pair with no call, and leave the outbox notification its own place: %v %v", res.Differences, res.Bindings)
		}
		if res := compareIdentifierAnswersUnrecorded(w, b, identifierComparisonConfig{Mode: compareWToB}); res.Equal {
			t.Fatal("B's copy with no take-out must stay a difference")
		}
		removed := effects(rWin, delta(rWin, 40, map[string][]map[string]any{"nats": {note(42, keyOnly, nil)}}, nil, map[string]int64{"nats_stream_head": 2}))
		if res := compareIdentifierAnswersUnrecorded(w, removed, identifierComparisonConfig{Mode: compareWToB}); !failsWith(res, "holds no notification") {
			t.Fatalf("a copy removed from the log rather than marked leaves its sequence held by none, so the side has no order: %v", res.Differences)
		}
	})

	t.Run("path-rules-reach-calls-and-logs", func(t *testing.T) {
		w := effects(lWin, delta(lWin, 10, map[string][]map[string]any{"nats": {note(11, keyOnly, nil)}}, nil, nil))
		b := effects(rWin, delta(rWin, 40, map[string][]map[string]any{"nats": {note(41, keyOnly, map[string]any{"Nats-Expected-Stream": []any{"ENVOY_NOTIFICATIONS"}})}}, nil, nil))
		header := identifierCompatibilityRule{ID: "WB-13", UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			if _, onLeft := l["Nats-Expected-Stream"]; onLeft || !jsonEqualExact(r["Nats-Expected-Stream"], []any{"ENVOY_NOTIFICATIONS"}) {
				return nil, nil, false, fmt.Errorf("WB-13 permits only B's stream header")
			}
			out := maps.Clone(r)
			delete(out, "Nats-Expected-Stream")
			return l, out, false, nil
		}}
		calls := func(at string) identifierComparisonResult {
			return compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToB, identifierWToBRules{Paths: []identifierWToBPathRule{{At: at, Rule: header}}}))
		}
		if res := calls("effect:nats-calls[*].headers"); !res.Equal {
			t.Fatalf("a path rule at a call member must apply: %v", res.Differences)
		}
		if res := calls("effect:listener-calls[*].headers"); !failsWith(res, "was not exercised") || !differsAt(res, "effect:nats-calls[0].headers") {
			t.Fatalf("a path rule of another log must neither apply nor pass unused: %v", res.Differences)
		}
		if res := compareIdentifierAnswersUnrecorded(w, b, identifierComparisonConfig{Mode: compareWToB}); res.Equal {
			t.Fatal("the header with no rule must stay a difference")
		}

		wLog := r4Observation{Role: "W", Window: lWin, Logs: map[string][]r4LogEntry{"expiry": {{Attrs: map[string]any{"msg": "old text"}}}}}
		bLog := r4Observation{Role: "B", Window: rWin, Logs: map[string][]r4LogEntry{"expiry": {{Attrs: map[string]any{"msg": "new text"}}}}}
		logs := func(rule identifierCompatibilityRule) identifierComparisonResult {
			return compareR4WToB(wLog, bLog, withR4Rules(compareWToB, identifierWToBRules{Paths: []identifierWToBPathRule{{At: "log:expiry[*].msg", Rule: rule}}}))
		}
		if res := logs(exactPair("WB-21", "old text", "new text")); !res.Equal {
			t.Fatalf("a path rule at a log attribute must apply: %v", res.Differences)
		}
		if res := logs(exactPair("WB-21", "old text", "other text")); res.Equal {
			t.Fatal("a log path rule permitting another text must fail")
		}
		if res := compareR4WToB(wLog, bLog, r4ComparisonConfig{Mode: compareWToB}); res.Equal {
			t.Fatal("the reworded line with no rule must stay a difference")
		}

		// A rule that fails is a difference and applies nothing, binding included, and the comparison
		// goes on over the values as they were: the rules after it at the same location still run, and
		// every other member still compares.
		const stream = "effect:nats-calls[0].headers.Nats-Expected-Stream"
		failing := header
		failing.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: stream, Kind: "compat", Source: "WB-13"})
			return header.UnwrapBody(left, right, cfg, res)
		}
		wPlanted := effects(lWin, delta(lWin, 10, map[string][]map[string]any{"nats": {note(11, keyOnly, map[string]any{"X-Planted": []any{"a"}})}}, nil, nil))
		bPlanted := effects(rWin, delta(rWin, 40, map[string][]map[string]any{"nats": {note(41, keyOnly, map[string]any{
			"Nats-Expected-Stream": []any{"OTHER"}, "Nats-Rollup": []any{"sub"}, "X-Planted": []any{"b"},
		})}}, nil, nil))
		res := compareIdentifierAnswersUnrecorded(wPlanted, bPlanted, withRules(compareWToB, identifierWToBRules{Paths: []identifierWToBPathRule{
			{At: "effect:nats-calls[*].headers", Rule: failing},
			{At: "effect:nats-calls[*].headers", Rule: dropMember("WB-24", "Nats-Rollup", []any{"sub"})},
		}}))
		if !failsWith(res, "effect:nats-calls[0].headers compat rule WB-13 body unwrap failed") || !differsAt(res, stream) || bound(res, stream, "compat", "WB-13") {
			t.Errorf("a failing path rule must be a difference and leave unbound the member it would have taken out: %v %v", res.Differences, res.Bindings)
		}
		if !differsAt(res, "effect:nats-calls[0].headers.X-Planted") {
			t.Errorf("a failing path rule must leave every other member of its value compared: %v", res.Differences)
		}
		if differsAt(res, "effect:nats-calls[0].headers.Nats-Rollup") {
			t.Errorf("the path rule after a failing one must still apply: %v", res.Differences)
		}

		// A path rule at a log attribute runs before the attribute's run-scoped check, and takes out
		// only the difference it names: the rest of the value, and each other attribute of the line,
		// still meets its own check.
		pageText := identifierCompatibilityRule{ID: "WB-36", UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			r, _ := right.(string)
			rest, ok := strings.CutPrefix(r, "list workflow runs (page 1): ")
			if !ok {
				return nil, nil, false, fmt.Errorf("WB-36 permits only B's page prefix")
			}
			return left, "page 1 (after 3 attempts): " + rest, false, nil
		}}
		ownRun := func(l, r string) error {
			if strings.ReplaceAll(l, "run-W", "run") != strings.ReplaceAll(r, "run-B", "run") {
				return fmt.Errorf("the texts differ outside each side's run")
			}
			return nil
		}
		elapsed := func(l, r string) error {
			for _, v := range []string{l, r} {
				if n, err := strconv.Atoi(v); err != nil || n < 0 {
					return fmt.Errorf("%q is no elapsed time", v)
				}
			}
			return nil
		}
		errorLog := func(text, ms string) map[string][]r4LogEntry {
			return map[string][]r4LogEntry{"error-log": {{Attrs: map[string]any{"msg": "list failed", "error": text, "elapsed_ms": ms}}}}
		}
		pages := func(b map[string][]r4LogEntry) identifierComparisonResult {
			cfg := withR4Rules(compareWToB, identifierWToBRules{Paths: []identifierWToBPathRule{{At: "log:error-log[*].error", Rule: pageText}}})
			cfg.LogRunScopedAttrs = map[string]func(string, string) error{"error-log.error": ownRun, "error-log.elapsed_ms": elapsed}
			w := r4Observation{Role: "W", Window: lWin, Logs: errorLog("page 1 (after 3 attempts): status 422 run-W", "4")}
			return compareR4WToB(w, r4Observation{Role: "B", Window: rWin, Logs: b}, cfg)
		}
		if res := pages(errorLog("list workflow runs (page 1): status 422 run-B", "7")); !res.Equal {
			t.Errorf("a path rule at a run-scoped log attribute must apply before its check: %v", res.Differences)
		}
		if res := pages(errorLog("list workflow runs (page 1): status 500 run-B", "7")); !failsWith(res, "log:error-log[0].error run-scoped binding failed") {
			t.Errorf("the rest of the value a path rule rewrote must still meet its run-scoped check: %v", res.Differences)
		}
		if res := pages(errorLog("list workflow runs (page 1): status 422 run-B", "-7")); !failsWith(res, "log:error-log[0].elapsed_ms run-scoped binding failed") {
			t.Errorf("another attribute of the line must still meet its run-scoped check: %v", res.Differences)
		}
		res = pages(errorLog("page one: status 422 run-B", "7"))
		if !failsWith(res, "log:error-log[0].error compat rule WB-36 body unwrap failed") || !failsWith(res, "log:error-log[0].error run-scoped binding failed") {
			t.Errorf("a failing path rule at a log attribute must leave the attribute's check to run over the values as they were: %v", res.Differences)
		}
	})

	t.Run("path-rules-run-before-derived-bindings", func(t *testing.T) {
		w := answer(lWin, http.MethodPost, http.StatusOK, `{"payload":"{\"a\":1}"}`+"\n", nil)
		b := answer(rWin, http.MethodPost, http.StatusOK, `{"payload":"{\"a\":1,\"needs\":[]}"}`+"\n", nil)
		compare := func(rules identifierWToBRules) identifierComparisonResult {
			cfg := identifierComparisonConfig{Mode: compareWToB, TimestampPaths: map[string]identifierTimestampBinding{
				"$.payload": {Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
					if !jsonEqualExact(left, right) {
						res.differ(path+" derived binding judged the text whole", identifierDifferenceFact{Kind: "derived", Location: path})
					}
				}},
			}}
			identifierWToBApply(&cfg, rules, nil)
			return compareIdentifierAnswersUnrecorded(w, b, cfg)
		}
		rule := identifierWToBRules{Paths: []identifierWToBPathRule{{At: "$.payload", Rule: identifierCompatibilityRule{ID: "WB-16", UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			if left != `{"a":1}` || right != `{"a":1,"needs":[]}` {
				return nil, nil, false, fmt.Errorf("WB-16 permits only the added needs")
			}
			return left, left, false, nil
		}}}}}
		if res := compare(rule); !res.Equal {
			t.Fatalf("the path rule must see the nested text before its derived binding does: %v", res.Differences)
		}
		if res := compare(identifierWToBRules{}); !failsWith(res, "derived binding judged the text whole") {
			t.Fatalf("with no path rule the derived binding judges the text: %v", res.Differences)
		}
	})

	t.Run("an-unused-path-rule-fails", func(t *testing.T) {
		a := answer(lWin, http.MethodPost, http.StatusOK, `{"key":"K-1"}`+"\n", nil)
		rules := identifierWToBRules{Paths: []identifierWToBPathRule{{At: "$.absent", Rule: dropMember("WB-16", "needs", []any{})}}}
		if res := compareIdentifierAnswersUnrecorded(a, a, withRules(compareWToB, rules)); !failsWith(res, "compat rule WB-16 path rule at $.absent was not exercised") {
			t.Fatalf("a path rule matching no location must fail: %v", res.Differences)
		}
		obs := r4Observation{Tables: map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"payload": map[string]any{}}}}}}
		if res := compareR4WToB(obs, obs, withR4Rules(compareWToB, identifierWToBRules{Paths: []identifierWToBPathRule{{At: "table:events[*].payload.needs", Rule: dropMember("WB-16", "needs", []any{})}}})); !failsWith(res, "was not exercised") {
			t.Fatalf("an R4 observation's unused path rule must fail too: %v", res.Differences)
		}
	})

	t.Run("version-gate", func(t *testing.T) {
		a := answer(lWin, http.MethodPost, http.StatusOK, `{"key":"K-1"}`+"\n", nil)
		stray := identifierCompatibilityRule{ID: "WB-2", Version: "w-to-b-compatibility-list-md@v1"}
		if res := compareIdentifierAnswersUnrecorded(a, a, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{stray}}); !failsWith(res, "compat rule WB-2 has unapproved version") {
			t.Errorf("an answer rule of another version must fail: %v", res.Differences)
		}
		path := identifierWToBPathRule{At: "$", Rule: identifierCompatibilityRule{ID: "WB-16", Version: "w-to-b-compatibility-list-md@v1", UnwrapBody: func(l, r any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			return l, r, false, nil
		}}}
		if res := compareIdentifierAnswersUnrecorded(a, a, identifierComparisonConfig{Mode: compareWToB, CompatPaths: []identifierWToBPathRule{path}}); !failsWith(res, "compat rule WB-16 path rule at $ has unapproved version") {
			t.Errorf("a path rule of another version must fail: %v", res.Differences)
		}
		obs := r4Observation{Answers: map[string]identifierObservedAnswer{"read": a}}
		if res := compareR4WToB(obs, obs, r4ComparisonConfig{CompatRules: []identifierCompatibilityRule{stray}}); !failsWith(res, "unapproved version") {
			t.Errorf("an R4 rule of another version must fail: %v", res.Differences)
		}
	})

	t.Run("b-to-h-refuses-every-list-field", func(t *testing.T) {
		a := answer(lWin, http.MethodPost, http.StatusOK, `{"key":"K-1"}`+"\n", nil)
		listed := identifierCompatibilityRule{ID: "WB-1", Version: wToBCompatibilityListVersion}
		for name, edit := range map[string]func(*identifierComparisonConfig){
			"answer-rules": func(c *identifierComparisonConfig) { c.CompatRules = []identifierCompatibilityRule{listed} },
			"path-rules":   func(c *identifierComparisonConfig) { c.CompatPaths = []identifierWToBPathRule{{At: "$", Rule: listed}} },
			"take-outs":    func(c *identifierComparisonConfig) { c.CompatTakeOuts = []identifierWToBTakeOut{{Entry: "WB-1"}} },
			"errors":       func(c *identifierComparisonConfig) { c.CompatErrors = []string{"compat rule WB-1: x"} },
			"case":         func(c *identifierComparisonConfig) { c.WToB = &identifierWToBCase{} },
		} {
			cfg := identifierComparisonConfig{Mode: compareBToH}
			edit(&cfg)
			if res := compareIdentifierAnswersUnrecorded(a, a, cfg); !failsWith(res, "b-to-h comparison forbids w-to-b compatibility rules") {
				t.Errorf("B-to-H must refuse %s: %v", name, res.Differences)
			}
		}
		obs := r4Observation{Answers: map[string]identifierObservedAnswer{"read": a}}
		for name, edit := range map[string]func(*r4ComparisonConfig){
			"answer-rules": func(c *r4ComparisonConfig) { c.CompatRules = []identifierCompatibilityRule{listed} },
			"path-rules": func(c *r4ComparisonConfig) {
				c.CompatPaths = []identifierWToBPathRule{{At: "log:x[*].msg", Rule: listed}}
			},
			"take-outs": func(c *r4ComparisonConfig) { c.CompatTakeOuts = []identifierWToBTakeOut{{Entry: "WB-21"}} },
			"errors":    func(c *r4ComparisonConfig) { c.CompatErrors = []string{"compat rule WB-21: x"} },
			"case":      func(c *r4ComparisonConfig) { c.WToB = &identifierWToBObservationCase{} },
		} {
			cfg := r4ComparisonConfig{}
			edit(&cfg)
			if res := compareR4BToH(obs, obs, cfg); !failsWith(res, "b-to-h R4 comparison forbids w-to-b compatibility rules") {
				t.Errorf("B-to-H R4 must refuse %s: %v", name, res.Differences)
			}
		}
		if res := compareIdentifierAnswersUnrecorded(a, a, identifierComparisonConfig{Mode: compareWToB, CompatErrors: []string{"compat rule WB-10a: no project"}}); !failsWith(res, "compat rule WB-10a: no project") {
			t.Fatalf("a builder's error must be a W-to-B difference: %v", res.Differences)
		}
	})

	t.Run("inventory-records-the-v2-label", func(t *testing.T) {
		dir := t.TempDir()
		inv, err := newIdentifierDifferenceInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		fake := &fakeInventoryT{name: "TestIdentifierRefusalsLive/mech/inventory"}
		inv.bind(fake, "request")
		a := answer(lWin, http.MethodPost, http.StatusOK, `{"key":"K-1"}`+"\n", nil)
		res := compareIdentifierAnswers(a, a, identifierComparisonConfig{Mode: compareWToB, CompatErrors: []string{"compat rule WB-10a take-out: right holds no table events"}})
		fake.end()
		sum, err := inv.writeSummary(map[string]string{"mode": "unit"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Equal || res.CompatList != "w-to-b-compatibility-list-md@v2" || sum.CompatList != "w-to-b-compatibility-list-md@v2" {
			t.Fatalf("the comparison and the summary must name the list's label: equal=%v list=%q summary=%q", res.Equal, res.CompatList, sum.CompatList)
		}
		data, err := os.ReadFile(filepath.Join(dir, idRefInventoryDifferencesFile))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatal(err)
			}
			if rec["compat_list"] != "w-to-b-compatibility-list-md@v2" {
				t.Errorf("record names list %v, want the v2 label", rec["compat_list"])
			}
			detail, _ := rec["detail"].(string)
			found = found || rec["kind"] == "compat-rule" && strings.Contains(detail, "WB-10a")
		}
		if !found {
			t.Fatalf("a builder's error must record as a compat-rule difference naming WB-10a: %s", data)
		}
	})

	t.Run("lone-cr-scope-is-per-difference", func(t *testing.T) {
		const loneCR = "ses\rlone"
		w := answer(lWin, http.MethodPost, http.StatusOK, `{"key":"K-1"}`+"\n", http.Header{"Link": {`</api/v2/sessions/x>; rel="successor-version"`}})
		b := answer(rWin, http.MethodPost, http.StatusOK, `{"key":"K-1","needs":[],"session":"ses\rlone"}`+"\n", http.Header{
			"Link": {`</api/v2/sessions/ses%0Dlone>; rel="successor-version"`}, "Cache-Control": {"private, no-cache"},
		})
		rules := identifierWToBRules{
			Answer: []identifierCompatibilityRule{
				{ID: "WB-9a", HeaderChecks: map[string]identifierCompatHeaderCheck{"Link": func([]string, bool, []string, bool, *identifierComparisonResult) bool { return true }}},
				{ID: "WB-9b", HeaderChecks: map[string]identifierCompatHeaderCheck{"Cache-Control": func(_ []string, lPresent bool, rVals []string, rPresent bool, _ *identifierComparisonResult) bool {
					return !lPresent && rPresent && slices.Equal(rVals, []string{"private, no-cache"})
				}}},
			},
			Paths: []identifierWToBPathRule{
				{At: "$", Rule: dropMember("WB-16", "needs", []any{})},
				{At: "$", Rule: dropMember("WB-12d", "session", loneCR)},
			},
		}
		if res := compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToB, rules, loneCR)); !res.Equal {
			t.Fatalf("in W-to-B every entry permits B's recorded value, lone CR included: %v", res.Differences)
		}
		if res := compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToH, rules)); !res.Equal {
			t.Fatalf("a W-to-H case whose request holds no lone-CR identifier keeps every entry: %v", res.Differences)
		}
		res := compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToH, rules, loneCR))
		if res.Equal || !differsAt(res, "header:Link") || !differsAt(res, "$.session") {
			t.Fatalf("in W-to-H no entry may let through a difference holding the request's lone-CR identifier: %v", res.Differences)
		}
		if differsAt(res, "header:Cache-Control") || differsAt(res, "$.needs") {
			t.Fatalf("every other difference of the case keeps its entry: %v", res.Differences)
		}

		line := func(msg string) r4LogEntry { return r4LogEntry{Attrs: map[string]any{"msg": msg}} }
		wObs := r4Observation{Role: "W", Window: lWin, Logs: map[string][]r4LogEntry{"loop": {line("a")}}}
		bObs := r4Observation{Role: "H", Window: rWin, Logs: map[string][]r4LogEntry{"loop": {line("a"), line("b"), line("sweep " + loneCR)}}}
		takeOuts := identifierWToBRules{TakeOuts: []identifierWToBTakeOut{
			{Entry: "WB-21", Source: "line b", Side: 1, Stream: "loop", Lines: []int{1}},
			{Entry: "WB-21", Source: "sweep line", Side: 1, Stream: "loop", Lines: []int{2}},
		}}
		if res := compareR4WToB(wObs, bObs, withR4Rules(compareWToB, takeOuts, loneCR)); !res.Equal {
			t.Fatalf("in W-to-B a take-out takes a line holding a lone CR: %v", res.Differences)
		}
		if res := compareR4ObservationsUnrecorded(wObs, bObs, withR4Rules(compareWToH, takeOuts, loneCR)); !failsWith(res, "log:loop line count mismatch: left=1 right=2") {
			t.Fatalf("in W-to-H the take-out of the line holding the lone CR must not apply while the other one does: %v", res.Differences)
		}
	})

	t.Run("an-empty-204-body-reaches-unwrap-rules", func(t *testing.T) {
		w := answer(lWin, http.MethodDelete, http.StatusForbidden, `{"code":"OAUTH_SCOPE_REQUIRED","error":"refused"}`+"\n", nil)
		b := answer(rWin, http.MethodDelete, http.StatusNoContent, "", nil)
		absentOnB := func([]string, bool, []string, bool, *identifierComparisonResult) bool { return true }
		rule := identifierCompatibilityRule{
			ID: "WB-12b", AllowCanonicalEnvelope: true,
			AllowStatusChange: &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusForbidden, RightStatus: http.StatusNoContent},
			HeaderChecks:      map[string]identifierCompatHeaderCheck{"Content-Type": absentOnB, "Content-Length": absentOnB},
			UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
				if _, ok := left.(map[string]any); !ok || right != nil {
					return nil, nil, false, fmt.Errorf("WB-12b compares W's refusal with B's empty 204, got %T and %T", left, right)
				}
				return nil, nil, true, nil
			},
		}
		if res := compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToB, identifierWToBRules{Answer: []identifierCompatibilityRule{rule}})); !res.Equal {
			t.Fatalf("B's empty 204 must reach the rule as nil beside W's refusal: %v", res.Differences)
		}
		if res := compareIdentifierAnswersUnrecorded(w, b, identifierComparisonConfig{Mode: compareWToB}); res.Equal {
			t.Fatal("with no rule the bodies must differ")
		}

		// Where both bodies are empty every rule still runs, so each one that fails is named.
		refusalOnW := identifierCompatibilityRule{ID: "WB-12a", UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			if left == nil {
				return nil, nil, false, fmt.Errorf("WB-12a requires W's refusal")
			}
			return left, right, false, nil
		}}
		w204 := answer(lWin, http.MethodDelete, http.StatusNoContent, "", nil)
		res := compareIdentifierAnswersUnrecorded(w204, b, withRules(compareWToB, identifierWToBRules{Answer: []identifierCompatibilityRule{rule, refusalOnW}}))
		if !failsWith(res, "compat rule WB-12b body unwrap failed") || !failsWith(res, "compat rule WB-12a body unwrap failed") {
			t.Errorf("two rules failing on two empty bodies must both fail: %v", res.Differences)
		}
	})

	t.Run("a-failing-answer-rule-leaves-the-body-compared", func(t *testing.T) {
		w := answer(lWin, http.MethodPost, http.StatusOK, `{"a":1,"key":"K-1"}`+"\n", nil)
		b := answer(rWin, http.MethodPost, http.StatusOK, `{"a":2,"key":"K-1","needs":[],"visibility":"private"}`+"\n", nil)
		failing := identifierCompatibilityRule{ID: "WB-17", UnwrapBody: func(_, _ any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.rank_revision", Kind: "compat", Source: "WB-17"})
			return nil, nil, false, fmt.Errorf("WB-17 permits only B's rank_revision 0")
		}}
		res := compareIdentifierAnswersUnrecorded(w, b, withRules(compareWToB, identifierWToBRules{Answer: []identifierCompatibilityRule{failing, dropMember("WB-16", "needs", []any{})}}))
		if !failsWith(res, "compat rule WB-17 body unwrap failed") || bound(res, "$.rank_revision", "compat", "WB-17") {
			t.Errorf("a failing answer rule must be a difference that binds nothing: %v %v", res.Differences, res.Bindings)
		}
		if !differsAt(res, "$.a") || !differsAt(res, "$.visibility") {
			t.Errorf("a failing answer rule must leave every other member of the body compared: %v", res.Differences)
		}
		if differsAt(res, "$.needs") {
			t.Errorf("the answer rule after a failing one must still apply: %v", res.Differences)
		}
	})

	t.Run("listed-key-columns-pair-rows-across-their-version", func(t *testing.T) {
		const wKey, bKey = "artifact_id=d1,version=8", "artifact_id=d1,version=10"
		tree := func(role string, win identifierTimeWindow, key string, version int) r4Observation {
			return r4Observation{Role: role, Window: win, Tables: map[string][]r4TableRow{"text_trees": {{Key: key, Columns: map[string]any{
				"artifact_id": "d1", "version": json.Number(strconv.Itoa(version)), "tree": "t",
			}}}}}
		}
		w, b := tree("W", lWin, wKey, 8), tree("B", rWin, bKey, 10)
		version := identifierWToBRules{Paths: []identifierWToBPathRule{{At: "table:text_trees[*].version", Rule: exactPair("WB-19", json.Number("8"), json.Number("10"))}}}
		res := compareR4WToB(w, b, withR4Rules(compareWToB, version))
		if !res.Equal || !bound(res, "table:text_trees["+wKey+"]", "compat", "WB-19:listed-key-row") {
			t.Fatalf("W-to-B must pair the rows across their listed key column and leave its value to the entry: %v %v", res.Differences, res.Bindings)
		}
		if res := compareR4WToB(w, b, r4ComparisonConfig{Mode: compareWToB}); res.Equal || failsWith(res, "missing on right") || !differsAt(res, "table:text_trees["+wKey+"].version") {
			t.Fatalf("with no path rule the rows must still pair and the version stay a difference: %v", res.Differences)
		}
		if res := compareR4BToH(w, b, r4ComparisonConfig{}); !failsWith(res, "missing on right") {
			t.Fatalf("B-to-H sets no listed member aside: %v", res.Differences)
		}

		changed := func(win identifierTimeWindow, key string, version, parentSeq int) identifierObservedAnswer {
			return effects(win, delta(win, 0, nil, map[string][]r4TableRow{"text_trees": {{Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{
				"artifact_id": "d1", "version": json.Number(strconv.Itoa(version)), "tree": "t", "parent_seq": json.Number(strconv.Itoa(parentSeq)),
			}}}}}, nil))
		}
		afterVersion := identifierWToBRules{Paths: []identifierWToBPathRule{{At: "table:text_trees[*].after.version", Rule: exactPair("WB-19", json.Number("8"), json.Number("10"))}}}
		if res := compareIdentifierAnswersUnrecorded(changed(lWin, wKey, 8, 3), changed(rWin, bKey, 10, 3), withRules(compareWToB, afterVersion)); !res.Equal {
			t.Fatalf("request-effect rows that differ only in the listed key column must pair: %v", res.Differences)
		}
		if res := compareIdentifierAnswersUnrecorded(changed(lWin, wKey, 8, 8), changed(rWin, bKey, 10, 10), withRules(compareWToB, afterVersion)); !differsAt(res, "table:text_trees["+wKey+"].after.parent_seq") {
			t.Fatalf("the listed key column must pair the rows without binding 8 to 10 as an id pair: %v", res.Differences)
		}
	})

	t.Run("xmins-reach-the-delta", func(t *testing.T) {
		table := func(rows map[string]map[string]json.RawMessage, xmin map[string]string) map[string]identifierSnapshotTable {
			return map[string]identifierSnapshotTable{"search_items": {PrimaryKey: []string{"id"}, Rows: rows, XMin: xmin}}
		}
		item := func(v string) map[string]json.RawMessage {
			return map[string]json.RawMessage{"id": json.RawMessage(v[:1]), "v": json.RawMessage(`"` + v + `"`)}
		}
		before := identifierEffectSnapshot{Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
			Rows: table(map[string]map[string]json.RawMessage{`{"id":1}`: item("1a"), `{"id":3}`: item("3a")}, map[string]string{`{"id":1}`: "900", `{"id":3}`: "700"})}
		after := identifierEffectSnapshot{Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
			Rows: table(map[string]map[string]json.RawMessage{`{"id":1}`: item("1b"), `{"id":2}`: item("2a")}, map[string]string{`{"id":1}`: "901", `{"id":2}`: "902"})}
		d, err := identifierRequestEffectsDelta(before, after)
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]map[string]string{
			"id=1": {"before": "900", "after": "901"},
			"id=2": {"after": "902"},
			"id=3": {"before": "700"},
		} {
			if got := d.XMins["search_items"][key]; !maps.Equal(got, want) {
				t.Errorf("row %s carries xmins %v, want %v", key, got, want)
			}
		}
	})

	t.Run("after-rows-reach-builders-on-both-levels", func(t *testing.T) {
		start := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
		comment := func(id, body string) map[string]json.RawMessage {
			return map[string]json.RawMessage{"id": json.RawMessage(strconv.Quote(id)), "body": json.RawMessage(strconv.Quote(body))}
		}
		// Beside comments, which the list's builders read, each snapshot reads search_items, which
		// none reads, so its rows must not outlive the delta.
		snapshot := func(at time.Time, read, written string) identifierEffectSnapshot {
			return identifierEffectSnapshot{At: at, Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
				Rows: map[string]identifierSnapshotTable{
					"comments": {PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{
						`{"id":"c-1"}`: comment("c-1", read), `{"id":"c-2"}`: comment("c-2", written),
					}},
					"search_items": {PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{
						`{"id":"s-1"}`: comment("s-1", read),
					}},
				}}
		}
		// A write that reads c-1 and rewrites c-2: the delta's rows hold c-2 alone, so c-1 can
		// reach a builder only through the after rows.
		captured := func(at time.Time, read string) identifierObservedAnswer {
			d, err := identifierRequestEffectsDelta(snapshot(at, read, "old"), snapshot(at.Add(time.Second), read, "new"))
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Tables["comments"]) != 1 {
				t.Fatalf("the delta must hold the changed row alone: %v", d.Tables["comments"])
			}
			if !slices.Contains(identifierWToBAfterTables, "comments") || slices.Contains(identifierWToBAfterTables, "search_items") {
				t.Fatalf("the test needs comments in the after-table set and search_items outside it: %v", identifierWToBAfterTables)
			}
			if tables := slices.Sorted(maps.Keys(d.AfterRows)); !slices.Equal(tables, []string{"comments"}) {
				t.Fatalf("the delta must keep the after rows of the list's tables alone, got tables %v", tables)
			}
			return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Window: d.Window, RequestEffects: d}
		}
		read := func(rows map[string]identifierSnapshotTable) string {
			body, ok := rows["comments"].Rows[`{"id":"c-1"}`]["body"]
			if !ok {
				return "<none>"
			}
			return string(body)
		}
		var seen [2]string
		probe := identifierWToBEntry{
			ID: "WB-probe",
			Answer: func(c *identifierWToBCase, _ *identifierWToBRules) error {
				seen = [2]string{read(c.LeftAfter), read(c.RightAfter)}
				return nil
			},
			Observation: func(c *identifierWToBObservationCase, _ *identifierWToBRules) error {
				seen = [2]string{read(c.LeftAfter), read(c.RightAfter)}
				return nil
			},
		}
		expect := func(what string, want [2]string) {
			t.Helper()
			if seen != want {
				t.Errorf("%s: the builder saw the read row's body as %q, want %q", what, seen, want)
			}
			seen = [2]string{}
		}

		answerCfg := identifierComparisonConfig{Mode: compareWToB, WToB: &identifierWToBCase{CaseID: "after-rows"}}
		c := identifierWToBAnswerCaseOf(answerCfg, captured(start, "w-read"), captured(start, "b-read"))
		_ = probe.Answer(&c, &identifierWToBRules{})
		expect("answer", [2]string{`"w-read"`, `"b-read"`})
		c = identifierWToBAnswerCaseOf(answerCfg, identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated}, captured(start, "b-read"))
		_ = probe.Answer(&c, &identifierWToBRules{})
		expect("answer without a capture on the left", [2]string{"<none>", `"b-read"`})
		if c.LeftAfter != nil {
			t.Errorf("a side without a capture must give nil after rows: %v", c.LeftAfter)
		}

		// The windows' name order is neither their order in time nor its reverse, so only the
		// window that ends last gives the observation's rows.
		observation := func(role string) r4Observation {
			return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{
				"a-mid":   captured(start.Add(time.Minute), role+"-mid"),
				"b-late":  captured(start.Add(2*time.Minute), role+"-late"),
				"c-early": captured(start, role+"-early"),
			}}
		}
		obsCfg := r4ComparisonConfig{Mode: compareWToB, WToB: &identifierWToBObservationCase{CaseID: "after-rows"}}
		oc := identifierWToBObservationCaseOf(obsCfg, observation("W"), observation("B"))
		_ = probe.Observation(&oc, &identifierWToBRules{})
		expect("observation", [2]string{`"W-late"`, `"B-late"`})
		ac, ok := identifierWToBObservationAnswer(oc, "c-early")
		if !ok {
			t.Fatal("both sides hold answer c-early")
		}
		_ = probe.Answer(&ac, &identifierWToBRules{})
		expect("an R4 answer takes its own window's rows", [2]string{`"W-early"`, `"B-early"`})
		oc = identifierWToBObservationCaseOf(obsCfg, r4Observation{Role: "W"}, observation("B"))
		if oc.LeftAfter != nil {
			t.Errorf("an observation without a window snapshot must give nil after rows: %v", oc.LeftAfter)
		}
	})

	t.Run("wb-23", func(t *testing.T) {
		get := func(win identifierTimeWindow, body string) identifierObservedAnswer {
			return answer(win, http.MethodGet, http.StatusOK, body, nil)
		}
		head := func(win identifierTimeWindow, paired identifierObservedAnswer, length int) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodHead, Status: http.StatusOK, Window: win, PairedGET: &paired,
				Header: http.Header{"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(length)}}}
		}
		wGet, bGet := get(lWin, `{"key":"K-1"}`+"\n"), get(rWin, `{"key":"K-1","needs":[]}`+"\n")
		wHead, bHead := head(lWin, wGet, len(wGet.Body)), head(rWin, bGet, len(bGet.Body))
		needs := identifierWToBRules{Paths: []identifierWToBPathRule{{At: "$", Rule: dropMember("WB-16", "needs", []any{})}}}
		res := compareIdentifierAnswersUnrecorded(wHead, bHead, withRules(compareWToB, needs))
		if !res.Equal || !bound(res, "header:Content-Length", "derived-head-content-length", "WB-23") {
			t.Fatalf("a HEAD length difference whose paired GETs differ under an entry is WB-23's: %v %v", res.Differences, res.Bindings)
		}
		if res := compareIdentifierAnswersUnrecorded(wHead, bHead, identifierComparisonConfig{Mode: compareWToB}); !failsWith(res, "value mismatch on HEAD") {
			t.Fatalf("a HEAD length difference whose paired GETs differ outside the list must fail: %v", res.Differences)
		}
		if res := compareIdentifierAnswersUnrecorded(wHead, head(rWin, bGet, len(bGet.Body)+1), withRules(compareWToB, needs)); !failsWith(res, "outside allowed lengths") {
			t.Fatalf("B's HEAD length one byte off B's paired GET must fail: %v", res.Differences)
		}
		oneSided := bHead
		oneSided.PairedGET = nil
		if res := compareIdentifierAnswersUnrecorded(wHead, oneSided, withRules(compareWToB, needs)); !failsWith(res, "paired GET must be present on both sides") {
			t.Fatalf("a paired GET on one side only must fail: %v", res.Differences)
		}
		binder := newIdentifierIDBinder()
		if err := binder.BindPair("abc", "abcd", "issues.id"); err != nil {
			t.Fatal(err)
		}
		bGetID, hGetID := get(lWin, `{"id":"abc"}`+"\n"), get(rWin, `{"id":"abcd"}`+"\n")
		bToH := compareIdentifierAnswersUnrecorded(head(lWin, bGetID, len(bGetID.Body)), head(rWin, hGetID, len(hGetID.Body)),
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: map[string]string{"$.id": "issues.id"}})
		if !bToH.Equal || !bound(bToH, "header:Content-Length", "derived-head-content-length", "paired-get-comparison-and-exact-get-bytes") {
			t.Fatalf("between B and H no entry applies, so the binding names the GET bytes alone: %v %v", bToH.Differences, bToH.Bindings)
		}
		var out identifierWToBRules
		if err := wtobWB23Answer(&identifierWToBCase{W: wHead, B: bHead}, &out); err != nil || len(out.Answer)+len(out.Paths)+len(out.TakeOuts) != 0 {
			t.Fatalf("WB-23 gives no case rule of its own: %+v %v", out, err)
		}
	})
}
