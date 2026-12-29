package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestInvocationRefusalNamesEarlierCommittedSteps(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{ruleProject}, settle: time.Hour})
	createTestProject(t, rig.handler, ruleProject, "OTHER")
	rules := ruleRig{handler: rig.handler, database: rig.database, deps: rig.deps}
	issue := rules.file(t, "Invocation refusal", "in_progress", "")
	child := rules.file(t, "Open child prevents the invocation close", "todo", issue)
	other := createThreadComment(t, rig.handler, issue, map[string]any{"body": "Bob's comment stays."}, "bob")
	target := "/api/v2/comments/" + other.ID
	const id = "refused-invocation"
	digest := strings.Repeat("a", 64)
	invoke := func(request *http.Request, key string) *httptest.ResponseRecorder {
		t.Helper()
		request.Header.Set("Dispatch-Invocation-Id", id)
		request.Header.Set("Dispatch-Invocation-Digest", digest)
		request.Header.Set("Idempotency-Key", key)
		return rig.serve(request)
	}
	person := func(method, path string, body any, login string) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), login)
	}
	steps := func(response *httptest.ResponseRecorder, keys []string, statuses []int) {
		t.Helper()
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("refusal JSON: %v: %s", err, response.Body)
		}
		var got []map[string]json.RawMessage
		if err := json.Unmarshal(body["steps"], &got); err != nil || got == nil || len(got) != len(keys) {
			t.Fatalf("refusal must name earlier durable invocation steps %v: status=%d body=%s (%v)", keys, response.Code, response.Body, err)
		}
		for index, step := range got {
			want := map[string]json.RawMessage{
				"key":    json.RawMessage(fmt.Sprintf("%q", keys[index])),
				"state":  json.RawMessage(`"answered"`),
				"status": json.RawMessage(fmt.Sprint(statuses[index])),
			}
			if !reflect.DeepEqual(step, want) {
				t.Errorf("step %d = %s, want key=%q state=answered status=%d and no private members", index, body["steps"], keys[index], statuses[index])
			}
		}
		if length := response.Header().Get("Content-Length"); length != fmt.Sprint(response.Body.Len()) {
			t.Errorf("refusal Content-Length = %q for %d bytes", length, response.Body.Len())
		}
	}
	noDisclosure := func(response *httptest.ResponseRecorder) {
		t.Helper()
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if raw, exists := body["steps"]; exists && string(raw) != "[]" {
			t.Fatalf("refusal disclosed another invocation's steps: %d %s", response.Code, response.Body)
		}
	}

	baseline := rig.serve(person(http.MethodDelete, target, nil, "alice"))
	if code, _ := refusalOf(t, baseline); baseline.Code != http.StatusForbidden || code != "NOT_AUTHOR" {
		t.Fatalf("handler control: %d %s, want 403 NOT_AUTHOR", baseline.Code, baseline.Body)
	}
	written := invoke(person(http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Earlier durable note."}, "alice"), `"z-note"`)
	if written.Code != http.StatusCreated {
		t.Fatalf("earlier durable write: %d %s", written.Code, written.Body)
	}
	awaitBackgroundWrites(t, rig.served)
	beforeClose := databaseFingerprint(t, rig.database)
	closeRefusal := invoke(person(http.MethodPut, issueStatePath(issue), map[string]any{
		"state": "done", "reason": "A refused invocation close must post no reason.",
	}, "alice"), "atomic-close-refusal")
	if code, _ := refusalOf(t, closeRefusal); closeRefusal.Code != http.StatusConflict || code != "PARENT_STATUS_CONFLICT" {
		t.Fatalf("atomic close refusal: %d %s, want 409 PARENT_STATUS_CONFLICT", closeRefusal.Code, closeRefusal.Body)
	}
	steps(closeRefusal, []string{"z-note"}, []int{201})
	awaitBackgroundWrites(t, rig.served)
	afterClose := databaseFingerprint(t, rig.database)
	for _, table := range []string{"request_keys", "request_invocation_steps"} {
		delete(beforeClose, table)
		delete(afterClose, table)
	}
	assertUnchanged(t, "the invocation's refused atomic close", beforeClose, afterClose)
	rules.requireIssue(t, issue, "in_progress", "")
	rules.requireIssue(t, child, "todo", issue)
	if note := readThreadComment(t, rig.handler, decodeBody[model.Comment](t, written).ID); note.Body != "Earlier durable note." {
		t.Fatalf("refused close changed the earlier committed comment: %+v", note)
	}
	refused := invoke(person(http.MethodDelete, target, nil, "alice"), "handler-refusal")
	if code, _ := refusalOf(t, refused); refused.Code != baseline.Code || code != "NOT_AUTHOR" {
		t.Fatalf("handler refusal: %d %s, want unchanged 403 NOT_AUTHOR", refused.Code, refused.Body)
	}
	steps(refused, []string{"z-note"}, []int{201})
	members := decodeBody[map[string]any](t, refused)
	delete(members, "steps")
	if want := decodeBody[map[string]any](t, baseline); !reflect.DeepEqual(members, want) {
		t.Fatalf("enrichment changed refusal members: %v, want %v", members, want)
	}
	if refused.Header().Get("Idempotency-Key") != "handler-refusal" || refused.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("enrichment changed response headers: %v", refused.Header())
	}
	var saved []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `select k.response from request_keys k
		join request_invocation_steps s on s.login = k.login and s.physical_key = k.idempotency_key
		where s.login = 'alice' and s.step_key = 'handler-refusal'`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if string(saved) != refused.Body.String() {
		t.Fatalf("stored refusal = %s, want the enriched answer %s", saved, refused.Body)
	}

	noop := invoke(person(http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": "Unchanged text."}, "alice"), "noop")
	if noop.Code != http.StatusOK {
		t.Fatalf("uncommitted computation: %d %s", noop.Code, noop.Body)
	}
	for _, key := range []string{"noop", "handler-refusal", "atomic-close-refusal"} {
		var durable bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select k.committed_at is not null or k.recovery is not null
			from request_keys k join request_invocation_steps s on s.login = k.login and s.physical_key = k.idempotency_key
			where s.login = 'alice' and s.step_key = $1`, key).Scan(&durable); err != nil || durable {
			t.Fatalf("%s durable = %t (%v), want an uncommitted predecessor", key, durable, err)
		}
	}

	named := rules.file(t, "Partially closed parent", "in_progress", "")
	first := rules.file(t, "First child commits", "todo", named)
	second := rules.file(t, "Second child refuses", "todo", named)
	rig.served.statusChangeAfterStep = func(_ context.Context, step int) {
		if step == 0 {
			created := rules.send(t, createUnder(second, "Late child prevents close"))
			if created.Code != http.StatusCreated {
				t.Fatalf("late child: %d %s", created.Code, created.Body)
			}
		}
	}
	t.Cleanup(func() { rig.served.statusChangeAfterStep = nil })
	partial := invoke(person(http.MethodPatch, "/api/v2/issues/"+named, map[string]any{"status": "done", "include_children": true}, "alice"), "a-partial")
	rig.served.statusChangeAfterStep = nil
	if code, _ := refusalOf(t, partial); partial.Code != http.StatusConflict || code != "PARENT_STATUS_CONFLICT" {
		t.Fatalf("partial predecessor: %d %s, want stored 409 PARENT_STATUS_CONFLICT", partial.Code, partial.Body)
	}
	if got := changedOf(t, partial); !reflect.DeepEqual(got, []string{first + " done under " + named}) {
		t.Fatalf("partial predecessor lost its route members: %s", partial.Body)
	}
	steps(partial, []string{"z-note"}, []int{201})
	rules.requireIssue(t, first, "done", named)
	rules.requireIssue(t, second, "todo", named)

	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	seedExec(t, rig.database, "give the restricted caller its fixture project",
		`update projects set owner = 'alice' where key = $1`, ruleProject)
	caller := newBrokerCaller(t)
	allowed := liveNamedToken(caller.jkt)
	allowed.Projects = []string{ruleProject}
	outside := liveNamedToken(caller.jkt)
	outside.Projects = []string{"OTHER"}
	rig.broker.Says("refusal-other-project", outside)
	readOnly := personScopedTokenAnswer(caller.jkt)
	readOnly.ProjectScope = "read-person"
	readOnly.Scope = ciphertoken.ScopeRead
	rig.broker.Says("refusal-read-only", readOnly)
	for _, row := range []struct{ token, code string }{
		{"refusal-other-project", "PROJECT_SCOPE"},
		{"refusal-read-only", "READ_ONLY_TOKEN"},
	} {
		request := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", row.token, map[string]any{"body": "Must not be written."})
		request.Header.Set("X-Dispatch-User", "bob")
		response := invoke(request, "outer-"+row.token)
		if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != row.code {
			t.Fatalf("pre-key %s: %d %s, want 403 %s", row.token, response.Code, response.Body, row.code)
		}
		steps(response, []string{"a-partial", "z-note"}, []int{409, 201})
	}
	if countRows(t, rig.database, `select count(*) from request_invocation_steps where step_key like 'outer-%'`) != 0 {
		t.Fatal("pre-key refusals claimed invocation steps")
	}
	later := invoke(person(http.MethodDelete, target, nil, "alice"), "later-refusal")
	if later.Code != http.StatusForbidden {
		t.Fatalf("later handler refusal: %d %s", later.Code, later.Body)
	}
	steps(later, []string{"a-partial", "z-note"}, []int{409, 201})
	again := invoke(person(http.MethodDelete, target, nil, "alice"), `"handler-refusal"`)
	if again.Code != refused.Code || !replayed(again) || again.Body.String() != string(saved) || again.Header().Get("Idempotency-Key") != `"handler-refusal"` {
		t.Fatalf("saved refusal replay changed its extension: %d %s headers=%v, want %s", again.Code, again.Body, again.Header(), saved)
	}

	foreign := allowed
	foreign.Person = "bob"
	rig.broker.Says("refusal-foreign-owner", foreign)
	for _, row := range []struct {
		name, token, digest string
		invalid             bool
	}{
		{"foreign owner", "refusal-foreign-owner", digest, false},
		{"foreign digest", "refusal-other-project", strings.Repeat("b", 64), false},
		{"invalid invocation", "refusal-other-project", digest, true},
	} {
		request := caller.presenting(t, http.MethodDelete, "/api/v2/comments/"+decodeBody[model.Comment](t, written).ID, row.token, nil)
		if row.token == "refusal-other-project" {
			request = caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", row.token, map[string]any{"body": "Must not be written."})
		}
		request.Header.Set("Dispatch-Invocation-Id", id)
		request.Header.Set("Dispatch-Invocation-Digest", row.digest)
		request.Header.Set("Idempotency-Key", "isolated")
		if row.invalid {
			request.Header.Add("Dispatch-Invocation-Digest", digest)
		}
		response := rig.serve(request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s refusal: %d %s, want 403", row.name, response.Code, response.Body)
		}
		noDisclosure(response)
	}
	if stored := readThreadComment(t, rig.handler, other.ID); stored.Body != "Bob's comment stays." {
		t.Fatalf("refused delete changed Bob's comment: %+v", stored)
	}
}

func TestInvocationRefusalCapturePreservesStreamingAndItsBound(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusCreated, http.StatusTemporaryRedirect, http.StatusInternalServerError} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			response := httptest.NewRecorder()
			answer := &invocationRefusalWriter{ResponseWriter: response}
			answer.Header().Set("Content-Type", "text/plain")
			answer.WriteHeader(status)
			if response.Code != status {
				t.Fatalf("status %d was held, want immediate delivery", status)
			}
			if _, err := answer.Write([]byte("streamed")); err != nil || response.Body.String() != "streamed" || len(answer.body) != 0 {
				t.Fatalf("streaming answer: body=%q held=%d error=%v", response.Body, len(answer.body), err)
			}
		})
	}
	t.Run("successful JSON is never held", func(t *testing.T) {
		response := httptest.NewRecorder()
		answer := &invocationRefusalWriter{ResponseWriter: response}
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusCreated)
		if _, err := answer.Write([]byte(`{"progress":`)); err != nil || response.Code != http.StatusCreated || response.Body.String() != `{"progress":` || answer.holding {
			t.Fatalf("successful JSON was held: %d %q holding=%t (%v)", response.Code, response.Body, answer.holding, err)
		}
	})
	t.Run("flush releases an incomplete refusal unchanged", func(t *testing.T) {
		response := httptest.NewRecorder()
		answer := &invocationRefusalWriter{ResponseWriter: response}
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusForbidden)
		_, _ = answer.Write([]byte(`{"error":`))
		if response.Body.Len() != 0 {
			t.Fatal("a bounded refusal was delivered before it finished")
		}
		if err := http.NewResponseController(answer).Flush(); err != nil {
			t.Fatal(err)
		}
		if !response.Flushed || response.Code != http.StatusForbidden || response.Body.String() != `{"error":` || answer.holding {
			t.Fatalf("flush did not release the original refusal: %d %q flushed=%t holding=%t", response.Code, response.Body, response.Flushed, answer.holding)
		}
		_, _ = answer.Write([]byte(`"refused"}`))
		if response.Body.String() != `{"error":"refused"}` {
			t.Fatalf("write after flush corrupted the response: %q", response.Body)
		}
	})
	t.Run("an oversized refusal stops capture", func(t *testing.T) {
		response := httptest.NewRecorder()
		answer := &invocationRefusalWriter{ResponseWriter: response}
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusInternalServerError)
		prefix := `{"error":"`
		_, _ = answer.Write([]byte(prefix))
		chunk := strings.Repeat("x", keyedAnswerKept)
		if written, err := answer.Write([]byte(chunk)); err != nil || written != len(chunk) {
			t.Fatalf("oversized write = %d, %v", written, err)
		}
		_, _ = answer.Write([]byte(`"}`))
		if answer.holding || len(answer.body) != 0 || response.Code != http.StatusInternalServerError || response.Body.String() != prefix+chunk+`"}` {
			t.Fatalf("oversized refusal was retained or corrupted: holding=%t held=%d status=%d length=%d", answer.holding, len(answer.body), response.Code, response.Body.Len())
		}
	})
	t.Run("informational headers do not decide the final answer", func(t *testing.T) {
		response := &invocationRefusalProbe{header: http.Header{}}
		answer := &invocationRefusalWriter{ResponseWriter: response}
		answer.WriteHeader(http.StatusEarlyHints)
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusForbidden)
		_, _ = answer.Write([]byte(`{"error":"refused"}`))
		if !reflect.DeepEqual(response.statuses, []int{http.StatusEarlyHints}) || !answer.holding {
			t.Fatalf("informational response decided the refusal: statuses=%v holding=%t", response.statuses, answer.holding)
		}
		answer.Flush()
		if !reflect.DeepEqual(response.statuses, []int{http.StatusEarlyHints, http.StatusForbidden}) || response.body.String() != `{"error":"refused"}` || !response.flushed {
			t.Fatalf("final response after 103: statuses=%v body=%q flushed=%t", response.statuses, response.body.String(), response.flushed)
		}
		if answer.Unwrap() != response {
			t.Fatal("the response controller cannot reach the underlying writer")
		}
	})
}

type invocationRefusalProbe struct {
	header   http.Header
	statuses []int
	body     strings.Builder
	flushed  bool
}

func (w *invocationRefusalProbe) Header() http.Header         { return w.header }
func (w *invocationRefusalProbe) WriteHeader(status int)      { w.statuses = append(w.statuses, status) }
func (w *invocationRefusalProbe) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *invocationRefusalProbe) Flush()                      { w.flushed = true }

func TestInvocationRefusalEnriches5xxAndUnboundedStepLists(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	if _, err := rig.database.Pool.Exec(t.Context(), `create table invocation_refusal_5xx_writes (run integer not null)`); err != nil {
		t.Fatal(err)
	}
	mux := rig.v2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.runs.Add(1)
		switch r.PathValue("thing") {
		case "ok", "commit-500":
			tx, err := rig.database.Pool.Begin(r.Context())
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer tx.Rollback(r.Context())
			if _, err := tx.Exec(r.Context(), `insert into invocation_refusal_5xx_writes values ($1)`, run); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := tx.Commit(r.Context()); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if r.PathValue("thing") == "commit-500" {
				WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "INTERNAL", Error: "failed after commit"})
				return
			}
			answerRun(run, w, r)
		case "fail-500":
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "INTERNAL", Error: "later 500"})
		case "nested-write":
			admitCaller(r, resolvedCaller{actor: model.Actor{Kind: "user", ID: "bob", Credential: personCredential, Proven: true}, human: true})
			WriteJSON(w, http.StatusInternalServerError, errorBody{Code: "INTERNAL", Error: "failed after a write of its own"})
		case "refused":
			writeError(w, r, requestKeyMalformedRefusal.Code, "stored refusal")
		}
	})
	digest := strings.Repeat("a", 64)
	send := func(thing, id, d, key string) *httptest.ResponseRecorder {
		return invocationRequest(t, mux, http.MethodPost, "/api/v2/test/"+thing+"/writes", nil, "alice", id, d, key)
	}
	if first := send("ok", "refusal-5xx", digest, "step-1"); first.Code != http.StatusCreated {
		t.Fatalf("first durable step: %d %s", first.Code, first.Body)
	}
	afterCommit := send("commit-500", "refusal-5xx", digest, "step-2")
	if afterCommit.Code != http.StatusInternalServerError {
		t.Fatalf("commit then 500: %d %s", afterCommit.Code, afterCommit.Body)
	}
	if got := string(decodeBody[map[string]json.RawMessage](t, afterCommit)["steps"]); got != `[{"key":"step-1","state":"answered","status":201}]` {
		t.Fatalf("commit then 500 steps = %s, want only earlier step-1", got)
	}
	if length := afterCommit.Header().Get("Content-Length"); length != fmt.Sprint(afterCommit.Body.Len()) {
		t.Fatalf("commit then 500 Content-Length = %q for %d bytes", length, afterCommit.Body.Len())
	}
	later500 := send("fail-500", "refusal-5xx", digest, "step-3")
	if later500.Code != http.StatusInternalServerError {
		t.Fatalf("later 500: %d %s", later500.Code, later500.Body)
	}
	wantLater := `[{"key":"step-1","state":"answered","status":201},{"key":"step-2","state":"committed","status":null}]`
	if got := string(decodeBody[map[string]json.RawMessage](t, later500)["steps"]); got != wantLater {
		t.Fatalf("later 500 steps = %s, want %s", got, wantLater)
	}
	nested := send("nested-write", "refusal-5xx", digest, "step-4")
	if got := string(decodeBody[map[string]json.RawMessage](t, nested)["steps"]); nested.Code != http.StatusInternalServerError || got != wantLater {
		t.Fatalf("a refusal after a write that another caller's gate admitted: %d steps = %s, want the request's own caller's %s", nested.Code, got, wantLater)
	}

	largeDigest := strings.Repeat("c", 64)
	const generation = "40000000-0000-4000-8000-000000000099"
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest)
		values ('alice', 'large-refusal', $1::uuid, $2)`, generation, largeDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `with keys as (
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, committed_at)
		select 'alice',
		       '/' || $1 || '/s-' || lpad(n::text, 5, '0') || '-' || repeat('k', 112),
		       'step-digest', 'POST', '/api/v2/test/ok/writes', null, 201, now()
		from generate_series(1, 7000) as n
		returning login, idempotency_key
	)
	insert into request_invocation_steps (login, generation, step_key, physical_key)
	select login, $1::uuid, split_part(idempotency_key, '/', 3), idempotency_key from keys`, generation); err != nil {
		t.Fatal(err)
	}
	large := send("refused", "large-refusal", largeDigest, "final-refusal")
	if large.Code != http.StatusBadRequest || large.Body.Len() <= keyedAnswerKept {
		t.Fatalf("large refusal: status=%d length=%d, want 400 and >%d bytes", large.Code, large.Body.Len(), keyedAnswerKept)
	}
	if length := large.Header().Get("Content-Length"); length != fmt.Sprint(large.Body.Len()) {
		t.Fatalf("large refusal Content-Length = %q for %d bytes", length, large.Body.Len())
	}
	var decoded struct {
		Steps []struct {
			Key    string `json:"key"`
			State  string `json:"state"`
			Status *int   `json:"status"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(large.Body.Bytes(), &decoded); err != nil || len(decoded.Steps) != 7000 {
		t.Fatalf("large refusal steps = %d (%v), want all 7000 durable steps", len(decoded.Steps), err)
	}
	if decoded.Steps[0].Key != "s-00001-"+strings.Repeat("k", 112) || decoded.Steps[6999].Key != "s-07000-"+strings.Repeat("k", 112) {
		t.Fatalf("large refusal bounds = %q .. %q", decoded.Steps[0].Key, decoded.Steps[6999].Key)
	}
	again := send("refused", "large-refusal", largeDigest, `"final-refusal"`)
	if again.Code != large.Code || !replayed(again) || again.Body.String() != large.Body.String() {
		t.Fatalf("large refusal replay: status=%d replayed=%t length=%d, want %d bytes unchanged", again.Code, replayed(again), again.Body.Len(), large.Body.Len())
	}
}
