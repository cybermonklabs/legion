package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeAdmits is the store's own rule for a node write (graphstore.CheckVisibilityAdmitted), over
// an id that names no finding of a lens, as no node a meaning graph serves is addressed by one.
func storeAdmits(nodeKind, visibility string) bool {
	return graphstore.CheckVisibilityAdmitted(nodeKind, "a-node-of-"+nodeKind, visibility) == nil
}

// storeAdmitsAuthorFor is storeAdmits with author admitted for nodeKind too, as a registry change
// that let that kind hold a node reserved for its author would make the store answer.
func storeAdmitsAuthorFor(nodeKind string) func(string, string) bool {
	return func(kind, visibility string) bool {
		return (kind == nodeKind && visibility == graphstore.VisibilityAuthor) || storeAdmits(kind, visibility)
	}
}

// TestNoMeaningGraphKindAdmitsAVisibilityItsGraphDoesNotLeaveOut holds the five meaning graphs
// (store.MeaningGraphKinds), the two bit graphs among them, to the store's visibilities
// (graphstore.Visibilities) and to its rule for a node write: no node kind a graph serves may be
// written at a visibility other than project unless that graph leaves the visibility out.
//
// Its controls change the rule's inputs as a later change could: author admitted for message,
// comment, block or comment_block names the graph that serves that kind; author admitted for
// message and left out by the message graph is answered empty; and a third visibility, which the
// store's rule passes for every kind, names each node kind of every graph.
func TestNoMeaningGraphKindAdmitsAVisibilityItsGraphDoesNotLeaveOut(t *testing.T) {
	t.Parallel()
	visibilities := graphstore.Visibilities()
	if splitting := meaningGraphsSplittingReaders(store.MeaningGraphKinds, visibilities, storeAdmits); len(splitting) != 0 {
		t.Errorf("the store takes visibilities that split a project's readers for node kinds that meaning graphs hold, and no graph leaves them out: %v", splitting)
	}

	for _, control := range []struct{ nodeKind, want string }{
		{"message", "message graph: message at author"},
		{"comment", "comment graph: comment at author"},
		{"block", "document graph: block at author"},
		{"comment_block", "comment graph: comment_block at author"},
	} {
		splitting := meaningGraphsSplittingReaders(store.MeaningGraphKinds, visibilities, storeAdmitsAuthorFor(control.nodeKind))
		if !slices.Equal(splitting, []string{control.want}) {
			t.Errorf("control: with author admitted for %s the answer is %v, want [%s]", control.nodeKind, splitting, control.want)
		}
	}

	leftOut := slices.Clone(store.MeaningGraphKinds)
	for index, graph := range leftOut {
		if graph.Key == "message" {
			leftOut[index].LeavesOut = []string{graphstore.VisibilityAuthor}
		}
	}
	if splitting := meaningGraphsSplittingReaders(leftOut, visibilities, storeAdmitsAuthorFor("message")); len(splitting) != 0 {
		t.Errorf("control: with author admitted for message and left out by the message graph the answer is %v, want none", splitting)
	}

	want := []string{
		"issue graph: issue at team",
		"ask graph: ask at team", "ask graph: ask_block at team",
		"message graph: message at team", "message graph: message_block at team",
		"document graph: artifact at team", "document graph: block at team",
		"comment graph: comment at team", "comment graph: comment_block at team",
	}
	if splitting := meaningGraphsSplittingReaders(store.MeaningGraphKinds, append(visibilities, "team"), storeAdmits); !slices.Equal(splitting, want) {
		t.Errorf("control: with a visibility team beside the store's the answer is %v, want %v", splitting, want)
	}
}
