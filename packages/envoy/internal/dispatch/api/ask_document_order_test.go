package api

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// askOrderSpec is the spec of TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder: the
// top-level asks q-one and q-two, and two callouts, each holding three typed blocks - q-three the
// last of box-one's, after two requirements, and q-four the first of box-two's, before two - so
// q-three comes before q-four in the text while its text_rank, its place among the blocks of its
// own callout, sorts after q-four's.
const askOrderSpec = ":::ask{#q-one urgency=\"med\"}\nWhich store holds the queue?\n\n- Postgres.\n- Redis.\n:::\n\n" +
	":::ask{#q-two urgency=\"med\"}\nWhich clock dates a write?\n\n- The database's.\n- The host's.\n:::\n\n" +
	"::::callout{#box-one kind=\"note\" title=\"\"}\n" +
	":::requirement{#r-one}\nThe first box's first statement.\n:::\n\n" +
	":::requirement{#r-two}\nThe first box's second statement.\n:::\n\n" +
	":::ask{#q-three urgency=\"med\"}\nWhich queue drains first?\n\n- The old one.\n- The new one.\n:::\n" +
	"::::\n\n" +
	"::::callout{#box-two kind=\"note\" title=\"\"}\n" +
	":::ask{#q-four urgency=\"med\"}\nWhich log keeps the drain?\n\n- The server's.\n- The worker's.\n:::\n\n" +
	":::requirement{#r-three}\nThe second box's first statement.\n:::\n\n" +
	":::requirement{#r-four}\nThe second box's second statement.\n:::\n" +
	"::::\n"

// TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder is c-ordered-read's case of the
// order of the asks one edit writes (refs.CompareSiblings). An issue is created, born converted
// and unconverted alike, whose spec (askOrderSpec) holds four `:::ask` blocks, so one
// index pass opens the four asks and makes them at its one transaction time. The test reads each
// ask's made_at, off its row and its node, and fails unless they are one time, since the case
// proves nothing otherwise.
//
// Two pairs of the asks run against what would order them but the document. Each ask's id is
// random, so the test puts the top-level block whose ask has the larger id first in the text, with
// no chance in it: where q-one's ask has the smaller id, it moves q-one after q-two in the text
// (the `move` op), which keeps both asks, their ids and their one made_at; the second block's ask
// then has the smaller id, so the order of their addresses is the reverse of the document's. And
// q-three, in the first callout, comes before q-four, in the second, while its text_rank sorts
// after q-four's: a text_rank orders a block among the blocks of its own text parent alone, so
// only the block's place in the whole document's reading order orders the two. The test reads both
// text_ranks and fails unless they run so.
//
// Every read that answers the asks answers each pair's first block's ask first: the tree read with
// no view, `?view=decisions`, the walk of the issue's tree every record and render is built from
// (docs.WalkIssueTree), and the decisions record (docs.ReadQueryRecord). Else the test fails,
// printing `<read> of <key> answers the ask <id> of the second block <block> before the ask <id>
// of the first block <block>, both made at <time> by one edit: want them in the order of their
// blocks in the document, not of their ids nor of their ranks among their own siblings`. The
// ordered read (refs.PlanOrder) answers no ask: its nodes are issue halves and plan nodes alone.
// The control drops the document place from refs.CompareSiblings, and each read then answers the
// top-level pair by its ids and fails, naming both asks.
func TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	blocks := []string{"q-one", "q-two", "q-three", "q-four"}
	for _, seeded := range []struct {
		name, project string
		unconverted   bool
	}{{"converted", "ASKO", false}, {"unconverted", "ASKU", true}} {
		t.Run(seeded.name, func(t *testing.T) {
			createReferenceAPIProject(t, handler, seeded.project)
			key := createDigestIssue(t, handler, database, seeded.project, "Four questions of one edit", askOrderSpec, seeded.unconverted).Key
			asked := map[string]string{}
			for _, block := range blocks {
				asked[block] = askOfBlock(t, database, key, block)
			}
			var madeAt time.Time
			for index, block := range blocks {
				var row, node time.Time
				if err := database.Pool.QueryRow(ctx, `
					select k.created_at, n.made_at from asks k join graph_nodes n on n.kind = $2 and n.id = k.id::text
					where k.id = $1::uuid`, asked[block], graphstore.KindAsk).Scan(&row, &node); err != nil {
					t.Fatalf("read when the ask %s of %s was made: %v", asked[block], block, err)
				}
				if index == 0 {
					madeAt = row
				}
				if !row.Equal(madeAt) || !node.Equal(madeAt) {
					t.Fatalf("the ask %s of %s of %s was made at %s (its node at %s), and the ask %s of q-one at %s: want one time, as one index pass opens them all, without which this case proves nothing",
						asked[block], block, key, row, node, asked["q-one"], madeAt)
				}
			}
			first, second := "q-one", "q-two"
			if asked["q-one"] < asked["q-two"] {
				editSpec(t, handler, key, []map[string]any{{"op": "move", "block": "q-one", "after": "block:q-two"}})
				first, second = "q-two", "q-one"
			}
			awaitNoSettlementOwed(t, database)
			for block, ask := range asked {
				if again := askOfBlock(t, database, key, block); again != ask {
					t.Fatalf("the move of q-one in the text of %s gave %s the ask %s, want its ask %s kept: this case proves nothing", key, block, again, ask)
				}
			}
			if !(asked[second] < asked[first]) {
				t.Fatalf("the ask %s of the second block %s of %s does not have the smaller id beside the ask %s of the first block %s: this case proves nothing",
					asked[second], second, key, asked[first], first)
			}
			textRank := func(block string) string {
				t.Helper()
				var held string
				if err := database.Pool.QueryRow(ctx, `
					select t.to_id from asks k
					join artifacts a on a.id = k.block_artifact_id
					join graph_tuples t on t.from_kind = $2 and t.from_id = a.ref_key || '#' || k.block_id and t.kind = $3 and t.to_kind = $4
					where k.id = $1::uuid
					order by t.at desc, t.seq desc limit 1`, asked[block], refs.BlockNodeKind, refs.AttributeTextRank, graphstore.KindValue).Scan(&held); err != nil {
					t.Fatalf("read the text_rank of the block %s of %s: %v", block, key, err)
				}
				return held
			}
			if three, four := textRank("q-three"), textRank("q-four"); three <= four {
				t.Fatalf("the block q-three of %s holds the text_rank %q and q-four %q, want q-three's after q-four's, as its place among its own callout's blocks is: this case proves nothing", key, three, four)
			}

			pairs := [][2]string{{first, second}, {"q-three", "q-four"}}
			inOrder := func(read string, addresses []string) {
				t.Helper()
				for _, pair := range pairs {
					at := slices.Index(addresses, graphstore.KindAsk+":"+asked[pair[0]])
					after := slices.Index(addresses, graphstore.KindAsk+":"+asked[pair[1]])
					if at < 0 || after < 0 {
						t.Fatalf("%s of %s answers the asks %s at %d and %s at %d, want both: it answers %v", read, key, asked[pair[0]], at, asked[pair[1]], after, addresses)
					}
					if after < at {
						t.Errorf("%s of %s answers the ask %s of the second block %s before the ask %s of the first block %s, both made at %s by one edit: want them in the order of their blocks in the document, not of their ids nor of their ranks among their own siblings",
							read, key, asked[pair[1]], pair[1], asked[pair[0]], pair[0], madeAt.UTC().Format(time.RFC3339Nano))
					}
				}
			}
			treeAddresses := func(query string) []string {
				t.Helper()
				read := treeRead(t, handler, key, query, "alice", false)
				addresses := make([]string, len(read.Nodes))
				for index, node := range read.Nodes {
					addresses[index] = node.Kind + ":" + node.ID
				}
				return addresses
			}
			inOrder("the tree read with no view", treeAddresses(""))
			inOrder("the tree read ?view=decisions", treeAddresses("?view=decisions"))
			walk, err := docs.WalkIssueTree(ctx, database.Pool, key, refs.TreeCut{})
			if err != nil {
				t.Fatalf("walk the tree of %s: %v", key, err)
			}
			inOrder("the walk of the tree", walkAddresses(walk.Nodes))
			record, err := docs.ReadQueryRecord(ctx, database.Pool, key, graphstore.QueryDecisions, refs.TreeCut{})
			if err != nil {
				t.Fatalf("read the decisions record of %s: %v", key, err)
			}
			inOrder("the decisions record", walkAddresses(record.Nodes))
		})
	}
}
