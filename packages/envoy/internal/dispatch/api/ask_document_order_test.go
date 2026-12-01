package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// The documents of the case of TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder whose
// three asks stand in three documents of one issue
// (requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands): the spec, holding one requirement, and
// the plan and the Verification document, each holding one paragraph, as the issue holds them
// before any holds a question, and the ask block an edit then adds at the end of each.
const (
	threeDocumentsSpec            = ":::requirement{#r-spec}\nThe spec's one statement.\n:::\n"
	threeDocumentsPlan            = "The plan's one paragraph.\n"
	threeDocumentsVerification    = "The Verification document's one paragraph.\n"
	threeDocumentsSpecAsk         = ":::ask{#q-spec urgency=\"med\"}\nWhich store holds the queue?\n\n- Postgres.\n- Redis.\n:::\n"
	threeDocumentsVerificationAsk = ":::ask{#q-verification urgency=\"med\"}\nWhich check proves the drain?\n\n- The first.\n- The last.\n:::\n"
	threeDocumentsPlanAsk         = ":::ask{#q-plan urgency=\"med\"}\nWhich step drains the queue?\n\n- The first.\n- The last.\n:::\n"
)

// The documents of the case of TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder whose
// two asks stand in two documents of one band in one issue room
// (requireTheAsksOfTwoDocumentsOfOneBand): two notes documents of RankBandOther, the earlier one
// holding three paragraphs before its ask and the later one holding one paragraph before its ask
// so the earlier document's ask block gets a later text_rank than the later document's, and the
// ask block an edit then adds at the end of each.
const (
	oneBandFirstNotes  = "The first note's first paragraph.\n\nThe first note's second paragraph.\n\nThe first note's third paragraph.\n"
	oneBandSecondNotes = "The second note's one paragraph.\n"
	oneBandFirstAsk    = ":::ask{#q-first urgency=\"med\"}\nWhich note settles first?\n\n- The earlier.\n- The later.\n:::\n"
	oneBandSecondAsk   = ":::ask{#q-second urgency=\"med\"}\nWhich note settles second?\n\n- The earlier.\n- The later.\n:::\n"
)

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
// (the `move` op), which keeps both asks, their ids and their one made_at, and the second block's
// ask then has the smaller id, so the order of their addresses is the reverse of the document's. And
// q-three, in the first callout, comes before q-four, in the second, while its text_rank sorts
// after q-four's: a text_rank orders a block among the blocks of its own text parent alone, so
// only the block's place in the whole document's reading order orders the two.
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
//
// The issue created unconverted is then read again at a cut read after the newest version of its
// spec and before its conversion into its room moves its asks
// (requireTheAsksOfAVersionWhereTheyStoodThen): the walk and the decisions record at that cut
// answer each pair's first block's ask first, as the blocks stood in the spec at that version, and
// answer so again once a transaction begun before that cut was read has committed tuples of the
// asks' places dated before the cut's time, which a read by time alone would take. At a cut whose
// read seq is the seq of the asked_on that stands the first block's ask on its own block, between
// two that move it onto q-four's, they take that asked_on and neither of the other two.
//
// A third case holds three asks of three documents of one issue, the spec's, the Verification
// document's and the plan's, made at one time by the one settlement of the issue's room
// (requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands): the plan's id sorts before the spec's
// and the Verification document's, while every tree read answers the blocks of the spec and of the
// Verification document before the plan's, and every read answers the spec's ask and the
// Verification document's ask before the plan's. Its control has refs.DocumentPlace compare the
// document's id and then the path, and each read then answers the plan's ask first and fails,
// naming both asks.
//
// A fourth case holds two asks of two documents of one band in one issue room
// (requireTheAsksOfTwoDocumentsOfOneBand): the document created first has the later ref_key and
// the later block text_rank, while every read answers the ask of the document created first first.
// Its control drops the created time from refs.DocumentPlace.compare, and each read then answers
// the later-created document's ask first and fails, naming both asks and both documents.
//
// A fifth case holds refs.CompareSiblings itself to the whole place it breaks a tie of made_at by
// and to the address after it (requireThePlaceOrdersTheAsksOfOneTime): the band of each of the
// five, of two documents of one band when each was created and then the ref_key, then the path,
// and last the address, each against every key it outranks. Its controls drop the ref_key from
// refs.DocumentPlace.compare, compare the Verification document's band before the spec's, or
// drop the address from refs.CompareSiblings, and the test then fails, naming both asks.
func TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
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
				row, node := askMadeAt(t, database, asked[block], block)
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
			for _, block := range blocks {
				ask := asked[block]
				if again := askOfBlock(t, database, key, block); again != ask {
					t.Fatalf("the move of q-one in the text of %s gave %s the ask %s, want its ask %s kept: this case proves nothing", key, block, again, ask)
				}
				if row, node := askMadeAt(t, database, ask, block); !row.Equal(madeAt) || !node.Equal(madeAt) {
					t.Fatalf("the move of q-one in the text of %s left the ask %s of %s made at %s (its node at %s), want it kept at %s, the one time the index pass made the four asks at: this case proves nothing",
						key, ask, block, row, node, madeAt)
				}
			}
			_, firstRank := askBlockPlace(t, database, asked[first], first)
			if _, secondRank := askBlockPlace(t, database, asked[second], second); firstRank >= secondRank || !(asked[second] < asked[first]) {
				t.Fatalf("the block %s of %s holds the text_rank %q and its ask the id %s, and the block %s the text_rank %q and its ask the id %s: want %s first in the text and the ask of %s the smaller id: this case proves nothing", first, key, firstRank, asked[first], second, secondRank, asked[second], first, second)
			}
			_, three := askBlockPlace(t, database, asked["q-three"], "q-three")
			if _, four := askBlockPlace(t, database, asked["q-four"], "q-four"); three <= four {
				t.Fatalf("the block q-three of %s holds the text_rank %q and q-four %q, want q-three's after q-four's, as its place among its own callout's blocks is: this case proves nothing", key, three, four)
			}

			pairs := [][2]string{{first, second}, {"q-three", "q-four"}}
			for _, read := range askOrderReads(t, handler, database, key) {
				for _, pair := range pairs {
					at, after := askPositions(t, read, key, asked[pair[0]], asked[pair[1]])
					if after < at {
						t.Errorf("%s of %s answers the ask %s of the second block %s before the ask %s of the first block %s, both made at %s by one edit: want them in the order of their blocks in the document, not of their ids nor of their ranks among their own siblings",
							read.name, key, asked[pair[1]], pair[1], asked[pair[0]], pair[0], madeAt.UTC().Format(time.RFC3339Nano))
					}
				}
			}
			if seeded.unconverted {
				requireTheAsksOfAVersionWhereTheyStoodThen(t, handler, database, deps, key, asked, pairs, madeAt)
			}
		})
	}
	t.Run("three documents of one room", requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands)
	t.Run("two documents of one band", requireTheAsksOfTwoDocumentsOfOneBand)
	t.Run("the place of asks made at one time", requireThePlaceOrdersTheAsksOfOneTime)
}

// requireTheAsksOfAVersionWhereTheyStoodThen is the case of
// TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder whose asks a write moves after a
// version was written. key is an issue created unconverted whose spec holds the asks asked, by
// block, all made at madeAt, each pair of pairs in the order of its blocks in the spec. Once every
// settlement and reconciliation the issue owes has run, the test reads the head's cut
// (refs.HeadCut), the cut a version's row records as its record's (version_renders: its read_seq
// and its time, which a read at a version reads, api's issueTreeCut), after the spec's newest
// version: a version of a document of an issue not yet converted renders from no tree and so its
// row records none. It then converts the issue into its room (docs.Service.ConvertIssue), which
// moves each ask onto its block in the room: its row's block_artifact_id and block_id, and its
// node's asked_on (graphstore.AskClaims), at the conversion's time. It fails unless that cut was
// read after the asks were made, unless each ask's row names another block after the conversion
// than before it, and unless each was still made at madeAt: else the case proves nothing.
//
// The walk of the issue's tree at that cut (docs.WalkIssueTree), which a version's record and its
// render are built from, and the decisions record at that cut (docs.ReadQueryRecord) answer each
// pair's first block's ask first, as the blocks stood in the spec at that version. A place climbed
// from the block each row names after the conversion, which held no text_rank at that cut, is no
// place for either ask, and the read then orders the top-level pair by its ids and fails, naming
// both asks.
//
// A transaction begun before the cut was read (late), as a restore or a conversion that dates its
// tuples at its start may be, then writes three tuples of the asks' places, dated at its start: an
// asked_on that moves the ask of the first top-level block onto the block q-four, a text_rank of
// that first block after the second's, and a text_parent that puts q-three under the callout
// box-two, where its own text_rank stands it after q-four. The first two each stand the first
// top-level block's ask after the second's, and the third q-three's ask after q-four's, so a read
// that takes any one of the three by its time alone answers a pair out of order. The test fails
// unless the transaction began by the cut's time, unless each tuple took a seq above the cut's,
// and unless at the cut the first's ask stood on its own block, the second block held a
// text_rank, q-three stood under box-one and box-two held a text_rank: else the case proves
// nothing. Once that transaction has committed, the walk and the decisions record read again at
// the cut answer each pair as the first reads did, since a record's cut takes the tuples at or
// below its seq alone. Else the test fails, printing `<read> read again of <key> answers the ask
// <id> of the second block <block> before the ask <id> of the first block <block>, after a
// transaction begun at <time>, by the cut's time <time>, committed tuples of their places above
// the cut's seq <seq>: want the order the first read at that cut answered, by the tuples at or
// below that seq alone`, for each pair and each read.
//
// Last, the test holds a record's cut to its own seq, neither below nor past it. One transaction
// states three asked_on of the ask of the first top-level block, all dated at its one start, so
// their seqs alone order them: one onto the room's block of q-four, which stands that ask after
// the second block's, one back onto its own block in the room, and one onto q-four's again. The
// cut is the head's as that transaction reads it between the second and the third
// (refs.HeadCut), so its read seq is the seq of the asked_on onto its own block. The test fails
// unless that read seq is that asked_on's seq, and unless the third took the seq just past it:
// else the case proves nothing. Once the transaction has committed, the walk and the decisions
// record at that cut answer the first block's ask before the second's. Else the test fails,
// printing `<read> at the cut of <key> whose read seq <seq> is the seq of the asked_on that stands
// the ask <id> of the first block <block> on its own block <block> answers it after the ask <id>
// of the second block <block>: want the asked_on at the cut's own seq taken, and the ones that move
// the ask onto the block <block> of q-four, at the seq <seq> below it and at the seq <seq> just
// past it, left out`: a read that leaves out the tuple at the cut's own seq takes the one below
// it, and one that takes a tuple past its seq takes the one just past it.
func requireTheAsksOfAVersionWhereTheyStoodThen(t *testing.T, handler http.Handler, database *store.Store, deps Deps, key string, asked map[string]string, pairs [][2]string, madeAt time.Time) {
	t.Helper()
	ctx := context.Background()
	documents := deps.Docs.(*docs.Service)
	spec := readDecisionDocument(t, database, key, "spec")
	rowBlock := func(ask string) string {
		t.Helper()
		var address string
		if err := database.Pool.QueryRow(ctx, `
			select a.ref_key || '#' || k.block_id from asks k join artifacts a on a.id = k.block_artifact_id
			where k.id = $1::uuid`, ask).Scan(&address); err != nil {
			t.Fatalf("read the block the row of the ask %s of %s names: %v", ask, key, err)
		}
		return address
	}
	before := make(map[string]string, len(asked))
	for block, ask := range asked {
		before[block] = rowBlock(ask)
	}

	settleIssue(t, documents, key)
	reconcileUntilNothingOwed(t, handler, deps, key)
	number := newestVersionOf(t, database, spec.id)
	late, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction before the cut after version %d of %s of %s: %v", number, spec.refKey, key, err)
	}
	defer late.Rollback(ctx)
	var began time.Time
	if err := late.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read when the transaction begun before the cut of %s began: %v", key, err)
	}
	cut, err := refs.HeadCut(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the head's cut after version %d of %s of %s: %v", number, spec.refKey, key, err)
	}
	if cut.At.Before(madeAt) {
		t.Fatalf("the cut after version %d of %s of %s was read at %s, before its asks were made at %s: this case proves nothing",
			number, spec.refKey, key, cut.At.UTC().Format(time.RFC3339Nano), madeAt.UTC().Format(time.RFC3339Nano))
	}
	if cut.At.Before(began) {
		t.Fatalf("the cut after version %d of %s of %s was read at %s, before the transaction begun before it began at %s: this case proves nothing",
			number, spec.refKey, key, cut.At.UTC().Format(time.RFC3339Nano), began.UTC().Format(time.RFC3339Nano))
	}

	if converted, err := documents.ConvertIssue(ctx, key, docs.IssueRoomGate, false); err != nil || converted.Outcome != docs.IssueConverted {
		t.Fatalf("the conversion of %s answered %+v, %v; want it converted", key, converted, err)
	}
	for block, ask := range asked {
		if moved := rowBlock(ask); moved == before[block] {
			t.Fatalf("the row of the ask %s of %s of %s names the block %s after the conversion, as before it: want the conversion to move it into the issue's room, without which this case proves nothing",
				ask, block, key, moved)
		}
		if row, node := askMadeAt(t, database, ask, block); !row.Equal(madeAt) || !node.Equal(madeAt) {
			t.Fatalf("the conversion of %s left the ask %s of %s made at %s (its node at %s), want it kept at %s: this case proves nothing",
				key, ask, block, row, node, madeAt)
		}
	}

	walk, err := docs.WalkIssueTree(ctx, database.Pool, key, cut)
	if err != nil {
		t.Fatalf("walk the tree of %s at version %d of %s (%s): %v", key, number, spec.refKey, cut, err)
	}
	record, err := docs.ReadQueryRecord(ctx, database.Pool, key, graphstore.QueryDecisions, cut)
	if err != nil {
		t.Fatalf("read the decisions record of %s at version %d of %s (%s): %v", key, number, spec.refKey, cut, err)
	}
	version := fmt.Sprintf("at version %d of %s", number, spec.refKey)
	for _, read := range []askOrderRead{
		{"the walk of the tree " + version, walkAddresses(walk.Nodes)},
		{"the decisions record " + version, walkAddresses(record.Nodes)},
	} {
		for _, pair := range pairs {
			if at, after := askPositions(t, read, key, asked[pair[0]], asked[pair[1]]); after < at {
				t.Errorf("%s of %s answers the ask %s of the second block %s before the ask %s of the first block %s, both made at %s by one edit and moved by the issue's conversion since: want them in the order their blocks stood in at that version, not of their ids",
					read.name, key, asked[pair[1]], pair[1], asked[pair[0]], pair[0], madeAt.UTC().Format(time.RFC3339Nano))
			}
		}
	}

	// atCut is what the newest asserted tuple of the kind tuple out of the node kind/id at or
	// below the cut's seq holds: its far end, or its value.
	atCut := func(kind, id, tuple string) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select t.to_id from graph_tuples t
				where t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.seq <= $4 and t.asserted
				order by t.at desc, t.seq desc limit 1), '')`, kind, id, tuple, cut.ReadSeq).Scan(&held); err != nil {
			t.Fatalf("read the %s of %s %s at the cut of %s: %v", tuple, kind, id, key, err)
		}
		return held
	}
	first, second := pairs[0][0], pairs[0][1]
	box, callout := spec.address("box-one"), spec.address("box-two")
	secondRank := atCut(refs.BlockNodeKind, before[second], refs.AttributeTextRank)
	if on := atCut(graphstore.KindAsk, asked[first], graphstore.TupleAskedOn); on != before[first] || secondRank == "" {
		t.Fatalf("at the cut of %s the ask %s of %s stood on %q and the block %s held the text_rank %q: want the ask on its own block %s and a text_rank of %s, without which this case proves nothing",
			key, asked[first], first, on, before[second], secondRank, before[first], second)
	}
	if parent := atCut(refs.BlockNodeKind, before["q-three"], refs.TupleTextParent); parent != box || atCut(refs.BlockNodeKind, callout, refs.AttributeTextRank) == "" {
		t.Fatalf("at the cut of %s the block %s stood under %q, and %s held the text_rank %q: want q-three under %s and a text_rank of box-two, without which this case proves nothing",
			key, before["q-three"], parent, callout, atCut(refs.BlockNodeKind, callout, refs.AttributeTextRank), box)
	}
	for _, tuple := range []struct{ what, kind, id, relation, toKind, to string }{
		{"the asked_on of the ask of " + first + " to the block q-four", graphstore.KindAsk, asked[first], graphstore.TupleAskedOn, refs.BlockNodeKind, before["q-four"]},
		{"a text_rank of the block " + first + " after the block " + second + "'s", refs.BlockNodeKind, before[first], refs.AttributeTextRank, graphstore.KindValue, secondRank + "V"},
		{"the text_parent of the block q-three to the callout box-two", refs.BlockNodeKind, before["q-three"], refs.TupleTextParent, refs.BlockNodeKind, callout},
	} {
		var seq int64
		if err := late.QueryRow(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
			returning seq`, tuple.kind, tuple.id, tuple.relation, tuple.toKind, tuple.to).Scan(&seq); err != nil {
			t.Fatalf("state %s of %s in the transaction begun before the cut: %v", tuple.what, key, err)
		}
		if seq <= cut.ReadSeq {
			t.Fatalf("%s of %s took the seq %d, at or below the cut's %d: this case proves nothing", tuple.what, key, seq, cut.ReadSeq)
		}
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction begun before the cut of %s: %v", key, err)
	}

	if walk, err = docs.WalkIssueTree(ctx, database.Pool, key, cut); err != nil {
		t.Fatalf("walk the tree of %s again at version %d of %s (%s): %v", key, number, spec.refKey, cut, err)
	}
	if record, err = docs.ReadQueryRecord(ctx, database.Pool, key, graphstore.QueryDecisions, cut); err != nil {
		t.Fatalf("read the decisions record of %s again at version %d of %s (%s): %v", key, number, spec.refKey, cut, err)
	}
	for _, read := range []askOrderRead{
		{"the walk of the tree " + version, walkAddresses(walk.Nodes)},
		{"the decisions record " + version, walkAddresses(record.Nodes)},
	} {
		for _, pair := range pairs {
			if at, after := askPositions(t, read, key, asked[pair[0]], asked[pair[1]]); after < at {
				t.Errorf("%s read again of %s answers the ask %s of the second block %s before the ask %s of the first block %s, after a transaction begun at %s, by the cut's time %s, committed tuples of their places above the cut's seq %d: want the order the first read at that cut answered, by the tuples at or below that seq alone",
					read.name, key, asked[pair[1]], pair[1], asked[pair[0]], pair[0], began.UTC().Format(time.RFC3339Nano), cut.At.UTC().Format(time.RFC3339Nano), cut.ReadSeq)
			}
		}
	}

	// The edges of a record's cut: three asked_on of the first block's ask in one transaction,
	// its cut read between the second and the third.
	home, away := rowBlock(asked[first]), rowBlock(asked["q-four"])
	edge, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that states the asked_on of the ask %s of %s: %v", asked[first], key, err)
	}
	defer edge.Rollback(ctx)
	state := func(what, to string) int64 {
		t.Helper()
		var seq int64
		if err := edge.QueryRow(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
			returning seq`, graphstore.KindAsk, asked[first], graphstore.TupleAskedOn, refs.BlockNodeKind, to).Scan(&seq); err != nil {
			t.Fatalf("state the asked_on of the ask %s of %s %s: %v", asked[first], key, what, err)
		}
		return seq
	}
	below := state("onto the block "+away+" of q-four", away)
	own := state("back onto its own block "+home, home)
	edgeCut, err := refs.HeadCut(ctx, edge)
	if err != nil {
		t.Fatalf("read the head's cut of %s in the transaction that states the asked_on of the ask %s: %v", key, asked[first], err)
	}
	past := state("onto the block "+away+" of q-four again", away)
	if edgeCut.ReadSeq != own || past != own+1 {
		t.Fatalf("the cut of %s read seq %d, and the asked_on of the ask %s took the seqs %d onto %s, %d onto %s and %d onto %s again: want the cut's read seq that of the asked_on onto %s and the next one just past it, without which this case proves nothing",
			key, edgeCut.ReadSeq, asked[first], below, away, own, home, past, away, home)
	}
	if err := edge.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction that states the asked_on of the ask %s of %s: %v", asked[first], key, err)
	}
	if walk, err = docs.WalkIssueTree(ctx, database.Pool, key, edgeCut); err != nil {
		t.Fatalf("walk the tree of %s at %s: %v", key, edgeCut, err)
	}
	if record, err = docs.ReadQueryRecord(ctx, database.Pool, key, graphstore.QueryDecisions, edgeCut); err != nil {
		t.Fatalf("read the decisions record of %s at %s: %v", key, edgeCut, err)
	}
	for _, read := range []askOrderRead{
		{"the walk of the tree", walkAddresses(walk.Nodes)},
		{"the decisions record", walkAddresses(record.Nodes)},
	} {
		if at, after := askPositions(t, read, key, asked[first], asked[second]); after < at {
			t.Errorf("%s at the cut of %s whose read seq %d is the seq of the asked_on that stands the ask %s of the first block %s on its own block %s answers it after the ask %s of the second block %s: want the asked_on at the cut's own seq taken, and the ones that move the ask onto the block %s of q-four, at the seq %d below it and at the seq %d just past it, left out",
				read.name, key, edgeCut.ReadSeq, asked[first], first, home, asked[second], second, away, below, past)
		}
	}
}

// requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands is the case of
// TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder whose three asks stand in three
// documents of one issue, made at one time. Only an issue's room makes them so: its settlement
// reconciles the ask blocks of every fragment of the room in its one transaction (docs'
// reconcileAskBlocks) and opens each new one at that transaction's now() (createAskBlock), while
// each document of an unconverted issue is a room of its own, settled in a transaction of its own.
// So the test creates a converted issue, uploads its plan and then its Verification document, each
// of which joins the issue's room, and settles them; then one edit adds an ask block at the end of
// the spec, another at the end of the Verification document and a third at the end of the plan,
// and one settlement of the room opens the three asks. The settle delay of an hour starts no
// settlement of its own, so the only ones are those the test runs (SettleIssueDocuments, which a
// close runs). The test fails unless the three documents stand in one room, unless the three asks'
// made_at, off their rows and their nodes, are one time, unless each block's text_parent is its
// own document's node, so each block stands at the top level of its own document, unless the
// plan's id, `<key>/plan-md`, sorts before the spec's, `<key>/spec`, and the Verification
// document's, `<key>/verification-md`, and unless the plan was created before the Verification
// document (artifacts.created_at): else an order by the documents' ids would answer the asks as the
// bands do, or an order by when each document was created would answer q-verification's ask before
// q-plan's as the bands do, and the case would prove nothing.
//
// Every read the four-ask case reads answers the spec's ask before the plan's and the
// Verification document's ask before the plan's, as the place compares the band of the document
// first (refs.DocumentPlace): the spec's (refs.RankBandSpec) and the Verification document's
// (refs.RankBandVerification) stand before the plan's (refs.RankBandPlan) in every tree read. Else
// the test fails, printing `<read> of <key> answers the ask <id> of q-plan in <plan> before the ask
// <id> of <block> in <document>, all three made at <time> by one settlement of the issue's room:
// want the ask <id> of <the spec or the Verification document> first, as every tree read answers
// that document's blocks before the plan's, whatever the ids <plan> and <document> say`. The control
// has refs.DocumentPlace compare the document's id and then the path, and each read then answers
// the plan's ask first and fails, naming both asks.
func requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands(t *testing.T) {
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	settle := func(key string) {
		t.Helper()
		if err := deps.Docs.SettleIssueDocuments(ctx, key); err != nil {
			t.Fatalf("settle the documents of %s: %v", key, err)
		}
		awaitNoSettlementOwed(t, database)
	}
	createReferenceAPIProject(t, handler, "ASKD")
	key := createDigestIssue(t, handler, database, "ASKD", "Three questions of three documents", threeDocumentsSpec, false).Key
	uploadAs(t, handler, key, "plan.md", threeDocumentsPlan, "alice")
	uploadAs(t, handler, key, "verification.md", threeDocumentsVerification, "alice")
	settle(key)
	spec := readDecisionDocument(t, database, key, "spec")
	verification := readDecisionDocument(t, database, key, model.ArtifactSlugVerification)
	plan := readDecisionDocument(t, database, key, model.ArtifactSlugPlan)
	if spec.room != plan.room || verification.room != plan.room {
		t.Fatalf("the spec %s of %s is edited in the room %s, the Verification document %s in %s and the plan %s in %s, want all three in the issue's room, whose one settlement opens the asks of all three: this case proves nothing",
			spec.refKey, key, spec.room, verification.refKey, verification.room, plan.refKey, plan.room)
	}
	type asked struct {
		name, block, ask string
		document         decisionDocument
	}
	earlier := []asked{
		{name: "the spec", block: "q-spec", document: spec},
		{name: "the Verification document", block: "q-verification", document: verification},
	}
	for _, write := range []struct {
		document decisionDocument
		markdown string
	}{{spec, threeDocumentsSpecAsk}, {verification, threeDocumentsVerificationAsk}, {plan, threeDocumentsPlanAsk}} {
		if response := editDocument(t, handler, write.document.id, insertAtEnd(write.markdown)); response.Code != http.StatusOK {
			t.Fatalf("add an ask block at the end of %s: status=%d body=%s", write.document.refKey, response.Code, response.Body.String())
		}
	}
	settle(key)
	planAsk := askOfBlock(t, database, key, "q-plan")
	madeAt, planNode := askMadeAt(t, database, planAsk, "q-plan")
	if !planNode.Equal(madeAt) {
		t.Fatalf("the ask %s of q-plan of %s was made at %s and its node at %s: want one time, as one settlement of the issue's room opens it, without which this case proves nothing",
			planAsk, key, madeAt, planNode)
	}
	for index := range earlier {
		ask := &earlier[index]
		ask.ask = askOfBlock(t, database, key, ask.block)
		if row, node := askMadeAt(t, database, ask.ask, ask.block); !row.Equal(madeAt) || !node.Equal(madeAt) {
			t.Fatalf("the ask %s of %s of %s was made at %s (its node at %s), and the ask %s of q-plan at %s: want one time, as one settlement of the issue's room opens all three, without which this case proves nothing",
				ask.ask, ask.block, key, row, node, planAsk, madeAt)
		}
	}
	for _, ask := range append(slices.Clone(earlier), asked{name: "the plan", block: "q-plan", ask: planAsk, document: plan}) {
		if parent, _ := askBlockPlace(t, database, ask.ask, ask.block); parent != graphstore.KindArtifact+":"+ask.document.refKey {
			t.Fatalf("the text_parent of %s of %s is %s, want the node of its own document, %s, at its top level: this case proves nothing",
				ask.block, key, parent, ask.document.refKey)
		}
	}
	if !(plan.refKey < spec.refKey && plan.refKey < verification.refKey) {
		t.Fatalf("the ids of the documents of %s are %s, %s and %s, want the plan's before the spec's and the Verification document's, so that an order of the documents by id answers the plan's ask first: this case proves nothing",
			key, spec.refKey, verification.refKey, plan.refKey)
	}
	var planCreated, verificationCreated time.Time
	if err := database.Pool.QueryRow(ctx, `
		select p.created_at, v.created_at from artifacts p, artifacts v
		where p.id = $1::uuid and v.id = $2::uuid`, plan.id, verification.id).Scan(&planCreated, &verificationCreated); err != nil {
		t.Fatalf("read when the plan %s and the Verification document %s of %s were created: %v", plan.refKey, verification.refKey, key, err)
	}
	if !planCreated.Before(verificationCreated) {
		t.Fatalf("the plan %s of %s was created at %s and the Verification document %s at %s, want the plan first, so that an order of the documents by when each was created answers the plan's ask before the Verification document's: this case proves nothing",
			plan.refKey, key, planCreated, verification.refKey, verificationCreated)
	}
	for _, read := range askOrderReads(t, handler, database, key) {
		for _, ask := range earlier {
			if at, after := askPositions(t, read, key, ask.ask, planAsk); after < at {
				t.Errorf("%s of %s answers the ask %s of q-plan in %s before the ask %s of %s in %s, all three made at %s by one settlement of the issue's room: want the ask %s of %s first, as every tree read answers that document's blocks before the plan's, whatever the ids %s and %s say",
					read.name, key, planAsk, plan.refKey, ask.ask, ask.block, ask.document.refKey, madeAt.UTC().Format(time.RFC3339Nano),
					ask.ask, ask.name, plan.refKey, ask.document.refKey)
			}
		}
	}
}

// requireTheAsksOfTwoDocumentsOfOneBand is the case of
// TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder whose two asks stand in two documents
// of one band in one issue room, made at one time by one settlement of that room. No API route puts
// two documents of one band into one room: documentJoinsIssueRoom joins only spec, verification-md
// and plan-md, conversionDocumentsStatement takes only those three bands and clears artifacts.role,
// and no route sets artifacts.role independently of slug. The database schema and room layout
// (roomLayoutSQL) admit non-role documents (RankBandOther) in document_rooms, so the test creates
// z-notes.md and then a-notes.md on a converted issue through the upload route and joins both to
// the issue's room through document_rooms, then edits both fragments and settles the room through
// the product.
func requireTheAsksOfTwoDocumentsOfOneBand(t *testing.T) {
	ctx := context.Background()
	seedHandler, database, seedDeps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, seedHandler, "ASKB")
	key := createDigestIssue(t, seedHandler, database, "ASKB", "Two questions of one band", threeDocumentsSpec, false).Key
	uploadAs(t, seedHandler, key, "z-notes.md", "", "alice")
	uploadAs(t, seedHandler, key, "a-notes.md", "", "alice")
	if err := seedDeps.Docs.SettleIssueDocuments(ctx, key); err != nil {
		t.Fatalf("settle the initial documents of %s: %v", key, err)
	}
	awaitNoSettlementOwed(t, database)
	spec := readDecisionDocument(t, database, key, "spec")
	first := readDecisionDocument(t, database, key, "z-notes-md")
	second := readDecisionDocument(t, database, key, "a-notes-md")
	if _, err := database.Pool.Exec(ctx, `
		insert into document_rooms (artifact_id, room) values ($1::uuid, $3::uuid), ($2::uuid, $3::uuid)
	`, first.id, second.id, spec.room); err != nil {
		t.Fatalf("join %s and %s to the room %s of %s: %v", first.refKey, second.refKey, spec.room, key, err)
	}
	first = readDecisionDocument(t, database, key, "z-notes-md")
	second = readDecisionDocument(t, database, key, "a-notes-md")
	if first.room != spec.room || second.room != spec.room {
		t.Fatalf("the documents %s (room %s) and %s (room %s) of %s do not both stand in the issue's room %s: this case proves nothing",
			first.refKey, first.room, second.refKey, second.room, key, spec.room)
	}
	// A fresh server loads the issue room over the new layout (roomLayoutSQL) with both fragments.
	handler, _, deps := newTestServer(t, testServerOptions{store: database, settle: time.Hour})
	settle := func(key string) {
		t.Helper()
		if err := deps.Docs.SettleIssueDocuments(ctx, key); err != nil {
			t.Fatalf("settle the documents of %s: %v", key, err)
		}
		awaitNoSettlementOwed(t, database)
	}
	for _, write := range []struct {
		name, markdown string
	}{{"z-notes.md", oneBandFirstNotes}, {"a-notes.md", oneBandSecondNotes}} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
			map[string]any{"name": write.name, "content": write.markdown}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("seed paragraphs in %s of %s: status=%d body=%s", write.name, key, response.Code, response.Body.String())
		}
	}
	settle(key)
	for _, write := range []struct {
		document decisionDocument
		markdown string
	}{{first, oneBandFirstAsk}, {second, oneBandSecondAsk}} {
		if response := editDocument(t, handler, write.document.id, insertAtEnd(write.markdown)); response.Code != http.StatusOK {
			t.Fatalf("add an ask block at the end of %s: status=%d body=%s", write.document.refKey, response.Code, response.Body.String())
		}
	}
	settle(key)
	firstAsk := askOfBlock(t, database, key, "q-first")
	secondAsk := askOfBlock(t, database, key, "q-second")
	madeAt, firstNode := askMadeAt(t, database, firstAsk, "q-first")
	if !firstNode.Equal(madeAt) {
		t.Fatalf("the ask %s of q-first of %s was made at %s and its node at %s: want one time, as one settlement of the issue's room opens it, without which this case proves nothing",
			firstAsk, key, madeAt, firstNode)
	}
	if row, node := askMadeAt(t, database, secondAsk, "q-second"); !row.Equal(madeAt) || !node.Equal(madeAt) {
		t.Fatalf("the ask %s of q-second of %s was made at %s (its node at %s), and the ask %s of q-first at %s: want one time, as one settlement of the issue's room opens both, without which this case proves nothing",
			secondAsk, key, row, node, firstAsk, madeAt)
	}
	firstParent, firstRank := askBlockPlace(t, database, firstAsk, "q-first")
	secondParent, secondRank := askBlockPlace(t, database, secondAsk, "q-second")
	if firstParent != graphstore.KindArtifact+":"+first.refKey || secondParent != graphstore.KindArtifact+":"+second.refKey {
		t.Fatalf("the text_parents of q-first and q-second of %s are %s and %s, want the nodes of their own documents %s and %s: this case proves nothing",
			key, firstParent, secondParent, first.refKey, second.refKey)
	}
	if !(secondRank < firstRank) {
		t.Fatalf("the block q-first in %s holds the text_rank %q and q-second in %s holds %q, want q-second's before q-first's so that an order by path alone answers q-second first: this case proves nothing",
			first.refKey, firstRank, second.refKey, secondRank)
	}
	var firstBand, secondBand string
	var firstCreated, secondCreated time.Time
	if err := database.Pool.QueryRow(ctx, `
		select `+refs.DocumentBandSQL("f")+`, f.created_at, `+refs.DocumentBandSQL("s")+`, s.created_at
		from artifacts f, artifacts s
		where f.id = $1::uuid and s.id = $2::uuid`, first.id, second.id).Scan(&firstBand, &firstCreated, &secondBand, &secondCreated); err != nil {
		t.Fatalf("read the bands and created times of %s and %s of %s: %v", first.refKey, second.refKey, key, err)
	}
	if firstBand != secondBand || firstBand != string(refs.RankBandOther) {
		t.Fatalf("the documents %s and %s of %s stand in bands %q and %q, want both in band %q: this case proves nothing",
			first.refKey, second.refKey, key, firstBand, secondBand, string(refs.RankBandOther))
	}
	if !firstCreated.Before(secondCreated) {
		t.Fatalf("the document %s of %s was created at %s and %s at %s, want %s first: this case proves nothing",
			first.refKey, key, firstCreated, second.refKey, secondCreated, first.refKey)
	}
	if !(second.refKey < first.refKey) {
		t.Fatalf("the ids of the documents of %s are %s and %s, want %s before %s so that an order by ref_key answers q-second first: this case proves nothing",
			key, first.refKey, second.refKey, second.refKey, first.refKey)
	}
	for _, read := range askOrderReads(t, handler, database, key) {
		if at, after := askPositions(t, read, key, firstAsk, secondAsk); after < at {
			t.Errorf("%s of %s answers the ask %s of q-second in %s (created at %s) before the ask %s of q-first in %s (created at %s), both documents of band %q and both asks made at %s by one settlement of the issue's room: want the ask %s of %s first, as two documents of one band stand by when each was created, whatever their ids %s and %s and their text ranks %q and %q say",
				read.name, key, secondAsk, second.refKey, secondCreated.UTC().Format(time.RFC3339Nano),
				firstAsk, first.refKey, firstCreated.UTC().Format(time.RFC3339Nano),
				firstBand, madeAt.UTC().Format(time.RFC3339Nano),
				firstAsk, first.refKey, second.refKey, first.refKey, secondRank, firstRank)
		}
	}
}

// askMadeAt is when the ask ask, of the block block, was made: off its row (created_at) and off
// its node (made_at).
func askMadeAt(t *testing.T, database *store.Store, ask, block string) (row, node time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select k.created_at, n.made_at from asks k join graph_nodes n on n.kind = $2 and n.id = k.id::text
		where k.id = $1::uuid`, ask, graphstore.KindAsk).Scan(&row, &node); err != nil {
		t.Fatalf("read when the ask %s of %s was made: %v", ask, block, err)
	}
	return row, node
}

// askBlockPlace is where the block block of the ask ask stands in its document's text, as the
// store last states it: the node its text_parent names, as `<kind>:<id>`, and its text_rank among
// the blocks of that text parent.
func askBlockPlace(t *testing.T, database *store.Store, ask, block string) (parent, textRank string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select parent.to_kind || ':' || parent.to_id, rank.to_id from asks k
		join artifacts a on a.id = k.block_artifact_id
		cross join lateral (
			select t.to_kind, t.to_id from graph_tuples t
			where t.from_kind = $2 and t.from_id = a.ref_key || '#' || k.block_id and t.kind = $3
			order by t.at desc, t.seq desc limit 1) parent
		cross join lateral (
			select t.to_id from graph_tuples t
			where t.from_kind = $2 and t.from_id = a.ref_key || '#' || k.block_id and t.kind = $4 and t.to_kind = $5
			order by t.at desc, t.seq desc limit 1) rank
		where k.id = $1::uuid`, ask, refs.BlockNodeKind, refs.TupleTextParent, refs.AttributeTextRank, graphstore.KindValue).Scan(&parent, &textRank); err != nil {
		t.Fatalf("read the text_parent and the text_rank of the block %s of the ask %s: %v", block, ask, err)
	}
	return parent, textRank
}

// askOrderRead is one read that answers the asks of an issue: what it is, and the store address,
// `<kind>:<id>`, of each node it answers, in its order.
type askOrderRead struct {
	name      string
	addresses []string
}

// askOrderReads is every read that answers the asks of key: the tree read with no view,
// `?view=decisions`, the walk of the issue's tree every record and render is built from
// (docs.WalkIssueTree), and the decisions record (docs.ReadQueryRecord).
func askOrderReads(t *testing.T, handler http.Handler, database *store.Store, key string) []askOrderRead {
	t.Helper()
	ctx := context.Background()
	treeAddresses := func(query string) []string {
		t.Helper()
		read := treeRead(t, handler, key, query, "alice", false)
		addresses := make([]string, len(read.Nodes))
		for index, node := range read.Nodes {
			addresses[index] = node.Kind + ":" + node.ID
		}
		return addresses
	}
	walk, err := docs.WalkIssueTree(ctx, database.Pool, key, refs.TreeCut{})
	if err != nil {
		t.Fatalf("walk the tree of %s: %v", key, err)
	}
	record, err := docs.ReadQueryRecord(ctx, database.Pool, key, graphstore.QueryDecisions, refs.TreeCut{})
	if err != nil {
		t.Fatalf("read the decisions record of %s: %v", key, err)
	}
	return []askOrderRead{
		{"the tree read with no view", treeAddresses("")},
		{"the tree read ?view=decisions", treeAddresses("?view=decisions")},
		{"the walk of the tree", walkAddresses(walk.Nodes)},
		{"the decisions record", walkAddresses(record.Nodes)},
	}
}

// askPositions is where read answers the asks first and second of key, and fails the test unless
// it answers both.
func askPositions(t *testing.T, read askOrderRead, key, first, second string) (at, after int) {
	t.Helper()
	at = slices.Index(read.addresses, graphstore.KindAsk+":"+first)
	after = slices.Index(read.addresses, graphstore.KindAsk+":"+second)
	if at < 0 || after < 0 {
		t.Fatalf("%s of %s answers the asks %s at %d and %s at %d, want both: it answers %v", read.name, key, first, at, second, after, read.addresses)
	}
	return at, after
}

// requireThePlaceOrdersTheAsksOfOneTime is the case of
// TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder that holds refs.CompareSiblings, by
// which each read the other cases read orders the asks of an issue, to the whole of the place it
// breaks a tie of made_at by, where no write of the other cases reaches: an ask of each band - the
// spec, the issue room's own fragment, the Verification document, the plan, then any other
// document - two documents of one band created at one time, which only their ref_keys order, and
// two blocks of one document, which only their paths order, and last two asks of one place, which
// only their addresses order. The asks are made at one time, and wherever the part of the place
// that orders two neighbours leaves another key a say, that key runs against the order they stand
// in: the ids descend all through but for the last two; from one band to the next the created
// times descend, while the paths, which open with their band's byte, rise with it; of the band of
// other documents, the one created first has the later ref_key and the later path, and of the two
// created at one time the lower ref_key has the later path. So of each two neighbours one key alone
// answers their order: the band, the created time, the ref_key, the path or the address.
func requireThePlaceOrdersTheAsksOfOneTime(t *testing.T) {
	madeAt := time.Date(2026, time.December, 1, 2, 0, 0, 0, time.UTC)
	ask := func(id string, band byte, createdMinutes int, document, path string) refs.TreeChild {
		return refs.TreeChild{
			Node: refs.Target{Kind: graphstore.KindAsk, ID: id}, MadeAt: madeAt,
			Place: refs.DocumentPlace{Band: band, Created: madeAt.Add(time.Duration(createdMinutes-60) * time.Minute), Document: document, Path: path},
		}
	}
	order := []refs.TreeChild{
		ask("f0000000-0000-4000-8000-000000000008", refs.RankBandSpec, 8, "ASKP-1/spec", "1z"),
		ask("f0000000-0000-4000-8000-000000000007", refs.RankBandTree, 7, "ASKP-1/tree", "2y"),
		ask("f0000000-0000-4000-8000-000000000006", refs.RankBandVerification, 6, "ASKP-1/verification-md", "3x"),
		ask("f0000000-0000-4000-8000-000000000005", refs.RankBandPlan, 5, "ASKP-1/plan-md", "4w"),
		ask("f0000000-0000-4000-8000-000000000004", refs.RankBandOther, 1, "ASKP-1/z-notes-md", "5v"),
		ask("f0000000-0000-4000-8000-000000000003", refs.RankBandOther, 2, "ASKP-1/b-notes-md", "5u"),
		ask("f0000000-0000-4000-8000-000000000002", refs.RankBandOther, 2, "ASKP-1/c-notes-md", "5t"),
		ask("f0000000-0000-4000-8000-000000000001", refs.RankBandOther, 2, "ASKP-1/c-notes-md", "5t 1"),
		ask("f0000000-0000-4000-8000-000000000009", refs.RankBandOther, 2, "ASKP-1/c-notes-md", "5t 1"),
	}
	for index := range order[1:] {
		first, second := order[index], order[index+1]
		if got, back := refs.CompareSiblings(first, second), refs.CompareSiblings(second, first); got >= 0 || back <= 0 {
			t.Errorf("refs.CompareSiblings answers %d for the ask %s in %s (band %q, created %s, path %q) against the ask %s in %s (band %q, created %s, path %q), and %d the other way, both made at %s: want the first before the second, by the band of its document (the spec, the room's own fragment, the Verification document, the plan, then any other), then, of two documents of one band, by when each was created and then by ref_key, then by its path, and last by its address",
				got, first.Node.ID, first.Place.Document, string(first.Place.Band), first.Place.Created.Format(time.RFC3339), first.Place.Path,
				second.Node.ID, second.Place.Document, string(second.Place.Band), second.Place.Created.Format(time.RFC3339), second.Place.Path,
				back, madeAt.Format(time.RFC3339))
		}
	}
}
