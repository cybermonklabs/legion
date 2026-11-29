package textcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// runningStepsReaders is every non-test reader of an issue's running steps in the daemon: each
// function that reads record.Issue's Running, or calls its RunningAt or StepOfAgent, or
// internal/workflow's OpenStepsOf, with how many times it does and the behaviour tests that hold
// what it does with what it reads. An issue of several tasks has several running steps, so each
// reader decides which of them it reads: all of them (a resume path reaches each running step's
// claim, OpenStepsOf), the ones at one phase (RunningAt), or the one of one agent (StepOfAgent).
// The base's one running role, record.Issue.StepRole, its record.Issue.RoleAt and
// internal/workflow's OpenRoleOf, OpenRoleAt and OpenWorker, each of which read one role for the
// issue, are gone, and a read of any of them fails the test.
//
// A reader this list does not hold fails the test, so a new one is decided, and named with the test
// that holds it, rather than reading one step of several by chance.
var runningStepsReaders = map[roleForSite]roleForReader{
	{file: "internal/admit/admit.go", fn: "Admission.phaseWorkersOf"}: {calls: 1, tests: []string{"TestTheAdmissionReadsTheRunningDeploymentRole"}},
	{file: "internal/admit/admit.go", fn: "Admission.workerEntries"}:  {calls: 1, tests: []string{"TestTheAdmissionReadsTheRunningDeploymentRole"}},
	{file: "internal/admit/stalled.go", fn: "stalledTreeReason"}: {calls: 1, tests: []string{
		"TestTheAdmissionReadsTheRunningDeploymentRole", "TestAWaitByDesignIsNeverToldAsAStall"}},
	{file: "internal/api/claimstart.go", fn: "server.worksPhase"}:    {calls: 1, tests: []string{"TestTheOperatorRetriesADeploymentRolesClaim"}},
	{file: "internal/api/handoff.go", fn: "server.answerCompletion"}: {calls: 1, tests: []string{"TestADeploymentRoleReportsWithAVerdictAndACommit"}},
	{file: "internal/api/handoff.go", fn: "heldTaskNotCurrent"}:      {calls: 1, tests: []string{"TestAHeldStepTaskBacksOnlyTheRunningStepsRole"}},
	{file: "internal/api/owed.go", fn: "owedBy"}: {calls: 1, tests: []string{
		"TestClaimOwedAtAStepIsTheRunningStepsRoles", "TestTheOwedRouteAtAStepOwesTheRunningStepsRoleItsWork"}},
	{file: "internal/daemon/design_news_holders.go", fn: "phaseHolder"}: {calls: 2, tests: []string{
		"TestDesignNewsReachesTheRoleOfARunningDeploymentStep", "TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news_holders.go", fn: "newsClaims.holdsRecord"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news_send.go", fn: "memberDraft.told"}: {calls: 3, tests: []string{"TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/daemon/idle.go", fn: "checkClaim"}: {calls: 1, tests: []string{
		"TestAnIdleReleaseAtAStepReadsThroughTheRoleOfTheStep", "TestAStepWorkspaceDeclineReachesItsWorkerBesideAnOlderRoleClaim"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.heldStartRefused"}: {calls: 1, tests: []string{
		"TestAStartRowLaunchesTheAgentOfAHeldClaimAgainOnlyWhenSomeoneDecidedIt"}},
	{file: "internal/daemon/outbox.go", fn: "outbox.supervise"}: {calls: 1, tests: []string{"TestAStartOfAnotherStepsRoleFinishesWithoutActing"}},
	{file: "internal/daemon/podkeep.go", fn: "supervision.openPhaseWorker"}: {calls: 1, tests: []string{
		"TestAKeptPodsNoticeGoesToTheControllerWhenNoArchitectWillHearIt"}},
	{file: "internal/daemon/workflow.go", fn: "workflowRuntime.phaseRole"}: {calls: 1, tests: []string{"TestPhaseRoleAnswersTheRoleOfTheRunningStep"}},
	{file: "internal/intake/facts.go", fn: "EntryFence"}: {calls: 1, tests: []string{
		"TestADeploymentRoleReportsWithAVerdictAndACommit", "TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused"}},
	{file: "internal/projection/project.go", fn: "Project"}: {calls: 1, tests: []string{"TestTheServedStateNamesTheRunningDeploymentRole"}},
	{file: "internal/record/design_news.go", fn: "untold"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken", "TestDesignNewsReachesTheRoleOfARunningDeploymentStep"}},
	{file: "internal/record/design_news.go", fn: "newsAgents"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken", "TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken"}},
	{file: "internal/record/observed.go", fn: "ObservationOf"}: {calls: 1, tests: []string{"TestTheServedStateNamesTheRunningDeploymentRole"}},
	{file: "internal/record/outbox.go", fn: "MergeForwardWorker"}: {calls: 1, tests: []string{
		"TestClaimOwedAtAStepIsNothingWhileAMergeForwardHoldsTheStepsRole"}},
	{file: "internal/record/record.go", fn: "IssueStanding"}:     {calls: 1, tests: []string{"TestTheIdleViewReadsEachRunningStep"}},
	{file: "internal/record/record.go", fn: "Issue.RunningAt"}:   {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	{file: "internal/record/record.go", fn: "Issue.StepOfAgent"}: {calls: 1, tests: []string{"TestAnIssueReadsEachOfItsRunningSteps"}},
	{file: "internal/record/record.go", fn: "Issue.StepIsOf"}:    {calls: 1, tests: []string{"TestADeploymentRoleReportsWithAVerdictAndACommit"}},
	{file: "internal/record/store.go", fn: "scanIssue"}: {calls: 1, tests: []string{
		"TestAnIssueReadsEachOfItsRunningSteps", "TestTheRunningStepOfAnIssueOfOneTaskIsTheBasesOpenRoleInEveryPhase"}},
	{file: "internal/workflow/architect_start.go", fn: "writeCarriedPhase"}: {calls: 1, tests: []string{
		"TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	{file: "internal/workflow/awaiting_children.go", fn: "standingRole"}: {calls: 1, tests: []string{"TestParentWaitsHoldsEveryPhaseStart"}},
	{file: "internal/workflow/catch_up.go", fn: "TreeCatchUp"}:           {calls: 1, tests: []string{"TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	{file: "internal/workflow/catch_up.go", fn: "readyStep"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheResumePathsGiveTheRunningDeploymentRoleItsWork"}},
	{file: "internal/workflow/effects.go", fn: "unpromptedPhaseWorker"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	{file: "internal/workflow/engine.go", fn: "Engine.queueRefusedStart"}: {calls: 1, tests: []string{
		"TestARefusedLaunchOfTheRolesWorkerIsSentTheOwedEntryWhateverClaimItsRowNames"}},
	{file: "internal/workflow/engine.go", fn: "Engine.retryPhase"}: {calls: 1, tests: []string{"TestARetryOfADeploymentStepRestartsItsRole"}},
	{file: "internal/workflow/engine.go", fn: "backwardRefusal"}: {calls: 2, tests: []string{
		"TestABackwardMoveToStepNamesWhichStep", "TestADeploymentRoleMovesItsTaskBack"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 1, tests: []string{
		"TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	{file: "internal/workflow/gate.go", fn: "acceptingStepAgent"}: {calls: 1, tests: []string{
		"TestTheOpeningIsOwedToAnAcceptingChildsRowOnlyWhereAChildsArchitectHoldsIt",
		"TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent"}},
	{file: "internal/workflow/idle.go", fn: "idlePhaseOpen"}: {calls: 1, tests: []string{
		"TestTheIdleReleaseTakesNoClaimOfARunningStep", "TestAPhaseReminderIsArmedOnlyForTheClaimTheStepNames"}},
	{file: "internal/workflow/line.go", fn: "Engine.moveTask"}: {calls: 2, tests: []string{"TestAMoveOfTheTaskSetsTheRoleOfItsStep"}},
	{file: "internal/workflow/plan_stop.go", fn: "rolesAt"}:    {calls: 1, tests: []string{"TestAStopReachesTheDeploymentRoleThatRuns"}},
	{file: "internal/workflow/plan_stop.go", fn: "Engine.taskStopped"}: {calls: 1, tests: []string{
		"TestStopTaskHoldsTheIssueAndStopsTheStep", "TestAStopReachesTheDeploymentRoleThatRuns"}},
	{file: "internal/workflow/resume.go", fn: "Engine.suspendedPhaseOwners"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheResumePathsGiveTheRunningDeploymentRoleItsWork"}},
	{file: "internal/workflow/review.go", fn: "Engine.tellChecks"}: {calls: 1, tests: []string{
		"TestASettlementMovesNothingAndTellsTheThreeRoles", "TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole"}},
	{file: "internal/workflow/silence.go", fn: "Engine.phaseWorkerRecord"}: {calls: 1, tests: []string{
		"TestTheResumePathsGiveTheRunningDeploymentRoleItsWork"}},
	{file: "internal/workflow/steps.go", fn: "workerAt"}: {calls: 1, tests: []string{
		"TestTheStartOfADeploymentStepNamesItsAgent", "TestAKeyedAgentsStepOfAnotherRoleCountsOnlyThatRolesLaunch"}},
	{file: "internal/workflow/stranded.go", fn: "strandedStep"}: {calls: 2, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestTheResumePathsGiveTheRunningDeploymentRoleItsWork"}},
	{file: "internal/workflow/wake.go", fn: "Engine.wakeOnSettlement"}: {calls: 1, tests: []string{"TestEachResumePathReachesEachRunningStep"}},
	{file: "internal/workflow/wake.go", fn: "OpenStepsOf"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestAnArchitectGetsNoBackstop"}},
	{file: "internal/workflow/wake.go", fn: "OpenWorkers"}: {calls: 1, tests: []string{
		"TestEachResumePathReachesEachRunningStep", "TestAPauseStopOfAStepsWorkerArmsItsBackstop"}},
	{file: "internal/workflow/wake.go", fn: "PromotedOwners"}: {calls: 1, tests: []string{"TestAPromotionStartsEachRunningStepOfAMember"}},
}

// goneRunningReaders is the base's readers of the one running role of an issue, by the package
// that declared each: a read of any of them fails the test.
var goneRunningReaders = map[string][]string{
	modulePath + "/internal/record":   {"StepRole", "RoleAt"},
	modulePath + "/internal/workflow": {"OpenRoleOf", "OpenRoleAt", "OpenWorker"},
}

// The reader list of the running steps is complete, and nothing reads the base's one running role.
// The daemon's non-test packages are loaded with their types from the module root, so a read is
// told by what it reads (record.Issue's field or method, workflow's function) and not by its name
// alone: pods.IdleView and api.RegisteredTask carry a Running of their own, which are no readers
// here. The test files are parsed for the test names the list points at.
func TestEveryReaderOfTheRunningStepsNamesItsTest(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	loaded, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  root,
	}, "./...")
	if err != nil {
		t.Fatalf("UNKNOWN: load the daemon's packages: %v", err)
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	found := map[roleForSite]int{}
	for _, pkg := range loaded {
		for _, loadErr := range pkg.Errors {
			t.Fatalf("UNKNOWN: load %s: %v", pkg.PkgPath, loadErr)
		}
		for _, file := range pkg.Syntax {
			relative, err := filepath.Rel(absoluteRoot, pkg.Fset.Position(file.Pos()).Filename)
			if err != nil {
				t.Fatal(err)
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
					switch read := readOfRunningSteps(pkg.TypesInfo, node); read {
					case "":
					case "running":
						found[site]++
					default:
						t.Errorf("%s's %s reads %s, the base's one running role of an issue: read the running steps (record.Issue.Running, RunningAt, workflow.OpenStepsOf) and name the test that holds the read here",
							site.file, site.fn, read)
					}
					return true
				})
			}
		}
	}
	declared := declaredTests(t, root)

	for _, site := range sortedSites(runningStepsReaders) {
		pinned := runningStepsReaders[site]
		calls, reads := found[site]
		switch {
		case !reads:
			t.Errorf("%s's %s reads the running steps in this test's table and not in the source: remove the entry, or name the function that reads them now", site.file, site.fn)
		case calls != pinned.calls:
			t.Errorf("%s's %s reads the running steps %d times, want the %d this test's table pins: decide which steps each new read takes", site.file, site.fn, calls, pinned.calls)
		}
		if len(pinned.tests) == 0 {
			t.Errorf("%s's %s names no behaviour test: name the test that holds which running steps it reads", site.file, site.fn)
		}
		for _, test := range pinned.tests {
			if !declared[test] {
				t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, test)
			}
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := runningStepsReaders[site]; !pinned {
			t.Errorf("%s's %s reads the running steps %d times and is in no entry of this test's table: decide which of an issue's running steps it reads, and write the site and the test that holds it here",
				site.file, site.fn, found[site])
		}
	}
}

// readOfRunningSteps is what node reads of an issue's running steps: "running" for a selection of
// record.Issue's Running, RunningAt or StepOfAgent, or a use of internal/workflow's OpenStepsOf;
// the name of a gone reader (goneRunningReaders) for a selection or a use of one of those; and ""
// for anything else.
func readOfRunningSteps(info *types.Info, node ast.Node) string {
	switch read := node.(type) {
	case *ast.SelectorExpr:
		selection := info.Selections[read]
		if selection == nil || !isRecordIssue(selection.Recv()) {
			return ""
		}
		switch name := read.Sel.Name; name {
		case "Running", "RunningAt", "StepOfAgent":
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
			return "workflow." + used.Name()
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

// isGoneReader is whether name, declared in the package of path, is one of the base's readers of
// the one running role.
func isGoneReader(path, name string) bool {
	for _, gone := range goneRunningReaders[path] {
		if gone == name {
			return true
		}
	}
	return false
}

// declaredTests is every top-level Test function the test files under root declare, whatever
// build tag a file carries.
func declaredTests(t *testing.T, root string) map[string]bool {
	t.Helper()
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
		t.Fatalf("read the daemon's test files: %v", err)
	}
	return declared
}
