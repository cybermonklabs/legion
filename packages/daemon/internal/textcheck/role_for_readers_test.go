package textcheck

// The branch of dispatch://INFRA-2614 wrote this check in internal/workflow's role_for_test.go;
// it moved here because it walks every .go file of the module, test files included, and a row
// keyed on a file of internal/workflow would put every test file of packages/daemon - this
// package's and the live tests' among them - on daemon-go's filter (dispatch://INFRA-1413).
//ci:reads packages/daemon/**/*.go walks every .go file under packages/daemon (../..,) and TestEveryReaderOfRoleForLeavesTheArchitectUnchanged parses each one

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The list of every reader of phase.RoleFor stands here, and not beside the table of what RoleFor
// answers (internal/workflow's role_for_test.go, TestRoleForAnswersEveryPhaseOfPhaseAll), because
// the check reads every Go file of packages/daemon, test files included, for the test names the
// list points at. A test of internal/workflow that read them would put every test file of the
// module on the filter of the daemon's Go job, this package's and the live tests' among them, so
// an edit to one of those would start that job's whole suite. This package's job already reads
// that set for TestEveryCreatedDatabaseIsAFileCopy, and the check needs nothing a product package
// compiles: it parses source.

// readerSite is one function of the daemon that a reader list of this package holds - a reader of
// phase.RoleFor or one of its forwarders (readsRoleFor), of an issue's running steps
// (running_steps_readers_test.go), a reader or writer of the news record (news_ledger_test.go), or
// a reader of an issue's pull request (pull_request_readers_test.go): the file it is in, relative
// to the module root, and its name, a method's prefixed with its receiver type.
type readerSite struct{ file, fn string }

// roleForReader is what the reader list pins for one site: how many times the function reads
// RoleFor, and the behaviour tests that hold what the site does with the answer today. The first
// holds its answer for a phase the architect works; where a task of the deployment's roles added
// the read or moved it onto a forwarder, the failing test of that task follows, which holds its
// answer at step, where the forwarder names the role the plan gives the running step.
type roleForReader struct {
	calls int
	tests []string
}

// roleForReaders is every non-test reader of phase.RoleFor in the daemon, read directly or through
// one of its forwarders (internal/workflow's RoleFor, record.Issue.RunningAt and Walk.RoleAt), and the
// tests that hold each one's behaviour. A reader is a call, or the function passed as a value to a
// caller that calls it. Four of them have a guard of their own for admitted, the phase RoleFor
// answers the architect for: Walk.endingRole reads the role whose step a move ends, which
// noticeFor leaves out of the notice of the move out of admitted; Engine.leftItsPhase records
// no worker's completion while the issue stands at admitted; the completion's entry fence
// (intake.EntryFence, which the completion route and the workflow's handoff both ask) answers a
// completion at admitted as one of a phase its role does not work; and the stalled-tree
// notice's reason tells an issue at admitted as standing in a phase no role works, the words it
// wrote before RoleFor named the architect there. Every other site reaches its answer through a
// guard that starts, resumes or reports no architect as a phase worker (OpenStepsOf answers no
// step of the architect's, so the paths that read it are no readers here, and
// TestEveryReaderOfTheRunningStepsNamesItsTest holds them), or names the role an admitted root's
// entry numbers are of, or names the architect in the
// notice of a task its owner stopped in the architect's phase, where the stop ends no process
// (Engine.taskStopped, at admitted as at accepting), or answers the issue's own phase for the
// architect's completion there, as its reader took the issue's phase while RoleFor named no role
// (phase.Of, and the completion route's answerCompletion, which reads the phase LeftBy answers
// where the role does not work the issue's), or reads only the places of a plan's steps, which
// admitted never is (reportsBefore, Walk.RoleAt, Engine.startAtFirstStep and Engine.startReady,
// which read their task's first step: a planner's, an implementer's or a role of the deployment's,
// as plan.Supported holds every task to an implementer step with each tester, reviewer and
// acceptance step after it, and record.StoredPlan.Running, which reads the step, the retro or the
// merge a running task stands at, and answers an error for a task that stands at no act), or reads
// the retro's own
// phase (retroHeldNotice and Engine.StartHeldRetro, which run only for a parent held before its
// retro for the issues beneath it, and RetroAgentRole, which names the agent of the retro
// after a close by the retro's phase alone, the implementer, never the architect, even for an
// issue that closes at admitted), or answers RoleFor's role for every phase but step to the
// readers this list holds (record.RunningOf, read through record.Issue.RunningAt), or reads the
// phase a held issue's retry restores only past the refusal of a plan's own hold, which is the one
// hold an issue at admitted takes (Engine.retryOrEscalate, for the retry of a named claim), or
// never reads
// admitted at all because a check before it refuses that phase, which is what each named test
// holds it to. A parent's wait on its open children (awaiting_children.go, dispatch://INFRA-3320)
// is of the last kind: each of its readers runs only past record.OpenChildHolds, which refuses
// admitted, or on the start a hold kept, which is never admitted's. Where one reads accepting's
// architect it starts no phase worker: the return of a parent whose pull request merged during
// the wait starts what a move into accepting starts, a child's failed architect again and the
// accepting step's run (ReturnFromChildren, through start and startStandingStep in
// internal/workflow's effects.go), and the stop holds accepting with no role told
// (StopForChildren), since the architect's notice tells it. The return reads the role of the step
// at the place it returns to on a task with plan rows (Walk.RoleAt), so a return to a step of a
// role the deployment defines starts that role. The release of a hold reads the held phase's role
// for the restart (retryPhase), and a held phase is never admitted. The entry the phase's role
// stands on is read for R9's exemption of a move out of retro or merging (samePhaseExempt) only
// past record.OpenChildHolds, by the stop and by the guard on a start of the phase the issue
// stands in, so it reads accepting's architect at most and never admitted's. The owner walk reads
// no role: where it starts is its caller's to say (record.NoticeStartsAtParent, for a notice).
//
// A reader this list does not hold fails the test, so a new one is decided rather than taking
// whatever RoleFor answers at admitted.
var roleForReaders = map[readerSite]roleForReader{
	{file: "cmd/legion/main.go", fn: "entriesBehind"}: {calls: 1, tests: []string{"TestStatePlainNamesTheRolesBehindTheirEntryAndTheRootsTheStateNamesAnArmFor"}},
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}: {calls: 1, tests: []string{
		"TestAWaitByDesignIsNeverToldAsAStall", "TestTheAdmissionReadsTheRunningDeploymentRole"}},
	{file: "internal/api/handoff.go", fn: "server.answerCompletion"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByItsCompletionAtAdmitted", "TestADeploymentRoleReportsWithAVerdictAndACommit"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}: {calls: 1, tests: []string{
		"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine", "TestTheOperatorRetriesADeploymentRolesClaim"}},
	// What a phase worker's claim owes: the role that works its issue's phase, read from the issue,
	// so at step the role of the running step. The architect never reaches it (isPhaseWorker).
	{file: "internal/api/owed.go", fn: "owedBy"}: {calls: 1, tests: []string{
		"TestClaimOwedFollowsThePhaseAsTheWorkflowMovesTheIssue", "TestClaimOwedIsNothingForARoleWhosePhaseAnotherRoleWorks",
		"TestClaimOwedAtAStepIsTheRunningStepsRoles"}},
	// Whether the task the per-issue read judges stands in implementing, for an issue with plan
	// rows: an unheld running step of that task at implementing, which no step at admitted is.
	{file: "internal/daemon/issue_reads.go", fn: "issueRecords.implementing"}: {calls: 1, tests: []string{
		"TestAMissingPullRequestIsOfTheCompletingTask", "TestAHeldTaskIsNotToldItsPullRequestIsMissing"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByItsCompletionAtAdmitted", "TestADeploymentRoleReportsWithAVerdictAndACommit",
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/phase/phase.go", fn: "Of"}: {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	// The role of the issue's running step at its phase, and of the phase where no step runs at it.
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 2, tests: []string{
		"TestProjectShowsARootsArchitectHandshake", "TestTheServedStateNamesTheRunningDeploymentRole"}},
	// The worker of the place an issue stands at that a merge forward's hold and landed reach:
	// Engine.mergeForward, heldWorker, which the start's hold and the completion fence read, and
	// Engine.mergeForwardLanded read it, the engine's two through Engine.mergeForwardWorker, which
	// tells no role the deployment lost. At admitted it answers the architect, whom
	// MergeForwardReaches reaches with neither message, so the architect is told nothing there, as at
	// accepting. A merge forward is never asked at admitted in any case (classify.MergeForwardStands:
	// admitted stands on no task's line).
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}: {calls: 2, tests: []string{
		"TestAHoldOrALandedGoesToTheWorkerOfThePhaseItNames", "TestAMergeForwardAtAStepOfADeploymentRoleTellsThatRole",
		"TestAMergeForwardTellsNoRoleTheDeploymentLost"}},
	// The worker a merge forward's review tells beside the architect: the role of the phase the row
	// names, and at step the role of the running step, which the landing writes into the row
	// (MergeForwardMessage.Worker), since the review is delivered with no issue to read it from.
	{file: "internal/record/outbox.go", fn: "MergeForwardMessage.Tells"}: {calls: 1, tests: []string{
		"TestAMergeForwardTellsTheWorkerOfThePhaseInEveryOrder", "TestTheReviewOfAMergeForwardAtAStepTellsTheStepsRole"}},
	{file: "internal/record/plan.go", fn: "StoredPlan.Running"}: {calls: 1, tests: []string{
		"TestALaterVersionChangesTheTextOfARunningTaskAlone", "TestRunningNamesTheRoleOfEachRunningActAndRefusesAPlaceNoRoleWorks"}},
	// The role of the one step of an issue with no plan rows, the role of its phase.
	{file: "internal/record/record.go", fn: "RunningOf"}: {calls: 1, tests: []string{
		"TestAnIssueReadsEachOfItsRunningSteps", "TestAnIssueReadsTheRoleOfItsRunningStep"}},
	{file: "internal/record/record.go", fn: "stepOfRow"}: {calls: 1, tests: []string{
		"TestAnIssueReadsEachOfItsRunningSteps", "TestTheRunningStepOfAnIssueOfOneTaskIsTheBasesOpenRoleInEveryPhase"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{
		"TestTheArchitectTaskOfEachShape", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	// A parent's wait on its open children: the return reads the role of the phase on an issue
	// with no plan rows and of the step at its place on a task with them, for each start it sends
	// (goBack, which ReturnFromChildren calls for each).
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.goBack"}: {calls: 2, tests: []string{
		"TestAParentWhosePullRequestMergedGoesBackToTheStartItHeld"}},
	{file: "internal/workflow/effects.go", fn: "RoleFor"}: {calls: 1, tests: []string{"TestRoleForAnswersEveryPhaseOfPhaseAll"}},
	// The role the move starts, read by the phase on an issue with no plan rows and by the place on
	// a task with them.
	{file: "internal/workflow/engine.go", fn: "Engine.transition"}: {calls: 2, tests: []string{
		"TestAnApprovalMovesTheIssueIntoAcceptingStartingNobody", "TestAnIssueAtAdmittedRunsNoStep",
		"TestADeploymentRoleOfAnyTypeStartsAndReports"}},
	// The requester's role, twice, and the roles of the two earlier places that run as step.
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}: {calls: 4, tests: []string{
		"TestArchitectUnchangedByABackwardMoveFromAdmitted", "TestABackwardMoveToStepNamesWhichStep", "TestADeploymentRoleMovesItsTaskBack"}},
	// The agent of an accepting member's architect step (record.Issue.RunningAt of accepting), whose
	// record the gate's opening settles where an architect holds the member in the holder form
	// (Engine.tellGateMoved, Engine.settleChildArchitectOpenings). It reads accepting's own step
	// alone, and both readers ask it only of a member standing in accepting, so it is never asked at
	// admitted, where no step runs and it would answer none. At accepting it answers the architect
	// for an issue with no plan rows, the agent record.RunningOf names for that step.
	{file: "internal/workflow/gate.go", fn: "acceptingStepAgent"}: {calls: 1, tests: []string{
		"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt",
		"TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent"}},
	// The first place of a task's line whose work a hook's role does, whose agent a work-back hook
	// that a task of a plan of several fired prompts (hookWorker). It reads only the places of a
	// task's steps, its retro and its merge, which admitted never is, and a hook names no architect
	// (config's readHookRoles), so the architect it answers at accepting matches no role a hook names.
	{file: "internal/workflow/hooks.go", fn: "taskPlaceOf"}: {calls: 1, tests: []string{
		"TestTwoTasksOfOneIssueKeepTheirOwnCounts", "TestTheIssuesMessagesOfATasksCountsNameTheTask"}},
	// The retro's role, the merge's, and the role a step's role runs as.
	{file: "internal/workflow/line.go", fn: "Walk.RoleAt"}: {calls: 3, tests: []string{"TestADeploymentRoleOfAnyTypeStartsAndReports"}},
	// A stored merge waits for the merger. The role is read only at a merge place, never at
	// admitted or at a step the architect owns.
	{file: "internal/workflow/line.go", fn: "waitAgentOf"}: {calls: 1, tests: []string{"TestTwoMergesOfOneIssueAreOneAtATime"}},
	// The role whose step a move ends (Engine.transition, Engine.arrive, Engine.holdBeforeRetro and
	// endOfTransition read it), read by the place on a task with plan rows and by the phase on an
	// issue with none.
	{file: "internal/workflow/line.go", fn: "Walk.endingRole"}: {calls: 2, tests: []string{
		"TestThePhaseFinishedNoticeOutOfAdmittedCarriesNoRole", "TestAHeldStepOfTheDeploymentNamesItsRole"}},
	{file: "internal/workflow/plan_stop.go", fn: "Engine.startAtFirstStep"}: {calls: 1, tests: []string{
		"TestATodoOnAStoppedRootStartsItsTaskAtStepOne", "TestARetryOfADeploymentStepRestartsItsRole"}},
	// The role of the step the stop ended, and of the phase where no step of the task ran.
	{file: "internal/workflow/plan_stop.go", fn: "Engine.taskStopped"}: {calls: 2, tests: []string{
		"TestStopTaskHoldsTheIssueAndStopsTheStep", "TestAStopReachesTheDeploymentRoleThatRuns"}},
	// The role of the held step, read at the phase the hold is from: of a copy read for one task,
	// that task's own step there (RunningAt), else the first role that works the phase, and the
	// phase's own where none does: the held notice's (HeldNotice) and a retry's (Engine.retryHold,
	// Engine.retryPhase).
	{file: "internal/workflow/plan_stop.go", fn: "heldStepRole"}: {calls: 2, tests: []string{
		"TestACarriedRootResumesFromTheApprovedHeadAndTheHold", "TestAHeldStepOfTheDeploymentNamesItsRole",
		"TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks", "TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn"}},
	// The roles of the steps at a phase, a failed claim's (Engine.claimFailed), a late report's
	// (Engine.leftItsPhase) and an operator's restart's (Engine.restartPhase) through worksAt.
	{file: "internal/workflow/plan_stop.go", fn: "rolesAt"}: {calls: 1, tests: []string{
		"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice", "TestAHeldStepOfTheDeploymentNamesItsRole",
		"TestArchitectUnchangedByAWorkersCompletionAtAdmitted", "TestALateCompletionBeforeADeploymentStepIsTakenAndMovesNothing",
		"TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask", "TestARetryOfADeploymentStepRestartsItsRole"}},
	{file: "internal/workflow/retro.go", fn: "RetroAgentRole"}: {calls: 1, tests: []string{"TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro"}},
	{file: "internal/workflow/retro_hold.go", fn: "Engine.StartHeldRetro"}: {calls: 1, tests: []string{
		"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro", "TestAHeldRetroAfterADeploymentStepGetsItsReport"}},
	{file: "internal/workflow/retro_hold.go", fn: "retroHeldNotice"}: {calls: 1, tests: []string{"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro"}},
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{
		"TestASettlementMovesNothingAndTellsTheThreeRoles", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole",
		"TestAFactOfThePullRequestOnTheIssuesBranchReachesTheTaskThatHoldsIt", "TestAReviewOfOneTasksPullRequestMovesThatTask"}},
	// The role of a waiting act the freed agent can start: a step, retro or merge, never the
	// architect's at admitted.
	{file: "internal/workflow/run_end.go", fn: "Engine.handOn"}: {calls: 1, tests: []string{
		"TestAFreedAgentTakesTheStepThatWaitedLongest", "TestAnAgentFreedByAMoveToANextStepGoesToItsWaiter",
		"TestTwoMergesOfOneIssueAreOneAtATime"}},
	{file: "internal/workflow/standing.go", fn: "reportsBefore"}: {calls: 1, tests: []string{"TestATaskNamesItsWorkingCopyItsStepAndTheReportsBeforeIt"}},
	// The role the step's agent runs the step as, which its start compares with the role the
	// agent's claim holds now (Engine.keepStartTotals, record.AgentLaunches.StartTotals): the
	// role of the issue's running step at the step's phase (workerAt), not the step's own role
	// (standing.role), which names acceptance where the architect's claim runs accepting's step. No
	// step stands at admitted (stepAt), so it is never asked there; at accepting it answers the
	// architect, the role of the claim acceptingAgent names. Engine.startAgent, Engine.startStep,
	// TreeCatchUp and awaiting_children's R9 readers read it.
	{file: "internal/workflow/steps.go", fn: "workerAt"}: {calls: 1, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestTheStartOfADeploymentStepNamesItsAgent",
		"TestAKeyedAgentsStepOfAnotherRoleCountsOnlyThatRolesLaunch",
		"TestTheAdmissionPassStopsAStartedParentAnOpenChildHolds", "TestParentWaitsHoldsEveryPhaseStart"}},
	{file: "internal/workflow/steps.go", fn: "Engine.upgradedStart"}: {calls: 1, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestATaskMovesToItsRowsPlaceAndCountsItsReturn"}},
	// The agent whose record of the approved design an entry writes (Engine.baselineTold, read by
	// Engine.enter and by startNamedStep's start of accepting's step) and the agents of the task's
	// earlier step runs: at a step of the plan the step's agent, and otherwise the agent of the role
	// that works the place, as record.RunningStep.Agent names it (the retro's role, the merge's, and
	// the role a step's role runs as). It reads only the places of a task's steps, its retro and its
	// merge, which admitted never is: an entry the walk places nowhere names its role's agent instead,
	// and no step stands at admitted (TestAnIssueAtAdmittedRunsNoStep). At accepting it answers the
	// architect for an issue with no plan rows, the agent record.RunningOf names for that step.
	{file: "internal/workflow/steps.go", fn: "agentOf"}: {calls: 1, tests: []string{
		"TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent", "TestAnIssueAtAdmittedRunsNoStep",
		"TestALaterEntryKeepsTheHolderRowItsFirstEntryWrote", "TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask"}},
	// The role of the first step of each task whose needs are done, the step the ready start moves
	// the task into (Walk.RoleAt of step 1), never admitted.
	{file: "internal/workflow/tasks.go", fn: "Engine.startReady"}: {calls: 1, tests: []string{
		"TestEachTaskStartsWhenItsNeedsAreDone", "TestALostRoleAtTheFirstStepOfATaskOfSeveralStopsIt"}},
	// Whether a task stands at its owner's acceptance, the running step at accepting alone, which a
	// CI settlement wakes the owning architect for (Engine.settlementWaker); never admitted.
	{file: "internal/workflow/wake.go", fn: "ownersAcceptance"}: {calls: 1, tests: []string{
		"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker", "TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt",
		"TestASettlementOfOneTasksPullRequestWakesThatTaskAlone"}},
	// The role of a held claim's start that meets its phase waiting on it, read with the issue, so
	// at step it is the role of the running step.
	{file: "internal/daemon/outbox.go", fn: "outbox.heldStartRefused"}: {calls: 1, tests: []string{
		"TestAStartRowLaunchesTheAgentOfAHeldClaimAgainOnlyWhenSomeoneDecidedIt"}},
	// The reason a member is owed none, and the role the root architect's summary names as an
	// agent's holder: each reads the role of the running step at the member's phase
	// (record.Issue.RunningAt). The holder of an agent's step that design news reaches reads the
	// running steps whole (phaseHolder), which TestEveryReaderOfTheRunningStepsNamesItsTest holds.
	{file: "internal/daemon/design_news_send.go", fn: "memberDraft.told"}: {calls: 2, tests: []string{
		"TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/record/design_news.go", fn: "untold"}: {calls: 2, tests: []string{
		"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
}

// R2: the reader list is complete and nothing reads RoleFor that this test does not hold. The
// daemon's packages are parsed from the module root (walkDaemonSources); test files are left out of
// the reader list and read for the test names the list points at.
func TestEveryReaderOfRoleForLeavesTheArchitectUnchanged(t *testing.T) {
	found := map[readerSite]int{}
	declared := walkDaemonSources(t, func(site readerSite, node ast.Node) {
		ast.Inspect(node, func(node ast.Node) bool {
			if readsRoleFor(node) {
				found[site]++
			}
			return true
		})
	})

	for _, site := range sortedSites(roleForReaders) {
		pinned := roleForReaders[site]
		calls, reads := found[site]
		switch {
		case !reads:
			t.Errorf("%s's %s reads RoleFor in this test's table and not in the source: remove the entry, or name the function that reads it now", site.file, site.fn)
		case calls != pinned.calls:
			t.Errorf("%s's %s calls RoleFor %d times, want the %d this test's table pins: decide what each new call answers for a phase the architect works", site.file, site.fn, calls, pinned.calls)
		}
		if len(pinned.tests) == 0 {
			t.Errorf("%s's %s names no behaviour test: name the test that holds what it answers for admitted", site.file, site.fn)
		}
		for _, test := range pinned.tests {
			if !declared[test] {
				t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, test)
			}
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := roleForReaders[site]; !pinned {
			t.Errorf("%s's %s reads RoleFor and is in no entry of this test's table: decide what it must answer for admitted, which the architect works, and write the site and the test that holds it here",
				site.file, site.fn)
		}
	}
}

// walkDaemonSources parses every Go file of packages/daemon from the module root, which is this
// package's own directory with the two last elements removed, passing over each directory whose
// name starts with a dot. It answers the name of each test function the test files declare, and
// calls visit with each declaration of every other file: a function's body under the function's
// site, a declaration at package level whole under the site "(package level)", and a function with
// no body not at all. A reader list reads syntax alone, no position and no resolved object, so
// each file is parsed with a file set of its own and no object resolution.
func walkDaemonSources(t *testing.T, visit func(site readerSite, node ast.Node)) map[string]bool {
	t.Helper()
	root := filepath.Join("..", "..")
	declared := map[string]bool{}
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
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, "_test.go") {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
					declared[fn.Name.Name] = true
				}
			}
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			site := readerSite{file: filepath.ToSlash(relative), fn: "(package level)"}
			node := ast.Node(decl)
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				site.fn, node = functionName(fn), fn.Body
			}
			visit(site, node)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the daemon's packages: %v", err)
	}
	return declared
}

// functionName is fn's name, a method's prefixed with its receiver type.
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// readsRoleFor is whether node reads phase.RoleFor or one of its forwarders: internal/workflow's
// RoleFor, a selector naming either through its package, in a call or passed as a value, or a call
// of the bare name inside the package that declares it; internal/workflow's Walk.RoleAt, which
// answers phase.RoleFor of every place but a step of a deployment's role, and so the architect at
// the owner's acceptance, a selector of RoleAt on any value; and record.Issue.RunningAt, whose
// steps carry the role of their phase (record.RunningOf: the architect at admitted for an issue
// with no plan rows, and at the owner's acceptance), a call of RunningAt on any value but one of
// phase.Step, where a step names only the role a plan gives it and never the architect. A bare
// RoleFor that is no call is a field key and not a read, and appauth.AppRoleFor is another
// function and is not one of these.
func readsRoleFor(node ast.Node) bool {
	switch read := node.(type) {
	case *ast.CallExpr:
		if name, ok := read.Fun.(*ast.Ident); ok {
			return name.Name == "RoleFor"
		}
		if selector, ok := read.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "RunningAt" {
			return len(read.Args) != 1 || !isStep(read.Args[0])
		}
	case *ast.SelectorExpr:
		if read.Sel.Name == "RoleAt" {
			return true
		}
		pkg, ok := read.X.(*ast.Ident)
		return ok && (pkg.Name == "phase" || pkg.Name == "workflow") && read.Sel.Name == "RoleFor"
	}
	return false
}

// isStep is whether expr is phase.Step.
func isStep(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "phase" && selector.Sel.Name == "Step"
}

// sortedSites is every key of sites, by file and then by function, so a failure lists the sites
// in one order whatever order the map walk gives.
func sortedSites[V any](sites map[readerSite]V) []readerSite {
	keys := make([]readerSite, 0, len(sites))
	for site := range sites {
		keys = append(keys, site)
	}
	slices.SortFunc(keys, func(a, b readerSite) int {
		if a.file != b.file {
			return strings.Compare(a.file, b.file)
		}
		return strings.Compare(a.fn, b.fn)
	})
	return keys
}
