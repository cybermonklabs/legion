package textcheck

//ci:reads packages/daemon/**/*.go walks every .go file under packages/daemon (../..,) and TestEveryReaderOfAStepsWorkerNamesHowItReads parses each one

import (
	"go/ast"
	"slices"
	"testing"
)

// stepWorkerReader is what the reader list pins for one site: how many times the function reads
// the claim of the worker on a role's step (readsStepWorker), how it reads it - by the agent the
// plan names for a task's step, or why the role's row is right there - and the behaviour test that
// holds the read.
type stepWorkerReader struct {
	calls int
	how   string
	test  string
}

// stepWorkerReaders is every non-test reader in the daemon of the claim of the worker on a role's
// step: each call of internal/workflow's stepWorkers.of and Engine.workerClaim, and of record's
// WorkerClaim, WorkerClaimOf and ReadWorkerClaim, which read it from that role's phases rows, and
// of record's StepAgentClaim and internal/workflow's taskWorker, which name the agent the plan
// gives the step and leave the fallback to their caller. The role's one phases row now names the
// claim of the last completion on it, which on a plan of several tasks can be another task's
// agent, so each reader says how it reads: as the fallback of a read by the agent the plan names
// for its own task's step (the workflow's taskWorker, taskStepWorker and stepWorker, or
// record.StepWorkerClaim, which every reader of a step's worker outside the workflow reads, and
// record.PlanAgentClaim), for a plan of one task, a run with no plan rows and a role no task has a
// step of; or why the role's row, or the role's own claim, is right where it stands.
var stepWorkerReaders = map[readerSite]stepWorkerReader{
	// The record's own rule and its two forms over a batched read and a read in tx.
	{file: "internal/record/record.go", fn: "WorkerClaimOf"}: {calls: 1, how: "the rule itself over a batched read of many issues' rows (WorkerClaim)",
		test: "TestARowThatSpeaksForNoClaimOfARoleRefusesAClaim"},
	{file: "internal/record/record.go", fn: "ReadWorkerClaim"}: {calls: 1, how: "the rule itself over issue's rows read in tx (WorkerClaim)",
		test: "TestSuspendResumeAndStopDriveTheClaimsMachine"},
	// The record's rule of a step's worker, which every reader of a running or stopped step outside
	// the workflow reads: the idle views, the paused cancel, the pod keep, the news holders, the
	// projection, admission's phase workers and Stranded.
	{file: "internal/record/plan.go", fn: "StepWorkerClaim"}: {calls: 2,
		how:  "the fallback of the agent the plan names for the step (StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestPhaseHolderAnswersEachTasksStepsAgentClaim"},
	// The workflow's readers of one issue's rows, and the fallbacks of a read by task.
	{file: "internal/workflow/step_worker.go", fn: "stepWorkers.of"}: {calls: 1, how: "the rule itself over one read of an issue's rows (WorkerClaim)",
		test: "TestAWorkersReadyReadsTheIssuesPhasesRowsOnce"},
	{file: "internal/workflow/step_worker.go", fn: "Engine.workerClaim"}: {calls: 1, how: "the rule itself over issue's rows read in tx (ReadWorkerClaim)",
		test: "TestASuspendedAgentOnItsSecondRoleIsResumedAndWatched"},
	{file: "internal/workflow/step_worker.go", fn: "Engine.stepWorker"}: {calls: 3,
		how:  "the agent the plan names for the step of the task issue is a copy of (taskWorker), and as its fallback the role's row (workers, else read in tx), for a plan of one task, a run with no plan rows, a role no task has a step of and a caller that reads no task's step",
		test: "TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn"},
	{file: "internal/workflow/step_worker.go", fn: "taskStepWorker"}: {calls: 2,
		how:  "the agent the plan names for task's step (taskWorker), and as its fallback the role's row in workers, for a plan of one task, a run with no plan rows and a role no task has a step of",
		test: "TestAStepThatWaitsIsNoRunningStep"},
	{file: "internal/workflow/catch_up.go", fn: "Engine.readyWorks"}: {calls: 1,
		how:  "the fallback of the agents the plan names for its tasks' steps of role, for a plan of one task, a run with no plan rows and a role no task has a step of: the merger at a task's merge",
		test: "TestAMergersReadyAsksTheOwedMergeAgainWhateverThePlansTasks"},
	{file: "internal/workflow/role_messages.go", fn: "Engine.addressRoles"}: {calls: 2,
		how:  "the claim of a recipient whose sender read none: the architect's, a role-level message, or the fallback of a task's step whose claims do not go by task; the gate, CI, merge forward, conflict notice and dropped merge forward senders carry each task agent's claim (roleRecipient.claim)",
		test: "TestASettlementTellsItsOwnTasksAgentsOfTheSameRole"},
	// Senders that read the agent the plan names for a role's step of their own task (taskWorker)
	// and carry it to addressRoles (roleRecipient.claim), which reads the role's row only where
	// the plan names none: a plan of one task, a run with no plan rows and a role no task has a
	// step of.
	{file: "internal/workflow/merge_forward.go", fn: "Engine.mergeForward"}: {calls: 3,
		how:  "the asked role, the held worker and the implementer told its ask is withdrawn, each at the agent the plan names for its step of s's task, the task of the pull request asked of; the role's row for a plan of one task, a run with no plan rows and the merger, whose merge no plan step names",
		test: "TestTheAskOfATasksMergeForwardReachesItsOwnAgent"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.withdrawUnowed"}: {calls: 1,
		how:  "the implementer told its ask is withdrawn, at the agent the plan names for the implementer's step of s's task, the task of the pull request; the role's row for a plan of one task and a run with no plan rows",
		test: "TestTheWithdrawalOfATasksAskReachesItsOwnAgent"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.mergeForwardLanded"}: {calls: 1,
		how:  "the worker told the merge landed, at the agent the plan names for its step of s's task, the task of the pull request; the role's row for a plan of one task, a run with no plan rows and the merger",
		test: "TestTheLandingOfATasksMergeForwardReachesItsOwnAgent"},
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1,
		how:  "each worker told the settlement, at the agent the plan names for its step of the task whose branch the settled pull request is on (settlementReach); the role's row for a plan of one task, a run with no plan rows, a settlement no one task holds and the merger",
		test: "TestASettlementTellsItsOwnTasksAgentsOfTheSameRole"},
	{file: "internal/workflow/conflict_notice.go", fn: "Engine.tellConfirmedConflict"}: {calls: 1,
		how:  "the role of the phase the pull request's own task stands at, at the agent the plan names for its step of that task (s, read on the pull request), which the notice records as its owner; the role's row for a plan of one task, a run with no plan rows and a role no task has a step of, and the owning architect for a phase that is the architect's",
		test: "TestTheConflictNoticeOfATasksPullRequestReachesItsOwnAgent"},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.awaitChildren"}: {calls: 1,
		how:  "the role the dropped merge forward was asked of, at the agent the plan names for its step of s's task, whose pull request held the ask, which oneAgent weighs against the claim whose phase the move ends; the role's row for a plan of one task, a run with no plan rows and the merger",
		test: "TestTheDroppedMergeForwardOfATasksStepReachesItsOwnAgent"},
	// The entry of a step, which writes the claim the step runs on and reads no row.
	{file: "internal/workflow/effects.go", fn: "Engine.enter"}: {calls: 1,
		how:  "the agent the plan names for the step the entry raises, recorded as the row's claim; the role's own claim (stepClaim), never the role's row, for a plan of one task, a run with no plan rows and a role no task has a step of, and the owner's at a retro its owner does",
		test: "TestTheEntryOfAStepOfSeveralTasksRecordsTheClaimOfItsAgent"},
	// The task of a claim that runs no step now, found by the agent the plan names for each task's
	// step of role, where claims go by task; its callers read the role's row or the task that
	// merges where it finds none.
	{file: "internal/workflow/step_worker.go", fn: "taskOfClaim"}: {calls: 1,
		how:  "the agent the plan names for each task's step of role where claims go by task, compared with the claim, first in task id order; it reads no row, and answers no task where no task's step names the claim, which its callers (agentTask, scopeOfAgent, startTaskScope) then read by their own fallback",
		test: "TestTheTaskOfAnAgentThatRunsNoStepIsTheTaskThePlanNamesItFor"},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1,
		how:  "each running step's agent (record.StepAgentClaim), with addressRoles reading the role's row only where claims do not go by task, and deduplicating by claim rather than role",
		test: "TestTwoTasksOfOneRoleAreEachToldTheOpeningOnTheirOwnClaim"},
	// Readers of a role no task has a step of, or of a step whose own row is the task's.
	{file: "internal/workflow/merge_forward.go", fn: "Engine.askMergerAtEntry"}: {calls: 1,
		how: "the merger, which works the merge of the task that merges, a place no plan step names", test: "TestTheMoveIntoMergingTellsEachLaunchOfTheMergerOnce"},
	{file: "internal/workflow/task_copy.go", fn: "nameStartBranch"}: {calls: 1,
		how: "the role's row, only for a start that names neither its plan task nor its claim, whose task is then the running step of that claim's agent", test: "TestAStartOfATaskNamesItsBranch"},
	{file: "internal/daemon/wake.go", fn: "workedStep"}: {calls: 1,
		how: "the role's row, for a running step of the role whose claims do not go by task and for a role with no running step, as for a plan of one task; the agent of a step whose claims go by task is read by record.StepWorkerClaim", test: "TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep"},
	{file: "internal/workflow/look_id_boot.go", fn: "Engine.lookTaskGivesAnotherID"}: {calls: 1,
		how: "the production check's role, which works the issue after its merge and no task's step", test: "TestProductionCheckLookIDLive"},
	{file: "internal/daemon/outbox.go", fn: "outbox.lookBoundAfterPause"}: {calls: 1,
		how: "the production check's role, which works the issue after its merge and no task's step", test: "TestACheckLookBoundAfterAPauseCountsFromTheCheckRolesReady"},
	{file: "internal/workflow/pullrequest.go", fn: "implementerWorker"}: {calls: 1,
		how: "the implementer's row its caller read on the task's own step (pullRequestMissing's phaseRowOn, and the row tellPullRequestAtAnotherHead is handed on the task's walk), whose claim that task's completion wrote", test: "TestAMissingPullRequestNamesTheTopicOfItsOwnTasksImplementer"},
	// Readers whose own fallback stands beside the step's agent: a start row's own claim, or a
	// request by issue and role.
	{file: "internal/admit/admit.go", fn: "owedStartClaim"}: {calls: 1,
		how:  "the start row's own claim where claims go by task, else the fallback of its task's running step (record.StepWorkerClaimOf) and of the role's row, for a plan of one task, whatever claim its start names (TestFinishFencedStartsWeighsAHeldStartOfAPlanOfOneTaskAgainstItsRolesWorker), a run with no plan rows, and a row naming neither its claim nor a task with a running step of its role",
		test: "TestFinishFencedStartsReadsEachTasksStepsAgent"},
	{file: "internal/admit/admit.go", fn: "Admission.startMidPhaseMembers"}: {calls: 1,
		how:  "the role's own claim (claim.NewToken) where the plan names no agent for the step (StepAgentClaim), for a plan of one task, a run with no plan rows and a step of the key owner, and never the role's phases row: the promotion starts each role of a step by its own claim",
		test: "TestAPromotionStartsAStepItsPlanNamesNoAgentForOnTheRolesOwnClaim"},
	{file: "internal/api/stepworker.go", fn: "server.workerToken"}: {calls: 1,
		how:  "the fallback of the agent the plan names for the step of the request's task, or of the one running step of its role (record.PlanAgentClaim), for a plan of one task, a run with no plan rows and a step no plan step names an agent for (a merge, a retro, the key owner's); a planTask that is no task of the plan, or has no step of the role, is refused before it (planTaskOfRole) and reads no row",
		test: "TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask"},
	{file: "internal/daemon/outbox.go", fn: "outbox.workerToken"}: {calls: 1,
		how:  "the merger, which works the merge of the task that merges, a place no plan step names (mergeQueueRemoval, its one caller)",
		test: "TestADequeuedPullRequestReachesItsMerger"},
}

// The reader list of the claim of a step's worker is complete: a call this table does not hold fails,
// so a new reader of a role's phases row decides whether it reads one task's agent, and names the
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
			t.Errorf("%s's %s reads a step's worker %d times, want the %d this test's table pins: decide how each new read reads one task's agent", site.file, site.fn, calls, pinned.calls)
		}
		if pinned.how == "" {
			t.Errorf("%s's %s says nothing of how it reads a step's worker: say whether it reads one task's agent, or why the role's row is right", site.file, site.fn)
		}
		if !declared[pinned.test] {
			t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, pinned.test)
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := stepWorkerReaders[site]; !pinned {
			t.Errorf("%s's %s reads a step's worker from the role's phases rows %d times and is in no entry of this test's table: decide whether it reads the agent of its own task's step, and write the site, how it reads and the test that holds it here",
				site.file, site.fn, found[site])
		}
	}
}

// readsStepWorker is whether node reads the claim of the worker on a role's step: a call of
// record's WorkerClaim, WorkerClaimOf or ReadWorkerClaim, which read it from the role's phases
// rows, or of StepAgentClaim, which names the agent the plan gives the step and leaves the fallback
// to the caller, through the package or by its bare name inside record; a call of
// internal/workflow's taskWorker, by its bare name inside the package that declares it, which
// names the agent the plan gives a task's step and leaves the fallback to its caller as
// StepAgentClaim does; of internal/workflow's stepWorkers.of, on the variable every holder of one
// read of an issue's rows names workers; or of Engine.workerClaim.
func readsStepWorker(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	rowReads := []string{"WorkerClaim", "WorkerClaimOf", "ReadWorkerClaim", "StepAgentClaim"}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return slices.Contains(rowReads, fun.Name) || fun.Name == "taskWorker"
	case *ast.SelectorExpr:
		receiver, named := fun.X.(*ast.Ident)
		switch {
		case named && receiver.Name == "record":
			return slices.Contains(rowReads, fun.Sel.Name)
		case named && receiver.Name == "workers":
			return fun.Sel.Name == "of"
		default:
			return fun.Sel.Name == "workerClaim"
		}
	}
	return false
}
