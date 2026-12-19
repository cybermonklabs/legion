//go:build !race

// A static check beside the source guards, under the tag they carry: api_source_guards_test runs
// it by name, and the race build, which does not compile this file, does not.
package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// layerPredicates maps each wrapper routeLayers applies to the predicate judgeStep calls in its
// place, or, for a wrapper that judges nothing a step can be asked, to the reason it is a stop.
// The route's handler, inside every wrapper, is judgeStep's judge.
var layerPredicates = map[string]struct{ predicate, stop string }{
	"drainBeforeAnswer":            {stop: "it reads off the connection what an earlier answer left of the body; the body's bound is decodeV2Body's"},
	"varyOnDisplayTrees":           {stop: "it adds a Vary header and refuses nothing"},
	"refuseLimitedToken":           {predicate: "limitedTokenRefusal"},
	"asOfGate":                     {stop: "it reads the as_of query, which the going call never sends"},
	"gateRouteScopes":              {predicate: "routeScopeRefusal"},
	"readV2Query":                  {stop: "it decodes the query, which the going call never sends"},
	"refuseUnstorableParameters":   {stop: "the capability request's decoder refuses a U+0000 in any string it holds, so no step's path value holds one"},
	"resolveIDPrefixes":            {predicate: "resolveStepPrefixes"},
	"refuseChangedLogin":           {stop: "it reads the Dispatch-Login header, which the going call never sends"},
	"writeNeedsASignedInPerson":    {predicate: "signInRefusal"},
	"withinSessionScope":           {predicate: "sessionScopeRefusal"},
	"withinProjectScope":           {predicate: "projectScopeRefusal"},
	"withinGoingRun":               {stop: "a step is judged as the call made for no going run"},
	"readV2Body":                   {predicate: "decodeV2Body"},
	"gateCredentialCreationStates": {predicate: "credentialCreationStateRefusal"},
	"gateApproveOnlyStates":        {predicate: "approveOnlyStateRefusal"},
	"gateV2Authorities":            {predicate: "authorityRefusal"},
	"refuseUploadToAClosedIssue":   {predicate: "closedOwnerRefusal"},
	"gateApproveOnlyAskAnswer":     {predicate: "approveOnlyAskAnswerRefusal"},
	"keyedWrites":                  {stop: "it reads the Idempotency-Key, which the going call never sends"},
	"readV2Upload":                 {predicate: "decodeV2Body"},
	"nameWriteRecipients":          {stop: "it names the write's recipients in its answer and refuses nothing"},
	"varyOnAsks":                   {stop: "it adds a Vary header and refuses nothing"},
	"withinSeenDocument":           {predicate: "readStepTargets"},
}

// TestJudgeStepFollowsRouteLayers: judgeStep calls the predicate of each wrapper routeLayers
// applies, in the order a request meets the wrappers, and then the judge, read from the source of
// both. A wrapper or a predicate that layerPredicates holds no row for fails it, and so does a
// judgeStep that calls two predicates in the other order, as a planted copy shows.
func TestJudgeStepFollowsRouteLayers(t *testing.T) {
	t.Parallel()
	positions := token.NewFileSet()
	layers := functionIn(t, positions, "server.go", "routeLayers")
	judge := functionIn(t, positions, "capability_judge.go", "judgeStep")
	if faults := layerOrderFaults(layers, judge); len(faults) > 0 {
		t.Errorf("judgeStep does not follow routeLayers:\n\t%s", strings.Join(faults, "\n\t"))
	}

	planted, err := parser.ParseFile(positions, "planted.go", `package api

func (s *server) judgeStep() {
	_ = routeScopeRefusal()
	_ = limitedTokenRefusal()
	_ = shortcutRefusal()
}
`, 0)
	if err != nil {
		t.Fatalf("parse the planted judgeStep: %v", err)
	}
	faults := layerOrderFaults(layers, planted.Decls[0].(*ast.FuncDecl))
	if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, "shortcutRefusal") }) ||
		!slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, "calls the predicates") }) {
		t.Errorf("a planted judgeStep that swaps two predicates and calls one with no row gives the faults %q, want both named", faults)
	}
}

// functionIn is the declaration of the function or method name in this package's file.
func functionIn(t *testing.T, positions *token.FileSet, file, name string) *ast.FuncDecl {
	t.Helper()
	parsed, err := parser.ParseFile(positions, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, declared := range parsed.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && function.Name.Name == name {
			return function
		}
	}
	t.Fatalf("%s declares no %s", file, name)
	return nil
}

// layerOrderFaults names where judge, judgeStep's declaration, does not follow layers, routeLayers':
// a wrapper or a predicate that layerPredicates holds no row for, and predicates called in another
// order than the wrappers' a request meets.
func layerOrderFaults(layers, judge *ast.FuncDecl) []string {
	var faults, wrappers []string
	ast.Inspect(layers.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		if target, ok := assign.Lhs[0].(*ast.Ident); !ok || target.Name != "handler" {
			return true
		}
		if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
			wrappers = append(wrappers, calleeName(call))
		}
		return true
	})
	// Each assignment wraps the handler so far, so a request meets the last one first.
	slices.Reverse(wrappers)
	predicates := map[string]bool{"judge": true}
	var want []string
	for _, wrapper := range wrappers {
		row, held := layerPredicates[wrapper]
		switch {
		case !held:
			faults = append(faults, "routeLayers applies "+wrapper+", which layerPredicates holds no row for")
		case row.predicate != "":
			want = append(want, row.predicate)
			predicates[row.predicate] = true
		case row.stop == "":
			faults = append(faults, "layerPredicates holds "+wrapper+" as a stop with no reason")
		}
	}
	want = append(want, "judge")
	var got []string
	ast.Inspect(judge.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := calleeName(call)
		switch {
		case predicates[name]:
			got = append(got, name)
		case strings.HasSuffix(name, "Refusal"):
			faults = append(faults, "judgeStep calls "+name+", which layerPredicates holds no row for")
		}
		return true
	})
	if !slices.Equal(got, want) {
		faults = append(faults, "judgeStep calls the predicates "+strings.Join(got, ", ")+"; routeLayers' wrappers want "+strings.Join(want, ", "))
	}
	return faults
}

// calleeName is the name a call calls: a function's, or a method's or a field's after its
// selector.
func calleeName(call *ast.CallExpr) string {
	switch callee := call.Fun.(type) {
	case *ast.Ident:
		return callee.Name
	case *ast.SelectorExpr:
		return callee.Sel.Name
	}
	return ""
}
