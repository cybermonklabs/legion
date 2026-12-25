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

func TestALensOnADeletedDocumentStaysLive(t *testing.T) {
	t.Parallel()
	settle := newSettleRigOn(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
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
		run  func()
	}{
		{"after delete", func() {
			removedDocument(t, settle.handler, document.ID)
			requireDeletedBy(t, settle.database, document.ID, "user", "alice")
		}},
		{"after restore", func() { restoredDocument(t, settle.handler, document.ID) }},
	} {
		step.run()
		for _, node := range stood {
			if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateLive {
				t.Errorf("%s, %s reads %s, want live", step.name, node, state)
			}
		}
		for read, answer := range reads() {
			if answer.status != http.StatusOK {
				t.Errorf("%s, %s answers %d %s, want 200", step.name, read, answer.status, answer.body)
			}
			for _, id := range before[read].ids {
				if !slices.Contains(answer.ids, id) {
					t.Errorf("%s, %s no longer names %s: %s", step.name, read, id, answer.body)
				}
			}
		}
	}
}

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

	markDeleted(t, rig.database, d.ID, 1)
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

	unmarkDeleted(t, rig.database, d.ID)
	for _, write := range writes {
		created(t, "once D is restored, "+write.name, rig.post(write.path, write.body, "alice"))
	}
}

// (refuseDeletedStandingDocument). On reasoningRig's issue alice uploads a document D, invokes a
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
	tuplesOut := func(address string) int64 {
		t.Helper()
		kind, id, _ := decodeNodeAddress(address)
		return countRows(t, rig.database, `select count(*) from graph_tuples where from_kind = $1 and from_id = $2`, refs.StoredKindOf(kind), id)
	}
	type write struct {
		body   map[string]any
		status int
		code   string
	}
	routes := []struct {
		route string
		on    [2]write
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

	markDeleted(t, rig.database, d.ID, 1)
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

	unmarkDeleted(t, rig.database, d.ID)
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
