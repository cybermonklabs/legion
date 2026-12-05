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
// phase.RoleFor or one of its forwarders (readsRoleFor), or a reader of an issue's pull request
// (pull_request_readers_test.go): the file it is in, relative to the module root, and its name, a
// method's prefixed with its receiver type.
type readerSite struct{ file, fn string }

// roleForReader is what the reader list pins for one site: how many times the function reads
// RoleFor, and the behaviour tests that hold what the site does with the answer today. The first
// holds its answer for a phase the architect works; where a task of the deployment's roles added
// the read or moved it onto a forwarder, the test that holds its answer at step follows, where the
// forwarder names the role the plan gives the running step.
type roleForReader struct {
	calls int
	tests []string
}

// roleForReaders is every non-test reader of phase.RoleFor in the daemon, read directly or through
// one of its forwarders (internal/workflow's RoleFor, record's roleAt, the one rule stepOfRow and
// StoredPlan.Running read, and record.Issue's RunningAt, RunsAt, RolesAt and WorkerAt), and the
// tests that hold each one's behaviour. A reader is a call, or the function passed as a value to a
// caller that calls it. Two of them have a guard of their own for admitted, the phase RoleFor
// answers the architect for: Engine.transition reads the role whose step a move ends there too,
// and noticeFor, which names it, writes the notice of the move out of admitted with no role (R2),
// and Engine.leftItsPhase records no worker's completion while the issue stands at admitted. The
// completion's entry fence (intake.EntryFence, which the completion route and the workflow's
// handoff both ask) answers a completion at admitted as one of a phase its role does not work, and
// the stalled-tree notice's reason tells an issue at admitted as standing in a phase no role
// works, since each reads the running steps there and no step runs at admitted
// (record.RunningOf). Every other site reaches its answer through a guard that
// starts, resumes or reports no architect as a phase worker, or names the role an admitted root's
// entry numbers are of, or answers the issue's own phase for the architect's completion there, as
// its reader took the issue's phase while RoleFor named no role (phase.Of), or reads only the
// phases of a plan's steps, which admitted never is (reportsBefore, taskWorks, and
// record.StoredPlan.Running, which reads the phase of the step, the retro or the merge a running
// task stands at, and answers an error for a task that stands at no act), or reads the retro's or
// the merge's phase, which is not admitted (retroHeldNotice, and Engine.StartHeldRetro for the
// role it hands startMove, which run only for a parent held before its retro for the issues
// beneath it, the second reading the role of its task's last step from the stored step and not
// through RoleFor, and Engine.retroAgentRole, which names the agent of the retro after a close by
// the retro's phase alone, the implementer, never the architect, even for an issue that closes at
// admitted), or reads the roles of the retro and the
// merge alone, the places that stand after every step, and gives a task at no act, as at
// admitted, its role's first place (record's rolePlace), or answers RoleFor's role for every phase
// but step to the readers this list holds (record's roleAt, and record.RunningOf, read through
// record.Issue.RunningAt), or never
// reads admitted at all because a check before it refuses that
// phase, which is what each named test holds it to. A parent's wait on its open children
// (awaiting_children.go, dispatch://INFRA-3320) is of the last kind: each of its readers runs only
// past record.OpenChildHolds, which refuses admitted, or on the start a hold kept, which is never
// admitted's. Where one reads accepting's architect it starts no phase worker: the return of a
// parent whose pull request merged during the wait starts what a move into accepting starts, a
// child's failed architect again and the accepting step's run (ReturnFromChildren, through start
// and startStandingStep in internal/workflow's effects.go), and the stop holds accepting with no
// role told (StopForChildren), since the architect's notice tells it. The release of a hold reads
// the held phase's role for the restart (retryPhase), and a held phase is never admitted. The
// entry the phase's role stands on is read for R9's exemption of a move out of retro or merging
// (samePhaseExempt) only past record.OpenChildHolds, by the stop and by the guard on a start of
// the phase the issue stands in, so it reads accepting's architect at most and never admitted's.
// The owner walk reads no role: where it starts is its caller's to say
// (record.NoticeStartsAtParent, for a notice).
// Engine.tellConfirmedConflict sends an informational notice to the architect at admitted
// if the issue has an open pull request. It starts no worker.
//
// A reader this list does not hold fails the test, so a new one is decided rather than taking
// whatever RoleFor answers at admitted.
var roleForReaders = map[readerSite]roleForReader{
	{file: "cmd/legion/main.go", fn: "entriesBehind"}:                       {calls: 1, tests: []string{"TestStatePlainNamesTheRolesBehindTheirEntryAndTheRootsTheStateNamesAnArmFor"}},
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}:            {calls: 1, tests: []string{"TestAWaitByDesignIsNeverToldAsAStall"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}:           {calls: 1, tests: []string{"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine"}},
	{file: "internal/api/owed.go", fn: "owedBy"}:                            {calls: 1, tests: []string{"TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.heldStartRefused"}:      {calls: 1, tests: []string{"TestAStartRowLaunchesTheAgentOfAHeldClaimAgainOnlyWhenSomeoneDecidedIt"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}:                    {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	{file: "internal/phase/phase.go", fn: "Of"}:                             {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	{file: "internal/projection/project.go", fn: "Project"}:                 {calls: 1, tests: []string{"TestProjectShowsARootsArchitectHandshake"}},
	{file: "internal/record/design_news.go", fn: "untold"}:                  {calls: 1, tests: []string{"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken"}},
	{file: "internal/record/phase_rows.go", fn: "rolePlace"}:                {calls: 2, tests: []string{"TestPhaseRowAtIsTheRowOfARolesStepWhereTheTaskStands"}},
	{file: "internal/record/plan.go", fn: "StoredPlan.Running"}:             {calls: 1, tests: []string{"TestALaterVersionChangesTheTextOfARunningTaskAlone", "TestRunningNamesTheRoleOfEachRunningActAndRefusesAPlaceNoRoleWorks"}},
	{file: "internal/record/record.go", fn: "RunningOf"}:                    {calls: 1, tests: []string{"TestAnIssueOfOneTaskReadsTheStepItStandsAtInEveryPhase"}},
	{file: "internal/record/record.go", fn: "Issue.WorkerAt"}:               {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep"}},
	{file: "internal/record/record.go", fn: "PlaceAgent"}:                   {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep"}},
	{file: "internal/record/store.go", fn: "WorkingRoles"}:                  {calls: 1, tests: []string{"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice"}},
	{file: "internal/record/record.go", fn: "roleAt"}:                       {calls: 1, tests: []string{"TestRunningNamesTheRoleOfEachRunningActAndRefusesAPlaceNoRoleWorks"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}:           {calls: 1, tests: []string{"TestAHoldOrALandedGoesToTheWorkerOfThePhaseItNames", "TestAMergeForwardAtAStepOfADeploymentRoleTellsThatRole", "TestAMergeForwardTellsNoRoleTheDeploymentLost"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardMessage.tells"}:    {calls: 1, tests: []string{"TestAMergeForwardReviewTellsTheArchitectAndTheWorkerOfThePhase"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{"TestTheArchitectTaskOfEachShape"}},
	{file: "internal/workflow/awaiting_children.go", fn: "heldCause"}:       {calls: 1, tests: []string{"TestAnOpenChildHoldsEveryPhaseStartFromPlanningThroughAccepting"}},
	{file: "internal/workflow/design_news.go", fn: "memberWords"}:           {calls: 1, tests: []string{"TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend"}},
	{file: "internal/workflow/effects.go", fn: "RoleFor"}:                   {calls: 1, tests: []string{"TestRoleForAnswersEveryPhaseOfPhaseAll"}},
	{file: "internal/workflow/effects.go", fn: "backwardMoveReason"}:        {calls: 1, tests: []string{"TestArchitectUnchangedByABackwardMoveFromAdmitted"}},
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}:            {calls: 1, tests: []string{"TestArchitectUnchangedByABackwardMoveFromAdmitted"}},
	// The role the hooks of a task's line work, read on the phases of its steps, its retro and its
	// merge, which admitted never is (taskWorks).
	{file: "internal/workflow/hooks.go", fn: "taskWorks"}: {calls: 1, tests: []string{"TestTwoTasksOfTwoRolesKeepTheirOwnCounts"}},
	// The role of a held task's step at the phase its hold is from, which a retry of a held claim
	// names its task by (api's heldTaskOfRole); no hold is from admitted.
	{file: "internal/record/record.go", fn: "HeldTasks"}: {calls: 1, tests: []string{"TestARetryOfAClaimRetriesTheHeldTaskOfItsRole"}},
	// Whether the task the per-issue read judges stands in implementing, for an issue with plan
	// rows: an unheld running step of that task at implementing, which no step at admitted is.
	{file: "internal/daemon/issue_reads.go", fn: "issueRecords.implementing"}: {calls: 1, tests: []string{"TestAHeldTaskIsNotToldItsPullRequestIsMissing"}},
	// The roles of the running steps of the settled pull request's task where its copy stands
	// (settlementReach, ownSteps), which a pull request at admitted has none of.
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{"TestASettlementMovesNothingAndTellsTheThreeRoles"}},
	// The role of the step at a task's place, of the phase's role on a run with no plan rows: what
	// R9's exemption reads (samePhaseExempt) only past record.OpenChildHolds, the role whose step a
	// move of the task ends and the role it starts (Engine.transition), whose notice of the move out
	// of admitted names no role (noticeFor), the role a return out of awaiting_children starts
	// (Engine.goBack), the role of the step a freed agent starts (Engine.handOn), the role a restart
	// starts at a task's first step (Engine.startAtFirstStep) and the role of the first step of each
	// task whose needs are done (Engine.startReady), none of which is admitted's, the role whose
	// claim the start of a step names (Engine.startAgent, Engine.upgradedStart), which runs no step
	// at admitted, the role the notice of a task its owner stopped names (Engine.taskStopped), the
	// architect at admitted as at accepting, where the stop ends no process, and the role of a held
	// or stopped task's step that a fact of a role is read on (heldOrStoppedOf, reached by
	// Engine.scopeOfRole and Engine.completionScope), which picks a task and starts nothing. At step
	// it is the role of the deployment the plan names there, which the tests after the first hold:
	// the move a step of such a role starts and reports (Engine.transition), the stop of its task
	// (Engine.taskStopped), its start's agent (Engine.startAgent) and the row of its place that a
	// start no start of this release counted reads (Engine.upgradedStart).
	{file: "internal/workflow/line.go", fn: "Walk.endingRole"}: {calls: 1, tests: []string{"TestParentWaitsHoldsEveryPhaseStart", "TestADeploymentRoleOfAnyTypeStartsAndReports",
		"TestAnOwnersStopAtADeploymentStepNamesItsRole", "TestTheStartOfADeploymentStepNamesItsAgent", "TestATaskMovesToItsRowsPlaceAndCountsItsReturn"}},
	// The role of the held step at the phase the hold is from, a held task's own step there first
	// (RunningAt); a held phase is never admitted.
	{file: "internal/workflow/plan_stop.go", fn: "heldStepRole"}:                       {calls: 2, tests: []string{"TestACarriedRootResumesFromTheApprovedHeadAndTheHold"}},
	{file: "internal/workflow/gate.go", fn: "acceptingStepAgent"}:                      {calls: 1, tests: []string{"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt"}},
	{file: "internal/workflow/conflict_notice.go", fn: "Engine.tellConfirmedConflict"}: {calls: 1, tests: []string{"TestConfirmedConflictTellsTheCurrentRoleOncePerHead"}},
	{file: "internal/workflow/retro.go", fn: "Engine.retroAgentRole"}:                  {calls: 1, tests: []string{"TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro"}},
	{file: "internal/workflow/retro_hold.go", fn: "retroHeldNotice"}:                   {calls: 1, tests: []string{"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro"}},
	{file: "internal/workflow/retro_hold.go", fn: "Engine.StartHeldRetro"}:             {calls: 1, tests: []string{"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro"}},
	{file: "internal/workflow/standing.go", fn: "reportsBefore"}:                       {calls: 1, tests: []string{"TestATaskNamesItsWorkingCopyItsStepAndTheReportsBeforeIt"}},
	{file: "internal/workflow/standing.go", fn: "workingCopyOf"}:                       {calls: 1, tests: []string{"TestWorkingCopyNamesTheDirectoryOfThePhasesWorker"}},
	{file: "internal/workflow/steps.go", fn: "Engine.upgradedStart"}:                   {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep"}},
	// Whether a task stands at its owner's acceptance, the running step at accepting alone, which a
	// CI settlement wakes the owning architect for; never admitted.
	{file: "internal/workflow/wake.go", fn: "taskAtAcceptance"}: {calls: 1, tests: []string{"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker"}},
	{file: "internal/workflow/steps.go", fn: "endOfTransition"}: {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep"}},
	// The role of each running step one row of the plan rows reads (three calls of roleAt): the
	// implementer at a retro, the merger at a merge, and at a step the worker of the phase its own
	// role runs as, the architect at the owner's acceptance and the reviewer for the reviewer of
	// tester+reviewer, whose step stands at the join's phase, testing. No row reads admitted: no
	// step, retro or merge runs as it (plan.RunsAs).
	{file: "internal/record/record.go", fn: "stepOfRow"}: {calls: 3, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps", "TestAJoinKeepsEachReportUntilItsTaskMoves"}},
	// Whether a review round is open where the issue stands: a running step of the reviewer at the
	// issue's phase (ReviewOpen), or at the phase it stands at while held (ReviewStands), as the
	// reviewer of tester+reviewer runs at testing. It answers false at each phase the architect
	// works: no step runs at admitted (record.RunningOf), and the step at accepting is the owner's
	// acceptance, the architect's, so a review there decides no round.
	{file: "internal/record/record.go", fn: "Issue.ReviewOpen"}:   {calls: 1, tests: []string{"TestAJoinKeepsEachReportUntilItsTaskMoves"}},
	{file: "internal/record/record.go", fn: "Issue.ReviewStands"}: {calls: 1, tests: []string{"TestAReviewOutsideReviewingRecordsNoRound"}},
	// Whether a task queued for the tester's or the reviewer's claim still has its role's step
	// running at the phase it was queued for (TaskHolds, after PhaseHolds). The architect is no
	// role of that check, so its answer for admitted and accepting is PhaseHolds's, and at admitted
	// no step runs.
	{file: "internal/record/record.go", fn: "TaskHolds"}: {calls: 1, tests: []string{"TestATaskOfAJoinsStepHoldsOnlyWhileItsStepRuns"}},
	// Whether the completing role's step runs at the phase the issue stands in, so that its
	// completion is held to its record there (recordBacked), as the reviewer's of tester+reviewer
	// in testing is. At admitted no step runs, the architect's among them, so the read is false and
	// the completion is answered as before; at accepting the architect's completion is of the
	// issue's phase already (phase.Of), so the read adds nothing for the architect.
	{file: "internal/api/handoff.go", fn: "server.answerCompletion"}: {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	// Whether a completion at a join is current: a running step of the completing role at the
	// issue's phase. It is read only where the task stands at a join, whose steps plan.Supported
	// holds to the tester and the reviewer (joinRole), so it never reads admitted or accepting.
	{file: "internal/workflow/engine.go", fn: "Engine.handoff"}: {calls: 1, tests: []string{"TestAReviewersCompletionAtAJoinInTestingIsTaken"}},
	// The role of each step of the join a task stands at, by the phase its step runs as: the tester
	// and the reviewer, the only roles plan.Supported joins (joinRole), so testing and reviewing and
	// never a phase the architect works.
	{file: "internal/workflow/join.go", fn: "Engine.settleJoin"}: {calls: 1, tests: []string{"TestOneReturnCarriesBothReports"}},
	{file: "internal/workflow/join.go", fn: "Walk.joinedPlace"}:  {calls: 1, tests: []string{"TestTesterAndReviewerStartOnTheSameHead"}},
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
// of the bare name inside the package that declares it; record's roleAt, which answers
// phase.RoleFor for every phase but step, a call of its bare name, which only record declares; and
// record.Issue's RunningAt, RunsAt, RolesAt and WorkerAt, whose steps carry the role of their phase
// (record.RunningOf: the architect at the owner's acceptance) and whose WorkerAt answers
// phase.RoleFor's role where no step runs, a call of any of them on any phase but phase.Step, where
// a step names only the role a plan gives it and never the architect. A bare RoleFor that is no
// call is a field key and not a read, and appauth.AppRoleFor is another function and is not one of
// these.
func readsRoleFor(node ast.Node) bool {
	switch read := node.(type) {
	case *ast.CallExpr:
		if name, ok := read.Fun.(*ast.Ident); ok {
			return name.Name == "RoleFor" || name.Name == "roleAt"
		}
		if selector, ok := read.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"RunningAt", "RunsAt", "RolesAt", "WorkerAt"}, selector.Sel.Name) {
			return len(read.Args) == 0 || !isStep(read.Args[0])
		}
	case *ast.SelectorExpr:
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
