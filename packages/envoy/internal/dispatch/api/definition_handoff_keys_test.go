package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A Define must not keep an ask's former addressee after the handoff commits,
// whether the handoff has already refreshed the children or the new child is
// still invisible to that refresh. Hold each real write after its statement
// succeeds and before its transaction commits.
func TestDefineKeepsCommittedAskPartiesAcrossHandoff(t *testing.T) {
	for _, owner := range []string{"issue", "project_document"} {
		for _, first := range []string{"handoff_first", "definition_first"} {
			t.Run(owner+"/"+first, func(t *testing.T) {
				testDefineHandoffKeys(t, owner, first == "handoff_first")
			})
		}
	}
}

func testDefineHandoffKeys(t *testing.T, owner string, handoffFirst bool) {
	t.Helper()
	heldSQL := "insert into definitions ("
	if handoffFirst {
		heldSQL = "update asks set asked_of ="
	}
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "held" && strings.HasPrefix(strings.Join(strings.Fields(s.SQL), " "), heldSQL)
	})
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{tracer: trace, defineBound: 45 * time.Second})
	defer trace.Release()
	seedPeople(t, rig.database, "carol@example.com")
	doc := createProjectDocument(t, rig.handler, "RWD", "Handoff notes", "# Notes\n\nThe store holds the text.\n")
	disjointIssueResponse := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "RWD", "title": "Disjoint issue", "spec": "The store holds the text.",
	}, "alice")
	if disjointIssueResponse.Code != http.StatusCreated {
		t.Fatalf("create disjoint issue in the seeded project: status=%d body=%s", disjointIssueResponse.Code, disjointIssueResponse.Body.String())
	}
	otherIssue := decodeBody[struct {
		Key string `json:"key"`
	}](t, disjointIssueResponse)
	openAsk := func(path string) string {
		t.Helper()
		r := agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
			"question": "Does the store hold this?", "asked_of": "bob",
			"actor": map[string]string{"kind": "session", "id": askWriter},
		}, "agent-token")
		if r.Code != http.StatusCreated {
			t.Fatalf("setup: open ask on %s: %d %s", path, r.Code, r.Body)
		}
		return decodeBody[model.Ask](t, r).ID
	}
	path := "/api/v1/issues/" + rig.issue + "/asks"
	if owner == "project_document" {
		path = "/api/v1/artifacts/" + doc.ID + "/asks"
	}
	askID := openAsk(path)
	otherAsk := openAsk("/api/v1/issues/" + otherIssue.Key + "/asks")
	oldParties := []string{"person:bob", "session:s-writer"}
	newParties := []string{"person:carol@example.com", "session:s-writer"}
	askBody := func(id string) map[string]any { return map[string]any{"ask_id": id, "words": []string{"store"}} }
	readDefinition := func(r *httptest.ResponseRecorder) definitionRead {
		t.Helper()
		if r.Code != http.StatusCreated {
			t.Fatalf("Define did not commit: %d %s", r.Code, r.Body)
		}
		d := decodeBody[definitionRead](t, r)
		if d.ID == "" || d.Person != "alice" || d.Failure != "" || len(d.Definitions) != 1 || d.Definitions[0].Words != "store" {
			t.Fatalf("Define did not produce its real result: %+v", d)
		}
		return d
	}
	define := func(body map[string]any) definitionRead {
		t.Helper()
		return readDefinition(dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/definitions", body, "alice"))
	}
	readParties := func(ctx context.Context, d definitionRead, ask, artifact *string) []string {
		t.Helper()
		var project string
		var owner *string
		var parties []string
		var use bool
		var onSubject bool
		if err := rig.database.Pool.QueryRow(ctx, `
			select d.project, d.owner, d.parties,
			       d.ask_id is not distinct from $2::uuid and d.artifact_id is not distinct from $3::uuid,
			       exists (select 1 from word_questions q where q.text_key = 'define:' || d.id::text and q.person = 'alice' and q.source = 'define')
			from definitions d where d.id = $1::uuid and d.person = 'alice'`, d.ID, ask, artifact).
			Scan(&project, &owner, &parties, &onSubject, &use); err != nil {
			t.Fatalf("inspect the committed definition %s on a separate backend: %v", d.ID, err)
		}
		if project != "RWD" || owner != nil || !onSubject || !use {
			t.Fatalf("definition %s has project=%q owner=%v subject matches=%t Define use=%t", d.ID, project, owner, onSubject, use)
		}
		return parties
	}
	wantParties := func(what string, got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Fatalf("%s: committed parties %#v, want %#v", what, got, want)
		}
	}
	wantAsk := func(ctx context.Context, addressee string, want []string) {
		t.Helper()
		var named, project string
		var keyOwner *string
		var parties []string
		if err := rig.database.Pool.QueryRow(ctx, `select asked_of, project_key, owner, parties from asks where id = $1::uuid`, askID).
			Scan(&named, &project, &keyOwner, &parties); err != nil {
			t.Fatalf("inspect the committed ask: %v", err)
		}
		if named != addressee || project != "RWD" || keyOwner != nil {
			t.Fatalf("ask %s has addressee=%q project=%q owner=%v; want %q, RWD, null", askID, named, project, keyOwner, addressee)
		}
		wantParties("ask "+askID, parties, want)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	wantAsk(ctx, "bob", oldParties)
	existing := define(askBody(askID))
	wantParties("existing child before handoff", readParties(ctx, existing, &askID, nil), oldParties)
	documentOnly := define(map[string]any{"document": doc.ID, "words": []string{"store"}})
	wantParties("document without ask before overlap", readParties(ctx, documentOnly, nil, &doc.ID), nil)

	send := func(req *http.Request, mark string) <-chan *httptest.ResponseRecorder {
		req = req.WithContext(crossRankMark(ctx, mark))
		replies := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r := httptest.NewRecorder()
			rig.handler.ServeHTTP(r, req)
			replies <- r
		}()
		return replies
	}
	handoff := newDispatchRequest(t, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of", map[string]any{"asked_of": "carol@example.com"}, "alice")
	definition := newDispatchRequest(t, http.MethodPost, "/api/v2/definitions", askBody(askID), "alice")
	first, second := handoff, definition
	if !handoffFirst {
		first, second = second, first
	}
	firstReply := send(first, "held")
	var held crossRankStatement
	pollUntil(t, 8*time.Second, "first write to reach its post-statement gate", func() bool {
		select {
		case held = <-trace.arrived:
			return true
		case r := <-firstReply:
			t.Fatalf("first write returned before its gate: %d %s", r.Code, r.Body)
		default:
		}
		return false
	})
	var inXact bool
	if err := rig.database.Pool.QueryRow(ctx, `select exists (
		select 1 from pg_stat_activity where pid = $1::int and datname = current_database()
		and state = 'idle in transaction' and backend_xid is not null and query = $2 and pid <> pg_backend_pid())`, held.PID, held.SQL).
		Scan(&inXact); err != nil || !inXact {
		t.Fatalf("fixture did not hold a live writing backend %d after %q: in transaction=%t err=%v", held.PID, held.SQL, inXact, err)
	}
	t.Logf("held backend=%d after %s; ask=%s", held.PID, heldSQL, askID)
	wantAsk(ctx, "bob", oldParties)
	wantParties("held write has not changed the visible old child", readParties(ctx, existing, &askID, nil), oldParties)
	if n := countRows(t, rig.database, `select count(*) from definitions where ask_id = $1::uuid`, askID); n != 1 {
		t.Fatalf("fixture: sees %d definitions before the second operation, want only the pre-existing committed child", n)
	}

	other := send(newDispatchRequest(t, http.MethodPost, "/api/v2/definitions", askBody(otherAsk), "alice"), "disjoint")
	var disjoint definitionRead
	pollUntil(t, 8*time.Second, "disjoint Define to commit with the gate still held", func() bool {
		select {
		case r := <-other:
			disjoint = readDefinition(r)
			return true
		default:
			return false
		}
	})
	wantParties("disjoint child while gate is held", readParties(ctx, disjoint, &otherAsk, nil), oldParties)
	t.Logf("control: committed definition %s on disjoint ask %s while backend %d was held", disjoint.ID, otherAsk, held.PID)

	secondReply := send(second, "overlap")
	waitSQL := "update asks set asked_of ="
	if handoffFirst {
		waitSQL = "insert into definitions ("
	}
	waited := false
	var secondAnswer *httptest.ResponseRecorder
	pollUntil(t, 8*time.Second, "second operation to answer or wait on the exact held backend", func() bool {
		select {
		case secondAnswer = <-secondReply:
			t.Logf("overlap answered HTTP %d before release of backend %d", secondAnswer.Code, held.PID)
			return true
		default:
		}
		pid := trace.txBackend("overlap")
		if pid == 0 || pid == held.PID {
			return false
		}
		var lock, query string
		if err := rig.database.Pool.QueryRow(ctx, `select coalesce((
			select wait_event from pg_stat_activity where pid = $1::int and datname = current_database()
			and wait_event_type = 'Lock' and $2::int = any(pg_blocking_pids(pid))), ''),
			coalesce((select query from pg_stat_activity where pid = $1::int and datname = current_database()), '')`, pid, held.PID).
			Scan(&lock, &query); err != nil {
			t.Fatalf("observe overlap backend %d versus held backend %d: %v", pid, held.PID, err)
		}
		if lock == "" {
			return false
		}
		waited = strings.HasPrefix(strings.Join(strings.Fields(query), " "), waitSQL)
		t.Logf("overlap backend=%d waited on held backend=%d at %s: %q", pid, held.PID, lock, query)
		return true
	})
	if ctx.Err() != nil {
		t.Fatalf("fixture lost its held-request bound before release: %v", ctx.Err())
	}
	if secondAnswer != nil {
		if handoffFirst {
			early := readDefinition(secondAnswer)
			t.Logf("before releasing handoff: definition=%s committed parties=%v", early.ID, readParties(ctx, early, &askID, nil))
			wantAsk(ctx, "bob", oldParties)
		} else {
			if secondAnswer.Code != http.StatusOK {
				t.Fatalf("overlapping handoff did not commit: %d %s", secondAnswer.Code, secondAnswer.Body)
			}
			wantAsk(ctx, "carol@example.com", newParties)
			wantParties("visible child at completed handoff", readParties(ctx, existing, &askID, nil), newParties)
			if n := countRows(t, rig.database, `select count(*) from definitions where ask_id = $1::uuid`, askID); n != 1 {
				t.Fatalf("fixture: sees %d definitions before releasing the held Define, want only the pre-existing child", n)
			}
		}
	}
	trace.Release()
	var firstAnswer *httptest.ResponseRecorder
	pollUntil(t, 8*time.Second, "first operation to finish after release", func() bool {
		select {
		case firstAnswer = <-firstReply:
			return true
		default:
			return false
		}
	})
	if secondAnswer == nil {
		pollUntil(t, 8*time.Second, "second operation to finish after release", func() bool {
			select {
			case secondAnswer = <-secondReply:
				return true
			default:
				return false
			}
		})
	}
	moved, defined := firstAnswer, secondAnswer
	if !handoffFirst {
		moved, defined = defined, moved
	}
	if moved.Code != http.StatusOK {
		t.Fatalf("handoff did not commit: %d %s", moved.Code, moved.Body)
	}
	m := decodeBody[model.Ask](t, moved)
	if m.ID != askID || m.AskedOf == nil || *m.AskedOf != "carol@example.com" {
		t.Fatalf("handoff did not move the expected ask: %+v", m)
	}
	raced := readDefinition(defined)
	wantAsk(ctx, "carol@example.com", newParties)
	wantParties("already committed child was rekeyed", readParties(ctx, existing, &askID, nil), newParties)
	wantParties("disjoint child was unchanged", readParties(ctx, disjoint, &otherAsk, nil), oldParties)
	wantParties("document without ask was unchanged", readParties(ctx, documentOnly, nil, &doc.ID), nil)
	serial := define(askBody(askID))
	wantParties("serial Define after handoff", readParties(ctx, serial, &askID, nil), newParties)
	t.Logf("controls: handoff and Define committed; existing=%s serial=%s took %v; document=%s and disjoint=%s unchanged", existing.ID, serial.ID, newParties, documentOnly.ID, disjoint.ID)

	got := readParties(ctx, raced, &askID, nil)
	switch {
	case slices.Equal(got, oldParties):
		t.Fatalf("stale definition after both commits: definition=%s ask=%s parties=%v want=%v", raced.ID, askID, got, newParties)
	case !slices.Equal(got, newParties):
		t.Fatalf("definition %s on ask %s has committed parties=%v, want %v", raced.ID, askID, got, newParties)
	}
	if !waited {
		t.Fatalf("overlapping request did not wait on backend %d at %q", held.PID, waitSQL)
	}
	t.Logf("definition after both commits: definition=%s ask=%s parties=%v", raced.ID, askID, got)
}
