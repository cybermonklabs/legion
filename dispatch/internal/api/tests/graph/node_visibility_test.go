//go:build testhooks

package graph_test

import (
	"bytes"
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/graph"

	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

// TestNoReadAnswersANodeTheActingPersonMayNotSee reserves a block of a document and a comment for
// their author. No server stores such a comment, so it runs where the reads keep that kind's test.
func TestNoReadAnswersANodeTheActingPersonMayNotSee(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 3*time.Minute, graphstore.KindComment) {
		return
	}
	held := testserver.SeedPrivateNode(t, true)
	absent := testserver.SeedPrivateNode(t, false)

	pool := held.Database.Pool
	reader, author := apitest.RecordedReader(t, pool, apitest.PrivateNodeReader()), apitest.RecordedReader(t, pool, apitest.PrivateNodeAuthor())
	asReader := func(_, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, held.Handler, http.MethodGet, target, nil, "bob")
	}
	recordReader := func(_ string, read func(ctx context.Context)) {
		t.Helper()
		read(t.Context())
	}
	document := "dispatch://" + held.RefKey
	blockRef := refs.BlockRef(document, apitest.PrivateBlockID)

	linksQuery := "/api/v1/block-links?" + url.Values{"from": {document}, "to": {document}}.Encode()
	listed := asReader("the block links of the document", linksQuery)
	if listed.Code != http.StatusOK {
		t.Fatalf("list the document's block links: status=%d body=%s", listed.Code, listed.Body.String())
	}
	links := apitest.DecodeBody[model.BlockLinks](t, listed).Links
	for _, link := range links {
		if link.From.ID == held.Private || link.To.ID == held.Private {
			t.Errorf("the block list answers the private node: %+v", link)
		}
	}
	if len(links) != 0 {
		t.Errorf("the second person reads %d block link, want none: both run through the private node", len(links))
	}
	if authored := apitest.DispatchRequest(t, held.Handler, http.MethodGet, linksQuery, nil, "alice"); authored.Code != http.StatusOK {
		t.Fatalf("list the document's block links as its author: status=%d body=%s", authored.Code, authored.Body.String())
	} else if count := len(apitest.DecodeBody[model.BlockLinks](t, authored).Links); count != 2 {
		t.Errorf("the author reads %d block link, want the two the chain holds", count)
	}

	searchTarget := "/api/v1/search?q=" + url.QueryEscape(apitest.PrivateNodePhrase)
	searches := map[string]displaymodel.SearchResponse{}
	for _, who := range []string{"bob", "alice"} {
		var response *httptest.ResponseRecorder
		if who == "bob" {
			response = asReader("search", searchTarget)
		} else {
			response = apitest.DispatchRequest(t, held.Handler, http.MethodGet, searchTarget, nil, who)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", who, response.Code, response.Body.String())
		}
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if found.Degraded != "" {
			t.Fatalf("search as %s answered degraded %q: the meaning body did not run", who, found.Degraded)
		}
		searches[who] = found
		if !slices.ContainsFunc(found.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "document" }) {
			t.Errorf("search as %s names no document, and the document's own body holds the phrase", who)
		}
	}
	for _, result := range searches["bob"].Results {
		if result.ID == held.Private || result.ID == held.PrivateComment || namesPrivateBlock(result, held) {
			block := "none"
			if result.BlockID != nil {
				block = *result.BlockID
			}
			t.Errorf("search as the second person answers a private node: the %s hit %s names block %q and links %s",
				result.Kind, result.ID, block, result.Href)
		}
	}
	if !slices.ContainsFunc(searches["alice"].Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "document" && result.ID == held.SpecID && namesPrivateBlock(result, held)
	}) {
		t.Errorf("the author's search names no hit of the document at the private block: %+v", searches["alice"].Results)
	}
	if !slices.ContainsFunc(searches["alice"].Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "comment" && result.ID == held.PrivateComment
	}) {
		t.Errorf("the author's search does not answer her private comment: %+v", searches["alice"].Results)
	}
	if never := searchCount(t, absent, searchTarget, "bob"); searches["bob"].Total != never {
		t.Errorf("the second person's search counts %d matches, and %d where the private nodes were never written",
			searches["bob"].Total, never)
	}

	cut := apitest.DatabaseCut(t, held.Database)
	apitest.FillTextVersionsPast(t, held.Database, cut)
	pastTarget := testserver.WithAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(apitest.PrivateNodePhrase), cut)
	past := map[string]*displaymodel.SearchResult{}
	for _, who := range []string{"bob", "alice"} {
		var response *httptest.ResponseRecorder
		if who == "bob" {
			response = asReader("search at the cut", pastTarget)
		} else {
			response = apitest.DispatchRequest(t, held.Handler, http.MethodGet, pastTarget, nil, who)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search at the cut as %s: status=%d body=%s", who, response.Code, response.Body.String())
		}
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if found.Degraded != "" {
			t.Fatalf("search at the cut as %s answered degraded %q: the meaning body did not run", who, found.Degraded)
		}
		for index, result := range found.Results {
			if result.Kind == "document" && result.ID == held.SpecID {
				past[who] = &found.Results[index]
			}
			if who == "bob" && (result.ID == held.Private || result.ID == held.PrivateComment || namesPrivateBlock(result, held)) {
				t.Errorf("search at the cut as the second person answers a private node: the %s hit %s, block %q, links %s",
					result.Kind, result.ID, *cmp.Or(result.BlockID, new("none")), result.Href)
			}
		}
		if past[who] == nil {
			t.Fatalf("search at the cut as %s names no hit of the document, and the document's own body holds the phrase: %+v", who, found.Results)
		}
	}
	for _, who := range []string{"alice", "bob"} {
		if past[who].BlockID != nil {
			t.Errorf("search at the cut as %s names block %q of the document, want none for a historical keyword hit", who, *past[who].BlockID)
		}
	}

	neighbours := []struct {
		name, ref   string
		authorFinds string
	}{
		{"the first block", refs.BlockRef(document, "first"), "from"},
		{"the last block", refs.BlockRef(document, "last"), "to"},
		{"the public comment", "dispatch://" + held.Issue + "/comment/" + held.Comment, "from"},
	}
	for _, neighbour := range neighbours {
		for _, direction := range []string{"to", "from"} {
			target := "/api/v1/references?" + url.Values{direction: {neighbour.ref}}.Encode()
			response := asReader(direction+" "+neighbour.name, target)
			if response.Code != http.StatusOK {
				t.Fatalf("read %s of %s: status=%d body=%s", direction, neighbour.name, response.Code, response.Body.String())
			}
			for _, edge := range apitest.DecodeBody[model.GraphReferences](t, response).Edges {
				if edge.Node.ID == held.Private || (edge.Block != nil && edge.Block.ID == held.Private) {
					t.Errorf("the %s edges of %s answer the private node", direction, neighbour.name)
				}
				if edge.Excerpt != nil && strings.Contains(edge.Excerpt.Text, apitest.PrivateNodePhrase) {
					t.Errorf("the %s edges of %s carry the private node's text in an excerpt", direction, neighbour.name)
				}
			}
			if direction != neighbour.authorFinds {
				continue
			}
			authored := apitest.DispatchRequest(t, held.Handler, http.MethodGet, target, nil, "alice")
			if authored.Code != http.StatusOK {
				t.Fatalf("read %s of %s as the author: status=%d body=%s", direction, neighbour.name, authored.Code, authored.Body.String())
			}
			if !privateNodeAmong(apitest.DecodeBody[model.GraphReferences](t, authored).Edges, held.Private) {
				t.Errorf("the author's %s edges of %s do not answer the private node", direction, neighbour.name)
			}
		}
	}

	for _, kind := range []string{"artifact", "block", "comment"} {
		ids := map[string][]string{
			"artifact": {held.RefKey},
			"block":    {held.First, held.Last},
			"comment":  {held.Comment},
		}[kind]
		var counted map[string]int
		recordReader("the "+kind+" backlink counts", func(ctx context.Context) {
			var err error
			if counted, err = refs.BacklinkCounts(ctx, pool, reader, kind, ids, nil); err != nil {
				t.Fatalf("count %s backlinks: %v", kind, err)
			}
		})
		never, err := refs.BacklinkCounts(t.Context(), absent.Database.Pool, reader, kind, privateNodeIDs(absent, kind), nil)
		if err != nil {
			t.Fatalf("count %s backlinks where the node was never written: %v", kind, err)
		}
		if len(counted) != len(never) {
			t.Errorf("the second person's %s counts are %v, and %v where the private node was never written",
				kind, counted, never)
			continue
		}
		for id, count := range counted {
			if want := never[privateNodePeer(held, absent, id)]; count != want {
				t.Errorf("the second person counts %d backlink of %s %s, and %d where the private node was never written",
					count, kind, id, want)
			}
		}
	}
	if authored, err := refs.BacklinkCounts(t.Context(), pool, author, "block", []string{held.Last, held.Private}, nil); err != nil {
		t.Fatalf("count block backlinks as the author: %v", err)
	} else if authored[held.Last] == 0 || authored[held.Private] == 0 {
		t.Errorf("the author counts %v, want a backlink of the last block from the private one and of the private one from the chain", authored)
	}
	var parts []refs.Edge
	recordReader("the walk down the document", func(ctx context.Context) {
		var err error
		if parts, err = refs.Edges(ctx, pool, reader, refs.Query{Direction: "in", Kind: "artifact", ID: held.RefKey}); err != nil {
			t.Fatalf("walk down the document's part_of tuples: %v", err)
		}
	})
	for _, edge := range parts {
		if edge.Node.ID == held.Private || (edge.Block != nil && edge.Block.ID == held.Private) {
			t.Errorf("the walk down the document answers the private node: %+v", edge)
		}
	}
	if authored, err := refs.Edges(t.Context(), pool, author, refs.Query{Direction: "in", Kind: "artifact", ID: held.RefKey}); err != nil {
		t.Fatalf("walk down the document's part_of tuples as its author: %v", err)
	} else if !privateNodeAmong(apitest.GraphEdgesOf(authored), held.Private) {
		t.Errorf("the author's walk down the document does not answer the private node")
	}

	var up []refs.Edge
	recordReader("the walk up from the public comment", func(ctx context.Context) {
		var err error
		if up, err = refs.Edges(ctx, pool, reader, refs.Query{Direction: "out", Kind: "comment", ID: held.Comment}); err != nil {
			t.Fatalf("walk up from the public comment: %v", err)
		}
	})
	if privateNodeAmong(apitest.GraphEdgesOf(up), held.Private) {
		t.Errorf("the walk up from the public comment answers the private node")
	}
	if authored, err := refs.Edges(t.Context(), pool, author, refs.Query{Direction: "out", Kind: "comment", ID: held.Comment}); err != nil {
		t.Fatalf("walk up from the public comment as the author: %v", err)
	} else if !privateNodeAmong(apitest.GraphEdgesOf(authored), held.Private) {
		t.Errorf("the author's walk up from the public comment does not answer the private node")
	}

	recordReader("the author's person node", func(ctx context.Context) {
		if _, found, err := refs.Node(ctx, pool, reader, graphstore.KindPerson, "alice", true); err != nil {
			t.Fatalf("read the person node: %v", err)
		} else if !found {
			t.Fatalf("the store holds no person node for the author, so the page read proves nothing")
		}
	})
	const pageTarget = "/api/v1/people/alice/nodes"
	page := asReader("the author's person page", pageTarget)
	if page.Code != http.StatusOK {
		t.Fatalf("read the author's person page as the second person: status=%d body=%s", page.Code, page.Body.String())
	}
	seen := apitest.DecodeBody[graph.PersonNodesForTest](t, page)
	if testserver.PersonNodeOn(seen, held.PrivateComment) {
		t.Errorf("the person page answers the private comment to the second person: %+v", seen.Rows)
	}
	if !testserver.PersonNodeOn(seen, held.PublicComment) {
		t.Errorf("the person page answers the second person %+v, and not the author's public comment, so the read proves nothing", seen.Rows)
	}
	if never := apitest.DecodeBody[graph.PersonNodesForTest](t, apitest.DispatchRequest(t, absent.Handler, http.MethodGet, pageTarget, nil, "bob")); seen.Total != never.Total {
		t.Errorf("the second person's person page counts %d, and %d where the private nodes were never written", seen.Total, never.Total)
	}
	if own := apitest.DispatchRequest(t, held.Handler, http.MethodGet, pageTarget, nil, "alice"); own.Code != http.StatusOK {
		t.Fatalf("read the author's own person page: status=%d body=%s", own.Code, own.Body.String())
	} else if mine := apitest.DecodeBody[graph.PersonNodesForTest](t, own); !testserver.PersonNodeOn(mine, held.PrivateComment) || !testserver.PersonNodeOn(mine, held.PublicComment) {
		t.Errorf("the author's own person page is %+v, want both her comments", mine.Rows)
	}

	nobodyComment := "4c6e7b00-0000-4000-8000-0000000000ff"
	for _, address := range []struct {
		name, private, nobody, privateID, nobodyID string
	}{
		{"the private block's address", blockRef, refs.BlockRef(document, "nosuchblock"), apitest.PrivateBlockID, "nosuchblock"},
		{"the private block's address at version 1", blockRef + "@v1", refs.BlockRef(document, "nosuchblock") + "@v1", apitest.PrivateBlockID, "nosuchblock"},
		{"the private comment's address", "dispatch://" + held.Issue + "/comment/" + held.PrivateComment,
			"dispatch://" + held.Issue + "/comment/" + nobodyComment, held.PrivateComment, nobodyComment},
	} {
		private := asReader(address.name, "/api/v1/references?to="+url.QueryEscape(address.private))
		nobody := apitest.DispatchReferences(t, held.Handler, address.nobody, "bob")
		if private.Code != nobody.Code {
			t.Errorf("%s answers %d and an address nobody holds answers %d", address.name, private.Code, nobody.Code)
		}
		if nobody.Code < 400 {
			t.Errorf("an address nobody holds answers %d for %s, so the comparison proves nothing", nobody.Code, address.name)
		}
		want := bytes.ReplaceAll(nobody.Body.Bytes(), []byte(address.nobodyID), []byte(address.privateID))
		if !bytes.Equal(private.Body.Bytes(), want) {
			t.Errorf("%s answers\n%s\nand an address nobody holds answers\n%s", address.name, private.Body.Bytes(), want)
		}
		authored := apitest.DispatchReferences(t, held.Handler, address.private, "alice")
		if authored.Code != http.StatusOK {
			t.Errorf("the author's read of %s: status=%d body=%s", address.name, authored.Code, authored.Body.String())
		}
	}
	if pinned := apitest.DispatchReferences(t, held.Handler, blockRef+"@v1", "alice"); !strings.Contains(pinned.Body.String(), apitest.PrivateNodePhrase) {
		t.Errorf("the author's read of the private block at version 1 does not carry the text that version recorded: %s", pinned.Body.String())
	}

	commentRef := func(fixture apitest.PrivateNodeFixture, id string) string {
		return "dispatch://" + fixture.Issue + "/comment/" + id
	}
	shared := commentRef(held, held.SharedCommentPrefix())
	privateOnly := commentRef(held, held.PrivateComment[:len("01234567-89ab-cdef-0123")])
	targetsQuery := apitest.ReferenceTargetsOf(blockRef, commentRef(held, held.PrivateComment), privateOnly, shared)
	batched := asReader("the batched read of the private nodes' references", targetsQuery)
	if batched.Code != http.StatusOK {
		t.Fatalf("read the private nodes' references in one batch: status=%d body=%s", batched.Code, batched.Body.String())
	}
	members := apitest.DecodeBody[displaymodel.ReferenceTargets](t, batched).Targets
	if len(members) != 4 {
		t.Fatalf("the batched read answers %d member for 4 references: %+v", len(members), members)
	}
	for _, member := range members[:3] {
		if !member.Gone || member.Name != "" || member.Ambiguous {
			t.Errorf("the batched read answers the second person %s as %+v; want it gone with no name, as a reference nothing addresses", member.Ref, member)
		}
	}
	if public := members[3]; public.Ambiguous {
		t.Errorf("the batched read answers the second person the short id %s, which the private comment shares with the public one, as ambiguous: the flag tells them a node they may not see carries it", public.Ref)
	} else if public.Gone || public.Name != "A remark its author wrote for everyone." {
		t.Errorf("the batched read answers the second person the short id %s as %+v; want the public comment's name alone", public.Ref, public)
	}
	alone := asReader("the batched read of the shared short id", apitest.ReferenceTargetsOf(shared))
	absentShared := commentRef(absent, absent.SharedCommentPrefix())
	never := apitest.DispatchRequest(t, absent.Handler, http.MethodGet, apitest.ReferenceTargetsOf(absentShared), nil, "bob")
	if want := bytes.ReplaceAll(never.Body.Bytes(), []byte(absentShared), []byte(shared)); alone.Code != never.Code || !bytes.Equal(alone.Body.Bytes(), want) {
		t.Errorf("the batched read answers the second person the shared short id as %d\n%s\nand where the private nodes were never written as %d\n%s",
			alone.Code, alone.Body.Bytes(), never.Code, want)
	}
	authoredTargets := apitest.DispatchRequest(t, held.Handler, http.MethodGet, targetsQuery, nil, "alice")
	if authoredTargets.Code != http.StatusOK {
		t.Fatalf("read the private nodes' references in one batch as their author: status=%d body=%s", authoredTargets.Code, authoredTargets.Body.String())
	}
	mine := apitest.DecodeBody[displaymodel.ReferenceTargets](t, authoredTargets).Targets
	if len(mine) != 4 {
		t.Fatalf("the batched read answers the author %d member for 4 references: %+v", len(mine), mine)
	}
	privateRemark := "A private remark about " + apitest.PrivateNodePhrase + "."
	for index, want := range []string{"A passage about " + apitest.PrivateNodePhrase + ".", privateRemark, privateRemark} {
		if member := mine[index]; member.Gone || member.Name != want {
			t.Errorf("the batched read answers the author %s as %+v; want it named %q", member.Ref, member, want)
		}
	}
	if member := mine[3]; !member.Ambiguous || !member.Gone {
		t.Errorf("the batched read answers the author the short id %s, which both her comments carry, as %+v; want it ambiguous", member.Ref, member)
	}

	requireOneAuthorRule(t)
	requireEveryCredentialReadsAsItsPerson(t, held)
}

func TestAWritersShortIDResolvesOnlyAmongTheNodesTheWriterMaySee(t *testing.T) {
	t.Parallel()
	fixture := testserver.SeedPrivateNode(t, true)
	shared := fixture.SharedCommentPrefix()
	body := "See dispatch://" + fixture.Issue + "/comment/" + shared + "."
	stored := func(login string) []string {
		t.Helper()
		comment := apitest.CreateThreadComment(t, fixture.Handler, fixture.Issue, map[string]any{"body": body}, login)
		rows, err := fixture.Database.Pool.Query(context.Background(), `
			select to_id from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'comment' order by to_id
		`, comment.ID)
		if err != nil {
			t.Fatalf("read the references of %s's comment: %v", login, err)
		}
		cited, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the references of %s's comment: %v", login, err)
		}
		return cited
	}
	switch written := stored(apitest.PrivateNodeReader().ID); {
	case slices.Equal(written, []string{shared}):
		t.Errorf("the short id %s the second person wrote stays unresolved as ambiguous, want the public node %s", shared, fixture.PublicComment)
	case !slices.Equal(written, []string{fixture.PublicComment}):
		t.Errorf("the second person's comment naming the short id %s stores the comment references %v, want the public node %s alone",
			shared, written, fixture.PublicComment)
	}
	if authored := stored(apitest.PrivateNodeAuthor().ID); !slices.Equal(authored, []string{shared}) {
		t.Errorf("the author's comment naming the short id %s stores the comment references %v, want the short id as she wrote it: she may see both comments that carry it",
			shared, authored)
	}
}

func TestAnAnswersShortIDResolvesAmongTheNodesTheAnswererMaySee(t *testing.T) {
	t.Parallel()
	fixture := testserver.SeedPrivateNode(t, true)
	shared := fixture.SharedCommentPrefix()
	reference := "dispatch://" + fixture.Issue + "/comment/" + shared
	created := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost, "/api/v1/issues/"+fixture.Issue+"/asks", map[string]any{
		"question": "Which remark is meant by " + reference + "?",
	}, apitest.PrivateNodeAuthor().ID)
	if created.Code != http.StatusCreated {
		t.Fatalf("the author's ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	answered := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"text": "The one at " + reference + ".",
	}, apitest.PrivateNodeReader().ID)
	if answered.Code != http.StatusOK {
		t.Fatalf("the second person's answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	rows, err := fixture.Database.Pool.Query(context.Background(), `
		select b.type, r.to_id
		from ask_block_refs r
		join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
		where r.ask_id = $1::uuid and r.to_kind = 'comment' and b.position is not null
		order by b.type, r.to_id
	`, askID)
	if err != nil {
		t.Fatalf("read the links of the ask's parts: %v", err)
	}
	linked := map[string][]string{}
	for rows.Next() {
		var part, to string
		if err := rows.Scan(&part, &to); err != nil {
			rows.Close()
			t.Fatalf("scan a link of the ask's parts: %v", err)
		}
		linked[part] = append(linked[part], to)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the links of the ask's parts: %v", err)
	}
	switch answer := linked[refs.AskAnswerPart]; {
	case slices.Equal(answer, []string{shared}):
		t.Errorf("the short id %s the answerer wrote stays unresolved as ambiguous, want the public node %s", shared, fixture.PublicComment)
	case !slices.Equal(answer, []string{fixture.PublicComment}):
		t.Errorf("the answer part naming the short id %s links the comments %v, want the public node %s alone", shared, answer, fixture.PublicComment)
	}
	if question := linked[refs.AskQuestionPart]; !slices.Equal(question, []string{shared}) {
		t.Errorf("the question part naming the short id %s links the comments %v, want the short id as its author wrote it: she may see both comments that carry it",
			shared, question)
	}
}

func searchCount(t *testing.T, fixture apitest.PrivateNodeFixture, target, login string) int {
	t.Helper()
	response := apitest.DispatchRequest(t, fixture.Handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("search as %s: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.SearchResponse](t, response).Total
}

func namesPrivateBlock(result displaymodel.SearchResult, fixture apitest.PrivateNodeFixture) bool {
	return result.BlockID != nil && (*result.BlockID == apitest.PrivateBlockID || *result.BlockID == fixture.Private)
}

func requireOneAuthorRule(t *testing.T) {
	t.Helper()
	bearer := model.Actor{}
	if graphstore.ProvesAuthor(bearer) {
		t.Error("the deployment's shared agent bearer proves an author")
	}
	if !bearer.SameCredential(model.Actor{}) {
		t.Error("two holders of the shared bearer are two credentials, and the refusal below has no reason")
	}
	if refs.VisibilityArg(bearer) != nil {
		t.Error("a credential that proves no author binds a name an author-private read could match")
	}
}

func requireEveryCredentialReadsAsItsPerson(t *testing.T, fixture apitest.PrivateNodeFixture) {
	t.Helper()
	document := "dispatch://" + fixture.RefKey
	nobodyComment := "4c6e7b00-0000-4000-8000-0000000000fe"
	addresses := []struct{ name, private, nobody, privateID, nobodyID string }{
		{"the private block's address", refs.BlockRef(document, apitest.PrivateBlockID), refs.BlockRef(document, "nosuchblock"), apitest.PrivateBlockID, "nosuchblock"},
		{"the private comment's address", "dispatch://" + fixture.Issue + "/comment/" + fixture.PrivateComment,
			"dispatch://" + fixture.Issue + "/comment/" + nobodyComment, fixture.PrivateComment, nobodyComment},
	}
	caller := testserver.NewBrokerCaller(t)
	verified := func(person, session string) string {
		token := "a-token-proving-" + person + "s-session"
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Person, answer.Session = person, session
		answer.Projects = []string{strings.SplitN(fixture.Issue, "-", 2)[0]}
		fixture.Broker.Says(token, answer)
		return token
	}
	type credential struct {
		name string
		read func(target string) *httptest.ResponseRecorder
	}
	underToken := func(name, token string) credential {
		return credential{name, func(target string) *httptest.ResponseRecorder {
			return apitest.BearerTokenRequest(t, fixture.Handler, http.MethodGet, target, token, nil)
		}}
	}
	underSession := func(name, token string) credential {
		return credential{name, func(target string) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			fixture.Handler.ServeHTTP(response, caller.Presenting(t, http.MethodGet, target, token, nil))
			return response
		}}
	}
	for _, pair := range []struct{ author, reader credential }{
		{
			underToken("the author's personal token", testserver.PersonalTokenOwnedBy(t, fixture.Database, apitest.PrivateNodeAuthor().ID, model.Scopes...)),
			underToken("the second person's personal token", testserver.PersonalTokenOwnedBy(t, fixture.Database, apitest.PrivateNodeReader().ID, model.Scopes...)),
		},
		{
			underSession("a session the broker verified as the author's", verified(apitest.PrivateNodeAuthor().ID, "ses_a1b2c3d4e5f6")),
			underSession("a session the broker verified as the second person's", verified(apitest.PrivateNodeReader().ID, "ses_f6e5d4c3b2a1")),
		},
	} {
		for _, address := range addresses {
			target := "/api/v1/references?to=" + url.QueryEscape(address.private)
			if authored := pair.author.read(target); authored.Code != http.StatusOK {
				t.Errorf("%s reads %s: status=%d body=%s, want the node", pair.author.name, address.name, authored.Code, authored.Body.String())
			} else if !strings.Contains(authored.Body.String(), address.privateID) {
				t.Errorf("%s reads %s and its answer does not name it: %s", pair.author.name, address.name, authored.Body.String())
			}
			private := pair.reader.read(target)
			nobody := pair.reader.read("/api/v1/references?to=" + url.QueryEscape(address.nobody))
			if nobody.Code < 400 {
				t.Errorf("an address nobody holds answers %s %d for %s, so the comparison proves nothing", pair.reader.name, nobody.Code, address.name)
			}
			want := bytes.ReplaceAll(nobody.Body.Bytes(), []byte(address.nobodyID), []byte(address.privateID))
			if private.Code != nobody.Code || !bytes.Equal(private.Body.Bytes(), want) {
				t.Errorf("%s reads %s as %d\n%s\nand an address nobody holds as %d\n%s",
					pair.reader.name, address.name, private.Code, private.Body.Bytes(), nobody.Code, want)
			}
		}
		t.Logf("%s reads the private nodes and %s reads each as an address nobody holds", pair.author.name, pair.reader.name)
	}
}

func privateNodeAmong(edges []model.GraphEdge, node string) bool {
	for _, edge := range edges {
		if edge.Node.ID == node || (edge.Block != nil && edge.Block.ID == node) {
			return true
		}
	}
	return false
}

func privateNodeIDs(fixture apitest.PrivateNodeFixture, kind string) []string {
	switch kind {
	case "artifact":
		return []string{fixture.RefKey}
	case "block":
		return []string{fixture.First, fixture.Last}
	default:
		return []string{fixture.Comment}
	}
}

func privateNodePeer(held, absent apitest.PrivateNodeFixture, id string) string {
	switch id {
	case held.RefKey:
		return absent.RefKey
	case held.First:
		return absent.First
	case held.Last:
		return absent.Last
	case held.Comment:
		return absent.Comment
	}
	return id
}
