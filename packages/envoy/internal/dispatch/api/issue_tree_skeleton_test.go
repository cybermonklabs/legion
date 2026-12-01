package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// commentPageRead is what the comment page test reads of a tree read with no view: its nodes and
// their parents, its cursor, and its comments_before, absent, null or a position.
type commentPageRead struct {
	Nodes []struct {
		Kind     string     `json:"kind"`
		ID       string     `json:"id"`
		Supertag string     `json:"supertag"`
		MadeAt   *time.Time `json:"made_at"`
		Parent   *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"parent"`
	} `json:"nodes"`
	Cursor         *string         `json:"cursor"`
	CommentsBefore json.RawMessage `json:"comments_before"`
}

// comments is the ids of the read's comment nodes.
func (read commentPageRead) comments() []string {
	var ids []string
	for _, node := range read.Nodes {
		if node.Kind == graphstore.KindComment {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

// position is the read's comments_before, "" where it is null.
func (read commentPageRead) position(t *testing.T, page string) string {
	t.Helper()
	var position *string
	if err := json.Unmarshal(read.CommentsBefore, &position); err != nil || len(read.CommentsBefore) == 0 {
		t.Fatalf("%s answers comments_before %q, want a position or null: %v", page, read.CommentsBefore, err)
	}
	if position == nil {
		return ""
	}
	return *position
}

// readCommentPage reads the tree of key with no view as alice, from the position before where it
// is not "", and fails unless it answers 200.
func readCommentPage(t *testing.T, handler http.Handler, key, before string) commentPageRead {
	t.Helper()
	target := "/api/v1/issues/" + key + "/tree"
	if before != "" {
		target += "?comments_before=" + url.QueryEscape(before)
	}
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return decodeBody[commentPageRead](t, response)
}

// requireCommentsBeforeRefused fails unless the tree read of target answers 400 INVALID_QUERY naming
// comments_before and the field it reads.
func requireCommentsBeforeRefused(t *testing.T, handler http.Handler, key, query, what string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/tree?"+query, nil, "alice")
	if response.Code == http.StatusOK && what == "past the end" {
		t.Errorf("comments_before past the end of %s answered 200, not 400", key)
		return
	}
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" ||
		!strings.Contains(refusal.Error, "comments_before") || !strings.Contains(refusal.Error, refs.CommentPositionShape) {
		t.Errorf("comments_before %s on %s (%s) answered status=%d body=%.600s, want 400 INVALID_QUERY naming comments_before and %s",
			what, key, query, response.Code, response.Body.String(), refs.CommentPositionShape)
	}
}

// seedTupleWithHead writes tuple straight into the store and the head row of its from-node, in
// one transaction, as a test seeds a fact no route of this build writes.
func seedTupleWithHead(t *testing.T, database *store.Store, tuple graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{tuple}); err != nil {
			return err
		}
		return graphstore.WriteHeads(ctx, tx, []graphstore.NodeKey{{Kind: tuple.FromKind, ID: tuple.FromID}})
	}); err != nil {
		t.Fatalf("write the %s of %s:%s to %s:%s with the head row of its from-node: %v", tuple.Kind, tuple.FromKind, tuple.FromID, tuple.ToKind, tuple.ToID, err)
	}
}

// The read with no view pages an issue's comments, newest first (R8): a person's issue with a spec
// of one requirement, one ask and 450 comments, the last a reply to the first, reads as three
// pages of 200, 200 and 50 comments, each the comments by made_at and then id just older than the
// page before it, which the comments_before of the page before names as `<made_at>,<id>`; the last
// answers comments_before null. The 200th and the 201st newest comments are made at one made_at,
// which the test gives them by SQL, so page 1 holds the one of the greater id and page 2 the other.
// Only the first holds the requirement and the ask; each later page holds its comments alone, no
// block of one, and read with display trees each with its text and its text_tree. The three pages
// hold each comment the comment list reads once, and the reply on the first page names the first
// comment, on the third, as its parent. A position past the end, a position of another shape and
// a position the first page answered beside the cursor of a page read with no comments_before,
// which read alone answers 200, are each 400 INVALID_QUERY, naming comments_before and its field,
// and the route's description names both. A comments_before page that passes 2,000,000 bytes is
// cut and read on through its cursor: a second issue of 205 comments, whose 3rd and 4th oldest
// each hold a body near 1,048,576 bytes, the bound of a comment write, reads its 200 newest first,
// and the page of the comments_before that read answers holds its 5 older comments, more than
// 2,000,000 bytes with the two large ones, so it answers a cursor. That cursor, sent back beside
// the same comments_before until it is null, reads the rest: each page holds at most 2,000,000
// bytes and answers the first page's comments_before, and the pages together hold those 5 comments
// once each, by made_at and then by id. The cursor of that page beside another comments_before of
// the issue, and with none, is 400 INVALID_QUERY naming comments_before and its field.
// Beside the spec view comments_before pages the comments that view carries: alice writes two
// comments on r1's text, the first page of the spec view answers both, and the spec view read from
// the position of the newer answers the older alone, under r1, and comments_before null.
func TestTheTreeReadPagesTheCommentsNewestFirst(t *testing.T) {
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "CORE")
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, created(t, "the issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "An issue of many comments",
		"spec": ":::requirement{#r1}\nThe tree read pages the comments of an issue.\n:::\n",
	}, "alice"))).Key
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, created(t, "the ask", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks",
		map[string]any{"question": "Which page comes first?"}, "alice"))).ID
	var first string
	for index := range 450 {
		body := map[string]any{"body": fmt.Sprintf("Comment %d of the issue.", index+1)}
		if index == 449 {
			body["reply_to"] = first
		}
		id := decodeBody[struct {
			ID string `json:"id"`
		}](t, created(t, fmt.Sprintf("comment %d", index+1), dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", body, "alice"))).ID
		if index == 0 {
			first = id
		}
	}
	indexOwedDocuments(t, database, deps)

	type listedComment struct {
		ID        string    `json:"id"`
		CreatedAt time.Time `json:"created_at"`
	}
	// listComments is the comment list of the issue, newest first by made_at and then id.
	listComments := func() []listedComment {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
		succeeded(t, "list the comments", response)
		listed := decodeBody[[]listedComment](t, response)
		if len(listed) != 450 {
			t.Fatalf("the comment list of %s holds %d comments, want 450", key, len(listed))
		}
		slices.SortFunc(listed, func(left, right listedComment) int {
			return cmp.Or(right.CreatedAt.Compare(left.CreatedAt), strings.Compare(right.ID, left.ID))
		})
		return listed
	}
	listed := listComments()
	// Comments made at one made_at stand by their ids alone, the greater first. No two of the
	// test's requests write one made_at, so the test gives the 200th newest comment the made_at of
	// the 201st, on its row and on its node, by SQL: the two then stand across the boundary of page 1
	// and page 2 by their ids.
	ctx := context.Background()
	for _, statement := range []string{
		`update comments set created_at = (select created_at from comments where id = $2::uuid) where id = $1::uuid`,
		`update graph_nodes set made_at = (select created_at from comments where id = $2::uuid) where kind = 'comment' and id = $1`,
	} {
		if written, err := database.Pool.Exec(ctx, statement, listed[199].ID, listed[200].ID); err != nil || written.RowsAffected() != 1 {
			t.Fatalf("give comment %s the made_at of comment %s (%s): %d rows, %v", listed[199].ID, listed[200].ID, statement, written.RowsAffected(), err)
		}
	}
	listed = listComments()
	tied := [2]string{listed[199].ID, listed[200].ID}
	if !listed[199].CreatedAt.Equal(listed[200].CreatedAt) {
		t.Fatalf("the comment list of %s reads the 200th and the 201st newest comments, %s and %s, made at %s and %s, want one made_at: this case proves nothing",
			key, tied[0], tied[1], listed[199].CreatedAt.Format(time.RFC3339Nano), listed[200].CreatedAt.Format(time.RFC3339Nano))
	}
	madeAt := map[string]time.Time{}
	for _, comment := range listed {
		madeAt[comment.ID] = comment.CreatedAt
	}
	reply := listed[0].ID
	positionOf := func(id string) string {
		return madeAt[id].UTC().Format("2006-01-02T15:04:05.000000Z") + "," + id
	}

	seen := map[string]string{}
	before := ""
	for page, want := range [][2]int{{0, 200}, {200, 400}, {400, 450}} {
		name := fmt.Sprintf("page %d of %s", page+1, key)
		read := readCommentPage(t, handler, key, before)
		comments := read.comments()
		expected := make([]string, 0, want[1]-want[0])
		for _, comment := range listed[want[0]:want[1]] {
			expected = append(expected, comment.ID)
		}
		held := map[string]bool{}
		for _, id := range comments {
			held[id] = true
			if earlier, twice := seen[id]; twice {
				t.Errorf("%s answers comment %s, which %s answered too", name, id, earlier)
			}
			seen[id] = name
		}
		for _, id := range comments {
			if !slices.Contains(expected, id) {
				for _, left := range expected {
					if !held[left] && madeAt[id].Before(madeAt[left]) {
						t.Errorf("%s answers comment %s of %s, older than comment %s it leaves out", name, id, madeAt[id].Format(time.RFC3339Nano), left)
						break
					}
				}
			}
		}
		if len(comments) != len(expected) {
			t.Errorf("%s answers %d comments, want %d", name, len(comments), len(expected))
		}
		for _, id := range expected {
			if !held[id] {
				t.Errorf("%s leaves out comment %s of %s, one of the %d it should answer", name, id, madeAt[id].Format(time.RFC3339Nano), len(expected))
			}
		}
		if page == 0 && (!held[tied[0]] || held[tied[1]]) {
			t.Errorf("%s answers comment %s %t and comment %s %t, both made at %s, want the first, whose id is the greater, and not the second: comments of one made_at stand by id, the greater first",
				name, tied[0], held[tied[0]], tied[1], held[tied[1]], madeAt[tied[0]].Format(time.RFC3339Nano))
		}
		requirement, asked := false, false
		for _, node := range read.Nodes {
			switch {
			case node.Supertag == requirementBlockType:
				requirement = true
			case node.Kind == graphstore.KindAsk && node.ID == ask:
				asked = true
			case node.Kind != graphstore.KindComment && page > 0:
				// No comment of this issue holds a node but its own blocks, which a later page
				// leaves out, so a later page answers its comments alone.
				t.Errorf("%s answers the %s node %s, want its comments alone, no block of one", name, node.Kind, node.ID)
			}
			if node.Kind == graphstore.KindComment && (node.MadeAt == nil || !node.MadeAt.Equal(madeAt[node.ID])) {
				t.Errorf("%s answers comment %s made at %v, want %s as the comment list reads it", name, node.ID, node.MadeAt, madeAt[node.ID])
			}
		}
		if requirement != (page == 0) || asked != (page == 0) {
			t.Errorf("%s answers the requirement %t and the ask %t, want both %t", name, requirement, asked, page == 0)
		}
		position := read.position(t, name)
		switch {
		case want[1] == 450 && position != "":
			t.Errorf("%s answers comments_before %q, want null: no older comment remains", name, position)
		case want[1] < 450 && position != positionOf(listed[want[1]-1].ID):
			t.Errorf("%s answers comments_before %q, want %q, the position of its oldest comment", name, position, positionOf(listed[want[1]-1].ID))
		}
		if page == 0 {
			found := false
			for _, node := range read.Nodes {
				if node.Kind != graphstore.KindComment || node.ID != reply {
					continue
				}
				found = true
				if node.Parent == nil || node.Parent.Kind != graphstore.KindComment || node.Parent.ID != first {
					t.Errorf("%s answers the reply %s under the parent %+v, want the first comment %s, on page 3", name, reply, node.Parent, first)
				}
			}
			if !found {
				t.Errorf("%s does not answer the reply %s, the newest comment", name, reply)
			}
		}
		before = position
		if before == "" {
			before = positionOf(listed[want[1]-1].ID)
		}
	}
	if len(seen) != len(listed) {
		t.Errorf("the three pages of %s answer %d comments, want the %d the comment list reads", key, len(seen), len(listed))
	}
	// R8: "A read with `comments_before` answers those comments alone, with their tuples, and no
	// other node of the skeleton." Read with display trees, page 2 answers its 200 comments and no
	// block of one, each comment with its words and their reading, which hold its blocks' whole: no
	// comment of this issue holds any other node.
	second := treeResponse(t, handler, key, "?comments_before="+url.QueryEscape(positionOf(listed[199].ID)), "alice", true)
	if second.Code != http.StatusOK {
		t.Fatalf("read page 2 of %s with display trees: status=%d body=%s", key, second.Code, second.Body.String())
	}
	withTrees := decodeBody[model.IssueTreeRead](t, second)
	if len(withTrees.Nodes) != 200 {
		t.Errorf("page 2 of %s read with display trees answers %d nodes, want its 200 comments alone", key, len(withTrees.Nodes))
	}
	for _, node := range withTrees.Nodes {
		if node.Kind != graphstore.KindComment || node.Text == "" || len(node.TextTree) == 0 {
			t.Errorf("page 2 of %s read with display trees answers the %s node %s with the text %q and the text_tree %s, want its comments alone, each with its text and text_tree",
				key, node.Kind, node.ID, node.Text, node.TextTree)
		}
	}

	requireCommentsBeforeRefused(t, handler, key, "comments_before="+url.QueryEscape(positionOf(listed[len(listed)-1].ID)), "past the end")
	requireCommentsBeforeRefused(t, handler, key, "comments_before=abc", "of another shape")
	// R8: "A `comments_before` page that ends at the page size or at 2,000,000 bytes answers a
	// `cursor`, and the reader sends it back beside the same `comments_before`." A cursor of a page
	// read with no comments_before is no such cursor, and is refused beside one: the cursor names the
	// ask, a node of the walk, which read alone answers 200, so the 400 beside a position the first
	// page answered is the pair's refusal and no refusal of either half.
	cursor := treeCursor(graphstore.KindAsk, ask)
	if alone := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/tree?cursor="+url.QueryEscape(cursor), nil, "alice"); alone.Code != http.StatusOK {
		t.Errorf("the cursor %s of the ask %s alone on %s answered status=%d body=%.600s, want 200: the read beside comments_before refuses the pair, not the cursor",
			cursor, ask, key, alone.Code, alone.Body.String())
	}
	requireCommentsBeforeRefused(t, handler, key, "comments_before="+url.QueryEscape(positionOf(listed[199].ID))+"&cursor="+url.QueryEscape(cursor), "beside cursor")
	// A comment write takes at most maxJSONRequestBytes of JSON, so two comments near that bound
	// pass issueTreePageBytes together on one comments_before page, which is then cut at the bound
	// of bytes and answers a cursor. A second issue holds 205 comments, the 3rd and the 4th oldest of
	// 43 paragraphs each, every paragraph within contracts.DispatchBlockUnits, near
	// maxJSONRequestBytes in all; its first read answers the 200 newest and a comments_before, whose
	// page holds the 5 older comments.
	cutKey := decodeBody[struct {
		Key string `json:"key"`
	}](t, created(t, "the issue of two large comments", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "An issue of two comments near the bound of a comment write",
		"spec": ":::requirement{#r1}\nThe tree read pages a comment page cut at its bound of bytes.\n:::\n",
	}, "alice"))).Key
	const largeParagraphs = 43
	large := paragraphBody(largeParagraphs, int(maxJSONRequestBytes)/largeParagraphs-8)
	if request, err := json.Marshal(map[string]any{"body": large}); err != nil || len(request) > int(maxJSONRequestBytes) || 2*len(large) <= issueTreePageBytes {
		t.Fatalf("the large comment body of %d bytes is a request of %d bytes (%v), want at most %d, and two such bodies more than %d bytes: this case proves nothing",
			len(large), len(request), err, maxJSONRequestBytes, issueTreePageBytes)
	}
	for index := range 205 {
		body := fmt.Sprintf("Comment %d of the issue of two large comments.", index+1)
		if index == 2 || index == 3 {
			body = large
		}
		created(t, fmt.Sprintf("comment %d of %s, of %d bytes", index+1, cutKey, len(body)),
			dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+cutKey+"/comments", map[string]any{"body": body}, "alice"))
	}
	indexOwedDocuments(t, database, deps)
	listCutComments := func() []listedComment {
		t.Helper()
		cutList := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+cutKey+"/comments", nil, "alice")
		succeeded(t, "list the comments of "+cutKey, cutList)
		listed := decodeBody[[]listedComment](t, cutList)
		if len(listed) != 205 {
			t.Fatalf("the comment list of %s holds %d comments, want 205", cutKey, len(listed))
		}
		slices.SortFunc(listed, func(left, right listedComment) int {
			return cmp.Or(right.CreatedAt.Compare(left.CreatedAt), strings.Compare(right.ID, left.ID))
		})
		return listed
	}
	cutListed := listCutComments()
	// Give the two oldest comments of cutKey one made_at by SQL so the cut comments_before pages
	// prove oldest-first ordering by id as well as made_at.
	for _, statement := range []string{
		`update comments set created_at = (select created_at from comments where id = $2::uuid) where id = $1::uuid`,
		`update graph_nodes set made_at = (select created_at from comments where id = $2::uuid) where kind = 'comment' and id = $1`,
	} {
		if written, err := database.Pool.Exec(ctx, statement, cutListed[203].ID, cutListed[204].ID); err != nil || written.RowsAffected() != 1 {
			t.Fatalf("give comment %s of %s the made_at of comment %s (%s): %d rows, %v", cutListed[203].ID, cutKey, cutListed[204].ID, statement, written.RowsAffected(), err)
		}
	}
	cutListed = listCutComments()
	if !cutListed[203].CreatedAt.Equal(cutListed[204].CreatedAt) {
		t.Fatalf("the comment list of %s reads its two oldest comments, %s and %s, made at %s and %s, want one made_at: this case proves nothing",
			cutKey, cutListed[203].ID, cutListed[204].ID, cutListed[203].CreatedAt.Format(time.RFC3339Nano), cutListed[204].CreatedAt.Format(time.RFC3339Nano))
	}
	positionAt := func(comment listedComment) string {
		return refs.CommentPosition{MadeAt: comment.CreatedAt, ID: comment.ID}.String()
	}
	firstCut := readCommentPage(t, handler, cutKey, "")
	wantNewest := make(map[string]bool, 200)
	for _, comment := range cutListed[:200] {
		wantNewest[comment.ID] = true
	}
	gotNewest := map[string]bool{}
	for _, id := range firstCut.comments() {
		if !wantNewest[id] || gotNewest[id] {
			t.Errorf("the first read of %s answers comment %s (duplicate %t), want its 200 newest comments once each", cutKey, id, gotNewest[id])
		}
		gotNewest[id] = true
	}
	if len(gotNewest) != 200 {
		t.Errorf("the first read of %s answers %d of its 200 newest comments, want 200", cutKey, len(gotNewest))
	}
	cutBefore := firstCut.position(t, "the first read of "+cutKey)
	if cutBefore != positionAt(cutListed[199]) {
		t.Fatalf("the first read of %s answers comments_before %q, want %q, the position of the oldest of its 200 newest comments: this case proves nothing",
			cutKey, cutBefore, positionAt(cutListed[199]))
	}
	// The comments older than that position, in the order its page stands them under the issue, by
	// made_at and then by id: the oldest first.
	var cutOlder []string
	for _, comment := range slices.Backward(cutListed[200:]) {
		cutOlder = append(cutOlder, comment.ID)
	}
	// R8: "A `comments_before` page that ends at the page size or at 2,000,000 bytes answers a
	// `cursor`, and the reader sends it back beside the same `comments_before`." The page of that
	// position answers a cursor, and each page read through the cursor of the page before, beside
	// the same comments_before, holds at most issueTreePageBytes of JSON and answers the
	// comments_before the first page answered, until a page answers cursor null; the pages together
	// hold the older comments once each, in their order. A refusal naming comments_before is the
	// refusal of the pair, and any other answer but 200 a read that lost the comment page.
	beside := "?comments_before=" + url.QueryEscape(cutBefore)
	query, firstCursor, firstNext := beside, "", ""
	var held []string
	onPage := map[string]int{}
	for page := 1; ; page++ {
		name := fmt.Sprintf("page %d of comments_before %s of %s", page, cutBefore, cutKey)
		if page > len(cutOlder)+1 {
			t.Fatalf("%s: the cursors beside comments_before %s answered %d pages and no cursor null, want at most %d, one comment each at least", name, cutBefore, page-1, len(cutOlder))
		}
		response := treeResponse(t, handler, cutKey, query, "alice", false)
		if response.Code != http.StatusOK {
			var refusal refusalAnswer
			_ = json.Unmarshal(response.Body.Bytes(), &refusal)
			if response.Code == http.StatusBadRequest && strings.Contains(refusal.Error, "comments_before") {
				t.Fatalf("%s, %s, is refused: status=%d body=%.600s, want 200: a cut comments_before page reads on through its cursor beside the same comments_before",
					name, query, response.Code, response.Body.String())
			}
			t.Fatalf("%s, %s, answered status=%d body=%.600s, want 200 and the comments of that comment page from the node its cursor names",
				name, query, response.Code, response.Body.String())
		}
		size := len(strings.TrimSuffix(response.Body.String(), "\n"))
		read := decodeBody[commentPageRead](t, response)
		if size > issueTreePageBytes {
			t.Errorf("%s answers %d bytes of JSON, want at most %d", name, size, issueTreePageBytes)
		}
		next := read.position(t, name)
		if page == 1 {
			firstNext = next
		} else if next != firstNext {
			t.Errorf("%s answers comments_before %q, want %q, the comments_before page 1 of that comment page answers", name, next, firstNext)
		}
		for _, id := range read.comments() {
			if earlier, twice := onPage[id]; twice {
				t.Errorf("%s answers comment %s, which page %d answered too", name, id, earlier)
			}
			onPage[id] = page
			held = append(held, id)
		}
		if read.Cursor == nil {
			if page == 1 {
				t.Errorf("%s answers %d comments in %d bytes and cursor null, want a cursor: the %d comments older than %s, two of them of %d bytes, pass %d bytes, so the page is cut",
					name, len(read.comments()), size, len(cutOlder), cutBefore, len(large), issueTreePageBytes)
			}
			break
		}
		if page == 1 {
			firstCursor = *read.Cursor
		}
		query = beside + "&cursor=" + url.QueryEscape(*read.Cursor)
	}
	if !slices.Equal(held, cutOlder) {
		t.Errorf("the pages of comments_before %s of %s answer the comments %v, want %v, the %d comments of %s older than that position, by made_at and then by id, each once",
			cutBefore, cutKey, held, cutOlder, len(cutOlder), cutKey)
	}
	// The cursor names the comments_before its page was read with: beside another comments_before
	// of the issue, one older comments follow, and with none, it is refused.
	if firstCursor != "" {
		requireCommentsBeforeRefused(t, handler, cutKey, "comments_before="+url.QueryEscape(positionAt(cutListed[198]))+"&cursor="+url.QueryEscape(firstCursor),
			"of another page than its cursor's")
		requireCommentsBeforeRefused(t, handler, cutKey, "cursor="+url.QueryEscape(firstCursor), "absent beside the cursor of a comments_before page")
	}
	// R8: "Beside `view` or `kind`, it answers the next 200 older comments that answer carries, with
	// the nodes under them, and no other node." No comment so far is on the text of a node the spec
	// view returns. alice writes two comments on r1's text, comments that view carries: its first
	// page answers both, and the spec view read from the position of the newer answers the older
	// alone, under r1, with no node but one under it, and comments_before null, since no older
	// comment that view carries remains.
	spec := readDecisionDocument(t, database, key, "spec")
	commentOnText := func(body string) string {
		return createThreadComment(t, handler, key, map[string]any{
			"body": body, "anchor": map[string]any{"artifact": spec.id, "block_id": "r1", "quote": "pages the comments"},
		}, "alice").ID
	}
	older := commentOnText("Which comments does the spec view page?")
	newer := commentOnText("Does the spec view page them newest first?")
	indexOwedDocuments(t, database, deps)
	firstOfView := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/tree?view=spec", nil, "alice")
	succeeded(t, "read the spec view of "+key, firstOfView)
	if comments := decodeBody[commentPageRead](t, firstOfView).comments(); len(comments) != 2 || !slices.Contains(comments, older) || !slices.Contains(comments, newer) {
		t.Fatalf("the spec view of %s answers the comments %v, want alice's two comments on r1's text, %s and %s: this case proves nothing", key, comments, older, newer)
	}
	var newerAt time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from comments where id = $1::uuid`, newer).Scan(&newerAt); err != nil {
		t.Fatalf("read when the comment %s was made: %v", newer, err)
	}
	fromNewer := newerAt.UTC().Format("2006-01-02T15:04:05.000000Z") + "," + newer
	under := refs.BlockNodeKind + ":" + spec.address("r1")
	besideView := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/tree?view=spec&comments_before="+url.QueryEscape(fromNewer), nil, "alice")
	if besideView.Code != http.StatusOK {
		t.Errorf("comments_before beside view=spec on %s answered status=%d body=%s, want 200: beside a view it pages the comments the view carries",
			key, besideView.Code, besideView.Body.String())
	} else {
		read := decodeBody[commentPageRead](t, besideView)
		parent, others := "", []string{}
		for _, node := range read.Nodes {
			switch {
			case node.Kind == graphstore.KindComment && node.ID == older:
				if node.Parent != nil {
					parent = node.Parent.Kind + ":" + node.Parent.ID
				}
			case node.Parent != nil && node.Parent.Kind == graphstore.KindComment && node.Parent.ID == older:
			case node.Kind == graphstore.KindComment:
			default:
				others = append(others, node.Kind+":"+node.ID)
			}
		}
		if comments := read.comments(); !slices.Equal(comments, []string{older}) || parent != under || len(others) > 0 ||
			read.position(t, "comments_before beside view=spec") != "" {
			t.Errorf("comments_before %s beside view=spec on %s answers the comments %v, alice's older comment on r1's text %s under %q, the other nodes %v and comments_before %s, want that comment alone, under %s, and null: beside a view it pages the comments the view carries older than the position, of her newer comment %s",
				fromNewer, key, comments, older, parent, others, read.CommentsBefore, under, newer)
		}
	}

	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet && route.Pattern == "/api/v1/issues/{key}/tree" &&
			(!strings.Contains(route.Description, "comments_before") || !strings.Contains(route.Description, refs.CommentPositionShape)) {
			t.Errorf("the description of GET /api/v1/issues/{key}/tree names no comments_before and its field %s: %s", refs.CommentPositionShape, route.Description)
		}
	}
}

// requireLifted fails unless the skeleton of key, read, answers node once, standing under the
// issue's own node.
func requireLifted(t *testing.T, read treeAnswer, key, what string, node model.IssueTreeEnd, under string) {
	t.Helper()
	held := read.nodesNamed(node.Kind, node.ID)
	switch {
	case len(held) != 1:
		t.Errorf("the skeleton of %s answers %s %s:%s %d times, want once: it stands under the block %s of a document the skeleton does not "+
			"open, and stands under the issue in its place", key, what, node.Kind, node.ID, len(held), under)
	case held[0].Parent == nil || held[0].Parent.Kind != graphstore.KindIssue || held[0].Parent.ID != key:
		t.Errorf("the skeleton of %s answers %s %s:%s under %+v, want it under the issue %s: it stands under the block %s of a document the "+
			"skeleton does not open", key, what, node.Kind, node.ID, held[0].Parent, key, under)
	}
}

// The skeleton of the read with no view lifts what stands under a block of a document it does not
// open to the issue, as a node under a hidden node stands under a node the answer holds (R8): a
// lens invoked on a check of an upload, notes.md, with its finding under it, and a child issue
// whose node stands on a paragraph of notes.md. Each stands under the issue, though the check
// itself stands under the requirement it serves: the head rows a read with no view reads hold no
// block of notes.md, so neither read knows that block's parent, and the walk of the tuples takes
// none of them either. The read answers no block of notes.md, and lists notes.md in its
// document_nodes. The results route records a result only against a check of the issue's
// Verification document, so the lens stands for a node under a check of notes.md. The child's
// part_of is written through the store's writer, with its head row, since no route at this head
// places an issue's node on a block. After each write the read answers, from the head rows, every
// view and none, as each of two people, as the walk of the tuples answers it, and the census of
// the head rows reads no difference (headRig).
func TestTheSkeletonLiftsWhatStandsUnderAnotherDocumentToTheIssue(t *testing.T) {
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, deps := newTestServer(t, testServerOptions{store: traced, settle: time.Hour})
	ctx := context.Background()

	const key = "LIFT-1"
	issue := createInteractionIssue(t, handler, "LIFT", "The skeleton lifts what stands under another document",
		":::requirement{#r1}\nThe skeleton lifts what it does not open.\n:::\n")
	if issue.Key != key {
		t.Fatalf("the issue is %s, want %s", issue.Key, key)
	}
	r := newHeadRig(t, handler, database, counter, key)
	child := decodeBody[struct {
		Key string `json:"key"`
	}](t, created(t, "the child issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LIFT", "title": "A child placed on the notes", "parent": key,
	}, "alice"))).Key
	notes := uploadDocument(t, handler, "/api/v1/issues/"+key, "notes.md",
		"A paragraph of the notes.\n\n"+checkServing("n1", refs.BlockRef("dispatch://"+key+"/spec", "r1")))
	indexOwedDocuments(t, database, deps)
	r.after("upload of notes.md", key)

	check := refs.BlockAddress(notes.Artifact.RefKey, "n1")
	reasoning := reasoningRig{t: t, handler: handler, database: database, issue: key}
	lens := reasoning.invoke(refs.BlockRef("dispatch://"+key+"/artifact/"+notes.Artifact.Slug, "n1"), "trade-off", "alice",
		map[string]any{"verdict": "Keep the check.", "findings": []string{"The check misses the edge."}})
	r.after("lens on a check of notes.md", key)

	var paragraph string
	if err := database.Pool.QueryRow(ctx, `select node_id from document_blocks where artifact_id = $1::uuid and excerpt like 'A paragraph of the notes%'`,
		notes.Artifact.ID).Scan(&paragraph); err != nil {
		t.Fatalf("read the paragraph of notes.md: %v", err)
	}
	seedTupleWithHead(t, database, graphstore.Tuple{
		FromKind: graphstore.KindIssue, FromID: child, Kind: graphstore.TuplePartOf, ToKind: refs.BlockNodeKind, ToID: paragraph,
		At: time.Now(), Who: model.Actor{Kind: "user", ID: "alice"}, Asserted: true,
	})
	r.after("child placed on a paragraph of notes.md", key)

	read := treeRead(t, handler, key, "", "alice", true)
	requireLifted(t, read, key, "the lens", treeEnd(graphstore.KindLens, lens.ID), check)
	requireLifted(t, read, key, "the child issue", treeEnd(graphstore.KindIssue, child), paragraph)
	for _, finding := range lens.Findings {
		held := read.nodesNamed(refs.BlockNodeKind, finding.ID)
		if len(held) != 1 || held[0].Parent == nil || held[0].Parent.Kind != graphstore.KindLens || held[0].Parent.ID != lens.ID {
			t.Errorf("the skeleton of %s answers the finding %s as %+v, want it once under the lens %s", key, finding.ID, held, lens.ID)
		}
	}
	for _, node := range read.Nodes {
		if strings.HasPrefix(node.ID, notes.Artifact.RefKey+"#") {
			t.Errorf("the skeleton of %s answers the block %s:%s of notes.md, a document it does not open", key, node.Kind, node.ID)
		}
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes.Artifact.ID+"/blocks", nil, "alice")
	succeeded(t, "read the blocks of notes.md", response)
	blocks := len(decodeBody[[]json.RawMessage](t, response))
	listed := slices.ContainsFunc(read.DocumentNodes, func(document model.IssueTreeDocumentNode) bool {
		return document.ArtifactID == notes.Artifact.ID && document.BlockCount == blocks
	})
	if !listed {
		t.Errorf("the skeleton of %s lists %+v in document_nodes, want notes.md %s with the %d blocks the blocks read lists", key, read.DocumentNodes, notes.Artifact.ID, blocks)
	}
}
