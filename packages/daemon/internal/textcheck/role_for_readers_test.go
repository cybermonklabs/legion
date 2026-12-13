package textcheck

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
// handoff both ask) answers a completion at admitted as one of a phase its role does not work,
// since it reads the running steps there and no step runs at admitted
// (record.RunningOf). Every other site reaches its answer through a guard that
// starts, resumes or reports no architect as a phase worker, or names the role an admitted root's
// entry numbers are of, or answers the issue's own phase for the architect's completion there, as
// its reader took the issue's phase while RoleFor named no role (phase.Of), or reads only the
// phases of a plan's steps, which admitted never is (reportsBefore and
// record.StoredPlan.Running, which reads the phase of the step, the retro or the merge a running
// task stands at, and answers an error for a task that stands at no act), or reads the retro's or
// the merge's phase, which is not admitted (retroHeldNotice, and Engine.StartHeldRetro for the
// role it hands startMove, which run only for a parent held before its retro for the issues
// beneath it, the second reading the role of its task's last step from the stored step and not
// through RoleFor, and Engine.retroAgentRole, which names the agent of the retro after a close by
// the retro's phase alone, the implementer, never the architect, even for an issue that closes at
// admitted), or reads the roles of the retro and the merge alone, the places that stand after
// every step (taskWorks, which reads the role of each of a task's steps on the step, and record's
// rolePlace, which gives a task at no act, as at admitted, its role's first place), or answers
// RoleFor's role for every phase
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
	{file: "cmd/legion/main.go", fn: "entriesBehind"}: {calls: 1, tests: []string{"TestStatePlainNamesTheRolesBehindTheirEntryAndTheRootsTheStateNamesAnArmFor"}},
	// The role a refusal under an accepted ancestor asks to move it back: the role of the retro or
	// merging it stands in, or is held from (record.StandsAt). An accepted ancestor (record.Accepted)
	// is never at admitted.
	{file: "internal/api/architect.go", fn: "childUnderAcceptedParent"}:   {calls: 2, tests: []string{"TestTheRoleWorkingAnAcceptedRootMovesItBackAndTheRerunIsTaken", "TestTheDoorsRefuseAChildUnderARootHeldFromAnAcceptedPhase"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}:         {calls: 1, tests: []string{"TestAnOperatorRetryOfAStoppedArchitectRelaunchesItThroughItsMachine", "TestTheOperatorRetriesADeploymentRolesClaim"}},
	{file: "internal/api/owed.go", fn: "owedBy"}:                          {calls: 1, tests: []string{"TestClaimOwedIsThePhaseOnceTheCheckHasLeftTheLookItsTesterServed", "TestClaimOwedAtAStepIsTheRunningStepsRoles"}},
	{file: "internal/daemon/design_news_send.go", fn: "memberDraft.told"}: {calls: 1, tests: []string{"TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}:                  {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted", "TestADeploymentRoleReportsWithAVerdictAndACommit", "TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/phase/phase.go", fn: "Of"}:                           {calls: 1, tests: []string{"TestArchitectUnchangedByItsCompletionAtAdmitted"}},
	{file: "internal/projection/project.go", fn: "Project"}:               {calls: 1, tests: []string{"TestProjectShowsARootsArchitectHandshake", "TestTheServedStateNamesTheRunningDeploymentRole"}},
	{file: "internal/record/design_news.go", fn: "untold"}:                {calls: 1, tests: []string{"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/record/phase_rows.go", fn: "rolePlace"}:              {calls: 2, tests: []string{"TestRoleRowAtIsTheRowOfARolesStepWhereTheTaskStands"}},
	{file: "internal/record/plan.go", fn: "StoredPlan.Running"}:           {calls: 1, tests: []string{"TestALaterVersionChangesTheTextOfARunningTaskAlone", "TestRunningNamesTheRoleOfEachRunningActAndRefusesAPlaceNoRoleWorks"}},
	{file: "internal/record/record.go", fn: "RunningOf"}:                  {calls: 1, tests: []string{"TestAnIssueOfOneTaskReadsTheStepItStandsAtInEveryPhase"}},
	{file: "internal/record/record.go", fn: "Issue.WorkerAt"}:             {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep", "TestAnIssueReadsTheRoleOfItsRunningStep"}},
	{file: "internal/record/record.go", fn: "PlaceAgent"}:                 {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep"}},
	{file: "internal/record/store.go", fn: "WorkingRoles"}:                {calls: 1, tests: []string{"TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice", "TestAHeldStepOfTheDeploymentNamesItsRole", "TestARetryOfADeploymentStepRestartsItsRole"}},
	{file: "internal/record/record.go", fn: "roleAt"}:                     {calls: 1, tests: []string{"TestAnIssueReadsTheRoleOfItsRunningStep", "TestRunningNamesTheRoleOfEachRunningActAndRefusesAPlaceNoRoleWorks"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}:         {calls: 1, tests: []string{"TestAHoldOrALandedGoesToTheWorkerOfThePhaseItNames", "TestAMergeForwardAtAStepOfADeploymentRoleTellsThatRole", "TestAMergeForwardTellsNoRoleTheDeploymentLost"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardMessage.tells"}:  {calls: 1, tests: []string{"TestAMergeForwardReviewTellsTheArchitectAndTheWorkerOfThePhase"}},
	// The role that works the step where the issue stands, compared with the role an ask made at
	// the task's implementation step asked (MergeForward.Own): it is read only while the issue
	// stands in the phase that ask was made in, implementing or step, so never at admitted, where no
	// merge forward is asked (classify.MergeForwardStands: admitted stands on no task's line).
	{file: "internal/record/outbox.go", fn: "MergeForwardOwedAt"}: {calls: 1, tests: []string{
		"TestAMergeForwardAtTheImplementationStepAsksItsAgentAlone", "TestAnAskAtTheImplementationStepIsAskedAgainOnceTheTaskMovesOn"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{"TestTheArchitectTaskOfEachShape", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	{file: "internal/workflow/effects.go", fn: "RoleFor"}:                   {calls: 1, tests: []string{"TestRoleForAnswersEveryPhaseOfPhaseAll"}},
	// The role of the retro and of the merge of a task's line, which admitted never is, beside the
	// role the plan names for each step of the task, read on the step (taskWorks).
	{file: "internal/workflow/hooks.go", fn: "taskWorks"}: {calls: 1, tests: []string{"TestTwoTasksOfTwoRolesKeepTheirOwnCounts",
		"TestAHookOnATaskOfSeveralPromptsTheDeploymentRoleOfItsStep"}},
	// The role of a held task's step at the phase its hold is from, which a retry of a held claim
	// names its task by (api's heldTaskOfClaim); no hold is from admitted.
	{file: "internal/record/record.go", fn: "HeldTasks"}: {calls: 1, tests: []string{"TestARetryOfAClaimRetriesTheHeldTaskOfItsRole"}},
	// Whether the task the per-issue read judges stands in implementing, for an issue with plan
	// rows: an unheld running step of that task at implementing, which no step at admitted is.
	{file: "internal/daemon/issue_reads.go", fn: "issueRecords.implementing"}: {calls: 1, tests: []string{"TestAHeldTaskIsNotToldItsPullRequestIsMissing"}},
	// The roles of the running steps of the settled pull request's task where its copy stands
	// (settlementReach, ownSteps), which a pull request at admitted has none of.
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{"TestASettlementMovesNothingAndTellsTheThreeRoles"}},
	// The role of the step at a task's place, of the phase's role on a run with no plan rows: what
	// R9's exemption reads (samePhaseExempt) only past record.OpenChildHolds, the role whose step a
	// move of the task ends and the role it starts (Engine.transition, Engine.arrive), whose notice
	// of the move out of admitted names no role (noticeFor), the role whose completion names the
	// report and the commit that move's end takes (endOfTransition), the role a return out of
	// awaiting_children starts (Engine.goBack), the role of the step a freed agent starts
	// (Engine.handOn), the role a restart starts at a task's first step (Engine.startAtFirstStep)
	// and the role of the first step of each task whose needs are done (Engine.startReady), none of
	// which is admitted's, the role whose claim the start of a step names (Engine.startAgent,
	// Engine.upgradedStart), which runs no step at admitted, the role the notice of a task its
	// owner stopped names (Engine.taskStopped), the architect at admitted as at accepting, where
	// the stop ends no process, and the role of a held or stopped task's step that a fact of a role
	// is read on (heldOrStoppedOf, reached by Engine.scopeOfRole and Engine.completionScope), which
	// picks a task and starts nothing. At step it is the role of the deployment the plan names
	// there, which the tests after the first hold: the move a step of such a role starts and
	// reports (Engine.transition, Engine.arrive), the stop of its task (Engine.taskStopped), its
	// restart (Engine.startAtFirstStep), its start's agent (Engine.startAgent), the row of its
	// place that a start no start of this release counted reads (Engine.upgradedStart), and the
	// commit the end of a step of a role the plan defines takes from its completion
	// (endOfTransition).
	{file: "internal/workflow/line.go", fn: "Walk.endingRole"}: {calls: 1, tests: []string{"TestParentWaitsHoldsEveryPhaseStart", "TestADeploymentRoleOfAnyTypeStartsAndReports",
		"TestAnOwnersStopAtADeploymentStepNamesItsRole", "TestTheStartOfADeploymentStepNamesItsAgent", "TestATaskMovesToItsRowsPlaceAndCountsItsReturn",
		"TestARetryOfADeploymentStepRestartsItsRole", "TestAStopReachesTheDeploymentRoleThatRuns", "TestABackwardMoveNamesWhoAskedAndGivesTheirWords",
		"TestAStepOfARoleOfAPlanEndsAtTheCommitItsCompletionReports"}},
	// The role of the held step at the phase the hold is from, a held task's own step there first
	// (RunningAt); a held phase is never admitted.
	{file: "internal/workflow/plan_stop.go", fn: "heldStepRole"}: {calls: 2, tests: []string{"TestACarriedRootResumesFromTheApprovedHeadAndTheHold",
		"TestAHeldStepOfTheDeploymentNamesItsRole", "TestARetryOfADeploymentStepRestartsItsRole"}},
	{file: "internal/workflow/gate.go", fn: "acceptingStepAgent"}:            {calls: 1, tests: []string{"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt"}},
	{file: "internal/workflow/conflict_notice.go", fn: "conflictNoticeRole"}: {calls: 1, tests: []string{"TestConfirmedConflictTellsTheCurrentRoleOncePerHead", "TestAConflictNoticeAtStepFollowsTheRunningStepsRole"}},
	{file: "internal/workflow/retro.go", fn: "Engine.retroAgentRole"}:        {calls: 1, tests: []string{"TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro"}},
	{file: "internal/workflow/retro_hold.go", fn: "retroHeldNotice"}:         {calls: 1, tests: []string{"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro"}},
	{file: "internal/workflow/retro_hold.go", fn: "Engine.StartHeldRetro"}:   {calls: 1, tests: []string{"TestAParentWithNoAcceptanceIsHeldBeforeItsRetro", "TestAHeldRetroAfterADeploymentStepGetsItsReport"}},
	{file: "internal/workflow/standing.go", fn: "reportsBefore"}:             {calls: 1, tests: []string{"TestATaskNamesItsWorkingCopyItsStepAndTheReportsBeforeIt"}},
	{file: "internal/workflow/steps.go", fn: "Engine.upgradedStart"}:         {calls: 1, tests: []string{"TestAnIssueAtAdmittedRunsNoStep"}},
	// Whether a task stands at its owner's acceptance, the running step at accepting alone, which a
	// CI settlement wakes the owning architect for; never admitted.
	{file: "internal/workflow/wake.go", fn: "taskAtAcceptance"}: {calls: 1, tests: []string{"TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker"}},
	// The role of each running step one row of the plan rows reads (three calls of roleAt): the
	// implementer at a retro, the merger at a merge, and at a step the worker of the phase its own
	// role runs as, the architect at the owner's acceptance and the reviewer for the reviewer of
	// tester+reviewer, whose step stands at the join's phase, testing. No row reads admitted: no
	// step, retro or merge runs as it (plan.RunsAs).
	{file: "internal/record/record.go", fn: "stepOfRow"}: {calls: 3, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps", "TestAJoinKeepsEachReportUntilItsTaskMoves"}},
	// The role of each later step of the join a running step stands at, read by stepOfRow's rule
	// (one call of roleAt, at the phase the step's own role runs as), to find that step's own place,
	// whose row and claim hold its news and fence its start (record.PhaseHolder,
	// record.StepRowOfClaim). A join holds the tester and the reviewer alone (plan's joinRole), so
	// each step it reads runs as testing or reviewing, never as a phase the architect works.
	{file: "internal/record/news_holders.go", fn: "joinedPlace"}: {calls: 1, tests: []string{"TestAJoinedStepIsHeldByTheWorkerOfItsOwnPlace"}},
	{file: "internal/record/news_holders.go", fn: "NewsClaims.stepWorker"}: {calls: 1, tests: []string{
		"TestAJoinedStepIsHeldByTheWorkerOfItsOwnPlace", "TestTwoClaimsOfOneRoleEachStartAtTheirOwnStepsEntry"}},
	// Whether a review round is open where the issue stands: a running step of the reviewer at the
	// issue's phase (ReviewOpen), or at the phase it stands at while held (ReviewStands), as the
	// reviewer of tester+reviewer runs at testing. It answers false at each phase the architect
	// works: no step runs at admitted (record.RunningOf), and the step at accepting is the owner's
	// acceptance, the architect's, so a review there decides no round.
	{file: "internal/record/record.go", fn: "Issue.ReviewOpen"}:   {calls: 1, tests: []string{"TestAJoinKeepsEachReportUntilItsTaskMoves"}},
	{file: "internal/record/record.go", fn: "Issue.ReviewStands"}: {calls: 1, tests: []string{"TestAReviewOutsideReviewingRecordsNoRound"}},
	// The role of each step of the join a task stands at, by the phase its step runs as: the tester
	// and the reviewer, the only roles the stored join engine runs together (runsTogether), so
	// testing and reviewing and never a phase the architect works. Public joins stay refused.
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
