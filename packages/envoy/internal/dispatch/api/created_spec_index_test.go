package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createSpecIn creates an issue of project titled title with spec as alice, blocked by blockers;
// createSpecForIndex is the same create in the project DEBT.
func createSpecIn(t *testing.T, handler http.Handler, project, title, spec string, blockers ...string) model.Issue {
	t.Helper()
	return requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": project, "title": title, "spec": spec, "blocked_by": blockers, "force": true,
	}))
}

// createSpecForIndex creates an issue of the project DEBT titled title with spec as alice, blocked
// by blockers (createSpecIn).
func createSpecForIndex(t *testing.T, handler http.Handler, title, spec string, blockers ...string) model.Issue {
	t.Helper()
	return createSpecIn(t, handler, "DEBT", title, spec, blockers...)
}

// A create whose spec renders and holds 2,000 blocks or fewer writes its new spec's whole block
// index, references, block graph and typed nodes in its own transaction. A reader of the create's
// events, reading the store the moment they are published - settle is an hour and no block-index
// loop runs, so no settlement can have run - finds:
//   - a block row naming a live node caused by issue.created for every block the spec renders;
//   - the spec's mention of the issue it cites in refs and in block_refs, each stamped with
//     issue.created's id, and issue.created naming that issue;
//   - the decision and its reading as nodes of their supertags, the decision with its author, its
//     value, its part_of and its shaped, the reading with its part_of and authored_by, all caused by
//     issue.created, and the decision and the ask in the issue's Decisions read;
//   - the ask opened as settlement opens one: its node and row, its author's follow, its parts, its
//     references, its places and its shaped tie with that tie's block_refs projection, each caused
//     by its own ask.opened, which the create publishes right after issue.created;
//   - the requirement's, the check's and the plan task's nodes, live and caused by issue.created,
//     each with its part_of, and the check's and the plan task's serves with their block_refs rows.
//
// The create leaves no index debt - the spec stands indexed at version 1 with no mark - and no
// artifact.references_indexed is appended.
func TestACreateIndexesItsSpecWholeInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := testwait.Context(t)
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()
	requirement := "dispatch://DEBT-2/spec#b-r1"
	markdown := "An opening paragraph; see dispatch://" + target.Key + ".\n\n" +
		":::requirement{#r1}\nEvery read answers in a second.\n:::\n\n" +
		checkServing("c1", requirement) + "\n" +
		planTaskServing("t1", requirement) + "\n" +
		"::::decision{#d1 shaped=\"" + requirement + "\" uncertainty=\"low\"}\nUse Postgres.\n\n" +
		":::reading{#g1}\nThe agent reads this as one durable transaction.\n:::\n::::\n\n" +
		":::ask{#a1 shaped=\"" + requirement + "\"}\nWho owns dispatch://" + target.Key + "?\n\n" +
		"- Primary: dispatch://" + target.Key + "\n- Secondary: The next owner\n:::\n"
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEBT", "title": "Indexed in its own transaction", "spec": markdown, "force": true, "actor": sessionActor(),
	})
	requireAgentWrite(t, "create a spec within the inline bound", response, http.StatusCreated)
	issue := decodeBody[model.Issue](t, response)
	if issue.Key != "DEBT-2" {
		t.Fatalf("created %s, want DEBT-2, whose spec the shaped and serves ties name", issue.Key)
	}
	// The reader of the create's events reads now, before anything after the commit could have run.
	for index, want := range []string{"issue.created", "ask.opened"} {
		event := testwait.Receive(t, want+" published by the create", published)
		if event.Type != want || event.IssueKey == nil || *event.IssueKey != issue.Key || event.Seq != index+1 {
			t.Fatalf("publication %d = %+v, want %s on %s at seq %d", index, event, want, issue.Key, index+1)
		}
	}
	if issue.LastSeq != 2 {
		t.Fatalf("create answers last_seq %d, want both committed events", issue.LastSeq)
	}
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	created := versionWrittenBy(t, database, spec.id, 1).event

	// Every block the spec renders has its row and its live node, caused by issue.created.
	blocks := decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/artifacts/"+spec.id+"/blocks", nil, "alice"))
	if len(blocks) == 0 {
		t.Fatal("the spec renders no block")
	}
	rows, err := database.Pool.Query(ctx, `
		select b.block_id from document_blocks b
		join graph_nodes n on n.kind = 'block' and n.id = b.node_id
		where b.artifact_id = $1::text::uuid and b.changed_version = 1 and n.state <> $2 and n.source_event = $3
	`, spec.id, graphstore.StateGone, created)
	if err != nil {
		t.Fatalf("read the spec's block rows and nodes: %v", err)
	}
	indexed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the spec's block rows and nodes: %v", err)
	}
	var missing []string
	for _, block := range blocks {
		if !slices.Contains(indexed, block.ID) {
			missing = append(missing, block.ID)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("at issue.created the spec's blocks %v have no block row naming a live node caused by issue.created (%d of the %d blocks the spec renders do): its create left them to a settlement",
			missing, len(blocks)-len(missing), len(blocks))
	}

	// The spec's references: its mention of the cited issue in refs and in block_refs, stamped
	// with issue.created's id, which names the cited issue.
	if n := countRows(t, database, `
		select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2 and source_seq = $3
	`, spec.id, target.Key, created); n != 1 {
		t.Fatalf("at issue.created the spec's mention of %s has %d refs rows stamped with issue.created, want one", target.Key, n)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs where artifact_id = $1::text::uuid and kind = 'mentions' and to_kind = 'issue' and to_id = $2
	`, spec.id, target.Key); n == 0 {
		t.Fatalf("at issue.created the spec holds no block mention of %s", target.Key)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs where artifact_id = $1::text::uuid and kind = 'mentions' and to_kind = 'issue' and to_id = $2
		  and source_seq is distinct from $3
	`, spec.id, target.Key, created); n != 0 {
		t.Fatalf("at issue.created %d of the spec's block mentions of %s are not stamped with issue.created", n, target.Key)
	}
	if references := createdIssueReferences(t, database, issue.Key); !namesReference(references, "issue", target.Key) {
		t.Fatalf("issue.created names %v, want the spec's cited issue %s among them", references, target.Key)
	}

	// The decision and its reading, with their tuples, caused by issue.created, and the decision in
	// the Decisions read.
	entries := readEntries(t, handler, issue.Key)
	requireEntry(t, entries, "the new decision at the commit", refs.BlockNodeKind+":"+spec.address("d1"))
	requireSupertag(t, database, spec.address("d1"), refs.DecisionSupertag)
	requireSupertag(t, database, spec.address("g1"), refs.ReadingSupertag)
	decider := requireDecidedByNode(t, database, "the create's decision", spec.address("d1"), graphstore.KindSession, decidingSession)
	if decider.SourceEvent != created {
		t.Fatalf("the decision's author is caused by %d, want issue.created %d", decider.SourceEvent, created)
	}
	requireValue(t, database, spec.address("d1"), refs.ValueUncertainty, "low")
	for _, relation := range []struct{ address, kind, toKind, toID string }{
		{spec.address("d1"), graphstore.TuplePartOf, graphstore.KindArtifact, spec.refKey},
		{spec.address("d1"), refs.TupleShaped, refs.BlockNodeKind, spec.address("r1")},
		{spec.address("g1"), graphstore.TuplePartOf, refs.BlockNodeKind, spec.address("d1")},
		{spec.address("g1"), graphstore.TupleAuthoredBy, graphstore.KindSession, decidingSession},
		{spec.address("r1"), graphstore.TuplePartOf, graphstore.KindArtifact, spec.refKey},
		{spec.address("c1"), graphstore.TuplePartOf, graphstore.KindArtifact, spec.refKey},
		{spec.address("t1"), graphstore.TuplePartOf, graphstore.KindArtifact, spec.refKey},
		{spec.address("c1"), refs.TupleServes, refs.BlockNodeKind, spec.address("r1")},
		{spec.address("t1"), refs.TupleServes, refs.BlockNodeKind, spec.address("r1")},
	} {
		held := currentTies(t, database, relation.address, relation.kind)
		if len(held) != 1 || held[0].ToKind != relation.toKind || held[0].ToID != relation.toID || held[0].SourceEvent != created {
			t.Fatalf("at issue.created %s %s = %+v, want one to %s:%s caused by issue.created %d",
				relation.address, relation.kind, held, relation.toKind, relation.toID, created)
		}
	}

	// The requirement, the check and the plan task: live nodes of the supertag block caused by
	// issue.created, and the serves' block_refs rows.
	for _, block := range []string{"r1", "c1", "t1"} {
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, spec.address(block))
		if err != nil || !held {
			t.Fatalf("at issue.created the create wrote no node of %s (%v)", spec.address(block), err)
		}
		if node.Supertag != refs.BlockSupertag || node.State != graphstore.StateLive || node.SourceEvent != created {
			t.Fatalf("at issue.created the node of %s is %+v, want a live block caused by issue.created %d", spec.address(block), node, created)
		}
	}
	for _, from := range []string{"c1", "t1"} {
		if n := countRows(t, database, `
			select count(*) from block_refs where artifact_id = $1::text::uuid and block_id = $2 and kind = $3
			  and to_kind = $4 and to_id = $5 and node_kind = $4 and node_address = $6 and created_version = 1
		`, spec.id, from, refs.TupleServes, refs.BlockNodeKind, spec.address("r1"), spec.address(from)); n != 1 {
			t.Fatalf("at issue.created %s's serves has %d block_refs projections, want one", from, n)
		}
	}

	// The ask, opened as settlement opens one, each of its facts caused by its own ask.opened.
	var askID string
	var opened int64
	if err := database.Pool.QueryRow(ctx, `
		select q.id::text, e.id from asks q join events e
		  on e.issue_key = q.issue_key and e.type = 'ask.opened' and e.payload->>'id' = q.id::text
		where q.block_artifact_id = $1 and q.block_id = 'a1'
	`, spec.id).Scan(&askID, &opened); err != nil {
		t.Fatalf("read the ask the create opened and its ask.opened: %v", err)
	}
	requireEntry(t, entries, "the new ask at the commit", graphstore.KindAsk+":"+askID)
	var initialized bool
	if err := database.Pool.QueryRow(ctx, `
		select q.node_kind = 'ask' and q.node_address = q.id::text and q.state = 'open'
		       and exists (select from graph_nodes n where n.kind = 'ask' and n.id = q.id::text and n.source_event = $2)
		       and (select count(*) from ask_followers f where f.ask_id = q.id and f.session_id = $3) = 1
		       and (select count(*) from graph_tuples t where t.from_kind = 'ask' and t.from_id = q.id::text
		              and t.kind = 'followed_by' and t.to_kind = 'session' and t.to_id = $3
		              and t.source_event = $2 and t.asserted) = 1
		       and (select count(*) from ask_blocks b where b.ask_id = q.id and b.position is not null) = 3
		       and exists (select from ask_block_state s where s.ask_id = q.id and s.revision = 1 and s.owed_at is null)
		       and exists (select from ask_block_refs r where r.ask_id = q.id and r.source_seq = $2)
		       and exists (select from refs r where r.from_kind = 'ask' and r.from_id = q.id::text and r.source_seq = $2)
		       and not exists (select from graph_tuples t where t.from_kind = 'ask' and t.from_id = q.id::text
		                       and t.source_event <> $2)
		from asks q where q.id = $1::uuid
	`, askID, opened, decidingSession).Scan(&initialized); err != nil || !initialized {
		t.Fatalf("at issue.created the ask's node, row, follow, parts, references or cause is missing: initialized=%t err=%v", initialized, err)
	}
	places, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, askID,
		[]string{graphstore.TupleAnchoredTo, graphstore.TuplePartOf})
	if err != nil || len(places) != 2 {
		t.Fatalf("ask places = %+v, %v; want its anchor and its document", places, err)
	}
	for _, place := range places {
		if place.ToKind != graphstore.KindArtifact || place.ToID != spec.refKey || place.SourceEvent != opened {
			t.Fatalf("ask place = %+v, want the spec %s caused by ask.opened %d", place, spec.refKey, opened)
		}
	}
	if held, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, askID, []string{refs.TupleShaped}); err != nil ||
		len(held) != 1 || held[0].ToKind != refs.BlockNodeKind || held[0].ToID != spec.address("r1") || held[0].SourceEvent != opened {
		t.Fatalf("the opened ask's shaped = %+v (%v), want one to %s caused by ask.opened %d", held, err, spec.address("r1"), opened)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs where artifact_id = $1::text::uuid and block_id = 'a1' and kind = $2
		  and node_kind = $3 and node_address = $4 and to_kind = $5 and to_id = $6
	`, spec.id, refs.TupleShaped, graphstore.KindAsk, askID, refs.BlockNodeKind, spec.address("r1")); n != 1 {
		t.Fatalf("the opened ask's shaped tie has %d block_refs projections on its node, want one", n)
	}

	// No index debt and no settlement event.
	requireIndexedAt(t, database, spec.id, 1)
	if n := countRows(t, database, `
		select count(*) from document_block_versions where artifact_id = $1::text::uuid
		  and (version is null or store_owed_at is not null)
	`, spec.id); n != 0 {
		t.Fatalf("the create left its spec owing an index")
	}
	if n := countRows(t, database, `select count(*) from events where type = $1`, docs.ReferencesIndexedEvent); n != 0 {
		t.Fatalf("the create appended %d settlement events, want none", n)
	}
}

// A create queues every ask of its spec before any of them reads the spec's question map, so a
// bare `#id` one ask writes names another ask of the same spec whichever of the two comes first:
// q1's question names q2, the ask after it, and q2's names q1. Each stores its edge to the other
// ask, and each one's ask.opened names the other among the targets it moved, in the create's own
// transaction: settle is an hour, so no settlement runs.
func TestACreatedSpecsAsksNameEachOtherByTheirIDs(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := testwait.Context(t)
	createReferenceAPIProject(t, handler, "DEBT")
	external := createSpecForIndex(t, handler, "External reference target", ":::ask{#external}\nWhich external owner?\n:::\n")
	var externalAsk string
	if err := database.Pool.QueryRow(ctx, `
		select id::text from asks where block_artifact_id = $1::text::uuid and block_id = 'external'
	`, external.PrimaryArtifactID).Scan(&externalAsk); err != nil {
		t.Fatal(err)
	}
	issue := createSpecForIndex(t, handler, "Two asks citing each other",
		":::ask{#q1}\nIs #q2 the one to settle first, beside "+external.Key+" and dispatch://"+external.Key+"/spec and dispatch://"+external.Key+"/ask/"+externalAsk[:8]+"? DEBT-2 and dispatch://DEBT-2/spec name this create.\n:::\n\n:::ask{#q2}\nWhich way, once #q1 is answered?\n:::\n")
	if issue.Key != "DEBT-2" {
		t.Fatalf("mixed self-reference fixture created %s, want DEBT-2", issue.Key)
	}
	asks := map[string]string{}
	for _, block := range []string{"q1", "q2"} {
		var id string
		if err := database.Pool.QueryRow(ctx, `
			select id::text from asks where block_artifact_id = $1::text::uuid and block_id = $2
		`, issue.PrimaryArtifactID, block).Scan(&id); err != nil {
			t.Fatalf("read the ask the create opened for %s: %v", block, err)
		}
		asks[block] = id
	}
	for _, pair := range []struct{ citing, cited string }{{"q1", "q2"}, {"q2", "q1"}} {
		citing, cited := asks[pair.citing], asks[pair.cited]
		if edges := questionEdges(t, database, "ask", citing, cited); edges != 1 {
			t.Errorf("%s's `#%s` edges to %s = %d, want 1", pair.citing, pair.cited, cited, edges)
		}
		var payload string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(payload->'references_changed', '[]'::jsonb)::text from events
			where issue_key = $1 and type = 'ask.opened' and payload->>'id' = $2
		`, issue.Key, citing).Scan(&payload); err != nil {
			t.Fatalf("read the ask.opened of %s: %v", pair.citing, err)
		}
		var moved []model.ChangedReference
		if err := json.Unmarshal([]byte(payload), &moved); err != nil {
			t.Fatalf("decode the targets the ask.opened of %s moved: %v", pair.citing, err)
		}
		if !namesReference(moved, "ask", cited) {
			t.Errorf("the ask.opened of %s names %+v, want the ask %s of %s among them", pair.citing, moved, cited, pair.cited)
		}
		if pair.citing == "q1" {
			for _, want := range []model.ChangedReference{
				{Kind: "issue", ID: external.Key}, {Kind: "issue", ID: issue.Key},
				{Kind: "ask", ID: externalAsk},
				{Kind: "artifact", ID: external.PrimaryArtifactID},
				{Kind: "artifact", ID: issue.PrimaryArtifactID},
			} {
				if !namesReference(moved, want.Kind, want.ID) {
					t.Errorf("the mixed ask.opened names %+v, want %s/%s", moved, want.Kind, want.ID)
				}
			}
		}
	}
	for _, target := range []refs.Target{
		{Kind: "issue", ID: external.Key}, {Kind: "issue", ID: issue.Key},
		{Kind: "artifact", ID: external.Key + "/spec"},
		{Kind: "artifact", ID: issue.Key + "/spec"},
		{Kind: "ask", ID: externalAsk}, {Kind: "ask", ID: asks["q2"]},
	} {
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from refs where from_kind = 'ask' and from_id = $1 and to_kind = $2 and to_id = $3
		`, asks["q1"], target.Kind, target.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("the mixed ask's references to %s/%s = %d, want 1", target.Kind, target.ID, count)
		}
	}
}

// runCreatedSpecIndexPass runs one pass of the block-index reconciliation from the start.
func runCreatedSpecIndexPass(t testing.TB, service *docs.Service) docs.BlockIndexTick {
	t.Helper()
	tick, err := service.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("run the block-index reconciliation: %v", err)
	}
	return tick
}

// A create of a spec past the inline bound leaves its blocks to the reconciliation, but the
// nodes its create wrote of its requirements, checks and plan tasks
// (docs' indexBeside) are no less the store's: a write that drops one before the spec's first
// index states its node gone, and the reconciliation that then indexes the latest version leaves
// it gone. An edit indexes its own version whatever its size (docs' writeVersionTx calls
// indexDocument), so its block index's first indexing of a document no pass has indexed states the
// node gone (refs.PlanBlocks), whether that version is past the bound or within it. A whole-text
// upload past the bound leaves its version's blocks to the reconciliation, and its typed-node pass
// over the empty index states the node gone at the upload's commit (refs.PlanDecisionNodes). The
// reconciliation's first indexing would state it gone as well, only later, so the upload is the one
// case that tells that branch of PlanDecisionNodes from its absence: with the branch's condition
// made false, r2 is still live after the upload, and the check there fails, while the check after
// the reconciliation passes. The bound is lowered to one block (deferBlockIndexBlocks), so the spec
// passes it with three paragraphs' worth of blocks.
func TestAnEditOfASpecPastTheBoundStatesGoneTheCreatedNodesItDrops(t *testing.T) {
	t.Parallel()
	// edit deletes drops from the spec in one edit.
	edit := func(drops ...string) func(*testing.T, http.Handler, *store.Store, model.Issue) {
		return func(t *testing.T, handler http.Handler, _ *store.Store, issue model.Issue) {
			t.Helper()
			ops := make([]map[string]any, 0, len(drops))
			for _, block := range drops {
				ops = append(ops, map[string]any{"op": "delete", "block": block})
			}
			editSpec(t, handler, issue.Key, ops)
		}
	}
	// upload replaces the spec with a text past the bound that holds r1 and not r2, and requires
	// the write to be version 2 of the spec's own document with its block index deferred, no
	// version of it indexed yet.
	upload := func(t *testing.T, handler http.Handler, database *store.Store, issue model.Issue) {
		t.Helper()
		uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md",
			"An opening paragraph.\n\n:::requirement{#r1}\nEvery read answers in a second.\n:::\n")
		if uploaded.Artifact.ID != issue.PrimaryArtifactID || uploaded.Version.Number != 2 {
			t.Fatalf("the upload wrote %s version %d, want the spec %s's version 2", uploaded.Artifact.ID, uploaded.Version.Number, issue.PrimaryArtifactID)
		}
		if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
			t.Fatalf("the upload left the spec's blocks indexed at version %d, want its block index deferred, no version indexed", *indexed)
		}
	}
	for _, write := range []struct {
		name, wrote   string
		write         func(t *testing.T, handler http.Handler, database *store.Store, issue model.Issue)
		kept, dropped []string
	}{
		{"an edit keeping r1, its version past the bound, which the edit indexes all the same", "the edit", edit("r2"), []string{"r1"}, []string{"r2"}},
		{"an edit dropping both, within the bound, which the edit indexes", "the edit", edit("r1", "r2"), nil, []string{"r1", "r2"}},
		{"an upload past the bound dropping r2, which the reconciliation indexes", "the upload", upload, []string{"r1"}, []string{"r2"}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, deferBlockIndexBlocks: 1})
			createReferenceAPIProject(t, handler, "DEBT")
			issue := createSpecForIndex(t, handler, "Past the bound",
				"An opening paragraph.\n\n:::requirement{#r1}\nEvery read answers in a second.\n:::\n\n:::requirement{#r2}\nEvery write is idempotent.\n:::\n")
			write.write(t, handler, database, issue)
			requireStates := func(when string) {
				t.Helper()
				for _, want := range []struct {
					blocks []string
					state  string
				}{{write.kept, graphstore.StateLive}, {write.dropped, graphstore.StateGone}} {
					for _, block := range want.blocks {
						node, held, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, refs.BlockNodeKind, issue.Key+"/spec#"+block)
						if err != nil || !held || node.State != want.state {
							t.Fatalf("%s: the node of %s is %+v (held %t, %v), want %s", when, block, node, held, err, want.state)
						}
					}
				}
			}
			requireStates("after " + write.wrote)
			if n := countRows(t, database, `select count(*) from document_indexed_versions where artifact_id = $1 and version = 1`, issue.PrimaryArtifactID); n != 0 {
				t.Fatalf("%s indexed version 1 past the bound, want main's deferred rule", write.wrote)
			}
			runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
			requireIndexedAt(t, database, issue.PrimaryArtifactID, 2)
			requireStates("after the reconciliation")
		})
	}
}
