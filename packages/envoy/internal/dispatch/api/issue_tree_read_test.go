package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// treeAnswer is one tree read: its answer, and its body as the server wrote it, for a search of
// what the answer holds anywhere.
type treeAnswer struct {
	model.IssueTreeRead
	body string
}

// treeRead reads GET /api/v1/issues/{key}/tree with query as login, as the dashboard reads it
// (`Dispatch-Trees: 1`) where trees is true, and fails on anything but 200.
func treeRead(t *testing.T, handler http.Handler, key, query, login string, trees bool) treeAnswer {
	t.Helper()
	response := treeResponse(t, handler, key, query, login, trees)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads the tree of %s%s: status=%d body=%s", login, key, query, response.Code, response.Body.String())
	}
	return treeAnswer{IssueTreeRead: decodeBody[model.IssueTreeRead](t, response), body: response.Body.String()}
}

// treeResponse is GET /api/v1/issues/{key}/tree with query as login, `Dispatch-Trees: 1` where trees.
func treeResponse(t *testing.T, handler http.Handler, key, query, login string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+key+"/tree"+query, nil)
	request.Header.Set("X-Dispatch-User", login)
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// nodesNamed is every node of read whose kind and id are those given, in its order.
func (read treeAnswer) nodesNamed(kind, id string) []model.IssueTreeNode {
	var nodes []model.IssueTreeNode
	for _, node := range read.Nodes {
		if node.Kind == kind && node.ID == id {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

// node is the one node of read of kind and id, and its index; it fails unless read holds exactly
// one.
func (read treeAnswer) node(t *testing.T, kind, id string) (model.IssueTreeNode, int) {
	t.Helper()
	held := read.nodesNamed(kind, id)
	if len(held) != 1 {
		t.Fatalf("the tree read of %s holds %d nodes %s:%s, want exactly one; it holds %v", read.Issue, len(held), kind, id, read.addresses())
	}
	return held[0], read.index(kind, id)
}

// index is where the node of kind and id stands in read, -1 where it holds none.
func (read treeAnswer) index(kind, id string) int {
	return slices.IndexFunc(read.Nodes, func(node model.IssueTreeNode) bool { return node.Kind == kind && node.ID == id })
}

// addresses is each node's `<kind>:<id>`, in order.
func (read treeAnswer) addresses() []string {
	addresses := make([]string, len(read.Nodes))
	for index, node := range read.Nodes {
		addresses[index] = node.Kind + ":" + node.ID
	}
	return addresses
}

// holdsTuple reports whether read answers the tuple of kind from one node to the other.
func (read treeAnswer) holdsTuple(kind string, from, to model.IssueTreeEnd) bool {
	return slices.ContainsFunc(read.Tuples, func(tuple model.IssueTreeTuple) bool {
		return tuple.Kind == kind && tuple.From == from && tuple.To == to
	})
}

// supertagged is every node of read whose supertag is supertag.
func (read treeAnswer) supertagged(supertag string) []model.IssueTreeNode {
	var nodes []model.IssueTreeNode
	for _, node := range read.Nodes {
		if node.Supertag == supertag {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

// treeEnd names a node as a tuple's end names it.
func treeEnd(kind, id string) model.IssueTreeEnd { return model.IssueTreeEnd{Kind: kind, ID: id} }

// TestTheTreeReadAnswersACriterionWithItsAuthorAndItsChain is c-criterion-page. An issue born
// converted holds a person's comment of two blocks, a message and an open ask, each block id taken
// from the item's own blocks read; a person writes a criterion in the issue's room under the
// comment's first block. The tree read answers one criterion node whose text is the text the room
// holds for it and, character for character, the block the person wrote, and whose author is that
// person; its authored_by tuple names the person, and no attribute of the node holds the person,
// which a planted copy of the attributes shows the search finds; following the parents the answer
// gives from the criterion reaches the comment's block, the comment and its words, and the issue;
// and ?view=spec answers the criterion as the query's, with its parent's id, supertag and first
// line naming the comment's first block.
//
// A requirement ra serving the criterion stands under it, and a check h1 and a plan node t1, each
// serving ra, stand under ra, and the failing result recorded on h1 under h1. A second criterion
// k2, a requirement rb serving the first criterion and rc serving the second, and one check h3
// whose serves names rb, ra and rc in that order: the tree read answers h3 once, with one id, one
// part_of and one rank, under rb, with one serves tuple to each requirement, and the serves tuples
// into each of the three reach that one id. A check serving a criterion and a requirement serving
// a check are each refused, by the schema's refusal of a pointer outside its declared targets. A
// write of each fragment of the room back through its document's upload - the spec, the
// Verification document and the plan, each read through its text read with one word of ra, h1 or
// t1 changed - leaves every parent and every serves tuple as it read.
func TestTheTreeReadAnswersACriterionWithItsAuthorAndItsChain(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")
	issue := createDigestIssue(t, handler, database, "CORE", "A criterion's chain", "The urgent asks come first.\n", false)
	const commentBody = "We want the urgent asks first.\n\nAnd we want them quickly."
	comment := decodeBody[writtenRecord](t, created(t, "a person's comment", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice"))).ID
	commentBlocks := criterionPageItemBlocks(t, handler, refs.ItemComment, comment)
	if len(commentBlocks) != 2 || commentBlocks[0].ID == "" || commentBlocks[0].Ref == "" {
		t.Fatalf("the comment %s's own blocks read answers %+v, want the two blocks it was written with, each with its id and reference", comment, commentBlocks)
	}
	blockRef := commentBlocks[0].Ref
	block := refs.ItemComment.BlockKind()
	blockNode := string(refs.ItemComment) + "/" + comment + "#" + commentBlocks[0].ID
	message := decodeBody[writtenRecord](t, created(t, "a person's message", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "The list must hold every urgent ask."}, "alice"))).ID
	messageBlocks := criterionPageItemBlocks(t, handler, refs.ItemMessage, message)
	if len(messageBlocks) != 1 || messageBlocks[0].ID == "" || messageBlocks[0].Ref == "" {
		t.Fatalf("the message %s's own blocks read answers %+v, want the one block it was written with, with its id and reference", message, messageBlocks)
	}
	createIssueAsk(t, handler, issue.Key, "Does the list hold answered asks?")
	const words = "I want the urgent asks first."
	// The block the person wrote: its directive line, its words and its fence.
	wrote := ":::criterion{#k1 parent=\"" + blockRef + "\"}\n" + words + "\n:::\n"
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": wrote}})
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	criterionNode := spec.address("k1")

	read := treeRead(t, handler, issue.Key, "", "alice", false)
	criteria := read.supertagged("criterion")
	if len(criteria) != 1 || criteria[0].ID != criterionNode {
		t.Fatalf("the tree read answers the criteria %+v, want the one node %s", criteria, criterionNode)
	}
	criterion := criteria[0]
	markdown := artifactTextOf(t, handler, spec.id)
	var held string
	for text, id := range blockIDsByText(t, handler, spec.id) {
		if id == "k1" {
			held = text
		}
	}
	if held == "" || criterion.Text != held || !strings.Contains(criterion.Text, words) {
		t.Errorf("the criterion's text is %q, want the text its room holds for it, %q, holding the person's words (the spec reads %q)", criterion.Text, held, markdown)
	}
	// Character for character: the node's text is the block the edit inserted, less its final line
	// ending, which a block's range of its document leaves out. A room that stored the block in
	// another spelling (an attribute dropped, moved or quoted otherwise, another fence) and answered
	// that spelling as the node's text passes the comparison above and fails this one.
	if want := strings.TrimSuffix(wrote, "\n"); criterion.Text != want {
		t.Errorf("the criterion's text is %q, want the text the person wrote, character for character, %q", criterion.Text, want)
	}
	if len(criterion.Author) != 1 || criterion.Author[0].Kind != "user" || criterion.Author[0].ID != "alice" {
		t.Errorf("the criterion's author is %+v, want alice, who wrote it", criterion.Author)
	}
	authored, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, criterionNode, []string{graphstore.TupleAuthoredBy})
	if err != nil {
		t.Fatalf("read the authored_by of %s: %v", criterionNode, err)
	}
	if len(authored) != 1 || authored[0].ToKind != graphstore.KindPerson || authored[0].ToID != "alice" {
		t.Errorf("the criterion %s holds the authored_by tuples %+v, want one to the person alice", criterionNode, authored)
	}
	personValue := func(attributes map[string]string) []string {
		var found []string
		for name, value := range attributes {
			if value == "alice" || value == "user:alice" || value == "person:alice" {
				found = append(found, name)
			}
		}
		return found
	}
	if found := personValue(criterion.Attributes); len(found) > 0 {
		t.Errorf("the criterion %s holds the person in the attributes %v, want the author in its authored_by tuple alone", criterionNode, found)
	}
	planted := map[string]string{"author": "alice"}
	for name, value := range criterion.Attributes {
		planted[name] = value
	}
	if found := personValue(planted); len(found) != 1 {
		t.Fatalf("the search finds %v in a copy of the attributes holding the planted author, want it found, so an empty answer is the node's", found)
	}

	if criterion.Parent == nil || criterion.Parent.Kind != block || criterion.Parent.ID != blockNode {
		t.Fatalf("the criterion stands under %+v, want the comment's first block %s:%s", criterion.Parent, block, blockNode)
	}
	var chain []string
	at := criterion
	for steps := 0; at.Parent != nil && steps < len(read.Nodes); steps++ {
		parent, index := read.node(t, at.Parent.Kind, at.Parent.ID)
		if index >= read.index(at.Kind, at.ID) {
			t.Errorf("the tree read answers %s:%s at %d, after its child %s:%s, want each parent first", parent.Kind, parent.ID, index, at.Kind, at.ID)
		}
		chain = append(chain, parent.Kind+":"+parent.ID)
		at = parent
	}
	want := []string{block + ":" + blockNode, graphstore.KindComment + ":" + comment, graphstore.KindIssue + ":" + issue.Key}
	if !slices.Equal(chain, want) {
		t.Fatalf("the criterion's chain of parents is %v, want %v", chain, want)
	}
	if said, _ := read.node(t, graphstore.KindComment, comment); said.Text != commentBody {
		t.Errorf("the comment the chain reaches says %q, want its words %q", said.Text, commentBody)
	}

	viewed := treeRead(t, handler, issue.Key, "?view=spec", "alice", false)
	inSpec, _ := viewed.node(t, refs.BlockNodeKind, criterionNode)
	if inSpec.Role != treeRoleQuery {
		t.Errorf("?view=spec answers the criterion as %q, want the query's", inSpec.Role)
	}
	if inSpec.Parent == nil || inSpec.Parent.Kind != block || inSpec.Parent.ID != blockNode ||
		inSpec.Parent.Supertag != block || inSpec.Parent.FirstLine != "We want the urgent asks first." {
		t.Errorf("?view=spec names the criterion's parent %+v, want the comment's first block %s with its supertag and first line", inSpec.Parent, blockNode)
	}

	// A requirement ra serving the criterion; a check h1 and a plan node t1, each serving ra; and one
	// failing result of h1, recorded through recordCheckResult (POST /api/v1/issues/{key}/results).
	owner := "/api/v1/issues/" + issue.Key
	specRef, verificationRef := "dispatch://"+issue.Key+"/spec", "dispatch://"+issue.Key+"/artifact/verification-md"
	k1Ref, k2Ref := refs.BlockRef(specRef, "k1"), refs.BlockRef(specRef, "k2")
	raRef, rbRef, rcRef := refs.BlockRef(specRef, "ra"), refs.BlockRef(specRef, "rb"), refs.BlockRef(specRef, "rc")
	const raWords, raChanged = "The list shows each urgent ask first.", "The list puts each urgent ask first."
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end",
		"markdown": ":::requirement{#ra serves=\"" + k1Ref + "\"}\n" + raWords + "\n:::\n"}})
	uploadDocument(t, handler, owner, "verification.md", checkServing("h1", raRef))
	uploadDocument(t, handler, owner, "plan.md", planTaskServing("t1", raRef))
	verification, plan := readDecisionDocument(t, database, issue.Key, "verification-md"), readDecisionDocument(t, database, issue.Key, "plan-md")
	recorded := recordResult(t, handler, issue.Key, resultBody("h1", "fail", headCommit, map[string]any{"failed": 1}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a failing result of h1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result
	if result.Verdict != "fail" {
		t.Fatalf("the result recorded on h1 reads the verdict %q, want fail", result.Verdict)
	}
	ra, rb, rc := spec.address("ra"), spec.address("rb"), spec.address("rc")
	h1, h3, t1 := verification.address("h1"), verification.address("h3"), plan.address("t1")
	chained := treeRead(t, handler, issue.Key, "", "alice", false)
	for _, placed := range []struct{ what, kind, id, parent string }{
		{"the requirement ra, which serves the criterion", refs.BlockNodeKind, ra, refs.BlockNodeKind + ":" + criterionNode},
		{"the check h1, which serves ra", refs.BlockNodeKind, h1, refs.BlockNodeKind + ":" + ra},
		{"the plan node t1, which serves ra", refs.BlockNodeKind, t1, refs.BlockNodeKind + ":" + ra},
		{"h1's failing result", graphstore.KindResult, result.ID, refs.BlockNodeKind + ":" + h1},
	} {
		if parent := criterionPageParent(chained, placed.kind, placed.id); parent != placed.parent {
			t.Errorf("the tree read of %s answers %s, %s:%s, under %s, want %s", issue.Key, placed.what, placed.kind, placed.id, parent, placed.parent)
		}
	}

	// A second criterion k2, under the message's block; rb serving the first criterion and rc the
	// second; and one check h3 whose serves names rb, ra and rc, in that written order.
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end",
		"markdown": ":::criterion{#k2 parent=\"" + messageBlocks[0].Ref + "\"}\nI want the answered asks last.\n:::\n\n" +
			":::requirement{#rb serves=\"" + k1Ref + "\"}\nThe list keeps each urgent ask above the rest.\n:::\n\n" +
			":::requirement{#rc serves=\"" + k2Ref + "\"}\nThe list ends with the answered asks.\n:::\n"}})
	uploadDocument(t, handler, owner, "verification.md", checkServing("h1", raRef)+"\n"+checkServing("h3", rbRef+" "+raRef+" "+rcRef))
	shared := treeRead(t, handler, issue.Key, "", "alice", false)
	sharedChecks := shared.nodesNamed(refs.BlockNodeKind, h3)
	if len(sharedChecks) != 1 {
		t.Fatalf("the tree read of %s answers the check h3 %s %d times, want once: %v", issue.Key, h3, len(sharedChecks), shared.addresses())
	}
	if sharedCheck := sharedChecks[0]; sharedCheck.Rank == nil || sharedCheck.Parent == nil || sharedCheck.Parent.Kind != refs.BlockNodeKind || sharedCheck.Parent.ID != rb {
		rank := "none"
		if sharedCheck.Rank != nil {
			rank = *sharedCheck.Rank
		}
		t.Errorf("the tree read of %s answers h3 %s under %+v with the rank %s, want it ranked under rb %s, the first requirement in the written order of its serves",
			issue.Key, h3, sharedCheck.Parent, rank, rb)
	}
	parts, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, h3, []string{graphstore.TuplePartOf})
	if err != nil {
		t.Fatalf("read the part_of of h3 %s: %v", h3, err)
	}
	if len(parts) != 1 || parts[0].ToKind != refs.BlockNodeKind || parts[0].ToID != rb {
		t.Errorf("h3 %s holds the part_of tuples %+v, want one, to rb %s", h3, parts, rb)
	}
	var servesOut []string
	for _, tuple := range shared.Tuples {
		if tuple.Kind == criterionPageServes && tuple.From == treeEnd(refs.BlockNodeKind, h3) {
			servesOut = append(servesOut, tuple.To.Kind+":"+tuple.To.ID)
		}
	}
	wantOut := []string{refs.BlockNodeKind + ":" + ra, refs.BlockNodeKind + ":" + rb, refs.BlockNodeKind + ":" + rc}
	slices.Sort(servesOut)
	slices.Sort(wantOut)
	if !slices.Equal(servesOut, wantOut) {
		t.Errorf("the tree read of %s answers the serves tuples out of h3 %v, want one to each of the three requirements %v", issue.Key, servesOut, wantOut)
	}
	for _, requirement := range []struct{ name, id string }{{"ra", ra}, {"rb", rb}, {"rc", rc}} {
		reached := criterionPageServing(shared, refs.BlockNodeKind, requirement.id)
		if slices.Index(reached, h3) < 0 || len(slices.DeleteFunc(slices.Clone(reached), func(id string) bool { return id != h3 })) != 1 {
			t.Errorf("the serves tuples into %s %s come from %v, want them to reach h3's one id %s once", requirement.name, requirement.id, reached, h3)
		}
	}

	// A check whose serves names the criterion, and a requirement whose serves names a check: the
	// schema refuses each pointer as outside its attribute's declared targets, with one refusal.
	var refusals []refusalAnswer
	for _, refused := range []struct{ what, slug, markdown, targets string }{
		{"a check serving the criterion k1", "verification-md", ":::check{#hx serves=\"" + k1Ref + "\" surface=\"cli\" run=\"go test ./...\"}\nA check of a criterion.\n:::\n",
			`a "criterion" block; it points only at requirement`},
		{"a requirement serving the check h1", "spec", ":::requirement{#rx serves=\"" + refs.BlockRef(verificationRef, "h1") + "\"}\nA requirement of a check.\n:::\n",
			`a "check" block; it points only at criterion, requirement`},
	} {
		status, refusal, body := criterionPageRefusal(t, handler, issue.Key, refused.slug, refused.markdown)
		if status != http.StatusBadRequest || refusal.Code == "" || !strings.Contains(refusal.Error, `attribute "serves"`) || !strings.Contains(refusal.Error, refused.targets) {
			t.Errorf("%s in %s of %s answered %d: %s, want 400 naming the serves attribute and %q, the schema's refusal of a pointer outside its declared targets",
				refused.what, refused.slug, issue.Key, status, body, refused.targets)
		}
		refusals = append(refusals, refusal)
	}
	if refusals[0].Code != refusals[1].Code {
		t.Errorf("the check serving a criterion is refused %s and the requirement serving a check %s, want the same refusal", refusals[0].Code, refusals[1].Code)
	}

	// The rendering of the issue's room, one fragment at a time: the spec, which holds every
	// criterion and requirement, the Verification document, which holds the checks, and the plan,
	// which holds the plan node. Each fragment is read through its document's text read, one word of
	// one of its nodes changes, and the rendering is written back through the document's upload.
	before := treeRead(t, handler, issue.Key, "", "alice", false)
	for _, refused := range []string{verification.address("hx"), spec.address("rx")} {
		if len(before.nodesNamed(refs.BlockNodeKind, refused)) != 0 {
			t.Errorf("the tree read of %s answers %s, which a refused write wrote", issue.Key, refused)
		}
	}
	parents, serves := criterionPagePlacement(before)
	wantServes := []string{
		refs.BlockNodeKind + ":" + ra + " serves " + refs.BlockNodeKind + ":" + criterionNode,
		refs.BlockNodeKind + ":" + rb + " serves " + refs.BlockNodeKind + ":" + criterionNode,
		refs.BlockNodeKind + ":" + rc + " serves " + refs.BlockNodeKind + ":" + spec.address("k2"),
		refs.BlockNodeKind + ":" + h1 + " serves " + refs.BlockNodeKind + ":" + ra,
		refs.BlockNodeKind + ":" + t1 + " serves " + refs.BlockNodeKind + ":" + ra,
		refs.BlockNodeKind + ":" + h3 + " serves " + refs.BlockNodeKind + ":" + ra,
		refs.BlockNodeKind + ":" + h3 + " serves " + refs.BlockNodeKind + ":" + rb,
		refs.BlockNodeKind + ":" + h3 + " serves " + refs.BlockNodeKind + ":" + rc,
	}
	slices.Sort(wantServes)
	if !slices.Equal(serves, wantServes) {
		t.Fatalf("the tree read of %s answers the serves tuples %v, want %v: the round trip below proves nothing", issue.Key, serves, wantServes)
	}
	for _, fragment := range []criterionPageFragment{
		{what: "the spec", artifactID: spec.id, name: "spec.md", block: "ra", node: ra, words: raWords, changed: raChanged},
		{what: "the Verification document", artifactID: verification.id, name: "verification.md", block: "h1", node: h1,
			words: "The check that proves it.", changed: "The check that shows it."},
		{what: "the plan", artifactID: plan.id, name: "plan.md", block: "t1", node: t1, words: "Do the work.", changed: "Do this work."},
	} {
		criterionPageRoundTrip(t, handler, issue.Key, fragment)
		after := treeRead(t, handler, issue.Key, "", "alice", false)
		if node, _ := after.node(t, refs.BlockNodeKind, fragment.node); !strings.Contains(node.Text, fragment.changed) {
			t.Errorf("%s reads %q once the room took the changed rendering of %s, want %q", fragment.block, node.Text, fragment.what, fragment.changed)
		}
		parentsAfter, servesAfter := criterionPagePlacement(after)
		for address, parent := range parents {
			if moved, held := parentsAfter[address]; !held || moved != parent {
				t.Errorf("once the room took the changed rendering of %s, the tree read of %s answers %s under %q (held %t), want %s, where it stood",
					fragment.what, issue.Key, address, moved, held, parent)
			}
		}
		for address := range parentsAfter {
			if _, held := parents[address]; !held {
				t.Errorf("once the room took the changed rendering of %s, the tree read of %s answers %s, which it did not answer before", fragment.what, issue.Key, address)
			}
		}
		if !slices.Equal(servesAfter, serves) {
			t.Errorf("once the room took the changed rendering of %s, the tree read of %s answers the serves tuples %v, want them as before, %v",
				fragment.what, issue.Key, servesAfter, serves)
		}
	}
}

// TestTheTreeReadAnswersARunThatChangedANodeOnceAsItsAuthorsContext: a comment alice writes under
// her run of the command bar holds a changed_by_run tuple to the run's interaction. Her tree read
// answers that interaction once, as context, with the comment's changed_by_run tuple, and the
// issue's node holds no changed_by_run of its own for that run; bob's read answers the comment and
// neither the interaction nor any tuple naming it.
func TestTheTreeReadAnswersARunThatChangedANodeOnceAsItsAuthorsContext(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	issue := createTestIssue(t, handler, "TRUN", "The issue a run comments on")
	run, err := directServer(deps).recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Which plan holds the rollback step?")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	runWindowAhead(t, database, run.ID)
	written := requestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The rollback step is in the plan."}, "alice", run.ID)
	if written.Code != http.StatusCreated {
		t.Fatalf("write the comment under the run: status=%d body=%s", written.Code, written.Body.String())
	}
	comment := decodeBody[writtenRecord](t, written).ID
	if count := changedByRunCount(t, database, graphstore.KindComment, comment, run.ID); count != 1 {
		t.Fatalf("the comment holds %d changed_by_run tuples to the run, want the one its write appended", count)
	}

	alice := treeRead(t, handler, issue, "", "alice", false)
	interaction, at := alice.node(t, graphstore.KindInteraction, run.ID)
	if interaction.Role != treeRoleContext {
		t.Errorf("alice's read answers the run as %q, want context", interaction.Role)
	}
	if _, commented := alice.node(t, graphstore.KindComment, comment); commented > at {
		t.Errorf("alice's read answers the run at %d before the comment at %d, want the context after the tree", at, commented)
	}
	runEnd := treeEnd(graphstore.KindInteraction, run.ID)
	if !alice.holdsTuple(graphstore.TupleChangedByRun, treeEnd(graphstore.KindComment, comment), runEnd) {
		t.Errorf("alice's read holds the tuples %+v, want the comment's changed_by_run to the run", alice.Tuples)
	}
	if alice.holdsTuple(graphstore.TupleChangedByRun, treeEnd(graphstore.KindIssue, issue), runEnd) {
		t.Errorf("alice's read answers a changed_by_run from the issue's node to the run")
	}
	if count := changedByRunCount(t, database, graphstore.KindIssue, issue, run.ID); count != 0 {
		t.Errorf("the issue's node holds %d changed_by_run tuples to the run, want none: the read derives it from the comment's own", count)
	}

	bob := treeRead(t, handler, issue, "", "bob", false)
	bob.node(t, graphstore.KindComment, comment)
	if held := bob.nodesNamed(graphstore.KindInteraction, run.ID); len(held) > 0 || strings.Contains(bob.body, run.ID) {
		t.Errorf("bob's read answers alice's run: nodes %+v, or its id in the body %s", held, bob.body)
	}
}

// TestTheTreeReadAnswersARunsWholeQuestion: alice asks the command bar a question of 296
// characters, longer than the 240 runes an edge's excerpt of a run holds (refs' excerptRunes), and
// writes a comment under that run. Her tree read answers the run's interaction node with the
// question whole as its text, as a read of the run's own address answers it (spec requirement
// r-interaction: an edge's excerpt alone cuts a run's words), while the comment's changed_by_run
// edge in GET /api/v1/references still shows the head of the question, cut. Else it prints
// `alice's tree read answers the run's text <text>, want its whole question <words>`.
func TestTheTreeReadAnswersARunsWholeQuestion(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	issue := createTestIssue(t, handler, "TRUNW", "The issue a long question comments on")
	const words = "Which plan holds the rollback step, and which of its checks proves that the rollback leaves every document of the issue " +
		"as its last approved version stood, with each requirement's checks counted again, each result recorded against the words its " +
		"check held then, and no comment of the thread lost?"
	run, err := directServer(deps).recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "alice"}, "", words)
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	runWindowAhead(t, database, run.ID)
	written := requestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The rollback step is in the plan."}, "alice", run.ID)
	if written.Code != http.StatusCreated {
		t.Fatalf("write the comment under the run: status=%d body=%s", written.Code, written.Body.String())
	}
	comment := decodeBody[writtenRecord](t, written).ID

	// The edge at the run, which every read of references shows, cuts the question: this case
	// proves nothing where it does not.
	references := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references?from="+url.QueryEscape("dispatch://"+issue+"/comment/"+comment), nil, "alice")
	if references.Code != http.StatusOK {
		t.Fatalf("read the comment's references: status=%d body=%s", references.Code, references.Body.String())
	}
	var excerpt string
	for _, edge := range decodeBody[model.GraphReferences](t, references).Edges {
		if edge.Kind == graphstore.TupleChangedByRun && edge.Node.Kind == graphstore.KindInteraction && edge.Excerpt != nil {
			excerpt = edge.Excerpt.Text
		}
	}
	if excerpt == "" || excerpt == words || !strings.HasPrefix(words, excerpt) {
		t.Fatalf("the comment's changed_by_run edge shows the run's excerpt %q, want the head of its question, cut short of its %d characters: this case proves nothing",
			excerpt, len(words))
	}

	alice := treeRead(t, handler, issue, "", "alice", false)
	interaction, _ := alice.node(t, graphstore.KindInteraction, run.ID)
	if interaction.Role != treeRoleContext || interaction.Text != words {
		t.Errorf("alice's tree read answers the run's text %q as %q, want its whole question %q as context", interaction.Text, interaction.Role, words)
	}
}

// TestTheTreeReadAnswersAPostsEditAndDeleteMarks: on an issue born converted, whose read answers
// from its head rows, and on one that has not converted, alice writes three comments; she edits
// the first and deletes the second. The tree read with no view answers the edited comment with
// edited_at, the time the edit answered, and no delete mark; the deleted one with deleted_at and
// deleted_by as the delete answered them, and no text; and the third with none of the three, as
// the read of the post carries them (model.GraphNode, R2: the read answers each node with its
// values). Else it prints `<case>: the tree read answers the <comment> comment's marks
// edited_at <a>, deleted_at <b>, deleted_by <c>, want <...>`.
func TestTheTreeReadAnswersAPostsEditAndDeleteMarks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "MARK")
	for _, unconverted := range []bool{false, true} {
		what := fmt.Sprintf("an issue converted %t", !unconverted)
		issue := createDigestIssue(t, handler, database, "MARK", "Marks of "+what, ":::requirement{#r1}\nThe list shows urgent asks first.\n:::\n", unconverted)
		edited, _ := personComment(t, handler, database, issue.Key, "The first words.")
		patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+edited, map[string]any{"body": "The corrected words."}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("%s: edit the comment %s: status=%d body=%s", what, edited, patched.Code, patched.Body.String())
		}
		editedAt := decodeBody[model.Comment](t, patched).EditedAt
		if editedAt == nil {
			t.Fatalf("%s: the edit of %s answers no edited_at: this case proves nothing", what, edited)
		}
		wantEdited, err := time.Parse(time.RFC3339Nano, *editedAt)
		if err != nil {
			t.Fatalf("%s: read the edit's edited_at %q: %v", what, *editedAt, err)
		}
		deleted, _ := personComment(t, handler, database, issue.Key, "Words to take back.")
		gone := deleteThreadComment(t, handler, deleted, "alice")
		if gone.DeletedAt == nil || gone.DeletedBy == nil {
			t.Fatalf("%s: the delete of %s answers deleted_at %v and deleted_by %v: this case proves nothing", what, deleted, gone.DeletedAt, gone.DeletedBy)
		}
		standing, _ := personComment(t, handler, database, issue.Key, "Words that stand.")

		read := treeRead(t, handler, issue.Key, "", "alice", false)
		for _, want := range []struct {
			name, id  string
			editedAt  *time.Time
			deletedAt *time.Time
			deletedBy *model.Actor
		}{
			{"edited", edited, &wantEdited, nil, nil},
			{"deleted", deleted, nil, gone.DeletedAt, gone.DeletedBy},
			{"standing", standing, nil, nil, nil},
		} {
			node, _ := read.node(t, graphstore.KindComment, want.id)
			sameTime := func(got, want *time.Time) bool {
				return got == nil && want == nil || got != nil && want != nil && got.Equal(*want)
			}
			sameActor := func(got, want *model.Actor) bool {
				return got == nil && want == nil || got != nil && want != nil && got.Kind == want.Kind && got.ID == want.ID
			}
			if !sameTime(node.EditedAt, want.editedAt) || !sameTime(node.DeletedAt, want.deletedAt) || !sameActor(node.DeletedBy, want.deletedBy) {
				t.Errorf("%s: the tree read answers the %s comment's marks edited_at %v, deleted_at %v, deleted_by %v, want %v, %v, %v",
					what, want.name, node.EditedAt, node.DeletedAt, node.DeletedBy, want.editedAt, want.deletedAt, want.deletedBy)
			}
			if want.name == "deleted" && node.Text != "" {
				t.Errorf("%s: the tree read answers the deleted comment's text %q, want none", what, node.Text)
			}
		}
	}
}

// TestTheKindReadAnswersAChangeOnADecisionTheSkeletonDoesNotOpen: an issue born converted holds
// notes.md, a document the skeleton does not open (R8), and its decision d1; alice comments on the
// decision's words, a Change. The read with no view answers the Change, as a node of the tree
// under the issue, and no node of d1. The read with kind=comment, and with kind=comment and
// kind=decision, take the Change out of that skeleton (R30): no node either answers can bring a
// comment on d1's text in, since neither holds d1. Else it prints `<query> of <key> answers no
// Change <id>, which the read with no view answers`.
func TestTheKindReadAnswersAChangeOnADecisionTheSkeletonDoesNotOpen(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CHNG")
	issue := createDigestIssue(t, handler, database, "CHNG", "A decision in notes", ":::requirement{#r1}\nThe list shows urgent asks first.\n:::\n", false)
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The notes.\n\n:::decision{#d1}\nWe ship the urgent list first.\n:::\n").Artifact.ID
	change := createBlockAnchoredComment(t, handler, issue.Key, map[string]any{"artifact": notes, "quote": "urgent list", "block_id": "d1"}).ID
	decision := blockKeyOf(t, database, notes) + "#d1"

	whole := treeRead(t, handler, issue.Key, "", "alice", false)
	if held := whole.nodesNamed(graphstore.KindComment, change); len(held) != 1 || len(whole.nodesNamed(refs.BlockNodeKind, decision)) != 0 {
		t.Fatalf("the read with no view of %s answers the Change %s %d times and the decision %s %d times, want the Change once and no node of the decision: this case proves nothing",
			issue.Key, change, len(held), decision, len(whole.nodesNamed(refs.BlockNodeKind, decision)))
	}
	for _, query := range []string{"?kind=comment", "?kind=comment&kind=decision"} {
		read := treeRead(t, handler, issue.Key, query, "alice", false)
		held := read.nodesNamed(graphstore.KindComment, change)
		if len(held) != 1 {
			t.Errorf("%s of %s answers no Change %s, which the read with no view answers: it answers %v", query, issue.Key, change, read.addresses())
			continue
		}
		if held[0].Role != treeRoleTree {
			t.Errorf("%s of %s answers the Change %s as %q, want a node of the tree, as a kind it names", query, issue.Key, change, held[0].Role)
		}
	}
}

// TestTheTreeReadAnswersTheCatalogueNodesItsTuplesNameAsContext: a pre-mortem lens on a requirement
// and the requirement's constrained_by to a constraint of the catalogue. The tree read with no view
// answers the lens as a node of the tree and, as context, the pre-mortem lens_kind and that
// constraint, each with its has_kind or constrained_by tuple; the pre-mortem kind's own source
// constraint, which only that context node names, is answered nowhere, and neither is a constraint
// nothing the tree holds names.
func TestTheTreeReadAnswersTheCatalogueNodesItsTuplesNameAsContext(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	ctx := context.Background()
	lens := rig.invoke(rig.requirement, graphstore.LensKindPreMortem, "alice", nil)
	addKind := func(id string) string {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		source, err := graphstore.AddLensKind(ctx, tx, graphstore.LensKind{
			ID: id, Words: "The kind " + id + ".", Source: "The standard of " + id, Reference: "section 1",
		}, time.Now().UTC())
		if err != nil {
			t.Fatalf("add the lens kind %s: %v", id, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the lens kind %s: %v", id, err)
		}
		return source
	}
	named, unnamed := addKind("tree-read-named"), addKind("tree-read-unnamed")
	succeeded(t, "the requirement's constrained_by to a constraint of the catalogue", rig.post(nodePath(rig.requirementNode, "pointers"),
		map[string]any{"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": "dispatch://constraint/" + named}, "alice"))
	catalogue, err := refs.LensCatalogue(ctx, rig.database.Pool, model.Actor{})
	if err != nil {
		t.Fatalf("read the lens catalogue: %v", err)
	}
	var source string
	for _, kind := range catalogue {
		if kind.ID == graphstore.LensKindPreMortem && len(kind.Sources) == 1 {
			source = kind.Sources[0].ID
		}
	}
	if source == "" {
		t.Fatalf("the catalogue names no source constraint of %s: %+v", graphstore.LensKindPreMortem, catalogue)
	}

	read := treeRead(t, rig.handler, rig.issue, "", "alice", false)
	if node, _ := read.node(t, graphstore.KindLens, lens.ID); node.Role != treeRoleTree {
		t.Errorf("the lens is answered as %q, want a node of the tree", node.Role)
	}
	kind, _ := read.node(t, graphstore.KindLensKind, graphstore.LensKindPreMortem)
	constraint, _ := read.node(t, graphstore.KindConstraint, named)
	for _, context := range []model.IssueTreeNode{kind, constraint} {
		if context.Role != treeRoleContext || context.Parent != nil {
			t.Errorf("%s:%s is answered as %q under %+v, want context under none", context.Kind, context.ID, context.Role, context.Parent)
		}
	}
	if !read.holdsTuple(graphstore.TupleHasKind, treeEnd(graphstore.KindLens, lens.ID), treeEnd(graphstore.KindLensKind, graphstore.LensKindPreMortem)) {
		t.Errorf("the read holds no has_kind from the lens to its kind: %+v", read.Tuples)
	}
	if !read.holdsTuple(graphstore.TupleConstrainedBy, treeEnd(refs.BlockNodeKind, rig.requirementNode), treeEnd(graphstore.KindConstraint, named)) {
		t.Errorf("the read holds no constrained_by from the requirement to its constraint: %+v", read.Tuples)
	}
	for name, id := range map[string]string{"the pre-mortem kind's source": source, "a constraint nothing names": unnamed} {
		if held := read.nodesNamed(graphstore.KindConstraint, id); len(held) > 0 || strings.Contains(read.body, id) {
			t.Errorf("the read answers %s, %s, which no node of the tree names: %+v", name, id, held)
		}
	}
	for _, node := range read.Nodes {
		if node.Kind == graphstore.KindLensKind && node.ID != graphstore.LensKindPreMortem {
			t.Errorf("the read answers the lens_kind %s, which no node of the tree names", node.ID)
		}
	}
}

// TestTheTreeReadAnswersEachTypedBlockOnceWithItsDocument: on an issue that has not converted, a
// requirement of its spec set proposed and a check of its Verification document set overtaken are
// each answered once, under the parent the walk gives it, with its state, its visibility, the time
// it was made, the text_tree the blocks read answers for it, and a document member naming its
// document and its position in the blocks read's list; no prose block of either document is
// answered, and the issue answers converted false, no tree and its documents' ids.
func TestTheTreeReadAnswersEachTypedBlockOnceWithItsDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")
	const specProse, checksProse = "A paragraph of the spec's prose.", "A paragraph of the checks' prose."
	issue := createDigestIssue(t, handler, database, "CORE", "Unconverted", specProse+"\n\n:::requirement{#r1}\nThe list comes first.\n:::\n", true)
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checksProse+"\n\n"+checkServing("c1", "dispatch://"+issue.Key+"/spec#b-r1"))
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	checks := readDecisionDocument(t, database, issue.Key, verification.Artifact.Slug)
	for address, state := range map[string]string{spec.address("r1"): graphstore.StateProposed, checks.address("c1"): graphstore.StateOvertaken} {
		succeeded(t, "set "+address+" "+state, dispatchRequest(t, handler, http.MethodPost,
			"/api/v1/issues/"+issue.Key+"/nodes/"+url.PathEscape(address)+"/state", map[string]any{"state": state}, "alice"))
	}
	walk, err := docs.WalkIssueTree(ctx, database.Pool, issue.Key, refs.TreeCut{})
	if err != nil {
		t.Fatalf("walk the tree of %s: %v", issue.Key, err)
	}
	walkParent := map[string]refs.Target{}
	for _, node := range walk.Nodes {
		walkParent[node.ID] = node.Parent
	}

	read := treeRead(t, handler, issue.Key, "", "alice", true)
	if read.Converted || read.Tree != nil || read.Documents == nil || read.Documents.Spec == nil || *read.Documents.Spec != spec.id ||
		read.Documents.Verification == nil || *read.Documents.Verification != verification.Artifact.ID {
		t.Errorf("the unconverted issue answers converted %t, tree %v and documents %+v, want false, none, and its spec %s and Verification %s",
			read.Converted, read.Tree, read.Documents, spec.id, verification.Artifact.ID)
	}
	for _, typed := range []struct {
		document decisionDocument
		slug     string
		block    string
		state    string
	}{
		{spec, "spec", "r1", graphstore.StateProposed},
		{checks, verification.Artifact.Slug, "c1", graphstore.StateOvertaken},
	} {
		address := typed.document.address(typed.block)
		node, _ := read.node(t, refs.BlockNodeKind, address)
		parent := walkParent[address]
		if node.Parent == nil || node.Parent.Kind != parent.Kind || node.Parent.ID != parent.ID {
			t.Errorf("%s stands under %+v, want the walk's parent %+v", address, node.Parent, parent)
		}
		if node.State != typed.state || node.Visibility != graphstore.VisibilityProject || node.MadeAt == nil || node.BlockID != typed.block {
			t.Errorf("%s answers state %q, visibility %q, made_at %v and block_id %q, want %s, project, a time and %s",
				address, node.State, node.Visibility, node.MadeAt, node.BlockID, typed.state, typed.block)
		}
		blocks := decodeBody[[]model.ArtifactBlock](t, treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts/"+typed.slug+"/blocks", true))
		position := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return block.ID == typed.block })
		if position < 0 {
			t.Fatalf("the blocks read of %s lists no %s", typed.slug, typed.block)
		}
		if len(node.TextTree) == 0 || !bytes.Equal(node.TextTree, blocks[position].TextTree) {
			t.Errorf("%s answers the text_tree %s, want the blocks read's %s", address, node.TextTree, blocks[position].TextTree)
		}
		if node.Document == nil || node.Document.ArtifactID != typed.document.id || node.Document.Slug != typed.slug || node.Document.Position != position {
			t.Errorf("%s answers the document %+v, want %s (%s) at position %d", address, node.Document, typed.document.id, typed.slug, position)
		}
	}
	for _, node := range read.Nodes {
		if strings.Contains(node.Text, specProse) || strings.Contains(node.Text, checksProse) {
			t.Errorf("the read answers %s:%s, a prose block of a role document: %q", node.Kind, node.ID, node.Text)
		}
		if node.Kind == graphstore.KindArtifact || node.Kind == graphstore.KindVersion {
			t.Errorf("the read answers %s:%s, a document or a document version", node.Kind, node.ID)
		}
	}
}

// The words TestATypedBlocksOwnTextIsNoNodeOfTheTreeRead writes into the issue's own fragment,
// each unique in the store, so a block is found by them (blockWithText).
const (
	ownTextRequirementWords = "The board answers each urgent ask within a minute."
	ownTextProseWords       = "A paragraph of the issue's own fragment that no typed block holds."
	ownTextCalloutWords     = "The callout's own words."
	ownTextItemWords        = "The first item of the callout's list."
)

// TestATypedBlocksOwnTextIsNoNodeOfTheTreeRead: alice writes into the issue's own fragment (the
// tree artifact) a requirement, a paragraph P and a callout holding a paragraph and a list. The
// store holds the requirement's paragraph as a node placed by the text under the requirement, and
// the paragraph of the callout's first item two blocks or more below the callout. The read with no
// view answers the requirement and the callout each as one node whose text holds its words, and no
// other node holding them: a typed block's own text, the blocks its text holds at any depth, is no
// node of the read, since the typed block's node holds it whole; P, which no typed block holds, is
// a node. The dry run of the delete of the requirement counts 1, and of the callout 1. Once alice
// places P under the requirement through PATCH, the read answers P under the requirement and still
// no node of the requirement's own paragraph, and the dry run of the requirement counts 2.
func TestATypedBlocksOwnTextIsNoNodeOfTheTreeRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "TOWN")
	issue := createDigestIssue(t, handler, database, "TOWN", "A typed block's own text", ":::criterion{#k1}\nThe board answers each reader.\n:::\n", false)
	key := issue.Key
	tree := readDecisionDocument(t, database, key, model.IssueTreeName)
	succeeded(t, "alice writes a requirement, a paragraph and a callout into the issue's own fragment", editDocument(t, handler, tree.id, insertAtEnd(
		":::requirement{#or1}\n"+ownTextRequirementWords+"\n:::\n\n"+ownTextProseWords+"\n\n"+
			":::callout{#oc1 kind=\"note\" title=\"\"}\n"+ownTextCalloutWords+"\n\n- "+ownTextItemWords+"\n- The second item of the callout's list.\n:::\n")))
	requirement, callout, prose := tree.address("or1"), tree.address("oc1"), blockWithText(t, database, ownTextProseWords)
	own := blockWithText(t, database, ownTextRequirementWords)
	if placed, _ := placementOf(t, database, refs.BlockNodeKind, own); placed.ToID != requirement || placementValue(t, database, own, refs.AttributePlacement) != refs.PlacementText {
		t.Fatalf("the requirement's paragraph %s stands under %s at the placement %q, want under %s by the text, so this case proves nothing",
			own, placed.ToID, placementValue(t, database, own, refs.AttributePlacement), requirement)
	}
	if item := blockWithText(t, database, ownTextItemWords); placementValue(t, database, item, refs.AttributePlacement) != refs.PlacementText {
		t.Fatalf("the paragraph of the callout's first item %s is placed %q, want by the text, so this case proves nothing",
			item, placementValue(t, database, item, refs.AttributePlacement))
	} else if placed, _ := placementOf(t, database, refs.BlockNodeKind, item); placed.ToID == callout {
		t.Fatalf("the paragraph of the callout's first item %s stands under the callout itself, want a list between them, so this case proves no depth", item)
	}

	// read is the read with no view, failing unless it answers each typed block as one node whose
	// text holds its words, and no other node holding those words.
	read := func(what string) treeAnswer {
		t.Helper()
		answer := treeRead(t, handler, key, "", "alice", false)
		for address, words := range map[string][]string{requirement: {ownTextRequirementWords}, callout: {ownTextCalloutWords, ownTextItemWords}} {
			if typed, _ := answer.node(t, refs.BlockNodeKind, address); !strings.Contains(typed.Text, words[0]) {
				t.Errorf("%s: the tree read answers %s with the text %q, want its words %q", what, address, typed.Text, words[0])
			}
			for _, node := range answer.Nodes {
				holds := slices.ContainsFunc(words, func(word string) bool { return strings.Contains(node.Text, word) })
				if holds && (node.Kind != refs.BlockNodeKind || node.ID != address) {
					t.Errorf("%s: the tree read answers %s:%s under %+v with the text %q, want no node of %s's own text but %s",
						what, node.Kind, node.ID, node.Parent, node.Text, address, address)
				}
			}
		}
		return answer
	}
	alice := personCaller(t, handler, "alice")
	count := func(what, address string) int {
		t.Helper()
		return deletedCount(t, "the dry run of "+what, deleteNodeAs(alice, key, address, true, -1, ""))
	}

	if node, _ := read("before the move").node(t, refs.BlockNodeKind, prose); node.Parent == nil || node.Parent.ID == requirement {
		t.Errorf("the tree read answers P under %+v before its move, want it under the node its text places it under, not %s", node.Parent, requirement)
	}
	if counted := count("the requirement "+requirement, requirement); counted != 1 {
		t.Errorf("the dry run of the requirement %s counts %d, want 1: the requirement, and not its own paragraph", requirement, counted)
	}
	if counted := count("the callout "+callout, callout); counted != 1 {
		t.Errorf("the dry run of the callout %s counts %d, want 1: the callout, and none of the blocks its text holds", callout, counted)
	}

	_, tag := placementOf(t, database, refs.BlockNodeKind, prose)
	succeeded(t, "alice places P under the requirement", patchNode(t, handler, key, prose, tag, map[string]any{"parent": requirement}, "alice"))
	if node, _ := read("after the move").node(t, refs.BlockNodeKind, prose); node.Parent == nil || node.Parent.ID != requirement {
		t.Errorf("the tree read answers P under %+v after its move, want it under the requirement %s", node.Parent, requirement)
	}
	if counted := count("the requirement "+requirement+" after the move", requirement); counted != 2 {
		t.Errorf("the dry run of the requirement %s counts %d after the move, want 2: the requirement and P", requirement, counted)
	}
}

// decisionByBlock is the decision of decisions whose block id is block.
func decisionByBlock(t *testing.T, decisions []model.Decision, block string) model.Decision {
	t.Helper()
	for _, decision := range decisions {
		if decision.BlockID == block {
			return decision
		}
	}
	t.Fatalf("the decisions read answers no decision %s: %+v", block, decisions)
	return model.Decision{}
}

// readIssueDecisionsWithTrees is GET /api/v1/issues/{key}/decisions as the dashboard reads it.
func readIssueDecisionsWithTrees(t *testing.T, handler http.Handler, key string) issueDecisions {
	t.Helper()
	return decodeBody[issueDecisions](t, treesRequest(t, handler, "/api/v1/issues/"+key+"/decisions", true))
}

// asTheTreeReadAnswersIt is decision, the old `decisions` member's model.Decision for entry's node,
// as the tree read answers that decision, with any view or none. The old member answers a
// `decision` block whose decided_by names a person, which nobody kept, kind `person`
// (compatDecision), for a page of the release before: that page reads the old member alone, and
// lists a decision under "Your decisions" only by kind `person` or a Keep, so it would list such a
// block, which waits for nobody's review, nowhere. That kind is the old member's alone. The tree
// read answers the block kind `agent`, the node's shape, as the entry does, and says who decided
// in the decided_by tuple it answers beside the node with the decider as context: this release's
// page reads the person's decision from that tuple (decisionsFromTree in
// web/src/api/decisions-tree.ts, then isPersonDecision and deciderOf), and no page of the release
// before reads the tree read. Every other decision, and every other member, is the old member's.
func asTheTreeReadAnswersIt(entry decisionEntry, decision model.Decision) model.Decision {
	if entry.Node.Kind == refs.BlockNodeKind && entry.DecidedBy != nil && entry.DecidedBy.Kind == graphstore.KindPerson && decision.Kept == nil {
		decision.Kind = entry.Kind
	}
	return decision
}

// requireDecisionAsRead fails unless the tree read's decision node d1 answers every member of
// model.Decision as the decisions read answers it for the same decision, byte for byte, but for
// the old member's kind for a person's decision nobody kept (asTheTreeReadAnswersIt), and its
// uncertainty and uncertainty_reason as that read's entry for it answers them.
func requireDecisionAsRead(t *testing.T, what string, handler http.Handler, key, node string) model.Decision {
	t.Helper()
	read := treeRead(t, handler, key, "", "alice", true)
	held, _ := read.node(t, refs.BlockNodeKind, node)
	if held.Decision == nil {
		t.Fatalf("%s: the tree read's decision %s answers no decision members", what, node)
	}
	decisions := readIssueDecisionsWithTrees(t, handler, key)
	entry := requireEntry(t, decisions.Entries, what+": the decision d1", refs.BlockNodeKind+":"+node)
	want := asTheTreeReadAnswersIt(entry, decisionByBlock(t, decisions.Decisions, "d1"))
	got, _ := json.Marshal(held.Decision.Decision)
	expected, _ := json.Marshal(want)
	if !bytes.Equal(got, expected) {
		t.Errorf("%s: the tree read's decision answers\n%s\nwant the decisions read's\n%s", what, got, expected)
	}
	if asJSON(t, held.Decision.Uncertainty) != asJSON(t, entry.Uncertainty) || asJSON(t, held.Decision.UncertaintyReason) != asJSON(t, entry.UncertaintyReason) {
		t.Errorf("%s: the tree read's decision %s answers the uncertainty %s and its reason %s, want the decisions read's entry's %s and %s", what, node,
			asJSON(t, held.Decision.Uncertainty), asJSON(t, held.Decision.UncertaintyReason), asJSON(t, entry.Uncertainty), asJSON(t, entry.UncertaintyReason))
	}
	return held.Decision.Decision
}

// TestTheTreeReadAnswersEveryDecisionMemberAsTheDecisionsReadDoes: on a converted issue, the
// decision node answers every member of model.Decision equal to GET /api/v1/issues/{key}/decisions'
// for the same decision, its kind the entry's, the node's shape, where the old member answers
// alice's own decision kind `person` for the release before (asTheTreeReadAnswersIt); after the
// words of the requirement its shaped tuple names change, its link answers changed_since_tie and
// not stale, and after the decision's own words change, stale, each as the decisions read's does;
// and the read answers the decision's decided_by person as context with the tuple.
func TestTheTreeReadAnswersEveryDecisionMemberAsTheDecisionsReadDoes(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createDigestIssue(t, handler, database, "CORE", "Decided", ":::requirement{#r1}\nAn urgent ask comes first.\n:::\n\n## Decisions\n\n"+
		":::decision{#d1 shaped=\"dispatch://CORE-1/spec#b-r1\"}\nWe order the list by urgency.\n:::\n", false)
	if issue.Key != "CORE-1" {
		t.Fatalf("the issue is %s, want CORE-1, which its decision's shaped names", issue.Key)
	}
	node := readDecisionDocument(t, database, issue.Key, "spec").address("d1")
	before := requireDecisionAsRead(t, "before the requirement's words change", handler, issue.Key, node)
	if len(before.Links) != 1 || before.Links[0].Stale || before.Links[0].ChangedSinceTie {
		t.Fatalf("the decision answers the links %+v, want one link that is neither stale nor changed since the tie", before.Links)
	}
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "An urgent ask comes first.", "with": "An urgent ask always comes first."}})
	after := requireDecisionAsRead(t, "after the requirement's words change", handler, issue.Key, node)
	if len(after.Links) != 1 || !after.Links[0].ChangedSinceTie || after.Links[0].Stale {
		t.Errorf("after the requirement's words changed the decision answers the links %+v, want its link changed since the tie and not stale, the decision's words unchanged since the tie", after.Links)
	}
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "We order the list by urgency.", "with": "We order the list by urgency, then by age."}})
	reworded := requireDecisionAsRead(t, "after the decision's own words change", handler, issue.Key, node)
	if len(reworded.Links) != 1 || !reworded.Links[0].Stale || !reworded.Links[0].ChangedSinceTie {
		t.Errorf("after the decision's own words changed the decision answers the links %+v, want its link stale, the decision changed after the tie and the requirement not since, and still changed since the tie", reworded.Links)
	}

	read := treeRead(t, handler, issue.Key, "", "alice", false)
	decided, err := graphstore.CurrentOut(context.Background(), database.Pool, refs.BlockNodeKind, node, []string{graphstore.TupleDecidedBy})
	if err != nil || len(decided) != 1 {
		t.Fatalf("read the decided_by of %s: %+v, %v", node, decided, err)
	}
	person, _ := read.node(t, decided[0].ToKind, decided[0].ToID)
	if person.Role != treeRoleContext {
		t.Errorf("the decided_by %s:%s is answered as %q, want context", person.Kind, person.ID, person.Role)
	}
	if !read.holdsTuple(graphstore.TupleDecidedBy, treeEnd(refs.BlockNodeKind, node), treeEnd(decided[0].ToKind, decided[0].ToID)) {
		t.Errorf("the read holds no decided_by from the decision to %s:%s: %+v", decided[0].ToKind, decided[0].ToID, read.Tuples)
	}
}

// resultsFixture is an issue whose spec holds r1 and whose Verification document holds c1 serving
// it, and the slug of that document.
func resultsFixture(t *testing.T, handler http.Handler, project string) (issue string, checks string) {
	t.Helper()
	created := createInteractionIssue(t, handler, project, "Results", ":::requirement{#r1}\nThe list comes first.\n:::\n")
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+created.Key, "verification.md", checkServing("c1", "dispatch://"+created.Key+"/spec#b-r1"))
	return created.Key, uploaded.Artifact.Slug
}

// TestTheTreeReadAnswersAResultsObservedTextAsItsReading: a result whose observed text holds a link
// and a reference answers, under `Dispatch-Trees: 1`, a text_tree equal byte for byte to the
// observed_tree the results read answers for it, a reading that keeps the link.
func TestTheTreeReadAnswersAResultsObservedTextAsItsReading(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue, _ := resultsFixture(t, handler, "TOBS")
	observed := "The run printed [the log](https://example.com/log) and named dispatch://" + issue + "/spec#b-r1."
	recorded := recordResult(t, handler, issue, resultBody("c1", "pass", headCommit, map[string]any{"observed": observed}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result
	read := treeRead(t, handler, issue, "", "alice", true)
	node, _ := read.node(t, graphstore.KindResult, result.ID)
	results := decodeBody[issueResults](t, treesRequest(t, handler, "/api/v1/issues/"+issue+"/results", true))
	check := checkOf(t, results, "c1")
	if len(check.Results) != 1 || len(check.Results[0].ObservedTree) == 0 {
		t.Fatalf("the results read answers %+v, want the one result with its observed_tree", check.Results)
	}
	if !bytes.Equal(node.TextTree, check.Results[0].ObservedTree) {
		t.Errorf("the result answers the text_tree\n%s\nwant the results read's observed_tree\n%s", node.TextTree, check.Results[0].ObservedTree)
	}
	if !bytes.Contains(node.TextTree, []byte(`"link"`)) || node.Text != observed {
		t.Errorf("the result answers the text %q and the text_tree %s, want its observed text read with its link kept", node.Text, node.TextTree)
	}
}

// TestTheTreeReadAnswersAResultAgainstTheWordsItWasRecordedFor: a result's verdict, retraction,
// check_version and check_sha256 equal the results read's, and the check node's text_sha256 and
// changed_version equal that read's sha256 and version of the check; after the check's words change
// the check node's move with the read's while the result's check_sha256 stays; a retraction is read
// with its reason.
func TestTheTreeReadAnswersAResultAgainstTheWordsItWasRecordedFor(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue, slug := resultsFixture(t, handler, "TWRD")
	recorded := recordResult(t, handler, issue, resultBody("c1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result
	checkNode := readDecisionDocument(t, database, issue, slug).address("c1")
	compare := func(what string) (model.IssueTreeNode, model.IssueTreeNode, model.CheckBlock) {
		t.Helper()
		read := treeRead(t, handler, issue, "", "alice", false)
		check := checkOf(t, readResults(t, handler, issue), "c1")
		resultNode, _ := read.node(t, graphstore.KindResult, result.ID)
		checked, _ := read.node(t, refs.BlockNodeKind, checkNode)
		if len(check.Results) != 1 || resultNode.Result == nil || checked.Check == nil {
			t.Fatalf("%s: the results read answers %+v, the result node %+v and the check node %+v", what, check.Results, resultNode.Result, checked.Check)
		}
		want := check.Results[0]
		got := resultNode.Result
		if got.Verdict != want.Verdict || got.CheckVersion != want.CheckVersion || got.CheckSHA256 != want.CheckSHA256 ||
			(got.Retracted == nil) != (want.Retracted == nil) || got.Retracted != nil && got.Retracted.Reason != want.Retracted.Reason {
			t.Errorf("%s: the result node answers %+v, want the results read's verdict %q, retraction %+v, check_version %d and check_sha256 %s",
				what, got, want.Verdict, want.Retracted, want.CheckVersion, want.CheckSHA256)
		}
		if checked.Check.TextSHA256 != check.SHA256 || checked.Check.ChangedVersion != check.Version {
			t.Errorf("%s: the check node answers %+v, want the results read's sha256 %s and version %d", what, checked.Check, check.SHA256, check.Version)
		}
		return resultNode, checked, check
	}
	firstResult, firstCheck, _ := compare("as recorded")
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		":::check{#c1 serves=\"dispatch://"+issue+"/spec#b-r1\" surface=\"cli\" run=\"go test ./...\"}\nThe check that proves it, reworded.\n:::\n")
	movedResult, movedCheck, _ := compare("after the check's words changed")
	if movedCheck.Check.TextSHA256 == firstCheck.Check.TextSHA256 || movedCheck.Check.ChangedVersion == firstCheck.Check.ChangedVersion {
		t.Errorf("the check's words changed and its node answers %+v, as before, %+v", movedCheck.Check, firstCheck.Check)
	}
	if movedResult.Result.CheckSHA256 != firstResult.Result.CheckSHA256 || movedResult.Result.CheckSHA256 == movedCheck.Check.TextSHA256 {
		t.Errorf("the result answers check_sha256 %s after the words changed, want the %s it was recorded against, not the check's %s",
			movedResult.Result.CheckSHA256, firstResult.Result.CheckSHA256, movedCheck.Check.TextSHA256)
	}
	const reason = "The run named the wrong commit."
	succeededCreated := retractAsPerson(t, handler, result.ID, reason)
	if succeededCreated.Code != http.StatusCreated {
		t.Fatalf("retract the result: status=%d body=%s", succeededCreated.Code, succeededCreated.Body.String())
	}
	retracted, _, _ := compare("after the retraction")
	if retracted.Result.Retracted == nil || retracted.Result.Retracted.Reason != reason {
		t.Errorf("the retracted result answers %+v, want the retraction with its reason %q", retracted.Result.Retracted, reason)
	}
}

// TestTheTreeReadNamesTheAncestorAnIssueIsAViewOf: view_of is null on an issue that holds
// requirements; on a converted child that holds none it names the parent, and a requirement
// written on that child is refused 409 REQUIREMENT_BELONGS_TO_ANCESTOR naming the same issue, by an
// edit, an upload replacing a document and an upload of a new one, leaving the child unchanged; a
// child that holds a requirement of its own is no view; and once the parent is done, the child is
// no view and takes a requirement.
//
// The child holding a requirement of its own is created unconverted, as the release before writes
// a child, with no issue_trees row: a child born converted under a parent whose requirements stand
// is a view whatever it holds, and its create with a requirement is refused
// (TestAnIssueCreateRefusesARequirementOnAView), so no converted child holding one can be created
// at this head.
func TestTheTreeReadNamesTheAncestorAnIssueIsAViewOf(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "VIEW")
	parent := createDigestIssue(t, handler, database, "VIEW", "The parent", ":::requirement{#r1}\nThe parent states it.\n:::\n", false)
	child := createChildIssue(t, handler, "VIEW", parent.Key, "The child's design.\n")
	owning := createDigestChild(t, handler, database, "VIEW", "The owning child", ":::requirement{#cr1}\nThe child's own requirement.\n:::\n", parent.Key, true)

	read := treeRead(t, handler, parent.Key, "", "alice", false)
	if read.ViewOf != nil {
		t.Errorf("the parent, which holds requirements, answers view_of %v, want null", *read.ViewOf)
	}
	if node, _ := read.node(t, graphstore.KindIssue, child.Key); node.IssueTreeIssue == nil || node.ViewOf == nil || *node.ViewOf != parent.Key {
		t.Errorf("the parent's read answers the child %s with %+v, want view_of %s", child.Key, node.IssueTreeIssue, parent.Key)
	}
	childRead := treeRead(t, handler, child.Key, "", "alice", false)
	if !childRead.Converted || childRead.ViewOf == nil || *childRead.ViewOf != parent.Key {
		t.Fatalf("the child answers converted %t and view_of %v, want a converted view of %s", childRead.Converted, childRead.ViewOf, parent.Key)
	}
	if owned := treeRead(t, handler, owning.Key, "", "alice", false); owned.ViewOf != nil {
		t.Errorf("the child holding a requirement of its own answers view_of %s, want null", *owned.ViewOf)
	}

	childSpec := artifactTextOf(t, handler, child.PrimaryArtifactID)
	requirement := ":::requirement{#cr9}\nThe child's own work.\n:::\n"
	refusedWith := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		refusal := requireRefusedNaming(t, what, response, http.StatusConflict, apicode.RequirementBelongsToAncestor.V1Name(), parent.Key)
		if !strings.Contains(refusal.Error, "cr9") {
			t.Errorf("%s is refused %q, want the requirement it adds named", what, refusal.Error)
		}
	}
	refusedWith("an edit adding a requirement to the child", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+child.Key+"/artifacts/spec/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": requirement}}}, "alice"))
	owner := "/api/v1/issues/" + child.Key + "/artifacts"
	refusedWith("an upload replacing the child's spec with a requirement", dispatchRequest(t, handler, http.MethodPost, owner,
		map[string]any{"name": "spec", "content": childSpec + "\n" + requirement, "precondition": uploadBaseNamed(t, handler, owner, "spec")}, "alice"))
	refusedWith("an upload of a new document holding a requirement", dispatchRequest(t, handler, http.MethodPost, owner,
		map[string]any{"name": "notes.md", "content": requirement}, "alice"))
	if after := artifactTextOf(t, handler, child.PrimaryArtifactID); after != childSpec {
		t.Errorf("the refused writes left the child's spec %q, want %q", after, childSpec)
	}
	if again := treeRead(t, handler, child.Key, "", "alice", false); again.ViewOf == nil || len(again.supertagged("requirement")) > 0 {
		t.Errorf("after the refusals the child answers view_of %v and the requirements %+v, want still a view holding none", again.ViewOf, again.supertagged("requirement"))
	}

	succeeded(t, "close the parent", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"status": "done"}, "alice"))
	if closed := treeRead(t, handler, child.Key, "", "alice", false); closed.ViewOf != nil {
		t.Errorf("the child of a done parent answers view_of %s, want null", *closed.ViewOf)
	}
	succeeded(t, "add a requirement to the child of a done parent", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+child.Key+"/artifacts/spec/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": requirement}}}, "alice"))
}

// TestAKeepReachesADecisionOfAnIssueRoom: a decision of an issue born converted, in its spec, and
// one of a document that joined the issue's room later, its Verification document, are each kept
// through the Keep route with that document's id, the decision's block id and the text_sha256 the
// tree read answered; the tree read and the decisions read then answer each kept by the person who
// kept it, and a sum the decision no longer holds is refused 409 DECISION_CHANGED.
func TestAKeepReachesADecisionOfAnIssueRoom(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "KEEP")
	issue := createDigestIssue(t, handler, database, "KEEP", "Kept", "## Decisions\n\n:::decision{#d1}\nWe keep the list short.\n:::\n", false)
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		"## Decisions\n\n:::decision{#d2}\nWe check the list twice.\n:::\n")
	for _, kept := range []struct {
		name     string
		document string
		slug     string
		block    string
	}{
		{"the spec's decision", issue.PrimaryArtifactID, "spec", "d1"},
		{"the Verification document's decision", verification.Artifact.ID, verification.Artifact.Slug, "d2"},
	} {
		room := readDecisionDocument(t, database, issue.Key, kept.slug)
		if room.room == kept.document {
			t.Fatalf("%s: the document %s is its own room, want it a fragment of the issue's room", kept.name, kept.document)
		}
		node := room.address(kept.block)
		decision, _ := treeRead(t, handler, issue.Key, "", "alice", false).node(t, refs.BlockNodeKind, node)
		if decision.Decision == nil || decision.Decision.TextSHA256 == "" || decision.Decision.Kept != nil {
			t.Fatalf("%s: the tree read answers %+v, want an unkept decision with its text_sha256", kept.name, decision.Decision)
		}
		keep := "/api/v1/artifacts/" + kept.document + "/blocks/" + kept.block + "/keep"
		requireRefusedNaming(t, kept.name+" kept with a sum it does not hold", dispatchRequest(t, handler, http.MethodPost, keep,
			map[string]any{"text_sha256": strings.Repeat("0", 64)}, "alice"), http.StatusConflict, "DECISION_CHANGED")
		succeeded(t, "keep "+kept.name, dispatchRequest(t, handler, http.MethodPost, keep, map[string]any{"text_sha256": decision.Decision.TextSHA256}, "alice"))
		after, _ := treeRead(t, handler, issue.Key, "", "alice", false).node(t, refs.BlockNodeKind, node)
		if after.Decision == nil || after.Decision.Kept == nil || after.Decision.Kept.KeptBy != "alice" || after.Decision.WaitingReview {
			t.Errorf("%s: after the Keep the tree read answers %+v, want it kept by alice", kept.name, after.Decision)
		}
		if read := decisionByBlock(t, readIssueDecisionsWithTrees(t, handler, issue.Key).Decisions, kept.block); read.Kept == nil || read.Kept.KeptBy != "alice" {
			t.Errorf("%s: after the Keep the decisions read answers %+v, want it kept by alice", kept.name, read.Kept)
		}
	}
}

// TestTheTreeReadLiftsAVisibleNodeAboveAParentItsReaderMayNotSee: a project risk under alice's
// author-only pre-mortem lens on a requirement stands under the lens in alice's read; in bob's it
// stands under the requirement, after the requirement's own children, and the lens's id and its
// verdict are nowhere in his answer, no node, parent or tuple naming it. Once alice moves the
// requirement under a second lens of hers, which she then reserves for herself, a child whose
// check serves the requirement carries it in its spec view as context under that lens in alice's
// answer, and under its own issue in bob's, which names the lens nowhere.
//
// The store refuses to write a project node under an author-only one (graphstore's
// ErrVisibilityWiderThanParent), so the test writes those two lenses and the risk project-visible
// through their routes, moves the requirement under the second through its route, and then
// reserves each of the two for alice by SQL, the shape the spec names.
func TestTheTreeReadLiftsAVisibleNodeAboveAParentItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	ctx := context.Background()
	const verdict = "The cutover holds only if the index builds first, alice thinks."
	hidden := rig.invoke(rig.requirement, graphstore.LensKindPreMortem, "alice", map[string]any{"verdict": verdict})
	written := rig.post("/risks", map[string]any{
		"lens": hidden.Address, "heading": "The migration locks the table.", "early_warning": "Writes queue.", "prevention": "Build the index concurrently.",
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write a project risk under alice's lens: status=%d body=%s", written.Code, written.Body.String())
	}
	risk := decodeBody[riskWritten](t, written)
	if _, err := rig.database.Pool.Exec(ctx, `update graph_nodes set visibility = $3 where kind = $1 and id = $2`,
		graphstore.KindLens, hidden.ID, graphstore.VisibilityAuthor); err != nil {
		t.Fatalf("reserve alice's lens for her: %v", err)
	}
	placed, err := graphstore.CurrentOut(ctx, rig.database.Pool, graphstore.KindLens, hidden.ID, []string{graphstore.TuplePartOf})
	if err != nil || len(placed) != 1 || placed[0].ToKind != refs.BlockNodeKind || placed[0].ToID != rig.requirementNode {
		t.Fatalf("alice's lens %s stands under %+v (%v), want the requirement's node %s, which the tree walks", hidden.ID, placed, err, rig.requirementNode)
	}
	lensTarget, riskTarget := refs.Target{Kind: graphstore.KindLens, ID: hidden.ID}, refs.Target{Kind: graphstore.KindRisk, ID: risk.ID}
	for _, reader := range []struct {
		login string
		sees  []refs.Target
	}{{"alice", []refs.Target{lensTarget, riskTarget}}, {"bob", []refs.Target{riskTarget}}} {
		loaded, err := refs.Nodes(ctx, rig.database.Pool, model.Actor{Kind: "user", ID: reader.login}, []refs.Target{lensTarget, riskTarget})
		if err != nil {
			t.Fatalf("load the lens and the risk as %s: %v", reader.login, err)
		}
		if len(loaded) != len(reader.sees) {
			t.Fatalf("the registry's loaders answer %s %v, want %v", reader.login, loaded, reader.sees)
		}
	}
	// A lens alice reserves for herself through the route, with a risk under it that takes its
	// visibility: hers to read, and nowhere in bob's answer.
	reserved := rig.invoke(rig.requirement, graphstore.LensKindPreMortem, "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	reservedRisk := decodeBody[riskWritten](t, created(t, "a risk under alice's reserved lens", rig.post("/risks", map[string]any{
		"lens": reserved.Address, "heading": "Her own worry.", "early_warning": "She sees it.", "prevention": "She acts.",
	}, "alice")))

	alice := treeRead(t, rig.handler, rig.issue, "", "alice", false)
	if node, _ := alice.node(t, graphstore.KindRisk, risk.ID); node.Parent == nil || node.Parent.Kind != graphstore.KindLens || node.Parent.ID != hidden.ID {
		t.Errorf("alice reads the risk under %+v, want her lens %s", node.Parent, hidden.ID)
	}
	if node, _ := alice.node(t, graphstore.KindRisk, reservedRisk.ID); node.Parent == nil || node.Parent.ID != reserved.ID || node.Visibility != graphstore.VisibilityAuthor {
		t.Errorf("alice reads the risk under her reserved lens as %+v under %+v, want hers under %s", node.Visibility, node.Parent, reserved.ID)
	}
	bob := treeRead(t, rig.handler, rig.issue, "", "bob", false)
	node, at := bob.node(t, graphstore.KindRisk, risk.ID)
	if node.Parent == nil || node.Parent.Kind != refs.BlockNodeKind || node.Parent.ID != rig.requirementNode {
		t.Fatalf("bob reads the risk under %+v, want the requirement %s, the lens's own parent", node.Parent, rig.requirementNode)
	}
	under := map[string]bool{refs.BlockNodeKind + ":" + rig.requirementNode: true}
	for index, held := range bob.Nodes {
		if held.Parent == nil || !under[held.Parent.Kind+":"+held.Parent.ID] || held.Kind == graphstore.KindRisk && held.ID == risk.ID {
			continue
		}
		under[held.Kind+":"+held.ID] = true
		if index > at {
			t.Errorf("bob reads %s:%s, under the requirement, at %d after the lifted risk at %d, want the requirement's own children first", held.Kind, held.ID, index, at)
		}
	}
	if strings.Contains(bob.body, hidden.ID) || strings.Contains(bob.body, verdict) {
		t.Errorf("bob's answer names alice's lens %s or its verdict: %s", hidden.ID, bob.body)
	}
	if strings.Contains(bob.body, reserved.ID) || strings.Contains(bob.body, reservedRisk.ID) {
		t.Errorf("bob's answer names alice's reserved lens %s or its risk %s: %s", reserved.ID, reservedRisk.ID, bob.body)
	}

	child := createDigestChild(t, rig.handler, rig.database, "RSN", "The child", "The child's design.\n", rig.issue, false)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+child.Key, "verification.md", checkServing("cc1", rig.requirement))
	holding := rig.invoke(rig.paragraph, "trade-off", "alice", nil)
	_, tag := placementOf(t, rig.database, refs.BlockNodeKind, rig.requirementNode)
	if moved := patchNode(t, rig.handler, rig.issue, rig.requirementNode, tag, map[string]any{"parent": graphstore.KindLens + "/" + holding.ID}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("move the requirement %s under alice's lens %s: status=%d body=%s", rig.requirementNode, holding.ID, moved.Code, moved.Body.String())
	}
	if _, err := rig.database.Pool.Exec(ctx, `update graph_nodes set visibility = $3 where kind = $1 and id = $2`,
		graphstore.KindLens, holding.ID, graphstore.VisibilityAuthor); err != nil {
		t.Fatalf("reserve alice's lens %s for her: %v", holding.ID, err)
	}
	aliceView := treeRead(t, rig.handler, child.Key, "?view=spec", "alice", false)
	if node, _ := aliceView.node(t, refs.BlockNodeKind, rig.requirementNode); node.Role != treeRoleContext || node.Parent == nil ||
		node.Parent.Kind != graphstore.KindLens || node.Parent.ID != holding.ID {
		t.Errorf("alice's ?view=spec of %s answers the requirement %s as %q under %+v, want it as context under her lens %s",
			child.Key, rig.requirementNode, node.Role, node.Parent, holding.ID)
	}
	bobView := treeRead(t, rig.handler, child.Key, "?view=spec", "bob", false)
	if node, _ := bobView.node(t, refs.BlockNodeKind, rig.requirementNode); node.Role != treeRoleContext || node.Parent == nil ||
		node.Parent.Kind != graphstore.KindIssue || node.Parent.ID != rig.issue {
		t.Errorf("bob's ?view=spec of %s answers the requirement %s as %q under %+v, want it as context under its issue %s",
			child.Key, rig.requirementNode, node.Role, node.Parent, rig.issue)
	}
	if strings.Contains(bobView.body, holding.ID) {
		t.Errorf("bob's ?view=spec of %s names alice's lens %s, which she reserved for herself, as the parent of the requirement it carries: %s",
			child.Key, holding.ID, bobView.body)
	}
}

// TestAFileNamedLikeARoleDocumentPlaysNoRole is c-role-kind. On an issue that has not converted,
// whose spec POST /api/v1/issues stores of kind doc, and whose role-less upload of kind file with
// the slug plan-md is written by SQL as the release before stores one, the tree read answers
// converted false and no plan document; a second such issue whose role-less row of kind doc has
// that slug answers that row as its plan. On an issue born converted, whose plan and verification
// query nodes are written first over markdown documents of other names, a non-markdown upload
// named plan.md or verification.md is refused 400 ARTIFACT_ROLE_NAME (INFRA-4071 R15) and changes
// neither query node nor its version count. A role-less file row of slug plan-md and one of slug
// verification-md written by SQL under the issue (as a release before that rule stored them, with
// the file node, part_of and head row) are absent from ?view=plan and ?view=verification and leave
// the query nodes and counts unchanged. A node of each view's query that a person then moves under
// that file row - a plan task under plan-md, a check under verification-md, which the move takes,
// since no removal takes a file - stands in its view under the issue, the move seen: the view
// names no node of the file, neither as a node nor as the parent a node of it stands under.
func TestAFileNamedLikeARoleDocumentPlaysNoRole(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "ROLE")
	insertRoleless := func(issue, kind string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'ROLE', 'plan-md', 'plan.md', $2, '{"kind":"user","id":"alice"}') returning id::text`, issue, kind).Scan(&id); err != nil {
			t.Fatalf("store a role-less %s plan-md on %s: %v", kind, issue, err)
		}
		return id
	}
	upload := createDigestIssue(t, handler, database, "ROLE", "A file named plan.md", "The spec.\n", true)
	// The spec the create stored, read by its slug rather than as the issue's primary artifact:
	// artifacts_primary_is_doc holds a primary row to kind doc, so a spec stored of another kind
	// would be no primary row and the read would not find it there.
	var specID, specKind string
	if err := database.Pool.QueryRow(ctx, `select id::text, kind from artifacts where issue_key = $1 and slug = 'spec'`, upload.Key).Scan(&specID, &specKind); err != nil {
		t.Fatalf("read the kind of the spec of %s: %v", upload.Key, err)
	}
	if specKind != "doc" {
		t.Errorf("the spec %s of %s, which POST /api/v1/issues created, is of kind %q, want doc", specID, upload.Key, specKind)
	}
	file := insertRoleless(upload.Key, "file")
	read := treeRead(t, handler, upload.Key, "", "alice", false)
	if read.Converted || read.Documents == nil || read.Documents.Plan != nil {
		t.Errorf("the unconverted issue answers converted %t and documents %+v, want no plan document: the file %s (plan-md) plays none",
			read.Converted, read.Documents, file)
	}
	rolling := createDigestIssue(t, handler, database, "ROLE", "A document a roll left with no role", "The spec.\n", true)
	plan := insertRoleless(rolling.Key, "doc")
	if read := treeRead(t, handler, rolling.Key, "", "alice", false); read.Documents == nil || read.Documents.Plan == nil || *read.Documents.Plan != plan {
		t.Errorf("the issue whose role-less doc row is plan-md answers documents %+v, want %s as its plan", read.Documents, plan)
	}

	converted := createDigestIssue(t, handler, database, "ROLE", "A converted issue", "The spec.\n\n"+
		":::plan_task{#t-under-file}\nA task the test moves under the file plan.md.\n:::\n\n"+
		":::check{#c-under-file surface=\"cli\" run=\"go test ./...\"}\nA check the test moves under the file verification.md.\n:::\n", false)
	queryVersions := func(query string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select a.id::text || '@' || (select count(*) from artifact_versions v where v.artifact_id = a.id)
			from artifacts a join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key and n.supertag = $2 and n.attributes->>$3 = $4
			where a.issue_key = $1 order by 1`, converted.Key, graphstore.SupertagQuery, graphstore.AttributeQuery, query)
		if err != nil {
			t.Fatalf("read the %s query nodes of %s: %v", query, converted.Key, err)
		}
		defer rows.Close()
		var held []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatalf("read a %s query node: %v", query, err)
			}
			held = append(held, row)
		}
		return held
	}
	// noNodeOfTheFile fails the test for each node of viewed that is a node of the file refKey -
	// its own node, a version or a block of it - or that stands under one.
	noNodeOfTheFile := func(viewed treeAnswer, view, name, refKey string) {
		t.Helper()
		ofFile := func(id string) bool {
			return id == refKey || strings.HasPrefix(id, refKey+"#") || strings.HasPrefix(id, refKey+"@")
		}
		for _, node := range viewed.Nodes {
			if ofFile(node.ID) {
				t.Errorf("?view=%s answers %s:%s, a node of the file %s", view, node.Kind, node.ID, name)
			}
			if node.Parent != nil && ofFile(node.Parent.ID) {
				t.Errorf("?view=%s answers %s:%s under %s:%s, a node of the file %s", view, node.Kind, node.ID, node.Parent.Kind, node.Parent.ID, name)
			}
		}
	}
	// The issue's plan and Verification query nodes, each with its versions, so the comparison
	// across each upload reads a query node and its version count. An issue born converted holds
	// neither until a markdown plan.md or verification.md is written, and such a document would make
	// the byte upload of that name a version of it, refused as another kind (artifactKindMismatch):
	// so each is written on a markdown document of another name, as a query node is written over a
	// document's node (graphstore.QueryNode).
	for _, seeded := range []struct{ name, query string }{{"tasks.md", graphstore.QueryPlan}, {"checks.md", graphstore.QueryVerification}} {
		document := uploadDocument(t, handler, "/api/v1/issues/"+converted.Key, seeded.name, "The "+seeded.query+" query's document.\n").Artifact
		node := graphstore.QueryNode(document.RefKey, "ROLE", seeded.query, model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC())
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return graphstore.Write(ctx, tx, []graphstore.Node{node}, graphstore.AttributeFacts(nil, node))
		}); err != nil {
			t.Fatalf("write %s as the %s query node of %s: %v", document.RefKey, seeded.query, converted.Key, err)
		}
	}
	filesToTest := []struct{ name, view, block string }{
		{"plan.md", graphstore.QueryPlan, "t-under-file"},
		{"verification.md", graphstore.QueryVerification, "c-under-file"},
	}
	beforePlan := queryVersions(graphstore.QueryPlan)
	beforeVerification := queryVersions(graphstore.QueryVerification)
	if len(beforePlan) == 0 || len(beforeVerification) == 0 {
		t.Fatalf("%s holds plan query nodes %v and verification query nodes %v before the uploads, want at least one of each",
			converted.Key, beforePlan, beforeVerification)
	}
	requireQueriesUnchanged := func(what string) {
		t.Helper()
		if after := queryVersions(graphstore.QueryPlan); !slices.Equal(after, beforePlan) {
			t.Errorf("%s moved the %s query nodes from %v to %v", what, graphstore.QueryPlan, beforePlan, after)
		}
		if after := queryVersions(graphstore.QueryVerification); !slices.Equal(after, beforeVerification) {
			t.Errorf("%s moved the %s query nodes from %v to %v", what, graphstore.QueryVerification, beforeVerification, after)
		}
	}
	payload := []byte{0, 1, 2, 3}
	for _, named := range filesToTest {
		response := multipartRequest(t, handler, "/api/v1/issues/"+converted.Key+"/artifacts", map[string]string{"name": named.name}, named.name, "application/octet-stream", payload, "alice")
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != apicode.ArtifactRoleName.V1Name() {
			t.Fatalf("upload %s as bytes: status=%d code=%q body=%s, want 400 %s",
				named.name, response.Code, code, response.Body.String(), apicode.ArtifactRoleName.V1Name())
		}
		requireQueriesUnchanged("the refused upload of " + named.name)
	}
	uploads := make([]string, len(filesToTest))
	alice := model.Actor{Kind: "user", ID: "alice"}
	for index, named := range filesToTest {
		// Seed the legacy role-less file row as a release before ARTIFACT_ROLE_NAME stored one,
		// along with its store node, part_of, bytes, artifact_nodes marker and head row.
		id := seedRoleDocumentAsFile(t, database, converted.Key, named.name, "file", "application/octet-stream", payload)
		var refKey string
		var createdAt time.Time
		if err := database.Pool.QueryRow(ctx, `select ref_key, created_at from artifacts where id = $1::uuid`, id).Scan(&refKey, &createdAt); err != nil {
			t.Fatalf("read the seeded file %s (%s): %v", named.name, id, err)
		}
		fileNode := graphstore.ArtifactNode(refKey, "ROLE", "", alice, createdAt)
		facts := graphstore.ArtifactBytes([]graphstore.Tuple{
			graphstore.ArtifactPartOf(refKey, converted.Key, alice, createdAt),
		}, refKey, "application/octet-stream", int64(len(payload)), files.SHA256(payload), alice, createdAt)
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				graphstore.QueueWrite(b, []graphstore.Node{fileNode}, facts)
				b.Queue("mark the seeded file's node", `
					insert into artifact_nodes (artifact_id, node_kind, node_address)
					values ($1::uuid, $2, $3)
				`, id, graphstore.KindArtifact, refKey)
				graphstore.QueueHeads(b, graphstore.HeadsOf([]graphstore.Node{fileNode}, facts))
				return nil
			})
		}); err != nil {
			t.Fatalf("store the node of the seeded file %s (%s): %v", named.name, refKey, err)
		}
		// It is a file node under the issue: a live node of a document, no query's, whose one
		// current part_of names the issue.
		node, held, err := graphstore.ReadNode(ctx, database.Pool, graphstore.KindArtifact, refKey)
		if err != nil {
			t.Fatalf("read the node of the file %s: %v", named.name, err)
		}
		if !held || node.State != graphstore.StateLive || node.Supertag != graphstore.SupertagDocument {
			t.Errorf("the file %s answers the node artifact:%s held %t, state %q and supertag %q, want a live node of a document", named.name, refKey, held, node.State, node.Supertag)
		}
		parents, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindArtifact, refKey, []string{graphstore.TuplePartOf})
		if err != nil {
			t.Fatalf("read the part_of of the file %s: %v", named.name, err)
		}
		if len(parents) != 1 || parents[0].ToKind != graphstore.KindIssue || parents[0].ToID != converted.Key {
			var under []string
			for _, parent := range parents {
				under = append(under, parent.ToKind+":"+parent.ToID)
			}
			t.Errorf("the file %s's node artifact:%s stands under %v, want the issue %s alone: a file node under the issue", named.name, refKey, under, converted.Key)
		}
		uploads[index] = refKey
		noNodeOfTheFile(treeRead(t, handler, converted.Key, "?view="+named.view, "alice", false), named.view, named.name, refKey)
		requireQueriesUnchanged("the SQL-seeded file " + named.name)
	}
	// Each move comes after every upload's version count is read, since a move of a query's node
	// owes the issue's queries their versions, which the drain writes after the move commits.
	for index, named := range filesToTest {
		address := blockAddressOf(t, database, converted.Key, named.block)
		_, tag := placementOf(t, database, refs.BlockNodeKind, address)
		response := patchNode(t, handler, converted.Key, address, tag, map[string]any{"parent": graphstore.KindArtifact + "/" + uploads[index]}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("alice moves %s under the file %s (%s): status=%d body=%s", address, named.name, uploads[index], response.Code, response.Body.String())
		}
		moved := decodeBody[nodeMoved](t, response)
		viewed := treeRead(t, handler, converted.Key, "?view="+named.view, "alice", false)
		noNodeOfTheFile(viewed, named.view, named.name, uploads[index])
		held := viewed.nodesNamed(refs.BlockNodeKind, address)
		if len(held) != 1 {
			t.Errorf("?view=%s answers %d nodes %s, the node of its query moved under the file %s, want it once: %v",
				named.view, len(held), address, named.name, viewed.addresses())
			continue
		}
		node := held[0]
		if node.PlacementSeq == nil || *node.PlacementSeq != moved.PlacementSeq {
			t.Errorf("?view=%s answers %s at placement_seq %s, want %d, the move's under the file %s: the read does not see the move",
				named.view, address, placementWords(node.PlacementSeq), moved.PlacementSeq, named.name)
		}
		if node.Parent == nil || node.Parent.Kind != graphstore.KindIssue || node.Parent.ID != converted.Key {
			t.Errorf("?view=%s answers %s, moved under the file %s, under %+v, want the issue %s: the view answers no node of the file",
				named.view, address, named.name, node.Parent, converted.Key)
		}
	}
}

// TestTheVerificationViewAnswersEveryRequirementOfTheIssue: an issue born converted holds two
// requirements, r1 served by its check c1, which holds one result, and r2 served by no check. Its
// ?view=verification answers c1 and the result as the query's and both requirements as context,
// each once, with its supertag and its parent named, so the requirement no check serves is in that
// one read. A parent holding the same two requirements and no check of its own takes a child, a
// view of it, whose check serves the parent's r1: the parent's ?view=verification answers both of
// its requirements as context and the child's check, marked with the child, and the child's own
// ?view=verification answers the parent's r1, which its check serves, and not r2.
func TestTheVerificationViewAnswersEveryRequirementOfTheIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "GAPS")
	answered := func(read treeAnswer, kind, id string) (model.IssueTreeNode, bool) {
		t.Helper()
		held := read.nodesNamed(kind, id)
		if len(held) != 1 {
			t.Errorf("?view=verification of %s answers %s:%s %d times, want it once", read.Issue, kind, id, len(held))
			return model.IssueTreeNode{}, false
		}
		return held[0], true
	}
	requireRequirements := func(read treeAnswer, owner string, blocks ...string) {
		t.Helper()
		spec := readDecisionDocument(t, database, owner, "spec")
		for _, block := range blocks {
			held := read.nodesNamed(refs.BlockNodeKind, spec.address(block))
			if len(held) != 1 {
				t.Errorf("?view=verification of %s answers the requirement %s of %s (%s) %d times, want it once, as context: %v",
					read.Issue, block, owner, spec.address(block), len(held), read.addresses())
				continue
			}
			node := held[0]
			if node.Role != treeRoleContext || node.Supertag != requirementBlockType {
				t.Errorf("?view=verification of %s answers the requirement %s as role %q and supertag %q, want context and %s",
					read.Issue, block, node.Role, node.Supertag, requirementBlockType)
			}
			if node.Parent == nil || node.Parent.Kind == "" || node.Parent.ID == "" || node.Parent.Supertag == "" || node.Parent.FirstLine == "" {
				t.Errorf("?view=verification of %s names the parent of the requirement %s as %+v, want its kind, id, supertag and first line",
					read.Issue, block, node.Parent)
			}
		}
	}

	issue := createDigestIssue(t, handler, database, "GAPS", "Two requirements", twoRequirements, false)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", checkServing("c1", "dispatch://"+issue.Key+"/spec#b-r1"))
	recorded := recordResult(t, handler, issue.Key, resultBody("c1", "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result of c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result
	read := treeRead(t, handler, issue.Key, "?view=verification", "alice", false)
	check := readDecisionDocument(t, database, issue.Key, "verification-md").address("c1")
	if node, held := answered(read, refs.BlockNodeKind, check); held && node.Role != treeRoleQuery {
		t.Errorf("?view=verification of %s answers the check c1 as %q, want the query's", issue.Key, node.Role)
	}
	if node, held := answered(read, graphstore.KindResult, result.ID); held && node.Role != treeRoleQuery {
		t.Errorf("?view=verification of %s answers c1's result as %q, want the query's", issue.Key, node.Role)
	}
	requireRequirements(read, issue.Key, "r1", "r2")

	parent := createDigestIssue(t, handler, database, "GAPS", "The parent", twoRequirements, false)
	child := createDigestChild(t, handler, database, "GAPS", "The child", "The child's design.\n", parent.Key, false)
	uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md", checkServing("cc1", "dispatch://"+parent.Key+"/spec#b-r1"))
	childCheck := readDecisionDocument(t, database, child.Key, "verification-md").address("cc1")
	parentRead := treeRead(t, handler, parent.Key, "?view=verification", "alice", false)
	if node, held := answered(parentRead, refs.BlockNodeKind, childCheck); held && (node.Role != treeRoleContext || node.Issue != child.Key) {
		t.Errorf("?view=verification of %s answers the child's check cc1 as %q of %q, want context of %s", parent.Key, node.Role, node.Issue, child.Key)
	}
	requireRequirements(parentRead, parent.Key, "r1", "r2")

	childRead := treeRead(t, handler, child.Key, "?view=verification", "alice", false)
	requireRequirements(childRead, parent.Key, "r1")
	if unserved := readDecisionDocument(t, database, parent.Key, "spec").address("r2"); childRead.index(refs.BlockNodeKind, unserved) >= 0 {
		t.Errorf("?view=verification of the child %s answers the parent's r2 (%s), which no check of the child serves", child.Key, unserved)
	}
}

// decisionsViewSpec is the spec of the decisions view's issue key: two requirements; an ask that
// shaped r1, which bob answers; an ask that shaped r2, which nobody answers; a decision that shaped
// r1, with a reading under it, which alice keeps; and a decision that shaped nothing, which nobody
// keeps.
func decisionsViewSpec(key string) string {
	pointer := func(block string) string { return "dispatch://" + key + "/spec#b-" + block }
	return ":::requirement{#r1}\nThe list orders the asks by urgency.\n:::\n\n" +
		":::requirement{#r2}\nThe list shows each ask once.\n:::\n\n" +
		":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"" + pointer("r1") + "\"}\nWhich order?\n\n" +
		"- Urgency: The most urgent first\n- Age: The oldest first\n:::\n\n" +
		":::ask{#a2 urgency=\"high\" multiple=\"true\" shaped=\"" + pointer("r2") + "\"}\nWhich lists show it?\n\n" +
		"- Inbox: The person's inbox\n- Issue: The issue's own list\n:::\n\n" +
		"::::decision{#d1 shaped=\"" + pointer("r1") + "\"}\nWe order the list by urgency.\n\n" +
		":::reading{#g1}\nThe agent reads it as urgency first and age second.\n:::\n::::\n\n" +
		":::decision{#d2}\nWe show each ask once.\n:::\n"
}

// requireDecisionsViewAsRead fails unless view, ?view=decisions of an issue, answers every entry
// of read, the decisions read of the same issue, as the query's, keyed as read keys it and member
// by member: an ask by its ask id with its question, options, urgency and multiple; a decision and
// an answered ask with every member of model.Decision the read's `decisions` answers for it, but
// for that member's kind for a person's decision nobody kept (asTheTreeReadAnswersIt), and the
// block id, text, sum, kind, replaced, kept and waiting_review of its entry; and each reading
// the read lists under an entry, a decision's or an answered ask's, under that entry's node. It
// answers each entry's node by the entry's key.
func requireDecisionsViewAsRead(t *testing.T, what string, view treeAnswer, read issueDecisions) map[string]model.IssueTreeNode {
	t.Helper()
	decided := make(map[string]model.Decision, len(read.Decisions))
	for _, decision := range read.Decisions {
		decided[decision.Ref] = decision
	}
	nodes := map[string]model.IssueTreeNode{}
	for _, entry := range read.Entries {
		held := view.nodesNamed(entry.Node.Kind, entry.Node.ID)
		if len(held) != 1 || held[0].Role != treeRoleQuery {
			t.Errorf("%s: ?view=decisions answers the entry %s %d times as %s, want it once as the query's; it answers %v",
				what, entryKey(entry), len(held), asJSON(t, held), view.addresses())
			continue
		}
		node := held[0]
		nodes[entryKey(entry)] = node
		for _, reading := range entry.Readings {
			held := view.nodesNamed(reading.Node.Kind, reading.Node.ID)
			if len(held) != 1 || held[0].Role != treeRoleQuery || held[0].Parent == nil ||
				held[0].Parent.Kind != entry.Node.Kind || held[0].Parent.ID != entry.Node.ID {
				t.Errorf("%s: ?view=decisions answers the reading %s:%s of the entry %s as %s, want it once, the query's, under that entry's node",
					what, reading.Node.Kind, reading.Node.ID, entryKey(entry), asJSON(t, held))
			}
		}
		if entry.Node.Kind == graphstore.KindAsk {
			if entry.Question == nil || node.Text != *entry.Question || node.Ask == nil ||
				asJSON(t, node.Ask.Options) != asJSON(t, entry.Options) || entry.Urgency == nil || node.Ask.Urgency != *entry.Urgency ||
				entry.Multiple == nil || node.Ask.Multiple != *entry.Multiple {
				t.Errorf("%s: ?view=decisions answers the ask %s with the text %q and the wording %s, want the decisions read's question %v, options %s, urgency %v and multiple %v",
					what, entryKey(entry), node.Text, asJSON(t, node.Ask), asJSON(t, entry.Question), asJSON(t, entry.Options),
					asJSON(t, entry.Urgency), asJSON(t, entry.Multiple))
			}
		}
		want, isDecision := decided[entry.Ref]
		if !isDecision {
			if node.Decision != nil {
				t.Errorf("%s: ?view=decisions answers the entry %s, which the decisions read answers as no decision, with the decision %s",
					what, entryKey(entry), asJSON(t, node.Decision))
			}
			continue
		}
		if node.Decision == nil {
			t.Errorf("%s: ?view=decisions answers the entry %s with no decision, want the decisions read's %s", what, entryKey(entry), asJSON(t, want))
			continue
		}
		if got, expected := asJSON(t, node.Decision.Decision), asJSON(t, asTheTreeReadAnswersIt(entry, want)); got != expected {
			t.Errorf("%s: ?view=decisions answers the entry %s with the decision\n%s\nwant the decisions read's\n%s", what, entryKey(entry), got, expected)
		}
		if asJSON(t, node.Decision.Uncertainty) != asJSON(t, entry.Uncertainty) || asJSON(t, node.Decision.UncertaintyReason) != asJSON(t, entry.UncertaintyReason) {
			t.Errorf("%s: ?view=decisions answers the entry %s with the uncertainty %s and its reason %s, want the entry's %s and %s", what, entryKey(entry),
				asJSON(t, node.Decision.Uncertainty), asJSON(t, node.Decision.UncertaintyReason), asJSON(t, entry.Uncertainty), asJSON(t, entry.UncertaintyReason))
		}
		got := node.Decision
		blockID := ""
		if entry.Document != nil {
			blockID = entry.Document.BlockID
		}
		if entry.Node.Kind == refs.BlockNodeKind && (got.BlockID != blockID || got.Kind != entry.Kind) ||
			got.Text != entry.Text || got.TextSHA256 != entry.TextSHA256 || got.Replaced != entry.Replaced ||
			asJSON(t, got.Kept) != asJSON(t, entry.Kept) || got.WaitingReview != entry.WaitingReview {
			t.Errorf("%s: ?view=decisions answers the entry %s with block_id %q, kind %q, replaced %t, kept %s and waiting_review %t, want the entry's %q, %q, %t, %s and %t",
				what, entryKey(entry), got.BlockID, got.Kind, got.Replaced, asJSON(t, got.Kept), got.WaitingReview,
				blockID, entry.Kind, entry.Replaced, asJSON(t, entry.Kept), entry.WaitingReview)
		}
	}
	return nodes
}

// decisionsQueryVersions is the id of the artifact row of the decisions query node of the issue
// key, "" where the issue holds none, and the newest version that node holds, 0 where it holds
// none: the node the tree read reads a version of `?view=decisions` from.
func decisionsQueryVersions(t *testing.T, database *store.Store, key string) (string, int) {
	t.Helper()
	var id *string
	var newest int
	if err := database.Pool.QueryRow(context.Background(), `
		select min(a.id::text), coalesce(max(v.number), 0)
		from artifacts a
		join graph_nodes n on n.kind = $2 and n.id = a.ref_key and n.supertag = $3 and n.attributes->>$4 = $5
		left join artifact_versions v on v.artifact_id = a.id
		where a.issue_key = $1`,
		key, graphstore.KindArtifact, graphstore.SupertagQuery, graphstore.AttributeQuery, graphstore.QueryDecisions).Scan(&id, &newest); err != nil {
		t.Fatalf("read the decisions query node of %s: %v", key, err)
	}
	return deref(id), newest
}

// TestTheDecisionsViewAnswersTheDecisionsQuery: an issue born converted and one that has not
// converted each hold decisionsViewSpec, with its ask a1 answered by a person and then closed by
// the agent's reading g2, a2 open, its decision d1, which holds the reading g1, kept by alice, d2,
// which alice's create wrote and so waits for nobody's review (R4), the agent's own decision d3
// waiting for review, and a constraint r1's constrained_by names. Each one's ?view=decisions
// answers every entry of the decisions read as the query's, keyed and shaped as that read answers
// it (requireDecisionsViewAsRead), the open question with its options, the kept decision with its
// keeper, alice's d2 waiting for nobody, the agent's d3 waiting, the reading under its decision and
// the reading under the answered ask's node, and no node of its query but an ask, a decision or a
// reading of a decision or of an answered ask. Its ?view=spec answers, as context, d1 and the
// answered a1, each with its shaped tuple to r1, and the constraint with r1's constrained_by, and
// neither the open a2, which shaped r2, nor d2 or d3, which shaped nothing. A version the decisions
// query node does not have is 404 QUERY_VERSION_NOT_FOUND on both issues; on the converted issue,
// version 1, the create's, answers the view as it stood at the revision its row records, without
// g2, or 404 QUERY_VERSION_NOT_RECORDED where its row records none (R8).
func TestTheDecisionsViewAnswersTheDecisionsQuery(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	for _, issueCase := range []struct {
		what        string
		key         string
		unconverted bool
	}{
		{"the issue born converted", "CORE-1", false},
		{"the issue that has not converted", "CORE-2", true},
	} {
		what := issueCase.what
		issue := createDigestIssue(t, handler, database, "CORE", "Decided", decisionsViewSpec(issueCase.key), issueCase.unconverted)
		if issue.Key != issueCase.key {
			t.Fatalf("%s is %s, want %s, which its shaped pointers name", what, issue.Key, issueCase.key)
		}
		settleIssue(t, documents, issue.Key)
		spec := readDecisionDocument(t, database, issue.Key, "spec")
		answered, open := blockAskID(t, handler, issue.Key, "a1"), blockAskID(t, handler, issue.Key, "a2")
		answerDecisionBlock(t, handler, answered, "bob", []string{"Urgency"}, "Urgency, then age.", nil)
		// The agent's reading g2 closes the person's answered a1: an agent's reading inserted into
		// a person's decision is taken (R32). The same upload writes d3, the agent's own decision,
		// which waits for review; d2, which alice's create wrote, is hers and waits for nobody's.
		agentUploadAs(t, handler, issue.Key, "spec.md",
			withAskReading(t, documentMarkdown(t, handler, spec.id), "a1", "g2", "The agent reads the answer as urgency before age.")+
				"\n:::decision{#d3}\nWe page the list.\n:::\n", nil)
		settleIssue(t, documents, issue.Key)
		kept := requireEntry(t, readEntries(t, handler, issue.Key), "the decision d1", refs.BlockNodeKind+":"+spec.address("d1"))
		keepBlock(t, handler, spec.id, "d1", kept.TextSHA256)
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/constraints",
			map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("%s: write a constraint: status=%d body=%s", what, written.Code, written.Body.String())
		}
		constraint := decodeBody[constraintRead](t, written)
		if pointed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+nodePath(spec.address("r1"), "pointers"),
			map[string]any{"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint.Address}, "alice"); pointed.Code != http.StatusOK {
			t.Fatalf("%s: point r1 at the constraint: status=%d body=%s", what, pointed.Code, pointed.Body.String())
		}

		read := readIssueDecisions(t, handler, issue.Key)
		view := treeRead(t, handler, issue.Key, "?view=decisions", "alice", false)
		if view.View != graphstore.QueryDecisions || view.Converted == issueCase.unconverted {
			t.Errorf("%s: ?view=decisions answers the view %q and converted %t", what, view.View, view.Converted)
		}
		nodes := requireDecisionsViewAsRead(t, what, view, read)

		// The fixture's entries, each as the case needs it.
		askNode, decisionNode := func(id string) string { return graphstore.KindAsk + ":" + id }, func(block string) string {
			return refs.BlockNodeKind + ":" + spec.address(block)
		}
		if node, held := nodes[askNode(open)]; !held || node.Ask == nil || len(node.Ask.Options) != 2 || node.Ask.Options[0].Label != "Inbox" ||
			node.Ask.Urgency != "high" || !node.Ask.Multiple || node.Decision != nil {
			t.Errorf("%s: ?view=decisions answers the open question a2 (held %t) as %s, want its two options, urgency high, multiple and no decision",
				what, held, asJSON(t, node))
		}
		if node, held := nodes[askNode(answered)]; !held || node.Decision == nil || node.Decision.Kind != "person" {
			t.Errorf("%s: ?view=decisions answers the answered ask a1 (held %t) as %s, want a person's decision", what, held, asJSON(t, node))
		}
		closing := spec.address("g2")
		askEntry := requireEntry(t, read.Entries, "the answered ask a1", askNode(answered))
		if !slices.ContainsFunc(askEntry.Readings, func(reading decisionReading) bool { return reading.Node.ID == closing }) {
			t.Fatalf("%s: the decisions read lists the readings %s under the answered ask a1, want the reading g2 (%s) that closes it",
				what, asJSON(t, askEntry.Readings), closing)
		}
		if held := view.nodesNamed(refs.BlockNodeKind, closing); len(held) != 1 || held[0].Role != treeRoleQuery || held[0].Supertag != refs.ReadingSupertag ||
			held[0].Parent == nil || held[0].Parent.Kind != graphstore.KindAsk || held[0].Parent.ID != answered {
			t.Errorf("%s: ?view=decisions answers the reading g2 that closes the answered ask a1 as %s, want it once, the query's reading, under the ask's node %s",
				what, asJSON(t, held), answered)
		}
		if node, held := nodes[decisionNode("d1")]; !held || node.Decision == nil || node.Decision.Kept == nil || node.Decision.Kept.KeptBy != "alice" ||
			node.Decision.Kept.KeptAt.IsZero() || node.Decision.WaitingReview {
			t.Errorf("%s: ?view=decisions answers the kept decision d1 (held %t) as %s, want it kept by alice, with when, and not waiting",
				what, held, asJSON(t, node.Decision))
		}
		if node, held := nodes[decisionNode("d2")]; !held || node.Decision == nil || node.Decision.Kept != nil || node.Decision.WaitingReview {
			t.Errorf("%s: ?view=decisions answers alice's decision d2 (held %t) as %s, want it unkept and waiting for nobody's review", what, held, asJSON(t, node.Decision))
		}
		if node, held := nodes[decisionNode("d3")]; !held || node.Decision == nil || node.Decision.Kept != nil || !node.Decision.WaitingReview {
			t.Errorf("%s: ?view=decisions answers the agent's decision d3 (held %t) as %s, want it waiting for review", what, held, asJSON(t, node.Decision))
		}
		if held := view.nodesNamed(refs.BlockNodeKind, spec.address("g1")); len(held) != 1 || held[0].Supertag != refs.ReadingSupertag {
			t.Errorf("%s: ?view=decisions answers the reading g1 as %s, want it once, a reading", what, asJSON(t, held))
		}
		for _, node := range view.Nodes {
			if node.Role != treeRoleQuery {
				continue
			}
			underDecision := node.Parent != nil && (node.Parent.Supertag == refs.DecisionSupertag || node.Parent.Kind == graphstore.KindAsk)
			if node.Kind != graphstore.KindAsk && node.Supertag != refs.DecisionSupertag && (node.Supertag != refs.ReadingSupertag || !underDecision) {
				t.Errorf("%s: ?view=decisions answers %s:%s (%s) as the query's, which is no ask, no decision and no reading of a decision or an answered ask",
					what, node.Kind, node.ID, node.Supertag)
			}
		}

		// The spec view carries the decision and the answered ask that shaped r1, and r1's
		// constraint, each with its tuple, and no ask nobody answered.
		specView := treeRead(t, handler, issue.Key, "?view=spec", "alice", false)
		requirement := treeEnd(refs.BlockNodeKind, spec.address("r1"))
		for _, tie := range []struct {
			name, kind string
			node       model.IssueTreeEnd
		}{
			{"the decision d1", refs.TupleShaped, treeEnd(refs.BlockNodeKind, spec.address("d1"))},
			{"the answered ask a1", refs.TupleShaped, treeEnd(graphstore.KindAsk, answered)},
		} {
			held := specView.nodesNamed(tie.node.Kind, tie.node.ID)
			if len(held) != 1 || held[0].Role != treeRoleContext || !specView.holdsTuple(tie.kind, tie.node, requirement) {
				t.Errorf("%s: ?view=spec answers %s as %s and its shaped tuple to r1 %t, want it once as context, with the tuple; it answers %v",
					what, tie.name, asJSON(t, held), specView.holdsTuple(tie.kind, tie.node, requirement), specView.addresses())
			}
		}
		constrained := treeEnd(graphstore.KindConstraint, constraint.ID)
		if held := specView.nodesNamed(constrained.Kind, constrained.ID); len(held) != 1 || held[0].Role != treeRoleContext ||
			!specView.holdsTuple(graphstore.TupleConstrainedBy, requirement, constrained) {
			t.Errorf("%s: ?view=spec answers r1's constraint as %s and r1's constrained_by %t, want it once as context, with the tuple",
				what, asJSON(t, held), specView.holdsTuple(graphstore.TupleConstrainedBy, requirement, constrained))
		}
		for _, node := range specView.Nodes {
			if node.Kind == graphstore.KindAsk && node.ID != answered || node.ID == spec.address("d2") || node.ID == spec.address("d3") {
				t.Errorf("%s: ?view=spec answers %s:%s, which is no answered ask and no decision that shaped one of its nodes", what, node.Kind, node.ID)
			}
		}

		// A version of the decisions query node answers as R8's rule of v= reads that version. A
		// version the node does not have is 404 QUERY_VERSION_NOT_FOUND on both issues: the issue
		// that has not converted holds no query node at all. The converted issue's node holds the
		// version 1 its create writes (R15), which answers the query's nodes as they stood at the
		// store revision its version_renders row records, so with no reading g2, which came after
		// it, and 404 QUERY_VERSION_NOT_RECORDED, naming version 1, where its row records none.
		query, newest := decisionsQueryVersions(t, database, issue.Key)
		if (query == "") != issueCase.unconverted || !issueCase.unconverted && newest < 1 {
			t.Fatalf("%s holds the decisions query node %q at version %d, want one at version 1 or above exactly where the issue is converted", what, query, newest)
		}
		requireRefusedNaming(t, what+": a version the decisions query does not have", treeResponse(t, handler, issue.Key, fmt.Sprintf("?view=decisions&v=%d", newest+1), "alice", false),
			http.StatusNotFound, "QUERY_VERSION_NOT_FOUND", fmt.Sprintf("decisions query of %s holds no version %d", issue.Key, newest+1))
		if query == "" {
			continue
		}
		first := treeResponse(t, handler, issue.Key, "?view=decisions&v=1", "alice", false)
		if treeReadViewsRecorded(t, database, query, 1) == 0 {
			requireRefusedNaming(t, what+": version 1 of the decisions query, which records no store revision", first, http.StatusNotFound, "QUERY_VERSION_NOT_RECORDED", "version 1")
			continue
		}
		if first.Code != http.StatusOK {
			t.Fatalf("%s: version 1 of the decisions query, which records the store revision it read: status=%d body=%s, want 200", what, first.Code, first.Body.String())
		}
		atFirst := decodeBody[model.IssueTreeRead](t, first)
		if atFirst.View != graphstore.QueryDecisions || atFirst.Version == nil || *atFirst.Version != 1 {
			t.Errorf("%s: ?view=decisions&v=1 answers the view %q at version %s, want decisions at version 1", what, atFirst.View, asJSON(t, atFirst.Version))
		}
		if held := (treeAnswer{IssueTreeRead: atFirst}).nodesNamed(refs.BlockNodeKind, closing); len(held) != 0 {
			t.Errorf("%s: ?view=decisions&v=1 answers the reading g2 %s, written after version 1 of the decisions query", what, closing)
		}
	}
}
