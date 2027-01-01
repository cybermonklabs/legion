package going

import (
	_ "embed"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"
)

//go:embed going_agent_call.go
var goingAgentCallSource string

// Each kind that callWith takes is a decision that its call reads no file and starts no process: a
// new kind with no decision fails here, and so does a decision with no kind.
var goingCallKindReaches = map[string]string{
	"KindDecision":  "the decision model the server is configured with",
	"KindGrant":     "the store, and one prose call of the model the server is configured with",
	"KindRoute":     "a route of Dispatch's own router",
	"KindGitHub":    "one GET of the GitHub API, under a repository a project names",
	"KindWeb":       "one read of a web address, through the server's web reader",
	"KindWebSearch": "the web search provider the server is configured with",
	"KindBlock":     "the store",
	"KindLine":      "the store",
	"KindPlan":      "the store",
}

func TestEachCallKindTheAgentsSocketTakesIsDecidedToReadNoFileAndStartNoProcess(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "going_agent_call.go", goingAgentCallSource, 0)
	if err != nil {
		t.Fatalf("parse going_agent_call.go: %v", err)
	}
	var kinds []string
	refuses := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "callWith" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if taken, ok := node.(*ast.IfStmt); ok {
				if kind, ok := kindTakenBefore(taken); ok {
					kinds = append(kinds, kind)
				}
				return true
			}
			switched, ok := node.(*ast.SwitchStmt)
			if !ok || !isSelector(switched.Tag, "request", "Kind") {
				return true
			}
			for _, stmt := range switched.Body.List {
				clause := stmt.(*ast.CaseClause)
				if clause.List == nil {
					refuses = refusesWith(clause, "AgentBadRequest")
				}
				for _, expr := range clause.List {
					selector, ok := expr.(*ast.SelectorExpr)
					if !ok || !isSelector(selector, "agentwire", selector.Sel.Name) {
						t.Errorf("a case of the switch of agent calls is %T, want a kind of agentwire", expr)
						continue
					}
					kinds = append(kinds, selector.Sel.Name)
				}
			}
			return false
		})
	}
	if len(kinds) == 0 {
		t.Fatal("UNKNOWN: no kind that callWith takes on request.Kind was found in going_agent_call.go, so no kind was checked")
	}
	if !refuses {
		t.Error("the switch of agent calls has no default that refuses a kind it does not name")
	}
	for _, kind := range kinds {
		if _, decided := goingCallKindReaches[kind]; !decided {
			t.Errorf("the server takes agent calls of agentwire.%s, and no decision says that such a call reads no file and starts no process", kind)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(goingCallKindReaches)) {
		if !slices.Contains(kinds, kind) {
			t.Errorf("the decision for agentwire.%s names a kind that the switch of agent calls does not take", kind)
		}
	}
}

func kindTakenBefore(taken *ast.IfStmt) (string, bool) {
	condition, ok := taken.Cond.(*ast.BinaryExpr)
	if !ok || condition.Op != token.EQL || !isSelector(condition.X, "request", "Kind") || len(taken.Body.List) == 0 {
		return "", false
	}
	if _, returns := taken.Body.List[len(taken.Body.List)-1].(*ast.ReturnStmt); !returns {
		return "", false
	}
	selector, ok := condition.Y.(*ast.SelectorExpr)
	if !ok || !isSelector(selector, "agentwire", selector.Sel.Name) {
		return "", false
	}
	return selector.Sel.Name, true
}

func isSelector(expr ast.Expr, from, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == from
}

func refusesWith(clause *ast.CaseClause, code string) bool {
	found := false
	for _, stmt := range clause.Body {
		ast.Inspect(stmt, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && isSelector(selector, "apicode", code) {
				found = true
			}
			return !found
		})
	}
	return found
}
