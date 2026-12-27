package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ambiguousReferenceScopeRead(t *testing.T, handler http.Handler, version, address, login string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/"+version+"/references?to="+url.QueryEscape(address), nil)
	request.Header.Set("X-Dispatch-User", login)
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireAmbiguousReferenceScope(t *testing.T, handler http.Handler, address, prefix, kind, login, document string) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		for _, trees := range []bool{false, true} {
			response := wantStatus(t, "ambiguous "+kind+" reference", ambiguousReferenceScopeRead(t, handler, version, address+prefix, login, trees), http.StatusConflict)
			answer := decodeBody[ambiguousIDError](t, response)
			if len(answer.Candidates) != 2 {
				t.Fatalf("%s as %s trees=%t: candidates %+v, want both readable %ss", version, login, trees, answer.Candidates, kind)
			}
			for index, candidate := range answer.Candidates {
				wantID := chosenID(prefix, index+1)
				wantScope := model.TextScope{Named: true, Document: document}
				if candidate.Kind != kind || candidate.ID != wantID || candidate.Ref != address+wantID || candidate.FirstLine != "A readable ambiguity source." || candidate.QuestionDocument != wantScope {
					t.Errorf("%s as %s trees=%t: candidate %+v, want %s %s scoped to %+v", version, login, trees, candidate, kind, wantID, wantScope)
				}
				if trees {
					requireFirstLineTree(t, candidate)
				} else if candidate.FirstLineTree != nil {
					t.Errorf("%s as %s: candidate %s carries an unrequested tree", version, login, candidate.ID)
				}
				whole := wantStatus(t, "full "+kind+" reference", ambiguousReferenceScopeRead(t, handler, version, address+wantID, login, trees), http.StatusOK)
				node := decodeBody[struct {
					Node model.GraphNode `json:"node"`
				}](t, whole).Node
				if node.QuestionDocument != wantScope || candidate.QuestionDocument != node.QuestionDocument {
					t.Errorf("%s as %s trees=%t: candidate scope %+v, node scope %+v, want %+v", version, login, trees, candidate.QuestionDocument, node.QuestionDocument, wantScope)
				}
			}
		}
	}
}

func TestAmbiguousReferenceScopesNameNoProjectDeniedDocument(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	key := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	spec := strings.TrimPrefix(f.items["OPEN"][1], "document ")
	vaultKey := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	var document string
	if err := f.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'OPEN', 'ambiguity-scope', 'Ambiguity scope', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`, key).Scan(&document); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the document moved to VAULT", `update artifacts set issue_key = $2, project_key = 'VAULT' where id = $1`, document, vaultKey)
	for _, source := range []struct{ kind, prefix string }{{"ask", "a9882000"}, {"comment", "c9882000"}} {
		for nth := 1; nth <= 2; nth++ {
			id := chosenID(source.prefix, nth)
			if source.kind == "ask" {
				seedAsk(t, f.database, key, id, "A readable ambiguity source.")
				seedExec(t, f.database, "the ask's moved anchor", `update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, id, document)
			} else {
				seedExec(t, f.database, "a comment on the moved document", `
					insert into comments (id, issue_key, author, body, anchor)
					values ($1, $2, '{"kind":"user","id":"alice"}', 'A readable ambiguity source.', jsonb_build_object('artifact_id', $3::text))`, id, key, document)
			}
		}
		address := "dispatch://" + key + "/" + source.kind + "/"
		requireAmbiguousReferenceScope(t, f.handler, address, source.prefix, source.kind, "bob", "")
		requireAmbiguousReferenceScope(t, f.handler, address, source.prefix, source.kind, "alice", document)
	}
	seedExec(t, f.database, "the issue spec moved to VAULT", `update artifacts set project_key = 'VAULT' where id = $1`, spec)
	for nth := 1; nth <= 2; nth++ {
		seedExec(t, f.database, "a message with a private scope", `
			insert into messages (id, issue_key, author, body)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'A readable ambiguity source.')`, chosenID("d9882000", nth), key)
	}
	address := "dispatch://" + key + "/message/"
	requireAmbiguousReferenceScope(t, f.handler, address, "d9882000", "message", "bob", "")
	requireAmbiguousReferenceScope(t, f.handler, address, "d9882000", "message", "alice", spec)
}

func checkAmbiguousReferenceAuthorScope(t *testing.T, private bool) {
	t.Helper()
	f := seedProjectAccess(t, private)
	key := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	spec := strings.TrimPrefix(f.items["OPEN"][1], "document ")
	ask := strings.TrimPrefix(f.items["OPEN"][2], "ask ")
	var document, direct string
	for _, target := range []struct {
		slug string
		id   *string
	}{{"ambiguity-scope", &document}, {"direct-scope", &direct}} {
		if err := f.database.Pool.QueryRow(t.Context(), `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'OPEN', $2, $2, 'doc', '{"kind":"user","id":"alice"}') returning id::text`, key, target.slug).Scan(target.id); err != nil {
			t.Fatal(err)
		}
	}
	seedExec(t, f.database, "the reserved ask's anchor", `update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, ask, document)
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := graphseedtest.SeedAuthorOnly(t.Context(), tx, graphstore.Node{
		Kind: "ask", ID: ask, Supertag: "ask", State: graphstore.StateLive,
		MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct {
		prefix string
		anchor any
	}{{"c9882100", nil}, {"c9882200", direct}} {
		for nth := 1; nth <= 2; nth++ {
			seedExec(t, f.database, "a readable reply to the reserved ask", `
				insert into comments (id, issue_key, author, body, anchor, ask_id)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'A readable ambiguity source.',
					case when $3::text is null then null else jsonb_build_object('artifact_id', $3::text) end, $4::uuid)`, chosenID(source.prefix, nth), key, source.anchor, ask)
		}
		bobScope, aliceScope := spec, document
		if source.anchor != nil {
			bobScope, aliceScope = direct, direct
		}
		address := "dispatch://" + key + "/comment/"
		requireAmbiguousReferenceScope(t, f.handler, address, source.prefix, "comment", "bob", bobScope)
		requireAmbiguousReferenceScope(t, f.handler, address, source.prefix, "comment", "alice", aliceScope)
	}
}

func TestAmbiguousReferenceScopesPassAuthorReservedAsksWithHeldProjects(t *testing.T) {
	t.Parallel()
	checkAmbiguousReferenceAuthorScope(t, true)
}

func TestAmbiguousReferenceScopesPassAuthorReservedAsksForEveryProjectReader(t *testing.T) {
	t.Parallel()
	checkAmbiguousReferenceAuthorScope(t, false)
}

func TestAmbiguousReferenceScopesMatchHiddenDocumentRemoval(t *testing.T) {
	t.Parallel()
	full, without := seedProjectAccess(t, true), seedProjectAccess(t, true)
	const readableDocument = "f9882300-0000-4000-8000-000000000001"
	const hiddenDocument = "f9882300-0000-4000-8000-000000000002"
	for _, world := range []struct {
		fixture projectAccessFixture
		hidden  bool
	}{{full, true}, {without, false}} {
		f := world.fixture
		seedExec(t, f.database, "the shared readable document", `
			insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1, 'OPEN', 'prefix-fallback', 'Prefix fallback', 'doc', '{"kind":"user","id":"alice"}')`, readableDocument)
		var anchor any
		if world.hidden {
			seedExec(t, f.database, "the hidden document", `
				insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1, 'VAULT', 'prefix-hidden', 'Prefix hidden', 'doc', '{"kind":"user","id":"alice"}')`, hiddenDocument)
			anchor = hiddenDocument
		}
		for nth := 1; nth <= 2; nth++ {
			seedExec(t, f.database, "a readable comment and its existing anchor", `
				insert into comments (id, artifact_id, author, body, anchor)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'A readable ambiguity source.',
					case when $3::text is null then null else jsonb_build_object('artifact_id', $3::text) end)`, chosenID("c9882300", nth), readableDocument, anchor)
		}
		var held bool
		if err := f.database.Pool.QueryRow(t.Context(), `select exists (select 1 from artifacts where id = $1)`, hiddenDocument).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != world.hidden {
			t.Fatalf("hidden document present=%t, want %t", held, world.hidden)
		}
	}
	const address = "dispatch://OPEN/artifact/prefix-fallback/comment/"
	for _, version := range []string{"v1", "v2"} {
		for _, trees := range []bool{false, true} {
			read := func(f projectAccessFixture, login string) *httptest.ResponseRecorder {
				return wantStatus(t, "paired ambiguous reference", ambiguousReferenceScopeRead(t, f.handler, version, address+"c9882300", login, trees), http.StatusConflict)
			}
			fullBob, withoutBob := read(full, "bob"), read(without, "bob")
			if !bytes.Equal(fullBob.Body.Bytes(), withoutBob.Body.Bytes()) {
				t.Errorf("%s trees=%t: hidden document changes bob's complete ambiguity body:\nfull: %s\nwithout: %s", version, trees, fullBob.Body.String(), withoutBob.Body.String())
			}
			if bytes.Equal(read(full, "alice").Body.Bytes(), read(without, "alice").Body.Bytes()) {
				t.Errorf("%s trees=%t: readable hidden document makes no difference to alice's complete ambiguity body", version, trees)
			}
		}
	}
	requireAmbiguousReferenceScope(t, full.handler, address, "c9882300", "comment", "bob", readableDocument)
	requireAmbiguousReferenceScope(t, without.handler, address, "c9882300", "comment", "bob", readableDocument)
	requireAmbiguousReferenceScope(t, full.handler, address, "c9882300", "comment", "alice", hiddenDocument)
	requireAmbiguousReferenceScope(t, without.handler, address, "c9882300", "comment", "alice", readableDocument)
}

func seedOmittedRowAmbiguity(t *testing.T, f projectAccessFixture, owner, hidden string, holdsHidden bool) {
	t.Helper()
	seedExec(t, f.database, "the readable owner document", `
		insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'OPEN', 'omitted-row-owner', 'Omitted row owner', 'doc', '{"kind":"user","id":"alice"}')`, owner)
	if holdsHidden {
		seedExec(t, f.database, "the anchored document of the private project", `
			insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1, 'VAULT', 'omitted-row-hidden', 'Omitted row hidden', 'doc', '{"kind":"user","id":"alice"}')`, hidden)
	}
	for nth := 1; nth <= 2; nth++ {
		seedExec(t, f.database, "a readable comment anchored to that document", `
			insert into comments (id, artifact_id, author, body, anchor)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'A readable ambiguity source.', jsonb_build_object('artifact_id', $3::text))`,
			chosenID("c9882400", nth), owner, hidden)
	}
}

func omittedRowAmbiguityState(t *testing.T, f projectAccessFixture, hidden string) (anchored int, anchors string, holdsHidden bool) {
	t.Helper()
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from comments where id in ($1::uuid, $2::uuid) and anchor->>'artifact_id' = $3),
		       (select jsonb_agg(anchor order by id)::text from comments where id in ($1::uuid, $2::uuid)),
		       exists (select 1 from artifacts where id = $3::uuid)`,
		chosenID("c9882400", 1), chosenID("c9882400", 2), hidden).Scan(&anchored, &anchors, &holdsHidden); err != nil {
		t.Fatal(err)
	}
	return anchored, anchors, holdsHidden
}

func TestAmbiguousReferenceScopesOmitOnlyTheHiddenDocumentRow(t *testing.T) {
	t.Parallel()
	full, without := seedProjectAccess(t, true), seedProjectAccess(t, true)
	const owner = "f9882400-0000-4000-8000-000000000001"
	const hidden = "f9882400-0000-4000-8000-000000000002"
	var fullAnchors string
	for _, world := range []struct {
		name        string
		fixture     projectAccessFixture
		holdsHidden bool
	}{{"the seeded world", full, true}, {"the world without the hidden row", without, false}} {
		seedOmittedRowAmbiguity(t, world.fixture, owner, hidden, world.holdsHidden)
		anchored, anchors, holdsHidden := omittedRowAmbiguityState(t, world.fixture, hidden)
		if anchored != 2 || holdsHidden != world.holdsHidden {
			t.Fatalf("%s holds %d comments anchored to %s and its row present=%t, want both comments anchored and present=%t",
				world.name, anchored, hidden, holdsHidden, world.holdsHidden)
		}
		if world.holdsHidden {
			fullAnchors = anchors
		} else if anchors != fullAnchors {
			t.Fatalf("the paired worlds changed readable comments' stored anchors: with the row %s, without it %s", fullAnchors, anchors)
		}
	}
	const address = "dispatch://OPEN/artifact/omitted-row-owner/comment/"
	for _, version := range []string{"v1", "v2"} {
		for _, trees := range []bool{false, true} {
			read := func(f projectAccessFixture, login string) *httptest.ResponseRecorder {
				return wantStatus(t, "ambiguous reference of the paired worlds",
					ambiguousReferenceScopeRead(t, f.handler, version, address+"c9882400", login, trees), http.StatusConflict)
			}
			fullBob, withoutBob := read(full, "bob"), read(without, "bob")
			if !bytes.Equal(fullBob.Body.Bytes(), withoutBob.Body.Bytes()) {
				t.Errorf("%s trees=%t: the hidden document's row alone changes bob's complete ambiguity body:\nwith the row: %s\nwithout it: %s",
					version, trees, fullBob.Body.String(), withoutBob.Body.String())
			}
		}
	}
	requireAmbiguousReferenceScope(t, full.handler, address, "c9882400", "comment", "alice", hidden)
}

func TestAnOrdinaryPrefixAmbiguityNamesNoProjectDeniedDocument(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	key := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	vaultKey := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	var document string
	if err := f.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'OPEN', 'ordinary-scope', 'Ordinary scope', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`, key).Scan(&document); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the document moved to VAULT", `update artifacts set issue_key = $2, project_key = 'VAULT' where id = $1`, document, vaultKey)
	for nth := 1; nth <= 2; nth++ {
		seedExec(t, f.database, "a readable comment anchored to the moved document", `
			insert into comments (id, issue_key, author, body, anchor)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'A readable ambiguity source.', jsonb_build_object('artifact_id', $3::text))`,
			chosenID("c9882500", nth), key, document)
	}
	for login, named := range map[string]string{"bob": "", "alice": document} {
		ordinary := wantStatus(t, "the comment route's ambiguous prefix as "+login,
			dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/comments/c9882500", nil, login), http.StatusConflict)
		candidates := decodeBody[ambiguousIDError](t, ordinary).Candidates
		if len(candidates) != 2 {
			t.Fatalf("the comment route answers %s %+v, want both readable comments", login, candidates)
		}
		want := model.TextScope{Named: true, Document: named}
		for _, candidate := range candidates {
			if candidate.QuestionDocument != want {
				t.Errorf("the comment route answers %s for %s scope %+v, want %+v", login, candidate.ID, candidate.QuestionDocument, want)
			}
		}
		requireAmbiguousReferenceScope(t, f.handler, "dispatch://"+key+"/comment/", "c9882500", "comment", login, named)
	}
}
