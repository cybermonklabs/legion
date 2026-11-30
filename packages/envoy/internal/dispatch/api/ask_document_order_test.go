package api

import (
	"context"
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
//
// A third case holds three asks of three documents of one issue, the spec's, the Verification
// document's and the plan's, made at one time by the one settlement of the issue's room
// (requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands): the plan's id sorts before the spec's
// and the Verification document's, while every tree read answers the blocks of the spec and of the
// Verification document before the plan's, and every read answers the spec's ask and the
// Verification document's ask before the plan's. Its control has refs.DocumentPlace compare the
// document's id and then the path, and each read then answers the plan's ask first and fails,
// naming both asks.
func TestTheTreeReadAnswersTheAsksOfOneEditInTheirDocumentsOrder(t *testing.T) {
	t.Parallel()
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
			for block, ask := range asked {
				if again := askOfBlock(t, database, key, block); again != ask {
					t.Fatalf("the move of q-one in the text of %s gave %s the ask %s, want its ask %s kept: this case proves nothing", key, block, again, ask)
				}
			}
			if !(asked[second] < asked[first]) {
				t.Fatalf("the ask %s of the second block %s of %s does not have the smaller id beside the ask %s of the first block %s: this case proves nothing",
					asked[second], second, key, asked[first], first)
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
		})
	}
	t.Run("three documents of one room", requireTheAsksOfThreeDocumentsInTheOrderOfTheirBands)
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
