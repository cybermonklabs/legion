package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"
)

// The rule tests of WB-76 and WB-77, the write routes B'' 298a7f84 adds and W's router does not
// mount. No census has compared them yet: each case is built from the values 298a7f84 writes, as
// the entry states them.

// wtobV3AbsentCase is a refusal-build case of a route W does not mount: W's router 404 for the
// request's method and path with no row, beside B's answer and window.
func wtobV3AbsentCase(req identifierWToBRequest, bStatus int, bBody string, bHeader http.Header, b *identifierRequestEffectDelta) identifierWToBCase {
	sent := &identifierSentRequest{Method: req.Method, Pattern: req.Pattern, Path: req.Path, RawQuery: req.RawQuery, Body: req.Body, Credential: req.Credential, IdempotencyKey: req.IdempotencyKey}
	code, hint, link := "NO_ROUTE", "GET /api/v2 lists every route", wtobLinkV2ServiceDesc
	if len(req.Path) > 7 && req.Path[:8] == "/api/v1/" {
		code, hint, link = "NOT_FOUND", "GET /api/v1 lists every route", wtobLinkV1Index
	}
	router := `{"code":"` + code + `","error":"no route for ` + req.Method + ` ` + req.Path + `","hint":"` + hint + `"}` + "\n"
	w := wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"broker-introspection": {}}, nil)
	return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
		W: wtobFxAnswer(req.Method, http.StatusNotFound, router, http.Header{"Content-Type": {"application/json"}, "Link": {link}}, w, sent),
		B: wtobFxAnswer(req.Method, bStatus, bBody, bHeader, b, sent)}
}

// wtobV3AbsentKeyRow is B's request_keys row of a keyed answer, with WB-4a's stored headers.
func wtobV3AbsentKeyRow(key string, status int, body, link string) r4TableRow {
	return wtobFxRow("login=ada@example.test,idempotency_key="+key, "added", nil, map[string]any{"idempotency_key": key, "status": wtobFxNum(int64(status)),
		"response": identifierEffectPayload([]byte(body)), "headers": map[string]any{"Idempotency-Key": []any{key}, "X-Content-Type-Options": []any{"nosniff"},
			"Vary": []any{"Accept-Encoding", "Dispatch-Trees"}, "Link": []any{link}, "Content-Type": []any{"application/json"}}})
}

// wtobV3AbsentHeader is B's header of a keyed /api/v2 answer.
func wtobV3AbsentHeader(key string) http.Header {
	return http.Header{"Content-Type": {"application/json"}, "Link": {wtobLinkV2ServiceDesc}, "Vary": wtobVaryMerged, "Idempotency-Key": {key}}
}

// wtobV3TestWB76 holds the run writes to W's router 404 and B's answers: a personal token's create
// queues a run bound to its rows, a stop stops the path's run and appends its end frame, a broker
// token's create is refused before its session parameter is read, and a broker token naming
// another session is refused its stop. Each near miss fails by the entry's name, and the same rules
// in B-to-H and no rule fail.
func wtobV3TestWB76(t *testing.T) {
	const run, key, tokenID = "0195d1a0-3242-7000-8000-00000000a076", "k-76", "0195d1a0-3242-7000-8000-0000000000a7"
	const words = "Which way does act row run 7 go?"
	created := wtobFxRWin.Start.Add(time.Second)
	at := func(t time.Time) string { return t.Format("2006-01-02T15:04:05.999999-07:00") }
	createReq := func(cred identifierCredentialKind, query string) identifierWToBRequest {
		r := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v2/going-runs", Path: "/api/v2/going-runs", RawQuery: query,
			Body: []byte(`{"words":"  ` + words + `"}`), IdempotencyKey: key, Credential: cred, Replay: wtobReplayFresh}
		if cred == credBrokerPerson {
			r.ProvedSession = wtobFxBrokerSession
		}
		return r
	}
	stopReq := func(cred identifierCredentialKind, query string) identifierWToBRequest {
		r := createReq(cred, query)
		r.Method, r.Pattern, r.Path, r.Body = http.MethodPut, "/api/v2/going-runs/{id}/state", "/api/v2/going-runs/"+run+"/state", []byte(`{"state":"stopped"}`)
		return r
	}
	answer := func(over map[string]any) string {
		out := map[string]any{"id": run, "conversation": run, "continues": nil, "words": words, "level": "standard", "mode": "ask", "line": nil, "state": "queued",
			"stop_reason": nil, "issues": []any{}, "used": map[string]any{"calls": 0, "working_ms": 0, "tokens": 0}, "created_at": created.UTC().Format(time.RFC3339Nano),
			"first_step_at": nil, "first_text_at": nil, "finished_at": nil}
		maps.Copy(out, over)
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	runRow := func(over map[string]any) map[string]any {
		out := map[string]any{"id": run, "author_login": wtobFxPersonLogin, "words": words, "context": nil, "issues": []any{}, "created_at": at(created), "finished_at": nil,
			"conversation_id": run, "continues": nil, "level": "standard", "mode": "ask", "state": "queued", "stop_reason": nil, "shape": wtobFxNum(1),
			"lease_token": nil, "lease_owner": nil, "lease_ends_at": nil, "budget_used": map[string]any{"calls": wtobFxNum(0), "working_ms": wtobFxNum(0), "tokens": wtobFxNum(0)},
			"kills": wtobFxNum(0), "kind": nil, "line": nil, "client": "api", "caller_kind": "token", "caller_id": tokenID, "first_step_at": nil, "first_text_at": nil}
		maps.Copy(out, over)
		return out
	}
	createTables := func(edit func(map[string][]r4TableRow)) map[string][]r4TableRow {
		tables := map[string][]r4TableRow{
			"going_runs":       {wtobFxRow("id="+run, "added", nil, runRow(nil))},
			"going_run_grants": {wtobFxRow("run_id="+run, "added", nil, map[string]any{"run_id": run, "kind": "token", "login": wtobFxPersonLogin, "token_id": tokenID})},
			"graph_nodes": {wtobFxRow("kind=interaction,id="+run, "added", nil, map[string]any{"kind": "interaction", "id": run, "visibility": "author"}),
				wtobFxRow("kind=person,id="+wtobFxPersonLogin, "added", nil, map[string]any{"kind": "person", "id": wtobFxPersonLogin, "visibility": "public"})},
			"graph_tuples": {wtobFxRow("seq=1", "added", nil, map[string]any{"seq": wtobFxNum(1), "from_kind": "interaction", "from_id": run}),
				wtobFxRow("seq=2", "added", nil, map[string]any{"seq": wtobFxNum(2), "from_kind": "person", "from_id": wtobFxPersonLogin})},
		}
		if edit != nil {
			edit(tables)
		}
		return tables
	}
	token := []identifierWindowToken{{ID: tokenID, Owner: wtobFxPersonLogin, Name: "idref-person"}}
	bWindow := func(tables map[string][]r4TableRow, status int, body string, broker bool, path string) *identifierRequestEffectDelta {
		tables["request_keys"] = append(tables["request_keys"], wtobV3AbsentKeyRow(key, status, body, wtobLinkV2ServiceDesc))
		calls := map[string][]map[string]any{"broker-introspection": {}}
		if broker {
			tables["dpop_proofs"] = []r4TableRow{wtobFxRow("jti=j-1", "added", nil, map[string]any{"jti": "j-1", "htu": "http://127.0.0.1:8080" + path})}
			calls["broker-introspection"] = []map[string]any{{"escaped_path": "/v1/oauth/introspect"}}
		}
		d := wtobFxDelta(wtobFxRWin, tables, calls, nil)
		d.Tokens = token
		return d
	}
	createCase := func(query string, status int, body string, edit func(map[string][]r4TableRow)) identifierWToBCase {
		return wtobV3AbsentCase(createReq(credPersonalPerson, query), status, body, wtobV3AbsentHeader(key), bWindow(createTables(edit), status, body, false, ""))
	}
	finished := created.Add(500 * time.Millisecond)
	stopTables := func(edit func(before, after map[string]any, frame map[string]any)) map[string][]r4TableRow {
		before := runRow(nil)
		after := runRow(map[string]any{"state": "stopped", "stop_reason": wtobWB76StopReason, "finished_at": at(finished),
			"budget_used": map[string]any{"calls": wtobFxNum(0), "working_ms": wtobFxNum(0), "tokens": wtobFxNum(0), "model_ms": wtobFxNum(0), "pace_ms": wtobFxNum(0), "tool_ms": wtobFxNum(0)}})
		frame := map[string]any{"run_id": run, "sequence": wtobFxNum(1), "name": "end", "data": map[string]any{"state": "stopped", "reason": wtobWB76StopReason, "offers": []any{}}, "created_at": at(finished)}
		if edit != nil {
			edit(before, after, frame)
		}
		return map[string][]r4TableRow{"going_runs": {wtobFxRow("id="+run, "changed", before, after)},
			"going_run_events": {wtobFxRow("run_id="+run+",sequence=1", "added", nil, frame)}}
	}
	stopped := answer(map[string]any{"state": "stopped", "stop_reason": wtobWB76StopReason, "finished_at": finished.UTC().Format(time.RFC3339Nano)})
	stopCase := func(cred identifierCredentialKind, query string, status int, body string, tables map[string][]r4TableRow) identifierWToBCase {
		req := stopReq(cred, query)
		return wtobV3AbsentCase(req, status, body, wtobV3AbsentHeader(key), bWindow(tables, status, body, cred == credBrokerPerson, req.Path))
	}
	refusal := func(code, text string) string {
		raw, err := json.Marshal(map[string]any{"code": code, "error": text})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	credential := refusal("RUN_NEEDS_PERSON_CREDENTIAL", wtobWB76CredentialText)
	mismatch := refusal("ACTOR_SESSION_MISMATCH", wtobSessionParamText)
	brokerCreate := func(query string, tables map[string][]r4TableRow) identifierWToBCase {
		req := createReq(credBrokerPerson, query)
		return wtobV3AbsentCase(req, http.StatusForbidden, credential, wtobV3AbsentHeader(key), bWindow(tables, http.StatusForbidden, credential, true, req.Path))
	}
	const interior, trailing = "session=ses%0Dother", "session=" + wtobFxBrokerSession + "%0D"
	recorded := createCase(interior, http.StatusCreated, answer(nil), nil)
	for name, c := range map[string]identifierWToBCase{
		"a personal token's create": recorded,
		"a personal token's create, no person row": createCase("session=s-1", http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["graph_nodes"] = tables["graph_nodes"][:1]
			tables["graph_tuples"] = tables["graph_tuples"][:1]
		}),
		"a personal token's stop":               stopCase(credPersonalPerson, interior, http.StatusOK, stopped, stopTables(nil)),
		"a broker token's own trailing stop":    stopCase(credBrokerPerson, trailing, http.StatusOK, stopped, stopTables(nil)),
		"a broker token's create":               brokerCreate(trailing, map[string][]r4TableRow{}),
		"a broker token naming another session": stopCase(credBrokerPerson, interior, http.StatusForbidden, mismatch, map[string][]r4TableRow{}),
	} {
		wtobFxExpect(t, name, true, wtobFxAnswers(compareWToB, c, wtobWB76Answer))
	}
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB76Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	full := createCase(interior, http.StatusTooManyRequests, refusal("GOING_RUN_QUEUE_FULL", "too many runs are queued; wait for one to start or stop one"), func(tables map[string][]r4TableRow) { clear(tables) })
	wtobFxExpect(t, "a full queue, a gap", false, wtobFxAnswers(compareWToB, full, wtobWB76Answer))
	unauthorized := createCase(interior, http.StatusCreated, answer(nil), nil)
	unauthorized.W.Status, unauthorized.W.Body = http.StatusUnauthorized, []byte(`{"code":"UNAUTHENTICATED","error":"sign in"}`+"\n")
	wRow := createCase(interior, http.StatusCreated, answer(nil), nil)
	wRow.W.RequestEffects.Tables["events"] = []r4TableRow{wtobFxRow("id=1", "added", nil, map[string]any{"id": wtobFxNum(1)})}
	bRouter := createCase(interior, http.StatusNotFound, `{"code":"NO_ROUTE","error":"no route for POST /api/v2/going-runs","hint":"GET /api/v2 lists every route"}`+"\n", func(tables map[string][]r4TableRow) { clear(tables) })
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"W's 401":              {unauthorized, "W's answer is 401"},
		"a W row":              {wRow, "W's router 404 changed events row id=1"},
		"B's router 404":       {bRouter, "B answers 404, where the entry states 201"},
		"a 500":                {createCase(interior, http.StatusInternalServerError, refusal("INTERNAL", "x"), func(tables map[string][]r4TableRow) { clear(tables) }), "B answers 500, where the entry states 201"},
		"a broker token's 201": {wtobV3AbsentCase(createReq(credBrokerPerson, trailing), http.StatusCreated, answer(nil), wtobV3AbsentHeader(key), bWindow(createTables(nil), http.StatusCreated, answer(nil), true, "/api/v2/going-runs")), "B answers 201, where the entry states 403"},
		"a run of another person": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["going_runs"][0] = wtobFxRow("id="+run, "added", nil, runRow(map[string]any{"author_login": "bob@example.test"}))
		}), "B's run is bob@example.test's"},
		"a run in another state": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["going_runs"][0] = wtobFxRow("id="+run, "added", nil, runRow(map[string]any{"state": "working"}))
		}), `B's new run is "working", not queued`},
		"an answer of another id":   {createCase(interior, http.StatusCreated, answer(map[string]any{"id": "0195d1a0-3242-7000-8000-00000000a077"}), nil), "B's run is"},
		"an answer of another time": {createCase(interior, http.StatusCreated, answer(map[string]any{"created_at": created.Add(time.Millisecond).UTC().Format(time.RFC3339Nano)}), nil), "B's run was created at"},
		"a grant of another kind": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["going_run_grants"][0] = wtobFxRow("run_id="+run, "added", nil, map[string]any{"run_id": run, "kind": "sign_in", "login": wtobFxPersonLogin, "token_id": nil})
		}), "B's grant is"},
		"a node of another kind": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["graph_nodes"] = append(tables["graph_nodes"], wtobFxRow("kind=issue,id=K-1", "added", nil, map[string]any{"kind": "issue", "id": "K-1"}))
		}), "graph_nodes row kind=issue,id=K-1, no node of the run's interaction"},
		"a node of another visibility": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["graph_nodes"][0] = wtobFxRow("kind=interaction,id="+run, "added", nil, map[string]any{"kind": "interaction", "id": run, "visibility": "public"})
		}), `B's interaction node has visibility "public"`},
		"a tuple of another node": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["graph_tuples"] = append(tables["graph_tuples"], wtobFxRow("seq=3", "added", nil, map[string]any{"seq": wtobFxNum(3), "from_kind": "issue", "from_id": "K-1"}))
		}), "graph_tuples row seq=3, no tuple of the run's interaction"},
		"a frame beside a create": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["going_run_events"] = []r4TableRow{wtobFxRow("run_id="+run+",sequence=1", "added", nil, map[string]any{"run_id": run})}
		}), "B's create changed going_run_events row"},
		"a plan row": {createCase(interior, http.StatusCreated, answer(nil), func(tables map[string][]r4TableRow) {
			tables["going_plans"] = []r4TableRow{wtobFxRow("run_id="+run, "added", nil, nil)}
		}), "B's create changed going_plans row"},
		"a run row beside a refusal": {brokerCreate(trailing, createTables(func(tables map[string][]r4TableRow) {
			delete(tables, "going_run_grants")
			delete(tables, "graph_nodes")
			delete(tables, "graph_tuples")
		})), "B's refusal changed going_runs row"},
		"another refusal text":       {stopCase(credBrokerPerson, interior, http.StatusForbidden, refusal("ACTOR_SESSION_MISMATCH", "another"), map[string][]r4TableRow{}), "B's answer is"},
		"a stop of another reason":   {stopCase(credPersonalPerson, interior, http.StatusOK, stopped, stopTables(func(_, after, _ map[string]any) { after["stop_reason"] = "STOPPED: x" })), "B's stopped run holds stop_reason"},
		"a stop past the window":     {stopCase(credPersonalPerson, interior, http.StatusOK, stopped, stopTables(func(_, after, _ map[string]any) { after["finished_at"] = at(wtobFxRWin.End.Add(time.Second)) })), "is outside B's window"},
		"a stop changing the words":  {stopCase(credPersonalPerson, interior, http.StatusOK, stopped, stopTables(func(_, after, _ map[string]any) { after["words"] = "other" })), "B's stop changed the run's words"},
		"a second frame":             {stopCase(credPersonalPerson, interior, http.StatusOK, stopped, stopTables(func(_, _, frame map[string]any) { frame["sequence"] = wtobFxNum(2) })), "not the run's first frame"},
		"a stop of a run not queued": {stopCase(credPersonalPerson, interior, http.StatusOK, stopped, stopTables(func(before, _, _ map[string]any) { before["state"] = "done" })), `B's run was "done" before the stop`},
		"a key row of another answer": {wtobV3AbsentCase(createReq(credPersonalPerson, interior), http.StatusCreated, answer(nil), wtobV3AbsentHeader(key), func() *identifierRequestEffectDelta {
			d := bWindow(createTables(nil), http.StatusCreated, answer(map[string]any{"words": "other"}), false, "")
			return d
		}()), "B's stored response is not its answer's body"},
		"a broker create with no proof": {wtobV3AbsentCase(createReq(credBrokerPerson, trailing), http.StatusForbidden, credential, wtobV3AbsentHeader(key), bWindow(map[string][]r4TableRow{}, http.StatusForbidden, credential, false, "")), "B's window added 0 dpop_proofs rows"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB76Answer))
	}
}
