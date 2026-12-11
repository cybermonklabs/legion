//go:build testhooks

package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// c-decision-node. A decision is a node of kind block and of the supertag decision, which the
// store's own supertag path declares with its values and its tuple kinds beside the types main
// carries. One write of a decision appends its shaped, from_ask and decided_by tuples and its
// certainty values, each carrying its writer and the event that write appended; the markdown
// read back renders shaped as serves is and never decided_by; the same markdown uploaded again
// retracts no shaped tuple; and an index pass leaves from_ask and decided_by standing. The author
// is the one the credential proved, never the one the markdown claimed, on each of the four
// paths a write takes - the upload, the editor operation, the issue's first document and the
// browser's settlement - and a later write, by the same writer or another, moves nothing of it.
// An answered ask holds no uncertainty: a write giving it one is refused, naming the attribute.
func TestDecisionNodeCarriesItsTuplesAndItsCertainty(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()

	// The schema the store installs is the one blocks.json declares at this head, with both
	// types, beside the five main carries, written through the store's supertag path.
	installed, err := schemanodes.Read(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the schema the store's nodes build: %v", err)
	}
	if installed.Version != pmdoc.BuiltSchemaVersion() {
		t.Fatalf("the installed schema is version %d, want %d, the version blocks.json declares", installed.Version, pmdoc.BuiltSchemaVersion())
	}
	types := map[string]pmdoc.BlockTypeSchema{}
	for _, typ := range installed.Types {
		types[typ.Name] = typ
	}
	var supertags []string
	rows, err := database.Pool.Query(ctx, `select id from graph_nodes where kind = 'supertag' order by id`)
	if err != nil {
		t.Fatalf("read the supertag nodes: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a supertag node: %v", err)
		}
		supertags = append(supertags, id)
	}
	rows.Close()
	for _, name := range []string{"callout", "ask", "requirement", "plan_task", "check", "decision", "reading"} {
		if _, declared := types[name]; !declared || !slices.Contains(supertags, name) {
			t.Errorf("the type %q: declared by the installed schema %t, a supertag node of the store %t; want both", name, declared, slices.Contains(supertags, name))
		}
	}
	if reading := types["reading"]; !slices.Equal(reading.Parents, []string{"decision", "ask"}) {
		t.Errorf("reading declares the parents %v, want [decision ask]", reading.Parents)
	}
	if ask := types["ask"]; ask.Content != "paragraph+ bullet_list?" {
		t.Errorf("ask declares the content rule %q, want main's paragraph+ bullet_list?", ask.Content)
	}
	decisionType := types["decision"].Attributes
	for name, kind := range map[string]pmdoc.BlockAttributeKind{
		"uncertainty": pmdoc.BlockAttributeEnum, "uncertainty_reason": pmdoc.BlockAttributeString,
		"shaped": pmdoc.BlockAttributeBlockList, "from_ask": pmdoc.BlockAttributeAsk, "decided_by": pmdoc.BlockAttributeActor,
	} {
		if attribute, declared := decisionType.Lookup(name); !declared || attribute.Kind != kind {
			t.Errorf("decision declares %s as %q (declared %t), want %q", name, attribute.Kind, declared, kind)
		}
	}
	if decidedBy := decisionType.Get("decided_by"); !decidedBy.Server || decidedBy.InMarkdown() {
		t.Errorf("decision's decided_by is server %t and in markdown %t, want the server's and never in markdown", decidedBy.Server, decidedBy.InMarkdown())
	}
	if shaped, declared := types["ask"].Attributes.Lookup("shaped"); !declared || shaped.Kind != pmdoc.BlockAttributeBlockList {
		t.Errorf("ask declares shaped as %q (declared %t), want block[]", shaped.Kind, declared)
	}

	// The issue's first document: three requirements, and a decision claiming bob.
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n"+
		":::requirement{#r3}\nThree.\n:::\n\n:::decision{#f1 decided_by=\"bob\"}\nThe first document decides.\n:::\n")
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	requireDecidedBy(t, database, "the issue's first document", spec.address("f1"), "alice")
	requireValue(t, database, spec.address("f1"), refs.ValueUncertainty, "")
	requireValue(t, database, spec.address("f1"), refs.ValueUncertaintyReason, "")

	// A person's answered ask, which the decision below settles. The write that creates its block
	// carries shaped: the settlement that opens the ask writes the ask's row and, in the same
	// transaction, the shaped tuple on the ask's node and its block_refs row marked with that
	// node, before any later index of the document.
	uploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n"+
		"Which transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n", "alice")
	settleIssue(t, documents, issue.Key)
	askID := blockAskID(t, handler, issue.Key, "a1")
	askShaped, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, askID, []string{refs.TupleShaped})
	if err != nil {
		t.Fatalf("read the shaped of the ask %s: %v", askID, err)
	}
	var opened int64
	var openedPayload model.ReferenceChangesPayload
	if err := database.Pool.QueryRow(ctx, `select id, payload from events where type = 'ask.opened' and payload->>'id' = $1`, askID).Scan(&opened, &openedPayload); err != nil {
		t.Fatalf("read the ask.opened of %s: %v", askID, err)
	}
	// The event names the block whose backlink count the new tie moved, as a version event names
	// what its block index moved, so a page reading counts off the event refreshes it.
	if !slices.ContainsFunc(openedPayload.ReferencesChanged, func(changed model.ChangedReference) bool {
		return changed.Kind == refs.BlockNodeKind && changed.ID == issue.Key+"/spec#r1"
	}) {
		t.Errorf("the ask.opened of %s names the changed references %+v, want the block %s/spec#r1 its shaped tie reaches", askID, openedPayload.ReferencesChanged, issue.Key)
	}
	if len(askShaped) != 1 || askShaped[0].ToKind != refs.BlockNodeKind || askShaped[0].ToID != issue.Key+"/spec#r1" {
		t.Fatalf("the ask %s states the shaped %+v once its settlement opened it, want one tuple to %s/spec#r1", askID, askShaped, issue.Key)
	}
	requireCaused(t, "the new ask's shaped", askShaped[0], "alice", opened)
	var marked int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from block_refs
		where block_id = 'a1' and kind = 'shaped' and node_kind = $1 and node_address = $2 and to_id = $3
	`, graphstore.KindAsk, askID, issue.Key+"/spec#r1").Scan(&marked); err != nil {
		t.Fatalf("read the new ask's shaped row: %v", err)
	}
	if marked != 1 {
		t.Fatalf("the new ask's shaped has %d block_refs rows marked ('ask', %s), want one", marked, askID)
	}
	answerDecisionBlock(t, handler, askID, "alice", []string{"REST"}, "", nil)
	expectRefusal(t, "uncertainty on the answered ask", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "asks.md", "content": ":::ask{#a1 urgency=\"med\" multiple=\"false\" uncertainty=\"low\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n",
		"precondition": uploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "asks.md"),
	}, "alice"), http.StatusBadRequest, "INVALID_MARKDOWN", `attribute "uncertainty"`)
	refusal := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "asks.md", "content": ":::ask{#a1 urgency=\"med\" multiple=\"false\" uncertainty=\"low\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n",
		"precondition": uploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "asks.md"),
	}, "alice")
	for _, never := range []string{"alice", "answer", "content", "paragraph"} {
		if strings.Contains(refusal.Body.String(), never) {
			t.Errorf("the refusal of uncertainty on the answered ask names %q, want the undeclared attribute alone: %s", never, refusal.Body.String())
		}
	}

	// The upload: one decision carrying each attribute, with a reading, and one claiming bob and
	// carrying no certainty at all.
	shaped := "dispatch://" + issue.Key + "/spec#b-r1 dispatch://" + issue.Key + "/spec#b-r2 dispatch://" + issue.Key + "/spec#b-r3"
	decided := "::::decision{#d1 shaped=\"" + shaped + "\" from_ask=\"dispatch://" + issue.Key + "/ask/" + askID +
		"\" uncertainty=\"low\" uncertainty_reason=\"A client that needs streaming would change it.\" decided_by=\"bob\"}\nWe chose REST.\n\n" +
		":::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n::::\n\n"
	upload := decided + ":::decision{#u1 decided_by=\"bob\"}\nThe upload decides.\n:::\n"
	uploadAs(t, handler, issue.Key, "choices.md", upload, "alice")
	decisions := readDecisionDocument(t, database, issue.Key, "choices-md")
	uploaded := versionEvent(t, database, decisions.id, 1)
	d1 := decisions.address("d1")
	requireSupertag(t, database, d1, "decision")
	requireSupertag(t, database, decisions.address("g1"), "reading")
	shapedTies := currentTies(t, database, d1, refs.TupleShaped)
	if len(shapedTies) != 3 {
		t.Fatalf("d1 states %d shaped tuples, want one for each of the three requirements: %+v", len(shapedTies), shapedTies)
	}
	for index, tuple := range shapedTies {
		if want := issue.Key + "/spec#r" + string(rune('1'+index)); tuple.ToKind != refs.BlockNodeKind || tuple.ToID != want {
			t.Errorf("shaped tuple %d of d1 reaches %s/%s, want block %s", index+1, tuple.ToKind, tuple.ToID, want)
		}
		requireCaused(t, "a shaped tuple of d1", tuple, "alice", uploaded)
	}
	if parents := currentTies(t, database, d1, graphstore.TuplePartOf); len(parents) != 1 || parents[0].ToKind != "artifact" || parents[0].ToID != decisions.refKey {
		t.Errorf("d1 states the part_of %+v, want one, to its document %s: its placement and its shaped stay apart", parents, decisions.refKey)
	}
	fromAsk := currentTies(t, database, d1, refs.TupleFromAsk)
	if len(fromAsk) != 1 || fromAsk[0].ToKind != graphstore.KindAsk || fromAsk[0].ToID != askID {
		t.Fatalf("d1 states the from_ask %+v, want the ask %s", fromAsk, askID)
	}
	requireCaused(t, "d1's from_ask", fromAsk[0], "alice", uploaded)
	requireCaused(t, "d1's decided_by", requireDecidedBy(t, database, "the upload", d1, "alice"), "alice", uploaded)
	// The Decisions read answers the question d1 settles on d1's own entry, from its from_ask tuple,
	// and an ask's own entry settles none.
	entries := readEntries(t, handler, issue.Key)
	if entry := requireEntry(t, entries, "d1", refs.BlockNodeKind+":"+d1); !slices.Equal(entry.FromAsk, []string{askID}) {
		t.Errorf("d1's entry answers the from_ask %v, want the ask %s its from_ask tuple reaches", entry.FromAsk, askID)
	}
	if entry := requireEntry(t, entries, "the ask d1 settles", graphstore.KindAsk+":"+askID); entry.FromAsk == nil || len(entry.FromAsk) != 0 {
		t.Errorf("the ask's own entry answers the from_ask %v, want [] (not null)", entry.FromAsk)
	}
	requireValue(t, database, d1, refs.ValueUncertainty, "low")
	requireValue(t, database, d1, refs.ValueUncertaintyReason, "A client that needs streaming would change it.")
	requireValueCaused(t, database, d1, refs.ValueUncertainty, "alice", uploaded)
	requireValueCaused(t, database, d1, refs.ValueUncertaintyReason, "alice", uploaded)
	if parents := currentTies(t, database, decisions.address("g1"), graphstore.TuplePartOf); len(parents) != 1 || parents[0].ToID != d1 {
		t.Errorf("the reading g1 states the part_of %+v, want d1, the decision it reads", parents)
	}
	if authors := currentTies(t, database, decisions.address("g1"), graphstore.TupleAuthoredBy); len(authors) != 1 || authors[0].ToID != "alice" {
		t.Errorf("the reading g1 states the authored_by %+v, want alice, whose credential the write proved", authors)
	}
	requireDecidedBy(t, database, "the upload", decisions.address("u1"), "alice")
	requireValue(t, database, decisions.address("u1"), refs.ValueUncertainty, "")
	requireValue(t, database, decisions.address("u1"), refs.ValueUncertaintyReason, "")

	// An agent's upload of a decision claiming a person, with no uncertainty at all - the write a
	// forged author needs: the stored author is the agent's session, which its credential proved.
	requireAgentWrite(t, "an agent's upload", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "agent.md", "content": ":::decision{#s1 decided_by=\"alice\"}\nThe agent decides.\n:::\n", "actor": sessionActor(),
	}), http.StatusCreated)
	agent := readDecisionDocument(t, database, issue.Key, "agent-md")
	requireDecidedByNode(t, database, "an agent's upload claiming alice", agent.address("s1"), graphstore.KindSession, decidingSession)
	requireValue(t, database, agent.address("s1"), refs.ValueUncertainty, "")
	requireValue(t, database, agent.address("s1"), refs.ValueUncertaintyReason, "")

	// The markdown read back renders shaped as serves is rendered, and no decided_by; the same
	// markdown uploaded again retracts no shaped tuple.
	markdown := documentMarkdown(t, handler, decisions.id)
	if !strings.Contains(markdown, `shaped="`+shaped+`"`) || strings.Contains(markdown, "decided_by") {
		t.Fatalf("choices.md reads back as\n%s\nwant d1's shaped rendered as serves is, %q, and no decided_by", markdown, `shaped="`+shaped+`"`)
	}
	uploadAs(t, handler, issue.Key, "choices.md", markdown, "alice")
	history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, d1, refs.TupleShaped)
	if err != nil {
		t.Fatalf("read the history of d1's shaped: %v", err)
	}
	for _, tuple := range history {
		if !tuple.Asserted {
			t.Errorf("uploading choices.md's own markdown retracted d1's shaped tuple to %s", tuple.ToID)
		}
	}
	if len(history) != 3 || len(currentTies(t, database, d1, refs.TupleShaped)) != 3 {
		t.Errorf("d1's shaped history holds %d tuples, want the three its first write appended and no other", len(history))
	}

	// The upload tries to alter the stored author, and another writer edits the decision.
	uploadAs(t, handler, issue.Key, "choices.md", decided+":::decision{#u1 decided_by=\"carol\"}\nThe upload decides again.\n:::\n", "alice")
	requireDecidedBy(t, database, "an upload claiming carol", decisions.address("u1"), "alice")
	uploadAs(t, handler, issue.Key, "choices.md", decided+":::decision{#u1}\nBob rewords the upload's decision.\n:::\n", "bob")
	requireDecidedBy(t, database, "another writer's upload", decisions.address("u1"), "alice")

	// An index pass over the document leaves from_ask and decided_by standing. The pass is read by
	// what it did: it indexes choices.md, the one document owed, at its newest version, so a pass
	// that indexed nothing cannot stand in for it.
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1`, decisions.id); err != nil {
		t.Fatalf("leave choices.md owed its block index: %v", err)
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_block_versions where version is null`).Scan(&owed); err != nil || owed != 1 {
		t.Fatalf("%d documents are owed their block index (%v), want choices.md alone", owed, err)
	}
	tick, err := documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("run the block-index reconciliation: %v", err)
	}
	newest := latestVersion(t, database, decisions.id).Number
	var indexed int
	if err := database.Pool.QueryRow(ctx, `select coalesce(version, 0) from document_block_versions where artifact_id = $1`, decisions.id).Scan(&indexed); err != nil {
		t.Fatalf("read the version choices.md is indexed at: %v", err)
	}
	if tick.Documents != 1 || tick.LiveAhead != 0 || tick.OwedDocuments != 0 || indexed != newest {
		t.Fatalf("the index pass read %+v and left choices.md indexed at version %d (0 for owed), want it to index that one document at its newest version %d and leave none owed",
			tick, indexed, newest)
	}
	t.Logf("the index pass indexed %d document, choices.md at version %d, and left %d owed", tick.Documents, indexed, tick.OwedDocuments)
	if held := currentTies(t, database, d1, refs.TupleFromAsk); len(held) != 1 || held[0].ToID != askID {
		t.Errorf("after an index pass d1 states the from_ask %+v, want the ask %s still standing", held, askID)
	}
	requireDecidedBy(t, database, "an index pass", d1, "alice")
	requireDecidedBy(t, database, "an index pass", decisions.address("u1"), "alice")

	// The first document's decision: a later write claiming carol moves nothing of it. The issue
	// is created once, so the claim reaches the same node through an edit of its spec.
	editSpec(t, handler, issue.Key, []map[string]any{
		{"op": "retype", "block": "f1", "type": "decision", "attributes": map[string]any{"decided_by": "carol"}},
		{"op": "insert", "after": "end", "markdown": "The spec grows.\n"},
	})
	requireDecidedBy(t, database, "the first document's decision after a claim of carol", spec.address("f1"), "alice")

	// An agent's issue: its first document holds a decision claiming alice, with no uncertainty,
	// and the stored author is the agent's session.
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Quarterly hiring forecast", "actor": sessionActor(),
		"spec": ":::decision{#s3 decided_by=\"alice\"}\nThe agent's first document decides.\n:::\n",
	})
	requireAgentWrite(t, "an agent's issue", created, http.StatusCreated)
	agentSpec := readDecisionDocument(t, database, decodeBody[model.Issue](t, created).Key, "spec")
	requireDecidedByNode(t, database, "an agent's first document claiming alice", agentSpec.address("s3"), graphstore.KindSession, decidingSession)
	requireValue(t, database, agentSpec.address("s3"), refs.ValueUncertainty, "")

	// The editor operation: a paragraph retyped into a decision claiming bob, then a retype
	// claiming carol, then an edit by another writer.
	uploadAs(t, handler, issue.Key, "editor.md", "The editor decides.\n", "alice")
	editor := readDecisionDocument(t, database, issue.Key, "editor-md")
	paragraph := blockIDsByText(t, handler, editor.id)["The editor decides."]
	editIssueDocument(t, handler, issue.Key, "editor-md", []map[string]any{{"op": "retype", "block": paragraph, "type": "decision", "attributes": map[string]any{"decided_by": "bob"}}})
	requireDecidedBy(t, database, "the editor operation", editor.address(paragraph), "alice")
	requireValue(t, database, editor.address(paragraph), refs.ValueUncertainty, "")
	editIssueDocument(t, handler, issue.Key, "editor-md", []map[string]any{
		{"op": "retype", "block": paragraph, "type": "decision", "attributes": map[string]any{"decided_by": "carol"}},
		{"op": "insert", "after": "end", "markdown": "More.\n"},
	})
	requireDecidedBy(t, database, "an editor operation claiming carol", editor.address(paragraph), "alice")
	editIssueDocumentAs(t, handler, issue.Key, "editor-md", "bob", []map[string]any{{"op": "replace", "find": "The editor decides.", "with": "Bob rewords the editor's decision."}})
	if markdown := documentMarkdown(t, handler, editor.id); !strings.Contains(markdown, "Bob rewords the editor's decision.") {
		t.Fatalf("bob's edit of the decision's own words left editor.md as\n%s", markdown)
	}
	requireDecidedBy(t, database, "another writer's edit of the decision's words", editor.address(paragraph), "alice")

	// An agent's editor operation: a decision it inserts claiming alice, with no uncertainty.
	requireAgentWrite(t, "an agent's editor operation", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/editor-md/edits", map[string]any{
		"ops":   []map[string]any{{"op": "insert", "after": "end", "markdown": ":::decision{#s2 decided_by=\"alice\"}\nThe agent's edit decides.\n:::\n"}},
		"actor": sessionActor(),
	}), http.StatusOK)
	requireDecidedByNode(t, database, "an agent's editor operation claiming alice", editor.address("s2"), graphstore.KindSession, decidingSession)
	requireValue(t, database, editor.address("s2"), refs.ValueUncertainty, "")

	// The browser's settlement: alice's editor writes a decision claiming bob and a Keep nobody
	// made, then sets carol on it; settlement stores each version, moves nothing of the author,
	// and overwrites the live tree's server-owned attributes with what the store holds, so no
	// editor reads a value the store does not hold.
	uploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
	browser := readDecisionDocument(t, database, issue.Key, "browser-md")
	peer := connectBrowserPeer(t, documents, browser.id)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, decisionNode("b1", "The browser decides.", pmdoc.BlockValues{
			"decided_by": "bob", "kept_by": "mallory", "kept_text_sum": "forged",
		}))
		return nil
	})
	peer.barrier(t)
	settleIssue(t, documents, issue.Key)
	if latestVersion(t, database, browser.id).Number < 2 {
		t.Fatalf("settlement wrote no version of the browser's decision")
	}
	requireDecidedBy(t, database, "the browser's settlement", browser.address("b1"), "alice")
	requireValue(t, database, browser.address("b1"), refs.ValueUncertainty, "")
	// The store held no author, Keep or kept sum of b1 when the settlement read it, so none of the
	// forged values stands in the live tree.
	requireLiveDecisionAttributes(t, database, peer, browser.id, "b1", map[string]any{})
	before := latestVersion(t, database, browser.id).Number
	peer.edit(t, func(tree *pmdoc.Node) error {
		for index, child := range tree.Children {
			if child.Type == "decision" {
				tree.Children[index] = decisionNode("b1", "The browser decides again.", pmdoc.BlockValues{"decided_by": "carol", "kept_by": "mallory"})
			}
		}
		return nil
	})
	peer.barrier(t)
	settleIssue(t, documents, issue.Key)
	if latestVersion(t, database, browser.id).Number <= before {
		t.Fatalf("settlement wrote no version of the browser's rewritten decision")
	}
	requireDecidedBy(t, database, "a browser's settlement claiming carol", browser.address("b1"), "alice")
	// The store holds alice as b1's author and no Keep, so the live tree reads alice and no
	// kept_by.
	requireLiveDecisionAttributes(t, database, peer, browser.id, "b1", map[string]any{"decided_by": "alice"})
}

// requireLiveDecisionAttributes fails unless the decision block id carries exactly want of its
// server-owned attributes, decided_by, kept_by and kept_text_sum, in the live document: as its
// stored history holds it (docs.StoredTreeForTest) and as the browser's editor holds it.
func requireLiveDecisionAttributes(t *testing.T, database *store.Store, peer *syncedPeer, artifactID, id string, want map[string]any) {
	t.Helper()
	stored, err := docs.StoredTreeForTest(context.Background(), database, artifactID)
	if err != nil {
		t.Fatalf("read the stored tree of %s: %v", artifactID, err)
	}
	peer.barrier(t)
	editor, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser editor's tree: %v", err)
	}
	for source, tree := range map[string]*pmdoc.Node{"the stored document": stored, "the browser's editor": editor} {
		var decision *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "decision" && node.ID() == id {
				decision = node
			}
			return decision == nil
		})
		if decision == nil {
			t.Fatalf("%s holds no decision %s", source, id)
		}
		got := map[string]any{}
		for _, name := range []string{"decided_by", "kept_by", "kept_text_sum"} {
			if value, held := decision.Attrs.Block[name]; held && value != nil {
				got[name] = value
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s shows decision %s with the server-owned attributes %v, want %v, which the store holds", source, id, got, want)
		}
	}
}
