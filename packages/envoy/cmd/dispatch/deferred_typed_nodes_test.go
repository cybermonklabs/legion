package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// typedNodesBound is the deployed block-index bound, docs' deferBlockIndexBlocks: a version of
	// more blocks leaves its block index to the block-index reconciliation, and the server's line
	// that says so (docs.BlockIndexDeferredMessage) names the bound it applied (bound=), which a
	// deferred write reads, so the case runs at this bound and no lowered one.
	typedNodesBound = 2_000
	// typedNodesProject and typedNodesName are the project and the name of the document each arm
	// writes its versions over.
	typedNodesProject = "TYPD"
	typedNodesName    = "typed-blocks.md"
	// typedNodesFirstHead opens the document's first version, which a bullet list brings to the
	// arm's block count (typedNodesFilled). It holds no typed block, so none of the next version's
	// typed nodes exists before that version's write; above the bound its own write indexes no
	// block either, so the document holds no document_blocks row until the reconciliation runs.
	typedNodesFirstHead = "The typed blocks arrive in the next version.\n\n"
	// typedNodesServes is the kind of the tuple a check's or a plan task's serves pointer states:
	// the attribute's name, as refs' pointerPairs names every pointer's tuple.
	typedNodesServes = "serves"
	// typedNodesWait bounds the waits on a pass in flight to give its lease back and on the write
	// to park, each a hang guard on a wait nothing healthy reaches.
	typedNodesWait = 2 * time.Minute
	// The reads a finding names: the write's own read inside its transaction, the read on a
	// separate connection while the write is parked before its commit, the separate read once it
	// has committed, and the separate read once the reconciliation indexed the document.
	typedNodesInside     = "inside the write's transaction"
	typedNodesPaused     = "while the write was paused, a read on a separate connection"
	typedNodesCommitted  = "after the commit, on a separate connection"
	typedNodesReconciled = "once the reconciliation indexed the document, on a separate connection"
	// typedNodesOuter and typedNodesInner are the ids of the two callouts the chain holds: the plan
	// task stands in the inner, the inner in a list item of a bullet list, and the list in the
	// outer, so the plan task's placement climbs through three ordinary containers, a list inside
	// a callout among them.
	typedNodesOuter = "k-holds"
	typedNodesInner = "k-inner"
	// typedNodesStray is the block id, under the document, of the node the eighth control writes:
	// no version of the document holds a block of that id.
	typedNodesStray = "k-stray"
	// The stages the census is read at (typedNodesCensusFindings).
	typedNodesFirstCommitted  = "after the first version's commit"
	typedNodesFirstIndexed    = "after the first version's reconciliation"
	typedNodesSecondCommitted = "after the second version's commit"
	typedNodesSecondIndexed   = "after the second version's reconciliation"
	// The four overdue documents (runTypedNodesOverdueArm), and the stages after which the census
	// of their database is read, each once the document it names is written.
	typedNodesOverdueFirst         = "the first overdue document"
	typedNodesOverdueSecond        = "the second overdue document"
	typedNodesOverdueThird         = "the third overdue document"
	typedNodesOverdueFourth        = "the fourth overdue document"
	typedNodesOverdueThirdWritten  = "after the third overdue document's deferred version"
	typedNodesOverdueFourthWritten = "after the fourth overdue document's backfill batch"
	typedNodesOverdueFirstWritten  = "after the first overdue document's later write"
	typedNodesOverdueSecondWritten = "after the second overdue document's creation"
	// typedNodesLiveParagraph is marker text a tab types into an existing paragraph of the first
	// and third overdue documents before each one's later write (putTypedNodesLiveTextAhead).
	// No version holds this text.
	typedNodesLiveParagraph = "A paragraph typed in the document's room, which no version holds."
)

// typedNodesFault is what an arm of the case does beside its writes.
type typedNodesFault int

const (
	// typedNodesNoFault writes both versions and nothing else.
	typedNodesNoFault typedNodesFault = iota
	// typedNodesPassDropped leaves the requirements, checks and plan tasks out of the first
	// deferred write (docs.FaultDropAuthoredPass).
	typedNodesPassDropped
	// typedNodesRowsBeforeHookRead leaves them out and has a second transaction commit the nodes
	// and tuples the case holds them to once the write has run its statements, before the write
	// reads its own.
	typedNodesRowsBeforeHookRead
	// typedNodesRowsAfterCommit leaves them out and has a second transaction commit those nodes
	// and tuples once the write has committed.
	typedNodesRowsAfterCommit
	// typedNodesAncestorsDropped leaves out the blocks their placement climbs through
	// (docs.FaultOmitAncestors).
	typedNodesAncestorsDropped
	// typedNodesRemovedKept leaves out all the second write states of the blocks it removes
	// (docs.FaultKeepRemoved).
	typedNodesRemovedKept
	// typedNodesPointersKept leaves out the retraction of the pointer tuples at each block the
	// second write removes (docs.FaultKeepGonePointers).
	typedNodesPointersKept
	// typedNodesServesRetracted has the test, once the reconciliation has indexed the first
	// version and before the read after it, append a tuple that retracts the check's serves of the
	// first requirement, a relation the first write stated (retractTypedNodesRelation).
	typedNodesServesRetracted
	// typedNodesStrayNode has the test, while the first version's block index is owed, write a
	// live block node of the document at typedNodesStray that states no tuple
	// (writeTypedNodesStray).
	typedNodesStrayNode
	// typedNodesUncounted reads the census after the first version's commit as one that leaves the
	// owed document's differences out and counts none of them: the test zeroes each kind's count
	// left out of the census's report (uncountTypedNodesCensus).
	typedNodesUncounted
	typedNodesTypeDropped
	typedNodesRankDropped
	typedNodesAncestorRankDropped
	typedNodesWrongRank
)

// hook is the deferred-write fault the arm arms (docs.DeferredWriteFaults), "" for none, and
// whether it arms it for the second write, which removes typed blocks, rather than the first.
func (f typedNodesFault) hook() (docs.DeferredWriteFault, bool) {
	switch f {
	case typedNodesPassDropped, typedNodesRowsBeforeHookRead, typedNodesRowsAfterCommit:
		return docs.FaultDropAuthoredPass, false
	case typedNodesAncestorsDropped:
		return docs.FaultOmitAncestors, false
	case typedNodesRemovedKept:
		return docs.FaultKeepRemoved, true
	case typedNodesPointersKept:
		return docs.FaultKeepGonePointers, true
	case typedNodesTypeDropped:
		return docs.FaultOmitNodeType, false
	case typedNodesRankDropped:
		return docs.FaultOmitRank, false
	case typedNodesAncestorRankDropped:
		return docs.FaultOmitAncestorRank, false
	case typedNodesWrongRank:
		return docs.FaultWrongRank, false
	}
	return "", false
}

// typedNodesStep is a step of the case an arm ends after.
type typedNodesStep int

const (
	// typedNodesFirstWrite is the reads of the first write.
	typedNodesFirstWrite typedNodesStep = iota
	// typedNodesFirstCensus is the census once the first version has committed.
	typedNodesFirstCensus
	// typedNodesFirstReconciliation is the read and the census once the reconciliation indexed the
	// first version.
	typedNodesFirstReconciliation
	// typedNodesSecondWrite is the reads of the second write.
	typedNodesSecondWrite
	// typedNodesWhole is every step, through the census once the reconciliation indexed the
	// second version.
	typedNodesWhole
)

// last is the step the arm ends after: the one its control fails at.
func (f typedNodesFault) last() typedNodesStep {
	switch f {
	case typedNodesPassDropped, typedNodesRowsBeforeHookRead, typedNodesRowsAfterCommit, typedNodesAncestorsDropped,
		typedNodesTypeDropped, typedNodesRankDropped, typedNodesAncestorRankDropped, typedNodesWrongRank:
		return typedNodesFirstWrite
	case typedNodesUncounted:
		return typedNodesFirstCensus
	case typedNodesServesRetracted, typedNodesStrayNode:
		return typedNodesFirstReconciliation
	case typedNodesRemovedKept, typedNodesPointersKept:
		return typedNodesSecondWrite
	}
	return typedNodesWhole
}

// typedNodesArm is one run of the case: how many blocks each of its versions holds, and its
// fault.
type typedNodesArm struct {
	blocks int
	fault  typedNodesFault
}

// typedNodesDocument is the document an arm writes its versions over: the issue that holds it, its
// id, the ref_key its blocks' nodes are addressed under, its slug and its project.
type typedNodesDocument struct{ issue, id, ref, slug, project string }

// typedNodesBlock is one requirement, check or plan task of the fixture: its role in the case,
// its id, the requirements its serves names, in order, and whether the second version removes it.
type typedNodesBlock struct {
	role, id string
	serves   []string
	removed  bool
}

// typedNodesBlocks are the fixture's requirements, check and plan task. The plan task stands in
// the chain and serves the second requirement and the first; the check serves the first and the
// second. The second version removes the first requirement and the check, and keeps the plan task
// as it was, its pointer at the first requirement among its words.
var typedNodesBlocks = []typedNodesBlock{
	{role: "the plan task", id: "t-builds", serves: []string{"r-second", "r-first"}},
	{role: "the first requirement", id: "r-first", removed: true},
	{role: "the second requirement", id: "r-second"},
	{role: "the check", id: "c-proves", serves: []string{"r-first", "r-second"}, removed: true},
}

// typedNodesAnswer is an answer of the process a goroutine of the test asked for (trySend).
type typedNodesAnswer struct {
	answer httpAnswer
	err    error
}

// typedNodesWrite is one version an arm writes and what it found of it: the version's number, the
// blocks the server serves for it, where it places each (typedNodesPlacement), the write's own
// read inside its transaction (hook), the separate read while the write was parked (paused) and
// the separate read after its commit (committed).
type typedNodesWrite struct {
	number                  int
	served                  []model.ArtifactBlock
	placement               typedNodesPlacement
	hook, paused, committed docs.StoreRowsForTest
}

// typedNodesRepeats is each tuple the reconciliation of a version appended that states again, at
// the value the write left it, a relation the version's write stated (typedNodesStatedFindings).
type typedNodesRepeats struct {
	version int
	tuples  []typedTupleRow
}

// typedNodesOutcome is what an arm found: every way the case fell short (findings), and each
// write it made and each reconciliation's repeats, for the record.
type typedNodesOutcome struct {
	findings []string
	writes   []typedNodesWrite
	repeats  []typedNodesRepeats
}

// typedNodesOverdueFault is what an arm over the overdue documents (runTypedNodesOverdueArm) does
// beside its writes: nothing, one fault of the census that the test builds of the census itself
// (typedNodesOverdueFault.census), or the block backfill dating a standing mark again.
type typedNodesOverdueFault int

const (
	// typedNodesOverdueNoFault reads the census as every census reads it.
	typedNodesOverdueNoFault typedNodesOverdueFault = iota
	// typedNodesOverdueRuleRemoved names no debt past the bound: the test drops the debts the
	// census names (graphcensus.StoreReport.Overdue).
	typedNodesOverdueRuleRemoved
	// typedNodesOverdueFromLatestVersion dates each debt from the document's latest markdown
	// version, as the block-index tick's log does.
	typedNodesOverdueFromLatestVersion
	// typedNodesOverdueEveryOwedDocument dates the debt of every document that owes its block index,
	// whether or not the census left out a difference of it (typedNodesOwingDocuments).
	typedNodesOverdueEveryOwedDocument
	// typedNodesOverdueWithoutTheMark dates each debt from the version history alone, without
	// store_owed_at.
	typedNodesOverdueWithoutTheMark
	// typedNodesOverdueBackfillRedates has the test date the fourth document's standing mark again
	// right after the block backfill's batch, as a batch that dated a standing mark again would
	// leave it (typedNodesRedatedMark).
	typedNodesOverdueBackfillRedates
)

// typedNodesRedatedMark is the mark a block backfill's batch that dates a standing mark again
// leaves on the document $1, run by the test right after the batch.
const typedNodesRedatedMark = `update document_block_versions set store_owed_at = now() where artifact_id = $1`

// census reads the store census of database (readTypedNodesCensus) with the fault the arm builds of
// it: each debt dated by another expression over the census's names of a document's debt
// (graphcensus.StoreCensusForTest's since), the debts of every document that owes its block index
// dated, or the debts the census names dropped.
func (f typedNodesOverdueFault) census(t *testing.T, database *store.Store) *graphcensus.StoreReport {
	t.Helper()
	var since string
	var documents []string
	switch f {
	case typedNodesOverdueFromLatestVersion:
		since = `coalesce(latest.created_at, a.created_at)`
	case typedNodesOverdueWithoutTheMark:
		since = `coalesce(first_owed.created_at, latest.created_at, a.created_at)`
	case typedNodesOverdueEveryOwedDocument:
		documents = typedNodesOwingDocuments(t, database)
	}
	report, _ := readTypedNodesCensus(t, database, since, documents)
	if f == typedNodesOverdueRuleRemoved {
		report.Overdue = nil
	}
	return report
}

// typedNodesOverdue is one of the overdue arm's four documents: its role in the case, its id, and,
// for one whose debt the census must name, the time that debt runs from as the test set it back
// and what that time is (from); for the one it must not name, a zero time.
type typedNodesOverdue struct {
	role, id, from string
	since          time.Time
}

// The transaction that accepts a version of more than the block-index bound (2,000, the deployed
// one) writes the node of each requirement, check and plan task the version holds, with its
// in_document, its part_of and its serves tuples, and the node of each block its placement climbs
// through, and no document_blocks or block_refs row; the transaction that accepts a later version
// of more than 2,000 blocks states the removal of those it no longer holds as the ordinary path
// states a removal; the reconciliation that indexes each version keeps every fact the write
// stated; and while it has not run the store census leaves the document's block differences out
// and counts them, and names a document whose debt is older than its bound as a difference
// (c-deferred-typed-nodes, Verification v56).
//
// Each arm starts this build against a database of its own, on the server LEGION_TEST_PG_DSN names
// (typedNodesServer), and stops every pass that indexes a document's blocks before its first write:
// it holds the block-index reconciliation's lease and the forms drain's, whose drain indexes an
// owed document too, and its settle delay of an hour keeps a settlement from writing a version of
// its own. The document's first version holds no typed block. Each write of a later version parks
// twice (writeTypedNodesVersion): once its statements have run (docs.PauseBeforeOwnRead), and, once
// released, after it has read the typed blocks of its version and the version before inside its
// own transaction and logged that read, before it commits (docs.PauseBeforeCommit). While it is
// parked the second time a read on a separate connection reads the same rows, so no commit of
// another transaction falls between the write's read and the separate one, and a transaction at
// read committed, which also sees what others committed, is told from the write's own rows by that
// separate read alone: a row's source_event names an event that a later transaction can name
// again. Once the write commits, the separate connection reads again, and its read must equal the
// write's own, row for row and column for column.
//
// The second version holds a callout that holds a bullet list whose item holds a second callout
// that holds the plan task, then the two requirements and the check at the document's top, then a
// bullet list long enough to bring the version to the arm's block count. Each typed block must have
// its node, live, under the supertag block, its one part_of at the block its placement gives it
// (refs.PlaceBlocks, over the blocks the server serves), its in_document and its serves tuples;
// each block the plan task's placement climbs through must have its node and its part_of up to the
// document's top; the store held none of those nodes before the write; and, above the bound, the
// document holds no document_blocks and no block_refs row. The census, read while the
// reconciliation is stopped, reads no difference, counts the document among those that owe their
// block index, leaves out more than none, as many as it reads with the rule of the owed documents
// off at the same snapshot, and names no document as owed past its bound
// (docs.BlockIndexOwedBound, twenty of the reconciliation's intervals). Then the passes start and
// index the document: every node the write stated keeps its graph_nodes row whole and every
// relation it stated keeps the value its newest tuple gives it, a tuple the reconciliation appends
// stating such a relation again only at the same value, and the census reads no difference, no
// owed document and nothing left out. The
// passes stop again; the requirement takes a constrained_by and the check becomes the prevented_by
// of a risk, through their routes, which type a block from its row alone; and a third version, of
// as many blocks, removes the first requirement and the check. At its commit each removed block's
// node is gone under the supertag it held, every relation out of it but its in_document and its
// part_of is retracted, its serves among them, and so is the prevented_by into the check; the
// blocks it keeps stand as they did; and above the bound the document's rows are as they were.
// The census and the reconciliation are then read again as after the version before.
//
// Debts past the bound are proved on four more documents, each of an issue of its own, in a
// database of their own that no other read of the case sees, with the reconciliation stopped
// (runTypedNodesOverdueArm). The first holds two deferred versions, the first's created_at set
// back past the bound before the second is written: the census names it as a difference, with its
// id and an owed age above the bound, measured from that first version. The second holds no
// markdown version, and its own created_at is set back past the bound: the census names no
// difference of it. The third holds a first version the reconciliation indexed, then the mark
// rebuild-refs leaves (refs.RebuildMarkStatement) set back past the bound, then a deferred version:
// the census names it, measured from the mark. The fourth holds an indexed first version and the
// same backdated mark; one of its block rows names no node again, and a tuple retracts that
// block's part_of, which the block backfill does not state again; one batch of the backfill
// (graphcensus.BlockBatchForTest) must name the row's node again, and the census must leave out a
// difference of the document and name it, measured from the mark the batch kept. The later write
// of the first and of the third runs with the document's live text ahead of its latest version,
// typed through its room by a tab that stays there (putTypedNodesLiveTextAhead), which the block
// index's pass leaves owed, so no pass and no write pays the debt before the census reads it.
//
// A version a write above the bound accepts states its typed blocks with no row, so the next
// version, indexed in its own request before any reconciliation, must read what the store states
// of the document and not the rows alone (runTypedNodesRestatedArm, on a database of its own):
// over a first version the reconciliation indexed, a deferred version removes one check, moves
// another check's serves to another requirement and adds a third check; then a version that holds
// the first version's checks again is written through the edit route, with the document's live
// text ahead of its latest version, or as a settlement of a tab's edit in its room. Each must leave
// the added check gone with its serves retracted, the removed check live with its serves asserted,
// and the moved serves back at the first requirement and gone from the second, and the census must
// then read no difference. And a decision a deferred version retypes to a requirement, which a
// third deferred version removes, all before any reconciliation, must be gone at that version's
// commit with its in_document and its part_of kept and every other relation out of it retracted,
// and the census must read no difference before and after the reconciliation
// (runTypedNodesRetypedArm).
// Edit-route arms add a decision holding a reading in a deferred version, then remove the
// decision with its reading or the reading alone before any reconciliation
// (runTypedNodesDroppedArm). Two more remove a decision with no tie rows, written by a session
// whose address the store cannot key: one in a blockquote, and one directly inside another
// decision at the document's top, which the deferred write gives no membership either, as it
// gives the decision inside it none. Each typed node starts live under its type's supertag,
// placed only through part_of, with no block row or in_document. Both indexing passes remain
// held, and the indexed-version history must not record the deferred version, so paying it first
// cannot conceal a missed rowless removal. A tab's live text also stays ahead through the edit.
// Each removed node must be gone under its stored supertag, its placement and any reading
// authored_by kept and the decision's ties retracted, and a decision that held the removed one
// must stay live; the census must read no difference, no owed document and nothing left out once
// the edit indexes its version.
//
// The controls: versions of exactly 2,000 blocks, which their writes index themselves, must pass
// the same assertions; with the authored pass left out of the first write the case must fail
// naming a missing node; with the pass left out and a second transaction committing the same nodes
// and tuples, once after the write's statements and before its own read and once after its commit,
// the case must fail by the separate read that finds them while the write is parked and by the
// write's own read that finds none of them; with the blocks the chain climbs through left out, it
// must fail naming the missing ancestor; with the third version's write keeping the removed blocks'
// nodes, naming the removed requirement; and with its pointer cleanup left out, naming the
// prevented_by that stays asserted. Each of those faults is a test hook of the write
// (docs.ArmDeferredWriteFault), so each control fails on the behaviour it removes. A tuple the test
// appends after the reconciliation that retracts a serves the write stated must fail the case
// naming that relation; a live block node the test writes that no version holds and that states no
// tuple must raise the census's count left out by exactly one while the document owes its block
// index, and fail the census after the reconciliation naming that node; and a census report whose
// counts left out the test zeroes must fail at that count. What the reconciliation does to the
// version's other blocks, an earlier build's reconciliation bounds (the twobuild case of
// twobuild_deferred_typed_nodes_test.go).
//
// The overdue documents' controls, each a census the test builds of the census itself
// (typedNodesOverdueFault.census): with the debts the census names dropped, the case must fail at
// the first overdue document; with each debt dated from the document's latest markdown version, at
// the census after the first document's later write; with the debt of every document that owes its
// block index dated, whether or not a difference of it was left out, at the second document, which
// holds no markdown version; with each debt dated from the version history alone, at the third; and
// with the fourth document's mark dated again right after the backfill's batch, at the fourth,
// whose mark is then younger than the bound.
func TestADeferredVersionWritesItsTypedNodesInItsOwnCommit(t *testing.T) {
	// Not parallel: typedNodesServer may set DISPATCH_TEST_DATABASE_URL for the whole process (t.Setenv).
	typedNodesServer(t)
	deferred := typedNodesBound + 1

	for _, fault := range []typedNodesFault{typedNodesTypeDropped, typedNodesRankDropped, typedNodesAncestorRankDropped, typedNodesWrongRank} {
		t.Run(fmt.Sprintf("control: canonical facts fault %d", fault), func(t *testing.T) {
			requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: fault}), "naming the noncanonical fact", func(finding string) bool {
				return strings.Contains(finding, "canonical node_type") || strings.Contains(finding, "canonical rank")
			})
		})
	}
	t.Run("a valid zero-typed deferred pass claims its version atomically", func(t *testing.T) {
		requireTypedNodesHold(t, runDeferredEmptyFactsArm(t, false))
	})
	t.Run("control: skipping a zero-typed pass cannot claim its version", func(t *testing.T) {
		requireTypedNodesFinding(t, runDeferredEmptyFactsArm(t, true), "naming the missing complete claim", func(finding string) bool {
			return strings.Contains(finding, "facts_version")
		})
	})
	t.Run("versions of 2,001 blocks write their typed nodes and their removal in their own commits", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred}))
	})
	t.Run("control: versions of exactly 2,000 blocks take the ordinary path and pass the same assertions", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesArm(t, typedNodesArm{blocks: typedNodesBound}))
	})
	t.Run("control: with the authored pass dropped the case names a missing node", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesPassDropped}),
			"naming a missing node", func(finding string) bool { return strings.Contains(finding, ": no node ") })
	})
	t.Run("control: a second transaction that commits the nodes before the write's own read fails the case", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesRowsBeforeHookRead}),
			"by the separate read while the write is paused", func(finding string) bool { return strings.HasPrefix(finding, typedNodesPaused) })
	})
	t.Run("control: a second transaction that writes the nodes after the write commits fails the case", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesRowsAfterCommit}),
			"by the write's own read finding none of its nodes", func(finding string) bool { return strings.HasPrefix(finding, typedNodesInside+": no node ") })
	})
	t.Run("control: with the ancestors dropped the case names the missing ancestor", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesAncestorsDropped}),
			"naming the missing ancestor", func(finding string) bool {
				return strings.Contains(finding, ": no node ") && strings.Contains(finding, "an ancestor of the plan task")
			})
	})
	t.Run("control: with the removed blocks kept the case names the removed requirement", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesRemovedKept}),
			"naming the removed requirement", func(finding string) bool {
				return strings.Contains(finding, "the removed block ") && strings.Contains(finding, "(the first requirement)")
			})
	})
	t.Run("control: with the pointer cleanup suppressed the case names the prevented_by that stays asserted", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesPointersKept}),
			"naming the prevented_by that stays asserted", func(finding string) bool {
				return strings.Contains(finding, ": the prevented_by tuple from ") && strings.Contains(finding, "stays asserted")
			})
	})
	t.Run("control: a serves the write stated, retracted after the reconciliation, fails the case naming the relation", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesServesRetracted}),
			"naming the retracted serves", func(finding string) bool {
				return strings.HasPrefix(finding, typedNodesReconciled+": the serves relation from "+refs.BlockNodeKind+"/") &&
					strings.Contains(finding, "#c-proves to "+refs.BlockNodeKind+"/") && strings.Contains(finding, "#r-first stands retracted")
			})
	})
	t.Run("control: a stray block node the census leaves out while the index is owed fails the census after the reconciliation, naming the node", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesStrayNode}),
			"at the census after the reconciliation, naming the node", func(finding string) bool {
				return strings.HasPrefix(finding, "the census "+typedNodesFirstIndexed+": kind block reads a difference at "+refs.BlockNodeKind+" ") &&
					strings.Contains(finding, "#"+typedNodesStray+":")
			})
	})
	t.Run("control: a census that leaves the owed differences out and counts none of them fails at that count", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesArm(t, typedNodesArm{blocks: deferred, fault: typedNodesUncounted}),
			"at the count left out", func(finding string) bool {
				return strings.HasPrefix(finding, "the census "+typedNodesFirstCommitted+" leaves out 0 differences, where ")
			})
	})
	t.Run("a version the edit route writes before any reconciliation, the live text ahead, corrects what a deferred version stated with no row", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesRestatedArm(t, typedNodesThroughEdit))
	})
	t.Run("a version a settlement writes before any reconciliation corrects what a deferred version stated with no row", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesRestatedArm(t, typedNodesThroughSettlement))
	})
	t.Run("a decision deferred versions retype to a requirement and then remove is gone, its in_document and part_of kept", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesRetypedArm(t))
	})
	t.Run("a decision the edit route removes before reconciliation, the live text ahead, is gone with a clean census", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesDroppedArm(t, typedNodesDroppedDecision, typedNodesDroppedAtTop))
	})
	t.Run("a reading the edit route removes before reconciliation, the live text ahead, is gone with a clean census", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesDroppedArm(t, typedNodesDroppedReading, typedNodesDroppedAtTop))
	})
	t.Run("a nested decision with no tie rows and its reading are gone after an edit before reconciliation, with a clean census", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesDroppedArm(t, typedNodesDroppedDecision, typedNodesDroppedInQuote))
	})
	t.Run("a decision with no tie rows directly inside another decision, and its reading, are gone after an edit before reconciliation, with a clean census", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesDroppedArm(t, typedNodesDroppedDecision, typedNodesDroppedInDecision))
	})
	t.Run("debts older than the bound are differences, on four documents of a database of their own", func(t *testing.T) {
		requireTypedNodesHold(t, runTypedNodesOverdueArm(t, typedNodesOverdueNoFault))
	})
	t.Run("control: with the overdue rule removed the case fails at the first overdue document", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesOverdueArm(t, typedNodesOverdueRuleRemoved),
			"at the first overdue document", typedNodesOverdueUnnamed(typedNodesOverdueFirstWritten, typedNodesOverdueFirst))
	})
	t.Run("control: a debt aged from the latest markdown version fails the census after the later write", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesOverdueArm(t, typedNodesOverdueFromLatestVersion),
			"at the census after the first document's later write", typedNodesOverdueUnnamed(typedNodesOverdueFirstWritten, typedNodesOverdueFirst))
	})
	t.Run("control: naming every owed document past the bound fails on the document that holds no markdown version", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesOverdueArm(t, typedNodesOverdueEveryOwedDocument),
			"at the second overdue document", func(finding string) bool {
				return strings.HasPrefix(finding, "the census "+typedNodesOverdueSecondWritten+" names "+typedNodesOverdueSecond+" ")
			})
	})
	t.Run("control: a debt aged from the version history alone fails on the third overdue document", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesOverdueArm(t, typedNodesOverdueWithoutTheMark),
			"at the third overdue document", typedNodesOverdueUnnamed(typedNodesOverdueThirdWritten, typedNodesOverdueThird))
	})
	t.Run("control: a backfill that dates a standing mark again fails on the fourth overdue document", func(t *testing.T) {
		requireTypedNodesFinding(t, runTypedNodesOverdueArm(t, typedNodesOverdueBackfillRedates),
			"at the fourth overdue document", typedNodesOverdueUnnamed(typedNodesOverdueFourthWritten, typedNodesOverdueFourth))
	})
}

// typedNodesServer names the Postgres server the arms' databases are made on: the one
// LEGION_TEST_PG_DSN names, which c-deferred-typed-nodes is run against, given to storetest as the
// server it reads (storetest.DatabaseURLEnv), or that server where only it is set. With neither set
// the test fails naming both, since a skipped run is no evidence.
func typedNodesServer(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) != "" {
		return
	}
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatalf("neither %s nor LEGION_TEST_PG_DSN names a Postgres server, and every arm starts Dispatch on a database of its own there", storetest.DatabaseURLEnv)
	}
	t.Setenv(storetest.DatabaseURLEnv, dsn)
}

// startTypedNodesArm starts an arm's own server on a database of its own, holds off every pass
// that indexes a document's blocks (holdTypedNodesPasses), and creates the issue the arm's
// document hangs on. It answers the database, the process, the call that lets the passes run
// again, and the issue's key.
func startTypedNodesArm(t *testing.T) (*store.Store, *dispatchProcess, func(), string) {
	t.Helper()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{SettleDelay: time.Hour})
	process.waitHealthy(t)
	restart := holdTypedNodesPasses(t, database, process)
	process.createProject(t, typedNodesProject, "Deferred typed nodes")
	issue, _ := process.createIssueIn(t, typedNodesProject, "A deferred version's typed nodes", "The issue whose document holds the typed blocks.\n")
	return database, process, restart, issue
}

// runTypedNodesArm runs one arm of the case (TestADeferredVersionWritesItsTypedNodesInItsOwnCommit)
// and answers what it found. A step the arm cannot take, or a premise of the case that does not
// hold - a node that stands before the write, a write that did not park, a version that did not
// take the path its block count gives it, a pointer the routes did not seed - fails the test at
// once, so a control that broke its setup is never read as the case failing.
func runTypedNodesArm(t *testing.T, arm typedNodesArm) typedNodesOutcome {
	t.Helper()
	database, process, restart, issue := startTypedNodesArm(t)
	deferred := arm.blocks > typedNodesBound
	document, opened := uploadTypedNodesDocument(t, process, issue, typedNodesFilled(t, typedNodesFirstHead, arm.blocks))
	document.issue = issue
	requireTypedNodesPath(t, process, database, document.id, opened, arm.blocks)
	if deferred {
		putTypedNodesLiveTextAhead(t, process, database, document)
	}
	fault, second := arm.fault.hook()
	last := arm.fault.last()
	var outcome typedNodesOutcome
	defer logTypedNodesRecord(t, &outcome)

	// The first version that holds the typed blocks: nothing of them or of their chain stands
	// before its write.
	typedKeys := typedNodesKeys(document, typedNodesBlocks)
	if before := readTypedNodeRows(t, database, document, typedKeys, "before the first write"); before.Count() != 0 {
		t.Fatalf("before the first write a read finds %d rows of the version's typed blocks, which only the write may state: %+v", before.Count(), before)
	}
	held := typedNodesBlockNodes(t, database, document.ref)
	firstFault := fault
	if second {
		firstFault = ""
	}
	first := writeTypedNodesVersion(t, process, database, document, typedNodesVersion(t, issue, document, arm.blocks, false, ""), firstFault, arm)
	for _, key := range first.hook.Read {
		if held[key.ID] {
			t.Fatalf("the store held %s before the first write, which the write's read names as a block of the version it wrote", key.ID)
		}
	}
	requireTypedNodesRead(t, first, typedNodesBlocks, document, true)
	outcome.findings = append(outcome.findings, typedNodesWriteFindings(t, first, typedNodesBlocks, document)...)
	requireTypedNodesPath(t, process, database, document.id, first.number, arm.blocks)
	if deferred {
		if rows := readTypedNodesDocumentRows(t, database, document.id); rows.blockRows != 0 || rows.linkRows != 0 {
			outcome.findings = append(outcome.findings, fmt.Sprintf("%s the document holds %d document_blocks and %d block_refs rows, where its deferred writes write none and no pass has indexed it",
				typedNodesCommitted, rows.blockRows, rows.linkRows))
		}
	}
	outcome.writes = append(outcome.writes, first)
	if last == typedNodesFirstWrite {
		return outcome
	}

	// The census while the reconciliation is stopped after the first version's commit.
	census, ruleOff := readTypedNodesCensus(t, database, "", nil)
	if arm.fault == typedNodesUncounted {
		uncountTypedNodesCensus(census)
	}
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesFirstCommitted, deferred, census, ruleOff)...)
	if last == typedNodesFirstCensus {
		return outcome
	}
	if arm.fault == typedNodesStrayNode {
		stray := writeTypedNodesStray(t, database, document)
		counted, _ := readTypedNodesCensus(t, database, "", nil)
		if counted.Differences() != 0 || counted.LeftOut() != census.LeftOut()+1 {
			t.Errorf("once the stray node %s is written the census reads %d differences and leaves out %d, want none and exactly one more than the %d it left out before it: "+
				"while the document owes its block index the census leaves that node out and counts it", stray.ID, counted.Differences(), counted.LeftOut(), census.LeftOut())
		}
	}

	// The reconciliation indexes the first version and keeps every fact its write stated.
	restart()
	awaitTypedNodesIndexed(t, database, document.id, first.number)
	if arm.fault == typedNodesServesRetracted {
		check, requirement := typedNodesBlockKey(document, "c-proves"), typedNodesBlockKey(document, "r-first")
		retractTypedNodesRelation(t, database, typedNodesRelation{
			fromKind: check.Kind, fromID: check.ID, kind: typedNodesServes, toKind: requirement.Kind, toID: requirement.ID,
		})
	}
	reconciled := readTypedNodeRows(t, database, document, first.hook.Read, "once the reconciliation indexed the first version")
	findings, repeats := typedNodesStatedFindings(t, typedNodesReconciled, statedByTypedNodesWrite(t, docs.StoreRowsForTest{}, first.committed), first.committed, reconciled)
	outcome.findings = append(outcome.findings, completeFactsFindings(typedNodesReconciled, reconciled, first.number)...)
	outcome.findings = append(outcome.findings, canonicalTypedFactsFindings(t, typedNodesReconciled, reconciled, first.placement, document, typedNodesBlocks)...)
	outcome.findings = append(outcome.findings, findings...)
	outcome.repeats = append(outcome.repeats, typedNodesRepeats{version: first.number, tuples: repeats})
	census, ruleOff = readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesFirstIndexed, false, census, ruleOff)...)
	if last == typedNodesFirstReconciliation {
		return outcome
	}

	// The passes stop again, and the pointers at the first requirement and the check go through
	// their routes, which type a block from its document_blocks row alone: the reconciliation has
	// just written those rows.
	restart = holdTypedNodesPasses(t, database, process)
	pointers := seedTypedNodesPointers(t, process, issue, document)
	before := readTypedNodeRows(t, database, document, first.hook.Read, "before the second write")
	requireTypedNodesSeeded(t, before, document, pointers.risk)
	rowsBefore := readTypedNodesDocumentRows(t, database, document.id)

	// The next version removes the first requirement and the check, and keeps the rest.
	secondFault := docs.DeferredWriteFault("")
	if second {
		secondFault = fault
	}
	removal := writeTypedNodesVersion(t, process, database, document, typedNodesVersion(t, issue, document, arm.blocks, true, ""), secondFault, arm)
	if !typedNodesSameKeys(removal.hook.Read, first.hook.Read) {
		t.Fatalf("the second write read the rows of %v, want the blocks the first write read, %v: the version kept the chain's blocks and their ids",
			removal.hook.Read, first.hook.Read)
	}
	requireTypedNodesRead(t, removal, typedNodesKept(), document, false)
	outcome.findings = append(outcome.findings, typedNodesSameRows("the read before the second write", before, typedNodesPaused, removal.paused)...)
	outcome.findings = append(outcome.findings, typedNodesSameRows(typedNodesInside, removal.hook, typedNodesCommitted, removal.committed)...)
	for _, read := range []struct {
		where string
		rows  docs.StoreRowsForTest
	}{{typedNodesInside, removal.hook}, {typedNodesCommitted, removal.committed}} {
		outcome.findings = append(outcome.findings, typedNodesHoldFindings(t, read.where, read.rows, removal.placement, document, typedNodesKept())...)
		outcome.findings = append(outcome.findings, typedNodesRemovalFindings(t, read.where, before, read.rows, document)...)
		outcome.findings = append(outcome.findings, typedNodesKeptFindings(t, read.where, before, read.rows, document)...)
	}
	requireTypedNodesPath(t, process, database, document.id, removal.number, arm.blocks)
	if deferred {
		if rows := readTypedNodesDocumentRows(t, database, document.id); rows != rowsBefore {
			outcome.findings = append(outcome.findings, fmt.Sprintf("%s the document holds the document_blocks and block_refs rows %+v, where before the second write it held %+v: a deferred write writes none",
				typedNodesCommitted, rows, rowsBefore))
		}
	}
	outcome.writes = append(outcome.writes, removal)
	if last == typedNodesSecondWrite {
		return outcome
	}

	census, ruleOff = readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesSecondCommitted, deferred, census, ruleOff)...)

	// The passes, let run again, index the document and keep every fact the removal stated.
	restart()
	awaitTypedNodesIndexed(t, database, document.id, removal.number)
	reconciled = readTypedNodeRows(t, database, document, removal.hook.Read, "once the reconciliation indexed the second version")
	findings, repeats = typedNodesStatedFindings(t, typedNodesReconciled, statedByTypedNodesWrite(t, before, removal.committed), removal.committed, reconciled)
	outcome.findings = append(outcome.findings, completeFactsFindings(typedNodesReconciled, reconciled, removal.number)...)
	outcome.findings = append(outcome.findings, canonicalTypedFactsFindings(t, typedNodesReconciled, reconciled, removal.placement, document, typedNodesKept())...)
	outcome.findings = append(outcome.findings, findings...)
	outcome.repeats = append(outcome.repeats, typedNodesRepeats{version: removal.number, tuples: repeats})
	census, ruleOff = readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesSecondIndexed, false, census, ruleOff)...)
	return outcome
}

// typedNodesWriteFindings is every way the first write of the typed blocks falls short of the
// case: a separate read that found rows of them while the write was paused, a read after the
// commit that differs from the write's own, and each way either of those two reads falls short of
// what the case holds each of blocks to (typedNodesHoldFindings).
func typedNodesWriteFindings(t *testing.T, write typedNodesWrite, blocks []typedNodesBlock, document typedNodesDocument) []string {
	t.Helper()
	var findings []string
	if count := write.paused.Count(); count != 0 {
		findings = append(findings, fmt.Sprintf("%s found %d rows of the version's typed blocks, so they are not the write's own uncommitted rows: %s",
			typedNodesPaused, count, typedNodesJSON(write.paused)))
	}
	findings = append(findings, typedNodesSameRows(typedNodesInside, write.hook, typedNodesCommitted, write.committed)...)
	for _, read := range []struct {
		where string
		rows  docs.StoreRowsForTest
	}{{typedNodesInside, write.hook}, {typedNodesCommitted, write.committed}} {
		findings = append(findings, typedNodesHoldFindings(t, read.where, read.rows, write.placement, document, blocks)...)
		findings = append(findings, completeFactsFindings(read.where, read.rows, write.number)...)
	}
	if write.paused.FactsVersion != nil && *write.paused.FactsVersion == write.number {
		findings = append(findings, fmt.Sprintf("%s: facts_version already names the uncommitted version %d", typedNodesPaused, write.number))
	}
	return findings
}

// readTypedNodesCensus reads the store census of database at the deployed bound
// (graphcensus.StoreCensusForTest, docs.BlockIndexOwedBound), each block-index debt dated by since
// and of documents where they are given, and answers its report and how many differences the same
// census reads of its kinds at the same snapshot with the rule of the owed documents off.
func readTypedNodesCensus(t *testing.T, database *store.Store, since string, documents []string) (*graphcensus.StoreReport, int64) {
	t.Helper()
	report, ruleOff, err := graphcensus.StoreCensusForTest(context.Background(), databaseURLOf(t, database), docs.ReturnDeclined, docs.BlockIndexOwedBound, since, documents)
	if err != nil {
		t.Fatalf("read the store census: %v", err)
	}
	return report, typedNodesKindDifferences(ruleOff)
}

// uncountTypedNodesCensus makes report the report of a census that leaves the differences of a
// document that owes its block index out and counts none of them: each kind's count left out
// zeroed (graphcensus.KindReport.LeftOut).
func uncountTypedNodesCensus(report *graphcensus.StoreReport) {
	for index := range report.Kinds {
		report.Kinds[index].LeftOut = 0
	}
}

// typedNodesKindDifferences is how many differences kinds read, over every kind and both
// directions: the census's differences but the debts it names past its bound
// (graphcensus.StoreReport.Overdue).
func typedNodesKindDifferences(kinds []graphcensus.KindReport) int64 {
	var found int64
	for _, kind := range kinds {
		found += kind.RowDifferences + kind.NodeDifferences
	}
	return found
}

// typedNodesCensusFindings is every way report, the census read at stage, falls short of the case,
// ruleOff being the differences the same census read of its kinds at the same snapshot with the
// rule of the owed documents off. Each difference it reports is one, and so
// is each document it names as owed past the bound: no debt of this case's database is that old.
// Where owed, the document still owes its block index there, and the census counts it among the
// documents that owe theirs (typedNodesOwingDocuments, read beside it while no pass runs) and
// leaves out more than none, exactly as many as the rule turned off adds; otherwise it counts no
// owed document and leaves out nothing.
func typedNodesCensusFindings(t *testing.T, database *store.Store, document typedNodesDocument, stage string, owed bool, report *graphcensus.StoreReport, ruleOff int64) []string {
	t.Helper()
	where := "the census " + stage
	var findings []string
	for _, kind := range report.Kinds {
		for _, difference := range slices.Concat(kind.ReportedRows, kind.ReportedNodes) {
			findings = append(findings, fmt.Sprintf("%s: kind %s reads a difference at %s: %s", where, kind.Kind, difference.At, difference.Cause))
		}
	}
	for _, debt := range report.Overdue {
		findings = append(findings, fmt.Sprintf("%s names the document %s as owed past the bound of %s: its debt runs from %s, %s before the census",
			where, debt.Document, report.OwedBound, debt.Since.UTC().Format(time.RFC3339Nano), debt.Age))
	}
	if differences := report.Differences(); differences != 0 {
		findings = append(findings, fmt.Sprintf("%s reads %d differences, want none", where, differences))
	}
	owing := typedNodesOwingDocuments(t, database)
	left := report.LeftOut()
	if !owed {
		if report.OwedDocuments != 0 || left != 0 {
			findings = append(findings, fmt.Sprintf("%s counts %d documents that owe their block index and leaves out %d differences, want none of either (owing: %v)",
				where, report.OwedDocuments, left, owing))
		}
		return findings
	}
	if !slices.Contains(owing, document.id) || report.OwedDocuments != int64(len(owing)) {
		findings = append(findings, fmt.Sprintf("%s counts %d documents that owe their block index, where %v owe it, want the document %s among them",
			where, report.OwedDocuments, owing, document.id))
	}
	if added := ruleOff - typedNodesKindDifferences(report.Kinds); left <= 0 || left != added {
		findings = append(findings, fmt.Sprintf("%s leaves out %d differences, where the same census with the rule of the owed documents off reads %d more than it does: want above zero, and as many",
			where, left, added))
	}
	return findings
}

// typedNodesOwingDocuments is each document of database that owes its block index
// (document_block_versions.version null), by id, in id order.
func typedNodesOwingDocuments(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select artifact_id::text from document_block_versions where version is null order by artifact_id`)
	if err != nil {
		t.Fatalf("read the documents that owe their block index: %v", err)
	}
	defer rows.Close()
	var owing []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the documents that owe their block index: %v", err)
		}
		owing = append(owing, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents that owe their block index: %v", err)
	}
	return owing
}

// typedNodesOverdueBack is how far the overdue arm sets back each time it dates a debt by: past the
// bound by as much again, so a debt it dates is past the bound however the arm's own steps are
// timed, while a debt dated by a write of the arm itself is within the bound for as long as the
// arm runs in less than it.
const typedNodesOverdueBack = 2 * docs.BlockIndexOwedBound

// runTypedNodesOverdueArm runs the case's overdue documents under fault and answers what it found
// (typedNodesOutcome's findings). It starts this build on a database of its own, so no other read
// of the case sees these documents, with every pass that indexes a document's blocks held
// (startTypedNodesArm), and writes the four documents, each on an issue of its own, reading the
// census of that database with the arm's fault built of it (typedNodesOverdueFault.census) once
// each is written:
//
//   - The third and the fourth first: each takes a deferred version of the fixture, which the
//     reconciliation, let run, indexes; the passes stop again; every document of the database is
//     marked owed as rebuild-refs marks it (refs.RebuildMarkStatement), and the two documents'
//     marks are set back by typedNodesOverdueBack. The third's live text is then put ahead of its
//     latest version (putTypedNodesLiveTextAhead), and it takes a deferred version that removes the
//     first requirement and the check, whose rows the census leaves out. The fourth's second
//     requirement's row names no node again and a tuple retracts that block's part_of, which the
//     backfill does not state again; one batch of the block backfill (graphcensus.BlockBatchForTest)
//     must name the row's node again, and the census must leave out a difference of the document.
//   - The first next: a deferred version of the fixture, its created_at set back by
//     typedNodesOverdueBack, then, with its live text put ahead of that version, a deferred version
//     that removes the first requirement and the check.
//   - The second last, in the test's own Postgres: a document that holds no markdown version, its
//     own created_at set back by typedNodesOverdueBack, owed its block index by a null version
//     alone, as every document was owed one before this build's mark (migration 0121).
//
// The later write of the first and the third runs with the document's live text ahead of its
// latest version, so that no pass of the block index pays the debt it owes, and neither does a
// write that pays an earlier version's debt before it writes its own through the same pass: that
// pass leaves a document whose live text is ahead owed (docs' indexOwedDocument). The debt stays
// unpaid through the write, whichever way the write treats an earlier version's debt.
//
// The order is the marks': rebuild-refs's mark goes on every document, and the reconciliation that
// indexes the third and the fourth would pay the first's debt, so those two come first, and the
// second, whose debt no mark may date, once every mark is made. A step the arm cannot take fails
// the test at once.
func runTypedNodesOverdueArm(t *testing.T, fault typedNodesOverdueFault) typedNodesOutcome {
	t.Helper()
	ctx := context.Background()
	database, process, restart, _ := startTypedNodesArm(t)
	var outcome typedNodesOutcome
	var written []typedNodesOverdue
	census := func(stage string) *graphcensus.StoreReport {
		t.Helper()
		report := fault.census(t, database)
		for _, debt := range report.Overdue {
			t.Logf("the census %s names the document %s as owed past the bound of %s: its debt runs from %s, %s before the census",
				stage, debt.Document, report.OwedBound, debt.Since.UTC().Format(time.RFC3339Nano), debt.Age)
		}
		outcome.findings = append(outcome.findings, typedNodesOverdueFindings(stage, report, written)...)
		return report
	}

	// The third and the fourth: a first version the reconciliation indexes, then the mark
	// rebuild-refs leaves, set back past the bound.
	third, _ := writeTypedNodesOverdueVersion(t, process, database, newTypedNodesOverdueDocument(t, process, typedNodesOverdueThird), false)
	fourth, _ := writeTypedNodesOverdueVersion(t, process, database, newTypedNodesOverdueDocument(t, process, typedNodesOverdueFourth), false)
	restart()
	awaitTypedNodesIndexed(t, database, third.id, 1)
	awaitTypedNodesIndexed(t, database, fourth.id, 1)
	holdTypedNodesPasses(t, database, process)
	if _, err := database.Pool.Exec(ctx, refs.RebuildMarkStatement, refs.BlockIndexMarkingRule); err != nil {
		t.Fatalf("mark every document owed its block index as rebuild-refs marks it: %v", err)
	}
	const setBackMark = `
		update document_block_versions set store_owed_at = store_owed_at - make_interval(secs => $2)
		where artifact_id = $1::uuid and version is null and store_owed_at is not null
		returning store_owed_at`
	thirdMark := setBackTypedNodesTime(t, database, "the mark of "+typedNodesOverdueThird, setBackMark, third.id, typedNodesOverdueBack.Seconds())
	fourthMark := setBackTypedNodesTime(t, database, "the mark of "+typedNodesOverdueFourth, setBackMark, fourth.id, typedNodesOverdueBack.Seconds())

	putTypedNodesLiveTextAhead(t, process, database, third)
	writeTypedNodesOverdueVersion(t, process, database, third, true)
	written = append(written, typedNodesOverdue{role: typedNodesOverdueThird, id: third.id, from: "the mark rebuild-refs left, set back", since: thirdMark})
	census(typedNodesOverdueThirdWritten)

	requirement := typedNodesBlockKey(fourth, "r-second")
	cleared, err := database.Pool.Exec(ctx, `
		update document_blocks set node_kind = null, node_address = null
		where artifact_id = $1::uuid and block_id = $2 and node_address = $3
	`, fourth.id, "r-second", requirement.ID)
	if err != nil || cleared.RowsAffected() != 1 {
		t.Fatalf("leave the row of %s of %s naming no node: %v (%d rows)", requirement.ID, typedNodesOverdueFourth, err, cleared.RowsAffected())
	}
	placed := decodeTypedNodesRead(t, readTypedNodeRows(t, database, fourth, []docs.StoreNodeKey{requirement}, "before the backfill's batch")).out(requirement, graphstore.TuplePartOf)
	if len(placed) != 1 {
		t.Fatalf("%s of %s states the part_of %+v, want the one its index stated", requirement.ID, typedNodesOverdueFourth, placed)
	}
	retractTypedNodesRelation(t, database, relationOf(placed[0]))
	named, err := graphcensus.BlockBatchForTest(ctx, database, refs.BlockIndexMarkingRule)
	if err != nil {
		t.Fatalf("run one batch of the block backfill: %v", err)
	}
	if fault == typedNodesOverdueBackfillRedates {
		if _, err := database.Pool.Exec(ctx, typedNodesRedatedMark, fourth.id); err != nil {
			t.Fatalf("date the mark of %s again after the backfill's batch: %v", typedNodesOverdueFourth, err)
		}
	}
	var rowKind, rowAddress *string
	if err := database.Pool.QueryRow(ctx, `select node_kind, node_address from document_blocks where artifact_id = $1::uuid and block_id = $2`,
		fourth.id, "r-second").Scan(&rowKind, &rowAddress); err != nil {
		t.Fatalf("read the row of %s of %s: %v", requirement.ID, typedNodesOverdueFourth, err)
	}
	if !slices.Contains(named, requirement.ID) || rowKind == nil || *rowKind != requirement.Kind || rowAddress == nil || *rowAddress != requirement.ID {
		outcome.findings = append(outcome.findings, fmt.Sprintf("the backfill's batch named the nodes %v on their rows, and the row of %s of %s names %s/%s: want the batch to name its node %s/%s again",
			named, requirement.ID, typedNodesOverdueFourth, typedNodesText(rowKind), typedNodesText(rowAddress), requirement.Kind, requirement.ID))
	}
	written = append(written, typedNodesOverdue{role: typedNodesOverdueFourth, id: fourth.id, from: "the mark rebuild-refs left, set back, which the batch kept", since: fourthMark})
	if report := census(typedNodesOverdueFourthWritten); !slices.Contains(report.LeftOutDocuments, fourth.id) {
		outcome.findings = append(outcome.findings, fmt.Sprintf("the census %s leaves out no difference of %s %s, where its index owes the part_of of %s the backfill does not state again; it leaves out differences of %v",
			typedNodesOverdueFourthWritten, typedNodesOverdueFourth, fourth.id, requirement.ID, report.LeftOutDocuments))
	}

	// The first: a deferred version set back past the bound, then a later one.
	first, version := writeTypedNodesOverdueVersion(t, process, database, newTypedNodesOverdueDocument(t, process, typedNodesOverdueFirst), false)
	firstVersion := setBackTypedNodesTime(t, database, "the first version of "+typedNodesOverdueFirst, `
		update artifact_versions set created_at = created_at - make_interval(secs => $2)
		where artifact_id = $1::uuid and number = $3
		returning created_at`, first.id, typedNodesOverdueBack.Seconds(), version)
	putTypedNodesLiveTextAhead(t, process, database, first)
	writeTypedNodesOverdueVersion(t, process, database, first, true)
	written = append(written, typedNodesOverdue{role: typedNodesOverdueFirst, id: first.id, from: "its first version it owes, set back", since: firstVersion})
	census(typedNodesOverdueFirstWritten)

	// The second: no markdown version, its own created_at set back past the bound.
	issue := newTypedNodesOverdueDocument(t, process, typedNodesOverdueSecond).issue
	var second string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, 'no-version', 'no-version.md', 'doc', false, $3::jsonb, now() - make_interval(secs => $4))
		returning id::text
	`, issue, typedNodesProject, fmt.Sprintf(`{"kind":"user","id":%q}`, dispatchTestLogin), typedNodesOverdueBack.Seconds()).Scan(&second); err != nil {
		t.Fatalf("create %s, which holds no markdown version: %v", typedNodesOverdueSecond, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into document_block_versions (artifact_id) values ($1::uuid)`, second); err != nil {
		t.Fatalf("owe %s its block index by a null version: %v", typedNodesOverdueSecond, err)
	}
	written = append(written, typedNodesOverdue{role: typedNodesOverdueSecond, id: second})
	census(typedNodesOverdueSecondWritten)
	return outcome
}

// newTypedNodesOverdueDocument creates an issue of its own for the overdue document role and
// answers the document the arm writes on it, before it exists: its issue, and the slug an upload of
// typedNodesName on that issue takes (model.ArtifactSlug), which its versions' pointers name.
func newTypedNodesOverdueDocument(t *testing.T, process *dispatchProcess, role string) typedNodesDocument {
	t.Helper()
	issue, _ := process.createIssueIn(t, typedNodesProject, "The debt of "+role, "The issue whose document is "+role+".\n")
	return typedNodesDocument{issue: issue, slug: model.ArtifactSlug(typedNodesName)}
}

// writeTypedNodesOverdueVersion uploads a version of the fixture above the bound to document
// (typedNodesVersion), creating it where it does not exist yet, the removal's where removal, and
// fails the test unless the upload named the document its pointers name and the version was
// deferred. It answers the document and the version.
func writeTypedNodesOverdueVersion(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument, removal bool) (typedNodesDocument, int) {
	t.Helper()
	blocks := typedNodesBound + 1
	uploaded, version := uploadTypedNodesDocument(t, process, document.issue, typedNodesVersion(t, document.issue, document, blocks, removal, ""))
	if uploaded.slug != document.slug {
		t.Fatalf("the upload named its document %s, where its version's pointers name %s", uploaded.slug, document.slug)
	}
	uploaded.issue = document.issue
	requireTypedNodesPath(t, process, database, uploaded.id, version, blocks)
	return uploaded, version
}

// putTypedNodesLiveTextAhead puts document's live text ahead of its latest version through its room.
// A signed-in tab (dispatchProcess.openEditor) types typedNodesLiveParagraph at the end of an
// existing paragraph's YXmlText, without changing the block count or placement.
// It waits until GET /api/v1/artifacts/{id}/text answers markdown that contains the marker
// and is unsettled, and the document's settlement is pending (doc_settlements_pending).
// The block index reads these conditions to leave a document owed while its live text is ahead
// (docs' indexOwedDocument: a pending settlement, and live text other than its latest version's).
// The tab stays in the room until the test ends, since the last tab to leave settles it at once
// (docs' settleLastPeer). The server's one-hour settle delay (startTypedNodesArm) prevents any
// other settlement from writing the live text as a version meanwhile.
func putTypedNodesLiveTextAhead(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument) {
	t.Helper()
	editor := process.openEditor(t, document.id, process.documentText(t, document.id))
	if err := typeAtEnd(editor, typedNodesLiveParagraph); err != nil {
		t.Fatalf("type live marker into an existing paragraph of %s in its room: %v", document.id, err)
	}
	testwait.Until(t, fmt.Sprintf("the live text of %s to stand ahead of its latest version", document.id), func() (withOutput[string], bool) {
		var text struct {
			Markdown  string `json:"markdown"`
			Unsettled bool   `json:"unsettled"`
		}
		answer := process.call(t, http.MethodGet, "/api/v1/artifacts/"+document.id+"/text", "", http.StatusOK)
		if err := json.Unmarshal(answer, &text); err != nil {
			t.Fatalf("decode the text of %s: %v: %s", document.id, err, answer)
		}
		typed, pending := strings.Contains(text.Markdown, typedNodesLiveParagraph), settlementOwed(t, database, document.id)
		return readWith(fmt.Sprintf("unsettled %t, the typed marker held %t, a settlement pending %t", text.Unsettled, typed, pending), process.Output),
			text.Unsettled && typed && pending
	})
}

// setBackTypedNodesTime runs update, a statement of the test's own Postgres that sets a time of a
// document back and returns the time it then holds, with args, and answers that time. what names
// the time for a failure.
func setBackTypedNodesTime(t *testing.T, database *store.Store, what, update string, args ...any) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(context.Background(), update, args...).Scan(&at); err != nil {
		t.Fatalf("set back %s: %v", what, err)
	}
	return at
}

// typedNodesOverdueFindings is every way report, the census of the overdue documents' database
// read at stage, falls short of the case for each document written so far: one whose debt it must
// name is a difference, named with its id, its debt running from the time the test set back and its
// owed age above the bound; the one that holds no markdown version is named nowhere.
func typedNodesOverdueFindings(stage string, report *graphcensus.StoreReport, written []typedNodesOverdue) []string {
	where := "the census " + stage
	named := map[string]graphcensus.OwedDebt{}
	for _, debt := range report.Overdue {
		named[debt.Document] = debt
	}
	var findings []string
	for _, document := range written {
		debt, held := named[document.id]
		switch {
		case document.since.IsZero():
			if held {
				findings = append(findings, fmt.Sprintf("%s names %s %s as owed past the bound of %s, its debt running from %s, %s before the census, where it holds no markdown version and the census leaves out nothing of it",
					where, document.role, document.id, report.OwedBound, debt.Since.UTC().Format(time.RFC3339Nano), debt.Age))
			}
		case !held:
			findings = append(findings, fmt.Sprintf("%s names no debt of %s %s past the bound of %s, where its debt runs from %s, %s, set back by %s",
				where, document.role, document.id, report.OwedBound, document.from, document.since.UTC().Format(time.RFC3339Nano), typedNodesOverdueBack))
		case !debt.Since.Equal(document.since) || debt.Age <= report.OwedBound:
			findings = append(findings, fmt.Sprintf("%s names %s %s owed since %s, %s before the census, where its debt runs from %s, %s, past the bound of %s",
				where, document.role, document.id, debt.Since.UTC().Format(time.RFC3339Nano), debt.Age, document.from, document.since.UTC().Format(time.RFC3339Nano), report.OwedBound))
		}
	}
	return findings
}

// typedNodesOverdueUnnamed matches the finding that the census read at stage names no debt of the
// overdue document role (typedNodesOverdueFindings).
func typedNodesOverdueUnnamed(stage, role string) func(string) bool {
	prefix := "the census " + stage + " names no debt of " + role + " "
	return func(finding string) bool { return strings.HasPrefix(finding, prefix) }
}

// typedNodesText is a nullable text column's value as a finding reads it, "null" for none.
func typedNodesText(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}

// typedNodesRelation is one relation of the store: a tuple's far ends and kind. Its value is the
// asserted of its newest tuple; a tuple's sequence, time, writer and source_event are no part of
// it.
type typedNodesRelation struct{ fromKind, fromID, kind, toKind, toID string }

// relationOf is the relation tuple is a tuple of.
func relationOf(tuple typedTupleRow) typedNodesRelation {
	return typedNodesRelation{fromKind: tuple.FromKind, fromID: tuple.FromID, kind: tuple.Kind, toKind: tuple.ToKind, toID: tuple.ToID}
}

// String is the relation as a finding names it.
func (r typedNodesRelation) String() string {
	return fmt.Sprintf("the %s relation from %s/%s to %s/%s", r.kind, r.fromKind, r.fromID, r.toKind, r.toID)
}

// assertedText is a relation's value as a finding reads it.
func assertedText(asserted bool) string {
	if asserted {
		return "asserted"
	}
	return "retracted"
}

// typedNodesCurrent is the newest tuple of each relation rows holds, values among them.
func typedNodesCurrent(t *testing.T, rows docs.StoreRowsForTest) map[typedNodesRelation]typedTupleRow {
	t.Helper()
	newest := map[typedNodesRelation]typedTupleRow{}
	for _, tuple := range decodeTypedNodesRead(t, rows).tuples {
		relation := relationOf(tuple)
		if held, seen := newest[relation]; !seen || tuple.Seq > held.Seq {
			newest[relation] = tuple
		}
	}
	return newest
}

// typedNodesStated is what one write stated, the facts the case holds the reconciliation after it
// to: each node whose graph_nodes row the write wrote, by its key, with the row whole, and each
// relation it appended a tuple of, with the value the read after its commit gives it, each in the
// order that read holds it.
type typedNodesStated struct {
	nodes     map[docs.StoreNodeKey]json.RawMessage
	nodeOrder []docs.StoreNodeKey
	relations map[typedNodesRelation]bool
	order     []typedNodesRelation
}

// statedByTypedNodesWrite is what a write stated (typedNodesStated), read off before, the read of
// the same nodes before the write - the zero read where the store held none of them - and
// committed, the read after its commit: each node row committed holds that before does not hold as
// it was, and each relation of a tuple committed holds that before does not.
func statedByTypedNodesWrite(t *testing.T, before, committed docs.StoreRowsForTest) typedNodesStated {
	t.Helper()
	stated := typedNodesStated{nodes: map[docs.StoreNodeKey]json.RawMessage{}, relations: map[typedNodesRelation]bool{}}
	was := map[string]bool{}
	for _, row := range before.Nodes {
		was[string(row)] = true
	}
	for _, row := range committed.Nodes {
		if was[string(row)] {
			continue
		}
		node := decodeTypedNodeRow(t, row)
		key := docs.StoreNodeKey{Kind: node.Kind, ID: node.ID}
		stated.nodes[key] = row
		stated.nodeOrder = append(stated.nodeOrder, key)
	}
	seen := map[int64]bool{}
	for _, tuple := range decodeTypedNodesRead(t, before).tuples {
		seen[tuple.Seq] = true
	}
	current := typedNodesCurrent(t, committed)
	for _, tuple := range decodeTypedNodesRead(t, committed).tuples {
		relation := relationOf(tuple)
		if _, held := stated.relations[relation]; seen[tuple.Seq] || held {
			continue
		}
		stated.relations[relation] = current[relation].Asserted
		stated.order = append(stated.order, relation)
	}
	return stated
}

// typedNodesStatedFindings compares after, the read of the same nodes once a reconciliation ran,
// with committed, the read after the write's commit, over the facts the write stated (stated), as
// the read where names them: each such node's graph_nodes row must be equal whole, and each such
// relation's value, the asserted of its newest tuple, must be equal. A tuple after holds that
// committed does not, the reconciliation's or another writer's, of such a relation, must state it
// at that same value; such a tuple is answered as a repeat, for the record. A tuple of any other
// relation is not this comparison's: the reconciliation writes the first index of the version's
// other blocks and may state a relation the write did not state out of a node it stated, which
// the earlier build's case bounds (twobuild_deferred_typed_nodes_test.go).
func typedNodesStatedFindings(t *testing.T, where string, stated typedNodesStated, committed, after docs.StoreRowsForTest) ([]string, []typedTupleRow) {
	t.Helper()
	var findings []string
	afterNodes := map[docs.StoreNodeKey]json.RawMessage{}
	for _, row := range after.Nodes {
		node := decodeTypedNodeRow(t, row)
		afterNodes[docs.StoreNodeKey{Kind: node.Kind, ID: node.ID}] = row
	}
	for _, key := range stated.nodeOrder {
		switch row, held := afterNodes[key]; {
		case !held:
			findings = append(findings, fmt.Sprintf("%s: no node %s/%s, which the write stated as %s", where, key.Kind, key.ID, stated.nodes[key]))
		case string(row) != string(stated.nodes[key]):
			findings = append(findings, fmt.Sprintf("%s: the graph_nodes row of %s/%s is %s, where the write left it %s", where, key.Kind, key.ID, row, stated.nodes[key]))
		}
	}
	current := typedNodesCurrent(t, after)
	for _, relation := range stated.order {
		want := stated.relations[relation]
		if newest, held := current[relation]; !held {
			findings = append(findings, fmt.Sprintf("%s: %s stands nowhere, where the write left it %s", where, relation, assertedText(want)))
		} else if newest.Asserted != want {
			findings = append(findings, fmt.Sprintf("%s: %s stands %s, where the write left it %s", where, relation, assertedText(newest.Asserted), assertedText(want)))
		}
	}
	written := map[int64]bool{}
	for _, tuple := range decodeTypedNodesRead(t, committed).tuples {
		written[tuple.Seq] = true
	}
	var repeats []typedTupleRow
	for _, tuple := range decodeTypedNodesRead(t, after).tuples {
		relation := relationOf(tuple)
		want, ofStated := stated.relations[relation]
		switch {
		case written[tuple.Seq] || !ofStated:
		case tuple.Asserted != want:
			findings = append(findings, fmt.Sprintf("%s: the tuple %d appended after the commit states %s %s, where the write left it %s",
				where, tuple.Seq, relation, assertedText(tuple.Asserted), assertedText(want)))
		default:
			repeats = append(repeats, tuple)
		}
	}
	return findings, repeats
}

// writeTypedNodesVersion writes markdown as the document's next version through the upload route,
// with fault armed for the write where it is not "" (docs.ArmDeferredWriteFault), and answers what
// the case reads of it (typedNodesWrite). The write parks twice: once its statements have run
// (docs.PauseBeforeOwnRead), where an arm whose second transaction commits the nodes before the
// write's own read commits them; and, once released, after its own read inside its transaction,
// before it commits (docs.PauseBeforeCommit), where the separate read is made. Released again, it
// commits, an arm whose second transaction writes the nodes after the commit writes them, and the
// separate connection reads the same rows once more.
func writeTypedNodesVersion(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument, markdown string, fault docs.DeferredWriteFault, arm typedNodesArm) typedNodesWrite {
	t.Helper()
	if fault != "" {
		armTypedNodesFault(t, process, document, fault)
	}
	body := censusBody(t, typedNodesUploadBody(t, process, document.issue, markdown))
	ownRead := liveWritePausePath(document.id, docs.PauseBeforeOwnRead)
	commit := liveWritePausePath(document.id, docs.PauseBeforeCommit)
	released := map[string]bool{}
	for _, point := range []docs.LiveWritePausePoint{docs.PauseBeforeOwnRead, docs.PauseBeforeCommit} {
		process.armLiveWritePause(t, document.id, point)
	}
	t.Cleanup(func() {
		for _, pause := range []string{ownRead, commit} {
			if !released[pause] {
				_, _ = process.trySend(http.MethodDelete, pause, "", asUser(dispatchTestLogin))
			}
		}
	})
	logged := len(process.logLines(docs.BeforeCommitReadMessage, "room="+document.id))
	uploaded := make(chan typedNodesAnswer, 1)
	go func() {
		answer, err := process.trySend(http.MethodPost, "/api/v1/issues/"+document.issue+"/artifacts", body, asUser(dispatchTestLogin))
		uploaded <- typedNodesAnswer{answer: answer, err: err}
	}()

	awaitTypedNodesParked(t, process, ownRead, uploaded)
	if arm.fault == typedNodesRowsBeforeHookRead {
		writeTypedNodeRowsElsewhere(t, database, document)
	}
	if !process.releaseLiveWritePause(t, document.id, docs.PauseBeforeOwnRead) {
		t.Fatalf("DELETE %s answers parked=false, want the write it parked released", ownRead)
	}
	released[ownRead] = true
	awaitTypedNodesParked(t, process, commit, uploaded)
	var write typedNodesWrite
	write.hook = typedNodesHookRead(t, process, document.id, logged)
	if write.hook.Transaction == "" {
		t.Fatalf("the write's read inside its transaction names no transaction id, so it read in no transaction that wrote: %s", typedNodesJSON(write.hook))
	}
	write.paused = readTypedNodeRows(t, database, document, write.hook.Read, "while the write was paused")
	if !process.releaseLiveWritePause(t, document.id, docs.PauseBeforeCommit) {
		t.Fatalf("DELETE %s answers parked=false, want the write it parked released", commit)
	}
	released[commit] = true
	written := testwait.Receive(t, "the upload to answer once its write is released", uploaded)
	if written.err != nil || written.answer.status != http.StatusCreated {
		t.Fatalf("the upload of the version answers %s (%v), want 201:\n%s", written.answer, written.err, process.Output.String())
	}
	_, write.number = decodeTypedNodesUpload(t, written.answer)
	if arm.fault == typedNodesRowsAfterCommit {
		writeTypedNodeRowsElsewhere(t, database, document)
	}
	write.committed = readTypedNodeRows(t, database, document, write.hook.Read, "after the commit")
	write.served = typedNodesServed(t, process, document.id)
	write.placement = placeTypedNodes(document.ref, write.served)
	return write
}

// armTypedNodesFault arms fault for the document on process (docs.ArmDeferredWriteFault, through
// PUT /api/v1/artifacts/{id}/_test/deferred-write-faults/{fault}), and fails the test unless the
// process armed it.
func armTypedNodesFault(t *testing.T, process *dispatchProcess, document typedNodesDocument, fault docs.DeferredWriteFault) {
	t.Helper()
	path := "/api/v1/artifacts/" + document.id + "/_test/deferred-write-faults/" + string(fault)
	if answer := process.send(t, http.MethodPut, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusNoContent {
		t.Fatalf("PUT %s answers %s, want 204: the control needs the test hook %s", path, answer, fault)
	}
}

// typedNodesServed is the blocks process serves for the document artifactID names now.
func typedNodesServed(t *testing.T, process *dispatchProcess, artifactID string) []model.ArtifactBlock {
	t.Helper()
	var served []model.ArtifactBlock
	if answer := process.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", "", http.StatusOK); json.Unmarshal(answer, &served) != nil {
		t.Fatalf("decode the blocks of %s: %s", artifactID, answer)
	}
	return served
}

// holdTypedNodesPasses holds off every pass of the process that indexes a document's blocks, the
// block-index reconciliation (docs.BlockIndexLease) and the forms drain (docs.RefsFormsLease),
// whose drain of an owed document runs the same index, by holding their leases on connections of
// the test's own; it answers the call that gives both back, which the test's cleanup also makes.
// The call gives them back once, so a test that stops the passes again holds them again.
func holdTypedNodesPasses(t *testing.T, database *store.Store, process *dispatchProcess) func() {
	t.Helper()
	var releases []func()
	for _, lease := range []string{docs.BlockIndexLease, docs.RefsFormsLease} {
		releases = append(releases, holdLoopLease(t, database.Pool, lease, "the writes of the versions' typed nodes", typedNodesWait, process.Output.String))
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			for _, give := range releases {
				give()
			}
		})
	}
	t.Cleanup(release)
	return release
}

// uploadTypedNodesDocument uploads content as the issue's document typedNodesName and answers the
// document and the number of the version the upload wrote.
func uploadTypedNodesDocument(t *testing.T, process *dispatchProcess, issue, content string) (typedNodesDocument, int) {
	t.Helper()
	answer := process.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", censusBody(t, typedNodesUploadBody(t, process, issue, content)), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated {
		t.Fatalf("upload %s to %s: %s", typedNodesName, issue, answer)
	}
	return decodeTypedNodesUpload(t, answer)
}

// typedNodesUploadBody is the body of an upload of content as the issue's document
// typedNodesName, naming the token of the version it replaces where the document has one
// (uploadBase), for the caller to encode (censusBody) once it has set what more it sends.
func typedNodesUploadBody(t *testing.T, process *dispatchProcess, issue, content string) map[string]any {
	t.Helper()
	body := map[string]any{"name": typedNodesName, "content": content}
	if base := process.uploadBase(t, "/api/v1/issues/"+issue+"/artifacts", typedNodesName); base != nil {
		body["precondition"] = base
	}
	return body
}

// decodeTypedNodesUpload reads the document and the version number an upload's answer names.
func decodeTypedNodesUpload(t *testing.T, answer httpAnswer) (typedNodesDocument, int) {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID      string `json:"id"`
			RefKey  string `json:"ref_key"`
			Slug    string `json:"slug"`
			Project string `json:"project"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || uploaded.Artifact.ID == "" || uploaded.Artifact.RefKey == "" ||
		uploaded.Artifact.Slug == "" || uploaded.Artifact.Project == "" || uploaded.Version.Number == 0 {
		t.Fatalf("read the document and the version an upload wrote: %v: %s", err, answer)
	}
	return typedNodesDocument{
		id: uploaded.Artifact.ID, ref: uploaded.Artifact.RefKey, slug: uploaded.Artifact.Slug, project: uploaded.Artifact.Project,
	}, uploaded.Version.Number
}

// typedNodesVersion is a version of document of exactly blocks blocks: the chain, a callout
// holding a bullet list whose item holds a second callout holding the plan task; then the first
// requirement, the second and the check, which the removal leaves out, keeping the second
// requirement; then extra, ordinary text the caller adds, where it is not ""; then a bullet list
// that brings the version to blocks (typedNodesFilled). Each typed block's serves names the blocks
// typedNodesBlocks gives it. The callouts' fences shorten inwards, since a closing fence closes the
// outermost block it satisfies.
func typedNodesVersion(t *testing.T, issue string, document typedNodesDocument, blocks int, removal bool, extra string) string {
	t.Helper()
	serves := func(ids []string) string {
		pointers := make([]string, len(ids))
		for index, id := range ids {
			pointers[index] = refs.BlockRef("dispatch://"+issue+"/artifact/"+document.slug, id)
		}
		return strings.Join(pointers, " ")
	}
	typed := map[string]typedNodesBlock{}
	for _, block := range typedNodesBlocks {
		typed[block.id] = block
	}
	var head strings.Builder
	head.WriteString(":::::callout{#" + typedNodesOuter + " kind=\"note\" title=\"\"}\n" +
		"- The work the callouts hold.\n\n" +
		"  ::::callout{#" + typedNodesInner + " kind=\"note\" title=\"\"}\n" +
		"  :::plan_task{#t-builds serves=\"" + serves(typed["t-builds"].serves) + "\"}\n" +
		"  The work both requirements ask for.\n" +
		"  :::\n" +
		"  ::::\n" +
		":::::\n\n")
	if !removal {
		head.WriteString(":::requirement{#r-first}\nThe first requirement the version's own write states.\n:::\n\n")
	}
	head.WriteString(":::requirement{#r-second}\nThe second requirement, which the plan task serves first.\n:::\n\n")
	if !removal {
		head.WriteString(":::check{#c-proves serves=\"" + serves(typed["c-proves"].serves) + "\" surface=\"api\" run=\"go test ./...\"}\n" +
			"The check that proves both requirements.\n:::\n\n")
	}
	head.WriteString(extra)
	return typedNodesFilled(t, head.String(), blocks)
}

// typedNodesFilled is head followed by a bullet list that brings the version to exactly blocks
// blocks. The blocks are counted by this tree's renderer over the version's markdown
// (pmdoc.RenderWithBlockOffsets), the offsets the write decides its path by; each write holds the
// count the server serves to the same number (requireTypedNodesPath).
func typedNodesFilled(t *testing.T, head string, blocks int) string {
	t.Helper()
	// A bullet list of n items is n+1 blocks: the list and each item's paragraph.
	items := blocks - typedNodesBlockCount(t, head) - 1
	if items < 1 {
		t.Fatalf("a version of %d blocks leaves no room for the list after its typed blocks", blocks)
	}
	var version strings.Builder
	version.WriteString(head)
	for range items {
		version.WriteString("- x\n")
	}
	markdown := version.String()
	if counted := typedNodesBlockCount(t, markdown); counted != blocks {
		t.Fatalf("the version renders %d blocks, want %d", counted, blocks)
	}
	return markdown
}

// typedNodesBlockCount is how many blocks markdown renders: the offsets its rendering records.
func typedNodesBlockCount(t *testing.T, markdown string) int {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the version: %v", err)
	}
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render the version: %v", err)
	}
	return len(offsets)
}

// typedNodesKept is the fixture's typed blocks the second version keeps.
func typedNodesKept() []typedNodesBlock {
	var kept []typedNodesBlock
	for _, block := range typedNodesBlocks {
		if !block.removed {
			kept = append(kept, block)
		}
	}
	return kept
}

// typedNodesKeys is the node of each of blocks of document.
func typedNodesKeys(document typedNodesDocument, blocks []typedNodesBlock) []docs.StoreNodeKey {
	keys := make([]docs.StoreNodeKey, len(blocks))
	for index, block := range blocks {
		keys[index] = typedNodesBlockKey(document, block.id)
	}
	return keys
}

// typedNodesBlockKey is the node of block id of document.
func typedNodesBlockKey(document typedNodesDocument, id string) docs.StoreNodeKey {
	return docs.StoreNodeKey{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(document.ref, id)}
}

// typedNodesSameKeys reports whether a and b name the same nodes, in any order.
func typedNodesSameKeys(a, b []docs.StoreNodeKey) bool {
	order := func(x, y docs.StoreNodeKey) int { return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.ID, y.ID)) }
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, order)
	slices.SortFunc(b, order)
	return slices.Equal(a, b)
}

// typedNodesBlockNodes is the address of each block node the store holds under the document
// refKey names, read on the test's own connection.
func typedNodesBlockNodes(t *testing.T, database *store.Store, refKey string) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id from graph_nodes where kind = $1 and left(id, length($2) + 1) = $2 || '#'`, refs.BlockNodeKind, refKey)
	if err != nil {
		t.Fatalf("read the block nodes of %s: %v", refKey, err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the block nodes of %s: %v", refKey, err)
		}
		held[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block nodes of %s: %v", refKey, err)
	}
	return held
}

// typedNodesPlacement is where a version's served blocks sit, as the ordinary path places them
// (refs.PlaceBlocks, refs.ParentPositions): each block's type, and the block that holds it, "" for
// one the document holds, by block id.
type typedNodesPlacement struct {
	types  map[string]string
	parent map[string]string
	ranks  map[string]string
}

// placeTypedNodes is the placement of served, the blocks the server serves for a version of the
// document refKey names.
func placeTypedNodes(refKey string, served []model.ArtifactBlock) typedNodesPlacement {
	nodes, placed, parents := refs.PlaceBlocks(refKey, served)
	parentAt := refs.ParentPositions(len(nodes), placed, parents)
	placement := typedNodesPlacement{types: map[string]string{}, parent: map[string]string{}, ranks: canonicalSiblingRanks(served)}
	for position, node := range nodes {
		placement.types[node.ID] = node.Type
		placement.parent[node.ID] = ""
		if parentAt[position] >= 0 {
			placement.parent[node.ID] = nodes[parentAt[position]].ID
		}
	}
	return placement
}

// chain is each block the placement of block id climbs through, from the one that holds it to the
// one the document holds.
func (p typedNodesPlacement) chain(id string) []string {
	var climbed []string
	for above := p.parent[id]; above != ""; above = p.parent[above] {
		climbed = append(climbed, above)
	}
	return climbed
}

// parentKey is the far end of block id's part_of: the node of the block that holds it, or the
// document's own node.
func (p typedNodesPlacement) parentKey(document typedNodesDocument, id string) docs.StoreNodeKey {
	if parent := p.parent[id]; parent != "" {
		return typedNodesBlockKey(document, parent)
	}
	return docs.StoreNodeKey{Kind: graphstore.KindArtifact, ID: document.ref}
}

// requireTypedNodesRead fails the test unless the write read what the case reads: each block of
// blocks and each block its placement climbs through, and, for the first write (first), a chain of
// at least two blocks above the plan task, none of them a typed block, which the version wrote
// as the fixture lays it out.
func requireTypedNodesRead(t *testing.T, write typedNodesWrite, blocks []typedNodesBlock, document typedNodesDocument, first bool) {
	t.Helper()
	for _, block := range blocks {
		wanted := append([]string{block.id}, write.placement.chain(block.id)...)
		for _, id := range wanted {
			if !slices.Contains(write.hook.Read, typedNodesBlockKey(document, id)) {
				t.Fatalf("the write's read inside its transaction names %v and not %s, a block of %s's placement", write.hook.Read, id, block.role)
			}
		}
	}
	if !first {
		return
	}
	chain := write.placement.chain("t-builds")
	if len(chain) < 2 || chain[0] != typedNodesInner || chain[len(chain)-1] != typedNodesOuter {
		t.Fatalf("the plan task's placement climbs through %v, want the inner callout, at least one more block and the outer callout", chain)
	}
	for _, id := range chain {
		if slices.Contains(refs.AcceptedBlockTypes, write.placement.types[id]) {
			t.Fatalf("the plan task's chain holds %s, a %s, where every block of it is an ordinary container", id, write.placement.types[id])
		}
	}
}

// readTypedNodeRows reads the rows of nodes of document on a connection of the test's own, with
// the read the write makes in its own transaction (docs.ReadStoreRowsForTest).
func readTypedNodeRows(t *testing.T, database *store.Store, document typedNodesDocument, nodes []docs.StoreNodeKey, when string) docs.StoreRowsForTest {
	t.Helper()
	rows, err := docs.ReadStoreRowsForTest(context.Background(), database.Pool, document.id, document.ref, nodes)
	if err != nil {
		t.Fatalf("read the version's typed blocks %s: %v", when, err)
	}
	return rows
}

// typedNodesDocumentRows is what the document holds of the rows the block index writes: how many
// document_blocks and block_refs rows, and the md5 of all of them, whole, in key order.
type typedNodesDocumentRows struct {
	blockRows, linkRows int
	digest              string
}

// readTypedNodesDocumentRows reads the document_blocks and block_refs rows of the document
// artifactID names (typedNodesDocumentRows), on a connection of the test's own.
func readTypedNodesDocumentRows(t *testing.T, database *store.Store, artifactID string) typedNodesDocumentRows {
	t.Helper()
	var rows typedNodesDocumentRows
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from document_blocks where artifact_id = $1::uuid),
		       (select count(*) from block_refs where artifact_id = $1::uuid),
		       md5(coalesce((select string_agg(to_jsonb(d)::text, '|' order by d.block_id)
		                     from document_blocks d where d.artifact_id = $1::uuid), '') || '#' ||
		           coalesce((select string_agg(to_jsonb(r)::text, '|' order by r.block_id, r.kind, r.to_kind, r.to_id)
		                     from block_refs r where r.artifact_id = $1::uuid), ''))
	`, artifactID).Scan(&rows.blockRows, &rows.linkRows, &rows.digest); err != nil {
		t.Fatalf("read the block rows of %s: %v", artifactID, err)
	}
	return rows
}

// awaitTypedNodesParked waits for the upload's write to park at the pause pause names, and fails
// the test when the upload answers first or no write parks within typedNodesWait.
func awaitTypedNodesParked(t *testing.T, process *dispatchProcess, pause string, uploaded <-chan typedNodesAnswer) {
	t.Helper()
	parked := make(chan typedNodesAnswer, 1)
	go func() {
		answer, err := process.trySend(http.MethodGet, pause+"?wait="+typedNodesWait.String(), "", asUser(dispatchTestLogin))
		parked <- typedNodesAnswer{answer: answer, err: err}
	}()
	select {
	case got := <-parked:
		var state struct {
			Parked bool `json:"parked"`
		}
		if got.err != nil || got.answer.status != http.StatusOK || json.Unmarshal(got.answer.body, &state) != nil || !state.Parked {
			t.Fatalf("GET %s answers %s (%v), want the upload's write parked there:\n%s", pause, got.answer, got.err, process.Output.String())
		}
	case got := <-uploaded:
		t.Fatalf("the upload answers %s (%v) before its write parked at %s:\n%s", got.answer, got.err, pause, process.Output.String())
	}
}

// typedNodesHookRead is what the write read in its own transaction, as the BeforeCommitReadMessage
// line it logged once released from its first pause holds it: the line after the first logged of
// the document's such lines, its rows= field read as slog wrote it (horizontest.Field).
func typedNodesHookRead(t *testing.T, process *dispatchProcess, artifactID string, logged int) docs.StoreRowsForTest {
	t.Helper()
	parts := []string{docs.BeforeCommitReadMessage, "room=" + artifactID}
	line := testwait.Until(t, "the write to log its read inside its transaction", func() (string, bool) {
		if lines := process.logLines(parts...); len(lines) > logged {
			return lines[logged], true
		}
		return "", false
	})
	encoded, found := horizontest.Field(line, "rows")
	if !found {
		t.Fatalf("the write parked before its commit read nothing in its own transaction: %s", line)
	}
	var rows docs.StoreRowsForTest
	if err := json.Unmarshal([]byte(encoded), &rows); err != nil {
		t.Fatalf("decode the rows of %q: %v", line, err)
	}
	return rows
}

// typedNodesJSON is rows as one line of JSON, for a finding or the record.
func typedNodesJSON(rows docs.StoreRowsForTest) string {
	encoded, err := json.Marshal(rows)
	if err != nil {
		return fmt.Sprintf("%+v", rows)
	}
	return string(encoded)
}

// typedNodesTables is each table of a read, named, with its rows as JSON.
func typedNodesTables(rows docs.StoreRowsForTest) []struct {
	name string
	rows []json.RawMessage
} {
	return []struct {
		name string
		rows []json.RawMessage
	}{
		{"graph_nodes", rows.Nodes}, {"graph_tuples", rows.Tuples}, {"document_blocks", rows.Blocks},
		{"document_block_texts", rows.Texts}, {"block_refs", rows.Refs},
	}
}

// typedNodesSameRows is the findings, if any, that the read bName made holds other rows than the
// read aName made, whole row for whole row, table by table: each row a holds that b does not hold
// as it was, and each row b holds that a did not, so a row a later write added is a finding as a
// row it dropped or changed is.
func typedNodesSameRows(aName string, a docs.StoreRowsForTest, bName string, b docs.StoreRowsForTest) []string {
	var findings []string
	bTables := typedNodesTables(b)
	for index, table := range typedNodesTables(a) {
		missing, added := typedNodesRowDifference(table.rows, bTables[index].rows)
		for _, row := range missing {
			findings = append(findings, fmt.Sprintf("%s holds no %s row %s that %s found", bName, table.name, row, aName))
		}
		for _, row := range added {
			findings = append(findings, fmt.Sprintf("%s holds the %s row %s, which %s did not find", bName, table.name, row, aName))
		}
	}
	return findings
}

// typedNodesRowDifference is each row of a that b does not hold, and each row of b that a does
// not, counting repeats.
func typedNodesRowDifference(a, b []json.RawMessage) (missing, added []string) {
	held := map[string]int{}
	for _, row := range b {
		held[string(row)]++
	}
	for _, row := range a {
		if held[string(row)] > 0 {
			held[string(row)]--
			continue
		}
		missing = append(missing, string(row))
	}
	for _, row := range b {
		if held[string(row)] > 0 {
			held[string(row)]--
			added = append(added, string(row))
		}
	}
	return missing, added
}

// typedNodeRow and typedTupleRow are the columns of a graph_nodes and a graph_tuples row the
// assertions read, decoded from a whole row a read holds.
type typedNodeRow struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Supertag string `json:"supertag"`
	State    string `json:"state"`
}

type typedTupleRow struct {
	Seq         int64  `json:"seq"`
	FromKind    string `json:"from_kind"`
	FromID      string `json:"from_id"`
	Kind        string `json:"kind"`
	ToKind      string `json:"to_kind"`
	ToID        string `json:"to_id"`
	Asserted    bool   `json:"asserted"`
	SourceEvent int64  `json:"source_event"`
}

// typedNodesRead is one read decoded for the assertions: each node by its key, every tuple in log
// order, and the relations that stand now (the newest tuple of each relation, while it asserts, as
// graphstore.CurrentTupleRead reads one; a value is no relation).
type typedNodesRead struct {
	nodes   map[docs.StoreNodeKey]typedNodeRow
	tuples  []typedTupleRow
	current []typedTupleRow
}

// decodeTypedNodesRead decodes rows (typedNodesRead), and fails the test on a row that does not
// decode: a row left out of the read would read as a node or a tuple the store does not hold, and a
// check that a relation stands retracted would pass on it.
func decodeTypedNodesRead(t *testing.T, rows docs.StoreRowsForTest) typedNodesRead {
	t.Helper()
	read := typedNodesRead{nodes: map[docs.StoreNodeKey]typedNodeRow{}}
	for _, raw := range rows.Nodes {
		node := decodeTypedNodeRow(t, raw)
		read.nodes[docs.StoreNodeKey{Kind: node.Kind, ID: node.ID}] = node
	}
	newest := map[typedNodesRelation]typedTupleRow{}
	for _, raw := range rows.Tuples {
		var tuple typedTupleRow
		if err := json.Unmarshal(raw, &tuple); err != nil {
			t.Fatalf("decode the graph_tuples row %s: %v", raw, err)
		}
		read.tuples = append(read.tuples, tuple)
		if tuple.ToKind == graphstore.KindValue {
			continue
		}
		if held, seen := newest[relationOf(tuple)]; !seen || tuple.Seq > held.Seq {
			newest[relationOf(tuple)] = tuple
		}
	}
	for _, tuple := range newest {
		if tuple.Asserted {
			read.current = append(read.current, tuple)
		}
	}
	slices.SortFunc(read.current, func(a, b typedTupleRow) int { return cmp.Compare(a.Seq, b.Seq) })
	return read
}

// decodeTypedNodeRow decodes raw, one graph_nodes row of a read, and fails the test where it does
// not decode.
func decodeTypedNodeRow(t *testing.T, raw json.RawMessage) typedNodeRow {
	t.Helper()
	var node typedNodeRow
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatalf("decode the graph_nodes row %s: %v", raw, err)
	}
	return node
}

// out is each relation that stands now out of node under kind, every kind for "".
func (r typedNodesRead) out(node docs.StoreNodeKey, kind string) []typedTupleRow {
	var held []typedTupleRow
	for _, tuple := range r.current {
		if tuple.FromKind == node.Kind && tuple.FromID == node.ID && (kind == "" || tuple.Kind == kind) {
			held = append(held, tuple)
		}
	}
	return held
}

// into is each relation of kind that stands now into node.
func (r typedNodesRead) into(node docs.StoreNodeKey, kind string) []typedTupleRow {
	var held []typedTupleRow
	for _, tuple := range r.current {
		if tuple.ToKind == node.Kind && tuple.ToID == node.ID && tuple.Kind == kind {
			held = append(held, tuple)
		}
	}
	return held
}

// stands reports whether a relation like tuple, the same ends and kind, stands now.
func (r typedNodesRead) stands(tuple typedTupleRow) bool {
	return slices.ContainsFunc(r.current, func(held typedTupleRow) bool { return relationOf(held) == relationOf(tuple) })
}

// typedNodesHoldFindings is every way rows, the read where names, falls short of what the case
// holds each of blocks and each block its placement climbs through to (placement, the version's),
// as the ordinary path states them (refs.PlanBlocks): its node, live, under the supertag block;
// one part_of, at the block its placement gives it or the document's top, where a part_of to the
// document of a block that a block holds names its membership and not its parent; its
// in_document; and, of a typed block, a serves tuple to each requirement it serves.
func typedNodesHoldFindings(t *testing.T, where string, rows docs.StoreRowsForTest, placement typedNodesPlacement, document typedNodesDocument, blocks []typedNodesBlock) []string {
	t.Helper()
	read := decodeTypedNodesRead(t, rows)
	documentNode := docs.StoreNodeKey{Kind: graphstore.KindArtifact, ID: document.ref}
	var findings []string
	checked := map[string]bool{}
	hold := func(id, role string) {
		if checked[id] {
			return
		}
		checked[id] = true
		key := typedNodesBlockKey(document, id)
		switch node, held := read.nodes[key]; {
		case !held:
			findings = append(findings, fmt.Sprintf("%s: no node %s, %s", where, key.ID, role))
		case node.State != graphstore.StateLive:
			findings = append(findings, fmt.Sprintf("%s: the node %s of %s is %s, not live", where, key.ID, role, node.State))
		case node.Supertag != refs.BlockSupertag:
			findings = append(findings, fmt.Sprintf("%s: the node %s of %s carries the supertag %q, where the ordinary path gives it %q",
				where, key.ID, role, node.Supertag, refs.BlockSupertag))
		}
		want := placement.parentKey(document, id)
		parents := read.out(key, graphstore.TuplePartOf)
		switch {
		case len(parents) == 0:
			findings = append(findings, fmt.Sprintf("%s: no part_of out of %s (%s), whose parent is %+v", where, key.ID, role, want))
		case len(parents) > 1:
			findings = append(findings, fmt.Sprintf("%s: %d part_of tuples out of %s (%s), %+v, where a node holds one parent", where, len(parents), key.ID, role, parents))
		case parents[0].ToKind == want.Kind && parents[0].ToID == want.ID:
		case parents[0].ToKind == documentNode.Kind && parents[0].ToID == documentNode.ID:
			findings = append(findings, fmt.Sprintf("%s: the part_of of %s (%s) names its document %+v, its membership, and not its parent %+v",
				where, key.ID, role, documentNode, want))
		default:
			findings = append(findings, fmt.Sprintf("%s: the part_of of %s (%s) names %s/%s, not its parent %+v", where, key.ID, role, parents[0].ToKind, parents[0].ToID, want))
		}
		if members := read.out(key, refs.TupleInDocument); len(members) != 1 || members[0].ToKind != documentNode.Kind || members[0].ToID != documentNode.ID {
			findings = append(findings, fmt.Sprintf("%s: %s (%s) states the in_document %+v, want its one membership of %+v", where, key.ID, role, members, documentNode))
		}
	}
	for _, block := range blocks {
		hold(block.id, "the node of "+block.role)
		key := typedNodesBlockKey(document, block.id)
		for _, served := range block.serves {
			target := typedNodesBlockKey(document, served)
			if !slices.ContainsFunc(read.out(key, typedNodesServes), func(tuple typedTupleRow) bool {
				return tuple.ToKind == target.Kind && tuple.ToID == target.ID
			}) {
				findings = append(findings, fmt.Sprintf("%s: no serves tuple from %s (%s) to %+v", where, key.ID, block.role, target))
			}
		}
		for _, above := range placement.chain(block.id) {
			hold(above, fmt.Sprintf("an ancestor of %s: the %s block its placement climbs through", block.role, placement.types[above]))
		}
	}
	findings = append(findings, canonicalTypedFactsFindings(t, where, rows, placement, document, blocks)...)
	return findings
}

// typedNodesPointers is what seedTypedNodesPointers wrote: the node of the risk whose prevented_by
// names the check, and the id and the address of the constraint the requirement's constrained_by
// names.
type typedNodesPointers struct {
	risk                          docs.StoreNodeKey
	constraint, constraintAddress string
}

// seedTypedNodesPointers gives the first requirement a constrained_by and makes the check the
// target of a risk's prevented_by, through their routes: a pre-mortem lens on the issue's spec, a
// risk under it whose prevented_by names the check, and a constraint the requirement's pointer
// route points the requirement at. The routes type a block from its document_blocks row alone, so
// the document's block index holds those blocks by now.
func seedTypedNodesPointers(t *testing.T, process *dispatchProcess, issue string, document typedNodesDocument) typedNodesPointers {
	t.Helper()
	post := func(path string, body map[string]any, status int, into any) {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s: %v", path, err)
		}
		if err := json.Unmarshal(process.call(t, http.MethodPost, "/api/v1/issues/"+issue+path, string(encoded), status), into); err != nil {
			t.Fatalf("decode the answer of %s: %v", path, err)
		}
	}
	var lens, risk, constraint struct {
		Address string `json:"address"`
		ID      string `json:"id"`
	}
	post("/lenses", map[string]any{"on": "dispatch://" + issue + "/spec", "kind": graphstore.LensKindPreMortem}, http.StatusCreated, &lens)
	check := refs.BlockRef("dispatch://"+issue+"/artifact/"+document.slug, "c-proves")
	post("/risks", map[string]any{
		"lens": lens.Address, "heading": "The check stops proving the requirement.",
		"early_warning": "The check passes on a build that breaks it.", "prevention": "The check runs against the deployed bound.",
		"prevented_by": check,
	}, http.StatusCreated, &risk)
	post("/constraints", map[string]any{"standard": "The deployed block-index bound", "reference": "docs' deferBlockIndexBlocks"}, http.StatusCreated, &constraint)
	var pointed struct {
		Kind string `json:"kind"`
	}
	post("/nodes/"+url.PathEscape(typedNodesBlockKey(document, "r-first").ID)+"/pointers", map[string]any{
		"kind": graphstore.TupleConstrainedBy, "action": "append", "to": constraint.Address,
	}, http.StatusOK, &pointed)
	if risk.ID == "" || constraint.ID == "" {
		t.Fatalf("the routes answered the risk %+v and the constraint %+v, want each with its id", risk, constraint)
	}
	return typedNodesPointers{
		risk:              docs.StoreNodeKey{Kind: graphstore.KindRisk, ID: risk.ID},
		constraint:        constraint.ID,
		constraintAddress: constraint.Address,
	}
}

// requireTypedNodesSeeded fails the test unless before, the read before the second write, holds
// the constrained_by from the first requirement and the risk's prevented_by into the check that
// seedTypedNodesPointers wrote: a control that removes them must find them standing first.
func requireTypedNodesSeeded(t *testing.T, before docs.StoreRowsForTest, document typedNodesDocument, risk docs.StoreNodeKey) {
	t.Helper()
	read := decodeTypedNodesRead(t, before)
	if constrained := read.out(typedNodesBlockKey(document, "r-first"), graphstore.TupleConstrainedBy); len(constrained) != 1 {
		t.Fatalf("before the second write the first requirement states the constrained_by %+v, want the one its pointer route wrote", constrained)
	}
	prevented := read.into(typedNodesBlockKey(document, "c-proves"), graphstore.TuplePreventedBy)
	if len(prevented) != 1 || prevented[0].FromKind != risk.Kind || prevented[0].FromID != risk.ID {
		t.Fatalf("before the second write the check is the prevented_by of %+v, want the risk %+v alone", prevented, risk)
	}
}

// typedNodesRemovalFindings is every way now, the read the second write's where names, falls short
// of the removal the ordinary path states (refs.PlanBlocks over a version that drops a block) of
// each typed block the second version removed, against before, the read made before that write:
// its node stated gone under the supertag it held; every relation that stood out of it, a serves,
// a mention, a copied_from or a constrained_by among them, retracted, but its in_document and its
// part_of, which stand as they were; and every prevented_by that stood into it retracted. Its rows
// are the block-index reconciliation's to drop.
func typedNodesRemovalFindings(t *testing.T, where string, before, now docs.StoreRowsForTest, document typedNodesDocument) []string {
	t.Helper()
	was, is := decodeTypedNodesRead(t, before), decodeTypedNodesRead(t, now)
	var findings []string
	for _, block := range typedNodesBlocks {
		if !block.removed {
			continue
		}
		key := typedNodesBlockKey(document, block.id)
		name := fmt.Sprintf("the removed block %s (%s)", key.ID, block.role)
		switch node, held := is.nodes[key]; {
		case !held:
			findings = append(findings, fmt.Sprintf("%s: no node of %s", where, name))
		case node.State != graphstore.StateGone:
			findings = append(findings, fmt.Sprintf("%s: %s is %s, not gone", where, name, node.State))
		case node.Supertag != was.nodes[key].Supertag:
			findings = append(findings, fmt.Sprintf("%s: %s carries the supertag %q, where it held %q", where, name, node.Supertag, was.nodes[key].Supertag))
		}
		newest := map[string]typedTupleRow{}
		for _, tuple := range is.tuples {
			if tuple.FromID != key.ID || tuple.ToKind != graphstore.KindValue || tuple.Kind != "node_type" && tuple.Kind != "rank" {
				continue
			}
			if held, ok := newest[tuple.Kind]; !ok || tuple.Seq > held.Seq {
				newest[tuple.Kind] = tuple
			}
		}
		for kind, tuple := range newest {
			if tuple.Asserted {
				findings = append(findings, fmt.Sprintf("%s: canonical %s of removed block %s stays asserted", where, kind, key.ID))
			}
		}
		for _, tuple := range was.out(key, "") {
			stands := is.stands(tuple)
			switch tuple.Kind {
			case refs.TupleInDocument, graphstore.TuplePartOf:
				if !stands {
					findings = append(findings, fmt.Sprintf("%s: the %s of %s to %s/%s no longer stands, where the ordinary path keeps it on a gone node",
						where, tuple.Kind, name, tuple.ToKind, tuple.ToID))
				}
			default:
				if stands {
					findings = append(findings, fmt.Sprintf("%s: the %s tuple from %s to %s/%s stays asserted", where, tuple.Kind, name, tuple.ToKind, tuple.ToID))
				}
			}
		}
		for _, tuple := range was.into(key, graphstore.TuplePreventedBy) {
			if is.stands(tuple) {
				findings = append(findings, fmt.Sprintf("%s: the prevented_by tuple from %s/%s into %s stays asserted", where, tuple.FromKind, tuple.FromID, name))
			}
		}
	}
	return findings
}

// typedNodesKeptFindings is every graph_nodes or graph_tuples row of a block the second version
// keeps - the plan task, the second requirement and the chain - that now, the read where names,
// does not hold as before did, and every such row of one it holds that before did not: those
// blocks stand as the first version left them. Their document_blocks and block_refs rows are the
// block index's: the ordinary path may move a surviving pair's to_types, and above the bound the
// case holds every row of the document to stand as it was (readTypedNodesDocumentRows).
func typedNodesKeptFindings(t *testing.T, where string, before, now docs.StoreRowsForTest, document typedNodesDocument) []string {
	t.Helper()
	removed := map[string]bool{}
	for _, block := range typedNodesBlocks {
		if block.removed {
			removed[typedNodesBlockKey(document, block.id).ID] = true
			removed[block.id] = true
		}
	}
	kept := func(rows docs.StoreRowsForTest) docs.StoreRowsForTest {
		var held docs.StoreRowsForTest
		keep := func(raw []json.RawMessage, owner func(map[string]any) string) []json.RawMessage {
			var kept []json.RawMessage
			for _, row := range raw {
				var columns map[string]any
				if err := json.Unmarshal(row, &columns); err != nil {
					t.Fatalf("decode the row %s: %v", row, err)
				}
				if !removed[owner(columns)] {
					kept = append(kept, row)
				}
			}
			return kept
		}
		column := func(name string) func(map[string]any) string {
			return func(columns map[string]any) string { value, _ := columns[name].(string); return value }
		}
		held.Nodes = keep(rows.Nodes, column("id"))
		// A tuple is a block's when it goes out of the block, and the read holds a tuple into a
		// block only where it is a prevented_by: that one is the block it goes into's, and into a
		// removed check it is the removal's, which typedNodesRemovalFindings reads.
		held.Tuples = keep(rows.Tuples, func(columns map[string]any) string {
			if from, _ := columns["from_kind"].(string); from != refs.BlockNodeKind {
				return column("to_id")(columns)
			}
			return column("from_id")(columns)
		})
		held.Tuples = slices.DeleteFunc(held.Tuples, func(raw json.RawMessage) bool {
			var tuple typedTupleRow
			if err := json.Unmarshal(raw, &tuple); err != nil {
				t.Fatal(err)
			}
			return tuple.ToKind == graphstore.KindValue && (tuple.Kind == "node_type" || tuple.Kind == "rank")
		})
		return held
	}
	return typedNodesSameRows("the read before the second write", kept(before), where+", of the blocks the second version keeps,", kept(now))
}

// writeTypedNodeRowsElsewhere writes, in a transaction of its own on a connection of the test's,
// and commits, the node, the part_of and the serves tuples the case holds each of the version's
// typed blocks to, through the store's own writer (graphstore.Write). The controls
// typedNodesRowsBeforeHookRead and typedNodesRowsAfterCommit call it before the write's own read
// and after its commit, respectively; the case must not take their nodes and tuples for the
// write's own. The plan task's parent is the inner callout, whose id the version names; each
// other typed block stands at the document's top.
func writeTypedNodeRowsElsewhere(t *testing.T, database *store.Store, document typedNodesDocument) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the second transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A lock the parked write holds ends this write with an error rather than at the test's
	// deadline.
	if _, err := tx.Exec(ctx, `set local lock_timeout = '10s'`); err != nil {
		t.Fatalf("bound the second transaction's lock waits: %v", err)
	}
	at := time.Now().UTC()
	writer := model.Actor{Kind: "user", ID: dispatchTestLogin}
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	for _, block := range typedNodesBlocks {
		key := typedNodesBlockKey(document, block.id)
		parent := docs.StoreNodeKey{Kind: graphstore.KindArtifact, ID: document.ref}
		if block.id == "t-builds" {
			parent = typedNodesBlockKey(document, typedNodesInner)
		}
		nodes = append(nodes, graphstore.Node{
			Kind: key.Kind, ID: key.ID, Supertag: refs.BlockSupertag,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: document.project,
			MadeAt: at, MadeBy: writer, SourceEvent: graphstore.NoEvent,
		})
		tuples = append(tuples, graphstore.Tuple{
			FromKind: key.Kind, FromID: key.ID, Kind: graphstore.TuplePartOf,
			ToKind: parent.Kind, ToID: parent.ID, At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
		for _, served := range block.serves {
			target := typedNodesBlockKey(document, served)
			tuples = append(tuples, graphstore.Tuple{
				FromKind: key.Kind, FromID: key.ID, Kind: typedNodesServes,
				ToKind: target.Kind, ToID: target.ID, At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
			})
		}
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("the second transaction's write of the version's nodes: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the second transaction: %v", err)
	}
}

// retractTypedNodesRelation appends, in a transaction of its own on a connection of the test's,
// one tuple that retracts relation, through the store's own writer (graphstore.Write): what the
// seventh control appends once the reconciliation has run, and what the earlier-build case's second
// control appends once the earlier build's pass has.
func retractTypedNodesRelation(t *testing.T, database *store.Store, relation typedNodesRelation) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that retracts %s: %v", relation, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: relation.fromKind, FromID: relation.fromID, Kind: relation.kind, ToKind: relation.toKind, ToID: relation.toID,
		At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: dispatchTestLogin}, SourceEvent: graphstore.NoEvent, Asserted: false,
	}}); err != nil {
		t.Fatalf("retract %s: %v", relation, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retraction of %s: %v", relation, err)
	}
}

// writeTypedNodesStray writes, in the test's own Postgres, the eighth control's node: a live block
// node of the document at typedNodesStray, a block no version of it holds, as the second
// requirement's node row stands but for its address, and no tuple of it, so no pass that reaches
// a document's blocks through their in_document reaches it. It answers the node.
func writeTypedNodesStray(t *testing.T, database *store.Store, document typedNodesDocument) docs.StoreNodeKey {
	t.Helper()
	like, stray := typedNodesBlockKey(document, "r-second"), typedNodesBlockKey(document, typedNodesStray)
	written, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes
		select (jsonb_populate_record(null::graph_nodes, to_jsonb(n) || jsonb_build_object('id', $3::text))).*
		from graph_nodes n where n.kind = $1 and n.id = $2 and n.state = $4
	`, like.Kind, like.ID, stray.ID, graphstore.StateLive)
	if err != nil || written.RowsAffected() != 1 {
		t.Fatalf("write the stray node %s as the live node %s stands: %v (%d rows)", stray.ID, like.ID, err, written.RowsAffected())
	}
	return stray
}

// requireTypedNodesPath fails the test unless the version took the path its block count gives
// it, and that the server serves blocks blocks for the document: a version of more than
// typedNodesBound blocks was deferred, its server's line naming its version, that count and the
// bound, and the document's block index is still owed while the passes are held off; one of no
// more was not deferred, and its own write indexed its blocks at the version.
func requireTypedNodesPath(t *testing.T, process *dispatchProcess, database *store.Store, artifactID string, version, blocks int) {
	t.Helper()
	if served := typedNodesServed(t, process, artifactID); len(served) != blocks {
		t.Fatalf("the server serves %d blocks of version %d, want %d", len(served), version, blocks)
	}
	deferral := []string{docs.BlockIndexDeferredMessage, "artifact=" + artifactID + " ", "version=" + strconv.Itoa(version) + " "}
	indexed := typedNodesIndexedVersion(t, database, artifactID)
	if blocks > typedNodesBound {
		process.awaitLog(t, append(deferral, "blocks="+strconv.Itoa(blocks)+" ", "bound="+strconv.Itoa(typedNodesBound))...)
		if indexed != nil {
			t.Fatalf("the document's block index stands at version %d while the passes are held off: something but the writes indexed it", *indexed)
		}
		return
	}
	// The write's own read, which the test has already read off the output, was logged after the
	// line its deferral would have logged, so the output holds that line if it was logged.
	if lines := process.logLines(deferral...); len(lines) > 0 {
		t.Fatalf("a version of %d blocks was deferred: %v", blocks, lines)
	}
	if indexed == nil || *indexed != version {
		t.Fatalf("the block index of a version of %d blocks stands at %s, want its own write's version %d", blocks, typedNodesVersionText(indexed), version)
	}
}

// typedNodesIndexedVersion is the version the document's block index stands at, nil while it is
// owed (document_block_versions).
func typedNodesIndexedVersion(t *testing.T, database *store.Store, artifactID string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1::uuid`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	return version
}

// awaitTypedNodesIndexed waits, once the passes are let run again, for the document's block index
// to stand at version with the store stated there and no mark of this build's left, and for no
// queue of the forms drain to hold the document.
func awaitTypedNodesIndexed(t *testing.T, database *store.Store, artifactID string, version int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the block-index reconciliation and the forms drain to index %s at version %d", artifactID, version), func() (string, bool) {
		var indexed, stated *int
		var marked, owed bool
		if err := database.Pool.QueryRow(context.Background(), `
			select b.version, b.store_version, b.store_owed_at is not null,
			       exists (select 1 from refs_forms_owed o where o.kind = 'artifact' and o.id = b.artifact_id)
			       or exists (select 1 from refs_decisions_forms_owed o where o.kind = 'artifact' and o.id = b.artifact_id)
			       or exists (select 1 from refs_store_forms_owed o where o.kind = 'artifact' and o.id = b.artifact_id)
			from document_block_versions b where b.artifact_id = $1::uuid
		`, artifactID).Scan(&indexed, &stated, &marked, &owed); err != nil {
			t.Fatalf("read what %s owes: %v", artifactID, err)
		}
		reading := fmt.Sprintf("version %s, store_version %s, marked %t, forms owed %t",
			typedNodesVersionText(indexed), typedNodesVersionText(stated), marked, owed)
		return reading, indexed != nil && *indexed == version && stated != nil && *stated == version && !marked && !owed
	})
}

// typedNodesVersionText is a version column's value as a line reads it, "null" for none.
func typedNodesVersionText(version *int) string {
	if version == nil {
		return "null"
	}
	return strconv.Itoa(*version)
}

// logTypedNodesRecord logs what the arm records of each write: the version, the block count, the
// id of the write's transaction as its own read found it, the count of rows the separate
// connection found while the write was paused, each node's address with its row and the tuples
// out of it and the prevented_by into it as the separate connection read them after the commit;
// and of each reconciliation, how many tuples it appended that state again a relation the write
// stated, each with its kind and its source_event.
func logTypedNodesRecord(t *testing.T, outcome *typedNodesOutcome) {
	t.Helper()
	for _, write := range outcome.writes {
		t.Logf("version %d: %d blocks; the write's transaction %s; the separate read found %d rows while the write was paused",
			write.number, len(write.served), write.hook.Transaction, write.paused.Count())
		read := decodeTypedNodesRead(t, write.committed)
		for _, key := range write.hook.Read {
			var tuples []typedTupleRow
			for _, tuple := range read.tuples {
				if tuple.FromKind == key.Kind && tuple.FromID == key.ID || tuple.ToKind == key.Kind && tuple.ToID == key.ID {
					tuples = append(tuples, tuple)
				}
			}
			t.Logf("version %d, %s: node %+v; tuples %+v", write.number, key.ID, read.nodes[key], tuples)
		}
	}
	for _, repeats := range outcome.repeats {
		t.Logf("version %d: the reconciliation appended %d tuples that state again, at the value the write left, a relation the write stated", repeats.version, len(repeats.tuples))
		for _, tuple := range repeats.tuples {
			t.Logf("version %d: repeat kind %s, source_event %d: %s", repeats.version, tuple.Kind, tuple.SourceEvent, relationOf(tuple))
		}
	}
}

// requireTypedNodesHold fails the test with each finding of an arm that must pass.
func requireTypedNodesHold(t *testing.T, outcome typedNodesOutcome) {
	t.Helper()
	for _, finding := range outcome.findings {
		t.Errorf("%s", finding)
	}
}

// requireTypedNodesFinding fails the test unless a control arm failed the case as it must (how),
// by a finding matches holds, and logs each finding it made.
func requireTypedNodesFinding(t *testing.T, outcome typedNodesOutcome, how string, matches func(string) bool) {
	t.Helper()
	for _, finding := range outcome.findings {
		t.Logf("the control's finding: %s", finding)
	}
	if !slices.ContainsFunc(outcome.findings, matches) {
		t.Errorf("the control passed where the case must fail %s; its findings: %q", how, outcome.findings)
	}
}

// ───── a later version indexed in its own request while the document owes its index ─────

// typedNodesRoute is the real route through which runTypedNodesRestatedArm writes the version
// after a deferred one: each indexes its version in its own request, whatever its size.
type typedNodesRoute int

const (
	// typedNodesThroughEdit writes it through POST /api/v1/artifacts/{id}/edits, with the
	// document's live text ahead of its latest version (writeTypedNodesRestatedByEdit).
	typedNodesThroughEdit typedNodesRoute = iota
	// typedNodesThroughSettlement writes it as the settlement of a tab's edit in the document's
	// room (writeTypedNodesRestatedBySettlement).
	typedNodesThroughSettlement
)

// String is the stage of the case after the version the route writes, as a finding names it.
func (r typedNodesRoute) String() string {
	if r == typedNodesThroughSettlement {
		return "after the settlement's version"
	}
	return "after the edit route's version"
}

// The restated checks' document (runTypedNodesRestatedArm): the ids of its three checks and the
// words each holds, and the stage after its deferred version's commit. The retyped decision's
// document (runTypedNodesRetypedArm): the id of the block that is a decision, then a requirement,
// then gone, its words, and the stages after the version that removes it and after that
// version's reconciliation.
const (
	typedNodesRestored         = "c-restored"
	typedNodesMoved            = "c-moved"
	typedNodesAdded            = "c-added"
	typedNodesRestoredWords    = "The check a deferred version removes and a later version restores."
	typedNodesMovedWords       = "The check whose serves a deferred version moves and a later version moves back."
	typedNodesAddedWords       = "The check a deferred version adds and a later version removes."
	typedNodesRestatedDeferred = "after the deferred version's commit"
	typedNodesRetyped          = "d-retyped"
	typedNodesRetypedWords     = "The way the document keeps."
	typedNodesRetypedRemoved   = "after the version that removes the retyped decision"
	typedNodesRetypedIndexed   = "after the reconciliation of the version that removes the retyped decision"
	typedNodesDroppedDecision  = "d-dropped"
	typedNodesDroppedReading   = "g-dropped"
	typedNodesDroppedOuter     = "d-outer"
)

// typedNodesDroppedShape is where runTypedNodesDroppedArm's deferred decision stands, and so
// which ties it holds.
type typedNodesDroppedShape int

const (
	// typedNodesDroppedAtTop stands it at the document's top, shaping the requirement, in a
	// version a person uploads: it holds shaped and decided_by rows, and its reading an
	// authored_by.
	typedNodesDroppedAtTop typedNodesDroppedShape = iota
	// typedNodesDroppedInQuote stands it in a blockquote, shaping nothing, in a version a session
	// past the store's address bound uploads, so neither typed block holds a tie row.
	typedNodesDroppedInQuote
	// typedNodesDroppedInDecision stands it directly inside another decision at the document's
	// top (typedNodesDroppedOuter), uploaded as typedNodesDroppedInQuote is, so none of the three
	// typed blocks holds a tie row.
	typedNodesDroppedInDecision
)

// typedNodesPointer is the block[] value that points at block id of document on issue.
func typedNodesPointer(issue string, document typedNodesDocument, id string) string {
	return refs.BlockRef("dispatch://"+issue+"/artifact/"+document.slug, id)
}

// typedNodesCheck is the markdown of the check id of document on issue that serves the
// requirement served and holds words, with the attributes every check of the case carries.
func typedNodesCheck(issue string, document typedNodesDocument, id, served, words string) string {
	return ":::check{#" + id + " serves=\"" + typedNodesPointer(issue, document, served) + "\" surface=\"api\" run=\"go test ./...\"}\n" +
		words + "\n:::\n"
}

// typedNodesRestatedVersion is a version of 2,001 blocks of the restated checks' document on
// issue: the first requirement and the second; then, unless deferred, the check a later version
// restores and the check whose serves it moves back, each serving the first requirement, or, where
// deferred, the second of those serving the second requirement and the check a later version
// removes, serving the first; then a bullet list that brings it to the block count
// (typedNodesFilled). The version the route writes holds the typed blocks of the first version
// again, in the same order and with the same words.
func typedNodesRestatedVersion(t *testing.T, issue string, document typedNodesDocument, deferred bool) string {
	t.Helper()
	head := ":::requirement{#r-first}\nThe first requirement the checks serve.\n:::\n\n" +
		":::requirement{#r-second}\nThe second requirement.\n:::\n\n"
	if deferred {
		head += typedNodesCheck(issue, document, typedNodesMoved, "r-second", typedNodesMovedWords) + "\n" +
			typedNodesCheck(issue, document, typedNodesAdded, "r-first", typedNodesAddedWords) + "\n"
	} else {
		head += typedNodesCheck(issue, document, typedNodesRestored, "r-first", typedNodesRestoredWords) + "\n" +
			typedNodesCheck(issue, document, typedNodesMoved, "r-first", typedNodesMovedWords) + "\n"
	}
	return typedNodesFilled(t, head, typedNodesBound+1)
}

// typedNodesRestatedKeys is the node of each requirement and check of the restated checks'
// document.
func typedNodesRestatedKeys(document typedNodesDocument) []docs.StoreNodeKey {
	ids := []string{"r-first", "r-second", typedNodesRestored, typedNodesMoved, typedNodesAdded}
	keys := make([]docs.StoreNodeKey, len(ids))
	for index, id := range ids {
		keys[index] = typedNodesBlockKey(document, id)
	}
	return keys
}

// typedNodesServing is one serves relation a read must hold of a check: the requirement it names,
// and whether it stands.
type typedNodesServing struct {
	requirement string
	stands      bool
}

// typedNodesState is what a read must hold of one check: its role in the case, its id, the state
// of its node, and the serves relations out of it the case reads.
type typedNodesState struct {
	role, id, state string
	serves          []typedNodesServing
}

// typedNodesStatesFindings is every way read, the read where names, falls short of states.
func typedNodesStatesFindings(where string, read typedNodesRead, document typedNodesDocument, states []typedNodesState) []string {
	var findings []string
	for _, want := range states {
		key := typedNodesBlockKey(document, want.id)
		if node, held := read.nodes[key]; !held {
			findings = append(findings, fmt.Sprintf("%s: no node of %s, %s, want it %s", where, want.role, key.ID, want.state))
		} else if node.State != want.state {
			findings = append(findings, fmt.Sprintf("%s: the node of %s, %s, is %s, want %s", where, want.role, key.ID, node.State, want.state))
		}
		for _, serving := range want.serves {
			target := typedNodesBlockKey(document, serving.requirement)
			relation := typedNodesRelation{fromKind: key.Kind, fromID: key.ID, kind: typedNodesServes, toKind: target.Kind, toID: target.ID}
			stands := read.stands(typedTupleRow{FromKind: key.Kind, FromID: key.ID, Kind: typedNodesServes, ToKind: target.Kind, ToID: target.ID})
			if stands != serving.stands {
				findings = append(findings, fmt.Sprintf("%s: %s, of %s, stands %s, want %s",
					where, relation, want.role, assertedText(stands), assertedText(serving.stands)))
			}
		}
	}
	return findings
}

// runTypedNodesRestatedArm runs the arm that writes, through route, the version after a deferred
// one, before any reconciliation, and answers what it found. It starts this build on a database of
// its own with every pass that indexes a document's blocks held (startTypedNodesArm), uploads the
// restated checks' first version (typedNodesRestatedVersion), which the reconciliation, let run,
// indexes, so each of its checks has its rows, and stops the passes again. A deferred version then
// removes the first check, moves the second check's serves to the second requirement and adds a
// third check, which its write states in the store with no row beside them; the case requires the
// store to hold that (requireTypedNodesRestatedPremise), and the census to read no difference while
// the document owes its block index. The route then writes the version that holds the first
// version's checks again, and that version's own request indexes it: the check the deferred
// version added must be gone with its serves retracted, the check it removed live with its serves
// asserted, and the second check's serves at the first requirement asserted and at the second
// retracted (typedNodesRestatedFindings), and the census, the document owing nothing, must read no
// difference, as an indexing of each version in its own write would have left them.
func runTypedNodesRestatedArm(t *testing.T, route typedNodesRoute) typedNodesOutcome {
	t.Helper()
	database, process, restart, issue := startTypedNodesArm(t)
	blocks := typedNodesBound + 1
	var outcome typedNodesOutcome
	named := typedNodesDocument{issue: issue, slug: model.ArtifactSlug(typedNodesName)}
	document, first := uploadTypedNodesDocument(t, process, issue, typedNodesRestatedVersion(t, issue, named, false))
	if document.slug != named.slug {
		t.Fatalf("the upload named its document %s, where its version's pointers name %s", document.slug, named.slug)
	}
	document.issue = issue
	requireTypedNodesPath(t, process, database, document.id, first, blocks)
	restart()
	awaitTypedNodesIndexed(t, database, document.id, first)
	holdTypedNodesPasses(t, database, process)

	_, deferred := uploadTypedNodesDocument(t, process, issue, typedNodesRestatedVersion(t, issue, document, true))
	requireTypedNodesPath(t, process, database, document.id, deferred, blocks)
	keys := typedNodesRestatedKeys(document)
	requireTypedNodesRestatedPremise(t, readTypedNodeRows(t, database, document, keys, typedNodesRestatedDeferred), document)
	census, ruleOff := readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesRestatedDeferred, true, census, ruleOff)...)

	var number int
	if route == typedNodesThroughSettlement {
		number = writeTypedNodesRestatedBySettlement(t, process, database, document, deferred)
	} else {
		number = writeTypedNodesRestatedByEdit(t, process, database, document, deferred)
	}
	where := route.String()
	t.Logf("version %d of %s was written %s and indexed in its own request", number, document.id, where)
	restated := readTypedNodeRows(t, database, document, keys, where)
	outcome.findings = append(outcome.findings, typedNodesRestatedFindings(t, where, restated, document)...)
	census, ruleOff = readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, where, false, census, ruleOff)...)
	return outcome
}

// requireTypedNodesRestatedPremise fails the test unless rows, the read after the deferred
// version's commit, holds what that version's own write states with no row: the check it adds
// live, serving the first requirement; the check it removes gone, its serves retracted; and the
// second check serving the second requirement and not the first. Without it the arm would prove
// nothing of the version after it.
func requireTypedNodesRestatedPremise(t *testing.T, rows docs.StoreRowsForTest, document typedNodesDocument) {
	t.Helper()
	if findings := typedNodesStatesFindings(typedNodesRestatedDeferred, decodeTypedNodesRead(t, rows), document, []typedNodesState{
		{role: "the check the deferred version adds", id: typedNodesAdded, state: graphstore.StateLive, serves: []typedNodesServing{{"r-first", true}}},
		{role: "the check the deferred version removes", id: typedNodesRestored, state: graphstore.StateGone, serves: []typedNodesServing{{"r-first", false}}},
		{role: "the check whose serves the deferred version moves", id: typedNodesMoved, state: graphstore.StateLive,
			serves: []typedNodesServing{{"r-first", false}, {"r-second", true}}},
	}); len(findings) > 0 {
		t.Fatalf("the deferred version's write did not state what the arm starts from: %q", findings)
	}
}

// typedNodesRestatedFindings is every way rows, the read where names after the version the route
// wrote, falls short of what an indexing of each version in its own write would have left: the
// check the version removes gone, its serves retracted; the check it restores live, its serves
// asserted; and the check whose serves it moves back serving the first requirement and not the
// second.
func typedNodesRestatedFindings(t *testing.T, where string, rows docs.StoreRowsForTest, document typedNodesDocument) []string {
	t.Helper()
	return typedNodesStatesFindings(where, decodeTypedNodesRead(t, rows), document, []typedNodesState{
		{role: "the check the version removes", id: typedNodesAdded, state: graphstore.StateGone, serves: []typedNodesServing{{"r-first", false}}},
		{role: "the check the version restores", id: typedNodesRestored, state: graphstore.StateLive, serves: []typedNodesServing{{"r-first", true}}},
		{role: "the check whose serves the version moves back", id: typedNodesMoved, state: graphstore.StateLive,
			serves: []typedNodesServing{{"r-first", true}, {"r-second", false}}},
	})
}

// writeTypedNodesRestatedByEdit puts document's live text ahead of its latest version, deferred
// (putTypedNodesLiveTextAhead), and writes through POST /api/v1/artifacts/{id}/edits the version
// that removes the check the deferred version added, inserts again the check it removed, with the
// words and the serves it held, and retypes the second check with its serves back at the first
// requirement. The edit's own request indexes that version, before any reconciliation. It answers
// the version's number.
func writeTypedNodesRestatedByEdit(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument, deferred int) int {
	t.Helper()
	putTypedNodesLiveTextAhead(t, process, database, document)
	return writeTypedNodesEdit(t, process, database, document, deferred, []map[string]any{
		{"op": "delete", "block": typedNodesAdded},
		{"op": "insert", "after": "block:r-second", "markdown": typedNodesCheck(document.issue, document, typedNodesRestored, "r-first", typedNodesRestoredWords)},
		{"op": "retype", "block": typedNodesMoved, "type": "check", "attributes": map[string]any{
			"serves": []string{typedNodesPointer(document.issue, document, "r-first")}, "surface": "api", "run": "go test ./...",
		}},
	})
}

// writeTypedNodesEdit writes ops through the real edit route and answers the version it wrote,
// requiring that version's own request to have indexed it while the passes remain held.
func writeTypedNodesEdit(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument, deferred int, ops []map[string]any) int {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ops": ops})
	if err != nil {
		t.Fatalf("encode the edit of %s: %v", document.id, err)
	}
	answer := process.call(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits", string(body), http.StatusOK)
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer, &edited); err != nil || edited.Version == nil {
		t.Fatalf("the edit of %s wrote no version: %v: %s", document.id, err, answer)
	}
	if indexed := awaitTypedNodesRestated(t, database, document.id, deferred); indexed != edited.Version.Number {
		t.Fatalf("the block index of %s stands at version %d, where the edit wrote version %d", document.id, indexed, edited.Version.Number)
	}
	return edited.Version.Number
}

// writeTypedNodesRestatedBySettlement makes the same changes as writeTypedNodesRestatedByEdit in
// document's room, through a signed-in tab (dispatchProcess.openEditor), waits until the room holds
// them and no version since deferred stores them, and closes the tab, the last in the room, which
// settles it at once (docs' settleLastPeer): the settlement writes the version and indexes it in its
// own request, before any reconciliation. It answers the version's number.
//
// The changes give the room the first version's text again, block for block
// (typedNodesRestatedVersion), and GET /api/v1/artifacts/{id}/text answers unsettled false for a
// text some version stores, naming the newest such version (api's versionOfText): the first one,
// until a settlement stores the text again. So what says the room holds the changes unsettled is
// the version the route names standing before deferred, or unsettled where the text is no version's
// at all. A version after deferred that stores the text is a settlement that ran before the tab
// left, which the route names from then on, so the wait fails there at once; a room that never
// takes the changes fails it at Eventually's minute.
func writeTypedNodesRestatedBySettlement(t *testing.T, process *dispatchProcess, database *store.Store, document typedNodesDocument, deferred int) int {
	t.Helper()
	restored := typedNodesParsedBlock(t, typedNodesCheck(document.issue, document, typedNodesRestored, "r-first", typedNodesRestoredWords))
	moved := typedNodesParsedBlock(t, typedNodesCheck(document.issue, document, typedNodesMoved, "r-first", typedNodesMovedWords))
	editor := process.openEditor(t, document.id, process.documentText(t, document.id))
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		children := make([]*pmdoc.Node, 0, len(tree.Children)+1)
		for _, child := range tree.Children {
			switch child.ID() {
			case typedNodesAdded:
				continue
			case typedNodesMoved:
				child = moved
			}
			children = append(children, child)
			if child.ID() == "r-second" {
				children = append(children, restored)
			}
		}
		tree.Children = children
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("edit %s in its room: %v %v", document.id, err, changeErr)
	}
	what := fmt.Sprintf("the room of %s to hold the tab's edit, which no version since version %d stores", document.id, deferred)
	var last string
	testwait.Eventually(t, what, func() bool {
		var text struct {
			Markdown  string `json:"markdown"`
			Unsettled bool   `json:"unsettled"`
			Version   int    `json:"version"`
		}
		answer := process.call(t, http.MethodGet, "/api/v1/artifacts/"+document.id+"/text", "", http.StatusOK)
		if err := json.Unmarshal(answer, &text); err != nil {
			t.Fatalf("decode the text of %s: %v: %s", document.id, err, answer)
		}
		restoredHeld, addedHeld := strings.Contains(text.Markdown, typedNodesRestoredWords), strings.Contains(text.Markdown, typedNodesAddedWords)
		edited := restoredHeld && !addedHeld
		if read := fmt.Sprintf("unsettled %t, version %d, the restored check held %t, the removed check held %t", text.Unsettled, text.Version, restoredHeld, addedHeld); read != last {
			t.Logf("waiting for %s: %s", what, read)
			last = read
		}
		if edited && !text.Unsettled && text.Version > deferred {
			t.Fatalf("version %d of %s stores the tab's edit while the tab is still in the room, so the tab's leaving settles nothing:\n%s", text.Version, document.id, process.Output.String())
		}
		return edited && (text.Unsettled || text.Version < deferred)
	})
	editor.Close()
	return awaitTypedNodesRestated(t, database, document.id, deferred)
}

// typedNodesParsedBlock is the one block markdown holds, read as the editor reads a block it
// makes, every block of it with an id.
func typedNodesParsedBlock(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil || len(tree.Children) != 1 {
		t.Fatalf("read the block %q: %v", markdown, err)
	}
	pmdoc.EnsureBlockIDs(tree)
	return tree.Children[0]
}

// awaitTypedNodesRestated waits for a version of the document artifactID above deferred to be
// written and for its block index and the store's statement of it to stand at that version, which
// only the version's own request indexes while every pass of the block index is held, and answers
// its number.
func awaitTypedNodesRestated(t *testing.T, database *store.Store, artifactID string, deferred int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a version of %s after version %d, indexed in its own request", artifactID, deferred), func() (int, bool) {
		var latest int
		var indexed, stated *int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select max(v.number) from artifact_versions v where v.artifact_id = b.artifact_id and v.markdown is not null),
			       b.version, b.store_version
			from document_block_versions b where b.artifact_id = $1::uuid
		`, artifactID).Scan(&latest, &indexed, &stated); err != nil {
			t.Fatalf("read the versions of %s: %v", artifactID, err)
		}
		return latest, latest > deferred && indexed != nil && *indexed == latest && stated != nil && *stated == latest
	})
}

// typedNodesRetypedVersion is a version of 2,001 blocks of the retyped decision's document: a
// requirement every version keeps, then the block d-retyped as a block of typ, a decision or a
// requirement, or no such block where typ is "", then a bullet list that brings it to the block
// count (typedNodesFilled).
func typedNodesRetypedVersion(t *testing.T, typ string) string {
	t.Helper()
	head := ":::requirement{#r-kept}\nThe requirement every version keeps.\n:::\n\n"
	if typ != "" {
		head += ":::" + typ + "{#" + typedNodesRetyped + "}\n" + typedNodesRetypedWords + "\n:::\n\n"
	}
	return typedNodesFilled(t, head, typedNodesBound+1)
}

// runTypedNodesRetypedArm runs the arm of a decision a deferred version retypes, and answers what
// it found. It starts this build on a database of its own with every pass that indexes a
// document's blocks held (startTypedNodesArm) and writes three deferred versions, before any
// reconciliation: the first holds the decision d-retyped, whose node the typed-node pass writes
// with no in_document; the second retypes it to a requirement; the third removes it. At the third
// version's commit the block's node must be gone, its in_document and its part_of standing and
// every other relation out of it retracted, as the removal of a requirement leaves it
// (typedNodesRetypedFindings), and the census must read no difference while the document owes its
// block index; once the reconciliation indexes the third version, the census must read no
// difference, no owed document and nothing left out.
func runTypedNodesRetypedArm(t *testing.T) typedNodesOutcome {
	t.Helper()
	database, process, restart, issue := startTypedNodesArm(t)
	blocks := typedNodesBound + 1
	var outcome typedNodesOutcome
	document, first := uploadTypedNodesDocument(t, process, issue, typedNodesRetypedVersion(t, "decision"))
	document.issue = issue
	requireTypedNodesPath(t, process, database, document.id, first, blocks)
	key := typedNodesBlockKey(document, typedNodesRetyped)
	if decided := decodeTypedNodesRead(t, readTypedNodeRows(t, database, document, []docs.StoreNodeKey{key}, "after the decision's version")); decided.nodes[key].Supertag != refs.DecisionSupertag {
		t.Fatalf("after the first version the store holds %+v of %s, want the decision's node", decided.nodes[key], key.ID)
	}
	_, retyped := uploadTypedNodesDocument(t, process, issue, typedNodesRetypedVersion(t, "requirement"))
	requireTypedNodesPath(t, process, database, document.id, retyped, blocks)
	_, removed := uploadTypedNodesDocument(t, process, issue, typedNodesRetypedVersion(t, ""))
	requireTypedNodesPath(t, process, database, document.id, removed, blocks)
	rows := readTypedNodeRows(t, database, document, []docs.StoreNodeKey{key}, typedNodesRetypedRemoved)
	outcome.findings = append(outcome.findings, typedNodesRetypedFindings(t, typedNodesRetypedRemoved, rows, document, key)...)
	census, ruleOff := readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesRetypedRemoved, true, census, ruleOff)...)
	restart()
	awaitTypedNodesIndexed(t, database, document.id, removed)
	census, ruleOff = readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesRetypedIndexed, false, census, ruleOff)...)
	return outcome
}

// typedNodesRetypedFindings is every way rows, the read where names, falls short of the removal of
// the retyped decision's block, whose node key names: the node gone, its in_document and its
// part_of standing, and every other relation out of it retracted.
func typedNodesRetypedFindings(t *testing.T, where string, rows docs.StoreRowsForTest, document typedNodesDocument, key docs.StoreNodeKey) []string {
	t.Helper()
	read := decodeTypedNodesRead(t, rows)
	name := "the retyped decision " + key.ID
	var findings []string
	switch node, held := read.nodes[key]; {
	case !held:
		findings = append(findings, fmt.Sprintf("%s: no node of %s", where, name))
	case node.State != graphstore.StateGone:
		findings = append(findings, fmt.Sprintf("%s: %s is %s, not gone", where, name, node.State))
	}
	documentNode := docs.StoreNodeKey{Kind: graphstore.KindArtifact, ID: document.ref}
	if members := read.out(key, refs.TupleInDocument); len(members) != 1 || members[0].ToKind != documentNode.Kind || members[0].ToID != documentNode.ID {
		findings = append(findings, fmt.Sprintf("%s: %s states the in_document %+v, want its one membership of %+v, which its removal keeps", where, name, members, documentNode))
	}
	if parents := read.out(key, graphstore.TuplePartOf); len(parents) != 1 {
		findings = append(findings, fmt.Sprintf("%s: %s states the part_of %+v, want the one its removal keeps", where, name, parents))
	}
	for _, tuple := range read.out(key, "") {
		if tuple.Kind != refs.TupleInDocument && tuple.Kind != graphstore.TuplePartOf {
			findings = append(findings, fmt.Sprintf("%s: the %s tuple from %s to %s/%s stays asserted", where, tuple.Kind, name, tuple.ToKind, tuple.ToID))
		}
	}
	return findings
}

// runTypedNodesDroppedArm adds a decision and its reading in a deferred version, with no block
// rows or memberships, standing as shape says, then removes the decision (and its reading), or
// only the reading, through the edit route before reconciliation. The held block-index and forms
// passes keep the deferred version unpaid; the indexed-version-history assertion below proves
// neither indexed it first. The room's live text also stays ahead through the edit.
// Every arm requires the removed nodes gone under their stored supertags, their placement kept,
// the decision's removed ties retracted, a decision that held the removed one live, and a clean
// census once the edit pays the index debt.
func runTypedNodesDroppedArm(t *testing.T, block string, shape typedNodesDroppedShape) typedNodesOutcome {
	t.Helper()
	database, process, restart, issue := startTypedNodesArm(t)
	blocks := typedNodesBound + 1
	head := ":::requirement{#r-kept}\nThe requirement the decision shapes.\n:::\n\n"
	document, first := uploadTypedNodesDocument(t, process, issue, typedNodesFilled(t, head, blocks))
	document.issue = issue
	requireTypedNodesPath(t, process, database, document.id, first, blocks)
	restart()
	awaitTypedNodesIndexed(t, database, document.id, first)
	holdTypedNodesPasses(t, database, process)

	decision := typedNodesBlockKey(document, typedNodesDroppedDecision)
	reading := typedNodesBlockKey(document, typedNodesDroppedReading)
	outer := typedNodesBlockKey(document, typedNodesDroppedOuter)
	documentNode := docs.StoreNodeKey{Kind: graphstore.KindArtifact, ID: document.ref}
	keys := []docs.StoreNodeKey{decision, reading}
	type placedNode struct {
		key      docs.StoreNodeKey
		supertag string
		parent   docs.StoreNodeKey
	}
	type nodeTie struct {
		key  docs.StoreNodeKey
		kind string
	}
	placed := []placedNode{
		{decision, refs.DecisionSupertag, documentNode},
		{reading, refs.ReadingSupertag, decision},
	}
	ties := []nodeTie{{decision, refs.TupleShaped}, {decision, graphstore.TupleDecidedBy}, {reading, graphstore.TupleAuthoredBy}}
	tieCount := 1
	dropDecision := block == typedNodesDroppedDecision
	where := "after the edit route removes the deferred reading"
	isRemoved := func(key docs.StoreNodeKey) bool { return key == reading || dropDecision && key == decision }
	decisionState := graphstore.StateLive
	if dropDecision {
		where = "after the edit route removes the deferred decision"
		decisionState = graphstore.StateGone
	}
	states := []typedNodesState{
		{role: "the deferred decision", id: typedNodesDroppedDecision, state: decisionState},
		{role: "the deferred reading", id: typedNodesDroppedReading, state: graphstore.StateGone},
	}
	const decisionStart = "::::decision{#" + typedNodesDroppedDecision
	const decisionEnd = "}\nThe decision a deferred version adds.\n\n:::reading{#" + typedNodesDroppedReading + "}\nThe reading of that decision.\n:::\n::::\n"
	var unkeyableAuthor bool
	var readDecisionParent func(docs.StoreRowsForTest) docs.StoreNodeKey
	switch shape {
	case typedNodesDroppedAtTop:
		head += decisionStart + " shaped=\"" + typedNodesPointer(issue, document, "r-kept") + "\"" + decisionEnd + "\n"
	case typedNodesDroppedInQuote:
		head += "> " + strings.ReplaceAll(strings.TrimSuffix(decisionStart+decisionEnd, "\n"), "\n", "\n> ") + "\n\n"
		unkeyableAuthor, tieCount = true, 0
		readDecisionParent = func(beforeRows docs.StoreRowsForTest) docs.StoreNodeKey {
			placement := placeTypedNodes(document.ref, typedNodesServed(t, process, document.id))
			container := placement.parent[typedNodesDroppedDecision]
			if placement.types[container] != "blockquote" || placement.parent[typedNodesDroppedReading] != typedNodesDroppedDecision {
				t.Fatalf("the nested fixture places the decision under %s (%s) and its reading under %s, want a blockquote and that decision",
					container, placement.types[container], placement.parent[typedNodesDroppedReading])
			}
			parent := typedNodesBlockKey(document, container)
			containerRows := readTypedNodeRows(t, database, document, []docs.StoreNodeKey{parent}, typedNodesRestatedDeferred)
			containerRead := decodeTypedNodesRead(t, containerRows)
			members := containerRead.out(parent, refs.TupleInDocument)
			if node, held := containerRead.nodes[parent]; !held || node.State != graphstore.StateLive || node.Supertag != refs.BlockSupertag ||
				len(members) != 1 || members[0].ToKind != graphstore.KindArtifact || members[0].ToID != document.ref {
				t.Fatalf("the deferred blockquote has node %+v and memberships %+v, want a live block member of %s", node, members, document.ref)
			}
			for _, rows := range []docs.StoreRowsForTest{beforeRows, containerRows} {
				if len(rows.Blocks)+len(rows.Texts)+len(rows.Refs) != 0 {
					t.Fatalf("the deferred nested decision, reading or blockquote already has projection rows: %s", typedNodesJSON(rows))
				}
			}
			return parent
		}
	case typedNodesDroppedInDecision:
		head += ":::::decision{#" + typedNodesDroppedOuter + "}\nThe decision that holds the one a deferred version adds.\n\n" + decisionStart + decisionEnd + ":::::\n\n"
		unkeyableAuthor, tieCount = true, 0
		keys = append(keys, outer)
		placed = append(placed, placedNode{outer, refs.DecisionSupertag, documentNode})
		ties = append(ties, nodeTie{outer, refs.TupleShaped}, nodeTie{outer, graphstore.TupleDecidedBy})
		states = append(states, typedNodesState{role: "the decision that holds the deferred decision", id: typedNodesDroppedOuter, state: graphstore.StateLive})
		readDecisionParent = func(beforeRows docs.StoreRowsForTest) docs.StoreNodeKey {
			placement := placeTypedNodes(document.ref, typedNodesServed(t, process, document.id))
			if placement.parent[typedNodesDroppedDecision] != typedNodesDroppedOuter || placement.types[typedNodesDroppedOuter] != "decision" ||
				placement.parent[typedNodesDroppedOuter] != "" || placement.parent[typedNodesDroppedReading] != typedNodesDroppedDecision {
				t.Fatalf("the nested fixture places the decision under %q (%s), that block under %q and the reading under %q, want the outer decision at the document's top and the decision",
					placement.parent[typedNodesDroppedDecision], placement.types[typedNodesDroppedOuter], placement.parent[typedNodesDroppedOuter], placement.parent[typedNodesDroppedReading])
			}
			if len(beforeRows.Texts)+len(beforeRows.Refs) != 0 {
				t.Fatalf("the deferred decisions or reading already have projection rows: %s", typedNodesJSON(beforeRows))
			}
			return outer
		}
	}
	var deferred int
	if unkeyableAuthor {
		body := typedNodesUploadBody(t, process, issue, typedNodesFilled(t, head, blocks))
		// A session id has no length bound, but its author node must fit the store's key.
		// This real upload therefore proves no keyable author and writes no decided_by row.
		body["actor"] = model.Actor{Kind: "session", ID: strings.Repeat("s", graphstore.MaxAddressBytes+1)}
		answer := process.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", censusBody(t, body), agentBearer())
		if answer.status != http.StatusCreated {
			t.Fatalf("upload the nested decision without a keyable author: %s", answer)
		}
		_, deferred = decodeTypedNodesUpload(t, answer)
	} else {
		_, deferred = uploadTypedNodesDocument(t, process, issue, typedNodesFilled(t, head, blocks))
	}
	requireTypedNodesPath(t, process, database, document.id, deferred, blocks)
	beforeRows := readTypedNodeRows(t, database, document, keys, typedNodesRestatedDeferred)
	before := decodeTypedNodesRead(t, beforeRows)
	if len(beforeRows.Blocks) != 0 {
		t.Fatalf("the deferred typed blocks already have block rows: %s", beforeRows.Blocks)
	}
	if readDecisionParent != nil {
		placed[0].parent = readDecisionParent(beforeRows)
	}
	for _, want := range placed {
		node, held := before.nodes[want.key]
		if !held || node.State != graphstore.StateLive || node.Supertag != want.supertag {
			t.Fatalf("the deferred write left %+v of %s, want a live %s node", node, want.key.ID, want.supertag)
		}
		parents := before.out(want.key, graphstore.TuplePartOf)
		if len(parents) != 1 || parents[0].ToKind != want.parent.Kind || parents[0].ToID != want.parent.ID || len(before.out(want.key, refs.TupleInDocument)) != 0 {
			t.Fatalf("the deferred node %s has parents %+v and memberships %+v, want only part_of %+v",
				want.key.ID, parents, before.out(want.key, refs.TupleInDocument), want.parent)
		}
	}
	for _, tie := range ties {
		if held := before.out(tie.key, tie.kind); len(held) != tieCount {
			t.Fatalf("the deferred node %s has %s %+v, want %d relations before removal", tie.key.ID, tie.kind, held, tieCount)
		}
	}
	var outcome typedNodesOutcome
	census, ruleOff := readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, typedNodesRestatedDeferred, true, census, ruleOff)...)

	putTypedNodesLiveTextAhead(t, process, database, document)
	requireTypedNodesPath(t, process, database, document.id, deferred, blocks)
	wantRows := 0
	for _, key := range keys {
		if !isRemoved(key) {
			wantRows++
		}
	}
	number := writeTypedNodesEdit(t, process, database, document, deferred, []map[string]any{{"op": "delete", "block": block}})
	if number != deferred+1 {
		t.Fatalf("the edit wrote version %d after deferred version %d, want its immediate successor", number, deferred)
	}
	var paidFirst bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1::uuid and version = $2)
	`, document.id, deferred).Scan(&paidFirst); err != nil {
		t.Fatalf("read whether the edit indexed deferred version %d first: %v", deferred, err)
	}
	if paidFirst {
		t.Fatalf("the edit indexed deferred version %d before removing %s; its rows would conceal a missed rowless removal", deferred, block)
	}
	rows := readTypedNodeRows(t, database, document, keys, where)
	after := decodeTypedNodesRead(t, rows)
	outcome.findings = append(outcome.findings, typedNodesStatesFindings(where, after, document, states)...)
	if len(rows.Blocks) != wantRows {
		outcome.findings = append(outcome.findings, fmt.Sprintf("%s: the deferred typed blocks have %d block rows, want %d", where, len(rows.Blocks), wantRows))
	}
	for _, key := range keys {
		if node, held := after.nodes[key]; held && node.Supertag != before.nodes[key].Supertag {
			outcome.findings = append(outcome.findings, fmt.Sprintf("%s: %s has supertag %s, want its stored %s", where, key.ID, node.Supertag, before.nodes[key].Supertag))
		}
		removed := isRemoved(key)
		if removed && len(after.out(key, refs.TupleInDocument)) != 0 {
			outcome.findings = append(outcome.findings, fmt.Sprintf("%s: the removed node %s acquired an in_document", where, key.ID))
		}
		if parents := after.out(key, graphstore.TuplePartOf); removed && (len(parents) != 1 || relationOf(parents[0]) != relationOf(before.out(key, graphstore.TuplePartOf)[0])) {
			outcome.findings = append(outcome.findings, fmt.Sprintf("%s: the removed node %s has part_of %+v, want its one stored placement", where, key.ID, parents))
		}
		for _, tuple := range before.out(key, "") {
			// Removal keeps placement and the reading's authored_by, as the ordinary path does;
			// the decision's shaped and decided_by leave with their block_refs rows.
			want := !removed || tuple.Kind == graphstore.TuplePartOf || tuple.Kind == graphstore.TupleAuthoredBy
			if after.stands(tuple) != want {
				outcome.findings = append(outcome.findings, fmt.Sprintf("%s: %s stands %s, want %s",
					where, relationOf(tuple), assertedText(after.stands(tuple)), assertedText(want)))
			}
		}
	}
	census, ruleOff = readTypedNodesCensus(t, database, "", nil)
	outcome.findings = append(outcome.findings, typedNodesCensusFindings(t, database, document, where, false, census, ruleOff)...)
	return outcome
}
