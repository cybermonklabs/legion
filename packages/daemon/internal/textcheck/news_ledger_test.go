package textcheck

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/packages"
)

// newsLedgerUses is each reader and writer of the record of what each agent took of the approved
// design (design_news_told, spec v8 R12 of dispatch://INFRA-4113, dispatch://INFRA-5760), by the
// package that declares it: the store's writes and its one read, the one rule of what each agent is
// owed, the holder of an agent's step, what a start carries to a claim, what a send tells, and the
// fold of a confirmed delivery's credit.
var newsLedgerUses = map[string][]string{
	modulePath + "/internal/record": {"BaselineTold", "RaiseTold", "FillTold", "SettleOpening", "CloseOpenings", "TreeTold", "OwedNews"},
	modulePath + "/internal/daemon": {"phaseHolder", "owedToClaim", "readNewsAtSend"},
	modulePath + "/internal/store":  {"foldDesignNews"},
}

// newsLedgerReaders is every non-test function of the daemon that calls one of newsLedgerUses, with
// how many times it does and the behaviour tests that hold which agent's record it reads or writes.
// Each agent owns its own record, so each such call names its agent; a call this list does not
// hold fails the test, so a new one is decided, and named with the test that holds it, rather than
// reading or crediting another agent's record by chance.
var newsLedgerReaders = map[roleForSite]roleForReader{
	{file: "internal/admit/admit.go", fn: "Admission.readmit"}: {calls: 1, tests: []string{
		"TestTheDesignNewsMigrationGivesEachHolderRowItsPhaseHoldersAgent"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.designChanges"}: {calls: 2, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.settleNews"}: {calls: 3, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.newsForStart"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.owedToClaim"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestOwedNewsOwesEachAgentWhatItHasNotTaken",
		"TestAnAcceptingMembersNewsIsCreditedToItsAcceptingAgentAlone", "TestAnAgentThatMovesToAnotherTaskBeforeItsNewsIsToldItThere"}},
	{file: "internal/daemon/design_news.go", fn: "outbox.mergerNewsUnrecorded"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken"}},
	{file: "internal/daemon/design_news.go", fn: "workflowRuntime.queueOwedDesignNews"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken"}},
	{file: "internal/daemon/design_news_holders.go", fn: "newsClaims.holderOf"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestAnAcceptingMembersNewsIsCreditedToItsAcceptingAgentAlone"}},
	{file: "internal/daemon/design_news_send.go", fn: "renderNews"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestARetriedAgentCarriesItsNews"}},
	{file: "internal/daemon/design_news_send.go", fn: "readNewsTree"}: {calls: 1, tests: []string{
		"TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews", "TestARetriedAgentCarriesItsNews"}},
	{file: "internal/daemon/design_news_send.go", fn: "readTreeMembers"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken"}},
	{file: "internal/record/design_news_store.go", fn: "TreeNewsFacts"}: {calls: 1, tests: []string{
		"TestAConfirmationRaisesOnlyTheRecordOfItsOwnAgent", "TestTwoTaskAgentsOfOneIssueEachGetTheApprovedDesignNews"}},
	{file: "internal/store/design_news_told.go", fn: "settleDesignNews"}: {calls: 1, tests: []string{
		"TestAConfirmationRaisesOnlyTheRecordOfItsOwnAgent", "TestTheDesignNewsMigrationGivesEachHolderRowItsPhaseHoldersAgent"}},
	{file: "internal/workflow/engine.go", fn: "Engine.queueMovedNews"}: {calls: 1, tests: []string{
		"TestOwedNewsOwesEachAgentWhatItHasNotTaken"}},
	{file: "internal/workflow/gate.go", fn: "Engine.tellGateMoved"}: {calls: 3, tests: []string{
		"TestEachOpenStepSettlesTheOpeningOfItsOwnAgent", "TestOwedNewsOwesEachAgentWhatItHasNotTaken"}},
	{file: "internal/workflow/gate.go", fn: "Engine.settleChildArchitectOpenings"}: {calls: 1, tests: []string{
		"TestEachOpenStepSettlesTheOpeningOfItsOwnAgent", "TestAnAcceptingMembersNewsIsCreditedToItsAcceptingAgentAlone"}},
	{file: "internal/workflow/gate.go", fn: "Engine.putGateTold"}: {calls: 1, tests: []string{
		"TestTheDesignNewsMigrationGivesEachHolderRowItsPhaseHoldersAgent"}},
	{file: "internal/workflow/steps.go", fn: "Engine.baselineTold"}: {calls: 1, tests: []string{
		"TestAFreshAgentStartsFromTheAgentBeforeItOnItsTask", "TestAnAgentThatComesBackToItsTaskIsToldWhatItNeverTook"}},
}

// The reader and writer list of the news record is complete. The daemon's non-test packages are
// loaded with their types from the module root, so a call is told by the function it calls (the
// package that declares it and its name, a method of record.Store and of record.Postgres alike)
// and not by its name alone. The test files are parsed for the test names the list points at.
func TestEveryReaderAndWriterOfTheNewsLedgerNamesItsAgent(t *testing.T) {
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
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				site := roleForSite{file: filepath.ToSlash(relative), fn: functionName(fn)}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if usesNewsLedger(pkg.TypesInfo, node) {
						found[site]++
					}
					return true
				})
			}
		}
	}
	declared := declaredTests(t, root)

	for _, site := range sortedSites(newsLedgerReaders) {
		pinned := newsLedgerReaders[site]
		calls, reads := found[site]
		switch {
		case !reads:
			t.Errorf("%s's %s reads or writes the news record in this test's table and not in the source: remove the entry, or name the function that does now", site.file, site.fn)
		case calls != pinned.calls:
			t.Errorf("%s's %s reads or writes the news record %d times, want the %d this test's table pins: decide whose record each new call names", site.file, site.fn, calls, pinned.calls)
		}
		if len(pinned.tests) == 0 {
			t.Errorf("%s's %s names no behaviour test: name the test that holds whose record it reads or writes", site.file, site.fn)
		}
		for _, test := range pinned.tests {
			if !declared[test] {
				t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, test)
			}
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := newsLedgerReaders[site]; !pinned {
			t.Errorf("%s's %s reads or writes the news record %d times and is in no entry of this test's table: decide which agent's record it reads or writes, and write the site and the test that holds it here",
				site.file, site.fn, found[site])
		}
	}
}

// usesNewsLedger is whether node is a use of one of newsLedgerUses: an identifier the type checker
// resolves to that function or method of that package, a call of it or a method value alike.
func usesNewsLedger(info *types.Info, node ast.Node) bool {
	ident, ok := node.(*ast.Ident)
	if !ok {
		return false
	}
	used, ok := info.Uses[ident].(*types.Func)
	if !ok || used.Pkg() == nil {
		return false
	}
	for _, name := range newsLedgerUses[used.Pkg().Path()] {
		if used.Name() == name {
			return true
		}
	}
	return false
}
