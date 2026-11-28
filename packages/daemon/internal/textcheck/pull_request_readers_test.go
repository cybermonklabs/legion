package textcheck

// The list of every reader of an issue's pull request stands here, beside the list of the readers
// of phase.RoleFor (role_for_readers_test.go), for the same reason: it reads every Go file of
// packages/daemon, test files included, for the test names the list points at, and a test of
// internal/record or internal/workflow that read them would put every test file of the module on
// the filter of the daemon's Go job.
//ci:reads packages/daemon/**/*.go walks every .go file under packages/daemon (../..) and TestEveryReaderOfAnIssuesPullRequestNamesWhichTasksItReads parses each one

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

// pullRequestSite is one function of the daemon that reads the pull requests of an issue: the file
// it is in, relative to the module root, and its name, a method's prefixed with its receiver type.
type pullRequestSite struct{ file, fn string }

// pullRequestReader is what the reader list pins for one site: each read of an issue's pull request
// the function makes, in the order the source holds them (pullRequestReads); the class of what it
// must read, one of the pullRequestClass values; the part of the plan of dispatch://INFRA-4113
// that makes it read that class (P2 for the readers this part moved); and the behaviour test that
// holds it, which that part writes.
type pullRequestReader struct {
	reads []string
	class pullRequestClass
	part  string
	test  string
}

// pullRequestClass is what a reader of an issue's pull request must read, as the table of row 4 of
// the plan section "P2. The pull requests of an issue are keyed by branch" of
// dispatch://INFRA-4113/artifact/plan-md@v8 gives it. Every class but theIssues names whose pull
// request among the tasks of the issue the reader reads.
type pullRequestClass string

const (
	// theIssues is the issue's own pull request, its row on the issue's branch
	// (record.Store.PullRequest, PullRequestRow): the one row of an issue of one task. A reader of
	// this class is one a later part moves to the class of the table, the part its row names.
	theIssues pullRequestClass = "the issue's, which a later part moves"
	// theMerge is the pull request of the task that merges (record.Store.MergePullRequest).
	theMerge pullRequestClass = "the task that merges"
	// itsBranch is the row of the branch the pull request a fact or a write names is on: the row a
	// write keyed by the issue and the branch replaces (record.Store.PutPullRequest), so the
	// pull request of one task never takes the place of another's.
	itsBranch pullRequestClass = "the row of its own branch"
	// itsNumber is the row of the pull request number a merge-forward message carries
	// (record.MergeForwardMessage.PullRequest), and the task that merges for a message that names
	// none, a row queued before the release.
	itsNumber pullRequestClass = "the number its message names, else the task that merges"
	// itsFact is the row of the pull request number a fact names, among the rows of each task of the
	// issue (record.Store.TaskPullRequests).
	itsFact pullRequestClass = "the number its fact names, among each task's"
)

// pullRequestReads are the reads of the record whose call the list counts: the two reads of the
// issue's own pull request, which later parts move away from, and the reads of one task's, the
// task that merges and each task's, each whole and as its row alone where a reader has one.
var pullRequestReads = []string{
	"PullRequest", "PullRequestRow",
	"PullRequestOfTask", "MergePullRequest", "MergePullRequestRow", "TaskPullRequests", "TaskPullRequestRows",
}

// issuePullRequestReads are the two reads of pullRequestReads of the issue's own pull request,
// which a reader of class theIssues reads and no reader of another class does.
var issuePullRequestReads = []string{"PullRequest", "PullRequestRow"}

// pullRequestReaders is every non-test reader of an issue's pull request in the daemon, with the
// class of what it must read, the part that moves it there and the behaviour test of that part. A
// reader is a call of one of pullRequestReads, or such a read passed as a value to a function that
// calls it (workflow's replacedPullRequest). The readers of class theIssues read the issue's own
// pull request, which is the one pull request of an issue of one task, and each later part
// changes the class of the rows it moves; part P8 deletes the issue's reads, and from then no row
// of class theIssues is left.
//
// A reader this list does not hold fails the test, and so does a row whose function no longer
// reads what the row pins, so a new reader is decided rather than reading whichever row of the
// issue comes first.
var pullRequestReaders = map[pullRequestSite]pullRequestReader{
	{file: "internal/admit/admit.go", fn: "Admission.readmit"}: {reads: []string{"PullRequest"}, class: theIssues, part: "P8",
		test: "TestAReadmittedOrphanCarriesEachTasksPullRequest"},
	{file: "internal/api/handoff_position.go", fn: "server.handoffPosition"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestACompletionsKeyNamesItsTasksPhase"},
	{file: "internal/daemon/issue_reads.go", fn: "issueRecord"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestTheReadJudgesTheNamedTaskElseTheImplementersElseTheOneThatMerges"},
	{file: "internal/daemon/pull_request_reads.go", fn: "workflowRuntime.openRecord"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestTheStartReadReadsTheOpenPullRequestOfEachTask"},
	{file: "internal/daemon/repositories.go", fn: "workflowRuntime.recordWithPullRequest"}: {reads: []string{"PullRequest"}, class: theIssues, part: "P8",
		test: "TestARepositoryCorrectionMovesEachTasksPullRequest"},
	{file: "internal/record/record.go", fn: "FillIdleClaims"}: {reads: []string{"MergePullRequestRow"}, class: theMerge, part: "P2",
		test: "TestTheIdleViewReadsTheMergingTasksPullRequest"},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.childrenHoldingSamePhaseStart"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestParentWaitsHoldsEveryPhaseStart"},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.StopForChildren"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestParentWaitsHoldsEveryPhaseStart"},
	{file: "internal/workflow/awaiting_children.go", fn: "Engine.ReturnFromChildren"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestParentWaitsHoldsEveryPhaseStart"},
	{file: "internal/workflow/cutover_merger_repair.go", fn: "Engine.cutoverStoppedMerger"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/effects.go", fn: "PhaseFinished"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/engine.go", fn: "Engine.handoff"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestTwoCompletionsOfOneRoleAreOfTheirOwnTasks"},
	{file: "internal/workflow/engine.go", fn: "Engine.backward"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestAWorkersMoveBackOfAPlanOfOneTaskNamesItsTask"},
	{file: "internal/workflow/engine.go", fn: "Engine.signOff"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestASignOffNamesItsTask"},
	{file: "internal/workflow/linger.go", fn: "Engine.leave"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/linger.go", fn: "Engine.openCheckIfMerged"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/linger.go", fn: "Engine.closeAwaitingMerge"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/linger.go", fn: "Engine.unfinishedHandOvers"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.mergeForwardOnEntry"}: {reads: []string{"PullRequest"}, class: theIssues, part: "P4",
		test: "TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.holdSentWorker"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest"},
	{file: "internal/workflow/merge_forward.go", fn: "askAgain"}: {reads: []string{"PullRequest"}, class: theIssues, part: "P4",
		test: "TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest"},
	{file: "internal/workflow/merge_forward.go", fn: "recordAskEnd"}: {reads: []string{"TaskPullRequests", "MergePullRequest"}, class: itsNumber, part: "P2",
		test: "TestAnAskEndAndAConflictConfirmWriteOnlyTheirOwnTasksRow"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.owedAskClause"}: {reads: []string{"PullRequest"}, class: theIssues, part: "P4",
		test: "TestAConflictOfATaskThatDoesNotMergeIsAskedForItsOwnPullRequest"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.clearMergeForward"}: {reads: []string{"PullRequest"}, class: theIssues, part: "P4",
		test: "TestALeaveClearsTheMergeForwardOfEachTasksPullRequest"},
	{file: "internal/workflow/merge_forward.go", fn: "MergeForwardAt"}: {reads: []string{"TaskPullRequestRows", "MergePullRequestRow"}, class: itsNumber, part: "P2",
		test: "TestAMergeForwardMessageIsJudgedAgainstTheRowItsNumberNames"},
	{file: "internal/workflow/merge_forward.go", fn: "Engine.conflictConfirmDone"}: {reads: []string{"TaskPullRequests"}, class: itsFact, part: "P2",
		test: "TestAnAskEndAndAConflictConfirmWriteOnlyTheirOwnTasksRow"},
	{file: "internal/workflow/plan_stop.go", fn: "Engine.restartTask"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P7",
		test: "TestAResumedStepNamesItsTasksPullRequest"},
	{file: "internal/workflow/pullrequest.go", fn: "Engine.putPullRequest"}: {reads: []string{"TaskPullRequestRows"}, class: itsBranch, part: "P2",
		test: "TestAPullRequestOpenedIsRecordedForTheTaskWhoseBranchItIsOn"},
	{file: "internal/workflow/pullrequest.go", fn: "Engine.pullRequestOpened"}: {reads: []string{"TaskPullRequests"}, class: itsBranch, part: "P2",
		test: "TestAPullRequestOpenedIsRecordedForTheTaskWhoseBranchItIsOn"},
	{file: "internal/workflow/pullrequest.go", fn: "MergingAt"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/pullrequest.go", fn: "Engine.pullRequestMissing"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P5",
		test: "TestAMissingPullRequestIsOfTheCompletingTask"},
	{file: "internal/workflow/resume.go", fn: "Engine.sweepMerged"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
	{file: "internal/workflow/retro_hold.go", fn: "Engine.StartHeldRetro"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P7",
		test: "TestAStartReadsItsTasksPullRequestOnce"},
	{file: "internal/workflow/run_end.go", fn: "Engine.mergeCanLand"}: {reads: []string{"PullRequestRow"}, class: theIssues, part: "P4",
		test: "TestTheMergeOfAnIssueIsItsMergingTasksPullRequest"},
}

// R6 of dispatch://INFRA-6523: the reader list is complete, each reader reads what its row pins,
// and nothing reads an issue's pull request that this test does not hold. A row of class theIssues
// reads only the issue's own pull request and names the later part that moves it; a row of any
// other class reads none of it and names a behaviour test that a test file of the daemon declares.
// The daemon's packages are parsed from the module root, as the test of the readers of RoleFor
// parses them; test files are left out of the reader list and read for the test names the list
// points at.
func TestEveryReaderOfAnIssuesPullRequestNamesWhichTasksItReads(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[pullRequestSite][]string{}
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
			site := pullRequestSite{file: filepath.ToSlash(relative), fn: "(package level)"}
			node := ast.Node(decl)
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				site.fn, node = functionName(fn), fn.Body
			}
			for _, read := range pullRequestReadsIn(node) {
				found[site] = append(found[site], read)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the daemon's packages: %v", err)
	}

	for _, site := range sortedPullRequestSites(pullRequestReaders) {
		pinned := pullRequestReaders[site]
		reads, ok := found[site]
		switch {
		case !ok:
			t.Errorf("%s's %s reads an issue's pull request in this test's table and not in the source: remove the entry, or name the function that reads it now", site.file, site.fn)
		case !slices.Equal(reads, pinned.reads):
			t.Errorf("%s's %s reads %v, want the %v this test's table pins: decide which task's pull request each read must read", site.file, site.fn, reads, pinned.reads)
		}
		issues := slices.ContainsFunc(pinned.reads, func(read string) bool { return slices.Contains(issuePullRequestReads, read) })
		switch {
		case pinned.class == theIssues && (pinned.part == "P2" || slices.ContainsFunc(pinned.reads, func(read string) bool { return !slices.Contains(issuePullRequestReads, read) })):
			t.Errorf("%s's %s is of the class %q and pins %v of part %s, want the issue's own reads alone and the later part that moves it", site.file, site.fn, pinned.class, pinned.reads, pinned.part)
		case pinned.class != theIssues && issues:
			t.Errorf("%s's %s is of the class %q and pins %v, which read the issue's own pull request: read the pull request its class names", site.file, site.fn, pinned.class, pinned.reads)
		case pinned.class != theIssues && !declared[pinned.test]:
			t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, pinned.test)
		}
	}
	for _, site := range sortedPullRequestSites(found) {
		if _, pinned := pullRequestReaders[site]; !pinned {
			t.Errorf("%s's %s reads %v and is in no entry of this test's table: decide which task's pull request it must read, and write the site, its class, the part and the test that holds it here",
				site.file, site.fn, found[site])
		}
	}
}

// pullRequestReadsIn is each read of pullRequestReads under node, in source order: a call of one
// through a selector (store.MergePullRequest(ctx, tx, key)), or one passed as a value
// (e.store.TaskPullRequestRows). PullRequest is a type of package record and a field of a
// merge-forward message too, so only its call with the three arguments of the read (ctx, tx and
// the issue) is one.
func pullRequestReadsIn(node ast.Node) []string {
	var reads []string
	called := map[*ast.SelectorExpr]bool{}
	ast.Inspect(node, func(node ast.Node) bool {
		switch read := node.(type) {
		case *ast.CallExpr:
			selector, ok := read.Fun.(*ast.SelectorExpr)
			if !ok || !slices.Contains(pullRequestReads, selector.Sel.Name) {
				return true
			}
			called[selector] = true
			if selector.Sel.Name != "PullRequest" || len(read.Args) == 3 {
				reads = append(reads, selector.Sel.Name)
			}
		case *ast.SelectorExpr:
			if !called[read] && read.Sel.Name != "PullRequest" && slices.Contains(pullRequestReads, read.Sel.Name) {
				reads = append(reads, read.Sel.Name)
			}
		}
		return true
	})
	return reads
}

// sortedPullRequestSites is every key of sites, by file and then by function, so a failure lists
// the sites in one order whatever order the map walk gives.
func sortedPullRequestSites[V any](sites map[pullRequestSite]V) []pullRequestSite {
	keys := make([]pullRequestSite, 0, len(sites))
	for site := range sites {
		keys = append(keys, site)
	}
	slices.SortFunc(keys, func(a, b pullRequestSite) int {
		if a.file != b.file {
			return strings.Compare(a.file, b.file)
		}
		return strings.Compare(a.fn, b.fn)
	})
	return keys
}
