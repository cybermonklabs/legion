//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/graphcensus"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

const (
	historyLeaver   = "\n:::callout{#leaver kind=\"note\" title=\"\"}\nThe block that the last version drops.\n:::\n"
	historyReturner = "\n:::callout{#returner kind=\"note\" title=\"\"}\nThe block that a version drops and the next one brings back.\n:::\n"
)

// The versions store their rows in the shorter form. The store is read with each row in full, then with some rows of
// each document in the shorter form, and then without each row that another row holds: the first in_document of a
// block whose first part_of has the same event, time and writer, its first state, live, and the writer of a tuple
// whose event has the same actor. Every read answers the same, to a reader of the private project and to one who may
// not see it, over a block that moved, two that came back, one that is gone and a document whose blocks a tick
// indexed after its version was written. The census finds no difference, and the backfill writes nothing back.
func TestEveryReadAnswersAStoreWithoutTheRowsThatAnotherRowHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	late := createOwedDocument(t, database, service, "CORE-1", "", "late", historyFirst, "")
	settle(t, database, late)
	if _, err := recordIssueEvent(ctx, database.Pool, "CORE-1", "artifact.version", aliceActor, versionEventPayload(t, late, "late.md", 1)); err != nil {
		t.Fatal(err)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the tick indexed %d documents, want the late one", tick.Documents)
	}
	document := writeDocumentThroughTheRequestPath(t, service, database, "history", historyFirst+historyLeaver+historyReturner)
	settle(t, database, document)
	blocks := []refs.DocumentBlock{
		{ArtifactID: document, BlockID: "holder"}, {ArtifactID: document, BlockID: "subject"},
		{ArtifactID: document, BlockID: "leaver"}, {ArtifactID: document, BlockID: "returner"},
		{ArtifactID: late, BlockID: "holder"}, {ArtifactID: late, BlockID: "subject"},
	}
	addresses := make([]string, len(blocks))
	for index, block := range blocks {
		addresses[index] = blockAddress(t, database, block.ArtifactID, block.BlockID)
	}
	documents := []string{"CORE-1/history", "CORE-1/late"}
	for _, step := range []struct{ what, markdown string }{
		{"version 2, which drops subject and returner", historyDropped + historyLeaver},
		{"version 3, which brings both back", historyFirst + historyLeaver + historyReturner},
		{"version 4, which moves subject under holder and drops leaver", historyMoved + historyReturner},
	} {
		if _, err := joinedReplaceText(service, document, step.markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("edit the document %s records: %v", step.what, err)
		}
		writeVersionThroughTheRealPath(t, service, document, step.what)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set owner = 'alice', visibility = 'private' where key = 'CORE'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	insider := model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"CORE"}}}
	outsider := model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", AtOwnSignIn: true, Open: true, AnyPrivate: true, Sees: []string{"OTHER"}}}

	read := func() map[string]string {
		t.Helper()
		answers := map[string]string{}
		record := func(what string, answer any, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("read %s: %v", what, err)
			}
			text, err := json.Marshal(answer)
			if err != nil {
				t.Fatalf("write down %s: %v", what, err)
			}
			answers[what] = string(text)
		}
		tuples := func(what string, held []graphstore.Tuple, err error) {
			t.Helper()
			type named struct {
				graphstore.Tuple
				Kind string
			}
			stated := []named{}
			for _, tuple := range held {
				if tuple.Kind != graphstore.LinkInDocument {
					stated = append(stated, named{Tuple: tuple, Kind: tuple.Kind.String()})
				}
			}
			record(what, stated, err)
		}
		for index, address := range addresses {
			held, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, address, nil)
			tuples("the current tuples out of "+address, held, err)
			held, err = graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, graphstore.TuplePartOf)
			tuples("the part_of history of "+address, held, err)
			held, err = graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, graphstore.AttributeState)
			if len(held) > 0 && held[0].ToID == graphstore.StateLive {
				held = held[1:]
			}
			tuples("the state history of "+address+" after its first live", held, err)
			for version := 1; version <= 4; version++ {
				text, inside, stated, err := refs.OutermostContainerAt(ctx, database.Pool, blocks[index], version)
				record(fmt.Sprintf("the container of %s at version %d", address, version), []any{text, inside, stated}, err)
			}
		}
		for _, refKey := range documents {
			held, err := graphstore.CurrentIn(ctx, database.Pool, graphstore.KindArtifact, refKey, nil)
			tuples("the current tuples into "+refKey, held, err)
		}
		var edges []string
		for _, row := range graphEdgeRows(t, database, "graph_edges") {
			edges = append(edges, row.String())
		}
		record("graph_edges", edges, nil)
		for _, reader := range []model.Actor{insider, outsider} {
			counts, err := refs.BacklinkCounts(ctx, database.Pool, reader, graphstore.KindArtifact, documents, nil)
			record("the documents' backlink counts for "+reader.ID, counts, err)
			for _, refKey := range documents {
				into, err := refs.Edges(ctx, database.Pool, reader, refs.Query{Direction: "in", Kind: graphstore.KindArtifact, ID: refKey})
				record("the edges into "+refKey+" for "+reader.ID, into, err)
			}
			for _, address := range addresses {
				out, err := refs.Edges(ctx, database.Pool, reader, refs.Query{Direction: "out", Kind: refs.BlockNodeKind, ID: address})
				record("the edges out of "+address+" for "+reader.ID, out, err)
			}
		}
		for _, kind := range takeStoreCensus(t, database).Kinds {
			if kind.RowDifferences+kind.NodeDifferences != 0 && kind.Kind == refs.BlockNodeKind {
				t.Errorf("the census finds differences of kind %s: %+v and %+v", kind.Kind, kind.ReportedRows, kind.ReportedNodes)
			}
			record("the census of "+kind.Kind, []int64{kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences}, nil)
		}
		return answers
	}

	backfill := func() {
		t.Helper()
		if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
			t.Fatalf("backfill the store: %v", err)
		}
	}
	requireTheShorterForm := func(written string) {
		t.Helper()
		for _, keeps := range []struct {
			kind, which string
			want        []int
		}{
			{graphstore.TupleInDocument, "each return, and each join whose time is not its part_of's", []int{0, 1, 0, 1, 1, 1}},
			{graphstore.AttributeState, "each state gone and each return", []int{0, 2, 1, 2, 0, 0}},
		} {
			kept := make([]int, len(addresses))
			for index, address := range addresses {
				held, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, keeps.kind)
				if err != nil {
					t.Fatalf("read the %s tuples of %s: %v", keeps.kind, address, err)
				}
				kept[index] = len(held)
			}
			if !slices.Equal(kept, keeps.want) {
				t.Fatalf("the blocks %v keep %v %s tuples %s, want %v: %s", addresses, kept, keeps.kind, written, keeps.want, keeps.which)
			}
		}
	}
	requireTheShorterForm("as the versions wrote them")
	storetest.StoreRowsWhole(t, database)
	backfill()
	whole := read()
	for _, proof := range []struct{ read, answer string }{
		{"the documents' backlink counts for alice", `{"CORE-1/history":6,"CORE-1/late":4}`},
		{"the container of " + addresses[1] + " at version 3", `["",false,true]`},
	} {
		if whole[proof.read] != proof.answer {
			t.Errorf("%s is %s, want %s", proof.read, whole[proof.read], proof.answer)
		}
	}
	for _, refKey := range documents {
		if hers, his := whole["the edges into "+refKey+" for alice"], whole["the edges into "+refKey+" for bob"]; hers == "[]" || his != "[]" {
			t.Errorf("the edges into %s are %s for alice and %s for bob, want some for alice and none for bob, who may not see the project", refKey, hers, his)
		}
	}
	for _, want := range []struct {
		document, blocks    string
		placed              int
		joinedLater         string
		afterTheirPlacement int
	}{
		{"CORE-1/history", "holder, subject and returner, each with its paragraph", 3 * 2, "subject and returner, whose paragraphs come back as new blocks", 2},
		{"CORE-1/late", "holder and subject, each with its paragraph", 2 * 2, "all of them, which a later tick indexed", 2 * 2},
	} {
		var placed, atTheirJoin, afterTheirPlacement int
		if err := database.Pool.QueryRow(ctx, `
			select count(*),
			       count(*) filter (where edge.created_at = (select max(j.at) from graph_tuples j where j.from_kind = 'block' and j.from_id = edge.from_id and j.kind = 'in_document')),
			       count(*) filter (where edge.created_at > (select min(p.at) from graph_tuples p where p.from_kind = 'block' and p.from_id = edge.from_id and p.kind = 'part_of'))
			from graph_edges edge where edge.from_kind = 'block' and edge.kind = 'part_of' and edge.to_kind = 'artifact' and edge.to_id = $1
		`, want.document).Scan(&placed, &atTheirJoin, &afterTheirPlacement); err != nil || placed != want.placed || atTheirJoin != placed || afterTheirPlacement != want.afterTheirPlacement {
			t.Errorf("the view places %d blocks in %s, %d at the time of their newest join and %d after their first part_of (%v), want %d (%s), each at its newest join, and %d after its first part_of (%s)",
				placed, want.document, atTheirJoin, afterTheirPlacement, err, want.placed, want.blocks, want.afterTheirPlacement, want.joinedLater)
		}
	}
	requireTheSame := func(form string, answers map[string]string) {
		t.Helper()
		for _, what := range slices.Sorted(maps.Keys(whole)) {
			if answers[what] != whole[what] {
				t.Errorf("%s is\n%s\n%s, want it as with every row whole\n%s", what, answers[what], form, whole[what])
			}
		}
	}

	storetest.LeaveWritersToEvents(t, database)
	storetest.ReturnEverySecondWriter(t, database)
	storetest.LeaveFirstRowsToPlacements(t, database, addresses[0], addresses[3])
	requireTheSame("with whole and shorter rows in one document", read())

	storetest.LeaveWritersToEvents(t, database)
	storetest.LeaveFirstRowsToPlacements(t, database)
	requireTheShorterForm("once the rows that another row holds are taken away")
	shortened := storedTupleLog(t, database)
	requireTheSame("without the rows that another row holds", read())
	backfill()
	if after := storedTupleLog(t, database); !reflect.DeepEqual(after, shortened) {
		t.Errorf("the census and the backfill left %d tuples where %d stood, want the log as it was", len(after), len(shortened))
	}
}

// A block that left its first join to its placement and one that holds a join lose their document_blocks rows, and
// their nodes stay. The next version drops both, and makes both gone: it reads which blocks the store still holds in
// the document, whether or not their joins are stored.
func TestAVersionEndsTheHeldBlocksThatItDropsWithAndWithoutAStoredJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	document := writeDocumentThroughTheRequestPath(t, service, database, "history", historyFirst+historyReturner)
	settle(t, database, document)
	for _, step := range []struct{ what, markdown string }{
		{"version 2, which drops subject", historyDropped + historyReturner},
		{"version 3, which brings it back", historyFirst + historyReturner},
	} {
		if _, err := joinedReplaceText(service, document, step.markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("edit the document %s records: %v", step.what, err)
		}
		writeVersionThroughTheRealPath(t, service, document, step.what)
	}
	dropped := []string{"holder", "subject"}
	addresses := make([]string, len(dropped))
	for index, block := range dropped {
		addresses[index] = blockAddress(t, database, document, block)
		joins, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, addresses[index], graphstore.TupleInDocument)
		if err != nil || len(joins) != index {
			t.Fatalf("%s holds %d joins (%v), want %d: holder leaves its one join to its placement, and subject stores its return", block, len(joins), err, index)
		}
	}
	if tag, err := database.Pool.Exec(ctx, `delete from document_blocks where artifact_id = $1 and block_id = any($2)`,
		document, dropped); err != nil || tag.RowsAffected() != int64(len(dropped)) {
		t.Fatalf("drop the rows of %v and leave their nodes: %d rows, %v", dropped, tag.RowsAffected(), err)
	}
	oweTheNewerRule(t, database, document)
	writeNextVersionAsThisBuild(t, service, document, historyReturner)
	for _, address := range addresses {
		if state := nodeState(t, database, address); state != graphstore.StateGone {
			t.Errorf("the node of %s is %q after a version without it, want it gone: the store still held it", address, state)
		}
	}
}
