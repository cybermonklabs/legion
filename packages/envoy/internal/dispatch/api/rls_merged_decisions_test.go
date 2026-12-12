package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// T is tied to HUSH alone, but decides on OPEN while every project is public.
// The other decision is on HUSH's own document, so hiding HUSH tests both row classes.
func mergedDecisionWorld(t *testing.T) (*actorSightWorld, decisionDocument, decisionDocument, string) {
	t.Helper()
	w := newActorSightWorld(t)
	written := decodeBody[uploadedArtifact](t, wantStatus(t, "T's decision on OPEN", w.bearer(t, "agent-token", http.MethodPost,
		"/api/v1/issues/"+w.issue+"/artifacts", map[string]any{
			"name": "choices.md", "content": ":::decision{#choice}\nThe visible choice.\n:::\n",
			"actor": claimActorBody(sightHidden, sightHiddenTitle),
		}), http.StatusCreated))
	visible := readDecisionDocument(t, w.database, w.issue, written.Artifact.Slug)
	hidden := createdIssue(t, "HUSH's decision", w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsHush, "title": "The hidden decision", "spec": ":::decision{#secret}\nThe hidden choice.\n:::\n",
	}, http.StatusCreated))
	hiddenDoc := readDecisionDocument(t, w.database, hidden.Key, "spec")
	awaitSettled(t, w.database, visible.id)
	awaitSettled(t, w.database, hiddenDoc.id)
	requireDecidedByNode(t, w.database, "T's public choice", visible.address("choice"), "session", sightHidden)
	return w, visible, hiddenDoc, hidden.Key
}

// Red patch: use OpenRequestPoolAsOwnerForTest instead of the request-role opener in testDeps.
// Bob then reads T's stored title. The explicit owner control below observes that failure mode
// without replacing a production handler, query or stored title.
func TestDecisionDeciderTitlesFollowTheRequestViewer(t *testing.T) {
	t.Parallel()
	w, visible, _, _ := mergedDecisionWorld(t)
	read := func(login string) []decisionEntry {
		return decodeBody[issueDecisions](t, w.asOK(t, login, http.MethodGet, "/api/v1/issues/"+w.issue+"/decisions", nil, http.StatusOK)).Entries
	}
	before := read(rlsOwner)
	entry := requireEntry(t, before, "the visible decision", "block:"+visible.address("choice"))
	if entry.DecidedBy == nil || entry.DecidedBy.Title != sightHiddenTitle {
		t.Fatalf("all-public decided_by = %+v, want T's real stored title", entry.DecidedBy)
	}
	if got := read(rlsMember); !reflect.DeepEqual(got, before) {
		t.Fatal("all-public decisions differ between full members")
	}
	// The owner-mode request wrapper is main's all-public storage behavior, on the same rows.
	ownerPool, err := store.OpenRequestPoolAsOwnerForTest(t.Context(), w.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, ownerPool.Close)
	ownerDeps := w.deps
	ownerDeps.Store = &store.Store{Pool: ownerPool}
	ownerReader := &server{deps: ownerDeps}
	ctx := store.WithViewer(t.Context(), personViewer(t, w.database, rlsMember))
	ownerBefore, _, err := ownerReader.decisionEntries(ctx, model.BrowserActor(rlsMember), w.issue, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodedEntries(t, ownerBefore); !reflect.DeepEqual(got, before) {
		t.Fatalf("all-public request/owner decisions differ:\nowner   %+v\nrequest %+v", got, before)
	}
	w.hush(t)
	bob := requireEntry(t, read(rlsMember), "the visible decision", "block:"+visible.address("choice"))
	encoded, err := json.Marshal(bob.DecidedBy)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"kind":"session","id":"`+sightHidden+`"}` {
		t.Errorf("bob's decided_by = %s, want exactly T's kind and opaque id", encoded)
	}
	if got := read(rlsOwner); !reflect.DeepEqual(got, before) {
		t.Error("alice's decision entries changed when HUSH became private")
	}
	ctx = store.WithViewer(t.Context(), personViewer(t, w.database, rlsMember))
	ownerAfter, _, err := ownerReader.decisionEntries(ctx, model.BrowserActor(rlsMember), w.issue, nil)
	if err != nil {
		t.Fatal(err)
	}
	negative := requireEntry(t, ownerAfter, "the owner control's decision", "block:"+visible.address("choice"))
	if negative.DecidedBy == nil || negative.DecidedBy.Title != sightHiddenTitle {
		t.Fatalf("owner negative control reads %+v, want T's title to prove the role matters", negative.DecidedBy)
	}
}

// decodedEntries is entries as a reader decodes their JSON, the form the HTTP answer holds them
// in, so an owner read compares with the request read by value and not by how Go holds a time or
// an empty list.
func decodedEntries(t *testing.T, entries []decisionEntry) []decisionEntry {
	t.Helper()
	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []decisionEntry
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// authorlessDecisionRead removes only the graph's author-reservation predicate, not a policy.
// Its tautology retains the parameter's type so pgx binds exactly the production arguments.
// It is a negative control for the old explicit-visibility-only implementation.
type authorlessDecisionRead struct {
	pgx.Tx
	dropped int
}

func (q *authorlessDecisionRead) Query(ctx context.Context, statement string, args ...any) (pgx.Rows, error) {
	for _, site := range []struct{ predicate, parameter string }{
		{refs.VisibleRow("g", "$2"), "$2"}, {refs.VisibleRow("r", "$2"), "$2"},
		{refs.VisibleRow("g", "$3"), "$3"}, {refs.VisibleKind(refs.BlockNodeKind, "s.to_id", "$3"), "$3"},
	} {
		q.dropped += strings.Count(statement, site.predicate)
		statement = strings.ReplaceAll(statement, site.predicate, "("+site.parameter+"::jsonb is not distinct from "+site.parameter+"::jsonb)")
	}
	return q.Tx.Query(ctx, statement, args...)
}

// Red patch: open the request pool as owner. Both low-level reads then return HUSH's node even
// with all author predicates removed. HTTP reads must also hide its document on both versions.
func TestDecisionReadersKeepTheRequestRoleWithoutAuthorPredicates(t *testing.T) {
	t.Parallel()
	w, visible, hidden, hiddenKey := mergedDecisionWorld(t)
	w.hush(t)
	// GET /api/v1/issues/{key}/decisions reads no issue row, so an absent key answers empty
	// decisions with 200 (getIssueDecisions); /api/v2 answers 404 ISSUE_NOT_FOUND (requireIssueV2).
	// Either way bob's read of HUSH's issue is exactly his read of an issue that does not exist.
	absentKey := rlsHush + "-99999"
	for _, version := range []string{"v1", "v2"} {
		hiddenRead := w.as(t, rlsMember, http.MethodGet, "/api/"+version+"/issues/"+hiddenKey+"/decisions", nil)
		absentRead := w.as(t, rlsMember, http.MethodGet, "/api/"+version+"/issues/"+absentKey+"/decisions", nil)
		if hiddenRead.Code != absentRead.Code || strings.ReplaceAll(hiddenRead.Body.String(), hiddenKey, absentKey) != absentRead.Body.String() {
			t.Fatalf("bob's hidden decisions on %s: status=%d body=%s; an absent issue's: status=%d body=%s",
				version, hiddenRead.Code, hiddenRead.Body.String(), absentRead.Code, absentRead.Body.String())
		}
		if version == "v2" && hiddenRead.Code != http.StatusNotFound {
			t.Fatalf("bob's hidden decisions on v2: status=%d, want 404", hiddenRead.Code)
		}
		body := w.asOK(t, rlsMember, http.MethodGet, "/api/"+version+"/issues/"+w.issue+"/decisions", nil, http.StatusOK).Body.String()
		if !strings.Contains(body, "The visible choice.") || strings.Contains(body, hidden.id) || strings.Contains(body, hidden.address("secret")) || strings.Contains(body, "The hidden choice.") {
			t.Fatalf("bob's %s decisions do not isolate documents: %s", version, body)
		}
	}
	// alice still reads HUSH's decision, so bob's empty read is his sight and not an empty issue.
	if owner := w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+hiddenKey+"/decisions", nil, http.StatusOK).Body.String(); !strings.Contains(owner, "The hidden choice.") {
		t.Fatalf("alice's v1 decisions of %s do not hold its decision: %s", hiddenKey, owner)
	}
	ctx := store.WithViewer(t.Context(), personViewer(t, w.database, rlsMember))
	tx, err := w.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var role string
	var requestRole bool
	if err := tx.QueryRow(ctx, `select current_user, public.dispatch_request_role()`).Scan(&role, &requestRole); err != nil || role != "dispatch_app" || !requestRole {
		t.Fatalf("decision transaction is %q request=%t: %v", role, requestRole, err)
	}
	q := &authorlessDecisionRead{Tx: tx}
	for _, key := range []string{w.issue, hiddenKey} {
		rows, err := q.Query(ctx, decisionEntriesRead(), key, refs.VisibilityArg(model.BrowserActor(rlsMember)), entryFactKinds, pmdoc.WaitingTypes())
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for rows.Next() {
			count++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if key == hiddenKey && count != 0 || key == w.issue && count == 0 {
			t.Errorf("authorless entries of %s = %d, want only OPEN's entries", key, count)
		}
	}
	if q.dropped == 0 {
		t.Fatal("entries control dropped no author predicate")
	}
	q.dropped = 0
	decisions, err := decisionread.Decisions(ctx, q, model.BrowserActor(rlsMember), []decisionread.Node{
		{Kind: refs.BlockNodeKind, ID: visible.address("choice")}, {Kind: refs.BlockNodeKind, ID: hidden.address("secret")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if q.dropped == 0 || len(decisions) != 1 || decisions[0].NodeID != visible.address("choice") {
		t.Fatalf("authorless decisionread = %+v, dropped %d predicates; want OPEN's node alone", decisions, q.dropped)
	}
}

func TestAnAnsweredAskKeepsItsAnswerUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	ask := idOf(t, "the visible question", w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue+"/asks", map[string]any{"question": "Which answer survives row security?"}, http.StatusCreated))
	w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+ask+"/asked-of", map[string]any{"asked_of": rlsMember}, http.StatusOK)
	w.asOK(t, rlsMember, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "The node's answer.", "expected_edited_at": nil}, http.StatusOK)
	w.hush(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/asks/" + ask
		answerOf := func(login string) *displaymodel.AskAnswerWithTree {
			response := w.asOK(t, login, http.MethodGet, path, nil, http.StatusOK)
			if version == "v1" {
				// GET /api/v1/asks/{id} answers the ask under "ask" beside its thread (askRead).
				return decodeBody[struct {
					Ask struct {
						Answer *displaymodel.AskAnswerWithTree `json:"answer"`
					} `json:"ask"`
				}](t, response).Ask.Answer
			}
			// GET /api/v2/asks/{id} answers the shaped ask at the top level (askV2).
			return decodeBody[struct {
				Answer *displaymodel.AskAnswerWithTree `json:"answer"`
			}](t, response).Answer
		}
		alice, bob := answerOf(rlsOwner), answerOf(rlsMember)
		if alice == nil || alice.Text == nil || *alice.Text != "The node's answer." || alice.User != rlsMember || !reflect.DeepEqual(bob, alice) {
			t.Fatalf("%s node answer: bob=%+v alice=%+v", version, bob, alice)
		}
	}
}

// Red patch: restore refuseRetired's owner queryFrom read and call it before readAdmittedIssue.
// Bob then learns the hidden room is retired (409), rather than receiving the absent room's 404.
func TestAHiddenRetiredDocumentSocketIsMissing(t *testing.T) {
	t.Parallel()
	w, _, hidden, _ := mergedDecisionWorld(t)
	retireTestDocument(t, w.database, hidden.id)
	service := w.deps.Docs.(*docs.Service)
	read := func(login, room string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/ws/doc/"+room, nil)
		r.Header.Set("X-Dispatch-User", login)
		answer := httptest.NewRecorder()
		service.ServeHTTP(answer, r)
		return answer
	}
	wantStatus(t, "all-public retired room", read(rlsMember, hidden.id), http.StatusConflict)
	w.hush(t)
	bob := wantStatus(t, "bob's hidden retired room", read(rlsMember, hidden.id), http.StatusNotFound)
	missing := wantStatus(t, "bob's absent room", read(rlsMember, "00000000-0000-4000-8000-000000000099"), http.StatusNotFound)
	if bob.Body.String() != missing.Body.String() {
		t.Errorf("hidden room = %q; absent room = %q", bob.Body.String(), missing.Body.String())
	}
	wantStatus(t, "alice's retired room", read(rlsOwner, hidden.id), http.StatusConflict)
}
