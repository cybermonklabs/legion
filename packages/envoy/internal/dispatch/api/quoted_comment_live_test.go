package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAQuotedCommentLandsOnUnsettledText(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "hit beside ash\n\nhit beside oak\n\nPlace to type\n")
	version := r.read(t).pinnedVersion(t)
	peer := r.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children[2].Children[0].Text += " something new"
		return nil
	})
	peer.barrier(t)
	read := r.read(t)
	if !read.Unsettled || read.Version == nil || *read.Version != version {
		t.Fatalf("first read: unsettled=%t version=%v, want unsettled over version %d", read.Unsettled, read.Version, version)
	}
	a, _ := read.block(t, 0)
	b, second := read.block(t, 1)
	c, _ := read.block(t, 2)
	quote, suffix, _ := strings.Cut(second, " ")
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children[0], tree.Children[1] = tree.Children[1], tree.Children[0]
		return nil
	})
	peer.barrier(t)
	moved := r.read(t)
	requireSourceIDs(t, moved.Tree, []string{b, a, c})
	if !moved.Unsettled || moved.Version == nil || *moved.Version != version {
		t.Fatalf("read after moving the block: unsettled=%t version=%v, want unsettled over version %d", moved.Unsettled, moved.Version, version)
	}
	r.lands(t, r.issueRoute(), quotedToken("spec", quote, read.Token, quotedPlace(b, b, "", " "+suffix)), quotedMarkPiece{b, "", quote})
}

func TestAQuotedCommentOfAnIDTwoBlocksHoldIsRefusedBeforeTheSettlement(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n\nAnother paragraph\n")
	read := r.read(t)
	x, words := read.block(t, 0)
	y, _ := read.block(t, 1)
	peer := r.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error {
		// A paste without the editor's id plugin copies even the first paragraph's blockId.
		copy := *tree.Children[0]
		tree.Children = append([]*pmdoc.Node{&copy}, tree.Children...)
		return nil
	})
	peer.barrier(t)
	duplicates := r.read(t)
	requireSourceIDs(t, duplicates.Tree, []string{"", "", y})
	if !duplicates.Unsettled {
		t.Fatal("the browser's duplicate block is already in a stored version")
	}
	r.refuses(t, r.issueRoute(), quotedBody(quotedToken("spec", words, read.Token, quotedPlace(x, x, "", ""))),
		http.StatusConflict, "QUOTE_PLACE_AMBIGUOUS")
}
