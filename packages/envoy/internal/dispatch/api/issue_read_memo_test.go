package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The issue read (GET /api/v1/issues/{key}) carries the issue's memo: its id and its words, each
// member the new issue page's In short draws, as the tree read's memo node carries them, so the
// page draws the memo's sentences from the issue read before any tree read has answered, and with
// the same words once one has. It reads the memo in its first batch, so it costs no round trip.

// memoSpec opens with its memo callout, then holds a paragraph and a requirement.
const memoSpec = ":::callout{#summary}\nThe page draws its first screen within two and a half seconds. " +
	"Each act shows its result within two hundred milliseconds. Nothing the page drew moves.\n:::\n\n" +
	"The paragraph after the memo.\n\n" +
	":::requirement{#r1}\nThe page draws its first screen within 2.5 s.\n:::\n"

// paragraphFirstSpec opens with a paragraph, with a callout after it: the walk marks no memo, since
// the issue's first child is the paragraph (docs' treeWalk.memoFirst).
const paragraphFirstSpec = "A paragraph opens this spec.\n\n" +
	":::callout{#later}\nA callout after the paragraph, which is no memo.\n:::\n"

// noCalloutSpec holds a heading, a paragraph and a requirement, and no callout.
const noCalloutSpec = "# The spec\n\nA paragraph and no callout.\n\n:::requirement{#r1}\nA requirement.\n:::\n"

// memoMembers are the members of the issue read's memo, each the member of the tree read's memo
// node of the same name: its id, its type, its words and their display tree, which the node carries
// for a caller that sent `Dispatch-Trees: 1` alone.
var memoMembers = []string{"id", "supertag", "text", "text_tree"}

// issueReadMemo is the memo member of the issue read of key as alice reads it, decoded, with
// `Dispatch-Trees: 1` where trees, and whether the answer holds the member.
func issueReadMemo(t *testing.T, handler http.Handler, key string, trees bool) (map[string]any, bool) {
	t.Helper()
	return decodedMemo(t, key, treesRequest(t, handler, "/api/v1/issues/"+key, trees))
}

// decodedMemo is the memo member of the issue read of key that response answers, decoded, and
// whether the answer holds the member.
func decodedMemo(t *testing.T, key string, response *httptest.ResponseRecorder) (map[string]any, bool) {
	t.Helper()
	var read map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the issue read of %s: %v: %s", key, err, response.Body.String())
	}
	raw, held := read["memo"]
	if !held {
		return nil, false
	}
	var memo map[string]any
	if err := json.Unmarshal(raw, &memo); err != nil {
		t.Fatalf("decode the memo of the issue read of %s: %v: %s", key, err, raw)
	}
	return memo, true
}

// treeReadMemo is the node the tree read of key answers as the issue's memo, as alice reads it:
// kind=callout takes the memo alone (the tree read's isMemo), and the node of that id is taken, as
// the read with no view answers it, decoded, with `Dispatch-Trees: 1` where trees. It answers
// false where kind=callout answers no memo.
func treeReadMemo(t *testing.T, handler http.Handler, key string, trees bool) (model.IssueTreeNode, map[string]any, bool) {
	t.Helper()
	var marked []model.IssueTreeNode
	for _, node := range treeRead(t, handler, key, "?kind="+treeKindMemo, "alice", false).Nodes {
		if node.Supertag == treeKindMemo && node.Role == treeRoleTree {
			marked = append(marked, node)
		}
	}
	switch len(marked) {
	case 0:
		return model.IssueTreeNode{}, nil, false
	case 1:
	default:
		t.Fatalf("kind=callout of %s answers %d memos, want one at most: %v", key, len(marked), marked)
	}
	response := treeResponse(t, handler, key, "", "alice", trees)
	if response.Code != http.StatusOK {
		t.Fatalf("read the tree of %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	var read struct {
		Nodes []map[string]any `json:"nodes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the tree read of %s: %v", key, err)
	}
	for _, node := range read.Nodes {
		if node["kind"] == marked[0].Kind && node["id"] == marked[0].ID {
			return marked[0], node, true
		}
	}
	t.Fatalf("the tree read of %s with no view holds no node %s:%s, which kind=callout answers as its memo", key, marked[0].Kind, marked[0].ID)
	return model.IssueTreeNode{}, nil, false
}

// requireNoIssueReadMemo fails unless the tree read of key marks no memo and the issue read of key,
// with and without `Dispatch-Trees: 1`, holds no memo member. callout is the block id of the one
// callout the tree read holds that is no memo, "" where it holds none.
func requireNoIssueReadMemo(t *testing.T, handler http.Handler, key, callout string) {
	t.Helper()
	if node, _, marked := treeReadMemo(t, handler, key, false); marked {
		t.Fatalf("kind=callout of %s answers the memo %s:%s, want none: this case proves nothing", key, node.Kind, node.ID)
	}
	callouts := treeRead(t, handler, key, "", "alice", false).supertagged(treeKindMemo)
	switch {
	case callout == "" && len(callouts) != 0:
		t.Fatalf("the tree read of %s holds the callouts %v, want none: this case proves nothing", key, callouts)
	case callout != "" && (len(callouts) != 1 || callouts[0].BlockID != callout):
		t.Fatalf("the tree read of %s holds the callouts %v, want the one callout #%s, which is no memo: this case proves nothing", key, callouts, callout)
	}
	for _, trees := range []bool{false, true} {
		if memo, held := issueReadMemo(t, handler, key, trees); held {
			memoJSON, _ := json.Marshal(memo)
			t.Errorf("the issue read of %s (trees=%t) holds the memo %s, want no memo member: the tree read marks none", key, trees, memoJSON)
		}
	}
}

// TestTheIssueReadsMemoIsTheTreeReadsMemoNode is row 1 of the issue read's memo: on an issue whose
// spec opens with a callout, each member of the issue read's memo is the same member of the node
// the tree read answers as the issue's memo, the first it answers among the issue's children, with
// and without `Dispatch-Trees: 1`, and the memo holds no other member: no `document`, whose
// position the tree read reads from the document.
func TestTheIssueReadsMemoIsTheTreeReadsMemoNode(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "MEMO")
	key := createDigestIssue(t, handler, database, "MEMO", "A spec that opens with its memo", memoSpec, false).Key
	for _, trees := range []bool{false, true} {
		node, want, marked := treeReadMemo(t, handler, key, trees)
		if !marked {
			t.Fatalf("kind=callout of %s answers no memo, want the spec's opening callout: this case proves nothing", key)
		}
		if node.Kind != refs.BlockNodeKind || node.Parent == nil || node.Parent.Kind != graphstore.KindIssue || node.Parent.ID != key {
			t.Fatalf("the tree read of %s answers the memo %s:%s under %v, want a block under the issue", key, node.Kind, node.ID, node.Parent)
		}
		whole := treeRead(t, handler, key, "", "alice", false)
		first := slices.IndexFunc(whole.Nodes, func(held model.IssueTreeNode) bool {
			return held.Parent != nil && held.Parent.Kind == graphstore.KindIssue && held.Parent.ID == key
		})
		if first < 0 || whole.Nodes[first].Kind != node.Kind || whole.Nodes[first].ID != node.ID {
			t.Fatalf("the tree read of %s answers %v first among the issue's children, want its memo %s:%s", key, whole.addresses(), node.Kind, node.ID)
		}
		if _, held := want["text_tree"]; held != trees {
			t.Fatalf("the tree read's memo node of %s (trees=%t) holds text_tree %t, want it held only for Dispatch-Trees: this case proves nothing", key, trees, held)
		}
		got, held := issueReadMemo(t, handler, key, trees)
		if !held {
			t.Fatalf("the issue read of %s (trees=%t) holds no memo, want the tree read's memo %s:%s", key, trees, node.Kind, node.ID)
		}
		for _, member := range memoMembers {
			gotValue, gotHeld := got[member]
			wantValue, wantHeld := want[member]
			if gotHeld != wantHeld || !reflect.DeepEqual(gotValue, wantValue) {
				gotJSON, _ := json.Marshal(gotValue)
				wantJSON, _ := json.Marshal(wantValue)
				t.Errorf("the issue read's memo of %s (trees=%t) holds %s %s (held %t), want the tree read's memo node's %s (held %t)",
					key, trees, member, gotJSON, gotHeld, wantJSON, wantHeld)
			}
		}
		for member := range got {
			if !slices.Contains(memoMembers, member) {
				t.Errorf("the issue read's memo of %s (trees=%t) holds the member %s, want only %v", key, trees, member, memoMembers)
			}
		}
	}
}

// TestTheIssueReadsMemoIsAbsentWithNoSpec is row 2: an issue made with no spec has no memo, and its
// issue read holds no memo member.
func TestTheIssueReadsMemoIsAbsentWithNoSpec(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "MEMO")
	requireNoIssueReadMemo(t, handler, createReferenceAPIIssue(t, handler, "MEMO").Key, "")
}

// TestTheIssueReadsMemoIsAbsentWhereAParagraphOpensTheSpec is row 3: on an issue whose spec opens
// with a paragraph and holds a callout after it, the tree read marks no memo, since the issue's
// first child is the paragraph (docs' treeWalk.memoFirst), and the issue read holds no memo member.
// The tree read holds the callout as a node, so a memo taken as the spec's first callout wherever it
// stands would hold one here.
func TestTheIssueReadsMemoIsAbsentWhereAParagraphOpensTheSpec(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "MEMO")
	key := createDigestIssue(t, handler, database, "MEMO", "A spec that opens with a paragraph", paragraphFirstSpec, false).Key
	requireNoIssueReadMemo(t, handler, key, "later")
}

// TestTheIssueReadsMemoIsAbsentWhereTheSpecHoldsNoCallout is row 4: on an issue whose spec holds no
// callout, the tree read marks no memo and the issue read holds no memo member.
func TestTheIssueReadsMemoIsAbsentWhereTheSpecHoldsNoCallout(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "MEMO")
	key := createDigestIssue(t, handler, database, "MEMO", "A spec with no callout", noCalloutSpec, false).Key
	requireNoIssueReadMemo(t, handler, key, "")
}

// TestTheIssueReadsMemoCostsNoRoundTrip: the issue read of an issue whose spec opens with a callout,
// which answers its memo, costs as many round trips as the read of the same kind of issue whose
// spec holds no callout: two, as TestIssueReadCostsTwoRoundTrips counts them, the first batch, which
// reads the memo, and the second, which reads the details of the issue's documents.
func TestTheIssueReadsMemoCostsNoRoundTrip(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{
		store: traced,
		// The caller's identity is resolved on the untraced pool, and a document's settlement waits
		// past the counts, as TestIssueReadCostsTwoRoundTrips holds them.
		identity: headerIdentity(database),
		settle:   time.Hour,
	})
	createReferenceAPIProject(t, handler, "MEMO")
	memo := createDigestIssue(t, handler, database, "MEMO", "A spec that opens with its memo", memoSpec, false).Key
	plain := createDigestIssue(t, handler, database, "MEMO", "A spec with no callout", noCalloutSpec, false).Key
	read := func(key string) ([]string, bool) {
		t.Helper()
		counter.take()
		response := countedIssueRead(t, handler, key)
		trips := counter.take()
		if response.Code != http.StatusOK {
			t.Fatalf("read the issue %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		_, held := decodedMemo(t, key, response)
		return trips, held
	}
	memoTrips, memoHeld := read(memo)
	plainTrips, plainHeld := read(plain)
	if !memoHeld || plainHeld {
		t.Fatalf("the read of %s holds a memo %t and the read of %s %t, want the first alone: this case proves nothing", memo, memoHeld, plain, plainHeld)
	}
	if len(memoTrips) != 2 || len(plainTrips) != 2 {
		t.Fatalf("the read of %s, which answers its memo, made %d round trips %v, and the read of %s, which holds none, %d %v: want two each",
			memo, len(memoTrips), memoTrips, plain, len(plainTrips), plainTrips)
	}
}
