package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/itemwriters"
)

// itemRowCallersTransaction is why a writer that runs inside another writer's transaction has no
// row of the lock table (itemRowLockTable, item_row_owner_lock_test.go): the caller's transaction
// holds the owner, so a row there would prove the caller's lock and say nothing about the callee.
const itemRowCallersTransaction = "runs inside another writer's transaction, which already holds " +
	"the owner, so a row of the lock table would prove the caller's lock and say nothing about " +
	"the callee. Covering it costs driving its caller - a version write and the settlement behind " +
	"it, or the block-index tick - and then telling the callee's statement from its caller's, " +
	"which one call on one backend does not tell"

// itemRowNoOwnerLock is why a writer that takes no owner lock has no row: there is nothing for it
// to wait for, and the census entry says why it takes none.
const itemRowNoOwnerLock = "takes no owner lock at all, which is its census entry's exception: " +
	"there is nothing for it to wait for, and a row asserting that it does not wait would prove " +
	"the exception rather than the rule"

// itemRowLockNoRow is the lock table's gap map: every writer of the census that the lock table
// (itemRowLockTable, item_row_owner_lock_test.go) does not drive, with why it has no row.
// Together with itemRowLockTable it accounts for the census exactly, which
// TestTheLockTablePlacesEveryWriterTheCensusNames holds it to: a writer of an item row added
// tomorrow is a row of that table, or it is named here with what its row would cost - the fixture
// it needs - and either way nobody has to read the table to find out which writers it left out.
var itemRowLockNoRow = map[string]map[string]string{
	// Writers whose statements run in a transaction some other writer opened and locked.
	"internal/dispatch/api/comment_actions.go": {"recordOrphanedCommentAnchor": itemRowCallersTransaction},
	"internal/dispatch/api/comment_create.go":  {"queueCommentRow": itemRowCallersTransaction},
	"internal/dispatch/api/post_history.go":    {"queueDeletedPostSettlement": itemRowCallersTransaction},
	"internal/dispatch/docs/anchor_refresh.go": {"refreshAnchors": itemRowCallersTransaction},
	"internal/dispatch/docs/approval_ask.go":   {"rewriteApprovalAsk": itemRowCallersTransaction},
	"internal/dispatch/docs/ask_blocks.go": {
		"createAskBlock":     itemRowCallersTransaction,
		"reconcileAskBlocks": itemRowCallersTransaction,
	},
	"internal/dispatch/docs/decision_restore.go": {
		"moveRows": "runs in the decisions step's restore of one issue, a background pass no " +
			"request makes; its lock-step driver holds the restore behind the issue's owner lock " +
			"(docs' TestTheDecisionsStepsWritersTakeTheStoreLockOrder)",
	},
	"internal/dispatch/graphcensus/backfill_asks.go": {
		"writeAskBatch": "a boot pass of graphcensus.Backfill, no request's; its lock-step test " +
			"holds it behind both owners' locks (graphcensus' " +
			"TestTheAskBatchesTakeEveryOwnerRowBeforeTheirRows)",
	},
	"internal/dispatch/refs/comment_nodes.go": {"Queue": itemRowCallersTransaction},
	"internal/dispatch/refs/item_blocks.go": {
		"clearItemWindowsOwed": itemRowCallersTransaction,
		"markItemBlocksOwed":   itemRowCallersTransaction,
		"queueBlockRefs":       itemRowCallersTransaction,
		"queueBlocks":          itemRowCallersTransaction,
		"queueRecordIndexed":   itemRowCallersTransaction,
		"queueStateLock":       itemRowCallersTransaction,
		"TombstoneItem":        itemRowCallersTransaction,
	},
	"internal/dispatch/refs/refs.go": {"queueStamp": itemRowCallersTransaction},

	// Writers that take no owner lock, each by its census entry's own exception.
	"cmd/dispatch-seed/inbox_reader.go": {
		"writeInboxReader":         itemRowNoOwnerLock,
		"writeReaderConversations": itemRowNoOwnerLock,
	},
	"cmd/dispatch-seed/write_items.go": {
		"writeAsks":     itemRowNoOwnerLock,
		"writeComments": itemRowNoOwnerLock,
		"writeMessages": itemRowNoOwnerLock,
	},
	"cmd/event-jobs/codesurvival.go":       {"Error": itemRowNoOwnerLock},
	"cmd/event-jobs/codesurvival_store.go": {"insert": itemRowNoOwnerLock},
	"cmd/event-jobs/gitfacts_store.go":     {"insert": itemRowNoOwnerLock},
	"going/eval/write.go": {
		"writeEvalAsks": itemRowNoOwnerLock,
		"writeComment":  itemRowNoOwnerLock,
		"writeMessages": itemRowNoOwnerLock,
	},
	"internal/dispatch/api/broadcasts.go":          {"writeBroadcast": itemRowNoOwnerLock},
	"internal/dispatch/docs/decided_wording.go":    {"restoreWordings": itemRowCallersTransaction},
	"internal/dispatch/api/relay_intent.go":        {"intentClaimMirrorSQL": itemRowNoOwnerLock},
	"internal/dispatch/outbox/intents_adoption.go": {"adoptAttempt": itemRowNoOwnerLock},
	"internal/cipher/natshold/store.go": {
		"DeleteCohort": itemRowNoOwnerLock,
		"Move":         itemRowNoOwnerLock,
		"PutCutover":   itemRowNoOwnerLock,
		"PutRecord":    itemRowNoOwnerLock,
		"Restore":      itemRowNoOwnerLock,
	},
	"internal/dispatch/store/cmd/baseline/cut.go": {
		"freezeVarying":    itemRowNoOwnerLock,
		"recomputeVarying": itemRowNoOwnerLock,
	},
	"internal/pgmigrate/baseline.go": {
		"RecordBaseline": itemRowNoOwnerLock,
	},
	"internal/pgmigrate/identity.go": {
		"Record":     itemRowNoOwnerLock,
		"writeFixes": itemRowNoOwnerLock,
	},
	"internal/pgmigrate/pgmigratetest/identity.go": {
		"CheckVersionsOfAnEarlierRunner": itemRowNoOwnerLock,
		"RunIdentityChecks":              itemRowNoOwnerLock,
	},
	"internal/dispatch/hnswfreeze/freezetest/scenarios.go": {"makeTable": itemRowNoOwnerLock},
	"internal/dispatch/indexupkeep/upkeeptest/cases.go": {
		"caseB":     itemRowNoOwnerLock,
		"caseC":     itemRowNoOwnerLock,
		"grow":      itemRowNoOwnerLock,
		"makeTable": itemRowNoOwnerLock,
	},
	"internal/dispatch/indexupkeep/upkeeptest/cases_guards.go":  {"caseE": itemRowNoOwnerLock},
	"internal/dispatch/indexupkeep/upkeeptest/cases_release.go": {"caseG": itemRowNoOwnerLock, "deadlockRun": itemRowNoOwnerLock},
	"internal/dispatch/indexupkeep/upkeeptest/cases_tools.go":   {"consumeXIDs": itemRowNoOwnerLock},
	"internal/dispatch/refs/rebuild.go": {
		"RebuildAll": itemRowNoOwnerLock,
		// The drain's settle runs under the owner lock the drain took for the row it settles.
		"settleOwedStatement": itemRowCallersTransaction,
	},
	"internal/dispatch/store/cursor_fill.go":                {"batch": itemRowNoOwnerLock},
	"internal/dispatch/store/meaning_vectors_partitions.go": {"attachMeaningVectorPartitionInTx": itemRowNoOwnerLock},
}

// TestTheLockTablePlacesEveryWriterTheCensusNames holds the lock table and the census to each
// other. The census names every writer of an item row (itemwriters.ItemRowWriters, which the
// code-rule analyzer itemwriters holds to the module's writers); the lock table
// (itemRowLockTable, item_row_owner_lock_test.go) drives the ones a server runs in a transaction
// of their own, and itemRowLockNoRow names the rest with why they have none. Three things red
// here:
//
//   - a row naming a writer no census entry holds, which is a function renamed or taken out on
//     one side alone, leaving a row that drives something the census does not call a writer;
//   - a writer the census names that is on no row and in no gap, which is the serving writer
//     added to the census and not to the lock table - the stale table this check exists to
//     prevent;
//   - a writer both driven and excused, where the two lists disagree about what was paid for.
//
// It reads names alone and needs no database, as the census does: what the rows prove about locks
// is TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites's half.
func TestTheLockTablePlacesEveryWriterTheCensusNames(t *testing.T) {
	t.Parallel()
	placed := map[string]string{}
	var unknown, twice []string
	place := func(file, function, where string) {
		writer := file + " " + function
		if _, named := itemwriters.ItemRowWriters[file][function]; !named {
			unknown = append(unknown, writer+" ("+where+")")
		}
		if already, repeated := placed[writer]; repeated {
			twice = append(twice, writer+" ("+already+" and "+where+")")
			return
		}
		placed[writer] = where
	}
	for _, row := range itemRowLockTable {
		place(row.file, row.function, "the row "+row.name)
	}
	for file, functions := range itemRowLockNoRow {
		for function := range functions {
			place(file, function, "itemRowLockNoRow")
		}
	}
	slices.Sort(unknown)
	if len(unknown) > 0 {
		t.Errorf("the lock table or its gap map names a writer the census does not (itemwriters.ItemRowWriters):\n\t%s\n"+
			"A writer is spelled there as the census spells it, the path within the module and the "+
			"function. Rename it on both sides, or take it out of both.", strings.Join(unknown, "\n\t"))
	}
	slices.Sort(twice)
	if len(twice) > 0 {
		t.Errorf("a writer is both driven by a row and excused from having one:\n\t%s\n"+
			"Each writer is placed once: drive it, or say why it has no row.", strings.Join(twice, "\n\t"))
	}
	var unplaced []string
	for file, functions := range itemwriters.ItemRowWriters {
		for function := range functions {
			if _, found := placed[file+" "+function]; !found {
				unplaced = append(unplaced, file+" "+function)
			}
		}
	}
	slices.Sort(unplaced)
	if len(unplaced) > 0 {
		t.Errorf("a writer of an item row is on no row of the lock table and in no gap of it:\n\t%s\n"+
			"A writer a server runs gets a row of its own in itemRowLockTable, which holds it behind "+
			"the owner lock of the row it writes. One that cannot have a row yet goes in "+
			"itemRowLockNoRow with why - the fixture its row would cost, or the caller whose "+
			"transaction it runs in - so that what the lock table leaves out is read off its gap map "+
			"rather than counted against the census.", strings.Join(unplaced, "\n\t"))
	}
}
