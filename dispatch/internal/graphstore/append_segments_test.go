package graphstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

//nolint:paralleltest // it writes appendCut, which every append of this package reads.
func TestAnAppendPastOneStatementLandsInTheOrderOfOne(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const cause = int64(9800001)
	const cut = 64
	cutAppendsAt(t, cut)
	count := cut + 30

	write := func(document string, event int64) ([]Node, []Tuple, []Tuple) {
		nodes := make([]Node, count)
		relations := make([]Tuple, count)
		for index := range nodes {
			id := fmt.Sprintf("%s#b%05d", document, index)
			nodes[index] = Node{
				Type: TypeBlock, ID: id,
				Visibility: VisibilityProject, State: StateLive,
				MadeAt: at, MadeBy: who, SourceEvent: event, Restates: true,
			}
			relations[index] = Tuple{
				FromKind: "block", FromID: id, Kind: LinkInDocument, ToKind: "artifact", ToID: document,
				At: at, Who: who, SourceEvent: event, Asserted: true,
			}
		}
		values := []Tuple{
			{FromKind: "artifact", FromID: document, Attribute: "title", ToKind: KindValue, ToID: "first", At: at, Who: who, SourceEvent: event, Asserted: true},
			{FromKind: "artifact", FromID: document, Attribute: "title", ToKind: KindValue, ToID: "second", At: at, Who: who, SourceEvent: event, Asserted: true},
		}
		return nodes, relations, values
	}
	stated := func(tuples []Tuple) []string {
		rows := make([]string, len(tuples))
		for index, tuple := range tuples {
			rows[index] = tuple.FromID + " " + tuple.Name() + " " + tuple.ToID
		}
		return rows
	}
	based := func(nodes []Node) []string {
		rows := make([]string, 0, 2*len(nodes))
		for _, node := range nodes {
			rows = append(rows, node.ID+" "+AttributeVisibility+" "+node.Visibility, node.ID+" "+AttributeState+" "+node.State)
		}
		return rows
	}

	for _, writer := range []struct {
		name     string
		document string
		write    func(document string) (func(*store.WriteBatch) error, []string)
	}{
		{
			name:     "a write held for its cause, as the block index writes a version",
			document: "ORDER-1/spec",
			write: func(document string) (func(*store.WriteBatch) error, []string) {
				nodes, relations, values := write(document, NoEvent)
				held := PlanUncaused(nodes, slices.Concat(relations, values))
				return func(b *store.WriteBatch) error {
					QueueNodes(b, held)
					QueueCaused(b, held, cause)
					return nil
				}, slices.Concat(stated(relations), stated(values), based(nodes))
			},
		},
		{
			name:     "a write with its cause in hand, as the backfill and the seed write",
			document: "ORDER-2/spec",
			write: func(document string) (func(*store.WriteBatch) error, []string) {
				nodes, relations, values := write(document, cause)
				return func(b *store.WriteBatch) error {
					QueueWrite(b, nodes, slices.Concat(relations, values))
					return nil
				}, slices.Concat(stated(relations), based(nodes), stated(values))
			},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			document := writer.document
			queue, want := writer.write(document)
			appends := 0
			for _, statement := range queuedBy(t, queue) {
				if strings.Contains(statement.SQL, "insert into graph_tuples") {
					appends++
				}
			}
			if appends < 2 {
				t.Fatalf("the append of %d nodes and %d tuples is %d statement(s), want it cut at %d rows", count, count+2, appends, appendCut)
			}
			t.Logf("the append of %d nodes and %d tuples is %d statements, cut at %d rows", count, count+2, appends, appendCut)
			runInOneTransaction(t, database, writer.name, func(ctx context.Context, tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, queue)
			})

			rows, err := database.Pool.Query(ctx, `
				select from_id || ' ' || kind || ' ' || to_id from graph_tuples
				where source_event = $1 and (from_id = $2 or from_id like $2 || '#%')
				order by seq
			`, cause, document)
			if err != nil {
				t.Fatalf("read the appended tuples: %v", err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the appended tuples: %v", err)
			}
			if len(got) != len(want) {
				t.Fatalf("the append wrote %d tuples, want %d", len(got), len(want))
			}
			for index := range want {
				if got[index] != want[index] {
					t.Fatalf("appended tuple %d is %q, want %q: the statements broke the order of one", index, got[index], want[index])
				}
			}
			var moved int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from graph_nodes where id like $1 || '#%' and source_event = $2
			`, document, cause).Scan(&moved); err != nil {
				t.Fatalf("count the nodes on the cause: %v", err)
			}
			if moved != count {
				t.Errorf("%d of the %d nodes stand on the cause %d", moved, count, cause)
			}
		})
	}
}

// A write may state the first state of a new block in a tuple of its own. The store keeps that row, as where one
// statement appends the write, so a block that is placed without a join reads none from its placement.
//
//nolint:paralleltest // it writes appendCut, which every append of this package reads.
func TestAnAppendPastOneStatementKeepsTheStateThatAWriteStatesItself(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	cutAppendsAt(t, 1)
	const document, id = "CUT-1/spec", "CUT-1/spec#b1"
	writeNode(t, ctx, database, ArtifactNode(document, "CUT", "", blockValuesWho, blockValuesAt))
	state := Tuple{
		FromKind: blockKind, FromID: id, Attribute: AttributeState, ToKind: KindValue, ToID: StateLive,
		At: blockValuesAt, Who: blockValuesWho, SourceEvent: blockValuesCause, Asserted: true,
	}
	place := state
	place.Attribute, place.Kind, place.ToKind, place.ToID = "", LinkPartOf, KindArtifact, document
	runInOneTransaction(t, database, "a placed block that states its own state", func(ctx context.Context, tx pgx.Tx) error {
		return Write(ctx, tx, []Node{blockValuesNode(id, "")}, []Tuple{state, place})
	})
	got := blockRows(t, database, `select seq, from_id, kind, to_id, source_event from graph_tuples`, id)
	if want := []string{"part_of@1", "live@1"}; !slices.Equal(got, want) {
		t.Errorf("a block that is placed and states its own state stores %v, want %v", got, want)
	}
}

func cutAppendsAt(t *testing.T, rows int) {
	t.Helper()
	found := appendCut
	appendCut = rows
	t.Cleanup(func() { appendCut = found })
}
