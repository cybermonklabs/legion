package textcheck

//ci:reads packages/daemon/**/*.go walks every .go file under packages/daemon (../..,) and TestEveryReaderOfAStepsWorkerNamesHowItReads parses each one

import (
	"go/ast"
	"slices"
	"testing"
)

// stepWorkerReader is what the reader list pins for one site: how many times the function reads
// the claim of the worker on a role's step from the role's phases rows, how it reads it - by the
// agent the plan names for a task's step, or why the role's row is right there - and the behaviour
// test that holds the read.
type stepWorkerReader struct {
	calls int
	how   string
	test  string
}

// stepWorkerReaders is every non-test reader in the daemon of the claim of the worker on a role's
// step from that role's phases rows: each call of internal/workflow's stepWorkers.of and
// Engine.workerClaim, and of record's WorkerClaim, WorkerClaimOf and ReadWorkerClaim. The role's
// one phases row now names the claim of the last completion on it, which on a plan of several tasks
// can be another task's agent, so each reader says how it reads: as the fallback of a read by the
// agent the plan names for its own task's step (the workflow's taskStepWorker and stepWorker, or
// record.PlanAgentClaim and record.StepAgentClaim), for a plan of one task, a run with no plan rows
// and a role no task has a step of; or why the role's row is right where it stands.
var stepWorkerReaders = map[readerSite]stepWorkerReader{
	// The record's own rule and its two forms over a batched read and a read in tx.
	{file: "internal/record/record.go", fn: "WorkerClaimOf"}: {calls: 1, how: "the rule itself over a batched read of many issues' rows (WorkerClaim)",
		test: "TestARowThatSpeaksForNoClaimOfARoleRefusesAClaim"},
	{file: "internal/record/record.go", fn: "ReadWorkerClaim"}: {calls: 1, how: "the rule itself over issue's rows read in tx (WorkerClaim)",
		test: "TestSuspendResumeAndStopDriveTheClaimsMachine"},
	// The workflow's readers of one issue's rows, and the fallbacks of a read by task.
	{file: "internal/workflow/engine.go", fn: "stepWorkers.of"}: {calls: 1, how: "the rule itself over one read of an issue's rows (WorkerClaim)",
		test: "TestAWorkersReadyReadsTheIssuesPhasesRowsOnce"},
	{file: "internal/workflow/engine.go", fn: "Engine.workerClaim"}: {calls: 1, how: "the rule itself over issue's rows read in tx (ReadWorkerClaim)",
		test: "TestASuspendedAgentOnItsSecondRoleIsResumedAndWatched"},
	{file: "internal/workflow/engine.go", fn: "Engine.stepWorker"}: {calls: 2,
		how:  "the fallback of the agent the plan names for the step of the task issue is a copy of (taskWorker), for a plan of one task, a run with no plan rows, a role no task has a step of and a caller that reads no task's step",
		test: "TestAFailedClaimHoldsItsTaskAndTheOtherGoesOn"},
	{file: "internal/workflow/scope.go", fn: "taskStepWorker"}: {calls: 1,
		how:  "the fallback of the agent the plan names for task's step (taskWorker), for a plan of one task, a run with no plan rows and a role no task has a step of",
		test: "TestTheBootsOwnerOfAPlanOfOneTaskIsTheRolesClaim"},
	{file: "internal/workflow/catch_up.go", fn: "Engine.readyWorks"}: {calls: 1,
		how:  "the fallback of the agents the plan names for its tasks' steps of role, for a plan of one task, a run with no plan rows and a role no task has a step of: the merger at a task's merge",
		test: "TestAMergersReadyAsksTheOwedMergeAgainWhateverThePlansTasks"},
	{file: "internal/workflow/role_messages.go", fn: "Engine.addressRoles"}: {calls: 2,
		how:  "the claim of a recipient whose sender read none: a role-level message, the architect's and the gate's; a sender of one task's step reads its agent and carries it (roleRecipient.claim)",
		test: "TestTheAskOfATasksMergeForwardReachesItsOwnAgent"},
	// Readers of a role no task has a step of, or of a step whose own row is the task's.
	{file: "internal/workflow/merge_forward.go", fn: "Engine.askMergerAtEntry"}: {calls: 1,
		how: "the merger, which works the merge of the task that merges, a place no plan step names", test: "TestTheMoveIntoMergingTellsEachLaunchOfTheMergerOnce"},
	{file: "internal/workflow/retro.go", fn: "Engine.retroAtClose"}: {calls: 1,
		how: "the agent of the retro after a close, which no plan step names, read once the issue is done", test: "TestTheStartOfARetroAfterACloseNamesNoPhaseAndItsRun"},
	{file: "internal/workflow/look_id_boot.go", fn: "Engine.lookTaskGivesAnotherID"}: {calls: 1,
		how: "the production check's role, which works the issue after its merge and no task's step", test: "TestProductionCheckLookIDLive"},
	{file: "internal/daemon/outbox.go", fn: "outbox.lookBoundAfterPause"}: {calls: 1,
		how: "the production check's role, which works the issue after its merge and no task's step", test: "TestACheckLookBoundAfterAPauseCountsFromTheCheckRolesReady"},
	{file: "internal/workflow/pullrequest.go", fn: "implementerWorker"}: {calls: 1,
		how: "the implementer's row its caller read on the task's own step (pullRequestMissing's phaseRowOn, and the row tellPullRequestAtAnotherHead is handed on the task's walk), whose claim that task's completion wrote", test: "TestAMissingPullRequestIsToldAtTheImplementersRowNow"},
	// Readers of running steps, idle views, held starts and projections: each resolves the step's
	// own agent on a plan of several tasks and falls back to the role's phases row otherwise.
	{file: "internal/workflow/idle.go", fn: "idlePhaseOpen"}: {calls: 1,
		how:  "the fallback of the agent the plan names for each open step (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestTheIdleReleaseReadsEachTasksStepsAgent"},
	{file: "internal/workflow/stranded.go", fn: "worksItsRolesStep"}: {calls: 1,
		how:  "the fallback of the agent the plan names for the running or stopped step (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestStrandedReadsEachTasksStepsAgent"},
	{file: "internal/record/news_holders.go", fn: "PhaseHolder"}: {calls: 1,
		how:  "the fallback of the agent the plan names for the running step found by its agent (StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestPhaseHolderAnswersEachTasksStepsAgentClaim"},
	{file: "internal/admit/admit.go", fn: "Admission.phaseWorkersOf"}: {calls: 1,
		how:  "the fallback of the agent the plan names for each open step (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestPhaseWorkersOfReadsEachTasksStepsAgent"},
	{file: "internal/admit/admit.go", fn: "Admission.finishFencedStarts"}: {calls: 1,
		how:  "the fallback of the start row's own claim and of its task's running step's agent (owedStartClaim, record.StepAgentClaim), for a plan of one task, a run with no plan rows and a row naming neither",
		test: "TestFinishFencedStartsReadsEachTasksStepsAgent"},
	{file: "internal/api/stepworker.go", fn: "server.workerToken"}: {calls: 1,
		how:  "the fallback of the agent the plan names for the step of the request's task, or of the one running step of its role (record.PlanAgentClaim), for a plan of one task, a run with no plan rows and a task with no step of the role",
		test: "TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask"},
	{file: "internal/daemon/idle.go", fn: "checkClaim"}: {calls: 1,
		how:  "the fallback of the agent the plan names for each open step (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestCheckClaimReadsTheTasksStepsAgent"},
	{file: "internal/daemon/outbox.go", fn: "outbox.workerToken"}: {calls: 1,
		how:  "the merger, which works the merge of the task that merges, a place no plan step names (mergeQueueRemoval, its one caller)",
		test: "TestADequeuedPullRequestReachesItsMerger"},
	{file: "internal/daemon/outbox.go", fn: "outbox.pausedCancel"}: {calls: 1,
		how:  "the fallback of the agent the plan names for each open step (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestPausedCancelReadsEachTasksStepsAgent"},
	{file: "internal/daemon/podkeep.go", fn: "supervision.openPhaseWorker"}: {calls: 1,
		how:  "the fallback of the agent the plan names for each open step (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a place no plan step works",
		test: "TestOpenPhaseWorkerReadsEachTasksStepsAgent"},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 1,
		how:  "the fallback of the agent the plan names for the running step at the issue's phase (record.StepAgentClaim), for a plan of one task, a run with no plan rows and a phase with no plan step",
		test: "TestProjectReadsEachTasksStepsAgent"},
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

// readsStepWorker is whether node reads the claim of the worker on a role's step from the role's
// phases rows: a call of record's WorkerClaim, WorkerClaimOf or ReadWorkerClaim, through the
// package or by its bare name inside record; of internal/workflow's stepWorkers.of, on the
// variable every holder of one read of an issue's rows names workers; or of Engine.workerClaim.
func readsStepWorker(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	rowReads := []string{"WorkerClaim", "WorkerClaimOf", "ReadWorkerClaim"}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return slices.Contains(rowReads, fun.Name)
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
