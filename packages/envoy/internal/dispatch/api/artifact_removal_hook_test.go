package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// removeWithTheHook sends POST /api/v1/artifacts/{id}/_test/remove as alice, who made the artifact.
func removeWithTheHook(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/remove", nil, "alice")
}

// artifactRowHeld reports whether the artifacts table still holds the row of id.
func artifactRowHeld(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists(select 1 from artifacts where id = $1)`, id).Scan(&held); err != nil {
		t.Fatalf("read the artifact row of %s: %v", id, err)
	}
	return held
}

// everyArtifactIDColumn is every uuid column of the catalogue whose name ends in artifact_id.
// Several of those carry no foreign key on purpose, so that a migration that adds the column
// takes no lock on the large table a key would point at, and they are the reason this reading
// stands beside the keys (everyArtifactKey).
func everyArtifactIDColumn(t *testing.T, database *store.Store) []artifactColumn {
	t.Helper()
	const where = `
		from information_schema.columns c
		join information_schema.tables t
		  on t.table_schema = c.table_schema and t.table_name = c.table_name and t.table_type = 'BASE TABLE'
		where c.table_schema = 'public' and c.column_name like '%artifact\_id' and c.data_type = 'uuid'
	`
	return catalogueColumns(t, database, "the uuid columns named artifact_id",
		`select c.table_name, c.column_name `+where+` order by 1, 2`,
		`select count(*)::int `+where)
}

// censusExempt are the uuid columns named artifact_id whose value is no record of the artifact it
// names, so the census reads past them. document_search_backfill.artifact_id is the search fill's
// keyset cursor (migration 20261101182501): a position in the fill, and the boot's fill reads that
// one row every time, so a removal leaves it where it is. The three revision tables of the
// question map hold the document's key as it stood and carry no foreign key; no row of them is
// deleted but by a fold, so a key taken again keeps rising from where it stood, and the removal's
// own move of the document leaves a row there by design.
var censusExempt = []artifactColumn{
	{table: "document_search_backfill", column: "artifact_id"},
	{table: "question_document_revisions", column: "artifact_id"},
	{table: "question_owner_revisions", column: "artifact_id"},
	{table: "question_version_revisions", column: "artifact_id"},
}

// assertNoRowNamesTheDocument is the census: no row of the catalogue names the removed artifact.
// It reads the catalogue twice - every foreign key to artifacts(id), and every uuid column whose
// name ends in artifact_id but those censusExempt names - and then refs, where a row written from
// the document holds its uuid in from_id under no key at all. An exempt column the catalogue no
// longer holds fails the census, so the exemption cannot outlive the column it is for.
func assertNoRowNamesTheDocument(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	keys := everyArtifactKey(t, database)
	columns := everyArtifactIDColumn(t, database)
	if len(keys) == 0 || len(columns) < len(keys) {
		t.Fatalf("the census read %d foreign keys and %d uuid artifact_id columns; every key's column is one of those columns",
			len(keys), len(columns))
	}
	for _, exempt := range censusExempt {
		if !slices.Contains(columns, exempt) {
			t.Fatalf("the census exempts %s, which is not one of the uuid artifact_id columns it read: %v", exempt, columns)
		}
	}
	for _, column := range slices.Concat(keys, columns) {
		if slices.Contains(censusExempt, column) {
			continue
		}
		var held bool
		if err := database.Pool.QueryRow(ctx,
			`select exists(select 1 from `+column.table+` where `+column.column+` = $1)`, artifactID).Scan(&held); err != nil {
			t.Fatalf("read %s for the removed artifact: %v", column, err)
		}
		if held {
			t.Fatalf("%s still holds a row for the removed artifact %s", column, artifactID)
		}
	}
	var cited bool
	if err := database.Pool.QueryRow(ctx,
		`select exists(select 1 from refs where from_id = $1)`, artifactID).Scan(&cited); err != nil {
		t.Fatalf("read refs for the removed artifact: %v", err)
	}
	if cited {
		t.Fatalf("refs still holds a row for the removed artifact %s", artifactID)
	}
}

// removedEvent is the payload an artifact.removed event carries: the artifact as it was.
type removedEvent struct {
	Artifact model.Artifact `json:"artifact"`
}

// assertRemovedWhole fails unless the artifact went as a removal takes one: no artifact row and no
// row of the catalogue naming it (assertNoRowNamesTheDocument), one artifact.removed event on its
// issue carrying it, and its node stated gone under that event.
func assertRemovedWhole(t *testing.T, handler http.Handler, database *store.Store, issueKey string, artifact model.Artifact) {
	t.Helper()
	if artifactRowHeld(t, database, artifact.ID) {
		t.Fatalf("the artifact row of %s is still there after the removal", artifact.Slug)
	}
	if read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID, nil, "alice"); read.Code != http.StatusNotFound ||
		decodeBody[refusedWrite](t, read).Code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("the read of the removed %s: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", artifact.Slug, read.Code, read.Body.String())
	}
	assertNoRowNamesTheDocument(t, database, artifact.ID)

	removals := 0
	for _, event := range issueEvents(t, handler, issueKey) {
		if event.Type != "artifact.removed" {
			continue
		}
		var payload removedEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the artifact.removed payload %s: %v", event.Payload, err)
		}
		if payload.Artifact.ID == artifact.ID {
			removals++
		}
	}
	if removals != 1 {
		t.Fatalf("%s holds %d artifact.removed events of %s, want one", issueKey, removals, artifact.Slug)
	}
	requireDocumentNode(t, database, artifact.RefKey, graphstore.StateGone, artifactEvent(t, database, "artifact.removed", artifact.ID))
}

// requireBlockNodesGone fails unless every block node of blocks, a removed document's as they
// stood before the removal, is gone, and each of them that was live then is caused by the
// removal's event and states gone as its newest state (requireNode), under that event and by
// alice, who removed the document.
func requireBlockNodesGone(t *testing.T, database *store.Store, blocks []graphstore.Node, event int64) {
	t.Helper()
	for _, block := range blocks {
		if block.State == graphstore.StateLive {
			if newest := requireNode(t, database, refs.BlockNodeKind, block.ID, graphstore.StateGone, event); newest.Who.ID != "alice" {
				t.Errorf("the newest state tuple of block %s is stated by %+v, want alice", block.ID, newest.Who)
			}
			continue
		}
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, refs.BlockNodeKind, block.ID)
		if err != nil || !held {
			t.Fatalf("the store holds no node of block %s (held %t, %v)", block.ID, held, err)
		}
		if node.State != graphstore.StateGone {
			t.Errorf("block %s of the removed document is %s, want gone", block.ID, node.State)
		}
	}
}

// blockMentions is every mention the store states now out of the block nodes at addresses.
func blockMentions(t *testing.T, database *store.Store, addresses []string) []graphstore.Tuple {
	t.Helper()
	var mentions []graphstore.Tuple
	for _, address := range addresses {
		current, err := graphstore.CurrentOut(context.Background(), database.Pool, refs.BlockNodeKind, address, []string{"mentions"})
		if err != nil {
			t.Fatalf("read the mentions out of block %s: %v", address, err)
		}
		mentions = append(mentions, current...)
	}
	return mentions
}

// citedIssueBacklinks is how many backlinks the issue key counts as alice reads them, the count
// of graph_edges' arms into it (refs.BacklinkCounts).
func citedIssueBacklinks(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	counts, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, "issue", []string{key}, nil)
	if err != nil {
		t.Fatalf("count the backlinks of %s: %v", key, err)
	}
	return counts[key]
}

// The test hook POST /api/v1/artifacts/{id}/_test/remove physically removes what a browser test
// uploads in every run of a timed act, where DELETE keeps a document's rows for its restore and
// refuses a picture. A document that holds written versions and a picture each go whole: 204 and
// no body, no artifact row and no row of the catalogue naming it, artifact.removed on the issue,
// and the artifact's node stated gone under that event. The written document's blocks go with it:
// each block node the store held live is stated gone under the same event, by the person who
// removed it, and states no link any more, so the issue its passage cited, which counted that link
// while the document stood, counts after the removal what it counted before the document cited it.
// The removal's own refusals hold - the issue's primary document, a project's document and an
// artifact of an agent's conversation - and without DISPATCH_TEST_HOOKS the route is not mounted:
// 404, and the artifact stays.
func TestTheRemovalHookRemovesAWrittenDocumentAndAPictureWhole(t *testing.T) {
	t.Parallel()
	// The settlement is held back past the run (pastTheRun), so the written document's second
	// version is the one this test settles, at once through the server's own settlement
	// (settleDocumentNow), and no settlement of the server's own runs beside it.
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, settle: pastTheRun})
	spec := createInteractionIssue(t, handler, "TEST", "A spec of its own", "# Spec\n\nA passage.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}

	t.Run("a document with a written version goes whole", func(t *testing.T) {
		issue := titleIssue(t, handler, "A document a test wrote in")
		cited := titleIssue(t, handler, "An issue the notes cite")
		// What the cited issue counts before the document cites it: its own spec's attachment.
		uncited := citedIssueBacklinks(t, database, cited.Key)
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Written notes",
			"# Notes\n\nA passage citing dispatch://"+cited.Key+".\n").Artifact
		// The document is written in and settled: a second version holding words, and the
		// stored updates it settled. The settlement appends the version's event and what its block
		// index stated under it, as every version a person writes does.
		if _, err := replaceDocumentText(database, deps.Docs, document.ID,
			"# Notes\n\nA passage, written again, citing dispatch://"+cited.Key+".\n", alice); err != nil {
			t.Fatalf("write in the document: %v", err)
		}
		settleDocumentNow(t, deps.Docs.(*docs.Service), database, document.ID)
		if versions := readDocument(t, handler, document.ID).Versions; len(versions) != 2 {
			t.Fatalf("the written document holds %d versions, want 2", len(versions))
		}
		// Its heading and its passage are block nodes of the store, live, and the passage's
		// mention of the cited issue is a link out of a block, which that issue's count counts.
		blocks := blockNodesOfDocument(t, database, document.ID)
		var live []string
		for _, block := range blocks {
			if block.State == graphstore.StateLive {
				live = append(live, block.ID)
			}
		}
		if len(live) < 2 {
			t.Fatalf("the written document holds live block nodes %v, want its heading and its passage", live)
		}
		if mentions := blockMentions(t, database, live); len(mentions) != 1 || mentions[0].ToID != cited.Key {
			t.Fatalf("the written document's blocks state the mentions %+v, want the one of %s", mentions, cited.Key)
		}
		if counted := citedIssueBacklinks(t, database, cited.Key); counted != uncited+1 {
			t.Fatalf("%s counts %d backlink(s) while the written document cites it, want %d: the ones it counted before and the passage's",
				cited.Key, counted, uncited+1)
		}

		if response := removeWithTheHook(t, handler, document.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the hook's removal of the written document: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
		}
		assertRemovedWhole(t, handler, database, issue.Key, document)
		removed := artifactEvent(t, database, "artifact.removed", document.ID)
		requireBlockNodesGone(t, database, blocks, removed)
		if mentions := blockMentions(t, database, live); len(mentions) != 0 {
			t.Errorf("the removed document's blocks still state the mentions %+v, want none", mentions)
		}
		if counted := citedIssueBacklinks(t, database, cited.Key); counted != uncited {
			t.Errorf("%s counts %d backlink(s) after the document citing it was removed, want the %d it counted before the document cited it",
				cited.Key, counted, uncited)
		}
	})

	t.Run("an uploaded picture goes whole", func(t *testing.T) {
		issue := titleIssue(t, handler, "A picture a test uploaded")
		picture := uploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
		requireMarkWriteRefused(t, "DELETE of the picture", removeDocument(t, handler, picture.ID),
			http.StatusBadRequest, "ARTIFACT_KIND_MISMATCH", "only a document of an issue or a project")
		if !artifactRowHeld(t, database, picture.ID) {
			t.Fatalf("the picture's row is gone after DELETE refused it")
		}

		if response := removeWithTheHook(t, handler, picture.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the hook's removal of the picture: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
		}
		assertRemovedWhole(t, handler, database, issue.Key, picture)
	})

	t.Run("what the removal cannot take is still refused", func(t *testing.T) {
		specDocument := readDocument(t, handler, spec.PrimaryArtifactID)
		project := createProjectDocument(t, handler, "TEST", "A project runbook", "# Runbook\n")
		uploaded := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "shot.png"},
			"shot.png", "image/png", pngBytes("pixels"), "alice")
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload to the agent's conversation: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		conversation := decodeBody[uploadedArtifact](t, uploaded).Artifact
		for _, refused := range []struct {
			what     string
			artifact model.Artifact
			status   int
			code     string
			sentence string
		}{
			{
				what: "the issue's spec", artifact: specDocument,
				status: http.StatusConflict, code: "ARTIFACT_NOT_DELETABLE",
				sentence: fmt.Sprintf("artifact %s (%s) is not deletable: it is the issue's primary document",
					specDocument.Slug, specDocument.Name),
			},
			{
				what: "a project's document", artifact: project,
				status: http.StatusConflict, code: "ARTIFACT_NOT_DELETABLE",
				sentence: fmt.Sprintf("artifact %s (%s) is not deletable: it belongs to project %s; the test hook only removes artifacts of an issue",
					project.Slug, project.Name, project.Project),
			},
			{
				what: "an artifact of an agent's conversation", artifact: conversation,
				status: http.StatusBadRequest, code: "ARTIFACT_AGENT_OWNED",
				sentence: fmt.Sprintf("artifact %s (%s) belongs to agent %s's conversation; an artifact of a conversation is not removed",
					conversation.Slug, conversation.Name, agentSession),
			},
		} {
			response := removeWithTheHook(t, handler, refused.artifact.ID)
			refusal := decodeBody[refusedWrite](t, response)
			if response.Code != refused.status || refusal.Code != refused.code || refusal.Error != refused.sentence {
				t.Errorf("the hook's removal of %s: status=%d body=%s, want %d %s %q",
					refused.what, response.Code, response.Body.String(), refused.status, refused.code, refused.sentence)
			}
			if !artifactRowHeld(t, database, refused.artifact.ID) {
				t.Errorf("%s after the refusal: its row is gone, want it still there", refused.what)
			}
		}
	})

	t.Run("without the test hooks the route is not mounted", func(t *testing.T) {
		t.Parallel()
		bare, _, _ := newTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, bare, "TEST", "A server with no test hooks", "# Spec\n")
		picture := uploadImage(t, bare, issue.Key, "diagram.png", "pixels").Artifact
		if response := removeWithTheHook(t, bare, picture.ID); response.Code != http.StatusNotFound {
			t.Fatalf("the hook without DISPATCH_TEST_HOOKS: status=%d body=%s, want 404", response.Code, response.Body.String())
		}
		if held := readDocument(t, bare, picture.ID); held.ID != picture.ID {
			t.Fatalf("the picture after the unmounted hook = %#v, want %s", held, picture.ID)
		}
	})
}

// The test hook's removal states a written document's block nodes gone as a version that dropped
// each block would state it (refs.RemovedDocumentBlocks), so a typed block and a copy of an ask go
// as the index pass takes them (refs' planBlockNodes). The document removed holds a decision that
// holds a reading, and an ask block asking exactly what an ask of another document of the issue
// asks: its upload states the decision's node of the supertag decision and the reading's of the
// supertag reading, both live, and its settlement makes the ask block a copy of that ask, whose node
// states copied_from to the ask while the document opens no ask of its own. Once the hook has
// removed the document, each typed node is gone under the removal's event, stated by alice, who
// removed it, and keeps the supertag it held rather than taking the generic block's (refs'
// heldSupertags); and the ask block's node states no copied_from any more, its newest copied_from
// tuple retracting the ask under the removal's event and by alice (refs' heldCopiedFrom).
func TestTheRemovalHookKeepsATypedBlocksSupertagAndRetractsACopysCopiedFrom(t *testing.T) {
	t.Parallel()
	// The settlement is held back past the run (pastTheRun), so each document settles when this
	// test settles the issue (settleIssue), and no settlement of the server's own runs beside it.
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, settle: pastTheRun})
	documents := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "TEST", "A copy a test wrote", "# Spec\n\nA passage.\n")
	owner := "/api/v1/issues/" + issue.Key
	const shipAsk = ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"
	uploadDocument(t, handler, owner, "Asks", "# Asks\n\n"+shipAsk)
	settleIssue(t, documents, issue.Key)
	source := blockAskID(t, handler, issue.Key, "ship")
	copied := uploadDocument(t, handler, owner, "A copy", "# Copy\n\n"+
		"::::decision{#d1}\nWe ship on Monday.\n\n:::reading{#g1}\nThe agent reads Monday as the day it ships.\n:::\n::::\n\n"+
		shipAsk).Artifact
	settleIssue(t, documents, issue.Key)

	// The fixture holds what the removal must take: the decision's and the reading's nodes live
	// under their own supertags, and the ask block's node live and a copy of the other document's
	// ask. The copy holds no ask row of its own, which the hook's delete would meet as a foreign key
	// (testArtifactRemovalClears).
	blocks := blockNodesOfDocument(t, database, copied.ID)
	held := make(map[string]graphstore.Node, len(blocks))
	for _, block := range blocks {
		held[block.ID] = block
	}
	typed := []struct{ id, supertag string }{{"d1", "decision"}, {"g1", "reading"}}
	for _, block := range typed {
		if node := held[refs.BlockAddress(copied.RefKey, block.id)]; node.State != graphstore.StateLive || node.Supertag != block.supertag {
			t.Fatalf("the copy's block %s has a node in state %q of the supertag %q, want a live node of the supertag %q",
				block.id, node.State, node.Supertag, block.supertag)
		}
	}
	ship := refs.BlockAddress(copied.RefKey, "ship")
	if node := held[ship]; node.State != graphstore.StateLive {
		t.Fatalf("the copy's ask block ship has a node in state %q, want a live one", node.State)
	}
	if copies := currentTies(t, database, ship, graphstore.TupleCopiedFrom); len(copies) != 1 || copies[0].ToKind != graphstore.KindAsk || copies[0].ToID != source {
		t.Fatalf("the copy's ask block ship states the copied_from %s, want one, to the ask %s it copies", tuplesText(copies), source)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1`, copied.ID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the copy holds %d asks of its own (%v), want none: its ask block is a copy of %s", rows, err, source)
	}

	if response := removeWithTheHook(t, handler, copied.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("the hook's removal of the copy: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
	}
	assertRemovedWhole(t, handler, database, issue.Key, copied)
	removed := artifactEvent(t, database, "artifact.removed", copied.ID)
	requireBlockNodesGone(t, database, blocks, removed)
	for _, block := range typed {
		requireSupertag(t, database, refs.BlockAddress(copied.RefKey, block.id), block.supertag)
	}
	if copies := currentTies(t, database, ship, graphstore.TupleCopiedFrom); len(copies) != 0 {
		t.Errorf("the removed copy's ask block ship still states the copied_from %s, want none", tuplesText(copies))
	}
	history, err := graphstore.History(context.Background(), database.Pool, refs.BlockNodeKind, ship, graphstore.TupleCopiedFrom)
	if err != nil || len(history) == 0 {
		t.Fatalf("read the copied_from history of the copy's ask block ship: %d tuple(s), %v", len(history), err)
	}
	newest := history[len(history)-1]
	if newest.Asserted || newest.ToKind != graphstore.KindAsk || newest.ToID != source {
		t.Errorf("the newest copied_from tuple of the copy's ask block ship is %s, want the retraction of the ask %s",
			tuplesText([]graphstore.Tuple{newest}), source)
	}
	requireCaused(t, "the newest copied_from tuple of the copy's ask block ship", newest, "alice", removed)
}

// TestTheRemovalHookTakesTheStoreLockOrder holds the test hook's physical removal
// (removeTestArtifact) to the store's lock order, with the machinery of
// TestEveryApiStoreWriterTakesTheStoreLockOrder: each path lists its steps in the order it takes
// them, the list is checked against the written order (requireTheWrittenOrderAdmits), and each
// step is held in turn while the path's own backend is read at the statement it waits at and the
// table locks it holds (requireEachStepIsWaitedAtInTurn). The paths are the removal of a document
// no lens stands on, and of one a lens with a finding stands on, whose lens cascade runs between
// the row's delete and the event (lensedHookRemoval).
func TestTheRemovalHookTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	for _, writer := range []storeWriter{rig.hookRemoval(), rig.lensedHookRemoval()} {
		t.Run(writer.name, func(t *testing.T) {
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}

// hookRemoval is the test hook's removal of a document of the issue (removeTestArtifact), through
// its route on the rig's test hooks: it takes the issue's owner lock (beginArtifactWrite) and the
// document's room, clears what the document's own delete would leave behind, states the
// document's node gone (graphstore's PlanUncaused and QueueNodes, an update of the node its create
// wrote), deletes the document's row, which names that node, and appends artifact.removed and the
// gone statement under it in one batch (appendCausingEvent). Each run removes a document of its
// own, made just before it by typing a title (emptyDocument). The gone statement is the removal's
// first write of graph_nodes and the delete its first write of artifacts, so each is held as its
// table, and so are the event and the tuples it causes.
func (r *storeWriterRig) hookRemoval() storeWriter {
	return storeWriter{
		name: "removeTestArtifact",
		steps: append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))},
			objectNodeSteps("the document", "artifacts", "delete from artifacts where id = $1")...),
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			document := emptyDocument(t, r.handler, r.issue, r.fresh("Lock steps hook removal")+".md")
			return storeWriterRun{write: func() error {
				return statusOrError(removeWithTheHook(t, r.call, document.ID), http.StatusNoContent)
			}}
		},
	}
}

// lensedHookRemoval is the test hook's removal of a document of the issue that a lens stands on
// (removeTestArtifact), through its route: the steps hookRemoval holds it to up to the row's
// delete - the issue's owner lock, the document's node stated gone, the document's row - then,
// in the same transaction and under that owner lock, the lens cascade: the node rows of the lens,
// stale once the row it recorded is deleted, and of its finding, in ascending (kind, id), so the
// finding's, a block node, first, then the state tuple of each, at the sentinel, all in one
// graphstore.Write; and last artifact.removed and the gone statement under it, in one batch
// (appendCausingEvent). Each run removes a document of its own, made just before it by typing a
// title (emptyDocument), on which alice then invokes a trade-off analysis holding one finding.
//
// The lens's and the finding's rows stand before the run, so each is held `for update`, which the
// cascade's node write waits on. Their state tuples are at the sentinel, which no repeat key
// covers, so they are held as the writes of graph_tuples, which the cascade's node move waits on
// as it appends them: the path's first write of that table. The gone statement's tuples come after
// the event, and a hold of that table would stop the path at the cascade first, so the gone tuple
// is held by its repeat key instead (holdGoneTupleUnderTheNextEvents).
func (r *storeWriterRig) lensedHookRemoval() storeWriter {
	// refKey, lens and finding are the document the run under way removes, the lens on it and the
	// lens's finding, which the run's ready makes and the holds of its steps name.
	var refKey, lens, finding string
	removal := objectNodeSteps("the document", "artifacts", "delete from artifacts where id = $1")
	node, row, event, gone := removal[0], removal[1], removal[2], removal[3]
	gone.hold = holdGoneTupleUnderTheNextEvents(&refKey)
	return storeWriter{
		name: "removeTestArtifact of a document a lens stands on",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)), node, row,
			{
				name: "the finding's node row", order: nodeStep,
				hold: holdNodeRow(refs.BlockNodeKind, &finding), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the lens's node row", order: nodeStep,
				hold: holdNodeRow(graphstore.KindLens, &lens), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the lens's and the finding's state tuples", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: keptCauseMoveStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
			event, gone,
		},
		ready: func(t *testing.T, _ context.Context) storeWriterRun {
			document := emptyDocument(t, r.handler, r.issue, r.fresh("Lock steps lensed hook removal")+".md")
			invoked := decodeBody[lensInvoked](t, created(t, "invoke a lens with a finding on "+document.RefKey,
				dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses", map[string]any{
					"on": "dispatch://" + r.issue + "/artifact/" + document.Slug, "kind": "trade-off",
					"findings": []string{"A finding the removal takes gone with its lens."},
				}, "alice")))
			if len(invoked.Findings) != 1 {
				t.Fatalf("the lens on %s holds %d findings, want the one it was invoked with", document.RefKey, len(invoked.Findings))
			}
			refKey, lens, finding = document.RefKey, invoked.ID, invoked.Findings[0].ID
			return storeWriterRun{write: func() error {
				return statusOrError(removeWithTheHook(t, r.call, document.ID), http.StatusNoContent)
			}}
		},
	}
}

// holdNodeRow holds `for update` the row of the node of kind whose id is *id, a node the run under
// way readied, which the store's node write of that node waits on.
func holdNodeRow(kind string, id *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
		t.Helper()
		holdRow(t, ctx, holder, `select 1 from graph_nodes where kind = '`+kind+`' and id = $1 for update`, *id)
	}
}

// heldEventIDs is how many ids of the events sequence holdGoneTupleUnderTheNextEvents holds the
// gone tuple under.
const heldEventIDs = 64

// holdGoneTupleUnderTheNextEvents holds the repeat key of the gone state tuple of the document node
// at *refKey that the run under way appends under its event, whose id the run draws from the
// events sequence in its own transaction. The hold draws the next id of that sequence itself, then
// writes that tuple through the store's own writer under each of the heldEventIDs ids after it and
// leaves them uncommitted, so the run's append of its tuple waits to learn whether the hold's
// commits. A run whose event drew an id past them, behind as many events appended meanwhile, does
// not wait there, and fails the step.
func holdGoneTupleUnderTheNextEvents(refKey *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
		t.Helper()
		var drawn int64
		if err := holder.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&drawn); err != nil {
			t.Fatalf("draw the next id of the events sequence: %v", err)
		}
		at := time.Now().UTC()
		tuples := make([]graphstore.Tuple, heldEventIDs)
		for index := range tuples {
			tuples[index] = graphstore.Tuple{
				FromKind: graphstore.KindArtifact, FromID: *refKey, Kind: graphstore.AttributeState,
				ToKind: graphstore.KindValue, ToID: graphstore.StateGone,
				At: at, Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: drawn + 1 + int64(index), Asserted: true,
			}
		}
		if err := graphstore.Write(ctx, holder, nil, tuples); err != nil {
			t.Fatalf("hold the gone tuple of %s under events %d to %d: %v", *refKey, drawn+1, drawn+heldEventIDs, err)
		}
	}
}
