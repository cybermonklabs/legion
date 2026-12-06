package textcheck

import (
	"go/ast"
	"go/types"
	"testing"
)

// newsLedgerUses is each reader and writer of the record of what each agent took of the approved
// design (design_news_told), by the package that declares it: the store's writes and its one read,
// the one rule of what each agent is owed, the holder of an agent's step, what a start carries to a
// claim, what a send tells, and the fold of a confirmed delivery's credit and of each copy of it a
// fresh agent's record inherited.
var newsLedgerUses = map[string][]string{
	modulePath + "/internal/record": {"BaselineTold", "BaselineAgentTold", "RaiseTold", "FillTold", "SettleOpening", "CloseOpenings", "TreeTold",
		"OwedNews", "PhaseHolder"},
	modulePath + "/internal/daemon": {"owedToClaim", "readNewsAtSend"},
	modulePath + "/internal/store":  {"foldDesignNews", "foldInheritedNews"},
}

// newsLedgerReaders is every non-test function of the daemon that calls one of newsLedgerUses, with
// how many times it does and the behaviour tests that hold which agent's record it reads or writes.
// Each agent owns its own record, so each such call names its agent; a call this list does not
// hold fails the test, so a new one is decided, and named with the test that holds it, rather than
// reading or crediting another agent's record by chance.
var newsLedgerReaders = map[readerSite]inventoryReader{
	{file: "internal/admit/admit.go", fn: "Admission.readmit"}: {calls: 1, tests: []string{
		"TestAHandedOverChildCarriesItsPhaseGateAndPullRequest"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.designChanges"}: {calls: 2, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.settleNews"}: {calls: 3, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.newsForStart"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.owedToClaim"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestAnAcceptingMembersNewsIsCreditedToItsAcceptingAgentAlone",
		"TestAnAgentThatMovesToAnotherTaskBeforeItsNewsIsToldItThere"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.mergerNewsUnrecorded"}: {calls: 1, tests: []string{
		"TestTheMergersStartWaitsWhileItsMembersChangeSetIsUnrecorded"}},
	{file: "internal/daemon/design_news.go", fn: "workflowRuntime.queueOwedDesignNews"}: {calls: 1, tests: []string{
		"TestTheSweepQueuesTheReconcileOfATreeOwedNewsAndOfNoOther"}},
	{file: "internal/daemon/design_news_send.go", fn: "renderNews"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestARetriedAgentCarriesItsNews"}},
	{file: "internal/daemon/design_news_send.go", fn: "readNewsTree"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestARetriedAgentCarriesItsNews"}},
	{file: "internal/daemon/design_news_send.go", fn: "readTreeMembers"}: {calls: 1, tests: []string{
		"TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.settleHeldOpening"}: {calls: 1, tests: []string{
		"TestWorkHoldOpeningStartsRetryTellsTheOpeningOnceToAHolderOfANewPhase",
		"TestWorkHoldOpeningStartGoesBeforeAPhaseStartBehindAnOperatorsTaskWithTheNews",
		"TestWorkHoldPhaseStartWithNoOpeningStartQueuedGivesTheOpeningsSentences"}},
	{file: "internal/record/design_news_store.go", fn: "TreeNewsFacts"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestTheMarkOfARecordsOpeningOrdersItsLastWrite"}},
	{file: "internal/record/news_holders.go", fn: "NewsClaims.HolderOf"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestAnAcceptingMembersNewsIsCreditedToItsAcceptingAgentAlone"}},
	{file: "internal/store/design_news_told.go", fn: "settleDesignNews"}: {calls: 2, tests: []string{
		"TestAConfirmationRaisesOnlyTheRecordOfItsOwnAgent", "TestTheDesignNewsMigrationGivesEachHolderRowItsPhaseHoldersAgent",
		"TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask", "TestTheMarkOfARecordsOpeningOrdersItsLastWrite"}},
	{file: "internal/workflow/engine.go", fn: "Engine.queueMovedNews"}: {calls: 1, tests: []string{
		"TestAMoveIntoAcceptingOfAnOwedMemberQueuesTheReconcile"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 3, tests: []string{
		"TestEachOpenStepSettlesTheOpeningOfItsOwnAgent", "TestAnOpeningGoesAsNewsToAnOwedReviewerAndAsTheMessageWithTheClauseToAnUnowedChild"}},
	{file: "internal/workflow/gate.go", fn: "Engine.settleChildArchitectOpenings"}: {calls: 1, tests: []string{
		"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt"}},
	{file: "internal/workflow/gate.go", fn: "Engine.putGateTold"}: {calls: 1, tests: []string{
		"TestTheFirstOpeningAndEachFirstEntryTakeTheApprovedVersionsAsTheirBaseline"}},
	{file: "internal/workflow/gate.go", fn: "Engine.newsDue"}: {calls: 1, tests: []string{
		"TestHashGateFollowsDispatchApprovalVerdict"}},
	{file: "internal/workflow/steps.go", fn: "Engine.baselineTold"}: {calls: 1, tests: []string{
		"TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask", "TestAnAgentThatComesBackToItsTaskIsToldWhatItNeverTook"}},
	{file: "internal/workflow/work_hold.go", fn: "Engine.readHeldOpening"}: {calls: 1, tests: []string{
		"TestWorkHoldOpeningOwesTheOpeningToAHolderOwedNewsThatIsNotLive",
		"TestWorkHoldOpeningStartGoesBeforeAPhaseStartBehindAnOperatorsTaskWithTheNews"}},
	{file: "internal/workflow/work_hold.go", fn: "Engine.heldOpeningMessage"}: {calls: 1, tests: []string{
		"TestWorkHoldOpeningOwesTheOpeningToAHolderOwedNewsThatIsNotLive",
		"TestWorkHoldOpeningStartGoesBeforeAPhaseStartBehindAnOperatorsTaskWithTheNews"}},
	{file: "internal/workflow/work_hold.go", fn: "Engine.openHeldClaims"}: {calls: 1, tests: []string{
		"TestWorkHoldOpeningStartGoesBeforeAPhaseStartBehindAnOperatorsTask"}},
}

// The reader and writer list of the news record is complete. The daemon's non-test packages are
// loaded with their types from the module root, so a call is told by the function it calls (the
// package that declares it and its name, a method of record.Store and of record.Postgres alike)
// and not by its name alone. The test files are parsed for the test names the list points at.
func TestEveryReaderAndWriterOfTheNewsLedgerNamesItsAgent(t *testing.T) {
	t.Parallel()
	checkReaderInventory(t, newsLedgerReaders, false, func(_ readerSite, info *types.Info, node ast.Node) bool {
		return usesNewsLedger(info, node)
	}, inventoryWording{
		missing:  "%s's %s reads or writes the news record in this test's table and not in the source: remove the entry, or name the function that does now",
		count:    "%s's %s reads or writes the news record %d times, want the %d this test's table pins: decide whose record each new call names",
		noTest:   "%s's %s names no behaviour test: name the test that holds whose record it reads or writes",
		unlisted: "%s's %s reads or writes the news record %d times and is in no entry of this test's table: decide which agent's record it reads or writes, and write the site and the test that holds it here",
	})
}

// usesNewsLedger is whether node is a use of one of newsLedgerUses: an identifier the type checker
// resolves to that function or method of that package, a call of it or a method value alike.
func usesNewsLedger(info *types.Info, node ast.Node) bool {
	ident, ok := node.(*ast.Ident)
	if !ok {
		return false
	}
	used, ok := info.Uses[ident].(*types.Func)
	if !ok || used.Pkg() == nil {
		return false
	}
	for _, name := range newsLedgerUses[used.Pkg().Path()] {
		if used.Name() == name {
			return true
		}
	}
	return false
}
