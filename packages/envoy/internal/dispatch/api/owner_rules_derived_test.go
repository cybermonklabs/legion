package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTextDerivesReferencesAndExcerptsAcrossProjectPolicies(t *testing.T) {
	for _, private := range []bool{false, true} {
		for _, spelling := range []string{"bare", "dispatch"} {
			t.Run(fmt.Sprintf("private=%t/%s", private, spelling), func(t *testing.T) {
				handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
				f := accessFixture{handler: handler, database: database, deps: deps}
				seedMember(t, database, deps, accessFull, "full", "")
				visible, hidden := f.project(t, "PUB"), f.project(t, "PRIV")
				if private {
					f.makePrivate(t, "PRIV")
				}
				holdToProjects(t, database, map[string]string{
					"issues":                      "project_key",
					"refs":                        `case when to_kind = 'issue' then ` + projectOfKey("to_id") + ` end`,
					"block_refs":                  `case when to_kind = 'issue' then ` + projectOfKey("to_id") + ` end`,
					"comment_block_refs":          `case when to_kind = 'issue' then ` + projectOfKey("to_id") + ` end`,
					"ask_block_refs":              `case when to_kind = 'issue' then ` + projectOfKey("to_id") + ` end`,
					"graph_nodes":                 "project_key",
					"graph_tuples":                `case when to_kind = 'issue' then ` + projectOfKey("to_id") + ` end`,
					"reference_excerpt_freshness": `(select coalesce(a.project_key, ` + projectOfKey("a.issue_key") + `) from artifacts a where a.id = artifact_id)`,
					"reference_excerpt_owed":      `(select coalesce(a.project_key, ` + projectOfKey("a.issue_key") + `) from artifacts a where a.id = artifact_id)`,
					"reference_excerpt_backoff":   `(select coalesce(a.project_key, ` + projectOfKey("a.issue_key") + `) from artifacts a where a.id = artifact_id)`,
				})
				cited := hidden
				if spelling == "dispatch" {
					cited = "dispatch://" + hidden
				}
				created := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{
					"name": "references.md", "content": "First reference: " + cited + ".\n",
				}, accessFull)
				requireTaken(t, "write a document citing another project", created, http.StatusCreated)
				document := decodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
				}](t, created).Artifact
				assertDocument := func(version int, excerpt string, want int) {
					t.Helper()
					var refs, blocks, stale, freshness, owed int
					if err := database.Pool.QueryRow(context.Background(), `
						select (select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2),
						       (select count(*) from block_refs where artifact_id = $1::uuid and to_kind = 'issue' and to_id = $2),
						       (select count(*) from refs where from_kind = 'artifact' and from_id = $1
						          and (source_seq is null or excerpt_version <> $3 or excerpt_text <> $4)),
						       coalesce((select version from reference_excerpt_freshness where artifact_id = $1::uuid), 0),
						       (select count(*) from reference_excerpt_owed where artifact_id = $1::uuid)
					`, document.ID, hidden, version, excerpt).Scan(&refs, &blocks, &stale, &freshness, &owed); err != nil {
						t.Fatal(err)
					}
					if refs != want || blocks != want || stale != 0 || freshness != version || owed != 0 {
						t.Fatalf("version %d: refs=%d blocks=%d stale=%d freshness=%d owed=%d; want %d references, ready excerpts and no owed row", version, refs, blocks, stale, freshness, owed, want)
					}
					var asserted int
					if err := database.Pool.QueryRow(context.Background(), `
						select count(*) from (
							select distinct on (from_kind, from_id, kind, to_kind, to_id) asserted
							from graph_tuples where from_kind = 'block' and from_id like $1
							and kind = 'mentions' and to_kind = 'issue' and to_id = $2
							order by from_kind, from_id, kind, to_kind, to_id, seq desc
						) current where asserted
					`, document.RefKey+"#%", hidden).Scan(&asserted); err != nil {
						t.Fatal(err)
					}
					if asserted != want {
						t.Fatalf("version %d: %d asserted graph mentions, want %d", version, asserted, want)
					}
				}
				assertDocument(1, "First reference: "+cited+".", 1)
				for index, body := range []string{"Changed reference: " + cited + ".\n", "No reference remains.\n"} {
					response := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{"name": "references.md", "content": body}, accessFull)
					requireTaken(t, "replace the document's references", response, http.StatusCreated)
					want := 1 - index
					assertDocument(index+2, strings.TrimSpace(body), want)
				}
				for _, kind := range []string{"comments", "asks"} {
					field := "body"
					if kind == "asks" {
						field = "question"
					}
					response := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/"+kind, map[string]any{field: "Read " + cited + "."}, accessFull)
					requireTaken(t, "write an item citing another project", response, http.StatusCreated)
					item := decodeBody[struct {
						ID string `json:"id"`
					}](t, response)
					source := strings.TrimSuffix(kind, "s")
					var count, unstamped int
					if err := database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where source_seq is null)
						from refs where from_kind = $1 and from_id = $2 and to_kind = 'issue' and to_id = $3`, source, item.ID, hidden).Scan(&count, &unstamped); err != nil {
						t.Fatal(err)
					}
					if count != 1 || unstamped != 0 {
						t.Fatalf("%s: references=%d unstamped=%d; want one stamped reference", kind, count, unstamped)
					}
				}
			})
		}
	}
}

// TestDocumentRemovalCountsHiddenDependents catches a removal that ignores a hidden citation
// or ask and discloses no dependent key or text in its refusal.
func TestDocumentRemovalCountsHiddenDependents(t *testing.T) {
	for _, dependent := range []string{"reference", "ask"} {
		t.Run(dependent, func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
			f := accessFixture{handler: handler, database: database, deps: deps}
			seedMember(t, database, deps, accessFull, "full", "")
			visible, hidden := f.project(t, "PUB"), f.project(t, "PRIV")
			created := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{"name": "empty.md", "content": ""}, accessFull)
			requireTaken(t, "create an untouched document", created, http.StatusCreated)
			document := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			if dependent == "reference" {
				seedExec(t, database, "store a hidden citation", `insert into refs(from_kind, from_id, to_kind, to_id)
					select 'artifact', id::text, 'artifact', $2 from artifacts where issue_key = $1 and is_primary`, hidden, document.RefKey)
			} else {
				seedExec(t, database, "store a hidden anchored ask", `insert into asks(issue_key, author, question, anchor)
					values($1, '{"kind":"user","id":"alice"}', 'Hidden dependent text', jsonb_build_object('artifact_id', $2::text))`, hidden, document.ID)
			}
			f.makePrivate(t, "PRIV")
			holdToProjects(t, database, map[string]string{
				"asks": projectOfKey("issue_key"),
				"refs": `(select coalesce(a.project_key, ` + projectOfKey("a.issue_key") + `) from artifacts a where a.id::text = from_id)`,
			})
			response := f.send(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, accessFull)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "ARTIFACT_NOT_UNTOUCHED") {
				t.Fatalf("remove a referenced document: %d %s", response.Code, response.Body)
			}
			if strings.Contains(response.Body.String(), hidden) || strings.Contains(response.Body.String(), "Hidden dependent text") {
				t.Fatalf("removal disclosed its hidden dependent: %s", response.Body)
			}
			var exists bool
			if err := database.Pool.QueryRow(context.Background(), `select exists(select 1 from artifacts where id = $1::uuid)`, document.ID).Scan(&exists); err != nil || !exists {
				t.Fatalf("the document remains: %t, %v", exists, err)
			}
		})
	}
}

// TestAWriteRecordsTheSessionItNames catches a follow whose derived session node or tuple is
// refused by the policy even though the caller may write the ask.
func TestAWriteRecordsTheSessionItNames(t *testing.T) {
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	f := accessFixture{handler: handler, database: database, deps: deps}
	seedMember(t, database, deps, accessFull, "full", "")
	seedStoredSessions(t, database, "hidden-session")
	visible, hidden := f.project(t, "PUB"), f.project(t, "PRIV")
	f.makePrivate(t, "PRIV")
	created := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/asks", map[string]any{"question": "Which option?"}, accessFull)
	requireTaken(t, "create a visible ask", created, http.StatusCreated)
	ask := decodeBody[model.Ask](t, created)
	hiddenCreated := f.send(t, http.MethodPost, "/api/v1/issues/"+hidden+"/asks", map[string]any{"question": "Private question"}, accessOwner)
	requireTaken(t, "create a hidden ask", hiddenCreated, http.StatusCreated)
	hiddenAsk := decodeBody[model.Ask](t, hiddenCreated)
	holdToProjects(t, database, map[string]string{
		"graph_nodes":  `case when kind = 'session' then 'PRIV' else project_key end`,
		"graph_tuples": `case when from_kind = 'session' or to_kind = 'session' then 'PRIV' else 'PUB' end`,
	})
	type refusal struct {
		status int
		code   apicode.Code
	}
	for _, mode := range []struct {
		name, asks, key  string
		followed         int
		invalid, missing refusal
	}{
		{
			"unkeyed", "/api/v1/asks/", "", http.StatusNoContent,
			refusal{http.StatusBadRequest, apicode.AskIDInput}, refusal{http.StatusNotFound, apicode.NotFound},
		},
		// A PUT and a DELETE take an Idempotency-Key on /api/v2 alone.
		{
			"keyed", "/api/v2/asks/", "session-follow-", http.StatusOK,
			refusal{http.StatusNotFound, apicode.AskNotFound}, refusal{http.StatusNotFound, apicode.AskNotFound},
		},
	} {
		t.Run(mode.name, func(t *testing.T) {
			keyOf := func(name string) string {
				if mode.key == "" {
					return ""
				}
				return mode.key + name
			}
			follower := mode.asks + ask.ID + "/followers/hidden-session"
			requireTaken(t, "follow for a session with a hidden node",
				keyedRequest(t, handler, http.MethodPut, follower, nil, accessFull, keyOf(http.MethodPut)), mode.followed)
			requireTaken(t, "leave for a session with a hidden node",
				keyedRequest(t, handler, http.MethodDelete, follower, nil, accessFull, keyOf(http.MethodDelete)), http.StatusNoContent)
			for _, test := range []struct {
				name, id string
				want     refusal
			}{
				{"invalid-ask", "not-an-id", mode.invalid},
				{"hidden-ask", hiddenAsk.ID, mode.missing},
				{"missing-ask", "ffffffff-ffff-4fff-8fff-ffffffffffff", mode.missing},
			} {
				t.Run(test.name, func(t *testing.T) {
					response := keyedRequest(t, handler, http.MethodPut, mode.asks+test.id+"/followers/hidden-session", nil, accessFull, keyOf(test.name))
					wantAccess(t, test.name, response, test.want.status, test.want.code)
				})
			}
		})
	}
	t.Run("invalid-key", func(t *testing.T) {
		response := keyedRequest(t, handler, http.MethodPut, "/api/v2/asks/not-an-id/followers/hidden-session", nil, accessFull, "press 1")
		wantAccess(t, "invalid key before malformed ask validation", response, http.StatusBadRequest, apicode.KeyInvalid)
	})
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `select asserted from graph_tuples
		where from_kind = 'ask' and from_id = $1 and kind = 'followed_by' and to_id = 'hidden-session'
		order by seq desc limit 1`, ask.ID).Scan(&held); err != nil || held {
		t.Fatalf("the session no longer follows: asserted=%t, %v", held, err)
	}
}

// TestAnsweredDeliveryRecordsAReachedSession catches a session answer whose stored attempt
// record fails to write the session node under the request role.
func TestAnsweredDeliveryRecordsAReachedSession(t *testing.T) {
	const target = "hidden-reached-session"
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: failingSendListener(t, target), relay: true})
	f := accessFixture{handler: handler, database: database, deps: deps}
	seedMember(t, database, deps, accessFull, "full", "")
	visible := f.project(t, "PUB")
	f.project(t, "PRIV")
	comment := decodeMentionedComment(t, f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/comments", map[string]any{
		"body": "Look at this.", "mentions": []map[string]string{{"target": "session:" + target}},
	}, accessFull))
	_ = settledCommentDeliveries(t, database, comment.ID)
	f.makePrivate(t, "PRIV")
	holdToProjects(t, database, map[string]string{
		"graph_nodes":  `case when kind = 'session' then 'PRIV' else project_key end`,
		"graph_tuples": `case when from_kind = 'session' or to_kind = 'session' then 'PRIV' end`,
	})
	reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": target}, "attempt": 1, "body": "Answered.",
	})
	requireTaken(t, "answer a failed mention as a hidden session", reply, http.StatusCreated)
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `select exists(select 1 from graph_nodes where kind = 'session' and id = $1)`, target).Scan(&held); err != nil || !held {
		t.Fatalf("the reached session node exists: %t, %v", held, err)
	}
}

func TestTextDerivesTheSameReferencesAcrossProjectPolicies(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"bare", "dispatch"} {
		t.Run(spelling, func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
			f := accessFixture{handler: handler, database: database, deps: deps}
			seedMember(t, database, deps, accessFull, "full", "")
			visible, hidden := f.project(t, "PUB"), f.project(t, "PRIV")
			f.makePrivate(t, "PRIV")
			cited := hidden
			if spelling == "dispatch" {
				cited = "dispatch://" + hidden
			}
			for _, kind := range []string{"comments", "asks"} {
				field, source := "body", "comment"
				if kind == "asks" {
					field, source = "question", "ask"
				}
				response := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/"+kind, map[string]any{field: "Read " + cited + "."}, accessFull)
				requireTaken(t, "write a text citing a hidden issue", response, http.StatusCreated)
				item := decodeBody[struct {
					ID string `json:"id"`
				}](t, response)
				var count, unstamped int
				if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where source_seq is null)
					from refs where from_kind = $1 and from_id = $2 and to_kind = 'issue' and to_id = $3`, source, item.ID, hidden).Scan(&count, &unstamped); err != nil || count != 1 || unstamped != 0 {
					t.Fatalf("%s: references=%d unstamped=%d, error=%v; want one stamped reference", kind, count, unstamped, err)
				}
			}
			created := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{"name": "references.md", "content": "Read " + cited + ".\n"}, accessFull)
			requireTaken(t, "write a document citing a hidden issue", created, http.StatusCreated)
			document := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			var count int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`, document.ID, hidden).Scan(&count); err != nil || count != 1 {
				t.Fatalf("document references=%d, error=%v; want one", count, err)
			}
			replaced := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/artifacts", map[string]any{"name": "references.md", "content": "No citation remains.\n"}, accessFull)
			requireTaken(t, "remove the hidden citation", replaced, http.StatusCreated)
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`, document.ID, hidden).Scan(&count); err != nil || count != 0 {
				t.Fatalf("removed document references=%d, error=%v; want none", count, err)
			}
		})
	}
}

// TestAReplacedAnswerLeavesNoLinkToAHiddenIssue: the write that replaces an answer finds the links of the old one, also
// where its writer cannot see their target.
func TestAReplacedAnswerLeavesNoLinkToAHiddenIssue(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	f := accessFixture{handler: handler, database: database, deps: deps}
	seedMember(t, database, deps, accessFull, "full", "")
	visible, hidden := f.project(t, "PUB"), f.project(t, "PRIV")
	f.makePrivate(t, "PRIV")
	asked := f.send(t, http.MethodPost, "/api/v1/issues/"+visible+"/asks", map[string]any{"question": "Which work comes first?"}, accessFull)
	requireTaken(t, "ask the question", asked, http.StatusCreated)
	ask := decodeBody[model.Ask](t, asked)
	answer := func(words string, replaces any, links int64) model.Ask {
		t.Helper()
		response := f.send(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
			"text": words, "expected_edited_at": nil, "expected_answer_at": replaces,
		}, accessFull)
		requireTaken(t, "answer "+words, response, http.StatusOK)
		if got := countRows(t, database, `select count(*) from ask_block_refs where ask_id = $1::uuid and to_kind = 'issue' and to_id = $2`, ask.ID, hidden); got != links {
			t.Fatalf("after the answer %q the question holds %d links to the hidden issue, want %d", words, got, links)
		}
		return decodeBody[model.Ask](t, response)
	}
	first := answer("Start with "+hidden+".", nil, 1)
	if first.Answer == nil {
		t.Fatalf("the answered question holds no answer: %+v", first)
	}
	answer("Start with the spec.", first.Answer.At.UTC().Format(time.RFC3339Nano), 0)
}
