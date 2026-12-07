package textcheck

//ci:reads packages/daemon/**/*.go walks every .go file under packages/daemon (../..,) and TestEveryReaderOfAStepsWorkerNamesHowItReads parses each one

import (
	"go/ast"
	"slices"
	"testing"
)

// stepWorkerReader is what the reader list pins for one site: how many times the function reads
// the claim of the worker on a role's step (readsStepWorker), how it reads it - by the step of a
// task, or why the role's row is right there - and the behaviour test that holds the read.
type stepWorkerReader struct {
	calls int
	how   string
	test  string
}

// stepWorkerReaders is every non-test reader in the daemon of the claim of the worker on a role's
// step (readsStepWorker). The role's one phases row now names the claim of the last completion on
// it, which on a plan of several tasks can be another task's agent. So a reader of a task's step
// reads that step's own worker: record.StepWorkerAt on the task's row and place (the workflow's
// ScopeWorker on a task's scope, through stepWorkerOf, scopeWorkerOf, scopeWorkerNamed,
// claimWorksOn and scopeOfClaimOn), or record.StepWorkerOfRunning on a running step, whose
// RunningStep.RowOf reads the role's row now only for a run with no plan rows and the step's own
// row for every planned step; where that row does not stand yet, the claim its entry will record
// (record.PlaceClaim). A reader of the role's row now (record.WorkerClaim, WorkerClaimOf and
// ReadWorkerClaim, the workflow's stepWorkers.of, Engine.workerClaim, and Engine.stepWorker,
// workerNamed and claimWorks over them) or of one given row (record.WorkerClaimOfRow, the
// workflow's rowWorker) says why that row is right where it stands.
var stepWorkerReaders = map[readerSite]stepWorkerReader{
	// The record's rules: the role's row now, its forms over a batched read and a read in tx, and
	// the worker of a task's step and of a running step.
	{file: "internal/record/record.go", fn: "WorkerClaim"}: {calls: 1, how: "the rule of the role's row now (PhaseRowOf) over issue's rows (WorkerClaimOfRow)",
		test: "TestARowThatSpeaksForNoClaimOfARoleRefusesAClaim"},
	{file: "internal/record/record.go", fn: "WorkerClaimOf"}: {calls: 1, how: "the role's row now over a batched read of many issues' rows (WorkerClaimOfRow)",
		test: "TestWorkerClaimOfReadsTheRuleOverABatchedRead"},
	{file: "internal/record/record.go", fn: "ReadWorkerClaim"}: {calls: 1, how: "the role's row now over issue's rows read in tx (WorkerClaim)",
		test: "TestSuspendResumeAndStopDriveTheClaimsMachine"},
	{file: "internal/record/record.go", fn: "StepWorkerAt"}: {calls: 2,
		how:  "the worker of a task's step: the step's own row, or the role's row now with no task (WorkerClaimOfRow); where that row does not stand yet, the claim its entry will record (PlaceClaim), and the owner's for a retro its owner does",
		test: "TestTheWorkerOfAStepBeforeItsRowStandsIsTheClaimItsEntryWillName"},
	{file: "internal/record/record.go", fn: "StepWorkerOfRunning"}: {calls: 1,
		how:  "StepWorkerAt's rule for a running step: its own row (RunningStep.RowOf, the role's row now only for a run with no plan rows), else the claim it runs as (RunsAsAgent)",
		test: "TestStepWorkerOfRunningMatchesTheClaimOfItsPlace"},
	// The entry fence's other steps of the worker of the row a completion reports: that row's
	// worker alone, whose runs RowsOfWorker reads.
	{file: "internal/record/completion_rows.go", fn: "OtherStepsEntry"}: {calls: 1,
		how:  "the stored claim of the completing row (WorkerClaimOfRow), both spellings of the role's own claim, whose other steps it reads among that worker's runs (RowsOfWorker)",
		test: "TestOtherStepsEntryCountsOnlyTheSameWorkersOtherSteps"},
	// The runs of one agent of a role, the one filter of a role's rows by agent: what the row of the
	// step it enters carries (the workflow's stepRunRow), the records a completion of it may not
	// name again (HandoffNamedBefore, HandoffNotNew), and the other steps the entry fence holds a
	// completion behind (OtherStepsEntry).
	{file: "internal/record/completion_rows.go", fn: "RowsOfWorker"}: {calls: 1,
		how:  "the stored claim of each row of the role (WorkerClaimOfRow), both spellings of the role's own claim, keeping only rows of the given worker: the claim that runs the step an entry raises, the completing claim, or the worker of the completing row; every row of the role for no claim, an issue whose key names none",
		test: "TestEachAgentOfTheReviewerIsNamedOnlyTheCommitItsOwnReviewsRead"},
	// Readers of a running step outside the workflow.
	{file: "internal/record/news_holders.go", fn: "PhaseHolder"}: {calls: 1, how: "the worker of the member's running step its agent runs as (StepWorkerOfRunning)",
		test: "TestPhaseHolderAnswersEachTasksStepsAgentClaim"},
	{file: "internal/record/store.go", fn: "Postgres.RoleHolders"}: {calls: 1,
		how:  "the role's row now, read only for whether a holder's claim is its role's step worker (WorksStep), which publishes nothing it does not already hold",
		test: "TestTheExecutorPublishesNoSessionItsClaimDoesNotHold"},
	{file: "internal/admit/admit.go", fn: "owedStartClaim"}: {calls: 2,
		how:  "the start row's own claim where claims go by task, else the worker of the running step of its plan task and role (StepWorkerOfRunning), else the role's row now, for a run with no plan rows and a start naming no running step of its role",
		test: "TestFinishFencedStartsReadsEachTasksStepsAgent"},
	{file: "internal/api/handoff_position.go", fn: "server.handoffPosition"}: {calls: 1, how: "the worker of the step of the completion's task at its row's place (StepWorkerAt), for a row that runs a step",
		test: "TestACompletionOfATaskWhoseAgentRunsNoStepIsKeyedWhereThatTaskStands"},
	{file: "internal/api/stepworker.go", fn: "server.workerToken"}: {calls: 3,
		how:  "the running step of the request's task and role (StepWorkerOfRunning), else that task's planned step (StepWorkerAt); the role's row now only for a request that names no task of a plan of one task or of a run with no plan rows; a planTask with no step of the role is refused first (planTaskOfRole)",
		test: "TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask"},
	{file: "internal/daemon/outbox.go", fn: "outbox.workerToken"}: {calls: 1,
		how:  "the merger, which works the merge of the task that merges, a place no plan step names (mergeQueueRemoval, its one caller)",
		test: "TestADequeuedPullRequestReachesItsMerger"},
	{file: "internal/daemon/outbox.go", fn: "outbox.lookBoundAfterPause"}: {calls: 1,
		how: "the production check's role, which works the issue after its merge and no task's step", test: "TestACheckLookBoundAfterAPauseCountsFromTheCheckRolesReady"},
	{file: "internal/daemon/outbox.go", fn: "outbox.pausedCancel"}: {calls: 1, how: "the worker of each open step (StepWorkerOfRunning), whatever its role",
		test: "TestPausedCancelReadsEachTasksStepsAgent"},
	{file: "internal/daemon/podkeep.go", fn: "supervision.openPhaseWorker"}: {calls: 1, how: "the worker of each open step (StepWorkerOfRunning)",
		test: "TestOpenPhaseWorkerReadsEachTasksStepsAgent"},
	{file: "internal/daemon/wake.go", fn: "workedStep"}: {calls: 2,
		how:  "the worker of each running step that takes work (StepWorkerOfRunning), whatever its role; the role's row now only where no step runs at all",
		test: "TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep"},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 2,
		how:  "the worker of the role's running step at the issue's phase (StepWorkerOfRunning), else the role's row now, for a role with no running step there",
		test: "TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"},
	{file: "internal/projection/project.go", fn: "listIssues"}: {calls: 1,
		how:  "the role's row now, whose own claim and counts the list shows for that row: the row it reads is the row it shows",
		test: "TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1,
		how:  "each open step's worker (StepWorkerOfRunning), with addressRoles deduplicating by claim rather than role",
		test: "TestTwoTasksOfOneRoleAreEachToldTheOpeningOnTheirOwnClaim"},
	{file: "internal/workflow/idle.go", fn: "IdleStepWorker"}: {calls: 1, how: "the worker of the open step of the idle claim's role (StepWorkerOfRunning)",
		test: "TestCheckClaimReadsTheTasksStepsAgent"},
	{file: "internal/workflow/idle.go", fn: "idlePhaseOpenOn"}: {calls: 1, how: "the worker of each open step (StepWorkerOfRunning), compared with the idle claim",
		test: "TestTheIdleReleaseReadsEachTasksStepsAgent"},
	{file: "internal/workflow/stranded.go", fn: "worksItsRolesStep"}: {calls: 1, how: "the worker of each running step of the claim's role (StepWorkerOfRunning)",
		test: "TestStrandedReadsEachTasksStepsAgent"},
	// The workflow's rules over a task's scope and over one read of an issue's rows.
	{file: "internal/workflow/engine.go", fn: "ScopeWorker"}: {calls: 1, how: "the worker of role's step of s's task at its row and place (roleRowIn, stepWorkerOf)",
		test: "TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands"},
	{file: "internal/workflow/engine.go", fn: "stepWorkerOf"}: {calls: 1, how: "StepWorkerAt on a task's walk, its steps and whether claims go by task",
		test: "TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands"},
	{file: "internal/workflow/engine.go", fn: "Engine.scopeWorkerOf"}: {calls: 2, how: "ScopeWorker over the rows held in this fact, else read in tx",
		test: "TestTheDroppedMergeForwardOfATasksStepReachesItsOwnAgent"},
	{file: "internal/workflow/engine.go", fn: "Engine.scopeWorkerNamed"}: {calls: 1, how: "the claim a supervise row for s's task's step names (scopeWorkerOf)",
		test: "TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands"},
	{file: "internal/workflow/engine.go", fn: "Engine.claimWorksOn"}: {calls: 1, how: "whether a fact's claim is the worker of role's step of s's task (scopeWorkerOf)",
		test: "TestAFailureOrARetryNamingAClaimIsOfThatClaimsTask"},
	{file: "internal/workflow/engine.go", fn: "OpenStepWorkers"}: {calls: 1, how: "the worker of each open step on its own task's scope (ScopeWorker), one per claim",
		test: "TestEachRepairStartsTheStepOfItsOwnClaimAndRow"},
	{file: "internal/workflow/engine.go", fn: "rowWorker"}: {calls: 1, how: "the claim one given row names (WorkerClaimOfRow); its caller says which row",
		test: "TestAMissingPullRequestNamesTheTopicOfItsOwnTasksImplementer"},
	{file: "internal/workflow/engine.go", fn: "stepWorkers.of"}: {calls: 1, how: "the role's row now over one read of an issue's rows (WorkerClaim), role-level only",
		test: "TestAWorkersReadyReadsTheIssuesPhasesRowsOnce"},
	{file: "internal/workflow/engine.go", fn: "Engine.workerClaim"}: {calls: 1, how: "the role's row now read in tx (ReadWorkerClaim), role-level only",
		test: "TestASuspendedAgentOnItsSecondRoleIsResumedAndWatched"},
	{file: "internal/workflow/engine.go", fn: "Engine.stepWorker"}: {calls: 2,
		how:  "the role's row now, from workers or read in tx, role-level only: each caller reads a role no task's step names",
		test: "TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn"},
	{file: "internal/workflow/engine.go", fn: "Engine.workerNamed"}: {calls: 1, how: "the claim a supervise row for the role's row now names (stepWorker), role-level only",
		test: "TestALooksRetirementReachesTheClaimItsStartReached"},
	{file: "internal/workflow/engine.go", fn: "Engine.claimWorks"}: {calls: 1, how: "whether a fact's claim is the role's row now (workerClaim), role-level only",
		test: "TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn"},
	{file: "internal/workflow/scope.go", fn: "scopeOfClaimOn"}: {calls: 1,
		how:  "the worker of each planned task's step of role on its own scope (ScopeWorker), first in task id order; nil rows reads the claim each step's entry will record",
		test: "TestTheTaskOfAnAgentThatRunsNoStepIsTheTaskThePlanNamesItFor"},
	// Readers on a task's scope.
	{file: "internal/workflow/catch_up.go", fn: "readyStepOf"}: {calls: 3,
		how:  "the worker of each open step of role on its own scope (ScopeWorker), else, where claims go by task and the plan has steps of role, each task's planned worker (scopeOfClaimOn); the role's row now only with no open step and no planned step of role: the merger at a task's merge",
		test: "TestEachTasksAgentsReadyIsReadAgainstItsOwnTasksClaim"},
	{file: "internal/workflow/scope.go", fn: "Engine.scopeOfRole"}: {calls: 1, how: "the held or stopped task whose planned step of role the fact's claim works (scopeOfClaimOn), where claims go by task",
		test: "TestAFailureOrARetryNamingAClaimIsOfThatClaimsTask"},
	{file: "internal/workflow/effects.go", fn: "startTaskScope"}: {calls: 1, how: "the task whose planned step of role the start's claim works, where it runs no step (scopeOfClaimOn)",
		test: "TestAReviewersStartNamesTheRoundOfItsOwnTask"},
	{file: "internal/workflow/effects.go", fn: "Engine.started"}: {calls: 1, how: "the claim the start of s's task's step names (scopeWorkerNamed)",
		test: "TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands"},
	{file: "internal/workflow/effects.go", fn: "Engine.enter"}: {calls: 2,
		how:  "the claim of the role's row before and after the entry writes it on the row of its task's step (rowWorker), to tell whether the entry moved the step to another claim",
		test: "TestTheEntryOfAStepOfSeveralTasksRecordsTheClaimOfItsAgent"},
	{file: "internal/workflow/steps.go", fn: "stepRunsOn"}: {calls: 1, how: "the claim the plan step of a task's place runs on (PlaceClaim), the owner's for a retro its owner does",
		test: "TestEveryReaderOfAStepsClaimAnswersOneToken"},
	{file: "internal/workflow/steps.go", fn: "Engine.upgradedStart"}: {calls: 1, how: "the worker of the step of s's task (ScopeWorker)",
		test: "TestTheUpgradedStartOfANumberedStepReadsItsOwnClaim"},
	{file: "internal/workflow/engine.go", fn: "Engine.handoff"}: {calls: 1, how: "the worker of the completion's task's step at its row (stepWorkerOf), the step-worker fence",
		test: "TestTheWorkerOfAStepIsOneClaimBeforeItsRowStands"},
	{file: "internal/workflow/engine.go", fn: "Engine.backward"}: {calls: 1, how: "the worker of the move's task's step at its row (stepWorkerOf), the step-worker fence of a move back",
		test: "TestANumberedClaimCannotCompleteOrMoveBackAStepTheRolesOwnWorks"},
	{file: "internal/workflow/engine.go", fn: "Engine.claimFailed"}: {calls: 2,
		how:  "whether the failed claim works the check role's step, the role's row now, as the production check works no task's step (claimWorks); else whether it works role's step of its own task (claimWorksOn)",
		test: "TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn"},
	{file: "internal/workflow/engine.go", fn: "Engine.stepMovedRefusal"}: {calls: 1, how: "the worker of role's step of s's task (scopeWorkerOf) a restart names",
		test: "TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks"},
	{file: "internal/workflow/plan_stop.go", fn: "Engine.stopTask"}: {calls: 1, how: "the claim a stop of s's task's step names (scopeWorkerNamed)",
		test: "TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole"},
	{file: "internal/workflow/hooks.go", fn: "Engine.fireHook"}: {calls: 1, how: "the claim of each prompted role's step of s's task (scopeWorkerNamed)",
		test: "TestAHookPromptNamesTheAgentOfItsRolesStep"},
	{file: "internal/workflow/deferred_review.go", fn: "Engine.tellStuckReview"}: {calls: 1, how: "the reviewer of s's task (scopeWorkerOf)",
		test: "TestDeferredReviewExpiryNamesTheTasksOwnReviewer"},
	{file: "internal/workflow/review.go", fn: "Engine.reviewersClaim"}: {calls: 1, how: "the reviewer of s's task (scopeWorkerOf)",
		test: "TestTheClaimOnTheReviewersStepDecidesTheRoundByTheSessionOfItsOwnClaim"},
	{file: "internal/workflow/review.go", fn: "Engine.tellStuckMergeState"}: {calls: 1, how: "the reviewer of s's task (scopeWorkerOf)",
		test: "TestAReviewStuckNoticeNamesTheReviewersAgent"},
	{file: "internal/workflow/review.go", fn: "Engine.capAgents"}: {calls: 1, how: "the worker of each role's step of the capped task (ScopeWorker)",
		test: "TestTheReviewRoundCapPromptsTheAgentsOfTheTask"},
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 2,
		how:  "each worker told the settlement at its step of the task whose branch the settled pull request is on (ScopeWorker); the role's row now for a settlement no one task holds and the merger",
		test: "TestASettlementTellsItsOwnTasksAgentsOfTheSameRole"},
	{file: "internal/workflow/wake.go", fn: "Engine.wakeOnSettlement"}: {calls: 2,
		how:  "each released worker of an open step of the settled pull request's task (ScopeWorker); the role's row now for a settlement no one task holds",
		test: "TestASettlementOfOneTasksPullRequestWakesThatTaskAlone"},
	{file: "internal/workflow/retro.go", fn: "Engine.retroAgent"}: {calls: 2,
		how:  "the claim the retro's own row of its task names (WorkerClaimOfRow), else the worker of the role's step of the merging task's scope (ScopeWorker)",
		test: "TestTheRetroAfterACloseKeepsItsMergingTasksOwnImplementer"},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.StopForChildren"}: {calls: 1, how: "the worker of role's step of s's task (scopeWorkerOf)",
		test: "TestAStopForChildrenOfAnIssueWhoseKeyNamesNoClaimNamesNone"},
	{file: "internal/workflow/conflict_notice.go", fn: "Engine.tellConfirmedConflict"}: {calls: 1,
		how:  "the role of the phase the pull request's own task stands at, at its step of that task (ScopeWorker), which the notice records as its owner; the owning architect for a phase that is the architect's",
		test: "TestTheConflictNoticeOfATasksPullRequestReachesItsOwnAgent"},
	{file: "internal/workflow/pullrequest.go", fn: "Engine.pullRequestMissing"}: {calls: 1,
		how:  "the implementer's row of the task's own step (phaseRowOn), whose claim that task's completion wrote (rowWorker)",
		test: "TestAMissingPullRequestIsToldAtItsOwnTasksImplementerWhileAnotherTasksRowIsNewer"},
	{file: "internal/workflow/pullrequest.go", fn: "Engine.tellPullRequestAtAnotherHead"}: {calls: 1,
		how:  "the implementer's row its caller read on the task's own walk (rowWorker)",
		test: "TestAMissingPullRequestNamesTheTopicOfItsOwnTasksImplementer"},
	// The merge forward: each ask at the step of the task whose pull request it is.
	{file: "internal/workflow/merge_forward.go", fn: "Engine.mergeForward"}: {calls: 3,
		how:  "the asked role and the held worker at their steps of s's task (ScopeWorker), and the implementer told its existing ask is withdrawn at its planned step, or its last task row where a later plan removed it (mergeForwardAskedWorker)",
		test: "TestTheAskOfATasksMergeForwardReachesItsOwnAgent"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.withdrawUnowed"}: {calls: 1,
		how:  "the implementer of an existing ask, at its planned step of s's task or its last task row (mergeForwardAskedWorkerOf)",
		test: "TestARetainedMergeForwardAskIsWithdrawnFromItsTasksPreviousWorker"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.mergeForwardAskedWorkerOf"}: {calls: 1,
		how:  "mergeForwardAskedWorker over the issue's rows read in tx",
		test: "TestARetainedMergeForwardAskIsWithdrawnFromItsTasksPreviousWorker"},
	{file: "internal/workflow/merge_forward.go", fn: "mergeForwardAskedWorker"}: {calls: 1,
		how:  "the worker of an existing ask: its planned step and a run with no plan rows read as ScopeWorker does (stepWorkerOf); where a later plan removed the asked role's place, that task's latest row of the role alone, and an error, never the role's row now, where none names a claim; a fresh ask is never made there",
		test: "TestARetainedMergeForwardAskRequiresARecordedTaskWorker"},
	{file: "internal/workflow/merge_forward.go", fn: "oneAgent"}: {calls: 2,
		how:  "role a's worker of s's task (ScopeWorker) against the worker of b's existing ask (mergeForwardAskedWorker), the hold and the completion fence alike",
		test: "TestARetainedMergeForwardAskKeepsTheHoldAndCompletionFenceInAgreement"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.mergeForwardLanded"}: {calls: 1, how: "the worker told the merge landed, at its step of s's task (scopeWorkerOf)",
		test: "TestTheLandingOfATasksMergeForwardReachesItsOwnAgent"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.askAtReopen"}: {calls: 1, how: "the asked role at its step of the reopened pull request's task (ScopeWorker)",
		test: "TestTheAskAtTheReopenOfATasksPullRequestReachesItsOwnAgent"},
	{file: "internal/workflow/merge_forward.go", fn: "askAgain"}: {calls: 1, how: "the asked role at its step of the ask's task (ScopeWorker)",
		test: "TestAReadyAsksTheMergeOwedToItsTasksAskedStepOfTheAgentOfThatStep"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.holdOf"}: {calls: 1, how: "the held role's worker of s's task (scopeWorkerOf)",
		test: "TestTheHoldOfAStartAndTheFenceOfACompletionDecideOneAgentAlike"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.holdSentWorker"}: {calls: 2,
		how:  "the held worker at its step of the pull request's task (ScopeWorker); the role's row now for the merger, whose merge no plan step names",
		test: "TestTheHoldOfOneTaskAtStepFencesAndHoldsAgainThatTasksAgentAlone"},
	{file: "internal/workflow/merge_forward.go", fn: "agentTask"}: {calls: 1, how: "the task whose planned step of role the claim works, where it runs no step (scopeOfClaimOn)",
		test: "TestTheTaskOfAnAgentThatRunsNoStepIsTheTaskThePlanNamesItFor"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.askMergerAtEntry"}: {calls: 1,
		how: "the merger, which works the merge of the task that merges, a place no plan step names", test: "TestTheMoveIntoMergingTellsEachLaunchOfTheMergerOnce"},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.awaitChildren"}: {calls: 1,
		how:  "the role the dropped merge forward was asked of, at its planned step of s's task or its last task row where a later plan removed it (mergeForwardAskedWorkerOf), which oneAgent weighs against the claim whose phase the move ends",
		test: "TestTheDroppedMergeForwardOfATasksStepReachesItsOwnAgent"},
	// Senders that carry each recipient's claim, and the role's row where a sender read none.
	{file: "internal/workflow/role_messages.go", fn: "Engine.addressRoles"}: {calls: 2,
		how:  "the claim of a recipient whose sender read none: the architect's, or a role-level message's role row now; every task sender carries its step worker's claim (roleRecipient.claim)",
		test: "TestASettlementTellsItsOwnTasksAgentsOfTheSameRole"},
	// Readers of a role no task has a step of: the production check, the retro after a close, and
	// a start that names neither its plan task nor its claim.
	{file: "internal/workflow/check.go", fn: "Engine.lookStart"}: {calls: 1, how: "the production check's role, which works the issue after its merge and no task's step (workerNamed)",
		test: "TestALooksRetirementReachesTheClaimItsStartReached"},
	{file: "internal/workflow/check.go", fn: "Engine.checkClosed"}: {calls: 1, how: "the production check's role, which works the issue after its merge and no task's step (workerNamed)",
		test: "TestTheMergesCloseSparesTheClaimTheLookRunsOn"},
	{file: "internal/workflow/check.go", fn: "Engine.retireUnreportedLook"}: {calls: 1, how: "the production check's role, which works the issue after its merge and no task's step (workerNamed)",
		test: "TestALooksRetirementReachesTheClaimItsStartReached"},
	{file: "internal/workflow/look_id_boot.go", fn: "Engine.lookTaskGivesAnotherID"}: {calls: 1,
		how: "the production check's role, which works the issue after its merge and no task's step", test: "TestProductionCheckLookIDLive"},
	{file: "internal/workflow/linger.go", fn: "Engine.leave"}: {calls: 1, how: "the production check's role, which works the issue after its merge and no task's step (stepWorker)",
		test: "TestTheMergesCloseSparesTheClaimTheLookRunsOn"},
	{file: "internal/workflow/retro.go", fn: "Engine.stopIssueAfterRetro"}: {calls: 1, how: "the production check's role, which works the issue after its merge and no task's step (stepWorker)",
		test: "TestTheEndOfAChildsRetroSuspendsTheRootsPodAtTheTreesRun"},
	{file: "internal/workflow/retro.go", fn: "Engine.retroHoldsRole"}: {calls: 1,
		how:  "the role's row now, compared with the open retro after a close, which runs after every task's step on the merging task's row (retroAgent)",
		test: "TestARetroAfterACloseIsRunByTheWorkerOnItsRolesStep"},
	{file: "internal/workflow/engine.go", fn: "Engine.claimTargets"}: {calls: 1,
		how:  "the role's row now of each role the issue can hold, only for a claim that comes up after the read of the stored claims, each of which is a target by its own token",
		test: "TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole"},
	{file: "internal/workflow/task_copy.go", fn: "nameStartBranch"}: {calls: 1,
		how: "the role's row, only for a start that names neither its plan task nor its claim, whose task is then the running step of that claim's agent", test: "TestAStartOfATaskNamesItsBranch"},
}

// The reader list of the claim of a step's worker is complete: a call this table does not hold fails,
// so a new reader of a step's worker decides whether it reads its own task's step, and names the
// test that holds it. The daemon's packages are parsed from the module root (walkDaemonSources);
// test files are read for the test names the list points at.
func TestEveryReaderOfAStepsWorkerNamesHowItReads(t *testing.T) {
	found := map[readerSite]int{}
	declared := walkDaemonSources(t, func(site readerSite, node ast.Node) {
		ast.Inspect(node, func(node ast.Node) bool {
			if readsStepWorker(node) {
				found[site]++
			}
			return true
		})
	})

	for _, site := range sortedSites(stepWorkerReaders) {
		pinned := stepWorkerReaders[site]
		calls, reads := found[site]
		switch {
		case !reads:
			t.Errorf("%s's %s reads a step's worker in this test's table and not in the source: remove the entry, or name the function that reads it now", site.file, site.fn)
		case calls != pinned.calls:
			t.Errorf("%s's %s reads a step's worker %d times, want the %d this test's table pins: decide how each new read reads one task's step", site.file, site.fn, calls, pinned.calls)
		}
		if pinned.how == "" {
			t.Errorf("%s's %s says nothing of how it reads a step's worker: say whether it reads one task's step, or why the role's row is right", site.file, site.fn)
		}
		if !declared[pinned.test] {
			t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, pinned.test)
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := stepWorkerReaders[site]; !pinned {
			t.Errorf("%s's %s reads a step's worker %d times and is in no entry of this test's table: decide whether it reads the worker of its own task's step, and write the site, how it reads and the test that holds it here",
				site.file, site.fn, found[site])
		}
	}
}

// recordWorkerReads are record's readers of a step's worker, called through the package or by their
// bare names inside record: the role's row now (WorkerClaim, WorkerClaimOf, ReadWorkerClaim), one
// given row (WorkerClaimOfRow), a task's step (StepWorkerAt), a running step (StepWorkerOfRunning)
// and the claim a planned step's entry will record (PlaceClaim).
var recordWorkerReads = []string{"WorkerClaim", "WorkerClaimOf", "ReadWorkerClaim", "WorkerClaimOfRow", "StepWorkerAt",
	"StepWorkerOfRunning", "PlaceClaim"}

// workflowWorkerReads are internal/workflow's functions that read a step's worker, called by their
// bare names inside the package that declares them.
var workflowWorkerReads = []string{"ScopeWorker", "stepWorkerOf", "rowWorker", "scopeOfClaimOn", "mergeForwardAskedWorker"}

// engineWorkerReads are the selectors of the readers of a step's worker called on a receiver or a
// package other than record and the workers variable: the workflow's Engine methods over a task's
// scope or the role's row now, and ScopeWorker through the workflow package.
var engineWorkerReads = []string{"workerClaim", "stepWorker", "workerNamed", "claimWorks", "scopeWorkerOf", "scopeWorkerNamed",
	"claimWorksOn", "mergeForwardAskedWorkerOf", "ScopeWorker"}

// readsStepWorker is whether node reads the claim of the worker on a role's step: a call of one of
// recordWorkerReads through the package or by its bare name, of one of workflowWorkerReads by its
// bare name, of internal/workflow's stepWorkers.of on the variable every holder of one read of an
// issue's rows names workers, or of one of engineWorkerReads on any other receiver.
func readsStepWorker(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return slices.Contains(recordWorkerReads, fun.Name) || slices.Contains(workflowWorkerReads, fun.Name)
	case *ast.SelectorExpr:
		receiver, named := fun.X.(*ast.Ident)
		switch {
		case named && receiver.Name == "record":
			return slices.Contains(recordWorkerReads, fun.Sel.Name)
		case named && receiver.Name == "workers":
			return fun.Sel.Name == "of"
		default:
			return slices.Contains(engineWorkerReads, fun.Sel.Name)
		}
	}
	return false
}
