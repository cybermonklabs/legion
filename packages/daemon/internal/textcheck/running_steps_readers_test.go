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
// StepOfClaimAgent, FirstOpenStep or TaskStartStep, or internal/workflow's OpenStepsOf, with how
// many times it does and the behaviour tests that hold what it does with what it reads. An issue
// of several tasks has several running steps, so each reader decides which of them it reads: all
// of them (a resume path reaches each running step's claim, OpenStepsOf), the ones at one phase
// (RunningAt), the one a claim runs (StepOfClaimAgent), or the one of a task (TaskStartStep). A reader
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
	// The running step of a held start's own plan task and role, whose worker the start is weighed
	// against where claims do not go by the start's own claim (record.StepWorkerOfRunning).
	{file: "internal/admit/admit.go", fn: "owedStartClaim"}: {calls: 1, tests: []string{"TestFinishFencedStartsReadsEachTasksStepsAgent"}},
	// The open steps of the members and the root a promotion brings back: which of them the batched
	// read of rows and plans reads (readSteps), and, for each member, whether it has open steps whose
	// owners start, each on its own task's scope, claim and row (workflow.OpenStepWorkers).
	{file: "internal/admit/admit.go", fn: "Admission.startMidPhaseMembers"}: {calls: 3, tests: []string{
		"TestAPromotionStartsTheAgentOfEachTasksStepOfOneRole", "TestAPromotionStartsBothOwnersOfAMemberOfTwoRunningSteps"}},
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}:  {calls: 1, tests: []string{"TestAWaitByDesignIsNeverToldAsAStall"}},
	{file: "internal/api/architect.go", fn: "server.taskOfAgent"}: {calls: 1, tests: []string{"TestAWorkersMoveBackOfAPlanOfOneTaskNamesItsTask", "TestAKeyedClaimsBackwardMoveUsesItsStepsRoleAndServedEntry"}},
	{file: "internal/api/handoff_position.go", fn: "completingTask"}: {calls: 1, tests: []string{"TestACompletionsKeyNamesItsTasksPhase",
		"TestAKeyedClaimCompletesTheStepOfItsOtherRoleAsThatRole"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}: {calls: 1, tests: []string{
		"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine"}},
	// The running steps of the role a request names by issue and role, on an issue whose plan holds
	// several tasks: each is its own task's agent's, and two of them refuse a request that names no
	// task (workerToken); the step of the request's task and role is read again, and its running
	// step's worker is the claim (record.StepWorkerOfRunning).
	{file: "internal/api/stepworker.go", fn: "server.workerToken"}: {calls: 4, tests: []string{
		"TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask"}},
	// The held task of the step the retried claim runs (record.Issue.StepOfClaimAgent).
	{file: "internal/api/claimstart.go", fn: "server.heldTaskOfClaim"}: {calls: 1, tests: []string{
		"TestARetryOfAClaimRetriesTheHeldTaskOfItsStep", "TestARetryOfAClaimRetriesTheHeldTaskOfItsRole"}},
	{file: "internal/api/owed.go", fn: "owedBy"}: {calls: 1, tests: []string{
		"TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed"}},
	{file: "internal/daemon/issue_reads.go", fn: "issueRecords.implementing"}: {calls: 1, tests: []string{
		"TestAMissingPullRequestIsOfTheCompletingTask", "TestAHeldTaskIsNotToldItsPullRequestIsMissing"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.pausedCancel"}: {calls: 1, tests: []string{
		"TestPausedCancelReadsEachTasksStepsAgent"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.startPhaseRow"}: {calls: 1, tests: []string{
		"TestTheOutboxFencesEachTaskAgainstItsOwnStepEntry", "TestANewsOnlyStartIsWeighedAgainstTheEntryOfItsOwnStep"}},
	// Whether the suspended claim's issue has a running step that takes work, before the pause stop
	// asks whether that claim works one and gets a backstop (getsBackstop, workedStep).
	{file: "internal/daemon/pause.go", fn: "projectPause.stopTx"}: {calls: 1, tests: []string{
		"TestAPauseStopOfAStepsWorkerArmsItsBackstop", "TestAPauseStopOfANonWorkerClaimOfTheRoleArmsNoBackstop"}},
	{file: "internal/daemon/podkeep.go", fn: "supervision.openPhaseWorker"}: {calls: 1, tests: []string{
		"TestOpenPhaseWorkerReadsEachTasksStepsAgent"}},
	{file: "internal/daemon/specs.go", fn: "workflowRuntime.reviewedTask"}: {calls: 1, tests: []string{
		"TestAReviewersLaunchReadsTheHeadOfItsOwnTask", "TestAReviewerThatRunsNoStepReviewsTheTaskOfTheStepItRanLast"}},
	// The task of the running step a launched claim's agent works, whose owner the launch's
	// addressing names and a worker-died about the claim reaches (record.RunOwnerClaim): a part's
	// sub-owner, else the architect the owner walk ends at.
	{file: "internal/daemon/specs.go", fn: "workflowRuntime.owningClaim"}: {calls: 1, tests: []string{
		"TestALaunchOfAPartsWorkerIsOwnedByItsTasksSubOwner", "TestTheAddressingNamesTheIssuesOwnArchitect"}},
	// Whether a released issue has a running step that takes work, before its release arms the
	// backstop of each released claim that works one (armBackstop, getsBackstop).
	{file: "internal/daemon/wake.go", fn: "outbox.armBackstops"}: {calls: 1, tests: []string{
		"TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep", "TestAnArchitectGetsNoBackstop"}},
	// The running step a released claim works, by the worker of each step that takes work
	// (record.StepWorkerOfRunning), whatever its role, and that step's own row (RowOf); the role's
	// row now where no step runs at all (getsBackstop's read for a release and a pause stop).
	{file: "internal/daemon/wake.go", fn: "workedStep"}: {calls: 2, tests: []string{
		"TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep", "TestAWakeOrAStopOfAnotherClaimOfTheRoleLeavesTheWorkersBackstop",
		"TestABackstopOfAOneTaskPlanReadsItsOwnStepsRow"}},
	// The step of a delivered task's own plan task and role, whose row its entry is weighed against
	// (step.RowOf), else the role's row now.
	{file: "internal/daemon/workflow.go", fn: "workflowRuntime.phaseHolds"}: {calls: 1, tests: []string{
		"TestPhaseHoldsAnswersFromTheIssuesCurrentPhase", "TestTheOutboxFencesEachTaskAgainstItsOwnPhase"}},
	{file: "internal/daemon/workflow.go", fn: "workflowRuntime.phaseRole"}: {calls: 1, tests: []string{"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}: {calls: 1, tests: []string{
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 1, tests: []string{
		"TestProjectShowsARootsArchitectHandshake", "TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"}},
	// The running step of a task, and the step that holds the agent a waiting task waits for, by
	// the plan's name of its agent (RunningStep.Agent), not the claim that runs it.
	{file: "internal/projection/project.go", fn: "taskView"}: {calls: 2, tests: []string{
		"TestTheStateServesEachTaskOfAnIssue"}},
	{file: "internal/record/design_news.go", fn: "untold"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken"}},
	{file: "internal/record/design_news.go", fn: "newsRecords"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken", "TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken",
		"TestOwedNewsWeighsAMemberThatRunsNoStepOnEveryRecordOfItsAgents"}},
	{file: "internal/record/news_holders.go", fn: "NewsClaims.HoldsRecord"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/record/news_holders.go", fn: "PhaseHolder"}: {calls: 1, tests: []string{
		"TestOnlyAPhaseWorkerHoldsAMembersPhase", "TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}: {calls: 1, tests: []string{
		"TestMergeForwardHoldsTheRoleOfTheRunningStepAtStep", "TestAHoldOrALandedGoesToTheWorkerOfThePhaseItNames"}},
	// The step the claim's agent runs, whose own row the idle claim's entry and completion are read
	// off (RunningStep.RowOf, else the role's row now), and whose task's copy of the issue and pull
	// request the claim's merge-forward hold is read on (idleHoldOf).
	{file: "internal/record/record.go", fn: "FillIdleClaimsFrom"}: {calls: 1, tests: []string{
		"TestTheIdleClaimsOfTwoTasksOfOneRoleReadEachOwnStepsRow", "TestTheIdleClaimsReadTheRolesRowNow",
		"TestTheIdleClaimsDistinguishAPlannedStepFromANoPlanRolesRow",
		"TestTheIdleHoldOfAMergeForwardReadsEachClaimsOwnTask", "TestAReleaseArmsNoBackstopForTheWorkerAMergeForwardOfItsOwnTaskHolds"}},
	{file: "internal/record/record.go", fn: "IssueStanding"}:   {calls: 1, tests: []string{"TestTheIdleViewReadsEachRunningStep"}},
	{file: "internal/record/record.go", fn: "Issue.RunningAt"}: {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	{file: "internal/record/record.go", fn: "Issue.RunsAt"}: {calls: 1, tests: []string{
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused", "TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed"}},
	{file: "internal/record/record.go", fn: "Issue.TaskStartStep"}: {calls: 1, tests: []string{
		"TestTheOutboxFencesEachTaskAgainstItsOwnStepEntry", "TestTheOutboxStartsATaskWhileItsSiblingWaitsForChildren"}},
	{file: "internal/record/record.go", fn: "Issue.RolesAt"}: {calls: 1, tests: []string{
		"TestAWaitByDesignIsNeverToldAsAStall", "TestArchitectUnchangedByABackwardMoveFromAdmitted"}},
	{file: "internal/record/record.go", fn: "Issue.WorkerAt"}: {calls: 1, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestTheBootPassBeforeAFactRefusesARunAFactLeftUncounted",
		"TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"}},
	{file: "internal/record/record.go", fn: "Issue.FirstOpenStep"}: {calls: 1, tests: []string{
		"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	{file: "internal/record/record.go", fn: "TaskPhaseHolds"}: {calls: 1, tests: []string{
		"TestTheOutboxFencesEachTaskAgainstItsOwnPhase", "TestAdmissionFencesHeldStartsAgainstTheirOwnTaskPhase",
		"TestTheOutboxStartsATaskWhileItsSiblingWaitsForChildren", "TestTheSupervisorStartsATaskWhileItsSiblingWaitsForChildren",
		"TestAdmissionKeepsATasksStartWhileItsSiblingWaitsForChildren"}},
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
	// each stand at a step of one role, each step's claim's ready is answered from its own step: the
	// ready's (readyWorkerTask) and the silence repair's.
	{file: "internal/workflow/catch_up.go", fn: "readyStepOf"}: {calls: 1, tests: []string{
		"TestAReadyIsAnsweredFromTheRunOfTheClaimThatWorksTheStep", "TestAReadyWorkersResumeStartNamesTheClaimThatWorksTheStep",
		"TestEachTasksAgentsReadyIsReadAgainstItsOwnTasksClaim"}},
	// The worker, the scope and the row of each open step, which the repairs over phase workers
	// read: admission's selection, the boot's resume and the silence repairs.
	{file: "internal/workflow/engine.go", fn: "OpenStepWorkers"}: {calls: 1, tests: []string{
		"TestEachRepairStartsTheStepOfItsOwnClaimAndRow", "TestThePhaseWorkerOwedTurnIsReadOffItsStepsRow"}},
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}: {calls: 1, tests: []string{"TestArchitectUnchangedByABackwardMoveFromAdmitted"}},
	// The task a start of a phase worker that names no plan task is of: the running step of its
	// claim's agent, whose round a reviewer's start names (ReviewerTask).
	{file: "internal/workflow/effects.go", fn: "startTaskScope"}: {calls: 1, tests: []string{
		"TestAReviewersStartNamesTheRoundOfItsOwnTask"}},
	// The start whose step waited for its agent and starts now, which reads the issue's running steps
	// again so its copy holds that step: every running step of the issue, read from the store.
	{file: "internal/workflow/effects.go", fn: "Engine.waitForAgent"}: {calls: 1, tests: []string{
		"TestAStepWaitsForItsAgentInAnotherTask", "TestAFreedAgentTakesTheStepThatWaitedLongest"}},
	// The running steps of the issue a release of a hold starts again, read fresh after the hold's
	// task is released, so the restart reads the step of each task the release put back.
	{file: "internal/workflow/engine.go", fn: "Engine.retryPhaseAs"}: {calls: 1, tests: []string{"TestAnIssueHeldAtTheReleaseIsRetriedAsBefore"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1, tests: []string{
		"TestEveryPhaseHolderAndTheRootArchitectAreToldTheGateClosedAndOpened",
		"TestTwoTasksOfOneRoleAreEachToldTheOpeningOnTheirOwnClaim", "TestAGateMoveTellsASharedKeyedClaimOnce"}},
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
	// A held task's own step at the phase the hold is from, of the task whose hold is the issue's:
	// its role, which its held notice names and a retry of its hold starts again, whatever other task
	// works a step of the same phase, and which a retry naming a claim reads past the refusal of a
	// plan's own hold (Engine.retryOrEscalate); and its task, whose owner the held notice tells
	// (HeldNotice's To).
	{file: "internal/workflow/plan_stop.go", fn: "heldStep"}: {calls: 1, tests: []string{
		"TestAFailedClaimOfOneRoleHoldsItsTaskAndTheTaskOfAnotherGoesOn", "TestACarriedRootResumesFromTheApprovedHeadAndTheHold",
		"TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks", "TestACarriedRootsHoldIsToldToTheOwnerOfItsHeldTask"}},
	// The suspended owner of each running step at the boot, the worker of each open step on its own
	// task's scope and row (OpenStepWorkers), one per claim, never per role.
	{file: "internal/workflow/resume.go", fn: "Engine.suspendedPhaseOwners"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheBootsResumeReadsRoleForAndStartsNoArchitectAtAdmittedOrAccepting",
		"TestAStepThatWaitsIsNoRunningStep", "TestTheBootsOwnerOfAPlanOfOneTaskIsTheRolesClaim",
		"TestTheBootResumesEachTasksSuspendedClaimOfOneRole"}},
	// The suspended runs of the stored claims of the roles of the open steps, which the boot reads
	// before the rows and the plan its owners are named from.
	{file: "internal/workflow/resume.go", fn: "Engine.suspendedRuns"}: {calls: 1, tests: []string{
		"TestEachRepairStartsTheStepOfItsOwnClaimAndRow", "TestEachResumePathReachesEachRunningStep"}},
	// The running steps of the task whose branch the settled pull request is on, where its copy
	// stands (settlementReach, ownSteps), each worker and the implementer addressed at that task's
	// agent claim, not a sibling task's current role row.
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{
		"TestASettlementMovesNothingAndTellsTheThreeRoles", "TestASettlementTellsTheRoleOfTheStepAStopEnded",
		"TestAFactOfThePullRequestOnTheIssuesBranchReachesTheTaskThatHoldsIt", "TestAReviewOfOneTasksPullRequestMovesThatTask",
		"TestASettlementTellsItsOwnTasksAgentsOfTheSameRole"}},
	// The readers that turn a fact into a task's scope: the step of a completion's agent
	// (completionScope), the step of a worker's move back (backwardScope), the step of the claim a
	// failure or a restart names, else the first running step of its role (scopeOfRole), and the
	// open step of the role a promotion starts (PromotedScope, OpenStepsOf).
	{file: "internal/workflow/scope.go", fn: "Engine.completionScope"}: {calls: 1, tests: []string{
		"TestACompletionOfAPhaseTheWaitStoppedIsRefused", "TestTwoCompletionsOfOneRoleAreOfTheirOwnTasks",
		"TestAStepThatWaitsIsNoRunningStep"}},
	{file: "internal/workflow/scope.go", fn: "Engine.backwardScope"}: {calls: 1, tests: []string{"TestEveryBackwardMoveIsCountedByItsPair"}},
	{file: "internal/workflow/scope.go", fn: "scopeOfRole"}: {calls: 2, tests: []string{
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
		"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker", "TestASettlementOfOneTasksPullRequestWakesThatTaskAlone",
		"TestASettlementOfAnAcceptingIssueOutOfTheWorkflowWakesNoArchitect"}},
	// The same open steps, each of whose released agents the settlement wakes, the worker of its
	// task's step (ScopeWorker).
	{file: "internal/workflow/wake.go", fn: "Engine.wakeOnSettlement"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestASettlementOfOneTasksPullRequestWakesThatTaskAlone"}},
	// The task of each step of the settled pull request's task that stands at its owner's
	// acceptance, whose owner the settlement wakes (record.OwnerClaim): the issue's own architect for
	// a task of the top level, a part's sub-owner otherwise; any task's, where no one task holds the
	// pull request's branch. Whether a task stands at its owner's acceptance (taskAtAcceptance) reads
	// it, and so does the tree architect's catch-up, which lists an accepting issue for no architect
	// only where each such task is a part (acceptsOnlyParts).
	{file: "internal/workflow/wake.go", fn: "acceptingTasks"}: {calls: 1, tests: []string{
		"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker", "TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt",
		"TestASettlementOfOneTasksPullRequestWakesThatTaskAlone", "TestACatchUpNamesEveryIssueWaitingForTheArchitectsAcceptance"}},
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
// test names once per test binary, shared by every typed reader inventory in this package.
func loadDaemonModule(t *testing.T) ([]*packages.Package, string, map[string]bool) {
	t.Helper()
	sharedDaemonModule.once.Do(func() {
		root := filepath.Join("..", "..")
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
// record.Issue's Running, RunningAt, RunsAt, RolesAt, WorkerAt, StepOfClaimAgent, FirstOpenStep or
// TaskStartStep, or a use of internal/workflow's OpenStepsOf; the name of a gone
// reader (goneRunningReaders) for a selection or a use of one of those; and "" for anything else.
func readOfRunningSteps(info *types.Info, node ast.Node) string {
	switch read := node.(type) {
	case *ast.SelectorExpr:
		selection := info.Selections[read]
		if selection == nil || !isRecordIssue(selection.Recv()) {
			return ""
		}
		switch name := read.Sel.Name; name {
		case "Running", "RunningAt", "RunsAt", "RolesAt", "WorkerAt", "StepOfClaimAgent", "FirstOpenStep", "TaskStartStep":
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
