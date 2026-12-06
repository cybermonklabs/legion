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
// function that reads record.Issue's Running, or calls its RunningAt, RunsAt, RolesAt, WorkerOf,
// IssueWorkerAt, StepOf or FirstOpenStep, or internal/workflow's OpenStepsOf or OpenRoleSteps,
// with how many times it does and the behaviour tests that hold what it does with what it reads.
// An issue of several tasks has several running steps, so each reader decides which of them it
// reads: all of them (a resume path reaches each running step's claim, OpenStepsOf), the ones at
// one phase (RunningAt), or the one of one task (StepOf, WorkerOf), which the claim's work names
// (record.ClaimTaskOf) or the pull request's branch does (record.PullRequest.Task). A reader of one
// role for the issue, record.Issue.StepRole, record.Issue.RoleAt or internal/workflow's
// OpenPhaseRole, would read one step of several, and so would a reader of the step of a role's
// agent name, record.Issue.StepOfAgent, and a reader of the first step at a phase for a task's
// question, record.Issue.WorkerAt: a read of any of those names fails the test.
//
// A reader this list does not hold fails the test, so a new one is decided, and named with the test
// that holds it, rather than reading one step of several by chance.
var runningStepsReaders = map[readerSite]inventoryReader{
	{file: "internal/admit/admit.go", fn: "Admission.phaseWorkersOf"}: {calls: 1, tests: []string{
		"TestControllerTickNamesTheSilentIssues", "TestTheEntryRepairSendsEachStepTheEntryOfItsOwnRow"}},
	// Each step of a member that takes work, which a promotion starts on that step's own task.
	{file: "internal/admit/admit.go", fn: "Admission.startMidPhaseMembers"}: {calls: 1, tests: []string{
		"TestAPromotionStartsEachRunningStepOfAMember", "TestAPromotionStartsBothOwnersOfAMemberOfTwoRunningSteps"}},
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}: {calls: 1, tests: []string{"TestAWaitByDesignIsNeverToldAsAStall"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}: {calls: 1, tests: []string{
		"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine"}},
	// The step of the task a retry of a phase worker's claim names (record.ClaimTaskOf), held or not,
	// where it is the claim's role's, judged by TaskWorksAt.
	{file: "internal/api/claimstart.go", fn: "taskRetry"}: {calls: 1, tests: []string{"TestARetryOfAClaimRestartsTheStepOfItsOwnTask"}},
	{file: "internal/api/owed.go", fn: "owedBy"}: {calls: 1, tests: []string{
		"TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed", "TestOwedReadsTheMergeForwardOfTheCompletingTasksOwnStep"}},
	{file: "internal/daemon/issue_reads.go", fn: "issueRecords.implementing"}: {calls: 1, tests: []string{
		"TestAMissingPullRequestIsOfTheCompletingTask", "TestAHeldTaskIsNotToldItsPullRequestIsMissing"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.heldStartRefused"}: {calls: 1, tests: []string{
		"TestAStartRowLaunchesTheAgentOfAHeldClaimAgainOnlyWhenSomeoneDecidedIt"}},
	// The running steps of the role a start that names no plan task brings back, at the phase the
	// start names or at any phase for a wake, that take work: a role with such a step is brought back
	// for it whatever task is stopped beside it, and one with none is finished where it is a stopped
	// step's role.
	{file: "internal/daemon/outbox.go", fn: "outbox.stoppedStepsRoleStart"}: {calls: 1, tests: []string{
		"TestAStartOfAStoppedStepsRoleFinishesThoughAnotherTaskKeepsTheIssueUnheld"}},
	// The claim of each step that takes work, by that step's own phases row, which a paused cancel of
	// a release arms a backstop for.
	{file: "internal/daemon/outbox.go", fn: "outbox.pausedCancel"}: {calls: 1, tests: []string{
		"TestAPausedCancelArmsTheClaimOfEachOpenStepByItsOwnRow"}},
	{file: "internal/daemon/workflow.go", fn: "workflowRuntime.phaseRole"}: {calls: 1, tests: []string{"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}: {calls: 1, tests: []string{
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 1, tests: []string{
		"TestProjectShowsARootsArchitectHandshake", "TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven"}},
	// The step each agent of a member runs, judged by HoldsStep, beside the member's own standing
	// for a member that runs none.
	{file: "internal/record/design_news.go", fn: "untold"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken", "TestTheRecordsReadersOfAHeldOrStoppedTaskJudgeTheAgentsOwnStep"}},
	{file: "internal/record/design_news.go", fn: "newsRecords"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken", "TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken",
		"TestOwedNewsWeighsAMemberThatRunsNoStepOnEveryRecordOfItsAgents", "TestTheRecordsReadersOfAHeldOrStoppedTaskJudgeTheAgentsOwnStep"}},
	{file: "internal/record/news_holders.go", fn: "NewsClaims.HoldsRecord"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/record/news_holders.go", fn: "PhaseHolder"}: {calls: 1, tests: []string{
		"TestOnlyAPhaseWorkerHoldsAMembersPhase", "TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}: {calls: 1, tests: []string{
		"TestMergeForwardHoldsTheRoleOfTheRunningStepAtStep", "TestAHoldOrALandedGoesToTheWorkerOfThePhaseItNames"}},
	{file: "internal/record/record.go", fn: "IssueStanding"}:   {calls: 1, tests: []string{"TestTheIdleViewReadsEachRunningStep"}},
	{file: "internal/record/record.go", fn: "Issue.RunningAt"}: {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	// Every running step of the role, each read from its own phases row: the claim the steps' rows
	// name where they name one claim, else the role's own token, for a reader that holds the role
	// alone (a ready, an operator's spawn, the state's entry given).
	{file: "internal/record/record.go", fn: "RoleStepsClaim"}: {calls: 1, tests: []string{
		"TestRoleStepsClaimReadsEachRunningStepsOwnRow", "TestAnOperatorsSpawnOfARoleReachesTheClaimOfItsStepsAgent",
		"TestAnIssueShowsTheEntryItsStepsWorkerWasGiven"}},
	{file: "internal/record/record.go", fn: "Issue.RunsAt"}: {calls: 1, tests: []string{
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused", "TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed"}},
	{file: "internal/record/record.go", fn: "Issue.RolesAt"}: {calls: 1, tests: []string{
		"TestAWaitByDesignIsNeverToldAsAStall", "TestArchitectUnchangedByABackwardMoveFromAdmitted"}},
	// The role of one task's running step at a phase, and the phase's own role where that task runs
	// no step there.
	{file: "internal/record/record.go", fn: "Issue.WorkerOf"}: {calls: 1, tests: []string{
		"TestTheRecordsReadersOfAHeldOrStoppedTaskJudgeTheAgentsOwnStep", "TestMergeForwardHoldsTheRoleOfTheRunningStepAtStep",
		"TestEachReaderOfAHeldOrStoppedTaskJudgesTheTaskItsDecisionIsAbout", "TestOwedReadsTheMergeForwardOfTheCompletingTasksOwnStep"}},
	// The role that works the issue as a whole at a phase: its first step there no hold holds, else
	// its first, for a reader that tells of the issue (the state, the root architect's start, the
	// news of a member that runs no step).
	{file: "internal/record/record.go", fn: "Issue.IssueWorkerAt"}: {calls: 1, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven",
		"TestTheRecordsReadersOfAHeldOrStoppedTaskJudgeTheAgentsOwnStep", "TestTheArchitectTaskOfEachShape"}},
	{file: "internal/record/record.go", fn: "Issue.FirstOpenStep"}: {calls: 1, tests: []string{
		"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	// A held holder is stopped only where none of its steps takes work.
	{file: "internal/record/holder_state.go", fn: "HolderStateOf"}: {calls: 1, tests: []string{
		"TestAHeldHolderWhoseStepTakesWorkIsNotStopped"}},
	// The running steps of one task at one phase, judged by HoldsStep: the one rule of whether a task's
	// work at a phase goes out, whatever another task keeps the issue standing in.
	{file: "internal/record/record.go", fn: "Issue.TaskWorksAt"}: {calls: 1, tests: []string{
		"TestAHeldOrStoppedTasksWorkHoldsNowhereBesideAnotherTasksStep", "TestPhaseHoldsDropsAHeldTasksDeliveryBesideAnotherTasksAct"}},
	{file: "internal/record/project.go", fn: "acceptedAncestorHolding"}: {calls: 1, tests: []string{
		"TestALastMergeWaitsForAnAdmittedChildThatStillRunsItsMerge"}},
	{file: "internal/record/record.go", fn: "Issue.StepOf"}: {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	// The step of the agent of a key's claim, record.ClaimTaskOf's source for a claim that is not its
	// role's own.
	{file: "internal/record/claim_task.go", fn: "stepOfAgent"}: {calls: 1, tests: []string{
		"TestTheTaskOfAClaimIsWhatItsWorkNamesNeverItsAgentsName", "TestAStepThatWaitsForItsAgentIsNoRunningStep"}},
	// The running steps at one phase of work that names no plan task, judged by HoldsStep: an unheld
	// retro or merge there holds it beside another task's hold, on the issue's standing.
	{file: "internal/record/record.go", fn: "PhaseHoldsNamingNoTask"}: {calls: 1, tests: []string{
		"TestHoldsStartHoldsNoStartOfThePhaseAHoldIsFrom", "TestAHeldOrStoppedTasksWorkHoldsNowhereBesideAnotherTasksStep"}},
	{file: "internal/record/record.go", fn: "Issue.StepIsOf"}: {calls: 1, tests: []string{"TestAReportOfADeploymentRoleThatRunsNoStepThereMovesNothing"}},
	{file: "internal/record/store.go", fn: "scanIssue"}: {calls: 1, tests: []string{
		"TestAnIssueReadsEachOfItsRunningSteps", "TestAnIssueOfOneTaskReadsTheStepItStandsAtInEveryPhase"}},
	{file: "internal/record/store.go", fn: "WorkingRoles"}: {calls: 1, tests: []string{
		"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice", "TestArchitectUnchangedByAWorkersCompletionAtAdmitted",
		"TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask", "TestASettlementTellsTheRoleOfTheStepAStopEnded"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{"TestTheArchitectTaskOfEachShape"}},
	// The step that takes work of the task a claim's work names, which a ready gives its task and the
	// silence repair weighs, and the one step of a run with no plan rows.
	{file: "internal/workflow/catch_up.go", fn: "claimsOpenStep"}: {calls: 2, tests: []string{
		"TestTheReadyOfAClaimReachesTheStepOfTheTaskItsWorkNames", "TestEachResumePathReachesEachRunningStep"}},
	// The ready's cheap role guard precedes its claim read when no earlier reader needed the run.
	{file: "internal/workflow/catch_up.go", fn: "Engine.readyWorkerTask"}: {calls: 1, tests: []string{
		"TestAWorkersReadyReadsTheIssuesPhasesRowsOnce", "TestArchitectUnchangedByAReadyWorkerOfAnIssueAtAdmitted"}},
	// Whether any step of a role takes work, the role as a whole, which a silent worker's rule and the
	// silence repair's cheap refusal read.
	{file: "internal/workflow/effects.go", fn: "unpromptedPhaseWorker"}:    {calls: 1, tests: []string{"TestEachResumePathReachesEachRunningStep"}},
	{file: "internal/workflow/silence.go", fn: "Engine.phaseWorkerRecord"}: {calls: 1, tests: []string{"TestEachResumePathReachesEachRunningStep"}},
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}:           {calls: 1, tests: []string{"TestArchitectUnchangedByABackwardMoveFromAdmitted"}},
	// The start whose step waited for its agent and starts now, which reads the issue's running steps
	// again so its copy holds that step: every running step of the issue, read from the store.
	{file: "internal/workflow/effects.go", fn: "Engine.waitForAgent"}: {calls: 1, tests: []string{
		"TestAStepWaitsForItsAgentInAnotherTask", "TestAFreedAgentTakesTheStepThatWaitedLongest"}},
	// The running steps of the issue a release of a hold starts again, read fresh after the hold's
	// task is released, so the restart reads the step of each task the release put back.
	{file: "internal/workflow/engine.go", fn: "Engine.retryPhase"}: {calls: 1, tests: []string{"TestAnIssueHeldAtTheReleaseIsRetriedAsBefore"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1, tests: []string{
		"TestEveryPhaseHolderAndTheRootArchitectAreToldTheGateClosedAndOpened"}},
	{file: "internal/workflow/gate.go", fn: "acceptingStepAgent"}: {calls: 1, tests: []string{
		"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt",
		"TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent"}},
	{file: "internal/workflow/idle.go", fn: "IdleOpenSteps"}:   {calls: 1, tests: []string{"TestTheIdleReleaseTakesNoClaimOfARunningStep"}},
	{file: "internal/workflow/line.go", fn: "Engine.moveTask"}: {calls: 2, tests: []string{"TestAMoveOfTheTaskSetsTheRoleOfItsStep"}},
	// The running steps of the issue a leave writes, and those the end of a next change with no pull
	// request writes: the ones the move of its last task left (to done at a leave, to verifying at the
	// change's end), read fresh by that move (moveTask), none for a task moved to done or left.
	{file: "internal/workflow/linger.go", fn: "Engine.endTasks"}: {calls: 2, tests: []string{
		"TestTheTaskPlaceAndThePhaseMoveInOneWrite", "TestAChangeWithNoPullRequestEndsWhenItsCheckPasses"}},
	// The role of a held task's own step at the phase the hold is from, which its held notice names
	// and a retry of its hold starts again, whatever other task works a step of the same phase.
	{file: "internal/workflow/plan_stop.go", fn: "heldStepRole"}: {calls: 1, tests: []string{
		"TestAFailedClaimOfOneRoleHoldsItsTaskAndTheTaskOfAnotherGoesOn", "TestACarriedRootResumesFromTheApprovedHeadAndTheHold"}},
	// The running step at its merge of the task whose pull request a queue removal or a merge
	// state's read names, which a hold of its issue from merging holds (MergingAt, Issue.HoldsStep).
	{file: "internal/workflow/pullrequest.go", fn: "taskMergingAt"}: {calls: 1, tests: []string{
		"TestAMergeHeldWithItsIssueIsNoMergeTheWorkflowWorks", "TestAQueueRemovalOfOneTasksPullRequestReachesItsMerger"}},
	{file: "internal/workflow/resume.go", fn: "Engine.suspendedPhaseOwners"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheBootsResumeReadsRoleForAndStartsNoArchitectAtAdmittedOrAccepting"}},
	// The running steps of the task whose branch the settled pull request is on, where its copy
	// stands (settlementReach, ownSteps).
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{
		"TestASettlementMovesNothingAndTellsTheThreeRoles", "TestASettlementTellsTheRoleOfTheStepAStopEnded",
		"TestAFactOfThePullRequestOnTheIssuesBranchReachesTheTaskThatHoldsIt", "TestAReviewOfOneTasksPullRequestMovesThatTask"}},
	// The readers that turn a fact into a task's scope read no running step: the task is the one
	// record.ClaimTaskOf names from the fact (completionScope, backwardScope, scopeOfRoleOn) or the
	// promotion's step names (PromotedScope).
	// Every running step of the claim's role whose own phases row names the claim, each judged by
	// HoldsStep, and the one step of a run with no plan rows: whether any queued start wakes the
	// claim is the claim's question, which no one task answers.
	{file: "internal/workflow/stranded.go", fn: "strandedStep"}: {calls: 1, tests: []string{
		"TestStrandedNamesTheClaimsNothingWillWake", "TestEachReaderOfAHeldOrStoppedTaskJudgesTheTaskItsDecisionIsAbout",
		"TestAStrandedClaimWhoseOwnStepIsHeldIsWokenByAStartAtTheIssuesPhase"}},
	{file: "internal/workflow/wake.go", fn: "OpenRoleSteps"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestControllerTickNamesTheSilentIssues"}},
	{file: "internal/workflow/wake.go", fn: "OpenStepsOf"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestAnArchitectGetsNoBackstop",
		"TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole"}},
	{file: "internal/workflow/wake.go", fn: "OpenWorkers"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestAnArchitectGetsNoBackstop"}},
	// The open steps of the task whose branch the settled pull request is on (settlementReach,
	// ownSteps).
	{file: "internal/workflow/wake.go", fn: "settlementWakeRoles"}: {calls: 1, tests: []string{
		"TestASettlementOfOneTasksPullRequestWakesThatTaskAlone", "TestEachReaderOfAHeldOrStoppedTaskJudgesTheTaskItsDecisionIsAbout"}},
	// Every open step of the issue, for a settlement of the whole issue: of a run with no plan rows,
	// or of a pull request on a branch no one task holds (settlementReach's zero task).
	{file: "internal/workflow/wake.go", fn: "settlementWakeRolesOfIssue"}: {calls: 1, tests: []string{
		"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker"}},
	// The open steps of the task whose branch the settled pull request is on (settlementReach,
	// ownSteps), each woken by the claim its own phases row names.
	{file: "internal/workflow/wake.go", fn: "Engine.wakeOnSettlement"}: {calls: 1, tests: []string{
		"TestAWakeStartsTheWorkerOfTheRolesStep", "TestASettlementTellsNoRecipientWhoseClaimItWoke"}},
	// The running steps at the owner's acceptance, for a settlement of the whole issue: any of them
	// that no hold holds (record.Issue.HoldsStep), whichever task it is of, wakes the owning
	// architect; a hold from another phase holds none of them. A settlement of one task reads that
	// task's work at accepting instead (taskAtAcceptance, record.Issue.TaskWorksAt).
	{file: "internal/workflow/wake.go", fn: "issueAtAcceptance"}: {calls: 1, tests: []string{
		"TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt", "TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker",
		"TestEachReaderOfAHeldOrStoppedTaskJudgesTheTaskItsDecisionIsAbout"}},
}

// goneRunningReaders is the names of a reader of one role for an issue, by the package that would
// declare each: a read of any of them fails the test.
var goneRunningReaders = map[string][]string{
	modulePath + "/internal/record":   {"StepRole", "RoleAt", "StepOfAgent", "WorkerAt"},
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
// record.Issue's Running, RunningAt, RunsAt, RolesAt, WorkerOf, IssueWorkerAt, StepOf or
// FirstOpenStep, or a use of internal/workflow's OpenStepsOf or OpenRoleSteps; the name of a gone
// reader (goneRunningReaders) for a selection or a use of one of those; and "" for anything else.
func readOfRunningSteps(info *types.Info, node ast.Node) string {
	switch read := node.(type) {
	case *ast.SelectorExpr:
		selection := info.Selections[read]
		if selection == nil || !isRecordIssue(selection.Recv()) {
			return ""
		}
		switch name := read.Sel.Name; name {
		case "Running", "RunningAt", "RunsAt", "RolesAt", "WorkerOf", "IssueWorkerAt", "StepOf", "FirstOpenStep":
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
		if used.Pkg().Path() == modulePath+"/internal/workflow" && slices.Contains([]string{"OpenStepsOf", "OpenRoleSteps"}, used.Name()) {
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
