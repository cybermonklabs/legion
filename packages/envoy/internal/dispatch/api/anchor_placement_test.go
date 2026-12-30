package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type placement struct {
	quote       string
	orphaned    bool
	block       *string
	anchorBlock string
}

func requirePlacement(t *testing.T, when string, anchor *model.Anchor, position model.AnchorPosition, want placement) {
	t.Helper()
	if anchor == nil {
		t.Errorf("%s: the read gives no anchor, want %s", when, describePlacement(want))
		return
	}
	seen := placement{quote: anchor.Quote, orphaned: anchor.Orphaned, block: anchor.BlockID}
	if position.AnchorBlock != nil {
		seen.anchorBlock = position.AnchorBlock.ID
	}
	if describePlacement(seen) != describePlacement(want) {
		t.Errorf("%s: the read gives %s, want %s", when, describePlacement(seen), describePlacement(want))
	}
	if position.AnchorBlockError != "" {
		t.Errorf("%s: the read answers anchor_block_error %q, so it could not read the document",
			when, position.AnchorBlockError)
	}
}

func describePlacement(want placement) string {
	block := "null"
	if want.block != nil {
		block = strconv.Quote(*want.block)
	}
	return fmt.Sprintf("quote %q orphaned %t block_id %s anchor_block %q",
		want.quote, want.orphaned, block, want.anchorBlock)
}

type anchorRig struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	key       string
	spec      string
	markers   int
}

func newAnchorRig(t *testing.T, options testServerOptions, markdown string) *anchorRig {
	t.Helper()
	handler, database, deps := newTestServer(t, options)
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is %T, want *docs.Service", deps.Docs)
	}
	issue := createInteractionIssue(t, handler, "ANCH", "Anchor placement", markdown)
	return &anchorRig{handler: handler, database: database, documents: documents, key: issue.Key, spec: issue.PrimaryArtifactID}
}

func newPeerAnchorRig(t *testing.T, markdown string) *anchorRig {
	t.Helper()
	return newAnchorRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, markdown)
}

func (r *anchorRig) comment(t *testing.T, body, quote string, occurrence *int) model.Comment {
	t.Helper()
	anchor := map[string]any{"artifact": "spec", "quote": quote}
	if occurrence != nil {
		anchor["occurrence"] = *occurrence
	}
	created := createThreadComment(t, r.handler, r.key, map[string]any{"body": body, "anchor": anchor}, "alice")
	if created.Anchor == nil || created.Anchor.BlockID == nil || *created.Anchor.BlockID == "" {
		t.Fatalf("the create of the comment on %q pinned no block: %+v", quote, created.Anchor)
	}
	return created
}

func (r *anchorRig) suggestion(t *testing.T, quote, replaceWith string, occurrence *int) model.Comment {
	t.Helper()
	anchor := map[string]any{"artifact": "spec", "quote": quote}
	if occurrence != nil {
		anchor["occurrence"] = *occurrence
	}
	created := sessionRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.key+"/comments", map[string]any{
		"body": "Suggested.", "anchor": anchor, "actor": sessionActor(),
		"suggestion": map[string]string{"replace_with": replaceWith},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the suggestion on %q: status=%d body=%s", quote, created.Code, created.Body.String())
	}
	return decodeBody[model.Comment](t, created)
}

func (r *anchorRig) ask(t *testing.T, question, quote string) model.Ask {
	t.Helper()
	created := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.key+"/asks", map[string]any{
		"question": question, "anchor": map[string]any{"artifact": "spec", "quote": quote},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask on %q: status=%d body=%s", quote, created.Code, created.Body.String())
	}
	created2 := decodeBody[model.Ask](t, created)
	if created2.Anchor == nil || created2.Anchor.BlockID == nil || *created2.Anchor.BlockID == "" {
		t.Fatalf("the create of the ask on %q pinned no block: %+v", quote, created2.Anchor)
	}
	return created2
}

func (r *anchorRig) post(t *testing.T, what, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodPost, target, body, "alice")
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return response
}

func (r *anchorRig) edit(t *testing.T, what string, ops ...map[string]any) {
	t.Helper()
	response := editDocument(t, r.handler, r.spec, map[string]any{"ops": ops})
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

func (r *anchorRig) upload(t *testing.T, markdown string) {
	t.Helper()
	uploadDocument(t, r.handler, "/api/v1/issues/"+r.key, "spec.md", markdown)
}

func (r *anchorRig) readComment(t *testing.T, id string) model.Comment {
	t.Helper()
	return readThreadComment(t, r.handler, id)
}

func (r *anchorRig) readAsk(t *testing.T, id string) model.Ask {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, response).Ask
}

func (r *anchorRig) requireComment(t *testing.T, when, id string, want placement) {
	t.Helper()
	read := r.readComment(t, id)
	requirePlacement(t, when, read.Anchor, read.AnchorPosition, want)
}

func (r *anchorRig) requireAsk(t *testing.T, when, id string, want placement) {
	t.Helper()
	read := r.readAsk(t, id)
	requirePlacement(t, when, read.Anchor, read.AnchorPosition, want)
}

func (r *anchorRig) blocks(t *testing.T) versionBlocksAnswer {
	t.Helper()
	return readVersionBlocks(t, r.handler, "/api/v1/artifacts/"+r.spec+"/text?blocks=true")
}

func (r *anchorRig) blockID(t *testing.T, text string) string {
	t.Helper()
	return r.firstBlockID(t, text, 1)
}

func (r *anchorRig) firstBlockID(t *testing.T, text string, count int) string {
	t.Helper()
	answer := r.blocks(t)
	var found []model.ArtifactBlock
	for _, block := range *answer.Blocks {
		if strings.HasPrefix(answer.Markdown[block.From:block.To], text) {
			found = append(found, block)
		}
	}
	if len(found) != count {
		t.Fatalf("%d blocks of %+v open with %q (markdown %q), want %d", len(found), *answer.Blocks, text, answer.Markdown, count)
	}
	return found[0].ID
}

func (r *anchorRig) markdown(t *testing.T) string {
	t.Helper()
	return r.blocks(t).Markdown
}

func (r *anchorRig) versions(t *testing.T) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_versions where artifact_id = $1`, r.spec).Scan(&count); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	return count
}

func (r *anchorRig) clearedBlockID(t *testing.T, table, id string) string {
	t.Helper()
	var cleared *string
	if err := r.database.Pool.QueryRow(context.Background(),
		`select anchor->>'cleared_block_id' from `+table+` where id = $1`, id).Scan(&cleared); err != nil {
		t.Fatalf("read the cleared block id of %s %s: %v", table, id, err)
	}
	if cleared == nil {
		return ""
	}
	return *cleared
}

func (r *anchorRig) requireCleared(t *testing.T, when, table, id, want string) {
	t.Helper()
	if cleared := r.clearedBlockID(t, table, id); cleared != want {
		t.Errorf("%s: the %s row records cleared_block_id %q, want %q", when, table, cleared, want)
	}
}

func (r *anchorRig) eventAnchorBlock(t *testing.T, kind, id string) (string, bool) {
	t.Helper()
	var block *string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select payload->'anchor'->>'block_id' from events
		where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, kind, id).Scan(&block); err != nil {
		t.Fatalf("read the anchor of the newest %s event of %s: %v", kind, id, err)
	}
	if block == nil {
		return "", false
	}
	return *block, true
}

func (r *anchorRig) clearEvents(t *testing.T, id string) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select payload->>'cleared_block_id' from events
		where payload->>'id' = $1 and payload ? 'cleared_block_id' order by id
	`, id)
	if err != nil {
		t.Fatalf("read the clear events of %s: %v", id, err)
	}
	defer rows.Close()
	var cleared []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan a clear event of %s: %v", id, err)
		}
		cleared = append(cleared, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the clear events of %s: %v", id, err)
	}
	return cleared
}

func (r *anchorRig) settle(t *testing.T) {
	t.Helper()
	r.markers++
	settleDocument(t, r.handler, r.spec, r.key, fmt.Sprintf("marker-%d", r.markers))
}

func (r *anchorRig) peer(t *testing.T) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, r.documents, r.spec)
	testcleanup.Add(t, peer.close)
	return peer
}

func (r *anchorRig) settlePeerUpdates(t *testing.T) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the document to owe a settlement for the peer's updates (its pending settlement rows)", func() (int, bool) {
			var pending int
			if err := r.database.Pool.QueryRow(context.Background(),
				`select count(*) from doc_settlements_pending where artifact_id = $1`, r.spec).Scan(&pending); err != nil {
				t.Fatalf("count the document's pending settlements: %v", err)
			}
			return pending, pending > 0
		})
	r.settleNow(t)
}

func (r *anchorRig) settleNow(t *testing.T) {
	t.Helper()
	r.documents.SettleNow(r.spec)
	awaitSettled(t, r.database, r.spec)
}

func (r *anchorRig) requireOrphanStaysPut(t *testing.T, id string, stood placement) {
	t.Helper()
	if !stood.orphaned {
		t.Fatalf("requireOrphanStaysPut takes an orphaned row, not %s", describePlacement(stood))
	}
	r.markers++
	elsewhere := fmt.Sprintf("Elsewhere %d.", r.markers)
	r.edit(t, "write an unmarked copy of the orphan's quote into another block's place",
		map[string]any{"op": "insert", "markdown": stood.quote, "after": "end"},
		map[string]any{"op": "insert", "markdown": elsewhere, "after": "end"})
	r.requireComment(t, "after an unmarked copy of its quote was written elsewhere", id, stood)
	r.edit(t, "replace text elsewhere in the document",
		map[string]any{"op": "replace", "find": elsewhere, "with": "Rewritten " + elsewhere})
	r.requireComment(t, "after a replace elsewhere in the document", id, stood)
}

func calloutHolding(id, text string) string {
	return ":::callout{#" + id + " kind=\"note\" title=\"T\"}\n" + text + "\n:::"
}

func splitPeerBlock(tree *pmdoc.Node, word, secondID string) error {
	index, block, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	before, after, err := cutRuns(block.Children, word)
	if err != nil {
		return err
	}
	first := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: before}
	trimRunEnd(first)
	second := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: after}
	if secondID == "" {
		second.Attrs.BlockID = pmdoc.Attr[string]{}
	} else {
		second.SetID(secondID)
	}
	replaceChild(tree, index, first, second)
	return nil
}

func cutRuns(children []*pmdoc.Node, word string) ([]*pmdoc.Node, []*pmdoc.Node, error) {
	for index, run := range children {
		at := strings.Index(run.Text, word)
		if run.Type != "text" || at < 0 {
			continue
		}
		before := append([]*pmdoc.Node{}, children[:index]...)
		if at > 0 {
			before = append(before, &pmdoc.Node{Type: run.Type, Text: run.Text[:at], Marks: run.Marks})
		}
		after := []*pmdoc.Node{{Type: run.Type, Text: run.Text[at:], Marks: run.Marks}}
		return before, append(after, children[index+1:]...), nil
	}
	return nil, nil, fmt.Errorf("no text run of the block holds %q", word)
}

func replaceChild(tree *pmdoc.Node, index int, nodes ...*pmdoc.Node) {
	children := append([]*pmdoc.Node{}, tree.Children[:index]...)
	children = append(children, nodes...)
	tree.Children = append(children, tree.Children[index+1:]...)
}

func trimRunEnd(block *pmdoc.Node) {
	for len(block.Children) > 0 {
		last := block.Children[len(block.Children)-1]
		if last.Type != "text" {
			return
		}
		last.Text = strings.TrimRight(last.Text, " ")
		if last.Text != "" {
			return
		}
		block.Children = block.Children[:len(block.Children)-1]
	}
}

func peerBlock(tree *pmdoc.Node, word string) (int, *pmdoc.Node, error) {
	for index, block := range tree.Children {
		if strings.Contains(blockText(block), word) {
			return index, block, nil
		}
	}
	return -1, nil, fmt.Errorf("no top-level block holds %q", word)
}

func blockText(block *pmdoc.Node) string {
	text := ""
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		text += node.Text
		return true
	})
	return text
}

func blockHolders(t *testing.T, answer versionBlocksAnswer, id string) int {
	t.Helper()
	holders := 0
	for _, block := range *answer.Blocks {
		if block.ID == id {
			holders++
		}
	}
	return holders
}

func parsedBlocks(markdown string) ([]*pmdoc.Node, error) {
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		return nil, err
	}
	return parsed.Children, nil
}

func dropPeerBlock(tree *pmdoc.Node, word string) error {
	index, _, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
	return nil
}

func joinPeerBlock(tree *pmdoc.Node, word, before string) error {
	_, kept, err := peerBlock(tree, before)
	if err != nil {
		return err
	}
	index, joined, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	kept.Children = append(kept.Children, &pmdoc.Node{Type: "text", Text: " "})
	kept.Children = append(kept.Children, joined.Children...)
	tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
	return nil
}

func appendPeerMarkdown(tree *pmdoc.Node, markdown string) error {
	blocks, err := parsedBlocks(markdown)
	if err != nil {
		return err
	}
	tree.Children = append(tree.Children, blocks...)
	return nil
}

func splitMarkedRunInThree(tree *pmdoc.Node, word string) error {
	index, block, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	at := -1
	for child, node := range block.Children {
		if at < 0 && len(node.Marks) > 0 {
			at = child
		}
	}
	if at < 0 {
		return fmt.Errorf("the block opening with %q holds no marked run", word)
	}
	marked := block.Children[at]
	parts := strings.SplitN(marked.Text, " ", 3)
	if len(parts) != 3 {
		return fmt.Errorf("the marked run %q holds no three words to cut between", marked.Text)
	}
	run := func(text string) *pmdoc.Node {
		return &pmdoc.Node{Type: marked.Type, Text: text, Marks: marked.Marks}
	}
	halves := []*pmdoc.Node{
		{Type: block.Type, Attrs: block.Attrs,
			Children: append(append([]*pmdoc.Node{}, block.Children[:at]...), run(parts[0]))},
		{Type: block.Type, Attrs: block.Attrs, Children: []*pmdoc.Node{run(parts[1])}},
		{Type: block.Type, Attrs: block.Attrs,
			Children: append([]*pmdoc.Node{run(parts[2])}, block.Children[at+1:]...)},
	}
	halves[1].SetID("middle-third")
	halves[2].SetID("last-third")
	replaceChild(tree, index, halves...)
	return nil
}

func retypeMarkedRun(tree *pmdoc.Node, marked, becomes, plain, plainBecomes string) error {
	retyped, written := false, false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "text" {
			return true
		}
		switch {
		case len(node.Marks) > 0 && node.Text == marked:
			node.Text = becomes
			retyped = true
		case len(node.Marks) == 0 && strings.Contains(node.Text, plain):
			node.Text = strings.Replace(node.Text, plain, plainBecomes, 1)
			written = true
		}
		return true
	})
	if !retyped || !written {
		return fmt.Errorf("the document holds the marked run %q (%t) and the plain text %q (%t), want both",
			marked, retyped, plain, written)
	}
	return nil
}

func dropMarkedRuns(tree *pmdoc.Node) error {
	dropped := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		kept := node.Children[:0]
		for _, child := range node.Children {
			if child.Type == "text" && len(child.Marks) > 0 {
				dropped++
				continue
			}
			kept = append(kept, child)
		}
		node.Children = kept
		if len(node.Children) > 0 && node.Children[0].Type == "text" {
			node.Children[0].Text = strings.TrimLeft(node.Children[0].Text, " ")
		}
		trimRunEnd(node)
		return true
	})
	if dropped == 0 {
		return fmt.Errorf("the document holds no marked run")
	}
	return nil
}

func rewritePeerBlock(tree *pmdoc.Node, word, id string) error {
	index, block, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	replaceChild(tree, index, &pmdoc.Node{Type: block.Type, Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)},
		Children: []*pmdoc.Node{{Type: "text", Text: blockText(block)}}})
	return nil
}

func movePeerMark(tree *pmdoc.Node, word, into string) error {
	index, block, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	var marked *pmdoc.Node
	for _, child := range block.Children {
		if marked == nil && child.Type == "text" && len(child.Marks) > 0 {
			marked = child
		}
	}
	if marked == nil {
		return fmt.Errorf("the block holding %q holds no marked run", word)
	}
	tree.Children = append(tree.Children[:index:index], tree.Children[index+1:]...)
	_, target, err := peerBlock(tree, into)
	if err != nil {
		return err
	}
	target.Children = append(target.Children, &pmdoc.Node{Type: "text", Text: " "}, marked)
	return nil
}

func repeatPeerBlockID(tree *pmdoc.Node, word, id string) error {
	_, block, err := peerBlock(tree, word)
	if err != nil {
		return err
	}
	block.SetID(id)
	return nil
}

func (r *anchorRig) markAcrossTwoParagraphs(t *testing.T) (model.Comment, string, *syncedPeer) {
	t.Helper()
	comment := r.comment(t, "On beta gamma.", "beta gamma", nil)
	held := *comment.Anchor.BlockID
	peer := r.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "gamma", "later-half") })
	peer.barrier(t)
	r.settlePeerUpdates(t)
	r.requireComment(t, "after a peer's split left the mark across two paragraphs", comment.ID,
		placement{quote: "beta gamma", block: new(held), anchorBlock: held})
	return comment, held, peer
}

func (r *anchorRig) requireClearedWithItsBlock(t *testing.T, id, held, quote string) {
	t.Helper()
	r.edit(t, "delete the block the orphan names", map[string]any{"op": "delete", "block": held})
	r.requireComment(t, "after the block the orphan names was deleted", id, placement{quote: quote, orphaned: true})
	r.requireCleared(t, "after the block the orphan names was deleted", "comments", id, held)
	if cleared := r.clearEvents(t, id); len(cleared) == 0 || cleared[len(cleared)-1] != held {
		t.Errorf("after the block the orphan names was deleted: the row's events record the clears %v, want the last of them to name %q", cleared, held)
	}
}

type uploadRow struct {
	name, seed, upload, quote string
	occurrence                int
	markedIn                  string
	markedOf                  int
	orphaned                  bool
}

func requireUploadRows(t *testing.T, rows []uploadRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig := newAnchorRig(t, testServerOptions{}, row.seed)
			comment := rig.comment(t, "On "+row.quote+".", row.quote, new(row.occurrence))
			held := *comment.Anchor.BlockID

			rig.upload(t, row.upload)
			uploaded := rig.blocks(t)
			for _, block := range *uploaded.Blocks {
				t.Logf("the upload's %s %s holds %q", block.Type, block.ID, uploaded.Markdown[block.From:block.To])
			}

			switch {
			case row.orphaned:
				rig.requireComment(t, "after the upload", comment.ID, placement{quote: row.quote, orphaned: true})
				rig.requireCleared(t, "after the upload", "comments", comment.ID, held)
			case row.markedIn == "":
				rig.requireComment(t, "after the upload", comment.ID, placement{quote: row.quote, block: new(held), anchorBlock: held})
			default:
				marked := rig.firstBlockID(t, row.markedIn, max(row.markedOf, 1))
				rig.requireComment(t, "after the upload", comment.ID, placement{quote: row.quote, block: new(marked), anchorBlock: marked})
			}
		})
	}
}

const (
	seedSplit = "Intro.\n\nAlpha beta gamma.\n\nOutro.\n"
	seedShort = "Intro.\n\nAlpha beta.\n\nOutro.\n"
	seedLong  = "Intro.\n\nAlpha beta gamma delta.\n\nOutro.\n"
)

func TestAnAnchoredCommentStaysOnItsTextOrIsOrphanedAfterASplitAMergeOrADeletion(t *testing.T) {
	t.Parallel()

	t.Run("split, mark in the first half, by replace", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedSplit)
		comment := rig.comment(t, "On Alpha.", "Alpha", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "split the paragraph with blocks after the marked words",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."})

		first := rig.blockID(t, "Alpha")
		if first != held {
			t.Errorf("the first half of the split holds %q, want the paragraph's own id %q", first, held)
		}
		rig.requireComment(t, "after a split with blocks after the marked words", comment.ID,
			placement{quote: "Alpha", block: new(held), anchorBlock: first})
	})

	t.Run("split, mark in the later half, by replace", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedSplit)
		comment := rig.comment(t, "On gamma.", "gamma", nil)

		rig.edit(t, "split the paragraph with blocks before the marked words",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."})

		later := rig.blockID(t, "gamma.")
		rig.requireComment(t, "after a split with blocks before the marked words", comment.ID,
			placement{quote: "gamma", block: new(later), anchorBlock: later})
	})

	t.Run("split, mark in the later half, by accept", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{settle: time.Hour}, seedSplit)
		comment := rig.comment(t, "On gamma.", "gamma", nil)
		suggestion := rig.suggestion(t, " beta ", "beta\n\nExtra.", nil)

		rig.post(t, "accept the suggestion that splits the paragraph",
			"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})

		later := rig.blockID(t, "gamma.")
		if holders := blockHolders(t, rig.blocks(t), later); holders != 1 {
			t.Errorf("%d live blocks hold the later half's id %q, want the one block the write left under it", holders, later)
		}
		rig.requireComment(t, "after an accept that split the paragraph before the marked words", comment.ID,
			placement{quote: "gamma", block: new(later), anchorBlock: later})
	})

	t.Run("split, mark in the later half, by a peer", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		rig.requireComment(t, "after a peer split the paragraph before the marked words", comment.ID,
			placement{quote: "beta", block: new("later-half"), anchorBlock: "later-half"})
	})

	t.Run("merge into the block before, by a peer", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		before := rig.blockID(t, "Intro.")
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return joinPeerBlock(tree, "Alpha ", "Intro.") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		if joined := rig.blockID(t, "Intro. Alpha beta."); joined != before {
			t.Errorf("the joined block holds %q, want the id %q of the paragraph before it", joined, before)
		}
		rig.requireComment(t, "after a peer joined the anchored paragraph to the one before", comment.ID,
			placement{quote: "beta", block: new(before), anchorBlock: before})
	})

	t.Run("merge by accept", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		suggestion := rig.suggestion(t, "Intro. Alpha", "Intro. Alpha", nil)

		rig.post(t, "accept the suggestion across the two paragraphs",
			"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})

		joined := rig.blockID(t, "Intro. Alpha beta.")
		rig.requireComment(t, "after an accept joined the anchored paragraph to the one before", comment.ID,
			placement{quote: "beta", block: new(joined), anchorBlock: joined})
	})

	t.Run("delete by delete", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)

		rig.edit(t, "delete the anchored block",
			map[string]any{"op": "delete", "block": *comment.Anchor.BlockID})

		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after the anchored block was deleted", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("delete by a peer", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after a peer dropped the anchored block", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("delete, then a callout under the deleted block's id", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "delete the anchored block", map[string]any{"op": "delete", "block": held})
		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after the anchored block was deleted", comment.ID, stood)

		rig.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		rig.requireComment(t, "after a callout was written under the deleted block's id", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("the marked words deleted, the block kept", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedSplit)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "delete the marked words alone",
			map[string]any{"op": "replace", "find": "beta ", "with": ""})

		stood := placement{quote: "beta", orphaned: true, block: new(held), anchorBlock: held}
		rig.requireComment(t, "after the marked words alone were deleted", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("two peer updates before one settlement", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
		peer.edit(t, func(tree *pmdoc.Node) error { return appendPeerMarkdown(tree, calloutHolding(held, "beta")) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		stood := placement{quote: "beta", orphaned: true, block: new(held), anchorBlock: held}
		rig.requireComment(t, "after one settlement of a burst that deleted the block and wrote its id again",
			comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("resolve, delete, then a callout under the id, for a comment", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})

		rig.edit(t, "delete the resolved comment's block", map[string]any{"op": "delete", "block": held})
		rig.requireComment(t, "after the resolved comment's block was deleted", comment.ID,
			placement{quote: "beta"})

		rig.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		rig.requireComment(t, "after a callout was written under the resolved comment's block id", comment.ID,
			placement{quote: "beta"})
	})

	t.Run("an accept that replaces the suggestion's block, then a callout under its id", func(t *testing.T) {
		for _, made := range []struct {
			name string
			make func(t *testing.T, rig *anchorRig, replaceWith string) model.Comment
		}{
			{name: "made through the API", make: func(t *testing.T, rig *anchorRig, replaceWith string) model.Comment {
				return rig.suggestion(t, "Alpha beta.", replaceWith, nil)
			}},
			{name: "browser-created", make: func(t *testing.T, rig *anchorRig, replaceWith string) model.Comment {
				writeBrowserMark(t, rig.database, rig.documents, rig.spec, docs.MarkSpec{
					Kind: docs.MarkSuggestion, ID: "m-sugg",
					Attrs: browserSuggestionAttrs("m-sugg", "user:alice", "replace"),
				}, "Alpha beta.")
				created := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.key+"/comments", map[string]any{
					"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "mark_id": "m-sugg"},
					"actor": sessionActor(), "suggestion": map[string]string{"replace_with": replaceWith},
				})
				if created.Code != http.StatusCreated {
					t.Fatalf("record the browser's suggestion mark: status=%d body=%s", created.Code, created.Body.String())
				}
				return decodeBody[model.Comment](t, created)
			}},
		} {
			t.Run(made.name, func(t *testing.T) {
				rig := newAnchorRig(t, testServerOptions{settle: time.Hour}, seedShort)
				suggestion := made.make(t, rig, calloutHolding("written-callout", "Replaced."))
				held := *suggestion.Anchor.BlockID

				rig.post(t, "accept the suggestion over the whole block",
					"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})

				rig.requireComment(t, "at once after the accept that replaced the suggestion's block",
					suggestion.ID, placement{quote: "Alpha beta."})
				rig.requireCleared(t, "at once after the accept that replaced the suggestion's block",
					"comments", suggestion.ID, held)
				if block, named := rig.eventAnchorBlock(t, "suggestion.accepted", suggestion.ID); named {
					t.Errorf("the suggestion.accepted event names the block %q, want an anchor naming none", block)
				}

				rig.edit(t, "write a callout under the replaced block's id",
					map[string]any{"op": "insert", "markdown": calloutHolding(held, "Alpha beta."), "after": "end"})
				rig.requireComment(t, "after a callout was written under the replaced block's id",
					suggestion.ID, placement{quote: "Alpha beta."})
			})
		}
	})

	t.Run("a peer's deletion, a plain resolve, then a callout under the id, for a comment", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
		peer.barrier(t)
		rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
		peer.edit(t, func(tree *pmdoc.Node) error { return appendPeerMarkdown(tree, calloutHolding(held, "beta")) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		rig.requireComment(t, "after a peer deleted the block, the comment was resolved and a peer wrote the id again",
			comment.ID, placement{quote: "beta"})
		rig.requireCleared(t, "after a peer deleted the block and the comment was resolved",
			"comments", comment.ID, held)
	})

	t.Run("a peer's change of the marked text, then the upload", func(t *testing.T) {
		rig := newPeerAnchorRig(t, "red Q; blue X\n")
		comment := rig.comment(t, "On the red Q.", "Q", nil)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return retypeMarkedRun(tree, "Q", "R", "X", "Q") })
		peer.barrier(t)
		rig.upload(t, "red R; blue Q!\n")
		rig.settlePeerUpdates(t)

		kept := rig.blockID(t, "red R; blue Q!")
		rig.requireComment(t, "after a peer changed the marked text and the upload followed it", comment.ID,
			placement{quote: "R", block: new(kept), anchorBlock: kept})
	})

	for _, literal := range []struct {
		name, seed, marked, becomes, upload string
	}{
		{
			name: "an upload cannot reinterpret a peer's literal marked text as Markdown",
			seed: "red Q; blue **bold**.\n", marked: "Q", becomes: "**bold**", upload: "blue **bold**.\n",
		},
		{
			name: "an upload cannot end a peer's mark on an inline image separator",
			seed: "red X; blue # Q.\n", marked: "X", becomes: "# Q ", upload: "blue # Q![x](u).\n",
		},
		{
			name: "an upload cannot start a peer's mark on an inline image separator",
			seed: "red X; blue # R.\n", marked: "X", becomes: " # Q", upload: "blue ![x](u)# Q.\n",
		},
	} {
		t.Run(literal.name, func(t *testing.T) {
			rig := newPeerAnchorRig(t, literal.seed)
			comment := rig.comment(t, "On the red text.", literal.marked, nil)
			held := *comment.Anchor.BlockID
			peer := rig.peer(t)

			peer.edit(t, func(tree *pmdoc.Node) error {
				return retypeMarkedRun(tree, literal.marked, literal.becomes, "red", "red")
			})
			peer.barrier(t)
			rig.upload(t, literal.upload)
			rig.settlePeerUpdates(t)

			rig.requireComment(t, "after the upload deleted the literal marked text", comment.ID,
				placement{quote: literal.marked, orphaned: true})
			rig.requireCleared(t, "after the upload deleted the literal marked text", "comments", comment.ID, held)
			if anchor, err := rig.documents.VerifyMark(context.Background(), rig.spec, docs.MarkComment, comment.Anchor.MarkID); !errors.Is(err, docs.ErrAnchorMissing) {
				t.Errorf("after the upload the deleted text's mark reads %+v, %v; want ErrAnchorMissing", anchor, err)
			}
		})
	}

	for _, nested := range []struct {
		name, seed, upload string
	}{
		{name: "the first of two list items", seed: "- red Q\n- blue Q\n", upload: "- blue Q!\n"},
		{name: "the first of two blockquotes", seed: "> red Q\n\n> blue Q\n", upload: "> blue Q!\n"},
		{
			name: "the first of two list items holding one paragraph each of equal text",
			seed: "- Q\n\n  red\n- Q\n\n  blue\n", upload: "- Q\n\n  blue!\n",
		},
	} {
		t.Run("an upload that deletes "+nested.name+" and changes the other", func(t *testing.T) {
			rig := newAnchorRig(t, testServerOptions{}, nested.seed)
			seeded := rig.blocks(t)
			for _, block := range *seeded.Blocks {
				t.Logf("the seed's %s %s holds %q", block.Type, block.ID, seeded.Markdown[block.From:block.To])
			}
			comment := rig.comment(t, "On the first Q.", "Q", new(0))
			held := *comment.Anchor.BlockID

			rig.upload(t, nested.upload)
			uploaded := rig.blocks(t)
			for _, block := range *uploaded.Blocks {
				t.Logf("the upload's %s %s holds %q", block.Type, block.ID, uploaded.Markdown[block.From:block.To])
			}

			rig.requireComment(t, "after the upload", comment.ID, placement{quote: "Q", orphaned: true})
			rig.requireCleared(t, "after the upload", "comments", comment.ID, held)
		})
	}
}

func TestAnAnchoredCommentStaysOnItsTextOrIsOrphanedAfterAnUploadOverRepeatedText(t *testing.T) {
	t.Parallel()
	requireUploadRows(t, []uploadRow{
		{
			name: "an unchanged paragraph in a changed list item whose sibling item is deleted",
			seed: "Q\n\n- Q\n\n  red\n- Z\n", upload: "Q\n\n- Q\n\n  red!\n", quote: "Q", occurrence: 1,
		},
		{
			name: "an unchanged paragraph above a changed list item whose sibling item is deleted",
			seed: "Q\n\n- Q\n\n  red\n- Z\n", upload: "Q\n\n- Q\n\n  red!\n", quote: "Q",
		},
		{
			name: "an unchanged paragraph whose copy sits in an item whose sibling item is deleted",
			seed: "Q\n\n- Q\n- Z\n", upload: "Q\n\n- Q\n", quote: "Q",
		},
		{
			name:   "an unchanged paragraph whose copy sits in an unchanged item of a changed list",
			seed:   "## Status\n\nTBD.\n\n- TBD.\n- Owner: Ann\n",
			upload: "## Status\n\nTBD.\n\n- TBD.\n- Owner: Bob\n", quote: "TBD.",
		},
		{
			name:   "an unchanged paragraph whose copies sit in two items swapped and edited",
			seed:   "TBD\n\n- TBD\n\n  a\n- TBD\n\n  b\n",
			upload: "TBD\n\n- TBD\n\n  b!\n- TBD\n\n  a!\n", quote: "TBD",
		},
		{
			name:   "the first item's paragraph of two items swapped and edited beside a copy",
			seed:   "TBD\n\n- TBD\n\n  a\n- TBD\n\n  b\n",
			upload: "TBD\n\n- TBD\n\n  b!\n- TBD\n\n  a!\n", quote: "TBD", occurrence: 1, orphaned: true,
		},
		{
			name:   "the second of two equal paragraphs of a changed item whose sibling item is deleted",
			seed:   "- TBD\n\n  TBD\n\n  alpha\n- Z\n",
			upload: "- TBD\n\n  TBD\n\n  alpha!\n", quote: "TBD", occurrence: 1,
		},
		{
			name:   "two quotes of one paragraph swapped and edited",
			seed:   "> Q\n>\n> a\n\n> Q\n>\n> b\n",
			upload: "> Q\n>\n> b!\n\n> Q\n>\n> a!\n", quote: "Q", orphaned: true,
		},
		{
			name:   "two quotes of one paragraph swapped across a unique heading and edited",
			seed:   "> Q\n>\n> a\n\n## Notes\n\n> Q\n>\n> b\n",
			upload: "> Q\n>\n> b!\n\n## Notes\n\n> Q\n>\n> a!\n", quote: "Q",
		},
		{
			name:   "the first of two equal quotes when the second changes",
			seed:   "Start unique.\n\n> Q\n>\n> X\n\n> Q\n>\n> X\n\nEnd unique.\n",
			upload: "Start unique.\n\n> Q\n>\n> X\n\n> Q\n>\n> X!\n\nEnd unique.\n", quote: "Q", orphaned: true,
		},
		{
			name:   "an unchanged cell in a changed row whose sibling row is deleted",
			seed:   "| k | v |\n| --- | --- |\n| a | TBD |\n| c | x |\n| d | TBD |\n",
			upload: "| k | v |\n| --- | --- |\n| a2 | TBD |\n| d | TBD |\n", quote: "TBD",
		},
		{
			name: "a quoted paragraph changed to the text of a deleted paragraph",
			seed: "> red Q\n\nblue Q\n\nblue Q\n", upload: "> blue Q\n\nblue Q\n", quote: "Q", orphaned: true,
		},
		{
			name: "a quoted paragraph changed in place beside a deleted paragraph",
			seed: "> red Q\n\nblue Q\n", upload: "> blue Q!\n", quote: "Q", markedIn: "blue Q!",
		},
		{
			name: "an unchanged paragraph of one of two equal items, a copy of it inserted above them",
			seed: "- Q\n\n  red\n- Q\n\n  blue\n", upload: "Q\n\n- Q\n\n  blue!\n", quote: "Q", orphaned: true,
		},
		{
			name: "an unchanged paragraph whose equal is deleted past a unique neighbour",
			seed: "a\n\nQ\n\nb\n\nQ\n", upload: "a\n\nQ\n\nb\n", quote: "Q",
		},
		{
			name: "a copy of an item pasted past a unique sibling",
			seed: "- red Q\n- blue\n", upload: "- red Q\n- blue\n- red Q\n", quote: "Q",
		},
		{
			name: "a copy of an item pasted beside it",
			seed: "- red Q\n- blue\n", upload: "- red Q\n- red Q\n- blue\n", quote: "Q", orphaned: true,
		},
		{
			name: "an item's paragraph beside a new item of the same paragraph",
			seed: "- Q\n\n  blue\n", upload: "- Q\n\n  red\n- Q\n\n  blue!\n", quote: "Q", orphaned: true,
		},
		{
			name:   "two items of one paragraph swapped and edited",
			seed:   "- TBD\n\n  alpha\n- TBD\n\n  beta\n",
			upload: "- TBD\n\n  beta!\n- TBD\n\n  alpha!\n", quote: "TBD", orphaned: true,
		},
		{
			name: "an edited item beside a copy of its words",
			seed: "- red Q\n- blue\n", upload: "- red Q!\n- red Q\n- blue\n", quote: "Q",
		},
		{
			name: "a paragraph unique in both texts moved without change",
			seed: "x\n\nunique Q\n\ny\n", upload: "unique Q\n\nx\n\ny\n", quote: "Q",
		},
		{
			name:   "a typed block's paragraph whose equal is deleted with another typed block",
			seed:   ":::callout{#x kind=\"note\"}\nTBD\n:::\n\n:::callout{#y kind=\"note\"}\nTBD\n:::\n",
			upload: ":::callout{#x kind=\"note\"}\nTBD\n:::\n", quote: "TBD",
		},
		{
			name:   "an unchanged unique row whose neighbour row moved and changed",
			seed:   "| k | v |\n| --- | --- |\n| a | x |\n| b | y |\n",
			upload: "| k | v |\n| --- | --- |\n| b | y! |\n| a | x |\n", quote: "x",
		},
		{
			name: "a quoted paragraph changed to the text of a live item the run rule pairs as changed",
			seed: "> red Q\n\n- blue Q\n\nblue Q\n", upload: "> blue Q\n\n- green\n\nblue Q\n", quote: "Q", orphaned: true,
		},
		{
			name: "a quoted paragraph changed beside two new copies of its old words",
			seed: "> red Q\n\nred Q\n", upload: "> blue Q!\n\nred Q\n\nred Q\n", quote: "Q", orphaned: true,
		},
		{
			name: "a quoted paragraph changed to the words of a live item that stands",
			seed: "> red Q\n\n- blue Q\n", upload: "> blue Q\n\n- blue Q\n", quote: "Q", markedIn: "blue Q", markedOf: 2,
		},
		{
			name: "a paragraph changed to the words of the paragraph after it",
			seed: "red Q\n\nblue Q\n", upload: "blue Q\n\nblue Q\n", quote: "Q", orphaned: true,
		},
		{
			name: "the first of two equal paragraphs changed",
			seed: "red Q\n\nred Q\n", upload: "blue Q\n\nred Q\n", quote: "Q", orphaned: true,
		},
		{
			name: "the first of two equal paragraphs changed between unique neighbours",
			seed: "a\n\nred Q\n\nb\n\nred Q\n", upload: "a\n\nblue Q\n\nb\n\nred Q\n", quote: "Q", markedIn: "blue Q",
		},
		{
			name:   "a repeated paragraph moved past a unique block that the longest common subsequence leaves out",
			seed:   "TBD.\n\n## Section\n\nWords five.\n\nTBD.\n\nFinal words.\n",
			upload: "## Section\n\nWords five.\n\nTBD. Changed.\n\nFinal words.\n\nTBD.\n", quote: "TBD.", occurrence: 1, orphaned: true,
		},
		{
			name: "a copy pasted before a unique block, after which the original stays",
			seed: "Status: open.\n\nDo thing 1.\n", upload: "Do thing 1.\n\nStatus: open.\n\nDo thing 1.\n", quote: "Do thing 1.",
		},
		{
			name:   "one of two equal lists in places their unique neighbours tell apart changed in place",
			seed:   "Unique words 4.\n\n- TBD\n- Same\n\n## Notes\n\n- TBD\n- Same\n",
			upload: "Unique words 4.\n\n- TBD\n- Same!\n\n## Notes\n\n- TBD\n- Same\n", quote: "TBD",
		},
		{
			name:   "the first of two equal paragraphs either side of a unique one, the second changed",
			seed:   "red Q\n\nUnique words.\n\nred Q\n",
			upload: "red Q\n\nUnique words.\n\nblue Q\n", quote: "Q",
		},
		{
			name:   "the second of two equal paragraphs either side of a unique one, changed",
			seed:   "red Q\n\nUnique words.\n\nred Q\n",
			upload: "red Q\n\nUnique words.\n\nblue Q\n", quote: "Q", occurrence: 1, markedIn: "blue Q",
		},
	})
}

func TestAnAnchoredCommentStaysOnItsTextOrIsOrphanedAfterAnUploadThatMovesTextOrAPeersSplit(t *testing.T) {
	t.Parallel()
	requireUploadRows(t, []uploadRow{
		{
			name:   "an item's paragraph whose copy sits deeper in its own changed item, the other item, which holds neither, deleted",
			seed:   "- Q\n\n  - Q\n\n  red\n- Z\n",
			upload: "- Q\n\n  - Q\n\n  red!\n", quote: "Q",
		},
		{
			name:   "the copy deeper in a changed item of its paragraph, the other item, which holds neither, deleted",
			seed:   "- Q\n\n  - Q\n\n  red\n- Z\n",
			upload: "- Q\n\n  - Q\n\n  red!\n", quote: "Q", occurrence: 1,
		},
		{
			name:   "an item's paragraph beside an item that holds its words below, the first item edited",
			seed:   "- TBD\n\n  a\n- x\n\n  - TBD\n",
			upload: "- TBD\n\n  a!\n- x\n\n  - TBD\n", quote: "TBD",
		},
		{
			name: "a paragraph beside a sibling whose words repeat deeper, its own equal deleted",
			seed: "Q\n\nS\n\nQ\n\n- S\n", upload: "Q\n\nS\n\n- S\n", quote: "Q",
		},
		{
			name: "a paragraph beside a sibling whose deeper copy's item changes, its own equal deleted",
			seed: "Q\n\nS\n\nQ\n\n- S\n\n  X\n", upload: "Q\n\nS\n\n- X\n", quote: "Q",
		},
		{
			name:   "a paragraph changed beside a sibling whose words repeat deeper, its old words again past that sibling",
			seed:   "red Q\n\nx\n\nred Q\n\n- x\n",
			upload: "blue Q\n\nx\n\nred Q\n\n- x\n", quote: "Q", markedIn: "blue Q",
		},
		{
			name:   "a paragraph's old words past a sibling whose words repeat deeper, the paragraph changed",
			seed:   "red Q\n\nx\n\nred Q\n\n- x\n",
			upload: "blue Q\n\nx\n\nred Q\n\n- x\n", quote: "Q", occurrence: 1,
		},
		{
			name:   "a changed quote beside a paragraph whose content its list also holds",
			seed:   "> Q\n>\n> - Q\n> - U\n> - red\n\nU\n\n> Other\n",
			upload: "> Q\n>\n> - Q\n> - U\n> - blue!\n\nU\n", quote: "Q",
		},
		{
			name: "a paragraph swapped with a quote of its words that changes",
			seed: "Q\n\n> Q\n>\n> x\n", upload: "> Q\n>\n> y\n\nQ\n", quote: "Q",
		},
		{
			name:   "a paragraph beside its words' two unique containers swapped across unique blocks that stay",
			seed:   "Q\n\n> Q\n\nA\n\nL\n\nB\n\n- Q\n\nQ\n",
			upload: "Q\n\n- Q\n\nA\n\nL\n\nB\n\n> Q\n\nQ\n", quote: "Q",
		},
		{
			name:   "the first of two equal paragraphs, the second moved past a unique one and a quote of their words inserted",
			seed:   "S\n\nS\n\nU\n",
			upload: "S\n\n> S\n\nU\n\nS\n", quote: "S", orphaned: true,
		},
		{
			name: "a repeated paragraph after a unique one, its equal before it deleted",
			seed: "X\n\nQ\n\nT\n\nQ\n", upload: "T\n\nQ\n", quote: "Q", occurrence: 1,
		},
		{
			name: "the first of two equal paragraphs a paragraph whose words repeat deeper moved past",
			seed: "S\n\nA\n\nA\n\n> S\n", upload: "A\n\nA\n\nS\n\n> S\n", quote: "A",
		},
		{
			name:   "an equal paragraph between two unique ones reversed",
			seed:   "Start\n\nP\n\nP\n\nP\n\nEnd\n",
			upload: "End\n\nP\n\nP\n\nP\n\nStart\n", quote: "P", occurrence: 1,
		},
		{
			name: "the first of two equal paragraphs either side of a unique one moved to the front",
			seed: "S\n\nU\n\nS\n", upload: "U\n\nS\n\nS\n", quote: "S", orphaned: true,
		},
		{
			name:   "the first of four equal paragraphs, a unique one among them moved to the front",
			seed:   "S\n\nS\n\nU\n\nS\n\nS\n",
			upload: "U\n\nS\n\nS\n\nS\n\nS\n", quote: "S",
		},
		{
			name: "a paragraph between two unique ones that cross, its words on both sides of them in the upload",
			seed: "U\n\nS\n\nV\n", upload: "S\n\nV\n\nU\n\nS\n", quote: "S", orphaned: true,
		},
		{
			name: "a repeated paragraph between two unique ones that swap",
			seed: "U\n\nS\n\nV\n\nS\n", upload: "V\n\nS\n\nU\n\nS\n", quote: "S", orphaned: true,
		},
	})

	t.Run("a resolved orphan, then the upload", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Q Q\n\nQ\n")
		comment := rig.comment(t, "On the last Q of the first paragraph.", "Q", new(1))
		first := *comment.Anchor.BlockID

		rig.edit(t, "delete the marked Q and the space before it",
			map[string]any{"op": "replace", "find": " Q", "occurrence": 0, "with": ""})
		rig.settle(t)
		rig.requireComment(t, "after the marked words were deleted", comment.ID,
			placement{quote: "Q", orphaned: true, block: new(first), anchorBlock: first})
		rig.post(t, "resolve the orphaned comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
		if markdown := rig.markdown(t); !strings.HasPrefix(markdown, "Q\n\nQ\n") {
			t.Fatalf("the document reads %q, want its two paragraphs to read Q", markdown)
		}
		rig.requireComment(t, "before the upload", comment.ID,
			placement{quote: "Q", orphaned: true, block: new(first), anchorBlock: first})

		rig.upload(t, "Q\n")

		if kept := rig.blockID(t, "Q"); kept != first {
			t.Fatalf("the uploaded Q holds the id %q, want %q, the first paragraph's", kept, first)
		}
		rig.requireComment(t, "after an upload whose one paragraph holds the resolved orphan's block id", comment.ID,
			placement{quote: "Q", orphaned: true, block: new(first), anchorBlock: first})
		rig.requireCleared(t, "after an upload whose one paragraph holds the resolved orphan's block id",
			"comments", comment.ID, "")
	})

	t.Run("a resolved row with an empty block id", func(t *testing.T) {
		for _, mark := range []struct {
			name string
			take func(t *testing.T, rig *anchorRig)
		}{
			{name: "its mark standing", take: func(t *testing.T, rig *anchorRig) {
				rig.edit(t, "edit the document elsewhere",
					map[string]any{"op": "replace", "find": "Outro.", "with": "Outro edited."})
			}},
			{name: "its mark gone", take: func(t *testing.T, rig *anchorRig) {
				rig.edit(t, "delete the marked words",
					map[string]any{"op": "replace", "find": "beta ", "with": ""})
				rig.edit(t, "write the quote back, unmarked, in a block of its own",
					map[string]any{"op": "insert", "markdown": "beta", "after": "end"})
			}},
		} {
			t.Run(mark.name, func(t *testing.T) {
				rig := newAnchorRig(t, testServerOptions{}, seedSplit)
				comment := rig.comment(t, "On beta.", "beta", nil)
				held := *comment.Anchor.BlockID
				rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				rig.settleNow(t)
				if _, err := rig.database.Pool.Exec(context.Background(),
					`update comments set anchor = jsonb_set(anchor, '{block_id}', '""'::jsonb) where id = $1`,
					comment.ID); err != nil {
					t.Fatalf("store the empty block id on the resolved comment: %v", err)
				}

				mark.take(t, rig)

				after := placement{quote: "beta", block: new("")}
				if mark.name == "its mark standing" {
					after = placement{quote: "beta", block: new(held), anchorBlock: held}
				}
				rig.requireComment(t, "after an edit refreshed the document", comment.ID, after)
				rig.requireCleared(t, "after an edit refreshed the document", "comments", comment.ID, "")
				if cleared := rig.clearEvents(t, comment.ID); len(cleared) != 0 {
					t.Errorf("the row's events record the clears %v, want none: an empty block id names no block", cleared)
				}

				report, err := rig.documents.BackfillAnchorBlocks(context.Background())
				if err != nil {
					t.Fatalf("run the anchor block backfill: %v", err)
				}
				if report.Comments != 0 {
					t.Errorf("the backfill pinned %d comments, want none: it pins a row only to the block holding its own mark", report.Comments)
				}
				rig.requireComment(t, "after the anchor block backfill", comment.ID, after)
				rig.requireCleared(t, "after the anchor block backfill", "comments", comment.ID, "")
			})
		}
	})

	t.Run("a mark across top-level blocks whose block goes", func(t *testing.T) {
		rig := newPeerAnchorRig(t, "Intro.\n\nOne two three four.\n\nOutro.\n")
		comment := rig.comment(t, "On the marked words.", "two three four", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitMarkedRunInThree(tree, "One ") })
		peer.barrier(t)
		rig.edit(t, "delete the first of the three blocks the mark runs across",
			map[string]any{"op": "delete", "block": held})
		rig.settleNow(t)

		rig.requireComment(t, "after the first of the three blocks the mark runs across was deleted",
			comment.ID, placement{quote: "three four"})
		rig.requireCleared(t, "after the first of the three blocks the mark runs across was deleted",
			"comments", comment.ID, held)

		rig.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "three four"), "after": "end"})
		rig.requireComment(t, "after a callout was written under the deleted block's id",
			comment.ID, placement{quote: "three four"})
	})

	t.Run("a mark across two paragraphs whose words an accept deletes", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedLong)
		comment, held, _ := rig.markAcrossTwoParagraphs(t)
		suggestion := rig.suggestion(t, "beta gamma delta", "omega", nil)

		rig.post(t, "accept the suggestion whose replacement deletes the marked words",
			"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})

		if joined := rig.blockID(t, "Alpha omega."); joined != held {
			t.Fatalf("the accept left the joined paragraph under %q, want the id %q of the paragraph the comment was made in", joined, held)
		}
		stood := placement{quote: "beta gamma", orphaned: true, block: new(held), anchorBlock: held}
		rig.requireComment(t, "at once after an accept deleted the marked words across two paragraphs",
			comment.ID, stood)
		rig.requireCleared(t, "at once after an accept deleted the marked words across two paragraphs",
			"comments", comment.ID, "")
		rig.settleNow(t)
		rig.requireComment(t, "after the settlement that followed the accept", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
		rig.requireClearedWithItsBlock(t, comment.ID, held, "beta gamma")
	})

	t.Run("a mark across two paragraphs whose words a peer deletes", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedLong)
		comment, held, peer := rig.markAcrossTwoParagraphs(t)

		peer.edit(t, dropMarkedRuns)
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		stood := placement{quote: "beta gamma", orphaned: true, block: new(held), anchorBlock: held}
		rig.requireComment(t, "after a peer deleted the marked words across two paragraphs and the settlement ran",
			comment.ID, stood)
		rig.requireCleared(t, "after a peer deleted the marked words across two paragraphs and the settlement ran",
			"comments", comment.ID, "")
		rig.requireOrphanStaysPut(t, comment.ID, stood)
		rig.requireClearedWithItsBlock(t, comment.ID, held, "beta gamma")
	})

	t.Run("a peer's split into a paragraph with no id, then a named version", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "") })
		peer.barrier(t)
		rig.post(t, "name a version of the document", "/api/v1/artifacts/"+rig.spec+"/versions",
			map[string]any{"summary": "Named before the settlement"})

		rig.requireComment(t, "after a named version written before the settlement", comment.ID,
			placement{quote: "beta"})
		rig.requireCleared(t, "after a named version written before the settlement",
			"comments", comment.ID, held)

		rig.settlePeerUpdates(t)
		minted := rig.blockID(t, "beta.")
		if minted == held {
			t.Fatalf("the settlement left the later half under the paragraph's own id %q", held)
		}
		rig.requireComment(t, "after the settlement stamped the later half", comment.ID,
			placement{quote: "beta", block: new(minted), anchorBlock: minted})
	})

	t.Run("a peer's split that repeats the id, then a named version", func(t *testing.T) {
		for _, half := range []struct {
			name, quote string
		}{{name: "the mark in the first half", quote: "Alpha"}, {name: "the mark in the second half", quote: "beta"}} {
			t.Run(half.name, func(t *testing.T) {
				rig := newPeerAnchorRig(t, seedShort)
				comment := rig.comment(t, "On "+half.quote+".", half.quote, nil)
				resolved := rig.comment(t, "Resolved on "+half.quote+".", half.quote, nil)
				rig.post(t, "resolve the comment", "/api/v1/comments/"+resolved.ID+"/resolve", map[string]any{})
				ask := rig.ask(t, "Is "+half.quote+" right?", half.quote)
				rig.post(t, "resolve the ask", "/api/v1/asks/"+ask.ID+"/resolve",
					map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
				held := *comment.Anchor.BlockID
				requireAll := func(when string, want placement) {
					rig.requireComment(t, when+" (open comment)", comment.ID, want)
					rig.requireComment(t, when+" (resolved comment)", resolved.ID, want)
					rig.requireAsk(t, when+" (closed ask)", ask.ID, want)
				}
				peer := rig.peer(t)

				peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", held) })
				peer.barrier(t)
				rig.post(t, "name a version of the document", "/api/v1/artifacts/"+rig.spec+"/versions",
					map[string]any{"summary": "Named before the settlement"})

				if half.quote == "Alpha" {
					requireAll("after a named version written before the repeat was repaired",
						placement{quote: "Alpha", block: new(held), anchorBlock: held})
					rig.settlePeerUpdates(t)
					requireAll("after the settlement repaired the repeat",
						placement{quote: "Alpha", block: new(held), anchorBlock: held})
					return
				}
				const beforeRepair = "after a named version written before the repeat was repaired"
				requireAll(beforeRepair, placement{quote: "beta"})
				rig.requireCleared(t, beforeRepair+" (open comment)", "comments", comment.ID, held)
				rig.requireCleared(t, beforeRepair+" (resolved comment)", "comments", resolved.ID, held)
				rig.requireCleared(t, beforeRepair+" (closed ask)", "asks", ask.ID, held)

				rig.settlePeerUpdates(t)
				repaired := rig.blockID(t, "beta.")
				if repaired == held {
					t.Fatalf("the settlement left the repeated id %q on the later half", held)
				}
				requireAll("after the settlement repaired the repeat",
					placement{quote: "beta", block: new(repaired), anchorBlock: repaired})
			})
		}
	})

	t.Run("a create inside a peer's repeat of the id, then the settlement", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		held := rig.blockID(t, "Alpha beta.")
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", held) })
		peer.barrier(t)
		if holders := blockHolders(t, rig.blocks(t), held); holders != 2 {
			t.Fatalf("%d live blocks hold the paragraph's id %q, want the two halves the peer left", holders, held)
		}
		created := createThreadComment(t, rig.handler, rig.key, map[string]any{
			"body": "On beta.", "anchor": map[string]any{"artifact": "spec", "quote": "beta"},
		}, "alice")

		if created.Anchor == nil || created.Anchor.BlockID != nil {
			t.Errorf("the create answers the anchor %+v, want one naming no block", created.Anchor)
		}
		if block, named := rig.eventAnchorBlock(t, "comment.created", created.ID); named {
			t.Errorf("the comment.created event names the block %q, want an anchor naming none", block)
		}
		rig.requireComment(t, "at once after a create on the second holder of a repeated id", created.ID,
			placement{quote: "beta"})
		rig.requireCleared(t, "at once after a create on the second holder of a repeated id",
			"comments", created.ID, "")

		rig.settlePeerUpdates(t)
		repaired := rig.blockID(t, "beta.")
		if repaired == held {
			t.Fatalf("the settlement left the repeated id %q on the later half", held)
		}
		rig.requireComment(t, "after the settlement repaired the repeat", created.ID,
			placement{quote: "beta", block: new(repaired), anchorBlock: repaired})
	})
}

func TestAnAnchoredCommentStaysOnItsTextOrIsOrphanedAfterAResolveABatchOrAnUpload(t *testing.T) {
	t.Parallel()

	t.Run("the block-id backfill's repair of a repeat", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", held) })
		peer.barrier(t)
		reports, err := rig.documents.BackfillBlockIDs(context.Background())
		if err != nil {
			t.Fatalf("run the block id backfill: %v", err)
		}
		for _, report := range reports {
			if report.Err != nil {
				t.Fatalf("backfill document %s: %v", report.ArtifactID, report.Err)
			}
		}

		repaired := rig.blockID(t, "beta.")
		if repaired == held {
			t.Fatalf("the backfill left the repeated id %q on the later half", held)
		}
		rig.requireComment(t, "at once after the block id backfill repaired the repeat", comment.ID,
			placement{quote: "beta", block: new(repaired), anchorBlock: repaired})
	})

	t.Run("a rebuild that writes no version", func(t *testing.T) {
		handler, database, broken := newBrokenTestServer(t)
		issue := createInteractionIssue(t, handler, "ANCH", "Anchor placement", seedShort)
		rig := &anchorRig{handler: handler, database: database, key: issue.Key, spec: issue.PrimaryArtifactID}
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		versions := rig.versions(t)

		broken.failNextLoad(rig.spec)
		rebuilt := rig.post(t, "rebuild the document from its latest version",
			"/api/v1/artifacts/"+rig.spec+"/rebuild", map[string]any{})
		if !strings.Contains(rebuilt.Body.String(), `"source_version":`) {
			t.Fatalf("the rebuild answered %s, want the report of a rebuild from the latest version", rebuilt.Body.String())
		}
		if after := rig.versions(t); after != versions {
			t.Fatalf("the rebuild left %d versions, want the %d it started from: it writes none", after, versions)
		}

		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after a rebuild that wrote no version", comment.ID, stood)
		rig.requireCleared(t, "after a rebuild that wrote no version", "comments", comment.ID, held)

		rig.edit(t, "write a callout under the rebuilt block's old id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		rig.requireComment(t, "after a callout was written under the rebuilt block's old id", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a resolved comment, a peer's split, then the upload", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.upload(t, "Intro.\n\nAlpha\n\nOutro.\n")

		if kept := rig.blockID(t, "Alpha"); kept != held {
			t.Fatalf("the uploaded Alpha holds the id %q, want %q, the paragraph's own", kept, held)
		}
		rig.requireComment(t, "after an upload that deleted the half holding the resolved comment's mark",
			comment.ID, placement{quote: "beta", block: new(held), anchorBlock: held})
		rig.requireCleared(t, "after an upload that deleted the half holding the resolved comment's mark",
			"comments", comment.ID, "")
	})

	t.Run("a peer's split, then the resolve before the settlement", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})

		stood := placement{quote: "beta", block: new("later-half"), anchorBlock: "later-half"}
		rig.requireComment(t, "at once after the resolve that followed a peer's split", comment.ID, stood)
		rig.settlePeerUpdates(t)
		rig.requireComment(t, "after the settlement that followed the resolve", comment.ID, stood)
	})

	t.Run("a plainly resolved suggestion, then a split", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedSplit)
		suggestion := rig.suggestion(t, "gamma", "delta", nil)
		rig.post(t, "resolve the suggestion without accepting or rejecting it",
			"/api/v1/comments/"+suggestion.ID+"/resolve", map[string]any{})

		rig.edit(t, "split the paragraph with the marked words wholly in the later half",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."})
		rig.settle(t)

		later := rig.blockID(t, "gamma.")
		rig.requireComment(t, "after a split that left the resolved suggestion's mark in the later half",
			suggestion.ID, placement{quote: "gamma", block: new(later), anchorBlock: later})
	})

	t.Run("a resolved comment, then a split", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedSplit)
		comment := rig.comment(t, "On gamma.", "gamma", nil)
		rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})

		rig.edit(t, "split the paragraph with the marked words wholly in the later half",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."})
		rig.settle(t)

		later := rig.blockID(t, "gamma.")
		rig.requireComment(t, "after a split that left the resolved comment's mark in the later half",
			comment.ID, placement{quote: "gamma", block: new(later), anchorBlock: later})
	})

	t.Run("a peer's split, then a server delete of the marked half", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.edit(t, "delete the half holding the mark", map[string]any{"op": "delete", "block": "later-half"})

		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "at once after the server deleted the half holding the mark", comment.ID, stood)
		rig.requireCleared(t, "at once after the server deleted the half holding the mark",
			"comments", comment.ID, held)
		rig.settleNow(t)
		rig.requireComment(t, "after the settlement that followed the delete", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a peer's split that repeats the id, then an edit that deletes the marked first half", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On Alpha.", "Alpha", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", held) })
		peer.barrier(t)
		rig.edit(t, "delete the first half, which holds the mark", map[string]any{"op": "delete", "find": "Alpha"})

		if later := rig.blockID(t, "beta."); later == held {
			t.Fatalf("the later half still holds the repeated id %q after the edit", held)
		}
		stood := placement{quote: "Alpha", orphaned: true}
		rig.requireComment(t, "at once after an edit deleted the half holding the mark", comment.ID, stood)
		rig.requireCleared(t, "at once after an edit deleted the half holding the mark",
			"comments", comment.ID, held)
		rig.settleNow(t)
		rig.requireComment(t, "after the settlement that followed the edit", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a peer's split that repeats the id, then an accept that replaces the marked first half", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On Alpha.", "Alpha", nil)
		held := *comment.Anchor.BlockID
		suggestion := rig.suggestion(t, "Alpha", calloutHolding("written-callout", "Replaced."), nil)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", held) })
		peer.barrier(t)
		rig.post(t, "accept the suggestion over the whole of the first half",
			"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})

		if later := rig.blockID(t, "beta."); later != held {
			t.Fatalf("the later half holds %q after the accept, want the id %q the peer's split left on it", later, held)
		}
		stood := placement{quote: "Alpha", orphaned: true, block: new(held), anchorBlock: held}
		rig.requireComment(t, "at once after an accept replaced the half holding the mark", comment.ID, stood)
		rig.requireCleared(t, "at once after an accept replaced the half holding the mark",
			"comments", comment.ID, "")
		rig.settleNow(t)
		rig.requireComment(t, "after the settlement that followed the accept", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a peer's split that repeats the id, then an accept that replaces the marked half", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		suggestion := rig.suggestion(t, "beta.", calloutHolding("written-callout", "Replaced."), nil)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", held) })
		peer.barrier(t)
		rig.post(t, "accept the suggestion over the whole of the later half",
			"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})

		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "at once after an accept replaced the half holding the mark", comment.ID, stood)
		rig.requireCleared(t, "at once after an accept replaced the half holding the mark",
			"comments", comment.ID, held)
		rig.settleNow(t)
		rig.requireComment(t, "after the settlement that followed the accept", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("one batch that splits and then deletes the marked half", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedSplit)
		comment := rig.comment(t, "On gamma.", "gamma.", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "split the paragraph and delete the marked half in one batch",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."},
			map[string]any{"op": "delete", "find": "gamma."})

		stood := placement{quote: "gamma.", orphaned: true}
		rig.requireComment(t, "after one batch split the paragraph and deleted the marked half",
			comment.ID, stood)
		rig.requireCleared(t, "after one batch split the paragraph and deleted the marked half",
			"comments", comment.ID, held)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("one batch that splits and then deletes the marked words", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{settle: time.Hour}, seedLong)
		comment := rig.comment(t, "On gamma.", "gamma", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "split the paragraph, then delete the marked words, in one batch",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."},
			map[string]any{"op": "delete", "find": "gamma "})

		later := rig.blockID(t, "delta.")
		if later == held {
			t.Fatalf("the later half holds the paragraph's own id %q, want the fresh id a split gives it", held)
		}
		stood := placement{quote: "gamma", orphaned: true, block: new(later), anchorBlock: later}
		rig.requireComment(t, "after one batch split the paragraph and deleted the marked words", comment.ID, stood)
		rig.requireCleared(t, "after one batch split the paragraph and deleted the marked words",
			"comments", comment.ID, "")
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a closed row whose marked words one batch moves into a new block and deletes", func(t *testing.T) {
		for _, closed := range []struct {
			name  string
			make  func(t *testing.T, rig *anchorRig) (string, string)
			read  func(t *testing.T, rig *anchorRig, id, when string, want placement)
			table string
		}{
			{name: "a resolved comment", table: "comments",
				make: func(t *testing.T, rig *anchorRig) (string, string) {
					comment := rig.comment(t, "On gamma.", "gamma", nil)
					rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
					return comment.ID, *comment.Anchor.BlockID
				},
				read: func(t *testing.T, rig *anchorRig, id, when string, want placement) {
					rig.requireComment(t, when, id, want)
				}},
			{name: "an ask no longer open", table: "asks",
				make: func(t *testing.T, rig *anchorRig) (string, string) {
					ask := rig.ask(t, "Is gamma right?", "gamma")
					rig.post(t, "resolve the ask", "/api/v1/asks/"+ask.ID+"/resolve",
						map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
					return ask.ID, *ask.Anchor.BlockID
				},
				read: func(t *testing.T, rig *anchorRig, id, when string, want placement) {
					rig.requireAsk(t, when, id, want)
				}},
		} {
			t.Run(closed.name, func(t *testing.T) {
				rig := newAnchorRig(t, testServerOptions{settle: time.Hour}, seedLong)
				id, held := closed.make(t, rig)

				rig.edit(t, "split the paragraph, then delete the marked words, in one batch",
					map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."},
					map[string]any{"op": "delete", "find": "gamma "})

				if later := rig.blockID(t, "delta."); later == held {
					t.Fatalf("the later half holds the paragraph's own id %q, want the fresh id a split gives it", held)
				}
				if first := rig.blockID(t, "Alpha"); first != held {
					t.Fatalf("the first half holds %q, want the paragraph's own id %q", first, held)
				}
				const when = "after one batch split the paragraph and deleted the closed row's marked words"
				closed.read(t, rig, id, when, placement{quote: "gamma", block: new(held), anchorBlock: held})
				rig.requireCleared(t, when, closed.table, id, "")
			})
		}
	})

	t.Run("one batch that deletes the anchored block and writes its id again", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "delete the anchored block and write its id again in one batch",
			map[string]any{"op": "delete", "block": held},
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})

		stood := placement{quote: "beta", orphaned: true, block: new(held), anchorBlock: held}
		rig.requireComment(t, "after one batch deleted the anchored block and wrote its id again",
			comment.ID, stood)
		rig.requireCleared(t, "after one batch deleted the anchored block and wrote its id again",
			"comments", comment.ID, "")
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("one batch that splits, deletes the first half and the marked words, then a callout under the first half's id", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{settle: time.Hour}, seedLong)
		comment := rig.comment(t, "On gamma.", "gamma", nil)
		held := *comment.Anchor.BlockID

		rig.edit(t, "split the paragraph, then delete its first half and the marked words, in one batch",
			map[string]any{"op": "replace", "find": "beta", "with": "beta\n\nExtra."},
			map[string]any{"op": "delete", "block": held},
			map[string]any{"op": "delete", "find": "gamma "})

		later := rig.blockID(t, "delta.")
		stood := placement{quote: "gamma", orphaned: true, block: new(later), anchorBlock: later}
		rig.requireComment(t, "after one batch split the paragraph and deleted its first half and the marked words",
			comment.ID, stood)
		rig.requireCleared(t, "after one batch split the paragraph and deleted its first half and the marked words",
			"comments", comment.ID, "")

		rig.edit(t, "write a callout under the deleted first half's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "gamma"), "after": "end"})
		rig.requireComment(t, "after a callout was written under the deleted first half's id", comment.ID, stood)
	})

	t.Run("a peer's rewrite under a new id, with the markdown unchanged", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		rig.edit(t, "insert an unopened question and a paragraph citing it",
			map[string]any{"op": "insert", "after": "end", "markdown": ":::ask{#q1}\nWhich way?\n:::\n\nThe paragraph cites #q1.\n"})
		var unopened int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from asks where block_artifact_id = $1 and block_id = 'q1'`, rig.spec).Scan(&unopened); err != nil {
			t.Fatalf("count the question before settlement: %v", err)
		}
		if unopened != 0 {
			t.Fatalf("before explicit settlement q1 has %d asks, want none", unopened)
		}
		var beforeMarkdown string
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, rig.spec).Scan(&beforeMarkdown); err != nil {
			t.Fatalf("read the latest stored Markdown before settlement: %v", err)
		}
		if live := rig.markdown(t); live != beforeMarkdown {
			t.Fatalf("before settlement the live Markdown is %q, want stored %q", live, beforeMarkdown)
		}
		var beforeEvent int64
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select coalesce(max(id), 0) from events where issue_key = $1`, rig.key).Scan(&beforeEvent); err != nil {
			t.Fatalf("read the event baseline before settlement: %v", err)
		}
		versions := rig.versions(t)
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return rewritePeerBlock(tree, "beta", "rewritten") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		if after := rig.versions(t); after != versions {
			t.Fatalf("the settlement left %d versions, want the %d it started from: the markdown did not change", after, versions)
		}
		var afterMarkdown, question string
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, rig.spec).Scan(&afterMarkdown); err != nil {
			t.Fatalf("read the latest stored Markdown after settlement: %v", err)
		}
		live := rig.markdown(t)
		if afterMarkdown != beforeMarkdown || live != beforeMarkdown {
			t.Fatalf("the no-version settlement changed the stored or live Markdown: stored %q, live %q, want %q",
				afterMarkdown, live, beforeMarkdown)
		}
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select id from asks where block_artifact_id = $1 and block_id = 'q1' and state = 'open'`, rig.spec).Scan(&question); err != nil {
			t.Fatalf("read q1 opened by the no-version settlement: %v", err)
		}
		if edges := questionEdges(t, rig.database, "artifact", rig.spec, question); edges != 1 {
			t.Errorf("the no-version settlement left %d document edges to q1, want one before any index drain", edges)
		}
		response := dispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v1/issues/"+rig.key+"/asks?state=all&document="+rig.spec+"&include_issue_open=1", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read q1's document backlink count: status=%d body=%s", response.Code, response.Body.String())
		}
		if counts := listedCounts(t, response.Body.Bytes(), []string{question})[question]; len(counts) != 1 || counts[0] != 1 {
			t.Errorf("q1's backlinks immediately after settlement = %v, want [1]", counts)
		}
		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after a settlement that wrote no version followed a peer's rewrite",
			comment.ID, stood)
		rig.requireCleared(t, "after a settlement that wrote no version followed a peer's rewrite",
			"comments", comment.ID, held)
		requireEventCarriesTheRowsAnchor(t, rig.database, "comment.anchor_refreshed",
			anchoredEventWrite{table: "comments", id: comment.ID, after: beforeEvent})
		requireOrphanedBefore(t, rig.database, "after the no-version settlement opened the cited question",
			"comment.anchor_refreshed", comment.ID, beforeEvent, false)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a peer's move of the mark, then a reopen", func(t *testing.T) {
		rig := newPeerAnchorRig(t, "Alpha passage.\n\nBravo passage.\n")
		comment := rig.comment(t, "On Alpha.", "Alpha", nil)
		into := rig.blockID(t, "Bravo passage.")
		rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return movePeerMark(tree, "Alpha", "Bravo") })
		peer.barrier(t)
		rig.post(t, "reopen the comment", "/api/v1/comments/"+comment.ID+"/reopen", map[string]any{})

		rig.requireComment(t, "after a reopen that followed a peer's move of the mark", comment.ID,
			placement{quote: "Alpha", block: new(into), anchorBlock: into})
		rig.requireCleared(t, "after a reopen that followed a peer's move of the mark",
			"comments", comment.ID, "")
		if block, named := rig.eventAnchorBlock(t, "comment.reopened", comment.ID); !named || block != into {
			t.Errorf("the comment.reopened event names the block %q (named %t), want the block %q the mark stands in",
				block, named, into)
		}
	})

	t.Run("a peer's deletion, the ask closed, then a callout under the id, for an ask", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		ask := rig.ask(t, "Is beta right?", "beta")
		held := *ask.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
		peer.barrier(t)
		rig.post(t, "answer the ask", "/api/v1/asks/"+ask.ID+"/answer", map[string]string{"text": "It is."})

		if read := rig.readAsk(t, ask.ID); read.State == "open" {
			t.Fatalf("the ask is still open after its answer: %+v", read.State)
		}
		rig.requireAsk(t, "after the answer and before the id was written again", ask.ID,
			placement{quote: "beta", block: new(held)})
		rig.requireCleared(t, "after the answer of an ask with no block of its own", "asks", ask.ID, "")

		peer.edit(t, func(tree *pmdoc.Node) error { return appendPeerMarkdown(tree, calloutHolding(held, "beta")) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		rig.requireAsk(t, "after the id was written again and the settlement ran", ask.ID,
			placement{quote: "beta", block: new(held), anchorBlock: held})
	})

	t.Run("resolve, delete, then a callout under the id, for an ask", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, seedShort)
		ask := rig.ask(t, "Is beta right?", "beta")
		held := *ask.Anchor.BlockID
		rig.post(t, "resolve the ask", "/api/v1/asks/"+ask.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})

		rig.edit(t, "delete the resolved ask's block", map[string]any{"op": "delete", "block": held})
		rig.requireAsk(t, "after the resolved ask's block was deleted", ask.ID, placement{quote: "beta"})
		rig.requireCleared(t, "after the resolved ask's block was deleted", "asks", ask.ID, held)

		rig.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		rig.requireAsk(t, "after a callout was written under the resolved ask's block id", ask.ID,
			placement{quote: "beta"})
	})

	t.Run("upload, red Q and blue Q", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "red Q\n\nblue Q\n")
		comment := rig.comment(t, "On the red Q.", "Q", new(0))

		rig.upload(t, "blue Q!\n")

		stood := placement{quote: "Q", orphaned: true}
		rig.requireComment(t, "after an upload that deleted the marked block while another holds the quote",
			comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("upload, two equal paragraphs", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Same.\n\nSame.\n")
		comment := rig.comment(t, "On the first Same.", "Same.", new(0))

		rig.upload(t, "Same.\n")

		stood := placement{quote: "Same.", orphaned: true}
		rig.requireComment(t, "after an upload over two paragraphs of equal text", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("an orphan first, then the upload", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Same. x\n\nSame.\n")
		comment := rig.comment(t, "On x.", "x", nil)
		first := *comment.Anchor.BlockID

		rig.edit(t, "delete the marked words", map[string]any{"op": "replace", "find": " x", "with": ""})
		rig.requireComment(t, "after the marked words were deleted", comment.ID,
			placement{quote: "x", orphaned: true, block: new(first), anchorBlock: first})

		rig.upload(t, "Same.\n")

		stood := placement{quote: "x", orphaned: true}
		rig.requireComment(t, "after an upload left the orphan's block no stand-in", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a peer's deletion, then the upload before the settlement", func(t *testing.T) {
		rig := newPeerAnchorRig(t, "Same. x\n\nSame.\n")
		comment := rig.comment(t, "On x.", "x", nil)
		peer := rig.peer(t)

		peer.edit(t, dropMarkedRuns)
		peer.barrier(t)
		rig.upload(t, "Same.\n")
		rig.settlePeerUpdates(t)

		stood := placement{quote: "x", orphaned: true}
		rig.requireComment(t, "after an upload that followed a peer's deletion of the marked words",
			comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("one id on two live blocks", func(t *testing.T) {
		rig := newPeerAnchorRig(t, "Same.\n\nSame. x\n")
		comment := rig.comment(t, "On x.", "x", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error {
			if err := repeatPeerBlockID(tree, "Same.", held); err != nil {
				return err
			}
			return dropMarkedRuns(tree)
		})
		peer.barrier(t)
		if holders := blockHolders(t, rig.blocks(t), held); holders != 2 {
			t.Fatalf("%d live blocks hold the id %q the comment records, want the two the peer left", holders, held)
		}
		rig.upload(t, "Same.\n")
		rig.settlePeerUpdates(t)

		stood := placement{quote: "x", orphaned: true}
		rig.requireComment(t, "after an upload over a document holding one id on two blocks",
			comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("a peer's split, then the upload before the settlement", func(t *testing.T) {
		rig := newPeerAnchorRig(t, seedShort)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.upload(t, "Intro.\n\nAlpha\n\nOutro.\n")
		rig.settlePeerUpdates(t)

		stood := placement{quote: "beta", orphaned: true}
		rig.requireComment(t, "after an upload that deleted the half holding the mark", comment.ID, stood)
		rig.requireCleared(t, "after an upload that deleted the half holding the mark",
			"comments", comment.ID, held)
		if cleared := rig.clearEvents(t, comment.ID); len(cleared) == 0 || cleared[len(cleared)-1] != held {
			t.Errorf("the row's events record the clears %v, want the last of them to name %q", cleared, held)
		}
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("two list items swapped", func(t *testing.T) {
		rig := newPeerAnchorRig(t, "- Alpha one\n\n  Alpha two\n- Bravo one\n\n  Bravo two\n")
		comment := rig.comment(t, "On the two paragraphs of the first item.", "one Alpha", nil)
		item := *comment.Anchor.BlockID
		peer := rig.peer(t)

		peer.edit(t, dropMarkedRuns)
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		if markdown := rig.markdown(t); markdown != "- Alpha\n\n  two\n- Bravo one\n\n  Bravo two\n" {
			t.Fatalf("the document reads %q after the peer deleted both marked runs", markdown)
		}
		rig.requireComment(t, "before the upload swapped the items", comment.ID,
			placement{quote: "one Alpha", orphaned: true, block: new(item), anchorBlock: item})

		rig.upload(t, "- Bravo one\n\n  Bravo two\n- Alpha\n\n  two\n")

		stood := placement{quote: "one Alpha", orphaned: true, block: new(item), anchorBlock: item}
		rig.requireComment(t, "after an upload swapped the two list items", comment.ID, stood)
		rig.requireCleared(t, "after an upload swapped the two list items", "comments", comment.ID, "")
	})

	for _, across := range []struct {
		name, blocks string
		holder       func(t *testing.T, rig *anchorRig) string
	}{
		{name: "two list items", blocks: "- Alpha one\n- Bravo two\n", holder: func(t *testing.T, rig *anchorRig) string {
			return rig.blockID(t, "- Alpha one")
		}},
		{name: "two table cells", blocks: "| Key | Value |\n| --- | --- |\n| Alpha one | Bravo two |\n", holder: func(t *testing.T, rig *anchorRig) string {
			for _, block := range *rig.blocks(t).Blocks {
				if block.Table == nil {
					continue
				}
				for _, row := range block.Table.Rows {
					if len(row.Cells) > 0 && row.Cells[0].Text == "Alpha one" {
						return row.ID
					}
				}
			}
			t.Fatalf("no table row of the document opens with the cell Alpha one")
			return ""
		}},
		{name: "two table rows", blocks: "| Key | Value |\n| --- | --- |\n| First | Alpha one |\n| Bravo two | Second |\n", holder: func(t *testing.T, rig *anchorRig) string {
			for _, block := range *rig.blocks(t).Blocks {
				if block.Table != nil {
					return block.ID
				}
			}
			t.Fatalf("the document holds no table block")
			return ""
		}},
	} {
		t.Run("upload, a quote across "+across.name, func(t *testing.T) {
			rig := newAnchorRig(t, testServerOptions{}, "Intro.\n\n"+across.blocks+"\nOutro.\n")
			comment := rig.comment(t, "On one Bravo.", "one Bravo", nil)
			holder := across.holder(t, rig)
			if held := *comment.Anchor.BlockID; held != holder {
				t.Fatalf("the create pinned the comment to the block %q, want the block %q holding both textblocks", held, holder)
			}

			rig.upload(t, "Intro, changed.\n\n"+across.blocks+"\nOutro.\n")

			rig.requireComment(t, "after an upload that changed only another paragraph", comment.ID,
				placement{quote: "one Bravo", block: new(holder), anchorBlock: holder})
		})
	}

	t.Run("upload, a list item between the two a quote crosses", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Intro.\n\n- Alpha one\n- Bravo two\n\nOutro.\n")
		comment := rig.comment(t, "On one Bravo.", "one Bravo", nil)
		list := *comment.Anchor.BlockID

		rig.upload(t, "Intro.\n\n- Alpha one\n- Between\n- Bravo two\n\nOutro.\n")

		rig.requireComment(t, "after an upload put an item between the two the quote crosses", comment.ID,
			placement{quote: "one Bravo", orphaned: true})
		rig.requireCleared(t, "after an upload put an item between the two the quote crosses",
			"comments", comment.ID, list)
	})

	t.Run("upload, the two items a quote crosses made one item of two paragraphs", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Intro.\n\n- Alpha one\n- Bravo two\n\nOutro.\n")
		comment := rig.comment(t, "On one Bravo.", "one Bravo", nil)

		rig.upload(t, "Intro, changed.\n\n- Alpha one\n\n  Bravo two\n\nOutro.\n")

		read := rig.readComment(t, comment.ID)
		if read.Anchor == nil || read.Anchor.BlockID == nil {
			t.Fatalf("after an upload made the two items one item of two paragraphs: the comment names no block, anchor %+v", read.Anchor)
		}
		item := *read.Anchor.BlockID
		requirePlacement(t, "after an upload made the two items one item of two paragraphs", read.Anchor,
			read.AnchorPosition, placement{quote: "one Bravo", block: new(item), anchorBlock: item})
	})

	t.Run("upload, the quote a mark crosses written anew inside one stand-in", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Intro.\n\n> # Head one\n>\n> Bravo two\n")
		comment := rig.comment(t, "On one Bravo.", "one Bravo", nil)
		held := *comment.Anchor.BlockID

		rig.upload(t, "Intro.\n\n> # Head\n>\n> Bravo two one Bravo\n")

		rig.requireComment(t, "after an upload wrote the quote anew inside the paragraph", comment.ID,
			placement{quote: "one Bravo", orphaned: true})
		rig.requireCleared(t, "after an upload wrote the quote anew inside the paragraph", "comments", comment.ID, held)
	})

	t.Run("upload, Q then Q", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Q then Q\n")
		comment := rig.comment(t, "On the first Q.", "Q", new(0))

		rig.upload(t, "Q\n")

		stood := placement{quote: "Q", orphaned: true}
		rig.requireComment(t, "after an upload of Q over a paragraph holding Q then Q", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("upload, a callout under the paragraph's id", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Q then Q\n")
		comment := rig.comment(t, "On the first Q.", "Q", new(0))
		held := *comment.Anchor.BlockID

		rig.upload(t, calloutHolding(held, "Q")+"\n")

		stood := placement{quote: "Q", orphaned: true}
		rig.requireComment(t, "after an upload wrote a callout under the paragraph's id", comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("upload, another typed block's id", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, calloutHolding("old", "Q")+"\n")
		comment := rig.comment(t, "On Q.", "Q", nil)
		paragraph := *comment.Anchor.BlockID

		rig.upload(t, calloutHolding("new", "Q")+"\n")

		rig.requireComment(t, "after an upload wrote a callout under another typed block's id",
			comment.ID, placement{quote: "Q", block: new(paragraph), anchorBlock: paragraph})
	})

	t.Run("upload, two changed and one added", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "red Q\n\nblue Q\n")
		comment := rig.comment(t, "On the red Q.", "Q", new(0))

		rig.upload(t, "blue Q!\n\nUnrelated.\n")

		stood := placement{quote: "Q", orphaned: true}
		rig.requireComment(t, "after an upload deleted one paragraph, changed the other and added a third",
			comment.ID, stood)
		rig.requireOrphanStaysPut(t, comment.ID, stood)
	})

	t.Run("upload, two adjacent paragraphs changed", func(t *testing.T) {
		rig := newAnchorRig(t, testServerOptions{}, "Alpha one.\n\nBeta two.\n")
		first := rig.comment(t, "On one.", "one", nil)
		second := rig.comment(t, "On two.", "two", nil)

		rig.upload(t, "Alpha one!\n\nBeta two!\n")

		firstStood := placement{quote: "one", orphaned: true}
		secondStood := placement{quote: "two", orphaned: true}
		rig.requireComment(t, "after an upload changed both paragraphs: the comment on one", first.ID, firstStood)
		rig.requireComment(t, "after an upload changed both paragraphs: the comment on two", second.ID, secondStood)
		rig.requireOrphanStaysPut(t, first.ID, firstStood)
		rig.requireOrphanStaysPut(t, second.ID, secondStood)
	})
}
