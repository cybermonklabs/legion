package api

// rls_question_map_sight_test.go holds the question map's validator to its reader's sight. A
// reader that sees every project keeps the sealed tag of kept revisions and its 304
// (question_map_etag.go). Any other reader's map turns on its sight too, and its sight moves with
// no write the kept revisions count, so such a reader (sightBound) is sealed no tag and checks
// none: its map is read fresh and goes out under a tag of its own bytes on /api/v1.
// GET /api/v2/asks?source= carries no ETag because its as_of changes on every read.

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestARestrictedReadersQuestionMapTakesNoTagItsSightCanOutdate: alice owns PUBA, PUBB and PRIV,
// all public at first, and PUBB-1's spec declares one question block, q1. bob, a full member,
// reads the question map of that spec (kind artifact) and of a comment on PUBB-1, whose text
// belongs to that spec (kind comment), on both versions of the route.
//
//   - The control: while every project is public, bob sees every project, so each /api/v1 read
//     carries the sealed "qm3." tag, and a read holding it is answered 304, as before.
//   - PRIV is made private, so bob no longer sees every project, and no revision of his maps
//     moves. His held "qm3." tag is answered 200 with the map, never 304, and each /api/v1 read
//     carries the tag of its own bytes, which a read holding it is answered 304.
//   - bob is made a restricted member that no access list names, by a write to people, which no
//     trigger watches, so no revision moves. He sees no project now. Every tag he holds, the
//     "qm3." tag and the tag of the bytes, is answered as his read holding none is, never 304:
//     the map of the spec as the map of a document no row holds, and the map of the comment 404
//     NOT_FOUND, on both versions.
func TestARestrictedReadersQuestionMapTakesNoTagItsSightCanOutdate(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	for _, project := range []string{"PUBA", "PUBB", "PRIV"} {
		if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project + " project"}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	const question = "Which region goes first?"
	issue := qmCreateIssue(t, handler, database, "PUBB", "The mapped issue", "# Spec\n\n"+questionBlockText("q1", question))
	spec := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, handler, spec, "q1", question)
	ask := blockAskID(t, handler, issue.Key, "q1")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Settle #q1 first."}, "alice").ID
	hiddenIssue := qmCreateIssue(t, handler, database, "PRIV", "The private issue", "# Spec").Key
	missing := uuid.NewString()

	read := func(t *testing.T, target, etag string) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, http.MethodGet, target, nil, "bob")
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	v1 := func(kind, id string) string { return "/api/v1/references/questions?kind=" + kind + "&id=" + id }
	v2 := func(kind, id string) string { return "/api/v2/asks?source=" + kind + ":" + id }
	sources := []struct{ kind, id string }{{"artifact", spec}, {"comment", comment}}
	// bytesTag is the tag of a sight-bound /api/v1 answer: its own bytes, closed as every list
	// validator is (listETag).
	bytesTag := func(body []byte) string {
		hash := sha256.New()
		_, _ = hash.Write(body)
		return served.listETag(hash, false)
	}
	wantQ1 := []questionMapEntry{{BlockID: "q1", Ask: ask, Reference: "dispatch://" + issue.Key + "/ask/" + ask}}
	requireQ1 := func(t *testing.T, response *httptest.ResponseRecorder, what string) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200 with q1's ask", what, response.Code, response.Body.String())
		}
		if answer := decodeBody[questionMapAnswer](t, response); answer.Document != spec || !slices.Equal(answer.Questions, wantQ1) {
			t.Fatalf("%s reads %+v, want document %s with questions %+v", what, answer, spec, wantQ1)
		}
	}
	listedBlocks := func(t *testing.T, response *httptest.ResponseRecorder) []string {
		t.Helper()
		var blocks []string
		for _, item := range decodeBody[page[struct {
			QuestionBlockID string `json:"question_block_id"`
		}]](t, response).Items {
			blocks = append(blocks, item.QuestionBlockID)
		}
		return blocks
	}

	// The control: every project is public and bob sees every project.
	qm3 := map[string]string{}
	for _, source := range sources {
		what := "bob's /api/v1 map of the " + source.kind + " while every project is public"
		first := read(t, v1(source.kind, source.id), "")
		requireQ1(t, first, what)
		tag := first.Header().Get("ETag")
		if !strings.HasPrefix(tag, `"qm3.`) {
			t.Fatalf("%s carries ETag %q, want the sealed \"qm3.\" tag: the control proves nothing", what, tag)
		}
		qm3[source.kind] = tag
		requireNotModified(t, read(t, v1(source.kind, source.id), tag), tag, what+", holding its tag")
	}
	for _, source := range sources {
		response := read(t, v2(source.kind, source.id), qm3[source.kind])
		if response.Code != http.StatusOK || !slices.Equal(listedBlocks(t, response), []string{"q1"}) {
			t.Fatalf("bob's /api/v2 asks of the %s while every project is public: status=%d body=%s, want q1's ask", source.kind, response.Code, response.Body.String())
		}
		if tag := response.Header().Get("ETag"); tag != "" {
			t.Errorf("bob's /api/v2 asks of the %s while every project is public carries ETag %q, want none", source.kind, tag)
		}
	}

	// revisions is the sum of every kept question-map revision, which a write the revisions count
	// moves.
	revisions := func(t *testing.T) int64 {
		t.Helper()
		var sum int64
		if err := database.Pool.QueryRow(context.Background(), `
			select (select coalesce(sum(weight), 0) from question_document_revisions)
				+ (select coalesce(sum(weight), 0) from question_owner_revisions)
				+ (select coalesce(sum(weight), 0) from question_project_revisions)`).Scan(&sum); err != nil {
			t.Fatalf("read the kept question-map revisions: %v", err)
		}
		return sum
	}

	// PRIV turns private: bob no longer sees every project, and his maps hold what they held.
	makeRLSPrivate(t, database, deps.Events, "PRIV")
	if hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+hiddenIssue, nil, "bob"); hidden.Code != http.StatusNotFound {
		t.Fatalf("bob reads %s %d once PRIV is private, want 404: the row proves nothing", hiddenIssue, hidden.Code)
	}
	byteTags := map[string]string{}
	for _, source := range sources {
		target := v1(source.kind, source.id)
		what := "bob's /api/v1 map of the " + source.kind + " once PRIV is private"
		held := read(t, target, qm3[source.kind])
		if held.Code == http.StatusNotModified {
			t.Errorf("%s, holding the \"qm3.\" tag he took while he saw every project: 304, want 200 with his map read again", what)
		} else {
			requireQ1(t, held, what+", holding the \"qm3.\" tag")
		}
		fresh := read(t, target, "")
		requireQ1(t, fresh, what)
		tag := fresh.Header().Get("ETag")
		if want := bytesTag(fresh.Body.Bytes()); tag != want {
			t.Errorf("%s carries ETag %q, want the tag of its own bytes %s, not a sealed tag of kept revisions", what, tag, want)
			continue
		}
		byteTags[source.kind] = tag
		requireNotModified(t, read(t, target, tag), tag, what+", holding the tag of its bytes")
	}

	// bob turns restricted and no access list names him: he sees no project, and no write the
	// kept revisions count is made.
	before := revisions(t)
	if _, err := database.Pool.Exec(context.Background(), `update people set member_kind = 'restricted' where email = 'bob'`); err != nil {
		t.Fatalf("make bob a restricted member: %v", err)
	}
	if after := revisions(t); after != before {
		t.Fatalf("making bob a restricted member moved the kept question-map revisions from %d to %d: the row proves nothing", before, after)
	}
	if hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "bob"); hidden.Code != http.StatusNotFound {
		t.Fatalf("bob reads %s %d once he is a restricted member no list names, want 404: the row proves nothing", issue.Key, hidden.Code)
	}
	asMissing := func(response *httptest.ResponseRecorder, id string) string {
		return response.Header().Get("Content-Type") + " " + strings.ReplaceAll(strings.TrimSpace(response.Body.String()), id, "<id>")
	}
	for _, source := range sources {
		target := v1(source.kind, source.id)
		what := "bob's /api/v1 map of the " + source.kind + " once he sees no project"
		fresh := read(t, target, "")
		switch source.kind {
		case "artifact":
			if absent := read(t, v1("artifact", missing), ""); fresh.Code != absent.Code || asMissing(fresh, spec) != asMissing(absent, missing) {
				t.Errorf("%s: status=%d body=%s, want what the map of a document no row holds answers: status=%d body=%s",
					what, fresh.Code, fresh.Body.String(), absent.Code, absent.Body.String())
			}
		case "comment":
			if code := responseCode(t, fresh); fresh.Code != http.StatusNotFound || code != "NOT_FOUND" {
				t.Errorf("%s: status=%d code=%q body=%s, want 404 NOT_FOUND", what, fresh.Code, code, fresh.Body.String())
			}
		}
		for _, held := range []struct{ name, tag string }{{"the \"qm3.\" tag", qm3[source.kind]}, {"the tag of his earlier bytes", byteTags[source.kind]}} {
			if held.tag == "" {
				continue
			}
			response := read(t, target, held.tag)
			switch {
			case response.Code == http.StatusNotModified:
				t.Errorf("%s, holding %s: 304, want what his read holding no tag answers (%d)", what, held.name, fresh.Code)
			case response.Code != fresh.Code || response.Body.String() != fresh.Body.String():
				t.Errorf("%s, holding %s: status=%d body=%s, want what his read holding no tag answers: status=%d body=%s",
					what, held.name, response.Code, response.Body.String(), fresh.Code, fresh.Body.String())
			}
		}
	}
	for _, source := range sources {
		target := v2(source.kind, source.id)
		what := "bob's /api/v2 asks of the " + source.kind + " once he sees no project, holding his earlier /api/v1 tag"
		response := read(t, target, qm3[source.kind])
		switch {
		case response.Code == http.StatusNotModified:
			t.Errorf("%s: 304, want his asks read again", what)
		case source.kind == "artifact" && (response.Code != http.StatusOK || len(listedBlocks(t, response)) != 0):
			t.Errorf("%s: status=%d body=%s, want 200 with no ask, as the asks of a document no row holds", what, response.Code, response.Body.String())
		case source.kind == "comment" && response.Code != http.StatusNotFound:
			t.Errorf("%s: status=%d body=%s, want 404, as for a source whose text belongs to no document he may see", what, response.Code, response.Body.String())
		}
		if tag := response.Header().Get("ETag"); tag != "" {
			t.Errorf("%s carries ETag %q, want none", what, tag)
		}
	}
}
