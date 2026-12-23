package api

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const privateNodePhrase = "wolfram tangerine"

type privateNodeFixture struct {
	handler                       http.Handler
	database                      *store.Store
	recorder                      *statementRecorder
	issue                         string
	specID                        string
	refKey                        string
	first, private, last          string
	comment                       string
	privateComment, publicComment string
	broker                        *ciphertokentest.StubBroker
}

func privateNodeAuthor() model.Actor { return model.Actor{Kind: "user", ID: "alice"} }
func privateNodeReader() model.Actor { return model.Actor{Kind: "user", ID: "bob"} }

const privateBlockID = "private"

const sharedCommentLength = len("01234567-89ab")

func (f privateNodeFixture) sharedCommentPrefix() string {
	return f.publicComment[:sharedCommentLength]
}

// TestNoReadAnswersANodeTheActingPersonMayNotSee: a node whose `visibility` is `author` is
// absent from every read a second person makes, and present in each of them for its author.
//
// The store's writer takes a node reserved for its author of no kind these reads answer - the
// kinds cybermonklabs/legion#3178 registers, none of which every read binds the predicate of
// (graphstore.ErrVisibilityNotAdmitted) - so the seed writes the rows such a write would store
// straight into the store (graphseedtest.SeedAuthorOnly): the rule under test is the read, not
// the write that asks for it.
//
// The bound of a node-level predicate: the keyword `document` arm of search ranks a document's
// whole body, and the private block's text is part of its document's body, so that document
// still matches a search for the phrase - for the second person as for the author. The node
// itself is absent from every read; what a document's own text says is the document's, and the
// document is public. The test asserts both halves of that where it meets them.
//
// Every read the second person makes is recorded, a route's statements as that route issued them
// through the traced store, and every one of them is held to binding the registry's predicate in
// its SQL (requirePredicatesInSQL).
//
// The reads above are made under a person's cookie. The author rule answers alike under each
// other credential that proves a person, a personal token and a session the secrets broker
// verified (requireEveryCredentialReadsAsItsPerson), and for the shared bearer, which proves
// none (requireOneAuthorRule).
func TestNoReadAnswersANodeTheActingPersonMayNotSee(t *testing.T) {
	t.Parallel()
	held := seedPrivateNode(t, true)
	absent := seedPrivateNode(t, false)

	reader, author := privateNodeReader(), privateNodeAuthor()
	pool := held.database.Pool
	var reads []recordedRead
	asReader := func(name, target string) *httptest.ResponseRecorder {
		t.Helper()
		response, statements := held.read(t, target, "bob")
		reads = append(reads, recordedRead{name: name, statements: statements})
		return response
	}
	recordReader := func(name string, read func(ctx context.Context)) {
		t.Helper()
		reads = append(reads, recordedRead{name: name, statements: held.recorded(t, read)})
	}
	document := "dispatch://" + held.refKey
	blockRef := refs.BlockRef(document, privateBlockID)

	linksQuery := "/api/v1/block-links?" + url.Values{"from": {document}, "to": {document}}.Encode()
	listed := asReader("the block links of the document", linksQuery)
	if listed.Code != http.StatusOK {
		t.Fatalf("list the document's block links: status=%d body=%s", listed.Code, listed.Body.String())
	}
	links := decodeBody[model.BlockLinks](t, listed).Links
	for _, link := range links {
		if link.From.ID == held.private || link.To.ID == held.private {
			t.Errorf("the block list answers the private node: %+v", link)
		}
	}
	if len(links) != 0 {
		t.Errorf("the second person reads %d block link, want none: both run through the private node", len(links))
	}
	if authored := dispatchRequest(t, held.handler, http.MethodGet, linksQuery, nil, "alice"); authored.Code != http.StatusOK {
		t.Fatalf("list the document's block links as its author: status=%d body=%s", authored.Code, authored.Body.String())
	} else if count := len(decodeBody[model.BlockLinks](t, authored).Links); count != 2 {
		t.Errorf("the author reads %d block link, want the two the chain holds", count)
	}

	searchTarget := "/api/v1/search?q=" + url.QueryEscape(privateNodePhrase)
	searches := map[string]displaymodel.SearchResponse{}
	for _, who := range []string{"bob", "alice"} {
		var response *httptest.ResponseRecorder
		if who == "bob" {
			response = asReader("search", searchTarget)
		} else {
			response = dispatchRequest(t, held.handler, http.MethodGet, searchTarget, nil, who)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", who, response.Code, response.Body.String())
		}
		found := decodeBody[displaymodel.SearchResponse](t, response)
		if found.Degraded != "" {
			t.Fatalf("search as %s answered degraded %q: the meaning body did not run", who, found.Degraded)
		}
		searches[who] = found
		if !slices.ContainsFunc(found.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "document" }) {
			t.Errorf("search as %s names no document, and the document's own body holds the phrase", who)
		}
	}
	for _, result := range searches["bob"].Results {
		if result.ID == held.private || result.ID == held.privateComment || namesPrivateBlock(result, held) {
			block := "none"
			if result.BlockID != nil {
				block = *result.BlockID
			}
			t.Errorf("search as the second person answers a private node: the %s hit %s names block %q and links %s",
				result.Kind, result.ID, block, result.Href)
		}
	}
	if !slices.ContainsFunc(searches["alice"].Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "document" && result.ID == held.specID && namesPrivateBlock(result, held)
	}) {
		t.Errorf("the author's search names no hit of the document at the private block: %+v", searches["alice"].Results)
	}
	if !slices.ContainsFunc(searches["alice"].Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "comment" && result.ID == held.privateComment
	}) {
		t.Errorf("the author's search does not answer her private comment: %+v", searches["alice"].Results)
	}
	if never := searchCount(t, absent, searchTarget, "bob"); searches["bob"].Total != never {
		t.Errorf("the second person's search counts %d matches, and %d where the private nodes were never written",
			searches["bob"].Total, never)
	}

	cut := databaseCut(t, held.database)
	fillTextVersionsPast(t, held.database, cut)
	pastTarget := withAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(privateNodePhrase), cut)
	past := map[string]*displaymodel.SearchResult{}
	for _, who := range []string{"bob", "alice"} {
		var response *httptest.ResponseRecorder
		if who == "bob" {
			response = asReader("search at the cut", pastTarget)
		} else {
			response = dispatchRequest(t, held.handler, http.MethodGet, pastTarget, nil, who)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("search at the cut as %s: status=%d body=%s", who, response.Code, response.Body.String())
		}
		found := decodeBody[displaymodel.SearchResponse](t, response)
		if found.Degraded != "" {
			t.Fatalf("search at the cut as %s answered degraded %q: the meaning body did not run", who, found.Degraded)
		}
		for index, result := range found.Results {
			if result.Kind == "document" && result.ID == held.specID {
				past[who] = &found.Results[index]
			}
			if who == "bob" && (result.ID == held.private || result.ID == held.privateComment || namesPrivateBlock(result, held)) {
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
		{"the public comment", "dispatch://" + held.issue + "/comment/" + held.comment, "from"},
	}
	for _, neighbour := range neighbours {
		for _, direction := range []string{"to", "from"} {
			target := "/api/v1/references?" + url.Values{direction: {neighbour.ref}}.Encode()
			response := asReader(direction+" "+neighbour.name, target)
			if response.Code != http.StatusOK {
				t.Fatalf("read %s of %s: status=%d body=%s", direction, neighbour.name, response.Code, response.Body.String())
			}
			for _, edge := range decodeBody[model.GraphReferences](t, response).Edges {
				if edge.Node.ID == held.private || (edge.Block != nil && edge.Block.ID == held.private) {
					t.Errorf("the %s edges of %s answer the private node", direction, neighbour.name)
				}
				if edge.Excerpt != nil && strings.Contains(edge.Excerpt.Text, privateNodePhrase) {
					t.Errorf("the %s edges of %s carry the private node's text in an excerpt", direction, neighbour.name)
				}
			}
			if direction != neighbour.authorFinds {
				continue
			}
			authored := dispatchRequest(t, held.handler, http.MethodGet, target, nil, "alice")
			if authored.Code != http.StatusOK {
				t.Fatalf("read %s of %s as the author: status=%d body=%s", direction, neighbour.name, authored.Code, authored.Body.String())
			}
			if !privateNodeAmong(decodeBody[model.GraphReferences](t, authored).Edges, held.private) {
				t.Errorf("the author's %s edges of %s do not answer the private node", direction, neighbour.name)
			}
		}
	}

	for _, kind := range []string{"artifact", "block", "comment"} {
		ids := map[string][]string{
			"artifact": {held.refKey},
			"block":    {held.first, held.last},
			"comment":  {held.comment},
		}[kind]
		var counted map[string]int
		recordReader("the "+kind+" backlink counts", func(ctx context.Context) {
			var err error
			if counted, err = refs.BacklinkCounts(ctx, pool, reader, kind, ids, nil); err != nil {
				t.Fatalf("count %s backlinks: %v", kind, err)
			}
		})
		never, err := refs.BacklinkCounts(t.Context(), absent.database.Pool, reader, kind, privateNodeIDs(absent, kind), nil)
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
	if authored, err := refs.BacklinkCounts(t.Context(), pool, author, "block", []string{held.last, held.private}, nil); err != nil {
		t.Fatalf("count block backlinks as the author: %v", err)
	} else if authored[held.last] == 0 || authored[held.private] == 0 {
		t.Errorf("the author counts %v, want a backlink of the last block from the private one and of the private one from the chain", authored)
	}
	var parts []refs.Edge
	recordReader("the walk down the document", func(ctx context.Context) {
		var err error
		if parts, err = refs.Edges(ctx, pool, reader, refs.Query{Direction: "in", Kind: "artifact", ID: held.refKey}); err != nil {
			t.Fatalf("walk down the document's part_of tuples: %v", err)
		}
	})
	for _, edge := range parts {
		if edge.Node.ID == held.private || (edge.Block != nil && edge.Block.ID == held.private) {
			t.Errorf("the walk down the document answers the private node: %+v", edge)
		}
	}
	if authored, err := refs.Edges(t.Context(), pool, author, refs.Query{Direction: "in", Kind: "artifact", ID: held.refKey}); err != nil {
		t.Fatalf("walk down the document's part_of tuples as its author: %v", err)
	} else if !privateNodeAmong(graphEdgesOf(authored), held.private) {
		t.Errorf("the author's walk down the document does not answer the private node")
	}

	var up []refs.Edge
	recordReader("the walk up from the public comment", func(ctx context.Context) {
		var err error
		if up, err = refs.Edges(ctx, pool, reader, refs.Query{Direction: "out", Kind: "comment", ID: held.comment}); err != nil {
			t.Fatalf("walk up from the public comment: %v", err)
		}
	})
	if privateNodeAmong(graphEdgesOf(up), held.private) {
		t.Errorf("the walk up from the public comment answers the private node")
	}
	if authored, err := refs.Edges(t.Context(), pool, author, refs.Query{Direction: "out", Kind: "comment", ID: held.comment}); err != nil {
		t.Fatalf("walk up from the public comment as the author: %v", err)
	} else if !privateNodeAmong(graphEdgesOf(authored), held.private) {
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
	seen := decodeBody[personNodes](t, page)
	if personNodeOn(seen, held.privateComment) {
		t.Errorf("the person page answers the private comment to the second person: %+v", seen.Rows)
	}
	if !personNodeOn(seen, held.publicComment) {
		t.Errorf("the person page answers the second person %+v, and not the author's public comment, so the read proves nothing", seen.Rows)
	}
	if never := decodeBody[personNodes](t, dispatchRequest(t, absent.handler, http.MethodGet, pageTarget, nil, "bob")); seen.Total != never.Total {
		t.Errorf("the second person's person page counts %d, and %d where the private nodes were never written", seen.Total, never.Total)
	}
	if own := dispatchRequest(t, held.handler, http.MethodGet, pageTarget, nil, "alice"); own.Code != http.StatusOK {
		t.Fatalf("read the author's own person page: status=%d body=%s", own.Code, own.Body.String())
	} else if mine := decodeBody[personNodes](t, own); !personNodeOn(mine, held.privateComment) || !personNodeOn(mine, held.publicComment) {
		t.Errorf("the author's own person page is %+v, want both her comments", mine.Rows)
	}

	nobodyComment := "4c6e7b00-0000-4000-8000-0000000000ff"
	for _, address := range []struct {
		name, private, nobody, privateID, nobodyID string
	}{
		{"the private block's address", blockRef, refs.BlockRef(document, "nosuchblock"), privateBlockID, "nosuchblock"},
		{"the private block's address at version 1", blockRef + "@v1", refs.BlockRef(document, "nosuchblock") + "@v1", privateBlockID, "nosuchblock"},
		{"the private comment's address", "dispatch://" + held.issue + "/comment/" + held.privateComment,
			"dispatch://" + held.issue + "/comment/" + nobodyComment, held.privateComment, nobodyComment},
	} {
		private := asReader(address.name, "/api/v1/references?to="+url.QueryEscape(address.private))
		nobody := dispatchReferences(t, held.handler, address.nobody, "bob")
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
		authored := dispatchReferences(t, held.handler, address.private, "alice")
		if authored.Code != http.StatusOK {
			t.Errorf("the author's read of %s: status=%d body=%s", address.name, authored.Code, authored.Body.String())
		}
	}
	if pinned := dispatchReferences(t, held.handler, blockRef+"@v1", "alice"); !strings.Contains(pinned.Body.String(), privateNodePhrase) {
		t.Errorf("the author's read of the private block at version 1 does not carry the text that version recorded: %s", pinned.Body.String())
	}

	commentRef := func(fixture privateNodeFixture, id string) string {
		return "dispatch://" + fixture.issue + "/comment/" + id
	}
	shared := commentRef(held, held.sharedCommentPrefix())
	privateOnly := commentRef(held, held.privateComment[:len("01234567-89ab-cdef-0123")])
	targetsQuery := referenceTargetsOf(blockRef, commentRef(held, held.privateComment), privateOnly, shared)
	batched := asReader("the batched read of the private nodes' references", targetsQuery)
	if batched.Code != http.StatusOK {
		t.Fatalf("read the private nodes' references in one batch: status=%d body=%s", batched.Code, batched.Body.String())
	}
	members := decodeBody[displaymodel.ReferenceTargets](t, batched).Targets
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
	alone := asReader("the batched read of the shared short id", referenceTargetsOf(shared))
	absentShared := commentRef(absent, absent.sharedCommentPrefix())
	never := dispatchRequest(t, absent.handler, http.MethodGet, referenceTargetsOf(absentShared), nil, "bob")
	if want := bytes.ReplaceAll(never.Body.Bytes(), []byte(absentShared), []byte(shared)); alone.Code != never.Code || !bytes.Equal(alone.Body.Bytes(), want) {
		t.Errorf("the batched read answers the second person the shared short id as %d\n%s\nand where the private nodes were never written as %d\n%s",
			alone.Code, alone.Body.Bytes(), never.Code, want)
	}
	authoredTargets := dispatchRequest(t, held.handler, http.MethodGet, targetsQuery, nil, "alice")
	if authoredTargets.Code != http.StatusOK {
		t.Fatalf("read the private nodes' references in one batch as their author: status=%d body=%s", authoredTargets.Code, authoredTargets.Body.String())
	}
	mine := decodeBody[displaymodel.ReferenceTargets](t, authoredTargets).Targets
	if len(mine) != 4 {
		t.Fatalf("the batched read answers the author %d member for 4 references: %+v", len(mine), mine)
	}
	privateRemark := "A private remark about " + privateNodePhrase + "."
	for index, want := range []string{"A passage about " + privateNodePhrase + ".", privateRemark, privateRemark} {
		if member := mine[index]; member.Gone || member.Name != want {
			t.Errorf("the batched read answers the author %s as %+v; want it named %q", member.Ref, member, want)
		}
	}
	if member := mine[3]; !member.Ambiguous || !member.Gone {
		t.Errorf("the batched read answers the author the short id %s, which both her comments carry, as %+v; want it ambiguous", member.Ref, member)
	}

	requirePredicatesInSQL(t, reads)
	present := searchKinds(0).statements()
	for name, statement := range map[string]string{
		"the keyword statement of the present": present.keyword,
		"the meaning statement of the present": present.meaningEvery,
		"the wide bm25 read":                   present.bm25Read[searchBM25Wide],
		"the narrow bm25 read":                 present.bm25Read[searchBM25Narrow],
	} {
		if !strings.Contains(statement, refs.VisibilityMarker) {
			t.Errorf("%s binds no predicate of the registry's", name)
		}
	}

	requireOneAuthorRule(t)
	requireEveryCredentialReadsAsItsPerson(t, held)
}

// TestAWritersShortIDResolvesOnlyAmongTheNodesTheWriterMaySee: a short id a comment writes
// resolves among the nodes its writer may see, and no other (refs.NewReader, R9, R19). The
// fixture's author keeps a comment to herself whose id starts as her public comment's does
// (sharedCommentPrefix), so that short id is one two comments carry. The second person, who may
// not see the private comment, writes a comment naming that short id: its stored reference is the
// public comment's whole id, with no ambiguity, and the short id is not left as the text wrote
// it, which would tell the second person that a comment they may not see carries it. The author
// may see both comments, so the same short id written by her is ambiguous, and her comment stores
// it as she wrote it.
func TestAWritersShortIDResolvesOnlyAmongTheNodesTheWriterMaySee(t *testing.T) {
	t.Parallel()
	fixture := seedPrivateNode(t, true)
	shared := fixture.sharedCommentPrefix()
	body := "See dispatch://" + fixture.issue + "/comment/" + shared + "."
	stored := func(login string) []string {
		t.Helper()
		comment := createThreadComment(t, fixture.handler, fixture.issue, map[string]any{"body": body}, login)
		rows, err := fixture.database.Pool.Query(context.Background(), `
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
	switch written := stored(privateNodeReader().ID); {
	case slices.Equal(written, []string{shared}):
		t.Errorf("the short id %s the second person wrote stays unresolved as ambiguous, want the public node %s", shared, fixture.publicComment)
	case !slices.Equal(written, []string{fixture.publicComment}):
		t.Errorf("the second person's comment naming the short id %s stores the comment references %v, want the public node %s alone",
			shared, written, fixture.publicComment)
	}
	if authored := stored(privateNodeAuthor().ID); !slices.Equal(authored, []string{shared}) {
		t.Errorf("the author's comment naming the short id %s stores the comment references %v, want the short id as she wrote it: she may see both comments that carry it",
			shared, authored)
	}
}

// TestAnAnswersShortIDResolvesAmongTheNodesTheAnswererMaySee: an ask's parts are texts of two
// writers, and each part's short ids resolve for the one who wrote it (R9): the question for the
// ask's author, the answer for its answerer, the maker its part records (ask_blocks.made_by). The
// fixture's author, who may see both her comments that carry the shared short id
// (sharedCommentPrefix), asks a question naming it, and the second person, who may not see the
// private one, answers naming it too. The answer part's stored link is the public comment's whole
// id, not the short id as the answer wrote it, which would tell the answerer that a comment they
// may not see carries it; the question part's stays the short id the author wrote, ambiguous to
// her.
func TestAnAnswersShortIDResolvesAmongTheNodesTheAnswererMaySee(t *testing.T) {
	t.Parallel()
	fixture := seedPrivateNode(t, true)
	shared := fixture.sharedCommentPrefix()
	reference := "dispatch://" + fixture.issue + "/comment/" + shared
	created := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/asks", map[string]any{
		"question": "Which remark is meant by " + reference + "?",
	}, privateNodeAuthor().ID)
	if created.Code != http.StatusCreated {
		t.Fatalf("the author's ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := decodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	answered := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"text": "The one at " + reference + ".",
	}, privateNodeReader().ID)
	if answered.Code != http.StatusOK {
		t.Fatalf("the second person's answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	rows, err := fixture.database.Pool.Query(context.Background(), `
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
		t.Errorf("the short id %s the answerer wrote stays unresolved as ambiguous, want the public node %s", shared, fixture.publicComment)
	case !slices.Equal(answer, []string{fixture.publicComment}):
		t.Errorf("the answer part naming the short id %s links the comments %v, want the public node %s alone", shared, answer, fixture.publicComment)
	}
	if question := linked[refs.AskQuestionPart]; !slices.Equal(question, []string{shared}) {
		t.Errorf("the question part naming the short id %s links the comments %v, want the short id as its author wrote it: she may see both comments that carry it",
			shared, question)
	}
}

type recordedRead struct {
	name       string
	statements []recordedStatement
}

var storeTableRead = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:graph_nodes|graph_tuples|graph_edges)\b`)

func requirePredicatesInSQL(t *testing.T, reads []recordedRead) {
	t.Helper()
	if len(reads) == 0 {
		t.Fatal("no read was recorded, so nothing was checked")
	}
	for _, read := range reads {
		if len(read.statements) == 0 {
			t.Errorf("%s issued no statement through the traced store, so nothing of it was read", read.name)
			continue
		}
		bound := 0
		for _, statement := range read.statements {
			markers := strings.Count(statement.SQL, refs.VisibilityMarker)
			if markers > 0 {
				bound++
			}
			if storeTableRead.MatchString(statement.SQL) && markers == 0 {
				t.Errorf("%s reads the store's tables in a statement that binds no predicate of the registry's:\n%s",
					read.name, statement.SQL)
			}
			rules := strings.Count(statement.SQL, ".visibility") - strings.Count(statement.SQL, refs.StoredNodeMarker) -
				strings.Count(statement.SQL, ".visibility as visibility")
			if strings.HasPrefix(strings.TrimSpace(statement.SQL), access.Marker) {
				rules = 0
			}
			if markers != rules {
				t.Errorf("%s states %d visibility rule and the registry rendered %d of them:\n%s",
					read.name, rules, markers, statement.SQL)
			}
		}
		if bound == 0 {
			t.Errorf("%s issued %d statement and none of them binds the registry's predicate", read.name, len(read.statements))
		}
	}
}

func (f privateNodeFixture) read(t *testing.T, target, login string) (*httptest.ResponseRecorder, []recordedStatement) {
	t.Helper()
	response := httptest.NewRecorder()
	statements := f.recorder.record(func() {
		ctx := context.WithValue(t.Context(), recordingKey{}, true)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", login)
		f.handler.ServeHTTP(response, request)
	})
	return response, statements
}

func (f privateNodeFixture) recorded(t *testing.T, read func(ctx context.Context)) []recordedStatement {
	t.Helper()
	return f.recorder.record(func() {
		read(context.WithValue(t.Context(), recordingKey{}, true))
	})
}

func searchCount(t *testing.T, fixture privateNodeFixture, target, login string) int {
	t.Helper()
	response := dispatchRequest(t, fixture.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("search as %s: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SearchResponse](t, response).Total
}

func namesPrivateBlock(result displaymodel.SearchResult, fixture privateNodeFixture) bool {
	return result.BlockID != nil && (*result.BlockID == privateBlockID || *result.BlockID == fixture.private)
}

func personNodeOn(page personNodes, id string) bool {
	return slices.ContainsFunc(page.Rows, func(row personNode) bool { return row.ID == id })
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
	visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(bearer))
	if !errors.Is(err, graphstoretest.ErrAuthorNamesNobody) {
		t.Fatalf("asking for an author-private node on the shared bearer = %q, %v; want the refusal", visibility, err)
	}
	for _, reason := range []string{"names nobody", "compare as one credential"} {
		if !strings.Contains(err.Error(), reason) {
			t.Errorf("the refusal does not say why: %q does not hold %q", err, reason)
		}
	}
	if written, err := graphstoretest.VisibilityFor("", graphstore.ProvesAuthor(bearer)); err != nil || written != graphstore.VisibilityProject {
		t.Errorf("a node written on the shared bearer = %q, %v; want %q", written, err, graphstore.VisibilityProject)
	}
}

func requireEveryCredentialReadsAsItsPerson(t *testing.T, fixture privateNodeFixture) {
	t.Helper()
	document := "dispatch://" + fixture.refKey
	nobodyComment := "4c6e7b00-0000-4000-8000-0000000000fe"
	addresses := []struct{ name, private, nobody, privateID, nobodyID string }{
		{"the private block's address", refs.BlockRef(document, privateBlockID), refs.BlockRef(document, "nosuchblock"), privateBlockID, "nosuchblock"},
		{"the private comment's address", "dispatch://" + fixture.issue + "/comment/" + fixture.privateComment,
			"dispatch://" + fixture.issue + "/comment/" + nobodyComment, fixture.privateComment, nobodyComment},
	}
	caller := newBrokerCaller(t)
	verified := func(person, session string) string {
		token := "a-token-proving-" + person + "s-session"
		answer := liveNamedToken(caller.jkt)
		answer.Person, answer.Session = person, session
		answer.Projects = []string{strings.SplitN(fixture.issue, "-", 2)[0]}
		fixture.broker.Says(token, answer)
		return token
	}
	type credential struct {
		name string
		read func(target string) *httptest.ResponseRecorder
	}
	underToken := func(name, token string) credential {
		return credential{name, func(target string) *httptest.ResponseRecorder {
			return bearerTokenRequest(t, fixture.handler, http.MethodGet, target, token, nil)
		}}
	}
	underSession := func(name, token string) credential {
		return credential{name, func(target string) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			fixture.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, target, token, nil))
			return response
		}}
	}
	for _, pair := range []struct{ author, reader credential }{
		{
			underToken("the author's personal token", personalTokenOwnedBy(t, fixture.database, privateNodeAuthor().ID, model.Scopes...)),
			underToken("the second person's personal token", personalTokenOwnedBy(t, fixture.database, privateNodeReader().ID, model.Scopes...)),
		},
		{
			underSession("a session the broker verified as the author's", verified(privateNodeAuthor().ID, "ses_a1b2c3d4e5f6")),
			underSession("a session the broker verified as the second person's", verified(privateNodeReader().ID, "ses_f6e5d4c3b2a1")),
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

func privateNodeIDs(fixture privateNodeFixture, kind string) []string {
	switch kind {
	case "artifact":
		return []string{fixture.refKey}
	case "block":
		return []string{fixture.first, fixture.last}
	default:
		return []string{fixture.comment}
	}
}

func privateNodePeer(held, absent privateNodeFixture, id string) string {
	switch id {
	case held.refKey:
		return absent.refKey
	case held.first:
		return absent.first
	case held.last:
		return absent.last
	case held.comment:
		return absent.comment
	}
	return id
}

func dispatchReferences(t *testing.T, handler http.Handler, reference, login string) *httptest.ResponseRecorder {
	t.Helper()
	return referencesAt(t, handler, "to", reference, login)
}

func seedPrivateNode(t *testing.T, private bool) privateNodeFixture {
	t.Helper()
	ctx := context.Background()
	embedder := &fakeEmbedder{vectors: map[string][]float32{privateNodePhrase: queryVector()}}
	recorder := &statementRecorder{}
	database := storetest.TracedStore(t, storetest.Open(t), recorder)
	rig := newBrokerTokenRigOn(t, testServerOptions{store: database, embedder: embedder})
	handler := rig.handler
	issue := createInteractionIssue(t, handler, "PRIV", "A private node in public company",
		"# Spec\n\nA passage about "+privateNodePhrase+".")
	fixture := privateNodeFixture{handler: handler, database: database, recorder: recorder, issue: issue.Key,
		specID: issue.PrimaryArtifactID, broker: rig.broker}
	if err := database.Pool.QueryRow(ctx,
		`select ref_key from artifacts where id = $1::uuid`, fixture.specID).Scan(&fixture.refKey); err != nil {
		t.Fatalf("read the spec's address: %v", err)
	}
	fixture.publicComment = createThreadComment(t, handler, fixture.issue,
		map[string]any{"body": "A remark its author wrote for everyone."}, "alice").ID
	node := func(blockID string) string { return fixture.refKey + "#" + blockID }
	fixture.first, fixture.private, fixture.last = node("first"), node(privateBlockID), node("last")
	blocks := []struct{ id, excerpt string }{{"first", "The first passage."}, {"last", "The last passage."}}
	if private {
		blocks = []struct{ id, excerpt string }{blocks[0], {privateBlockID, "A passage about " + privateNodePhrase + "."}, blocks[1]}
	}
	var markdown strings.Builder
	var windowed []model.ArtifactBlock
	for _, block := range blocks {
		seedExec(t, database, "a block of the spec", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', '', $4, 1, now())
		`, fixture.specID, block.id, node(block.id), block.excerpt)
		if markdown.Len() > 0 {
			markdown.WriteString("\n\n")
		}
		windowed = append(windowed, model.ArtifactBlock{
			ID: block.id, Type: "paragraph", From: markdown.Len(), To: markdown.Len() + len(block.excerpt),
		})
		markdown.WriteString(block.excerpt)
	}
	windows, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document's windows: %v", err)
	}
	defer windows.Rollback(ctx)
	if err := refs.WriteDocumentWindows(ctx, windows, fixture.specID, markdown.String()+"\n", windowed); err != nil {
		t.Fatalf("write the document's windows: %v", err)
	}
	if err := windows.Commit(ctx); err != nil {
		t.Fatalf("commit the document's windows: %v", err)
	}
	embedWindowsAs(t, database, embedder, "document_block", fixture.specID, angledVector(0.9, 2))
	processAllPending(t, database, embedder)
	if !private {
		return fixture
	}
	seedExec(t, database, "the private block's text at version 1", `
		insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, $2, 1, $3)
	`, fixture.specID, privateBlockID, "A passage about "+privateNodePhrase+".")
	for _, link := range []struct{ from, fromNode, to string }{
		{"first", fixture.first, fixture.private},
		{privateBlockID, fixture.private, fixture.last},
	} {
		seedExec(t, database, "a link of the chain", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($1::uuid, $2, $3, 'block', $4, 'mentions', 1)
		`, fixture.specID, link.from, link.fromNode, link.to)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, replies_to_block)
		values ($1, '{"kind":"user","id":"bob"}', 'A public answer.', $2)
		returning id::text
	`, fixture.issue, fixture.private).Scan(&fixture.comment); err != nil {
		t.Fatalf("seed the public comment: %v", err)
	}
	seedExec(t, database, "the comment's citation of the private block", `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('comment', $1, 'mentions', 'block', $2)
	`, fixture.comment, fixture.private)
	author := privateNodeAuthor()
	var drawn string
	if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&drawn); err != nil {
		t.Fatalf("draw the private comment's id: %v", err)
	}
	fixture.privateComment = fixture.sharedCommentPrefix() + drawn[sharedCommentLength:]
	at := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the private nodes' write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: "block", ID: fixture.private, Supertag: "block", State: graphstore.StateLive,
		MadeAt: at, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}, graphstore.Node{
		Kind: graphstore.KindComment, ID: fixture.privateComment, Supertag: graphstore.KindComment, State: graphstore.StateLive,
		MadeAt: at, MadeBy: author, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("write the private nodes: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, node_kind, node_address)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3, $4, $1)
	`, fixture.privateComment, fixture.issue, "A private remark about "+privateNodePhrase+".", graphstore.KindComment); err != nil {
		t.Fatalf("write the private comment's row: %v", err)
	}
	for _, written := range []struct{ kind, id string }{{"block", fixture.private}, {graphstore.KindComment, fixture.privateComment}} {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return graphstore.QueueAuthored(b, written.kind, written.id, author, at, graphstore.NoEvent)
		}); err != nil {
			t.Fatalf("record who wrote the private %s: %v", written.kind, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the private nodes' write: %v", err)
	}
	return fixture
}
