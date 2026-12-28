// id_prefix_test.go drives the prefix layer (resolveIDPrefixes) and the two reads that resolve a
// prefix of their own, `?to=` and the question map, against ids chosen by raw SQL: no caller may
// choose an id, and a prefix two items share is the whole point of the refusal under test.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func chosenID(prefix string, nth int) string {
	return fmt.Sprintf("%s-0000-4000-8000-%012d", prefix, nth)
}

type refusedAnswer struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

type idPrefixFixture struct {
	handler  http.Handler
	database *store.Store
	issue    string
	spec     string
}

func seedExec(t *testing.T, database *store.Store, what, query string, args ...any) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), query, args...)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

func storeRankOrder(t *testing.T, database *store.Store, project, setting string) {
	t.Helper()
	seedExec(t, database, project+"'s delivery-rank setting", `insert into project_rank_orders (project_key, rank_order) values ($1, $2)
		on conflict (project_key) do update set rank_order = excluded.rank_order`, project, setting)
}

const idPrefixAuthor = `{"kind":"user","id":"alice"}`

func seedAskOpenedEvent(t *testing.T, database *store.Store, issueKey, id string) {
	t.Helper()
	seedExec(t, database, "an ask's opened event", `
		with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq, 'ask.opened', $2::jsonb, jsonb_build_object('id', $3::text), false
		from bumped
	`, issueKey, idPrefixAuthor, id)
}

func seedAsk(t *testing.T, database *store.Store, issueKey, id, question string) {
	t.Helper()
	seedExec(t, database, "an ask", `
		insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)
	`, id, issueKey, idPrefixAuthor, question)
	seedAskOpenedEvent(t, database, issueKey, id)
}

func newIDPrefixFixture(t *testing.T) idPrefixFixture {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "PRE", "Short ids", "# Spec\n\nA passage.")
	fixture := idPrefixFixture{handler: handler, database: database, issue: issue.Key, spec: issue.PrimaryArtifactID}

	for nth, id := range []string{chosenID("a0000001", 1), chosenID("a0000002", 1), chosenID("a0000002", 2)} {
		seedAsk(t, database, issue.Key, id, fmt.Sprintf("Which way %d?", nth))
	}
	for nth, id := range []string{chosenID("c0000001", 1), chosenID("c0000002", 1), chosenID("c0000002", 2)} {
		seedExec(t, database, "a comment", `
			insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, id, issue.Key, idPrefixAuthor, fmt.Sprintf("A remark %d.", nth))
	}
	for nth, id := range []string{chosenID("d0000001", 1), chosenID("d0000002", 1), chosenID("d0000002", 2)} {
		seedExec(t, database, "a message", `
			insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, id, issue.Key, idPrefixAuthor, fmt.Sprintf("A note %d.", nth))
	}
	for nth, id := range []string{chosenID("f0000001", 1), chosenID("f0000002", 1), chosenID("f0000002", 2)} {
		slug := fmt.Sprintf("notes-%d-md", nth)
		seedExec(t, database, "a document", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, 'PRE', $3, $4, 'doc', $5::jsonb)
		`, id, issue.Key, slug, fmt.Sprintf("notes-%d.md", nth), idPrefixAuthor)
		seedExec(t, database, "a document version", `
			insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)
		`, id, fmt.Sprintf("# Notes %d\n\nA document.", nth))
	}
	return fixture
}

type idPrefixRoute struct {
	kind         string
	path         func(id string) string
	wholeID      func(t *testing.T, response *httptest.ResponseRecorder) string
	shortStatus  int
	shortCode    string
	notFoundCode string
}

func idPrefixRoutes() []idPrefixRoute {
	return []idPrefixRoute{
		{
			kind: "ask",
			path: func(id string) string { return "/api/v1/asks/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return decodeBody[struct {
					Ask struct {
						ID string `json:"id"`
					} `json:"ask"`
				}](t, response).Ask.ID
			},
			shortStatus:  http.StatusBadRequest,
			shortCode:    "ASK_ID_INPUT",
			notFoundCode: "NOT_FOUND",
		},
		{
			kind: "comment",
			path: func(id string) string { return "/api/v1/comments/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return decodeBody[struct {
					Comment struct {
						ID string `json:"id"`
					} `json:"comment"`
				}](t, response).Comment.ID
			},
			shortStatus:  http.StatusBadRequest,
			shortCode:    "COMMENT_ID_INPUT",
			notFoundCode: "NOT_FOUND",
		},
		{
			kind: "message",
			path: func(id string) string { return "/api/v1/messages/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return decodeBody[messageRead](t, response).Message.ID
			},
			shortStatus:  http.StatusBadRequest,
			shortCode:    "MESSAGE_ID_INPUT",
			notFoundCode: "NOT_FOUND",
		},
		{
			kind: "artifact",
			path: func(id string) string { return "/api/v1/artifacts/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return decodeBody[struct {
					ID string `json:"id"`
				}](t, response).ID
			},
			shortStatus:  http.StatusNotFound,
			shortCode:    "ARTIFACT_NOT_FOUND",
			notFoundCode: "ARTIFACT_NOT_FOUND",
		},
	}
}

var idPrefixKindPrefixes = map[string]struct{ one, two, none string }{
	"ask":      {one: "a0000001", two: "a0000002", none: "a0000009"},
	"comment":  {one: "c0000001", two: "c0000002", none: "c0000009"},
	"message":  {one: "d0000001", two: "d0000002", none: "d0000009"},
	"artifact": {one: "f0000001", two: "f0000002", none: "f0000009"},
}

// TestAnIDPrefixNamesOneItemOnEveryOwnerFreeRoute: for an ask, a comment, a message and a
// document, the route that takes that kind's id in its path reads the item an eight-character
// prefix names, refuses one two items carry with 409 ID_AMBIGUOUS listing both, and splits the
// rest three ways: a seven-character value is no id written short, so it reaches the handler as
// written and gets today's answer; an eight-character prefix nothing carries gets the route's
// own 404; and a whole uuid nothing carries gets that same 404, which is the control proving
// the prefix is answered as an unknown whole id is and not by a 404 this test merely asserts.
func TestAnIDPrefixNamesOneItemOnEveryOwnerFreeRoute(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	for _, route := range idPrefixRoutes() {
		prefixes := idPrefixKindPrefixes[route.kind]
		t.Run(route.kind, func(t *testing.T) {
			read := dispatchRequest(t, fixture.handler, http.MethodGet, route.path(prefixes.one), nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("read by the prefix %s: status=%d body=%s, want 200", prefixes.one, read.Code, read.Body.String())
			}
			if whole := route.wholeID(t, read); whole != chosenID(prefixes.one, 1) {
				t.Fatalf("the answer carries id %q, want the whole id %q", whole, chosenID(prefixes.one, 1))
			}

			shared := dispatchRequest(t, fixture.handler, http.MethodGet, route.path(prefixes.two), nil, "alice")
			if shared.Code != http.StatusConflict {
				t.Fatalf("read by the prefix %s: status=%d body=%s, want 409", prefixes.two, shared.Code, shared.Body.String())
			}
			ambiguous := decodeBody[ambiguousIDError](t, shared)
			if ambiguous.Code != contracts.IDAmbiguous {
				t.Fatalf("refusal = %+v, want %s", ambiguous, contracts.IDAmbiguous)
			}
			if !strings.Contains(ambiguous.Error, prefixes.two) {
				t.Fatalf("the refusal %q does not name the prefix %s", ambiguous.Error, prefixes.two)
			}
			if len(ambiguous.Candidates) != 2 {
				t.Fatalf("candidates = %+v, want the two items %s names", ambiguous.Candidates, prefixes.two)
			}
			for nth, candidate := range ambiguous.Candidates {
				want := chosenID(prefixes.two, nth+1)
				if candidate.Kind != route.kind || candidate.ID != want {
					t.Fatalf("candidate %d = %+v, want kind %s id %s", nth, candidate, route.kind, want)
				}
				wantRef := "dispatch://" + fixture.issue + "/" + route.kind + "/" + want
				if route.kind == "artifact" {
					wantRef = fmt.Sprintf("dispatch://%s/artifact/notes-%d-md", fixture.issue, nth+1)
				}
				if candidate.Ref != wantRef {
					t.Fatalf("candidate %d = %+v, want the reference %s", nth, candidate, wantRef)
				}
				if candidate.IssueKey != fixture.issue || candidate.Document != "" {
					t.Fatalf("candidate %d = %+v, want the issue %s as its owner", nth, candidate, fixture.issue)
				}
				if candidate.FirstLine == "" {
					t.Fatalf("candidate %d = %+v, want the line that tells it from the other", nth, candidate)
				}
			}

			unknown := chosenID(prefixes.none, 7)
			for _, unresolved := range []struct {
				name, value string
				status      int
				code        string
			}{
				{"a seven-character value", prefixes.one[:7], route.shortStatus, route.shortCode},
				{"a prefix nothing carries", prefixes.none, http.StatusNotFound, route.notFoundCode},
				{"a whole uuid nothing carries", unknown, http.StatusNotFound, route.notFoundCode},
			} {
				answer := dispatchRequest(t, fixture.handler, http.MethodGet, route.path(unresolved.value), nil, "alice")
				if answer.Code != unresolved.status {
					t.Fatalf("%s (%s): status=%d body=%s, want %d",
						unresolved.name, unresolved.value, answer.Code, answer.Body.String(), unresolved.status)
				}
				if code := decodeBody[refusedAnswer](t, answer).Code; code != unresolved.code {
					t.Fatalf("%s (%s): code=%q, want %q", unresolved.name, unresolved.value, code, unresolved.code)
				}
			}
		})
	}
}

// TestAnAmbiguousPrefixCutsNoCandidateReferenceInHalf: a candidate's first line is cut at 160 runes
// where no reference crosses the cut (refs.FirstLine), so a key the bound falls inside is left out
// whole rather than listed as `CORE-12`, which a reader would follow to another issue. It holds for
// each kind of first line a candidate carries: a comment's body, a document's name and a block's
// text.
func TestAnAmbiguousPrefixCutsNoCandidateReferenceInHalf(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	lead := strings.Repeat("x", 151) + " "
	for nth := 1; nth <= 2; nth++ {
		long := fmt.Sprintf("%sCORE-123%d decides it.", lead, nth)
		seedExec(t, fixture.database, "a comment with a long first line", `
			insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, chosenID("c0000003", nth), fixture.issue, idPrefixAuthor, long)
		seedExec(t, fixture.database, "a document with a long name", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, 'PRE', $3, $4, 'doc', $5::jsonb)
		`, chosenID("f0000003", nth), fixture.issue, fmt.Sprintf("long-%d-md", nth), long, idPrefixAuthor)
		seedExec(t, fixture.database, "a version of the document with a long name", `
			insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Long')
		`, chosenID("f0000003", nth))
		seedExec(t, fixture.database, "an indexed block with a long text", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, chosenID("f0000001", 1), fmt.Sprintf("cd34ab12e%d", nth), long)
	}
	want := strings.Repeat("x", 151) + "…"
	for _, route := range []struct{ kind, path string }{
		{"comment", "/api/v1/comments/c0000003"},
		{"artifact", "/api/v1/artifacts/f0000003"},
		{"block", "/api/v1/artifacts/f0000001/blocks/cd34ab12"},
	} {
		shared := dispatchRequest(t, fixture.handler, http.MethodGet, route.path, nil, "alice")
		if shared.Code != http.StatusConflict {
			t.Fatalf("read %s: status=%d body=%s, want 409", route.path, shared.Code, shared.Body.String())
		}
		candidates := decodeBody[ambiguousIDError](t, shared).Candidates
		if len(candidates) != 2 {
			t.Fatalf("candidates of %s = %+v, want the two the prefix names", route.path, candidates)
		}
		for nth, candidate := range candidates {
			if candidate.Kind != route.kind || candidate.FirstLine != want {
				t.Fatalf("%s candidate %d = %+v, want the first line %q: the key the cut falls inside left out whole",
					route.kind, nth, candidate, want)
			}
		}
	}
}

func ambiguousCandidates(t *testing.T, handler http.Handler, target string, bearer, trees bool) []refs.Candidate {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if bearer {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request.Header.Set("X-Dispatch-User", "alice")
	}
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("GET %s (trees=%v): status=%d body=%s, want 409", target, trees, response.Code, response.Body.String())
	}
	answer := decodeBody[ambiguousIDError](t, response)
	if answer.Code != contracts.IDAmbiguous || len(answer.Candidates) != 2 {
		t.Fatalf("GET %s (trees=%v) = %+v, want %s with the two items the prefix names", target, trees, answer, contracts.IDAmbiguous)
	}
	return answer.Candidates
}

func requireFirstLineTree(t *testing.T, candidate refs.Candidate) {
	t.Helper()
	if candidate.FirstLine == "" || candidate.FirstLineTree == nil {
		t.Fatalf("candidate %+v, want a first line with its tree", candidate)
	}
	want := sameShape(t, pmdoc.DisplayJSON(candidate.FirstLine, pmdoc.DisplayLatest))
	if got := sameShape(t, json.RawMessage(candidate.FirstLineTree)); !bytes.Equal(got, want) {
		t.Errorf("%s candidate %s: first_line_tree is\n\t%s\nwant the tree of %q\n\t%s", candidate.Kind, candidate.ID, got, candidate.FirstLine, want)
	}
}

// TestAnAmbiguousPrefixListsEachFirstLineTreeOnlyUnderTheHeader: the dashboard draws a
// candidate's first line through the renderer, so a caller that sends `Dispatch-Trees: 1` is
// given its tree beside it - the tree pmdoc.DisplayJSON makes of exactly that line - for an
// ask's question, a comment's body, a message's body and a block's text, and a caller that sends
// none is given no tree. A document's first line is its file's name, drawn as the characters it
// is, and carries no tree under the header either.
func TestAnAmbiguousPrefixListsEachFirstLineTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	for nth := 1; nth <= 2; nth++ {
		seedExec(t, fixture.database, "an indexed block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, chosenID("f0000001", 1), fmt.Sprintf("cd34ab12e%d", nth), fmt.Sprintf("Ship the **block** %d.", nth))
	}
	for _, route := range []struct {
		kind, path string
		tree       bool
	}{
		{"ask", "/api/v1/asks/a0000002", true},
		{"comment", "/api/v1/comments/c0000002", true},
		{"message", "/api/v1/messages/d0000002", true},
		{"block", "/api/v1/artifacts/f0000001/blocks/cd34ab12", true},
		{"artifact", "/api/v1/artifacts/f0000002", false},
	} {
		t.Run(route.kind, func(t *testing.T) {
			for _, candidate := range ambiguousCandidates(t, fixture.handler, route.path, false, false) {
				if candidate.FirstLine == "" || candidate.FirstLineTree != nil {
					t.Errorf("without the header, candidate %+v, want its first line and no tree", candidate)
				}
			}
			for _, candidate := range ambiguousCandidates(t, fixture.handler, route.path, false, true) {
				if candidate.Kind != route.kind {
					t.Fatalf("candidate %+v, want a %s", candidate, route.kind)
				}
				if !route.tree {
					if candidate.FirstLine == "" || candidate.FirstLineTree != nil {
						t.Errorf("a document candidate under the header = %+v, want its name and no tree", candidate)
					}
					continue
				}
				requireFirstLineTree(t, candidate)
			}
		})
	}
}

// TestAnAskIsAnsweredByAnIDPrefix: a write route resolves its prefix and writes the item it
// named, so the ask the prefix shortens is the ask that ends up answered.
func TestAnAskIsAnsweredByAnIDPrefix(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	answered := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/a0000001/answer",
		map[string]any{"text": "This way."}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer by prefix: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	read := dispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/asks/"+chosenID("a0000001", 1), nil, "alice")
	ask := decodeBody[struct {
		Ask struct {
			ID     string `json:"id"`
			State  string `json:"state"`
			Answer *struct {
				Text string `json:"text"`
			} `json:"answer"`
		} `json:"ask"`
	}](t, read)
	if ask.Ask.State != "answered" || ask.Ask.Answer == nil || ask.Ask.Answer.Text != "This way." {
		t.Fatalf("the ask the prefix named = %+v, want it answered \"This way.\"", ask.Ask)
	}
}

// TestABlockIDPrefixIsMatchedWithinTheDocumentItsRouteNames: the {block_id} of
// /api/v1/artifacts/{id}/blocks/{block_id} is resolved among the blocks of the document its
// {id} names, which is itself resolved from a prefix first — so a block prefix two of that
// document's blocks carry is 409 ID_AMBIGUOUS, the same prefix under another document names
// nothing, and a block id that is no id written short is matched exactly, as it always was.
func TestABlockIDPrefixIsMatchedWithinTheDocumentItsRouteNames(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	document := chosenID("f0000001", 1)
	for _, block := range []struct{ document, id string }{
		{document, "ab12cd34ef"},
		{document, "ab12cd34ff"},
		{document, "b1"},
	} {
		seedExec(t, fixture.database, "an indexed block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, block.document, block.id, "The block "+block.id+".")
	}

	path := func(document, block string) string {
		return "/api/v1/artifacts/" + document + "/blocks/" + block
	}
	shared := dispatchRequest(t, fixture.handler, http.MethodGet, path("f0000001", "ab12cd34"), nil, "alice")
	if shared.Code != http.StatusConflict {
		t.Fatalf("a block prefix two blocks carry: status=%d body=%s, want 409", shared.Code, shared.Body.String())
	}
	ambiguous := decodeBody[ambiguousIDError](t, shared)
	if ambiguous.Code != contracts.IDAmbiguous || len(ambiguous.Candidates) != 2 {
		t.Fatalf("refusal = %+v, want %s naming both blocks", ambiguous, contracts.IDAmbiguous)
	}
	for nth, candidate := range ambiguous.Candidates {
		want := []string{"ab12cd34ef", "ab12cd34ff"}[nth]
		if candidate.Kind != "block" || candidate.ID != want || candidate.FirstLine != "The block "+want+"." {
			t.Fatalf("candidate %d = %+v, want the block %s of this document", nth, candidate, want)
		}
	}

	elsewhere := dispatchRequest(t, fixture.handler, http.MethodGet, path(fixture.spec, "ab12cd34"), nil, "alice")
	if elsewhere.Code != http.StatusNotFound {
		t.Fatalf("a block prefix of another document: status=%d body=%s, want 404", elsewhere.Code, elsewhere.Body.String())
	}
	exact := dispatchRequest(t, fixture.handler, http.MethodGet, path("f0000001", "b1"), nil, "alice")
	if exact.Code != http.StatusNotFound {
		t.Fatalf("a block id that is no short id: status=%d body=%s, want the 404 it always gave",
			exact.Code, exact.Body.String())
	}
}

// TestABlockPrefixUnderAUUIDSpellingTheRouteReadsIsResolvedToo: the {id} of
// /api/v1/artifacts/{id}/blocks/{block_id} is read with uuid.Parse (parseArtifactID), which
// reads `urn:uuid:<uuid>` as the document it names, so the document a block prefix is matched
// within is read the same way: that spelling answers exactly what the plain id answers - the 409
// of a prefix two of its blocks carry and the route's own 404 for the one block the live
// document does not hold - and never the 500 of a value Postgres refuses as a uuid.
func TestABlockPrefixUnderAUUIDSpellingTheRouteReadsIsResolvedToo(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	document := chosenID("f0000001", 1)
	for _, blockID := range []string{"ab12cd34ef", "ab12cd34ff"} {
		seedExec(t, fixture.database, "an indexed block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, document, blockID, "The block "+blockID+".")
	}

	path := func(document, block string) string {
		return "/api/v1/artifacts/" + document + "/blocks/" + block
	}
	for _, prefix := range []string{"ab12cd34", "ab12cd34e"} {
		plain := dispatchRequest(t, fixture.handler, http.MethodGet, path(document, prefix), nil, "alice")
		urn := dispatchRequest(t, fixture.handler, http.MethodGet, path("urn:uuid:"+document, prefix), nil, "alice")
		if urn.Code == http.StatusInternalServerError {
			t.Fatalf("the urn spelling with the block prefix %q: status=500 body=%s", prefix, urn.Body.String())
		}
		if urn.Code != plain.Code || urn.Body.String() != plain.Body.String() {
			t.Fatalf("the urn spelling with the block prefix %q = status=%d body=%s, want the plain id's status=%d body=%s",
				prefix, urn.Code, urn.Body.String(), plain.Code, plain.Body.String())
		}
	}
}

// TestAWriteRouteThatParsesNoIDActsOnTheResolvedItem: POST /api/v1/messages/{id}/deliveries
// sends the id it reads out of the path to its query as written and parses none of it
// (retryMessageDelivery), so the whole id the layer left there is the message whose delivery it
// retries. The message's id is drawn, and in the test's own database the first eight characters
// of it name that one message.
func TestAWriteRouteThatParsesNoIDActsOnTheResolvedItem(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := directConversationFrom(t, "alice")
	prefix := root.ID[:8]
	retried := retryDelivery(t, handler, prefix, "btw", "alice")
	if retried.Code != http.StatusCreated {
		t.Fatalf("retry by the prefix %s: status=%d body=%s, want 201", prefix, retried.Code, retried.Body.String())
	}
	if attempt := decodeBody[model.MessageDelivery](t, retried); attempt.MessageID != root.ID || attempt.Attempt != 2 {
		t.Fatalf("the retry by the prefix %s = %+v, want attempt 2 of message %s", prefix, attempt, root.ID)
	}
	if by := requester(t, database, root.ID, 2); by == nil || by.Kind != "user" || by.ID != "alice" {
		t.Fatalf("attempt 2 of the message the prefix named records requester %+v, want alice", by)
	}
}

// TestAProjectScopedTokenResolvesAnotherProjectsAskByAPrefix: the project check runs behind the
// prefix layer, so it judges the item the prefix named, and a credential scoped to one project
// writes another project's ask as a credential that names no project does (INFRA-4799). It
// resolves one ask of another project by its whole id and another by its prefix, and each
// request reaches the handler, which answers 200 with the ask the path named, resolved.
func TestAProjectScopedTokenResolvesAnotherProjectsAskByAPrefix(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-token-scoped-to-one-project"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	seedProject(t, rig, brokerTestProject, "Broker")
	other := seedProject(t, rig, "OTH", "Other")

	body := map[string]any{"kind": "resolved", "reason": "Answered elsewhere."}
	for _, spelling := range []struct{ name, id, written string }{
		{"the whole id", chosenID("b0000001", 1), chosenID("b0000001", 1)},
		{"its prefix", chosenID("b0000002", 1), "b0000002"},
	} {
		t.Run(spelling.name, func(t *testing.T) {
			seedAsk(t, rig.database, other.issue, spelling.id, "Which way?")
			resolved := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/asks/"+spelling.written+"/resolve", token, body))
			if resolved.Code != http.StatusOK {
				t.Fatalf("resolve %s's ask by %s: status=%d body=%s, want 200", other.key, spelling.name, resolved.Code, resolved.Body.String())
			}
			if ask := decodeBody[model.Ask](t, resolved); ask.ID != spelling.id || ask.Resolution == nil {
				t.Fatalf("the answer is ask %s with resolution %+v, want %s resolved", ask.ID, ask.Resolution, spelling.id)
			}
		})
	}
}

// A short id names only the messages its caller may read. A direct message, a message on no issue,
// is among the items a prefix names only to a caller GET /api/v1/messages/{id} admits to its
// conversation, so the 409 of an ambiguous prefix lists to any other caller none of its direct
// messages: on GET /api/v1/messages/{id}, GET /api/v2/messages/{id} and GET
// /api/v1/references/questions alike, a prefix that names one direct message and one message of an
// issue names that issue's message alone for it, and reads it, and a prefix that only a direct message
// it may not read carries answers the 404 of a prefix nothing carries. A caller the conversation admits
// is given each direct message it reads with its first line and that line's tree. A direct message's
// whole id is still refused with the conversation's own code, carrying none of its text.
func TestAMessagePrefixNamesADirectMessageOnlyToACallerItsConversationAdmits(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Messages under one prefix", "A spec.")
	direct, roleDirect, onIssue, roleReply := chosenID("e1527700", 1), chosenID("e1527700", 2), chosenID("e1527700", 3), chosenID("f1527700", 1)
	seedExec(t, database, "a direct message to s1", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Where is the *dashboard*?', 'session:s1')
	`, direct, idPrefixAuthor)
	seedExec(t, database, "a direct message to a role", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Who reviews the *dashboard*?', 'role:reviewer')
	`, roleDirect, idPrefixAuthor)
	seedExec(t, database, "its delivery to s-reviewer", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1::uuid, 1, 'aside', 's-reviewer', 'sent')
	`, roleDirect)
	seedExec(t, database, "a reply s-replier wrote in its conversation", `
		insert into messages (id, issue_key, author, body, in_reply_to, target)
		values ($1::uuid, null, '{"kind":"session","id":"s-replier"}'::jsonb, 'I review it.', $2::uuid, 'role:reviewer')
	`, roleReply, roleDirect)
	seedExec(t, database, "a message of the issue", `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A note.')
	`, onIssue, issue.Key, idPrefixAuthor)
	alone := chosenID("d1527700", 1)
	seedExec(t, database, "a direct message to s1 that no other item shares a prefix with", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Is the *dashboard* done?', 'session:s1')
	`, alone, idPrefixAuthor)

	routes := []string{"/api/v1/messages/e1527700", "/api/v2/messages/e1527700", "/api/v1/references/questions?kind=message&id=e1527700"}
	for _, caller := range []directReadCaller{
		bearerCaller("a person token without the person scope", personalTokenOwnedBy(t, database, "carol"), ""),
		bearerCaller("the shared token naming no session", "agent-token", ""),
		bearerCaller("a session in neither conversation", "agent-token", "s2"),
		bearerCaller("a session the message to the role reached that wrote no reply in it", "agent-token", "s-reviewer"),
	} {
		for _, route := range routes {
			response := readDirectAs(handler, caller, route, true)
			if body := response.Body.String(); response.Code == http.StatusConflict ||
				strings.Contains(body, direct) || strings.Contains(body, roleDirect) || strings.Contains(body, "dashboard") {
				t.Errorf("%s reading %s: status=%d body=%s, want an answer naming neither direct message", caller.name, route, response.Code, body)
			}
		}
		read := readDirectAs(handler, caller, "/api/v1/messages/e1527700", false)
		if response := decodeBody[messageRead](t, read); read.Code != http.StatusOK || response.Message.ID != onIssue {
			t.Errorf("%s reading /api/v1/messages/e1527700: status=%d body=%s, want 200 with the issue's message %s",
				caller.name, read.Code, read.Body.String(), onIssue)
		}
		for _, route := range []string{"/api/v1/messages/d1527700", "/api/v2/messages/d1527700"} {
			response := readDirectAs(handler, caller, route, false)
			if body := response.Body.String(); response.Code != http.StatusNotFound || strings.Contains(body, alone) || strings.Contains(body, "dashboard") {
				t.Errorf("%s reading %s, a prefix only a direct message it may not read carries: status=%d body=%s, want the 404 of a prefix nothing carries",
					caller.name, route, response.Code, body)
			}
		}
	}
	for _, route := range []string{"/api/v1/messages/d1527700", "/api/v2/messages/d1527700"} {
		response := readDirectAs(handler, bearerCaller("the session the direct message was sent to", "agent-token", "s1"), route, false)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), alone) {
			t.Errorf("s1 reading %s: status=%d body=%s, want 200 with %s", route, response.Code, response.Body.String(), alone)
		}
	}
	seedPeople(t, database, "bob")
	personToken := bearerCaller("a person token holding the person scope", personalTokenOwnedBy(t, database, "bob", model.ScopePerson), "")
	for _, insider := range []struct {
		caller directReadCaller
		reads  []string
	}{
		{personToken, []string{direct, roleDirect, onIssue}},
		{bearerCaller("the session the direct message was sent to", "agent-token", "s1"), []string{direct, onIssue}},
		{bearerCaller("a session that replied to the message to the role", "agent-token", "s-replier"), []string{roleDirect, onIssue}},
		{personCaller("a person", "bob"), []string{direct, roleDirect, onIssue}},
	} {
		for _, route := range routes {
			response := readDirectAs(handler, insider.caller, route, true)
			answer := decodeBody[ambiguousIDError](t, response)
			listed := make([]string, len(answer.Candidates))
			for index, candidate := range answer.Candidates {
				listed[index] = candidate.ID
				if candidate.FirstLine == "" {
					t.Errorf("%s reading %s: candidate %+v carries no first line", insider.caller.name, route, candidate)
					continue
				}
				requireFirstLineTree(t, candidate)
			}
			if response.Code != http.StatusConflict || answer.Code != contracts.IDAmbiguous || !slices.Equal(listed, insider.reads) {
				t.Errorf("%s reading %s: status=%d body=%s, want 409 %s listing %v", insider.caller.name, route,
					response.Code, response.Body.String(), contracts.IDAmbiguous, insider.reads)
			}
		}
	}

	refused := bearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+direct+"?session=s2", nil)
	if refused.Code != http.StatusForbidden || decodeBody[refusedAnswer](t, refused).Code != "THREAD_FORBIDDEN" ||
		strings.Contains(refused.Body.String(), "dashboard") {
		t.Errorf("s2 reading s1's conversation by its whole id: status=%d body=%s, want 403 THREAD_FORBIDDEN with none of its text",
			refused.Code, refused.Body.String())
	}
}

// TestAReferenceResolvesAPrefixWithinTheOwnerItNames: `?to=` reads a short id as the one item of
// the owner the reference names, and the same prefix under another owner names nothing — while a
// whole id is read whatever owner the reference names, as this route has always read one.
func TestAReferenceResolvesAPrefixWithinTheOwnerItNames(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	first := createInteractionIssue(t, handler, "REF", "Short ids in references", "# Spec\n\nA passage.")
	second := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "REF", "title": "The other issue", "spec": "# Spec\n\nAnother passage.",
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", second.Code, second.Body.String())
	}
	other := decodeBody[struct {
		Key string `json:"key"`
	}](t, second).Key

	id := chosenID("ab000001", 1)
	seedAsk(t, database, first.Key, id, "Which way?")

	node := func(reference string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+reference, nil, "alice")
	}
	owned := node("dispatch://" + first.Key + "/ask/ab000001")
	if owned.Code != http.StatusOK {
		t.Fatalf("a prefix within its owner: status=%d body=%s, want 200", owned.Code, owned.Body.String())
	}
	if answered := decodeBody[struct {
		Node struct {
			ID string `json:"id"`
		} `json:"node"`
	}](t, owned).Node.ID; answered != id {
		t.Fatalf("the node carries id %q, want the whole id %q", answered, id)
	}

	elsewhere := node("dispatch://" + other + "/ask/ab000001")
	if elsewhere.Code != http.StatusNotFound {
		t.Fatalf("the same prefix under another owner: status=%d body=%s, want 404", elsewhere.Code, elsewhere.Body.String())
	}

	whole := node("dispatch://" + other + "/ask/" + id)
	if whole.Code != http.StatusOK {
		t.Fatalf("the whole id under another owner: status=%d body=%s, want the 200 this route has always given",
			whole.Code, whole.Body.String())
	}
}

// TestAReferenceResolvesAPrefixWithinTheProjectDocumentItNames: an ask and a comment written on
// a project document are owned by that document, and the reference names it
// (`dispatch://<PROJECT>/artifact/<slug>/ask/<id>`), so `?to=` reads a short id as the one item
// of that document carrying it. The same prefix on another document of the project, and under
// the project's issue, names that owner's item or nothing at all.
func TestAReferenceResolvesAPrefixWithinTheProjectDocumentItNames(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "PDR", "Short ids on a document", "# Spec\n\nA passage.")
	handbook := createProjectDocument(t, handler, "PDR", "Handbook", "# Handbook\n")
	notes := createProjectDocument(t, handler, "PDR", "Notes", "# Notes\n")

	handbookAsk, notesAsk := chosenID("ba000001", 1), chosenID("ba000001", 2)
	handbookComment, issueAsk := chosenID("bc000001", 1), chosenID("bc000001", 2)
	for _, item := range []struct{ id, artifact, question string }{
		{handbookAsk, handbook.ID, "Which vendor?"},
		{notesAsk, notes.ID, "Which region?"},
	} {
		seedExec(t, database, "a document ask", `
			insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)
		`, item.id, item.artifact, idPrefixAuthor, item.question)
	}
	seedExec(t, database, "a document comment", `
		insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)
	`, handbookComment, handbook.ID, idPrefixAuthor, "A remark on the handbook.")
	seedAsk(t, database, issue.Key, issueAsk, "Which way?")

	node := func(reference string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+reference, nil, "alice")
	}
	answeredID := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			Node struct {
				ID string `json:"id"`
			} `json:"node"`
		}](t, response).Node.ID
	}
	for _, test := range []struct {
		name, reference, want string
	}{
		{"an ask of the handbook", "dispatch://PDR/artifact/" + handbook.Slug + "/ask/ba000001", handbookAsk},
		{"an ask of the notes", "dispatch://PDR/artifact/" + notes.Slug + "/ask/ba000001", notesAsk},
		{"a comment of the handbook", "dispatch://PDR/artifact/" + handbook.Slug + "/comment/bc000001", handbookComment},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := node(test.reference)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", test.name, response.Code, response.Body.String())
			}
			if answered := answeredID(response); answered != test.want {
				t.Fatalf("%s: the node carries id %q, want the whole id %q", test.name, answered, test.want)
			}
		})
	}

	elsewhere := node("dispatch://PDR/artifact/" + handbook.Slug + "/ask/bc000001")
	if elsewhere.Code != http.StatusNotFound {
		t.Fatalf("a prefix only the issue's ask carries: status=%d body=%s, want 404",
			elsewhere.Code, elsewhere.Body.String())
	}
	onTheIssue := node("dispatch://" + issue.Key + "/ask/ba000001")
	if onTheIssue.Code != http.StatusNotFound {
		t.Fatalf("a document's prefix under the issue: status=%d body=%s, want 404",
			onTheIssue.Code, onTheIssue.Body.String())
	}
	whole := node("dispatch://PDR/artifact/" + notes.Slug + "/ask/" + handbookAsk)
	if whole.Code != http.StatusOK || answeredID(whole) != handbookAsk {
		t.Fatalf("the whole id under another document: status=%d body=%s, want the 200 this route has always given",
			whole.Code, whole.Body.String())
	}
}

// TestTheQuestionMapRouteAnswersEverySourceKind: a `#id` in one source's text resolves against
// the question map of the document that text belongs to, and the route answers that map for a
// source of each of the four kinds, by whole id and by prefix; a source whose text belongs to no
// document is 404.
func TestTheQuestionMapRouteAnswersEverySourceKind(t *testing.T) {
	t.Parallel()
	settle := clocktest.Held()
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: settle})
	issue := createInteractionIssue(t, handler, "QMP", "A spec with a question", "# Spec\n\nA passage.")
	runCreatedSpecSettlement(t, settle, database, issue.PrimaryArtifactID)
	seedExec(t, database, "a version declaring a question block", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n")

	blockAsk := chosenID("ba000001", 1)
	seedExec(t, database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, idPrefixAuthor, issue.PrimaryArtifactID)
	seedAskOpenedEvent(t, database, issue.Key, blockAsk)
	comment := chosenID("bc000001", 1)
	seedExec(t, database, "a comment of the issue", `
		insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A remark.')
	`, comment, issue.Key, idPrefixAuthor)
	message := chosenID("bd000001", 1)
	seedExec(t, database, "a message of the issue", `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A note.')
	`, message, issue.Key, idPrefixAuthor)

	type questionsAnswer struct {
		Document  string `json:"document"`
		Questions []struct {
			BlockID   string `json:"block_id"`
			Ask       string `json:"ask"`
			Reference string `json:"reference"`
		} `json:"questions"`
	}
	askReference := "dispatch://" + issue.Key + "/ask/" + blockAsk
	for _, source := range []struct{ kind, id, prefix string }{
		{"artifact", issue.PrimaryArtifactID, issue.PrimaryArtifactID[:8]},
		{"ask", blockAsk, "ba000001"},
		{"comment", comment, "bc000001"},
		{"message", message, "bd000001"},
	} {
		for _, spelling := range []struct{ name, written string }{{"the whole id", source.id}, {"its prefix", source.prefix}} {
			name, written := spelling.name, spelling.written
			read := dispatchRequest(t, handler, http.MethodGet,
				"/api/v1/references/questions?kind="+source.kind+"&id="+written, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("%s by %s: status=%d body=%s, want 200", source.kind, name, read.Code, read.Body.String())
			}
			answer := decodeBody[questionsAnswer](t, read)
			if answer.Document != issue.PrimaryArtifactID {
				t.Fatalf("%s by %s: document=%q, want the issue's spec %q", source.kind, name, answer.Document, issue.PrimaryArtifactID)
			}
			if len(answer.Questions) != 1 || answer.Questions[0].BlockID != "q1" || answer.Questions[0].Ask != blockAsk ||
				answer.Questions[0].Reference != askReference {
				t.Fatalf("%s by %s: questions=%+v, want q1 naming %s at %s", source.kind, name, answer.Questions, blockAsk, askReference)
			}
		}
	}

	direct := chosenID("be000001", 1)
	seedExec(t, database, "a direct message", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Where is the dashboard?', 'session:s1')
	`, direct, idPrefixAuthor)
	missing := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references/questions?kind=message&id=be000001", nil, "alice")
	if missing.Code != http.StatusNotFound || decodeBody[refusedAnswer](t, missing).Code != "NOT_FOUND" {
		t.Fatalf("a source whose text belongs to no document: status=%d body=%s, want 404 NOT_FOUND",
			missing.Code, missing.Body.String())
	}

	wrongKind := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references/questions?kind=issue&id="+issue.PrimaryArtifactID, nil, "alice")
	if wrongKind.Code != http.StatusBadRequest || decodeBody[refusedAnswer](t, wrongKind).Code != "INVALID_KIND" {
		t.Fatalf("a kind that is no reference source: status=%d body=%s, want 400 INVALID_KIND",
			wrongKind.Code, wrongKind.Body.String())
	}
}

// The id the question map takes arrives in the query string, which the prefix layer never
// touches: that layer rewrites path values alone (resolveIDPrefixes), so the canonical
// spelling of one written another of uuid.Parse's ways is the read's own to bind
// (refs.ScopeOf, canonicalUUID), the one place it is canonicalized. Without it,
// `urn:uuid:<uuid>` reaches a uuid column as written, Postgres refuses it ("invalid input
// syntax for type uuid", SQLSTATE 22P02) and the read answers 500 where the canonical id
// answers the document; the braced spelling, which Postgres does read, answers that document
// under a name in braces rather than the id every other read of it carries. Every spelling of
// one id answers what the canonical id answers, and one nothing carries this route's own 404.
func TestTheQuestionMapRouteReadsEveryUuidSpellingAsTheCanonicalID(t *testing.T) {
	t.Parallel()
	settle := clocktest.Held()
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: settle})
	issue := createInteractionIssue(t, handler, "QMU", "A spec with a question", "# Spec\n\nA passage.")
	runCreatedSpecSettlement(t, settle, database, issue.PrimaryArtifactID)
	seedExec(t, database, "a version declaring a question block", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n")
	blockAsk := chosenID("ca000001", 1)
	seedExec(t, database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, idPrefixAuthor, issue.PrimaryArtifactID)
	seedAskOpenedEvent(t, database, issue.Key, blockAsk)

	type questionsAnswer struct {
		Document  string `json:"document"`
		Questions []struct {
			BlockID string `json:"block_id"`
			Ask     string `json:"ask"`
		} `json:"questions"`
	}
	questions := func(kind, id string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet,
			"/api/v1/references/questions?kind="+kind+"&id="+url.QueryEscape(id), nil, "alice")
	}
	for _, test := range []struct{ name, kind, id string }{
		{"the spec written urn:uuid:", "artifact", "urn:uuid:" + issue.PrimaryArtifactID},
		{"the spec written in braces", "artifact", "{" + issue.PrimaryArtifactID + "}"},
		{"the block's ask written urn:uuid:", "ask", "urn:uuid:" + blockAsk},
		{"the block's ask written in braces", "ask", "{" + blockAsk + "}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := questions(test.kind, test.id)
			if read.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want the 200 the canonical id answers",
					test.name, read.Code, read.Body.String())
			}
			answer := decodeBody[questionsAnswer](t, read)
			if answer.Document != issue.PrimaryArtifactID {
				t.Fatalf("%s: document=%q, want the canonical id of the issue's spec %q",
					test.name, answer.Document, issue.PrimaryArtifactID)
			}
			if len(answer.Questions) != 1 || answer.Questions[0].BlockID != "q1" || answer.Questions[0].Ask != blockAsk {
				t.Fatalf("%s: questions=%+v, want q1 naming %s", test.name, answer.Questions, blockAsk)
			}
		})
	}

	const unknown = "00000000-0000-4000-8000-000000000000"
	for _, written := range []string{unknown, "urn:uuid:" + unknown, "{" + unknown + "}"} {
		missing := questions("ask", written)
		if missing.Code != http.StatusNotFound || decodeBody[refusedAnswer](t, missing).Code != "NOT_FOUND" {
			t.Fatalf("an ask nothing carries, written %q: status=%d body=%s, want 404 NOT_FOUND",
				written, missing.Code, missing.Body.String())
		}
	}
}

func runCreatedSpecSettlement(t *testing.T, settle *clocktest.Fake, database *store.Store, spec string) {
	t.Helper()
	due := settle.AwaitArmed(t, fmt.Sprintf("the settlement timer of spec %s that the create path arms (Docs.ScheduleSettlement), "+
		"the one timer the create arms on the document service's clock", spec), 1)[0]
	settle.Advance(max(0, due.Sub(settle.Now())))
	awaitSettled(t, database, spec)
}

// `?to=` and `?from=` carry the other query-string id of these two routes, an item id inside a
// dispatch:// reference. A spelling other than the canonical one is no 500 there: the graph
// keys an item node by the id as text (loadAskNodes matches on `id::text`), so nothing binds
// the value to a uuid column, and a reference naming no node gets the 404 this route answers
// for one. The canonical id, which the graph does hold, answers its node.
func TestAReferenceWritingAnIDAnotherWayIsNoFiveHundred(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "URN", "An ask a reference names", "# Spec\n\nA passage.")
	id := chosenID("cb000001", 1)
	seedAsk(t, database, issue.Key, id, "Which way?")
	for _, direction := range []string{"to", "from"} {
		for _, test := range []struct {
			written string
			want    int
		}{
			{written: id, want: http.StatusOK},
			{written: "urn:uuid:" + id, want: http.StatusNotFound},
			{written: "{" + id + "}", want: http.StatusNotFound},
		} {
			reference := "dispatch://" + issue.Key + "/ask/" + test.written
			response := dispatchRequest(t, handler, http.MethodGet,
				"/api/v1/references?"+direction+"="+url.QueryEscape(reference), nil, "alice")
			if response.Code != test.want {
				t.Errorf("?%s=%s: status=%d body=%s, want %d",
					direction, reference, response.Code, response.Body.String(), test.want)
			}
		}
	}
}

type unknownIDRouteProbe struct {
	body   any
	at     func(t *testing.T, database queryer) any
	bearer bool
}

var unknownIDRouteProbes = map[string]unknownIDRouteProbe{
	"PATCH /api/v1/asks/{id}":         {body: map[string]any{"question": "Which way?"}},
	"PUT /api/v1/asks/{id}/asked-of":  {body: map[string]any{"asked_of": "alice"}},
	"PUT /api/v1/asks/{id}/agreement": {body: map[string]any{"answer_event_id": 1, "agreed": true}},
	"POST /api/v1/asks/{id}/resolve":  {body: map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
	"PUT /api/v1/me/asks/{id}/snooze": {at: func(t *testing.T, database queryer) any {
		return map[string]any{"snoozed_until": databaseNow(t, database).Add(pastTheRun).UTC().Format(time.RFC3339)}
	}},
	"PATCH /api/v1/comments/{id}":                            {body: map[string]any{"body": "A remark."}},
	"POST /api/v1/comments/{id}/deliveries":                  {body: map[string]any{"actor": sessionActor(), "delivery": "btw"}},
	"POST /api/v1/comments/{id}/reply":                       {body: map[string]any{"actor": sessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"PATCH /api/v1/messages/{id}":                            {body: map[string]any{"body": "A corrected message."}},
	"POST /api/v1/messages/{id}/deliveries":                  {body: map[string]any{"actor": sessionActor(), "delivery": "btw"}},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {bearer: true},
	"POST /api/v1/messages/{id}/reply":                       {body: map[string]any{"actor": sessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"POST /api/v1/artifacts/{id}/rebuild":                    {body: map[string]any{}},
	"PATCH /api/v1/artifacts/{id}":                           {body: map[string]any{"name": "Launch notes"}},
	"POST /api/v1/artifacts/{id}/versions":                   {body: map[string]any{"summary": "A named version"}},
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     {body: map[string]any{"text_sha256": strings.Repeat("0", 64)}},
	"PUT /api/v1/me/documents/{id}/read":                     {body: map[string]any{"version": 1}},
	"POST /api/v1/artifacts/{id}/_test/delete-mark":          {body: map[string]any{"action": "mark"}},
}

func unknownIDRouteRequest(t *testing.T, handler http.Handler, method, path string, probe unknownIDRouteProbe, fallback string) *httptest.ResponseRecorder {
	t.Helper()
	if !probe.bearer {
		if probe.body != nil {
			return dispatchRequest(t, handler, method, path, probe.body, "alice")
		}
		if fallback == "" {
			return dispatchRequest(t, handler, method, path, nil, "alice")
		}
		return dispatchRequest(t, handler, method, path, json.RawMessage(fallback), "alice")
	}
	encoded := []byte(fallback)
	if probe.body != nil {
		var err error
		if encoded, err = json.Marshal(probe.body); err != nil {
			t.Fatalf("encode the probe of %s %s: %v", method, path, err)
		}
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// A route's ID names the 404 that route answers for an id of its kind it does not hold - a route
// file's declaration states it, and a routeRow its IDs column - and the prefix layer answers a
// prefix that names none with that code, copied there by hand (resolvePathValue). This drives
// every resolving route of both versions with a whole uuid nothing carries - which the layer
// leaves as written (mentions.IsIDPrefix), so the answer is the handler's own - and holds what the
// handler writes to what the table claims, the {block_id} of the block routes with a document
// that exists and a block id nothing carries. A /api/v1 route is sent a probe of its own; a /api/v2
// route is sent the request of the route tour's step of it that sends that wildcard missing
// (tourStep.Missing), its first step where none does, which its decoder reads. A route whose code
// is wrong fails by its own name. The route that answers no 404 for an id it does not hold
// (NoNotFound) is held to that: its answer is anything but a 404.
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithTestHooks(t)
	issue := createInteractionIssue(t, handler, "TEST", "Unknown ids", "# Spec\n\nA passage.")
	unknown := chosenID("e0000009", 7)
	fill := func(pattern, id, blockID string) string {
		path := strings.ReplaceAll(pattern, "/issues/{key}", "/issues/"+issue.Key)
		path = strings.ReplaceAll(path, "{id}", id)
		path = strings.ReplaceAll(path, "{block_id}", blockID)
		path = strings.ReplaceAll(path, "{session_id}", "s1")
		path = strings.ReplaceAll(path, "{number}", "1")
		return strings.ReplaceAll(path, "{attempt}", "1")
	}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		name := route.Method + " " + route.Pattern
		if route.Version != apiV1 || route.IDs == nil || !route.IDs.resolves() {
			continue
		}
		entry := *route.IDs
		t.Run(name, func(t *testing.T) {
			probe := unknownIDRouteProbes[name]
			type idProbe struct {
				what, path string
				want       apicode.Code
				none       bool
			}
			probes := []idProbe{}
			if entry.Kind != "" {
				probes = append(probes, idProbe{"an id", fill(route.Pattern, unknown, "b1"), entry.NotFound, entry.NoNotFound})
			}
			if entry.Blocks {
				probes = append(probes, idProbe{"a block id", fill(route.Pattern, issue.PrimaryArtifactID, unknown), entry.BlockNotFound, false})
			}
			for _, each := range probes {
				if probe.at != nil {
					probe.body = probe.at(t, database.Pool)
				}
				answer := unknownIDRouteRequest(t, handler, route.Method, each.path, probe, routeProbeBody(route))
				if each.none {
					if answer.Code == http.StatusNotFound {
						t.Fatalf("%s answers 404 %s for %s nothing carries; its ID says it answers none: %s",
							name, decodeBody[refusedAnswer](t, answer).Code, each.what, answer.Body.String())
					}
					continue
				}
				if answer.Code != http.StatusNotFound {
					t.Fatalf("%s answers %d for %s nothing carries, not the 404 its ID names (%s): %s",
						name, answer.Code, each.what, each.want.V1Name(), answer.Body.String())
				}
				if code := decodeBody[refusedAnswer](t, answer).Code; code != each.want.V1Name() {
					t.Fatalf("%s answers 404 %q for %s nothing carries; its ID names %q, which is what a prefix nothing carries gets",
						name, code, each.what, each.want.V1Name())
				}
			}
		})
	}

	t.Run("/api/v2", func(t *testing.T) {
		tour := newRouteTour(t)
		steps := tourSteps()
		stepOf := func(name, param string) (tourStep, bool) {
			var first *tourStep
			for index, step := range steps {
				if step.route() != name {
					continue
				}
				if slices.ContainsFunc(step.Missing, func(missing tourMissing) bool { return missing.Param == param }) {
					return step, true
				}
				if first == nil {
					first = &steps[index]
				}
			}
			if first == nil {
				return tourStep{}, false
			}
			return *first, true
		}
		driven := 0
		for _, name := range slices.Sorted(maps.Keys(tour.routes)) {
			route := tour.routes[name]
			if route.IDs == nil || !route.IDs.resolves() {
				continue
			}
			driven++
			t.Run(name, func(t *testing.T) {
				type idProbe struct {
					param string
					want  apicode.Code
					none  bool
				}
				var probes []idProbe
				if route.IDs.Kind != "" {
					probes = append(probes, idProbe{"id", route.IDs.NotFound, route.IDs.NoNotFound})
				}
				if route.IDs.Blocks {
					probes = append(probes, idProbe{"block_id", route.IDs.BlockNotFound, false})
				}
				for _, probe := range probes {
					step, stepped := stepOf(name, probe.param)
					if !stepped {
						t.Fatalf("no step of the route tour calls %s, so its {%s} is sent missing nowhere", name, probe.param)
					}
					tour, request := step.setup(t, tour)
					request.Path = maps.Clone(request.Path)
					request.Path[probe.param] = unknown
					answer := tour.send(t, route, request, "")
					code, _ := refusalOf(t, answer)
					if probe.none {
						if answer.Code == http.StatusNotFound {
							t.Fatalf("%s answers 404 %s for a {%s} nothing carries; its IDs say it answers none: %s",
								name, code, probe.param, answer.Body.String())
						}
						continue
					}
					if answer.Code != http.StatusNotFound || code != probe.want.Name() {
						t.Fatalf("%s answers %d %s for a {%s} nothing carries, not the 404 %s its IDs name: %s",
							name, answer.Code, code, probe.param, probe.want.Name(), answer.Body.String())
					}
				}
			})
		}
		if driven == 0 {
			t.Fatal("no /api/v2 route the tour walks resolves an id, so none was driven")
		}
	})
}
