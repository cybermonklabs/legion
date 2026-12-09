package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// requireAnsweredAlikeButTheTrees fails unless GET target answers the object at path with tree
// among its members under `Dispatch-Trees: 1`, and with no tree at all without the header, and
// unless the two answers hold the same members with the same values once every `<field>_tree`
// member is set aside. So a client that sends no header reads the object it read before the tree
// was added, and one that sends it reads that object and its trees.
func requireAnsweredAlikeButTheTrees(t *testing.T, handler http.Handler, target, path, tree string) {
	t.Helper()
	read := func(trees bool) map[string]any {
		raw, held := valueAt(t, treesRequest(t, handler, target, trees), path)
		if !held {
			t.Fatalf("GET %s (trees=%v) carries no %s", target, trees, path)
		}
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("GET %s (trees=%v): %s is %s, not an object", target, trees, path, raw)
		}
		return value
	}
	bare, shaped := read(false), read(true)
	if _, held := shaped[tree]; !held {
		t.Errorf("GET %s with the header carries no %s.%s", target, path, tree)
	}
	for member := range bare {
		if strings.HasSuffix(member, "_tree") {
			t.Errorf("GET %s without the header carries %s.%s", target, path, member)
		}
	}
	for member := range shaped {
		if strings.HasSuffix(member, "_tree") {
			delete(shaped, member)
		}
	}
	if !reflect.DeepEqual(bare, shaped) {
		t.Errorf("GET %s: %s is\n\t%v\nwithout the header and\n\t%v\nwith it, its trees set aside", target, path, bare, shaped)
	}
}

// An anchored comment's and an anchored ask's quote, and the words a reply quotes of a block, each
// carry their display tree beside them under `Dispatch-Trees: 1` alone: anchor.quote_tree on the
// issue's comment list, its thread page, one comment's read and /api/v2's read of it, and on the
// issue's ask list, its thread page, one ask's read and /api/v2's read of it; reply_block.quote_tree
// on the reply in the comment list, the thread page and both reads of the reply. An anchor's quote
// is read in the latest mode a document's text is read in, and a reply's quote in the mode of the
// post whose block it quotes, a comment's body mode. Without the header each answers the anchor and
// the reply block it answered before the tree was added: the same members, the same quote, block,
// version and address, and no tree.
func TestAQuoteCarriesItsDisplayTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, _, _ := newQuoteHandler(t)
	issue := createInteractionIssue(t, handler, "QUOTE", "Quote trees",
		"# Spec\n\nThe **plan** ships with QUOTE-1 on Friday.\n").Key
	comment := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Is this the plan?", "anchor": map[string]any{"artifact": "spec", "quote": "plan ships"}}, "alice"))
	ask := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Ship it on Friday?",
		"options":  []map[string]string{{"label": "Yes"}},
		"anchor":   map[string]any{"artifact": "spec", "quote": "QUOTE-1 on Friday"},
	}, "alice"))
	for _, test := range []struct{ name, target, path string }{
		{"the issue's comment list", "/api/v1/issues/" + issue + "/comments", "0.anchor"},
		{"the issue's comment thread page", "/api/v1/issues/" + issue + "/comments?order=activity", "threads.0.comment.anchor"},
		{"one comment's thread", "/api/v1/comments/" + comment, "comment.anchor"},
		{"one comment in /api/v2", "/api/v2/comments/" + comment, "anchor"},
		{"the issue's ask list", "/api/v1/issues/" + issue + "/asks", "0.anchor"},
		{"the issue's ask thread page", "/api/v1/issues/" + issue + "/asks?order=activity", "threads.0.anchor"},
		{"one ask", "/api/v1/asks/" + ask, "ask.anchor"},
		{"one ask in /api/v2", "/api/v2/asks/" + ask, "anchor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireDisplayTree(t, handler, test.target, test.path+".quote", test.path+".quote_tree")
			requireAnsweredAlikeButTheTrees(t, handler, test.target, test.path, "quote_tree")
		})
	}

	replies := createInteractionIssue(t, handler, "REPLY", "Reply quote trees", "A spec").Key
	quoted := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+replies+"/comments",
		map[string]any{"body": quotedTwice}, "alice"))
	reply := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+replies+"/comments",
		withQuote(map[string]any{"body": "On the second alpha.", "reply_to": quoted}, "reply_to_block", "b1", quotedWord, 1), "alice"))
	want := sameShape(t, pmdoc.DisplayJSON(quotedWord, pmdoc.DisplayBody))
	for _, test := range []struct{ name, target, path string }{
		{"the issue's comment list", "/api/v1/issues/" + replies + "/comments", "1.reply_block"},
		{"the issue's comment thread page", "/api/v1/issues/" + replies + "/comments?order=activity", "threads.0.replies.0.reply_block"},
		{"the reply's read", "/api/v1/comments/" + reply, "comment.reply_block"},
		{"the reply in /api/v2", "/api/v2/comments/" + reply, "reply_block"},
	} {
		t.Run("a reply's quote in "+test.name, func(t *testing.T) {
			got, held := valueAt(t, treesRequest(t, handler, test.target, true), test.path+".quote_tree")
			if !held {
				t.Fatalf("GET %s with the header carries no %s.quote_tree", test.target, test.path)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("GET %s: %s.quote_tree is\n\t%s\nwant the body mode's tree of %q\n\t%s", test.target, test.path, got, quotedWord, want)
			}
			requireAnsweredAlikeButTheTrees(t, handler, test.target, test.path, "quote_tree")
		})
	}
}

// Both API documents declare quote trees as optional nonnullable display-tree objects on the
// existing Anchor and ReplyBlockWithTrees schemas. The route assertions follow the same paths
// as the live quote reads above, including each version's different response envelope.
func TestQuoteTreesAreOptionalObjectsInBothAPIDocuments(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		node, _ := readOpenAPITreeOf(t, version)
		document := node.(map[string]any)
		paths := []struct{ pattern, tree string }{
			{"/api/v1/comments/{id}", "comment.anchor.quote_tree"},
			{"/api/v1/asks/{id}", "ask.anchor.quote_tree"},
			{"/api/v1/comments/{id}", "comment.reply_block.quote_tree"},
			{"/api/v1/messages/{id}", "message.reply_block.quote_tree"},
		}
		if version == apiV2 {
			paths = []struct{ pattern, tree string }{
				{"/api/v2/comments/{id}", "anchor.quote_tree"},
				{"/api/v2/asks/{id}", "anchor.quote_tree"},
				{"/api/v2/comments/{id}", "reply_block.quote_tree"},
				{"/api/v2/messages/{id}", "reply_block.quote_tree"},
			}
		}
		for _, path := range paths {
			requireTreeInAnswerSchema(t, document, path.pattern, path.tree)
		}
		for _, name := range []string{"Anchor", "ReplyBlockWithTrees"} {
			schema := openAPIAt(document, "components", "schemas", name)
			if schema == nil {
				t.Fatalf("components.schemas has no %s", name)
			}
			if slices.Contains(openAPIRequiredOf(t, name, schema), "quote_tree") {
				t.Errorf("%s requires quote_tree, which a read without the header omits", name)
			}
		}
	})
}

// Shaping enriches only a requested nonempty quote, and never fills a tree into the source
// anchor shared with a stored row or an event. The other paths keep the original pointer.
func TestAnchorQuoteTreeEnrichmentCopiesOnlyForANonemptyRequestedQuote(t *testing.T) {
	t.Parallel()
	anchor := &model.Anchor{Quote: "The quoted words."}
	reader := builtDisplayTrees(true)
	if got := withAnchorQuoteTree(anchor, nil); got != anchor {
		t.Fatal("shaping without trees copied the anchor")
	}
	if got := withAnchorQuoteTree(nil, reader); got != nil {
		t.Fatal("shaping a missing anchor made one")
	}
	empty := &model.Anchor{}
	if got := withAnchorQuoteTree(empty, reader); got != empty {
		t.Fatal("shaping an empty quote copied the anchor")
	}
	read := withAnchorQuoteTree(anchor, reader)
	if read == anchor {
		t.Fatal("shaping with trees kept the source anchor instead of a copy")
	}
	reader.resolve()
	if read.QuoteTree == nil {
		t.Fatal("the requested quote's tree was not filled into the read")
	}
	if want := pmdoc.DisplayJSON(anchor.Quote, pmdoc.DisplayLatest); !bytes.Equal(json.RawMessage(*read.QuoteTree), want) {
		t.Errorf("the quote's tree is %s, want %s", *read.QuoteTree, want)
	}
	if anchor.QuoteTree != nil {
		t.Fatal("shaping filled the read's tree into its source anchor")
	}
}
