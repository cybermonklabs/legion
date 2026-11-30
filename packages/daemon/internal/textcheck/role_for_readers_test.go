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

// roleForSite is one function of the daemon that reads phase.RoleFor, or one of its forwarders
// (readsRoleFor): the file it is in, relative to the module root, and its name, a method's
// prefixed with its receiver type.
type roleForSite struct{ file, fn string }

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
// one of its forwarders (internal/workflow's RoleFor, record.Issue.RoleAt and Walk.RoleAt), and the
// tests that hold each one's behaviour. A reader is a call, or the function passed as a value to a
// caller that calls it. Six of them have a guard of their own for admitted, the phase RoleFor
// answers the architect for: Walk.endingRole reads the role whose step a move ends, which
// noticeFor leaves out of the notice of the move out of admitted; Engine.leftItsPhase records
// no worker's completion while the issue stands at admitted; the completion's entry fence
// (intake.EntryFence, which the completion route and the workflow's handoff both ask) answers a
// completion at admitted as one of a phase its role does not work; the stalled-tree
// notice's reason tells an issue at admitted as standing in a phase no role works, the words it
// wrote before RoleFor named the architect there; record.Issue.OwnersPlace, the rule of the
// owner's own place, answers false at admitted, where the owner does no step; and
// stoppedAtOwnersStep reads a task stopped at admitted as stopped at no step of the owner's, so
// a failure of the architect's claim there is told to the architect above as at any place the
// owner does not work. Every other site reaches its answer through a guard that starts, resumes
// or reports no architect as a phase worker (OpenRoleOf, the worker of
// an open phase, answers none for the architect's phases, so the paths that read it are no readers
// here), or names the role an admitted root's entry numbers are of, or names the architect in the
// notice of a task its owner stopped in the architect's phase, where the stop ends no process
// (Engine.taskStopped, at admitted as at accepting), or answers the issue's own phase for the
// architect's completion there, as its reader took the issue's phase while RoleFor named no role
// (phase.Of, and the completion route's answerCompletion, which reads the phase LeftBy answers
// where the role does not work the issue's), or reads only the places of a plan's steps, which
// admitted never is (Walk.RoleAt, endsByWorkersVerdict, which reads the role of the step the
// issue stands at and so answers false at admitted, where standingStep finds none, and
// Engine.restartTask, which reads the role of its task's first step, a step of any role, as
// plan.Supported takes steps in any order: a worker's step starts that role, and a step whose
// agent is the owner tells the owner its step (owner-step, Engine.start's startOwnersStep) and
// starts no claim, so no architect starts there as a phase worker, and record.StoredPlan.Running,
// which reads the step, the retro or the merge a running task stands at, and answers an error for
// a task that stands at no act), or reads the
// retro's role (Engine.tellRetroHeld and Engine.StartHeldRetro, which run only for a parent held
// before its retro for the issues beneath it, and Engine.retroAgentRole, which names the role of
// the agent of the retro after a close by the retro's place on the walk of the run that owes it,
// Walk.RoleAt of the retro, never the architect, even for an issue that closes at admitted), or a
// current completion's role at the place its task runs at (completionOf, which reads the phase alone
// only on a run with no plan rows, as phase.Of does), or answers RoleFor's role for every phase but
// step to the readers this list holds (record.Issue.RoleAt), or names the worker of the step a task
// stands at as a message to it is addressed, which at admitted is RoleAt's architect with no claim,
// for the architect's own row to name (record.Issue.StepWorker), or reads the owner of an
// acceptance the architect works only at accepting (Engine.startAgent), or reads the phase a held
// issue's retry restores only past the refusal of a plan's own hold, which is the one hold an issue
// at admitted takes (Engine.retryOrEscalate, for the retry of a named claim), or reads the role of
// the merge alone, the place that stands after every step, and gives a task at no act, as at
// admitted, its role's first place (record's rolePlace), or never reads admitted at all because a
// check before it refuses that phase, which is what each named test holds it to. A parent's wait
// on its open children (awaiting_children.go, dispatch://INFRA-3320) is of the last kind: each of
// its readers runs only past record.OpenChildHolds, which refuses admitted, or on the start a hold
// kept, which is never admitted's. Where one reads accepting's architect it starts no phase
// worker: the return of a parent whose pull request merged during the wait starts what a move into
// accepting starts, a child's failed architect again and the accepting step's run
// (ReturnFromChildren, through start and startStandingStep in internal/workflow's effects.go), and
// the stop holds accepting with no role told (StopForChildren), since the architect's notice tells
// it. The return reads the role of the step at the place it returns to on a task with plan rows
// (Walk.RoleAt), so a return to a step of a role the deployment or the plan defines starts that
// role. The release of a hold reads the held phase's role for the restart (retryPhase), and a held
// phase is never admitted. The entry the phase's role stands on is read for R9's exemption of a
// move out of retro or merging (samePhaseExempt) only past record.OpenChildHolds, by the stop and
// by the guard on a start of the phase the issue stands in, so it reads accepting's architect at
// most and never admitted's. The owner walk reads no role: where it starts is its caller's to say
// (record.NoticeStartsAtParent, for a notice).
//
// A reader this list does not hold fails the test, so a new one is decided rather than taking
// whatever RoleFor answers at admitted.
var roleForReaders = map[roleForSite]roleForReader{
	{file: "cmd/legion/main.go", fn: "entriesBehind"}: {calls: 1, tests: []string{"TestStatePlainNamesTheRolesBehindTheirEntryAndTheRootsTheStateNamesAnArmFor"}},
	{file: "internal/admit/admit.go", fn: "Admission.startMidPhaseMembers"}: {calls: 1, tests: []string{
		"TestReadmissionStartsTheTreesMidPhaseChildren", "TestTheAdmissionReadsTheRunningDeploymentRole"}},
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}: {calls: 1, tests: []string{
		"TestAWaitByDesignIsNeverToldAsAStall", "TestTheAdmissionReadsTheRunningDeploymentRole"}},
	{file: "internal/api/handoff.go", fn: "server.answerCompletion"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByItsCompletionAtAdmitted", "TestADeploymentRoleReportsWithAVerdictAndACommit"}},
	{file: "internal/api/claimstart.go", fn: "server.restartWorkedPhase"}: {calls: 1, tests: []string{
		"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine", "TestTheOperatorRetriesADeploymentRolesClaim"}},
	// What a phase worker's claim owes: the role that works its issue's phase, read from the issue,
	// so at step the role of the running step. The architect never reaches it (isPhaseWorker).
	{file: "internal/api/owed.go", fn: "owedBy"}: {calls: 1, tests: []string{
		"TestClaimOwedFollowsThePhaseAsTheWorkflowMovesTheIssue", "TestClaimOwedIsNothingForARoleWhosePhaseAnotherRoleWorks",
		"TestClaimOwedAtAStepIsTheRunningStepsRoles"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByItsCompletionAtAdmitted", "TestADeploymentRoleReportsWithAVerdictAndACommit",
		"TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/phase/phase.go", fn: "Of"}: {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 1, tests: []string{
		"TestProjectShowsARootsArchitectHandshake", "TestTheServedStateNamesTheRunningDeploymentRole"}},
	// The worker a merge forward's review tells beside the architect: the role of the phase the row
	// names, and at step the role of the running step, which the landing writes into the row
	// (MergeForwardMessage.Worker), since the review is delivered with no issue to read it from.
	{file: "internal/record/outbox.go", fn: "MergeForwardMessage.Tells"}: {calls: 1, tests: []string{
		"TestAMergeForwardTellsTheWorkerOfThePhaseInEveryOrder", "TestTheReviewOfAMergeForwardAtAStepTellsTheStepsRole"}},
	// The role that works the step where the issue stands, compared with the role an ask made at
	// the task's implementation step asked (MergeForward.Own): it is read only while the issue
	// stands in the phase that ask was made in, implementing or step, so never at admitted, where no
	// merge forward is asked (classify.MergeForwardStands: admitted stands on no task's line).
	{file: "internal/record/outbox.go", fn: "MergeForwardOwedAt"}: {calls: 1, tests: []string{
		"TestAMergeForwardAtTheImplementationStepAsksItsAgentAlone", "TestAnAskAtTheImplementationStepIsAskedAgainOnceTheTaskMovesOn"}},
	// The merge's role, compared with the role whose place it reads (the retro's is the role its
	// agent runs as, record.PlaceWorker); a task at no act reads the role's first place.
	{file: "internal/record/phase_rows.go", fn: "rolePlace"}: {calls: 1, tests: []string{
		"TestPhaseRowAtIsTheRowOfARolesStepWhereTheTaskStands", "TestTwoCompletionsOfOneRoleInOnePassAreTwoFacts"}},
	{file: "internal/record/plan.go", fn: "StoredPlan.Running"}: {calls: 1, tests: []string{
		"TestALaterVersionChangesTheTextOfARunningTaskAlone", "TestRunningNamesTheRoleOfEachRunningActAndRefusesAPlaceNoRoleWorks"}},
	{file: "internal/record/record.go", fn: "Issue.RoleAt"}: {calls: 1, tests: []string{"TestAnIssueReadsTheRoleOfItsRunningStep"}},
	// The owner's own place: a step of the key owner, the owner's retro, or, on an issue with no
	// plan rows, accepting. Its own guard answers false at admitted, where the architect works the
	// issue as itself. The operator's retry (api's ownersOwnPlace), the review round, the owner's
	// wake and backstop, the catch-up and the owner's step judged at accepting read it.
	{file: "internal/record/record.go", fn: "Issue.OwnersPlace"}: {calls: 1, tests: []string{
		"TestTheOwnersPlaceIsAPlaceTheOwnerWorksAndNeverAdmitted", "TestAnOwnersReviewStepEndsByItsReport",
		"TestAnApprovalOnGitHubAtTheOwnersReviewStepAsksForNoMergeStateRead"}},
	// The worker of the step a task stands at, as a message to it is addressed: the step's own role
	// and the owner's claim at a place the owner works (OwnersRowRole), else RoleAt's role with no
	// claim, for that role's phases row to name. At admitted that is the architect with no claim.
	{file: "internal/record/record.go", fn: "Issue.StepWorker"}: {calls: 1, tests: []string{
		"TestTheStepWorkerIsTheOwnerAtItsOwnPlaceAndTheRolesRowElsewhere"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{
		"TestTheArchitectTaskOfEachShape", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	// A parent's wait on its open children: the stop of a started parent, the start it finds
	// undelivered, the exemption's entry, and the return, which reads the role of the phase on an
	// issue with no plan rows and of the step at its place on a task with them.
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.StopForChildren"}: {calls: 1, tests: []string{
		"TestTheAdmissionPassStopsAStartedParentAnOpenChildHolds"}},
	{file: "internal/workflow/awaiting_children.go", fn: "undeliveredStart"}: {calls: 1, tests: []string{
		"TestTheAdmissionPassStopsAStartedParentAnOpenChildHolds"}},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.ReturnFromChildren"}: {calls: 2, tests: []string{
		"TestAParentWhosePullRequestMergedGoesBackToTheStartItHeld"}},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.samePhaseExempt"}: {calls: 1, tests: []string{
		"TestParentWaitsHoldsEveryPhaseStart"}},
	{file: "internal/workflow/effects.go", fn: "HeldNotice"}: {calls: 1, tests: []string{
		"TestACarriedRootResumesFromTheApprovedHeadAndTheHold", "TestAHeldStepOfTheDeploymentNamesItsRole"}},
	{file: "internal/workflow/effects.go", fn: "RoleFor"}: {calls: 1, tests: []string{"TestRoleForAnswersEveryPhaseOfPhaseAll"}},
	{file: "internal/workflow/engine.go", fn: "Engine.claimFailed"}: {calls: 1, tests: []string{
		"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice", "TestAHeldStepOfTheDeploymentNamesItsRole"}},
	{file: "internal/workflow/engine.go", fn: "Engine.leftItsPhase"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByAWorkersCompletionAtAdmitted", "TestALateCompletionBeforeADeploymentStepIsTakenAndMovesNothing"}},
	{file: "internal/workflow/engine.go", fn: "Engine.restartPhase"}: {calls: 1, tests: []string{
		"TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask", "TestARetryOfADeploymentStepRestartsItsRole"}},
	{file: "internal/workflow/engine.go", fn: "Engine.retryPhase"}: {calls: 1, tests: []string{
		"TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask", "TestARetryOfADeploymentStepRestartsItsRole"}},
	// The role of the held phase a retry naming a claim restarts, read past the refusal of a
	// plan's own hold.
	{file: "internal/workflow/engine.go", fn: "Engine.retryOrEscalate"}: {calls: 1, tests: []string{
		"TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks"}},
	// The role the move starts, read by the phase on an issue with no plan rows and by the place on
	// a task with them.
	{file: "internal/workflow/engine.go", fn: "Engine.transition"}: {calls: 2, tests: []string{
		"TestAnApprovalMovesTheIssueIntoAcceptingStartingNobody", "TestAnIssueAtAdmittedRunsNoStep",
		"TestADeploymentRoleOfAnyTypeStartsAndReports"}},
	// The requester's role, twice, and the roles of the two earlier places that run as step.
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}: {calls: 4, tests: []string{
		"TestArchitectUnchangedByABackwardMoveFromAdmitted", "TestABackwardMoveToStepNamesWhichStep", "TestADeploymentRoleMovesItsTaskBack"}},
	// The role that works the place a running task stands at, which a current completion names,
	// and, on a run with no plan rows, the phase alone (phase.Of).
	{file: "internal/workflow/engine.go", fn: "completionOf"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByAWorkersCompletionAtAdmitted", "TestTheRetroRunsAsTheRoleOfItsAgent",
		"TestALateReportIsTakenAfterAnEventAndRefusedAfterAStop"}},
	// Whether the step the issue stands at is a review step its worker ends by its own verdict, read
	// for a worker's request_backward_move (Engine.backward): the role of that step, the fresh agent
	// of acceptance's at an accepting it works. Where no step stands, as at admitted
	// (standingStep), and where the owner works the step, it answers false before the read; the
	// architect's own move takes the case before it, and the backward table serves no move out of
	// admitted, so its one caller never asks it there.
	{file: "internal/workflow/engine.go", fn: "endsByWorkersVerdict"}: {calls: 1, tests: []string{
		"TestArchitectUnchangedByABackwardMoveFromAdmitted", "TestAReviewersMoveWithNoPullRequestRecordsTheCommitItRead"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1, tests: []string{
		"TestEveryPhaseHolderAndTheRootArchitectAreToldTheGateClosedAndOpened", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	// The merge's role and the role a step's role runs as; the retro's is its agent's
	// (record.PlaceWorker), which reads no RoleFor.
	{file: "internal/workflow/line.go", fn: "Walk.RoleAt"}: {calls: 2, tests: []string{"TestADeploymentRoleOfAnyTypeStartsAndReports", "TestTheRetroRunsAsTheRoleOfItsAgent"}},
	// The role whose step a move ends (Engine.transition, Engine.arrive, Engine.holdBeforeRetro and
	// endOfTransition read it), read by the place on a task with plan rows and by the phase on an
	// issue with none.
	{file: "internal/workflow/line.go", fn: "Walk.endingRole"}: {calls: 2, tests: []string{
		"TestThePhaseFinishedNoticeOutOfAdmittedCarriesNoRole", "TestAHeldStepOfTheDeploymentNamesItsRole"}},
	// Whether a held task was stopped at a step of its owner's, so that a failure of the owner's
	// claim starts nothing: a stop at admitted is none, by its own guard, and a failure there is
	// told to the architect above as at any place the owner does not work.
	{file: "internal/workflow/owner_step.go", fn: "stoppedAtOwnersStep"}: {calls: 1, tests: []string{
		"TestTheArchitectAboveStopsAnOwnerThatFailsAtEachStart"}},
	{file: "internal/workflow/plan_stop.go", fn: "Engine.restartTask"}: {calls: 1, tests: []string{
		"TestATodoOnAStoppedRootStartsItsTaskAtStepOne", "TestARetryOfADeploymentStepRestartsItsRole",
		"TestAnOwnerStepIsToldToTheOwnerFromEachStartPath"}},
	{file: "internal/workflow/plan_stop.go", fn: "Engine.taskStopped"}: {calls: 1, tests: []string{
		"TestStopTaskHoldsTheIssueAndStopsTheStep", "TestAStopReachesTheDeploymentRoleThatRuns"}},
	{file: "internal/workflow/plan_stop.go", fn: "StoppedStepRole"}: {calls: 1, tests: []string{
		"TestStopTaskHoldsTheIssueAndStopsTheStep", "TestAStopReachesTheDeploymentRoleThatRuns"}},
	// The role of the retro's agent on the walk of the run that owes the retro after a close
	// (Walk.RoleAt of the retro), which is never the architect.
	{file: "internal/workflow/retro.go", fn: "Engine.retroAgentRole"}: {calls: 1, tests: []string{"TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro"}},
	{file: "internal/workflow/retro_hold.go", fn: "Engine.StartHeldRetro"}: {calls: 1, tests: []string{
		"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro", "TestAHeldRetroAfterADeploymentStepGetsItsReport", "TestTheRetroRunsAsTheRoleOfItsAgent"}},
	// The role of the retro's agent the retro-held notice names (Walk.RoleAt of the retro), read only
	// for a parent held before its retro.
	{file: "internal/workflow/retro_hold.go", fn: "Engine.tellRetroHeld"}: {calls: 1, tests: []string{
		"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro", "TestARetroHeldNoticeNamesTheRoleOfTheRetrosAgent"}},
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{
		"TestASettlementMovesNothingAndTellsTheThreeRoles", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	// The owner of an acceptance the architect works (record.OwnerClaim), read only at accepting,
	// and the role whose claim the start of every other place names.
	{file: "internal/workflow/steps.go", fn: "Engine.startAgent"}: {calls: 2, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestTheStartOfADeploymentStepNamesItsAgent", "TestTheOwnersAcceptanceIsNeverDoneByAnArchitectAbove"}},
	// The role the step's agent runs the step as, which its start compares with the role the
	// agent's claim holds now (Engine.keepStartTotals, record.AgentLaunches.StartTotals): the
	// issue's RoleAt, not the step's own role (standing.role), which names acceptance where the
	// architect's claim runs accepting's step. No step stands at admitted (stepAt), so it is never
	// asked there; at accepting it answers the architect, the role of the claim acceptingAgent names.
	{file: "internal/workflow/steps.go", fn: "Engine.startStep"}: {calls: 1, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestAKeyedAgentsStepOfAnotherRoleCountsOnlyThatRolesLaunch"}},
	{file: "internal/workflow/steps.go", fn: "Engine.upgradedStart"}: {calls: 2, tests: []string{
		"TestAnIssueAtAdmittedRunsNoStep", "TestATaskMovesToItsRowsPlaceAndCountsItsReturn"}},
	{file: "internal/workflow/stranded.go", fn: "Stranded"}: {calls: 1, tests: []string{
		"TestStrandedNamesTheClaimsNothingWillWake", "TestTheResumePathsGiveTheRunningDeploymentRoleItsWork"}},
	// The worker of an open phase: a ready worker's task (readyWorkerTask), the boot's resume
	// (suspendedPhaseOwners), a release's backstop and the silence repair read it.
	{file: "internal/workflow/wake.go", fn: "OpenRoleOf"}: {calls: 1, tests: []string{
		"TestAnArchitectGetsNoBackstop", "TestArchitectUnchangedByAReadyWorkerOfAnIssueAtAdmitted",
		"TestTheBootsResumeReadsRoleForAndStartsNoArchitectAtAdmittedOrAccepting", "TestTheResumePathsGiveTheRunningDeploymentRoleItsWork"}},
	// The holder of a member's phase that design news reaches, the reason a member is owed none,
	// and the role the root architect's summary names as the member's holder: each reads the role
	// of the running step at step (record.Issue.RoleAt).
	{file: "internal/daemon/design_news_holders.go", fn: "phaseHolder"}: {calls: 1, tests: []string{
		"TestOnlyAPhaseWorkerHoldsAMembersPhase", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	// The role of a held claim's start that meets its phase waiting on it, read with the issue, so
	// at step it is the role of the running step.
	{file: "internal/daemon/outbox.go", fn: "outbox.heldStartRefused"}: {calls: 1, tests: []string{
		"TestAStartRowLaunchesTheAgentOfAHeldClaimAgainOnlyWhenSomeoneDecidedIt"}},
	{file: "internal/daemon/design_news_send.go", fn: "memberDraft.told"}: {calls: 1, tests: []string{
		"TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/record/design_news.go", fn: "untold"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
}

// R2: the reader list is complete and nothing reads RoleFor that this test does not hold. The
// daemon's packages are parsed from the module root, which is this package's own directory with
// the two last elements removed; test files are left out of the reader list and read for the
// test names the list points at.
func TestEveryReaderOfRoleForLeavesTheArchitectUnchanged(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[roleForSite]int{}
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
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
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
			site := roleForSite{file: filepath.ToSlash(relative), fn: "(package level)"}
			node := ast.Node(decl)
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				site.fn, node = functionName(fn), fn.Body
			}
			ast.Inspect(node, func(node ast.Node) bool {
				if readsRoleFor(node) {
					found[site]++
				}
				return true
			})
		}
		return nil
	}); err != nil {
		t.Fatalf("read the daemon's packages: %v", err)
	}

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
// of the bare name inside the package that declares it; and record.Issue.RoleAt and
// internal/workflow's Walk.RoleAt, each of which answers phase.RoleFor for every phase but step
// (the issue's) or of every place but a step of a role of the deployment or of the plan (the walk's), and so the
// architect for admitted and accepting, a selector of RoleAt on any value. A bare RoleFor that is
// no call is a field key and not a read, and appauth.AppRoleFor is another function and is not one
// of these.
func readsRoleFor(node ast.Node) bool {
	switch read := node.(type) {
	case *ast.CallExpr:
		name, ok := read.Fun.(*ast.Ident)
		return ok && name.Name == "RoleFor"
	case *ast.SelectorExpr:
		if read.Sel.Name == "RoleAt" {
			return true
		}
		pkg, ok := read.X.(*ast.Ident)
		return ok && (pkg.Name == "phase" || pkg.Name == "workflow") && read.Sel.Name == "RoleFor"
	}
	return false
}

// sortedSites is every key of sites, by file and then by function, so a failure lists the sites
// in one order whatever order the map walk gives.
func sortedSites[V any](sites map[roleForSite]V) []roleForSite {
	keys := make([]roleForSite, 0, len(sites))
	for site := range sites {
		keys = append(keys, site)
	}
	slices.SortFunc(keys, func(a, b roleForSite) int {
		if a.file != b.file {
			return strings.Compare(a.file, b.file)
		}
		return strings.Compare(a.fn, b.fn)
	})
	return keys
}
