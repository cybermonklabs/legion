package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document's delete leaves every lens on it live, and all that stands under each, and its
// restore leaves them as they were (spec requirement r-proposed): the
// delete keeps the document's row and makes no node statement, so the row each lens recorded still
// stands at the document's address and none of them is stale. On c-settle's rig (settleRig), alice
// makes a document of the spec's issue by typing a title, invokes a trade-off analysis LD on it
// with one finding FD, and the second agent invokes a lens LH on FD, reserved for itself, which
// alice may not see. Her DELETE /api/v1/artifacts/{id} answers 204, and the rows of LD, FD and LH
// read live and were last written by the transaction that wrote them before the delete, each its
// same xmin; her GET /api/v1/lenses?on= LD and GET /api/v1/references?to= LD, and the second
// agent's same two reads of LH, answer 200 and every id they answered before the delete. Her
// restore leaves each read and each row the same. A removal by a build before this one deletes
// the row, and the block-index tick's sweep then takes each lens on the removed document gone
// (TestTheOrphanSweepTakesEveryLensOnItsDocumentGone,
// TestTheSweepTakesTheLensesOnADocumentAnotherBuildStatedGone).
func TestALensOnADeletedDocumentStaysLiveThroughTheDeleteAndTheRestore(t *testing.T) {
	t.Parallel()
	settle := newSettleRig(t)
	document := emptyDocument(t, settle.handler, settle.issue.Key, "Notes kept.md")
	address := "dispatch://" + settle.issue.Key + "/artifact/" + document.Slug
	ld := settle.invoke(t, "alice's trade-off analysis LD on the document", settle.asAlice, map[string]any{
		"on": address, "kind": "trade-off", "findings": []string{"FD, the one finding of LD."},
	})
	fd := ld.Findings[0]
	lh := settle.invoke(t, "the second agent's lens LH on FD", settle.asSecond, map[string]any{
		"on": fd.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	stood := []string{ld.Address, fd.Address, lh.Address}
	writers := map[string]string{}
	for _, node := range stood {
		writers[node] = rowWriter(t, settle.database, node)
	}
	// reads is each reader's two reads of its lens, by the lens's address.
	reads := func() map[string]deletedReadAnswer {
		t.Helper()
		answers := map[string]deletedReadAnswer{}
		for _, reader := range []lensReader{{"alice", settle.asAlice, ld}, {"the second agent", settle.asSecond, lh}} {
			for _, route := range []string{"/api/v1/lenses?on=", "/api/v1/references?to="} {
				answers[reader.login+"'s GET "+route+reader.lens.Address] = deletedAnswerOf(reader.as(http.MethodGet, route+url.QueryEscape(reader.lens.Address), nil))
			}
		}
		return answers
	}
	before := reads()
	for read, answer := range before {
		if answer.status != http.StatusOK {
			t.Fatalf("before the delete, %s answers %d %s, want 200", read, answer.status, answer.body)
		}
	}

	for _, step := range []struct {
		name string
		take func()
	}{
		{"after DELETE /api/v1/artifacts/" + document.ID, func() { removedDocument(t, settle.handler, document.ID) }},
		{"after its restore", func() { restoredDocument(t, settle.handler, document.ID) }},
	} {
		step.take()
		for _, node := range stood {
			if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateLive {
				t.Errorf("%s, %s reads %s, want live: the delete keeps the row the lens recorded", step.name, node, state)
			}
			if writer := rowWriter(t, settle.database, node); writer != writers[node] {
				t.Errorf("%s, the row of %s was last written by transaction %s, want %s, which wrote it before the delete: the delete and the restore make no node statement",
					step.name, node, writer, writers[node])
			}
		}
		for read, answer := range reads() {
			was := before[read]
			if answer.status != http.StatusOK {
				t.Errorf("%s, %s answers %d %s, want 200 as before the delete", step.name, read, answer.status, answer.body)
			}
			for _, id := range was.ids {
				if !slices.Contains(answer.ids, id) {
					t.Errorf("%s, %s no longer names %s, which it named before the delete: %s", step.name, read, id, answer.body)
				}
			}
		}
	}
}

// rowWriter is the xmin of the row the store holds of the node address names, the id of the
// transaction that last wrote it, failing where it holds none.
func rowWriter(t *testing.T, database *store.Store, address string) string {
	t.Helper()
	kind, id, ok := decodeNodeAddress(address)
	if !ok {
		t.Fatalf("decode the node address %s", address)
	}
	var xmin string
	if err := database.Pool.QueryRow(context.Background(), `select xmin::text from graph_nodes where kind = $1 and id = $2`,
		refs.StoredKindOf(kind), id).Scan(&xmin); err != nil {
		t.Fatalf("read the xmin of the row of %s: %v", address, err)
	}
	return xmin
}

// reasoningWrites is how many nodes of the reasoning kinds a request writes - lenses, findings
// and risks - and how many tuples out of them the store holds.
func reasoningWrites(t *testing.T, database *store.Store) (nodes, tuples int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes
		        where kind = any($1) or (kind = $2 and id like $3)),
		       (select count(*) from graph_tuples
		        where from_kind = any($1) or (from_kind = $2 and from_id like $3))
	`, []string{graphstore.KindLens, graphstore.KindRisk}, refs.BlockNodeKind, graphstore.KindLens+"/%").Scan(&nodes, &tuples); err != nil {
		t.Fatalf("count the lenses, findings and risks and the tuples out of them: %v", err)
	}
	return nodes, tuples
}

// A write of a new lens, finding or risk under a deleted document is refused 410
// ARTIFACT_DELETED, naming who deleted the document and when, as a comment, an anchor or an ask
// on it is, and writes nothing; once the document is restored the same write is made
// (refuseDeletedDocumentParents). On reasoningRig's issue alice uploads a document D with one
// paragraph, invokes a pre-mortem LD on it and a trade-off analysis LB on its block, then deletes
// D. Each row is one write that, without the refusal, would store a node under D: a lens on D, a
// finding under LD, a risk under LD, and a finding under LB, whose part_of walk reaches D through
// its block. Each is refused 410 with alice's mark, and the store holds no more lenses, findings or
// risks, and no more tuples out of them, than before it. After alice restores D, each write
// answers 201. LD and LB, invoked before the delete, stay live throughout.
func TestANewLensFindingOrRiskUnderADeletedDocumentIsRefused(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	d := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "notes-d.md", "# D\n\nThe one paragraph of D.\n").Artifact
	address := "dispatch://" + rig.issue + "/artifact/" + d.Slug
	ld := rig.invoke(address, graphstore.LensKindPreMortem, "alice", nil)
	lb := rig.invoke(refs.BlockRef(address, firstBlockOf(t, rig.handler, d.ID)), "trade-off", "alice", nil)
	writes := []struct {
		name, path string
		body       map[string]any
	}{
		{"a lens on D", "/lenses", map[string]any{"on": address, "kind": "trade-off"}},
		{"a finding under LD", nodePath(ld.Address, "findings"), map[string]any{"text": "The import holds a lock."}},
		{"a risk under LD", "/risks", map[string]any{
			"lens": ld.Address, "heading": "The import stalls.", "early_warning": "Rows stop.", "prevention": "Batch it.",
		}},
		{"a finding under LB, on D's block", nodePath(lb.Address, "findings"), map[string]any{"text": "The paragraph says too little."}},
	}

	removedDocument(t, rig.handler, d.ID)
	for _, write := range writes {
		nodes, tuples := reasoningWrites(t, rig.database)
		requireDeletedAnswer(t, "while D is deleted, "+write.name, rig.post(write.path, write.body, "alice"))
		if afterNodes, afterTuples := reasoningWrites(t, rig.database); afterNodes != nodes || afterTuples != tuples {
			t.Errorf("while D is deleted, the refused %s moved the lenses, findings and risks from %d to %d and the tuples out of them from %d to %d",
				write.name, nodes, afterNodes, tuples, afterTuples)
		}
	}
	for _, lens := range []lensInvoked{ld, lb} {
		if state := storedNodeOf(t, rig.database, lens.Address).State; state != graphstore.StateLive {
			t.Errorf("while D is deleted, %s reads %s, want live: a lens invoked before the delete stays", lens.Address, state)
		}
	}

	restoredDocument(t, rig.handler, d.ID)
	for _, write := range writes {
		created(t, "once D is restored, "+write.name, rig.post(write.path, write.body, "alice"))
	}
}

// A write on a node that stands on a deleted document is refused 410 ARTIFACT_DELETED, naming who
// deleted the document and when, by each of the three routes that write a node that exists - its
// state, its settle and a pointer out of it - and writes no tuple; once the document is restored
// the same write is made (refuseDeletedStandingDocument). On reasoningRig's issue alice uploads a
// document D, invokes a trade-off analysis LD on it, writes both proposed and deletes D. Each row
// is one route, sent on D's own node and on LD: while D is deleted each write is refused 410 with
// alice's mark, the store holds no more tuples out of the node than before it, and the node still
// reads proposed. After alice restores D the settle settles both, the state route moves both to
// overtaken, and the pointer route retargets LD's has_kind; a pointer out of D's own node then
// answers what it answers for a live document, the store's 400 INVALID_POINTER, since no pointer
// goes out of a document.
func TestAWriteOnANodeThatStandsOnADeletedDocumentIsRefused(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	d := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "notes-d.md", "# D\n\nThe one paragraph of D.\n").Artifact
	awaitSettled(t, rig.database, d.ID)
	address := "dispatch://" + rig.issue + "/artifact/" + d.Slug
	ld := rig.invoke(address, "trade-off", "alice", nil)
	nodes := []struct{ name, address string }{{"D's own node", address}, {"LD, invoked on D before its delete", ld.Address}}
	for _, node := range nodes {
		rig.writeState(node.address, graphstore.StateProposed)
	}
	// tuplesOut is how many tuples the store holds out of the node address names.
	tuplesOut := func(address string) int64 {
		t.Helper()
		kind, id, _ := decodeNodeAddress(address)
		return countRows(t, rig.database, `select count(*) from graph_tuples where from_kind = $1 and from_id = $2`, refs.StoredKindOf(kind), id)
	}
	// write is one route's body for a node, and the status and the code the route answers it with
	// once D is restored ("" for none).
	type write struct {
		body   map[string]any
		status int
		code   string
	}
	routes := []struct {
		route string
		on    [2]write // D's own node, then LD
	}{
		{"settle", [2]write{{map[string]any{}, http.StatusOK, ""}, {map[string]any{}, http.StatusOK, ""}}},
		{"state", [2]write{
			{map[string]any{"state": graphstore.StateOvertaken}, http.StatusOK, ""},
			{map[string]any{"state": graphstore.StateOvertaken}, http.StatusOK, ""},
		}},
		{"pointers", [2]write{
			{map[string]any{"kind": graphstore.TupleHasKind, "action": pointerAppend, "to": "botec"}, http.StatusBadRequest, "INVALID_POINTER"},
			{map[string]any{"kind": graphstore.TupleHasKind, "action": pointerRetarget, "from": "trade-off", "to": "botec"}, http.StatusOK, ""},
		}},
	}

	removedDocument(t, rig.handler, d.ID)
	for _, route := range routes {
		for index, node := range nodes {
			what := "while D is deleted, POST .../nodes/{id}/" + route.route + " on " + node.name
			before := tuplesOut(node.address)
			requireDeletedAnswer(t, what, rig.post(nodePath(node.address, route.route), route.on[index].body, "alice"))
			if after := tuplesOut(node.address); after != before {
				t.Errorf("%s moved the tuples out of it from %d to %d", what, before, after)
			}
			if state := storedNodeOf(t, rig.database, node.address).State; state != graphstore.StateProposed {
				t.Errorf("%s left it %s, want proposed", what, state)
			}
		}
	}

	restoredDocument(t, rig.handler, d.ID)
	for _, route := range routes {
		for index, node := range nodes {
			want := route.on[index]
			response := rig.post(nodePath(node.address, route.route), want.body, "alice")
			if response.Code != want.status || (want.code != "" && responseCode(t, response) != want.code) {
				t.Errorf("once D is restored, POST .../nodes/{id}/%s on %s: status=%d body=%s, want %d %s",
					route.route, node.name, response.Code, response.Body.String(), want.status, want.code)
			}
		}
	}
}
