package textcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
)

// runningStepsReaders is every non-test reader of an issue's running steps in the daemon: each
// function that reads record.Issue's Running, or calls its RunningAt, RunsAt, RolesAt, WorkerAt,
// StepOfClaimAgent or FirstOpenStep, or internal/workflow's OpenStepsOf, with how many times it
// does and the behaviour tests that hold what it does with what it reads. An issue of several
// tasks has several running steps, so each reader decides which
// of them it reads: all of them (a resume path reaches each running step's claim, OpenStepsOf), the
// ones at one phase (RunningAt), or the one a claim runs (StepOfClaimAgent). A reader
// of one role for the issue, record.Issue.StepRole, record.Issue.RoleAt or internal/workflow's
// OpenPhaseRole, would read one step of several, and a read of any of those names fails the test.
//
// A reader this list does not hold fails the test, so a new one is decided, and named with the test
// that holds it, rather than reading one step of several by chance.
var runningStepsReaders = map[readerSite]inventoryReader{
	// The selection of the repairs over phase workers, which names the worker of each open step of a
	// candidate (admit's phaseWorkersOf, over workflow.OpenStepWorkers).
	{file: "internal/admit/admit.go", fn: "phaseWorkerRoot"}: {calls: 1, tests: []string{
		"TestControllerTickNamesTheSilentIssues", "TestEachRepairStartsTheStepOfItsOwnClaimAndRow"}},
	// Whether a candidate of those repairs stands at an open step, the only one whose plan names its
	// workers, so the pass reads the plans of those candidates alone (admit's readSteps).
	{file: "internal/admit/admit.go", fn: "Admission.readSteps"}: {calls: 1, tests: []string{
		"TestAFactAsksAsManyStatementsWhateverNumberOfSlotsIsHeld", "TestEachRepairStartsTheStepOfItsOwnClaimAndRow"}},
	// The role of each running step of a member, of every task and not only of the task at the phase
	// the member stands in, that the stalled-tree notice gives the turn to.
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}: {calls: 1, tests: []string{"TestAWaitByDesignIsNeverToldAsAStall",
		"TestTheAdmissionReadsTheRunningDeploymentRole", "TestTheStalledTextGivesTheTurnToTheRoleOfEachRunningStep"}},
	{file: "internal/api/architect.go", fn: "server.taskOfAgent"}:    {calls: 1, tests: []string{"TestAWorkersMoveBackOfAPlanOfOneTaskNamesItsTask"}},
	{file: "internal/api/handoff_position.go", fn: "completingTask"}: {calls: 1, tests: []string{"TestACompletionsKeyNamesItsTasksPhase"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}: {calls: 1, tests: []string{
		"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine"}},
	// The held task of the step the retried claim runs (record.Issue.StepOfClaimAgent).
	{file: "internal/api/claimstart.go", fn: "server.heldTaskOfClaim"}: {calls: 1, tests: []string{
		"TestARetryOfAClaimRetriesTheHeldTaskOfItsStep", "TestARetryOfAClaimRetriesTheHeldTaskOfItsRole"}},
	{file: "internal/api/owed.go", fn: "owedBy"}: {calls: 1, tests: []string{
		"TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed"}},
	{file: "internal/daemon/issue_reads.go", fn: "issueRecords.implementing"}: {calls: 1, tests: []string{
		"TestAMissingPullRequestIsOfTheCompletingTask", "TestAHeldTaskIsNotToldItsPullRequestIsMissing"}},
	// The running step of the launching or supervised claim's token agent, not another agent of
	// the same review role, read once for the launch's head and base (reviewCommits) and for the
	// fence of each send (reviewHead). With no running step it follows the issue's head instead.
	{file: "internal/daemon/specs.go", fn: "workflowRuntime.recordedReviewPR"}: {calls: 1, tests: []string{
		"TestAReviewRoleReadsItsStepsTaskPullRequestHead", "TestAReviewersHeadIsThePullRequestHeadTheStoreRecords",
		"TestAReviewerPastItsStepReadsTheIssuesPullRequestHead", "TestAReviewersTurnInMergingRelaunchesAtTheIssuesNewHead"}},
	{file: "internal/daemon/workflow.go", fn: "workflowRuntime.phaseRole"}: {calls: 1, tests: []string{"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}: {calls: 1, tests: []string{
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 1, tests: []string{
		"TestProjectShowsARootsArchitectHandshake", "TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"}},
	{file: "internal/record/design_news.go", fn: "untold"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken"}},
	{file: "internal/record/design_news.go", fn: "newsRecords"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken", "TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken",
		"TestOwedNewsWeighsAMemberThatRunsNoStepOnEveryRecordOfItsAgents"}},
	{file: "internal/record/news_holders.go", fn: "NewsClaims.HoldsRecord"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/record/news_holders.go", fn: "PhaseHolder"}: {calls: 1, tests: []string{
		"TestOnlyAPhaseWorkerHoldsAMembersPhase", "TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	// The one running step that a start's own claim runs, chosen by that claim's worker (the rule
	// PhaseHolder names a step's holder by) and the plan task the start names: the step whose row
	// fences the start's entry, weighs a news-only start's claim, and holds the claim's queued task
	// to its entry at the send (StepRowOfClaim, the daemon's phaseHolds).
	{file: "internal/record/news_holders.go", fn: "StepRowOfClaim"}: {calls: 1, tests: []string{
		"TestTwoClaimsOfOneRoleAreEachToldAtTheirOwnStepsEntryAndTask", "TestTwoClaimsOfOneRoleEachStartAtTheirOwnStepsEntry",
		"TestPhaseHoldsAnswersFromTheIssuesCurrentPhase", "TestAJoinedStepIsHeldByTheWorkerOfItsOwnPlace"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardOwedAt"}: {calls: 1, tests: []string{
		"TestAMergeForwardAtTheImplementationStepAsksItsAgentAlone", "TestAnAskAtTheImplementationStepIsAskedAgainOnceTheTaskMovesOn"}},
	{file: "internal/record/record.go", fn: "IssueStanding"}:   {calls: 1, tests: []string{"TestTheIdleViewReadsEachRunningStep"}},
	{file: "internal/record/record.go", fn: "Issue.RunningAt"}: {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	{file: "internal/record/record.go", fn: "Issue.RunsAt"}: {calls: 1, tests: []string{
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused", "TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed"}},
	// The roles of the running steps at one phase, which the roles that work it read
	// (record.WorkingRoles).
	{file: "internal/record/record.go", fn: "Issue.RolesAt"}: {calls: 1, tests: []string{
		"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice", "TestASettlementTellsTheRoleOfTheStepAStopEnded"}},
	{file: "internal/record/record.go", fn: "Issue.WorkerAt"}: {calls: 1, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestTheBootPassBeforeAFactRefusesARunAFactLeftUncounted",
		"TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"}},
	{file: "internal/record/record.go", fn: "Issue.FirstOpenStep"}: {calls: 1, tests: []string{
		"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	{file: "internal/record/record.go", fn: "Issue.StepOfClaimAgent"}: {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	{file: "internal/record/record.go", fn: "Issue.StepIsOf"}:         {calls: 1, tests: []string{"TestAReportOfADeploymentRoleThatRunsNoStepThereMovesNothing"}},
	{file: "internal/record/store.go", fn: "scanIssue"}: {calls: 1, tests: []string{
		"TestAnIssueReadsEachOfItsRunningSteps", "TestAnIssueOfOneTaskReadsTheStepItStandsAtInEveryPhase"}},
	{file: "internal/record/store.go", fn: "WorkingRoles"}: {calls: 1, tests: []string{
		"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice", "TestArchitectUnchangedByAWorkersCompletionAtAdmitted",
		"TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask", "TestASettlementTellsTheRoleOfTheStepAStopEnded"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{"TestTheArchitectTaskOfEachShape"}},
	{file: "internal/workflow/catch_up.go", fn: "readyStep"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestArchitectUnchangedByAReadyWorkerOfAnIssueAtAdmitted"}},
	// The open step of the role whose task's row names the claim a ready is of, so where two tasks
	// each stand at a step of one role, each step's claim's ready is answered from its own step.
	{file: "internal/workflow/catch_up.go", fn: "readyStepOf"}: {calls: 1, tests: []string{
		"TestAReadyIsAnsweredFromTheRunOfTheClaimThatWorksTheStep", "TestAReadyWorkersResumeStartNamesTheClaimThatWorksTheStep"}},
	// The worker, the scope and the row of each open step, which the repairs over phase workers
	// read: admission's selection, the boot's resume and the silence repairs.
	{file: "internal/workflow/engine.go", fn: "OpenStepWorkers"}: {calls: 1, tests: []string{
		"TestEachRepairStartsTheStepOfItsOwnClaimAndRow", "TestThePhaseWorkerOwedTurnIsReadOffItsStepsRow"}},
	// The role of the moved task's own running step in the phase its copy stands in, which a move
	// back is sent by, and not the role of another task's step in that phase.
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}: {calls: 1, tests: []string{"TestArchitectUnchangedByABackwardMoveFromAdmitted",
		"TestABackwardMoveToStepNamesWhichStep", "TestADeploymentRoleMovesItsTaskBack", "TestABackwardMoveOfOneTaskReadsTheRoleOfItsOwnStep"}},
	// The start whose step waited for its agent and starts now, which reads the issue's running steps
	// again so its copy holds that step: every running step of the issue, read from the store.
	{file: "internal/workflow/effects.go", fn: "Engine.waitForAgent"}: {calls: 1, tests: []string{
		"TestAStepWaitsForItsAgentInAnotherTask", "TestAFreedAgentTakesTheStepThatWaitedLongest"}},
	// The running step of the scoped task where it stands after a move: a forward start's standing
	// already names the report of an earlier step of that task, and a return to an earlier step keeps
	// the failed later step's report. Another task's running step decides nothing.
	{file: "internal/workflow/effects.go", fn: "deploymentReportInStanding"}: {calls: 1, tests: []string{
		"TestEveryEarlierDeploymentStepReportReachesALaterStep", "TestADeploymentStepReportIsReplacedAfterAReturn",
		"TestEarlierDeploymentReportsKeepTheirTaskAndStep", "TestADeploymentRoleOfAnyTypeStartsAndReports"}},
	// The running steps of the issue a release of a hold starts again, read fresh after the hold's
	// task is released, so the restart reads the step of each task the release put back.
	{file: "internal/workflow/engine.go", fn: "Engine.retryPhaseAs"}: {calls: 1, tests: []string{"TestAnIssueHeldAtTheReleaseIsRetriedAsBefore"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1, tests: []string{
		"TestEveryPhaseHolderAndTheRootArchitectAreToldTheGateClosedAndOpened"}},
	{file: "internal/workflow/gate.go", fn: "acceptingStepAgent"}: {calls: 1, tests: []string{
		"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt",
		"TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent"}},
	{file: "internal/workflow/idle.go", fn: "IdleOpenSteps"}:      {calls: 1, tests: []string{"TestTheIdleReleaseTakesNoClaimOfARunningStep"}},
	{file: "internal/workflow/line.go", fn: "Engine.moveTask"}:    {calls: 2, tests: []string{"TestAMoveOfTheTaskSetsTheRoleOfItsStep"}},
	{file: "internal/workflow/line.go", fn: "Engine.readRunning"}: {calls: 1, tests: []string{"TestAParentHeldForItsChildrenIsReadAsOnTheOldLine"}},
	// The running steps of the issue a leave writes, and those the end of a next change with no pull
	// request writes: the ones the move of its last task left (to done at a leave, to verifying at the
	// change's end), read fresh by that move (moveTask), none for a task moved to done or left.
	{file: "internal/workflow/linger.go", fn: "Engine.endTasks"}: {calls: 2, tests: []string{
		"TestTheTaskPlaceAndThePhaseMoveInOneWrite", "TestAChangeWithNoPullRequestEndsWhenItsCheckPasses"}},
	// The task whose running step a role's agent holds, whose pull request a merge forward or a
	// conflict notice owed to that agent, or holding it, is read on (agentTask: holdSentWorker,
	// askAgain, owedAskClause, conflictNoticesAtLaunch).
	{file: "internal/workflow/merge_forward.go", fn: "agentTask"}: {calls: 1, tests: []string{
		"TestAConflictOfATaskOfAnotherRoleIsAskedForItsOwnPullRequest"}},
	// The role of a held task's own step at the phase the hold is from, which its held notice names
	// and a retry of its hold starts again, whatever other task works a step of the same phase, and
	// which a retry naming a claim reads past the refusal of a plan's own hold (Engine.retryOrEscalate).
	{file: "internal/workflow/plan_stop.go", fn: "heldStepRole"}: {calls: 1, tests: []string{
		"TestAFailedClaimOfOneRoleHoldsItsTaskAndTheTaskOfAnotherGoesOn", "TestACarriedRootResumesFromTheApprovedHeadAndTheHold",
		"TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks"}},
	{file: "internal/workflow/resume.go", fn: "Engine.suspendedPhaseOwners"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheBootsResumeReadsRoleForAndStartsNoArchitectAtAdmittedOrAccepting"}},
	// The suspended runs of the stored claims of the roles of the open steps, which the boot reads
	// before the rows and the plan its owners are named from.
	{file: "internal/workflow/resume.go", fn: "Engine.suspendedRuns"}: {calls: 1, tests: []string{
		"TestEachRepairStartsTheStepOfItsOwnClaimAndRow", "TestEachResumePathReachesEachRunningStep"}},
	// The running steps of the task whose branch the settled pull request is on, where its copy
	// stands (settlementReach, ownSteps).
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{
		"TestASettlementMovesNothingAndTellsTheThreeRoles", "TestASettlementTellsTheRoleOfTheStepAStopEnded",
		"TestAFactOfThePullRequestOnTheIssuesBranchReachesTheTaskThatHoldsIt", "TestAReviewOfOneTasksPullRequestMovesThatTask"}},
	// The readers that turn a fact into a task's scope: the step of a completion's agent
	// (completionScope), the step of a worker's move back (backwardScope), the step of the claim a
	// failure or a restart names, else the first running step of its role (scopeOfRole), and the
	// open step of the role a promotion starts (PromotedScope, OpenStepsOf).
	{file: "internal/workflow/scope.go", fn: "Engine.completionScope"}: {calls: 1, tests: []string{
		"TestACompletionOfAPhaseTheWaitStoppedIsRefused", "TestTwoCompletionsOfOneRoleAreOfTheirOwnTasks",
		"TestAStepThatWaitsIsNoRunningStep"}},
	{file: "internal/workflow/scope.go", fn: "Engine.backwardScope"}: {calls: 1, tests: []string{"TestEveryBackwardMoveIsCountedByItsPair"}},
	{file: "internal/workflow/scope.go", fn: "Engine.scopeOfRole"}: {calls: 2, tests: []string{
		"TestARetryOfATaskOfAnotherRoleIsToldItsOwnPullRequest", "TestAFailedClaimOfOneRoleHoldsItsTaskAndTheTaskOfAnotherGoesOn",
		"TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask", "TestTheOperatorsRestartOfAStoppedTasksRoleIsReadOnThatTask",
		"TestAFailureOrARetryNamingAClaimIsOfThatClaimsTask"}},
	{file: "internal/workflow/scope.go", fn: "Engine.PromotedScope"}: {calls: 1, tests: []string{"TestAPromotionStartsEachRunningStepOfAMember"}},
	// The open step of the role whose worker is the silent claim (OpenStepWorkers).
	{file: "internal/workflow/silence.go", fn: "Engine.phaseWorkerRecord"}: {calls: 1, tests: []string{
		"TestEachRepairStartsTheStepOfItsOwnClaimAndRow", "TestEachResumePathReachesEachRunningStep"}},
	{file: "internal/workflow/task_copy.go", fn: "nameStartBranch"}: {calls: 1, tests: []string{
		"TestAStartOfATaskNamesItsBranch", "TestAStartOfAStepThePlanDoesNotRunIsRefused"}},
	{file: "internal/workflow/stranded.go", fn: "strandedStep"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestStrandedNamesTheClaimsNothingWillWake"}},
	{file: "internal/workflow/wake.go", fn: "OpenStepsOf"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestAnArchitectGetsNoBackstop",
		"TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole"}},
	{file: "internal/workflow/wake.go", fn: "OpenWorkers"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestAnArchitectGetsNoBackstop"}},
	// The open steps of the task whose branch the settled pull request is on (settlementReach,
	// ownSteps), every step of the issue where no one task holds the branch.
	{file: "internal/workflow/wake.go", fn: "settlementWakeRoles"}: {calls: 1, tests: []string{
		"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker", "TestASettlementOfOneTasksPullRequestWakesThatTaskAlone"}},
	// The owner's acceptance the settled pull request's task stands at, which a CI settlement wakes its
	// owner for; any task's, where no one task holds the pull request's branch.
	{file: "internal/workflow/wake.go", fn: "taskAtAcceptance"}: {calls: 1, tests: []string{
		"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker", "TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt",
		"TestASettlementOfOneTasksPullRequestWakesThatTaskAlone"}},
	// The completing claim's own running step at the phase the issue stands in, whatever other
	// step runs beside it (StepOfClaimAgent): at a join, the reviewer's step of tester+reviewer in
	// testing, whose completion the route holds to its record (server.answerCompletion) and the
	// workflow takes as current (Engine.handoff, only where the task stands at a join). No step
	// runs at admitted, so the architect's completion there reads none.
	{file: "internal/api/handoff.go", fn: "server.answerCompletion"}: {calls: 1, tests: []string{
		"TestAReviewersCompletionAtAJoinInTestingIsTaken", "TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	{file: "internal/workflow/engine.go", fn: "Engine.handoff"}: {calls: 1, tests: []string{
		"TestAReviewersCompletionAtAJoinInTestingIsTaken", "TestOneReturnCarriesBothReports"}},
	// The reviewer's running step at the phase the issue stands in (ReviewOpen), or at the phase it
	// stands at while held (ReviewStands), whatever other step runs there: the review step of a
	// join, which keeps the round open in testing beside the tester's step, and none at accepting,
	// where the owner's acceptance runs.
	{file: "internal/record/record.go", fn: "Issue.ReviewOpen"}: {calls: 1, tests: []string{
		"TestAJoinKeepsEachReportUntilItsTaskMoves", "TestOneReturnCarriesBothReports"}},
	{file: "internal/record/record.go", fn: "Issue.ReviewStands"}: {calls: 1, tests: []string{
		"TestAReviewWhileHeldFromReviewingDecidesTheRound", "TestAReviewOutsideReviewingRecordsNoRound"}},
	// The tester's or the reviewer's claim's own running step at the phase a queued task names
	// (StepOfClaimAgent): a task queued for a step of a join that has reported holds no longer,
	// whatever other step runs beside it.
	{file: "internal/record/record.go", fn: "TaskHolds"}:        {calls: 1, tests: []string{"TestATaskOfAJoinsStepHoldsOnlyWhileItsStepRuns"}},
	{file: "internal/api/handoff.go", fn: "heldTaskNotCurrent"}: {calls: 1, tests: []string{"TestAHeldStepTaskBacksOnlyTheRunningStepsRole"}},
	{file: "internal/daemon/design_news_send.go", fn: "memberDraft.told"}: {calls: 1, tests: []string{
		"TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.supervise"}: {calls: 1, tests: []string{"TestAStartOfAnotherStepsRoleFinishesWithoutActing"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}: {calls: 1, tests: []string{
		"TestMergeForwardHoldsTheRoleOfTheRunningStepAtStep", "TestAHoldOrALandedGoesToTheWorkerOfThePhaseItNames"}},
	{file: "internal/workflow/catch_up.go", fn: "TreeCatchUp"}: {calls: 1, tests: []string{"TestTheCatchUpNamesTheRunningDeploymentRole"}},
	{file: "internal/workflow/conflict_notice.go", fn: "conflictNoticeRole"}: {calls: 1, tests: []string{
		"TestConfirmedConflictTellsTheCurrentRoleOncePerHead", "TestAConflictNoticeAtStepFollowsTheRunningStepsRole"}},
}

// goneRunningReaders is the names of a reader of one role for an issue, by the package that would
// declare each: a read of any of them fails the test.
var goneRunningReaders = map[string][]string{
	modulePath + "/internal/record":   {"StepRole", "RoleAt"},
	modulePath + "/internal/workflow": {"OpenPhaseRole"},
}

// loadedDaemonModule caches one packages.Load of the daemon's non-test packages and its declared
// test names across all typed reader inventory tests in this package.
type loadedDaemonModule struct {
	once         sync.Once
	loaded       []*packages.Package
	absoluteRoot string
	declared     map[string]bool
	err          error
}

var sharedDaemonModule loadedDaemonModule

// loadDaemonModule loads the daemon's non-test packages with full type info and its declared top-level
// test names once per test binary, shared by every typed reader inventory in this package. It loads
// them from the checkout (moduleDir): go:embed refuses the links of a runfiles tree.
func loadDaemonModule(t *testing.T) ([]*packages.Package, string, map[string]bool) {
	t.Helper()
	sharedDaemonModule.once.Do(func() {
		root := moduleDir(t)
		loaded, err := packages.Load(&packages.Config{
			Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
			Dir:  root,
		}, "./...")
		if err != nil {
			sharedDaemonModule.err = fmt.Errorf("UNKNOWN: load the daemon's packages: %w", err)
			return
		}
		for _, pkg := range loaded {
			for _, loadErr := range pkg.Errors {
				sharedDaemonModule.err = fmt.Errorf("UNKNOWN: load %s: %w", pkg.PkgPath, loadErr)
				return
			}
		}
		absoluteRoot, err := filepath.Abs(root)
		if err != nil {
			sharedDaemonModule.err = err
			return
		}
		declared, err := readDeclaredTests(root)
		if err != nil {
			sharedDaemonModule.err = fmt.Errorf("read the daemon's test files: %w", err)
			return
		}
		sharedDaemonModule.loaded = loaded
		sharedDaemonModule.absoluteRoot = absoluteRoot
		sharedDaemonModule.declared = declared
	})
	if sharedDaemonModule.err != nil {
		t.Fatal(sharedDaemonModule.err)
	}
	return sharedDaemonModule.loaded, sharedDaemonModule.absoluteRoot, sharedDaemonModule.declared
}

// inventoryWording names the error templates a typed reader inventory reports when a table row is
// missing from source, its count drifts, its test list is empty, or an unlisted site is found.
type inventoryWording struct {
	missing  string
	count    string
	noTest   string
	unlisted string
}

// inventoryReader is what a typed reader inventory pins for one site (checkReaderInventory): how
// many times the function reads, and the behaviour tests that hold what the site does with it.
type inventoryReader struct {
	calls int
	tests []string
}

// checkReaderInventory walks the daemon's non-test packages once, counts matching AST nodes per
// declaration (package-level declarations too when includePackageLevel is true), and checks the
// counts and named tests against table.
func checkReaderInventory(t *testing.T, table map[readerSite]inventoryReader, includePackageLevel bool,
	inspect func(site readerSite, info *types.Info, node ast.Node) bool, wording inventoryWording) {
	t.Helper()
	loaded, absoluteRoot, declared := loadDaemonModule(t)
	found := map[readerSite]int{}
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			relative, err := filepath.Rel(absoluteRoot, pkg.Fset.Position(file.Pos()).Filename)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				site := readerSite{file: filepath.ToSlash(relative), fn: "(package level)"}
				node := ast.Node(decl)
				if fn, ok := decl.(*ast.FuncDecl); ok {
					if fn.Body == nil {
						continue
					}
					site.fn, node = functionName(fn), fn.Body
				} else if !includePackageLevel {
					continue
				}
				ast.Inspect(node, func(node ast.Node) bool {
					if inspect(site, pkg.TypesInfo, node) {
						found[site]++
					}
					return true
				})
			}
		}
	}

	for _, site := range sortedSites(table) {
		pinned := table[site]
		calls, reads := found[site]
		switch {
		case !reads:
			t.Errorf(wording.missing, site.file, site.fn)
		case calls != pinned.calls:
			t.Errorf(wording.count, site.file, site.fn, calls, pinned.calls)
		}
		if len(pinned.tests) == 0 {
			t.Errorf(wording.noTest, site.file, site.fn)
		}
		for _, test := range pinned.tests {
			if !declared[test] {
				t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, test)
			}
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := table[site]; !pinned {
			t.Errorf(wording.unlisted, site.file, site.fn, found[site])
		}
	}
}

// The reader list of the running steps is complete, and nothing reads one role for an issue.
// The daemon's non-test packages are loaded with their types from the module root, so a read is
// told by what it reads (record.Issue's field or method, workflow's function) and not by its name
// alone: pods.IdleView and api.RegisteredTask carry a Running of their own, which are no readers
// here. The test files are parsed for the test names the list points at.
func TestEveryReaderOfTheRunningStepsNamesItsTest(t *testing.T) {
	t.Parallel()
	checkReaderInventory(t, runningStepsReaders, true, func(site readerSite, info *types.Info, node ast.Node) bool {
		switch read := readOfRunningSteps(info, node); read {
		case "":
			return false
		case "running":
			return true
		default:
			t.Errorf("%s's %s reads %s, one role for an issue: read the running steps (record.Issue.Running, RunningAt, workflow.OpenStepsOf) and name the test that holds the read here",
				site.file, site.fn, read)
			return false
		}
	}, inventoryWording{
		missing:  "%s's %s reads the running steps in this test's table and not in the source: remove the entry, or name the function that reads them now",
		count:    "%s's %s reads the running steps %d times, want the %d this test's table pins: decide which steps each new read takes",
		noTest:   "%s's %s names no behaviour test: name the test that holds which running steps it reads",
		unlisted: "%s's %s reads the running steps %d times and is in no entry of this test's table: decide which of an issue's running steps it reads, and write the site and the test that holds it here",
	})
}

// readOfRunningSteps is what node reads of an issue's running steps: "running" for a selection of
// record.Issue's Running, RunningAt, RunsAt, RolesAt, WorkerAt, StepOfClaimAgent or
// FirstOpenStep, or a use of internal/workflow's OpenStepsOf; the name of a gone
// reader (goneRunningReaders) for a selection or a use of one of those; and "" for anything else.
func readOfRunningSteps(info *types.Info, node ast.Node) string {
	switch read := node.(type) {
	case *ast.SelectorExpr:
		selection := info.Selections[read]
		if selection == nil || !isRecordIssue(selection.Recv()) {
			return ""
		}
		switch name := read.Sel.Name; name {
		case "Running", "RunningAt", "RunsAt", "RolesAt", "WorkerAt", "StepOfClaimAgent", "FirstOpenStep":
			return "running"
		default:
			if isGoneReader(modulePath+"/internal/record", name) {
				return "record.Issue." + name
			}
		}
	case *ast.Ident:
		used, ok := info.Uses[read].(*types.Func)
		if !ok || used.Pkg() == nil || used.Type().(*types.Signature).Recv() != nil {
			return ""
		}
		if used.Pkg().Path() == modulePath+"/internal/workflow" && used.Name() == "OpenStepsOf" {
			return "running"
		}
		if isGoneReader(used.Pkg().Path(), used.Name()) {
			return used.Pkg().Name() + "." + used.Name()
		}
	}
	return ""
}

// isRecordIssue is whether t is record.Issue or a pointer to it.
func isRecordIssue(t types.Type) bool {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == modulePath+"/internal/record" && named.Obj().Name() == "Issue"
}

// isGoneReader is whether name, declared in the package of path, is a reader of one role for an
// issue (goneRunningReaders).
func isGoneReader(path, name string) bool {
	return slices.Contains(goneRunningReaders[path], name)
}

// readDeclaredTests is every top-level Test function the test files under root declare, whatever
// build tag a file carries.
func readDeclaredTests(root string) (map[string]bool, error) {
	declared := map[string]bool{}
	fset := token.NewFileSet()
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && strings.HasPrefix(entry.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				declared[fn.Name.Name] = true
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return declared, nil
}
