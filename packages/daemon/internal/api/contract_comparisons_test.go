package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type contractComparisonRow struct {
	row      string
	compares []comparisonSite
	declares []declarationSite
}

type comparisonSite struct {
	file, function string
	forms          []string
}

func comparedIn(file, function string, forms ...string) comparisonSite {
	return comparisonSite{file: file, function: function, forms: forms}
}

type declarationSite struct{ file, name string }

var contractComparisonRows = []contractComparisonRow{
	{row: "The pod update op", declares: []declarationSite{
		{"internal/supervise/plugin.go", "PodUpdateContract"},
		{"internal/api/shaping.go", "stateNarrowings"},
	}},
	{row: "Memory and wakes-waiting bounds", declares: []declarationSite{
		{"internal/api/shaping.go", "memoryContract"},
		{"internal/api/shaping.go", "wakesWaitingContract"},
	}},
	{row: "The owner's plan", declares: []declarationSite{
		{"internal/api/plan.go", "OwnerPlanContract"},
	}},
	{row: "The pause and plan refusals", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < pauseContract"),
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(projectReleaseContract)"),
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < OwnerPlanContract"),
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(runningStepContract)"),
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(severalTasksContract)"),
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(stepRunWaitsContract)"),
	}},
	{row: "The registrations' replaced session", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(replacesContract)"),
	}},
	{row: "The controller registration's watched workflows", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(watchedWorkflowsContract)"),
	}},
	{row: "The controller registration's repository skills", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(repositoryRoleContract)"),
	}},
	{row: "A caller's recorded contract", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "recordedContractAtOrBelow", "n >= DaemonAPIVersion()"),
		comparedIn("internal/api/shaping.go", "restoreContract", "n < ServingFloor"),
		comparedIn("internal/api/shaping.go", "stripContract", "n < ServingFloor"),
		comparedIn("internal/api/shaping.go", "server.servedContracts", "lowest < ServingFloor"),
	}},
	{row: "Bands", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "stateFor", "strip < narrowing.contract"),
		comparedIn("internal/api/shaping.go", "shapeIssue", "strip < narrowing.contract"),
	}},
	{row: "Stand-ins", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "stateFor", "restore < fixAttemptsContract", "restore < *.contract"),
		comparedIn("internal/api/shaping.go", "shapeIssue", "restore < fixAttemptsContract", "restore < *.contract"),
	}},
	{row: "Value strips", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "fieldArrivals.heldBack", "restore < arrival"),
	}},
	{row: "The copy of the issue map", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "stateFor", "restore < DaemonAPIVersion()"),
		comparedIn("internal/api/shaping.go", "stateFor", "strip < DaemonAPIVersion()"),
	}},
	{row: "A pod's claims that state their contract", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "podContracts", "c.PluginContract >= shapedAnswersContract"),
		comparedIn("internal/api/shaping.go", "podContracts", "c.PluginContract < lowest"),
		comparedIn("internal/api/shaping.go", "podContracts", "c.PluginContract > highest"),
	}},
	{row: "A caller above the daemon's own contract", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "server.servedContracts", "highest > DaemonAPIVersion()"),
	}},
	{row: "A fresh session's stop read as a failure", compares: []comparisonSite{
		comparedIn("internal/api/freshsession.go", "server.readsTheStopAsAFailure", "at.restore < processReadContract"),
	}},
	{row: "A claim's start answered as before", compares: []comparisonSite{
		comparedIn("internal/api/freshsession.go", "server.answersAsBefore", "at.restore < entryNumber(claimStartContract)"),
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(claimStartContract)"),
	}},
	{row: "A stopped claim's identity", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "shapeAnswer", "strip < entryNumber(claimIdentitiesContract)"),
	}},
	{row: "The roll edge", compares: []comparisonSite{
		comparedIn("internal/supervise/machine.go", "Machine.markRollEdge", "m.deps.PluginContract <= 0"),
		comparedIn("internal/supervise/machine.go", "Machine.markRollEdge", "ev.PluginContract >= m.deps.PluginContract"),
	}},
	{row: "Settings and removed routes", declares: []declarationSite{
		{"internal/api/answers.go", "typedSettings"},
		{"internal/api/requests.go", "RemovedRoutes"},
	}},
	{row: "The added-key threshold", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "lowestPluginContract", "c.PluginContract < lowest"),
	}},
	{row: "No contract", compares: []comparisonSite{
		comparedIn("internal/api/shaping.go", "statedContract", "contract <= 0"),
		comparedIn("internal/api/shaping.go", "recordsContract", "c.PluginContract != 0"),
		comparedIn("internal/runtime/sandbox/probe.go", "Runtime.ProbeImage", "p.Contract < 1"),
		comparedIn("internal/daemon/bootgate.go", "VerifyBootGate", "asked.Contract <= 0"),
	}},
	{row: "The boot gate and the image probe", compares: []comparisonSite{
		comparedIn("internal/daemon/bootgate.go", "readDeclaredContract", "number == float64(contract)"),
		comparedIn("internal/runtime/sandbox/probe.go", "Runtime.judge", "confirmed != contract"),
	}, declares: []declarationSite{
		{"cmd/legion/probe_image.go", "newProbeImageCommand"},
	}},
	{row: "The claude-envoy root", declares: []declarationSite{
		{"internal/daemon/bootgate.go", "pluginGate.verifyClaude"},
	}},
	{row: "The kept pod's plugin install", declares: []declarationSite{
		{"internal/runtime/sandbox/plugins.go", "pluginCheckScript"},
	}},
	{row: "Stale claims", compares: []comparisonSite{
		comparedIn("internal/supervise/plugin.go", "StaleRefusesCalls", "c.PluginContract == daemonContract"),
		comparedIn("internal/supervise/plugin.go", "Machine.refreshPlugin", "m.claim.PluginContract == m.deps.PluginContract"),
		comparedIn("internal/supervise/plugin.go", "Machine.refreshOverturned", "m.claim.PluginContract == m.deps.PluginContract"),
		comparedIn("internal/supervise/plugin.go", "Machine.staleRegistration", "got == m.deps.PluginContract"),
		comparedIn("internal/supervise/plugin.go", "Machine.staleRegistration", "m.claim.PluginRelaunchFor == m.deps.PluginContract"),
		comparedIn("internal/daemon/daemon_reconciliation.go", "staleForTheLane", "c.PluginContract == api.DaemonAPIVersion()"),
		comparedIn("internal/daemon/specs.go", "specs.stalePluginInstall", "c.PluginContract == api.DaemonAPIVersion()"),
		comparedIn("internal/runtime/sandbox/sandbox.go", "Runtime.claimWorkspaceWork", "held.PluginContract == r.contracts.Daemon"),
	}},
	{row: "A current registration", compares: []comparisonSite{
		comparedIn("internal/supervise/table.go", "register", "r.PluginContract == m.deps.PluginContract"),
		comparedIn("internal/supervise/table.go", "reregister", "r.PluginContract == m.deps.PluginContract"),
	}},
	{row: "The controller", compares: []comparisonSite{
		comparedIn("internal/api/controller.go", "server.controllerSecret", "req.PluginContract != DaemonAPIVersion()"),
		comparedIn("internal/api/controller.go", "server.controllerSecret", "req.PluginContract != 0"),
		comparedIn("internal/api/controller.go", "server.registerController", "req.PluginContract != DaemonAPIVersion()"),
		comparedIn("internal/api/controller.go", "server.refuseIfStaleController", "stored.PluginContract == DaemonAPIVersion()"),
	}},
	{row: "A deployment role's registration", compares: []comparisonSite{
		comparedIn("internal/api/claims.go", "server.refusedDeploymentRole", "pluginContract >= first"),
	}},
}

// Every comparison of a contract number in the daemon's code has a row of the table
// (contractComparisonRows, the live record of what each comparison reads), so a comparison that
// changes what a contract number means is read against that table before it merges. The test
// walks every Go file of packages/daemon that is not a test (walkContractComparisons) and fails on
// each comparison no row names, by its file, line and function, and on each site of a row that
// names no comparison or declaration the code holds, so neither the table nor the code moves
// alone.
//
// It also refuses a comparison with an entry's id constant (build-contract: the untyped constant
// of a contract_<id>_<slug>.go file, whose value is the 14-digit id), which is a time and no
// contract number: the entry's number is entryNumber of that constant, L plus the entry's rank in
// the build's order.
func TestEveryContractComparisonHasARow(t *testing.T) {
	walk := walkContractComparisons(t, daemonModuleRoot(t))
	if len(walk.comparisons) == 0 {
		t.Fatal("the walk lists no comparison of a contract number, so it read nothing")
	}
	named := make([]bool, len(walk.comparisons))
	for _, row := range contractComparisonRows {
		if len(row.compares) == 0 && len(row.declares) == 0 {
			t.Errorf("row %q names no code: name its comparisons, or the declarations its code is", row.row)
		}
		for _, site := range row.compares {
			patterns := make([]*regexp.Regexp, len(site.forms))
			for i, form := range site.forms {
				patterns[i] = formPattern(form)
			}
			found := false
			for i, c := range walk.comparisons {
				if c.file == site.file && c.function == site.function && slices.ContainsFunc(patterns, func(p *regexp.Regexp) bool { return p.MatchString(c.expr) }) {
					named[i], found = true, true
				}
			}
			if !found {
				t.Errorf("row %q names %s in %s of %s, and the walk lists no such comparison there: correct the site to the code, or take it out of contractComparisonRows if the comparison is gone",
					row.row, strings.Join(site.forms, " or "), site.function, site.file)
			}
		}
		for _, site := range row.declares {
			if !walk.declared[site.file][site.name] {
				t.Errorf("row %q names %s in %s, which declares no such name: correct the row to the code", row.row, site.name, site.file)
			}
		}
	}
	for i, c := range walk.comparisons {
		if !named[i] {
			t.Errorf("%s:%d, in %s: %s compares a contract number, and no row of the table names it: name it in the row of contractComparisonRows (internal/api/contract_comparisons_test.go) whose code it is, or add a row there",
				c.file, c.line, c.function, c.expr)
		}
	}
	for _, c := range walk.entryIDs {
		t.Errorf("%s:%d, in %s: %s compares %s, an entry's id, which is the time the entry was made and no contract number: compare the entry's number, entryNumber(%s)",
			c.file, c.line, c.function, c.expr, c.id, c.id)
	}
}

type contractComparison struct {
	file     string
	line     int
	function string
	expr     string
}

type entryIDComparison struct {
	contractComparison
	id string
}

type contractWalk struct {
	comparisons []contractComparison
	entryIDs    []entryIDComparison
	declared    map[string]map[string]bool
}

var comparisonOperators = map[token.Token]bool{
	token.LSS: true, token.LEQ: true, token.GTR: true, token.GEQ: true, token.EQL: true, token.NEQ: true,
}

func walkContractComparisons(t *testing.T, root string) contractWalk {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if file != root && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = parsed
		return nil
	})
	if err != nil {
		t.Fatalf("read the Go files under %s: %v", root, err)
	}
	ids := entryIDConstants(files)
	if len(ids) == 0 {
		t.Fatal("the walk found no entry's id constant (an untyped 14-digit constant of an internal/api contract_<id>_<slug>.go file), so it would list no comparison with one whatever the code compares")
	}
	walk := contractWalk{declared: map[string]map[string]bool{}}
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		walk.declared[rel] = map[string]bool{}
		for _, decl := range files[rel].Decls {
			for _, scope := range declarationScopes(decl) {
				for _, name := range scope.names {
					walk.declared[rel][name] = true
				}
				function := strings.Join(scope.names, ", ")
				ast.Inspect(scope.node, func(n ast.Node) bool {
					compare, isBinary := n.(*ast.BinaryExpr)
					if !isBinary || !comparisonOperators[compare.Op] || isNil(compare.X) || isNil(compare.Y) {
						return true
					}
					at := contractComparison{file: rel, line: fset.Position(compare.OpPos).Line, function: function, expr: contractExpr(compare)}
					for _, operand := range []ast.Expr{compare.X, compare.Y} {
						if id := entryIDOperand(operand, ids); id != "" {
							walk.entryIDs = append(walk.entryIDs, entryIDComparison{contractComparison: at, id: id})
						}
					}
					if contractOperand(compare.X) || contractOperand(compare.Y) {
						walk.comparisons = append(walk.comparisons, at)
					}
					return true
				})
			}
		}
	}
	return walk
}

type declarationScope struct {
	node  ast.Node
	names []string
}

func declarationScopes(decl ast.Decl) []declarationScope {
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		name := decl.Name.Name
		if decl.Recv != nil && len(decl.Recv.List) == 1 {
			name = receiverName(decl.Recv.List[0].Type) + "." + name
		}
		return []declarationScope{{node: decl, names: []string{name}}}
	case *ast.GenDecl:
		var scopes []declarationScope
		for _, spec := range decl.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				scope := declarationScope{node: spec}
				for _, name := range spec.Names {
					scope.names = append(scope.names, name.Name)
				}
				scopes = append(scopes, scope)
			case *ast.TypeSpec:
				scopes = append(scopes, declarationScope{node: spec, names: []string{spec.Name.Name}})
			}
		}
		return scopes
	}
	return nil
}

func receiverName(receiver ast.Expr) string {
	for {
		switch e := receiver.(type) {
		case *ast.StarExpr:
			receiver = e.X
		case *ast.ParenExpr:
			receiver = e.X
		case *ast.IndexExpr:
			receiver = e.X
		case *ast.IndexListExpr:
			receiver = e.X
		case *ast.Ident:
			return e.Name
		default:
			return types.ExprString(receiver)
		}
	}
}

func isNil(e ast.Expr) bool {
	ident, isIdent := ast.Unparen(e).(*ast.Ident)
	return isIdent && ident.Name == "nil"
}

var apiVersionConstant = regexp.MustCompile(`\bDaemonAPIVersion\b(\(\))?`)

func contractExpr(compare *ast.BinaryExpr) string {
	return apiVersionConstant.ReplaceAllString(types.ExprString(compare), "DaemonAPIVersion()")
}

func contractOperand(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return contractOperand(e.X)
	case *ast.StarExpr:
		return contractOperand(e.X)
	case *ast.Ident:
		return contractName(e.Name)
	case *ast.SelectorExpr:
		return contractName(e.Sel.Name)
	case *ast.CallExpr:
		return contractOperand(e.Fun) || len(e.Args) == 1 && contractOperand(e.Args[0])
	}
	return false
}

func contractName(name string) bool {
	switch name {
	case "DaemonAPIVersion", "ServingFloor", "restore", "strip":
		return true
	}
	return strings.HasSuffix(name, "Contract") || strings.HasSuffix(name, "contract")
}

var (
	entryFileName  = regexp.MustCompile(`^contract_[0-9]{14}_[a-z0-9]+(-[a-z0-9]+)*\.go$`)
	entryIDLiteral = regexp.MustCompile(`^[0-9]{14}$`)
)

func entryIDConstants(files map[string]*ast.File) map[string]bool {
	ids := map[string]bool{}
	for rel, file := range files {
		if dir, name := path.Split(rel); dir != "internal/api/" || !entryFileName.MatchString(name) {
			continue
		}
		for _, decl := range file.Decls {
			gen, isGen := decl.(*ast.GenDecl)
			if !isGen || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value, isValue := spec.(*ast.ValueSpec)
				if !isValue || value.Type != nil {
					continue
				}
				for i, name := range value.Names {
					if i >= len(value.Values) {
						break
					}
					if literal, isLiteral := value.Values[i].(*ast.BasicLit); isLiteral && literal.Kind == token.INT && entryIDLiteral.MatchString(literal.Value) {
						ids[name.Name] = true
					}
				}
			}
		}
	}
	return ids
}

func entryIDOperand(e ast.Expr, ids map[string]bool) string {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return entryIDOperand(e.X, ids)
	case *ast.Ident:
		if ids[e.Name] {
			return e.Name
		}
	case *ast.CallExpr:
		if fun, isIdent := ast.Unparen(e.Fun).(*ast.Ident); len(e.Args) == 1 && (!isIdent || fun.Name != "entryNumber") {
			return entryIDOperand(e.Args[0], ids)
		}
	}
	return ""
}

func formPattern(form string) *regexp.Regexp {
	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(form), `\*`, `[A-Za-z0-9_.]*`) + "$")
}

func daemonModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the working directory")
		}
		dir = parent
	}
}
