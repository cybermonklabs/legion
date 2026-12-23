package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The rule tests of WB-76 and WB-77, the write routes B'' 298a7f84 adds and W's router does not
// mount. No census has compared them yet: each case is built from the values 298a7f84 writes, as
// the entry states them.

// wtobV3AbsentCase is a refusal-build case of a route W does not mount: W's router 404 for the
// request's method and path, its window holding each table and log B's holds, as both stacks
// capture the same ones, with no row and no call, beside B's answer and window.
func wtobV3AbsentCase(req identifierWToBRequest, bStatus int, bBody string, bHeader http.Header, b *identifierRequestEffectDelta) identifierWToBCase {
	sent := &identifierSentRequest{Method: req.Method, Pattern: req.Pattern, Path: req.Path, RawQuery: req.RawQuery, Body: req.Body, Credential: req.Credential, IdempotencyKey: req.IdempotencyKey}
	code, hint, link := "NO_ROUTE", "GET /api/v2 lists every route", wtobLinkV2ServiceDesc
	if len(req.Path) > 7 && req.Path[:8] == "/api/v1/" {
		code, hint, link = "NOT_FOUND", "GET /api/v1 lists every route", wtobLinkV1Index
	}
	router := `{"code":"` + code + `","error":"no route for ` + req.Method + ` ` + req.Path + `","hint":"` + hint + `"}` + "\n"
	tables, calls, probes := map[string][]r4TableRow{}, map[string][]map[string]any{}, map[string]int64{}
	for table := range b.Tables {
		tables[table] = []r4TableRow{}
	}
	for log := range b.Calls {
		calls[log] = []map[string]any{}
	}
	for probe := range b.Probes {
		probes[probe] = 0
	}
	w := wtobFxDelta(wtobFxLWin, tables, calls, probes)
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

// wtobV3TestWB77 holds the member and access writes to W's router 404 and B's answers: a person's
// PUT and DELETE on the list and the visibility write, each bound to its event, its project's seq,
// its record, its list row, its revision fold, its recipients read and its copy; the members write
// refused ADMIN_REQUIRED; a broker token naming another session refused first. Each near miss fails
// by the entry's name, and the same rules in B-to-H and no rule fail.
func wtobV3TestWB77(t *testing.T) {
	const project, listed, key, tokenID = "A7", "actrow-listed-7@example.com", "k-77", "0195d1a0-3242-7000-8000-0000000000b7"
	const subject = "notifications.dispatch.project." + project + ".project.access_changed"
	at := func(d time.Duration) string {
		return wtobFxRWin.Start.Add(d).Format("2006-01-02T15:04:05.999999-07:00")
	}
	token := identifierWindowToken{ID: tokenID, Owner: wtobFxPersonLogin, Name: "actrow-approve", Scopes: []string{"person", "approve"}}
	personalAct := map[string]any{"session": "left\rright", "token_id": tokenID, "token_name": "actrow-approve", "scopes": []any{"person", "approve"}}
	brokerAct := map[string]any{"session": wtobFxBrokerSession, "session_proven": true, "scopes": []any{"person", "approve"}}
	actor := func(act map[string]any) map[string]any {
		return map[string]any{"kind": "user", "id": wtobFxPersonLogin, "proven": true, "act": maps.Clone(act)}
	}
	request := func(method, pattern, path, query string, cred identifierCredentialKind) identifierWToBRequest {
		r := identifierWToBRequest{Method: method, Pattern: pattern, Path: path, RawQuery: query, Credential: cred}
		if strings.HasPrefix(path, "/api/v2/") {
			r.IdempotencyKey, r.Replay = key, wtobReplayFresh
		}
		if cred == credBrokerPerson {
			r.ProvedSession = wtobFxBrokerSession
		}
		return r
	}
	type window struct {
		tables map[string][]r4TableRow
		calls  map[string][]map[string]any
	}
	changed := func(change, principal string, act map[string]any, edit func(*window)) window {
		event := map[string]any{"id": wtobFxNum(41), "type": "project.access_changed", "project_key": project, "seq": wtobFxNum(3), "notify": false,
			"payload": map[string]any{"project": project, "change": change, "visibility": "public", "rank_revision": wtobFxNum(2)}, "actor": actor(act), "created_at": at(time.Second)}
		row := func(seq int64) map[string]any {
			return map[string]any{"key": project, "owner": wtobFxPersonLogin, "visibility": "public", "last_seq": wtobFxNum(seq), "slack_channels": []any{}}
		}
		w := window{tables: map[string][]r4TableRow{
			"events":                 {wtobFxRow("id=41", "added", nil, event)},
			"projects":               {wtobFxRow("key="+project, "changed", row(2), row(3))},
			"project_access_changes": {wtobFxRow("event_id=41", "added", nil, map[string]any{"event_id": wtobFxNum(41), "principal": principal, "owner": wtobFxPersonLogin, "visibility": "public"})},
		}, calls: map[string][]map[string]any{
			"listener": {wtobFxInterestCall(subject)},
			"nats":     {wtobFxNote(9, subject, wtobFxOutbox(41, subject, "{}"), wtobFxHeaders("Nats-Msg-Id", bus.ForwardMsgID("dispatch-41", subject), "Nats-Expected-Stream", wtobFxNotificationStream))},
		}}
		revision := func(op string, weight int64, xid string) r4TableRow {
			image := map[string]any{"project_key": project, "weight": wtobFxNum(weight), "xid": xid}
			if op == "added" {
				return wtobFxRow("q-"+xid, op, nil, image)
			}
			return wtobFxRow("q-"+xid, op, image, nil)
		}
		switch change {
		case "person_added":
			w.tables["project_access"] = []r4TableRow{wtobFxRow("principal="+listed, "added", nil, map[string]any{"project_key": project, "principal_kind": "person", "principal": listed, "added_by": actor(act)})}
			w.tables["question_project_revisions"] = []r4TableRow{revision("added", 1, "900")}
		case "person_removed":
			w.tables["project_access"] = []r4TableRow{wtobFxRow("principal="+listed, "deleted", map[string]any{"project_key": project, "principal_kind": "person", "principal": listed, "added_by": actor(act)}, nil)}
			w.tables["question_project_revisions"] = []r4TableRow{revision("deleted", 1, "800"), revision("deleted", 2, "810"), revision("added", 4, "900")}
		}
		if edit != nil {
			edit(&w)
		}
		return w
	}
	accessBody := func(people, absent []any, edit func(map[string]any)) string {
		out := map[string]any{"project": project, "owner": wtobFxPersonLogin, "visibility": "public", "people": people, "groups": []any{}, "slack_channels": []any{},
			"slack_channels_changed_at": nil, "not_signed_in": absent, "write_recipients": map[string]any{"known": true, "items": []any{}, "event_ids": []any{41}}}
		if edit != nil {
			edit(out)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	build := func(req identifierWToBRequest, status int, body string, w window) identifierWToBCase {
		if req.IdempotencyKey != "" {
			w.tables["request_keys"] = append(w.tables["request_keys"], wtobV3AbsentKeyRow(key, status, body, wtobLinkV2ServiceDesc))
		}
		if w.calls == nil {
			w.calls = map[string][]map[string]any{}
		}
		w.calls["broker-introspection"] = []map[string]any{}
		if req.Credential == credBrokerPerson {
			w.tables["dpop_proofs"] = []r4TableRow{wtobFxRow("jti=j-1", "added", nil, map[string]any{"jti": "j-1", "htu": "http://127.0.0.1:8080" + req.Path})}
			w.calls["broker-introspection"] = []map[string]any{{"escaped_path": "/v1/oauth/introspect"}}
		}
		d := wtobFxDelta(wtobFxRWin, w.tables, w.calls, map[string]int64{"listener_requests": int64(len(w.calls["listener"])), "nats_stream_head": int64(len(w.calls["nats"]))})
		d.Tokens = []identifierWindowToken{token}
		header := wtobV3AbsentHeader(key)
		if req.IdempotencyKey == "" {
			header = http.Header{"Content-Type": {"application/json"}, "Vary": wtobVaryLines}
		}
		c := wtobV3AbsentCase(req, status, body, header, d)
		if strings.HasPrefix(req.Path, "/api/v1/") {
			c.B.Header["Link"] = []string{wtobV1Successor(&c)}
		}
		return c
	}
	const persons, access, members = "/api/v2/projects/{key}/access/persons/{email}", "/api/v2/projects/{key}/access", "/api/v2/members/{email}"
	personsPath := "/api/v2/projects/" + project + "/access/persons/" + listed
	personalQuery := "session=left%0Dright"
	put := func(w window, body string) identifierWToBCase {
		return build(request(http.MethodPut, persons, personsPath, personalQuery, credPersonalPerson), http.StatusOK, body, w)
	}
	added := accessBody([]any{listed}, []any{listed}, nil)
	recorded := put(changed("person_added", listed, personalAct, nil), added)
	brokerDelete := build(request(http.MethodDelete, "/api/v1/projects/{key}/access/persons/{email}", "/api/v1/projects/"+project+"/access/persons/"+listed,
		"session="+wtobFxBrokerSession+"%0D", credBrokerPerson), http.StatusOK, accessBody([]any{}, []any{}, nil), changed("person_removed", listed, brokerAct, nil))
	refusal := func(code, text string) string {
		raw, err := json.Marshal(map[string]any{"code": code, "error": text})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	empty := func() window { return window{tables: map[string][]r4TableRow{}} }
	admin := refusal("ADMIN_REQUIRED", wtobWB77AdminText)
	mismatch := refusal("ACTOR_SESSION_MISMATCH", wtobSessionParamText)
	for name, c := range map[string]identifierWToBCase{
		"a person's PUT on the list":             recorded,
		"a broker token's own DELETE on /api/v1": brokerDelete,
		"the visibility write": build(request(http.MethodPut, access, "/api/v2/projects/"+project+"/access", personalQuery, credPersonalPerson), http.StatusOK,
			accessBody([]any{}, []any{}, nil), changed("visibility", "", personalAct, nil)),
		"the members write": build(request(http.MethodPut, members, "/api/v2/members/"+listed, personalQuery, credPersonalPerson), http.StatusForbidden, admin, empty()),
		"a broker token naming another session": build(request(http.MethodPut, "/api/v1/members/{email}", "/api/v1/members/"+listed, "session=ses%0Dother", credBrokerPerson),
			http.StatusForbidden, mismatch, empty()),
	} {
		wtobFxExpect(t, name, true, wtobFxAnswers(compareWToB, c, wtobWB77Answer))
	}
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB77Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	edited := func(edit func(*window)) window { return changed("person_added", listed, personalAct, edit) }
	eventEdit := func(edit func(map[string]any)) window {
		return edited(func(w *window) { edit(wtobFxImage(w.tables["events"][0], "after")) })
	}
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a 2xx on members": {build(request(http.MethodPut, members, "/api/v2/members/"+listed, personalQuery, credPersonalPerson), http.StatusOK, `{"email":"x"}`+"\n", empty()),
			"B answers 200, where the entry states 403"},
		"a 2xx to a broker naming another session": {build(request(http.MethodPut, persons, personsPath, "session=ses%0Dother", credBrokerPerson), http.StatusOK, added, changed("person_added", listed, brokerAct, nil)),
			"B answers 200, where the entry states 403"},
		"PROJECT_OWNER_REQUIRED on the person's project": {build(request(http.MethodPut, persons, personsPath, personalQuery, credPersonalPerson), http.StatusForbidden,
			refusal("PROJECT_OWNER_REQUIRED", "only the project's owner or an administrator of this Dispatch changes who may see it"), empty()), "B answers 403, where the entry states 200"},
		"a 400 ACT_SESSION_INPUT": {build(request(http.MethodPut, persons, personsPath, personalQuery, credPersonalPerson), http.StatusBadRequest, refusal("ACT_SESSION_INPUT", "x"), empty()),
			"B answers 400, where the entry states 200"},
		"another change":           {put(eventEdit(func(e map[string]any) { e["payload"].(map[string]any)["change"] = "person_removed" }), added), "not the person_added change of A7"},
		"an event of another type": {put(eventEdit(func(e map[string]any) { e["type"] = "project.created" }), added), "not project.access_changed of A7"},
		"an event that notifies":   {put(eventEdit(func(e map[string]any) { e["notify"] = true }), added), "B's event has notify true"},
		"another visibility":       {put(eventEdit(func(e map[string]any) { e["payload"].(map[string]any)["visibility"] = "private" }), added), "B's event payload is"},
		"a second event": {put(edited(func(w *window) {
			w.tables["events"] = append(w.tables["events"], wtobFxRow("id=42", "added", nil, map[string]any{"id": wtobFxNum(42)}))
		}), added), "B's window changed 2 events rows"},
		"another act session":              {put(eventEdit(func(e map[string]any) { e["actor"].(map[string]any)["act"].(map[string]any)["session"] = "left" }), added), "not the personal token's"},
		"another token":                    {put(eventEdit(func(e map[string]any) { e["actor"].(map[string]any)["act"].(map[string]any)["token_id"] = "t-other" }), added), `B's event act names token "t-other"`},
		"another actor":                    {put(eventEdit(func(e map[string]any) { e["actor"].(map[string]any)["id"] = "bob@example.test" }), added), "B's event actor is"},
		"a project change beyond last_seq": {put(edited(func(w *window) { wtobFxImage(w.tables["projects"][0], "after")["visibility"] = "private" }), added), "B changed project A7 beyond its last_seq"},
		"a seq not the project's next":     {put(eventEdit(func(e map[string]any) { e["seq"] = wtobFxNum(4) }), added), "B's event has seq 4"},
		"a record of another principal":    {put(edited(func(w *window) { wtobFxImage(w.tables["project_access_changes"][0], "after")["principal"] = "" }), added), "B's project_access_changes rows are not"},
		"a list row of another person":     {put(edited(func(w *window) { wtobFxImage(w.tables["project_access"][0], "after")["principal"] = "x@example.com" }), added), "B's project_access row holds principal"},
		"a list row of another lister":     {put(edited(func(w *window) { wtobFxImage(w.tables["project_access"][0], "after")["added_by"] = actor(brokerAct) }), added), "B's project_access row holds added_by"},
		"a fold of another weight": {put(edited(func(w *window) {
			wtobFxImage(w.tables["question_project_revisions"][0], "after")["weight"] = wtobFxNum(2)
		}), added), "weighs 2, where the fold's is 1"},
		"a fold of another project": {put(edited(func(w *window) {
			w.tables["question_project_revisions"] = append(w.tables["question_project_revisions"], wtobFxRow("q-1", "deleted", map[string]any{"project_key": "B9", "weight": wtobFxNum(1), "xid": "1"}, nil))
		}), added), "no row of project A7"},
		"a list row beside the visibility write": {build(request(http.MethodPut, access, "/api/v2/projects/"+project+"/access", personalQuery, credPersonalPerson), http.StatusOK,
			accessBody([]any{}, []any{}, nil), changed("visibility", "", personalAct, func(w *window) {
				w.tables["project_access"] = []r4TableRow{wtobFxRow("principal=x", "added", nil, map[string]any{})}
			})), "B's visibility write changed project_access row"},
		"a copy on another subject": {put(edited(func(w *window) {
			w.calls["nats"][0]["subject"] = "notifications.dispatch.project.A7.other"
		}), added), "B copied the access change to"},
		"no recipients read":        {put(edited(func(w *window) { w.calls["listener"] = nil }), added), "B read the interests of " + subject + " 0 times"},
		"people without the person": {put(changed("person_added", listed, personalAct, nil), accessBody([]any{}, []any{}, nil)), "B's people [] after a person_added"},
		"another audience": {put(changed("person_added", listed, personalAct, nil), accessBody([]any{listed}, []any{listed}, func(m map[string]any) {
			m["write_recipients"] = map[string]any{"known": true, "items": []any{}, "event_ids": []any{}}
		})), "B's project access is"},
		"an event beside a refusal": {build(request(http.MethodPut, members, "/api/v2/members/"+listed, personalQuery, credPersonalPerson), http.StatusForbidden, admin,
			changed("visibility", "", personalAct, nil)), "B's refusal changed events row id=41"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB77Answer))
	}
	// The approval token rides in the request's own Authorization; WB-54 reads its row by that
	// header (identifierSentRequest.Token), whatever credential kind carried it, and WB-77's take-out
	// of B's key row holds the expiry the row keeps to the same token (wtobFxStoredHeaders).
	const expires = "2027-03-17T12:01:00.5Z"
	expiring := func(token identifierSentToken, stored string) identifierWToBCase {
		c := put(changed("person_added", listed, personalAct, nil), added)
		c.Request.Token = token
		c.B.Header[wtobWB54Header] = []string{expires}
		wtobFxImage(c.B.RequestEffects.Tables["request_keys"][0], "after")["headers"].(map[string]any)[wtobWB54Header] = []any{stored}
		return c
	}
	wtobFxExpect(t, "beside WB-54's token expiry", true, wtobFxAnswers(compareWToB, expiring(identifierSentToken{Expires: expires}, expires), wtobWB54Answer, wtobWB77Answer))
	wtobV3ExpectNamed(t, "a kept expiry not the token's", "WB-54: the kept row stores", wtobFxAnswers(compareWToB,
		expiring(identifierSentToken{Expires: expires}, "2027-03-18T12:01:00.5Z"), wtobWB54Answer, wtobWB77Answer))
	wtobV3ExpectNamed(t, "a token whose row was not read", "WB-54: B names a token expiry, and B's row of the token the request presented was not read", wtobFxAnswers(compareWToB,
		expiring(identifierSentToken{Unread: "no row"}, expires), wtobWB54Answer, wtobWB77Answer))
}
