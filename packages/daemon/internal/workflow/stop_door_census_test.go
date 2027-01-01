package workflow

import (
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var authorizedStopDoors = map[string]int{
	"apply: dispatchIssue":                                1, // the one handler of a Dispatch issue fact
	"apply: stopReached":                                  1, // the one handler of another project's stop
	"dispatchIssue: labelRemoved":                         1, // reached once per issue fact
	"dispatchIssue: verificationPark":                     1, // reached once per issue fact
	"dispatchIssue: managingParentPark":                   1, // reached once per issue fact; checks Dispatch's managing_parent role itself
	"dispatchIssue: leaveHolding(fact.Status)":            1, // holds where a person, the controller or a session made the park Dispatch accepted (R36), or the removed label of the same read already held the issue
	"labelRemoved: leaveHolding(labelRemovedLeave, true)": 1, // a person or the controller removed the label, or task custody marked its stop; checked first
	"labelRemoved: ApplyStop":                             1,
	"labelRemoved: parkedLabelStop":                       1, // the same removal on an issue a park took out of the workflow; checked first
	"leaveHolding: stopLeaving(status)":                   1, // the holding leave of an authorized writer
	"stopLeaving: ApplyStop":                              1, // apply the stop before leaving its issue
	"verificationPark: ApplyStop":                         1, // the controller's park keeps the issue's phase
	"managingParentPark: ApplyStop":                       1, // R35's park holds what is beneath the child (R36), sparing the child
	"parkedLabelStop: ApplyStop":                          1, // a removed label of a parked issue reaches the work beneath it (R36)
	"ApplyStop: applyStop":                                1, // the public door's own body; ApplyStop's callers are its doors above
	"applyStop: MarkStoppedBy":                            1, // the one workflow write of a stop source

	"stopReached: stopLeaving(receivedLeave(fact.Cause))": 1, // a stop another project supplied, fenced per source sequence
	"stopReached: ApplyStop":                              1, // an issue at done here that Dispatch shows open is marked, not left again
}

func TestTheStopDoorsAreTheAuthorizedOnes(t *testing.T) {
	t.Parallel()
	sites := stopDoorsIn(t, nil)
	if len(sites) == 0 {
		t.Fatal("the census read no stop door in this package's production source: it can see nothing, so it passes nothing")
	}
	unclassified, stale := classifyStopDoors(sites)
	for _, site := range unclassified {
		t.Errorf("unreviewed door that can impose a stop or take the holding leave: %q", site)
	}
	for _, site := range stale {
		t.Errorf("reviewed stop door no longer in the source: %q", site)
	}
	t.Logf("stop doors read: %d, authorized: %d", len(sites), len(sites)-len(unclassified))

	t.Run("control: a second, unconditional holding leave in dispatchIssue is named", func(t *testing.T) {
		t.Parallel()
		const file = "engine_dispatch.go"
		actual, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		const before = "if left, err := e.labelRemoved"
		const bypass = `if bypass {
		return intake.Result{}, e.leaveHolding(ctx, tx, *issue, fact.Status, movedBy(fact), true)
	}
	`
		if !strings.Contains(string(actual), before) {
			t.Fatalf("cannot plant an unchecked holding leave in %s: missing %q", file, before)
		}
		planted := stopDoorsIn(t, map[string]string{file: strings.Replace(string(actual), before, bypass+before, 1)})
		unclassified, stale := classifyStopDoors(planted)
		if want := []string{"dispatchIssue: leaveHolding(fact.Status, true)"}; !slices.Equal(unclassified, want) || len(stale) != 0 {
			t.Fatalf("the planted bypass left unreviewed %q and missing %q, want unreviewed %q and nothing missing", unclassified, stale, want)
		}
	})
	t.Run("control: a second copy of the authorized holding leave in dispatchIssue is named", func(t *testing.T) {
		t.Parallel()
		const file = "engine_dispatch.go"
		actual, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		const before = "if left, err := e.labelRemoved"
		const copied = `if copied {
		return intake.Result{}, e.leaveHolding(ctx, tx, *issue, fact.Status, movedBy(fact), controllerStatusWrite(fact))
	}
	`
		planted := stopDoorsIn(t, map[string]string{file: strings.Replace(string(actual), before, copied+before, 1)})
		unclassified, _ := classifyStopDoors(planted)
		if want := []string{"dispatchIssue: leaveHolding(fact.Status)"}; !slices.Equal(unclassified, want) {
			t.Fatalf("the planted copy left unreviewed %q, want %q", unclassified, want)
		}
	})
	t.Run("control: a stop applied from a new function is named", func(t *testing.T) {
		t.Parallel()
		planted := stopDoorsIn(t, map[string]string{"planted.go": `package workflow
func (e *Engine) plantedStop(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if _, err := e.store.MarkStopped(ctx, tx, []string{issue.Key}, issue.Key); err != nil {
		return err
	}
	return e.ApplyStop(ctx, tx, issue, record.StopInput{Issue: issue.Key, By: issue.Key})
}`})
		unclassified, _ := classifyStopDoors(planted)
		if want := []string{"plantedStop: ApplyStop", "plantedStop: MarkStopped"}; !slices.Equal(unclassified, want) {
			t.Fatalf("the planted stop left unreviewed %q, want %q", unclassified, want)
		}
	})
	t.Run("control: the private stop mutator called from a new function is named", func(t *testing.T) {
		t.Parallel()
		planted := stopDoorsIn(t, map[string]string{"planted.go": `package workflow
func (e *Engine) plantedPrivateStop(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, _, err := e.applyStop(ctx, tx, issue, record.StopInput{Issue: issue.Key, By: issue.Key})
	return err
}`})
		unclassified, stale := classifyStopDoors(planted)
		if want := []string{"plantedPrivateStop: applyStop"}; !slices.Equal(unclassified, want) || len(stale) != 0 {
			t.Fatalf("the planted call of applyStop left unreviewed %q and missing %q, want unreviewed %q and nothing missing", unclassified, stale, want)
		}
	})
}

func classifyStopDoors(sites []string) (unclassified, stale []string) {
	unused := maps.Clone(authorizedStopDoors)
	for _, site := range sites {
		if unused[site] == 0 {
			unclassified = append(unclassified, site)
			continue
		}
		unused[site]--
	}
	for _, site := range slices.Sorted(maps.Keys(unused)) {
		for range unused[site] {
			stale = append(stale, site)
		}
	}
	return unclassified, stale
}

// stopDoorsIn reads every production Go file of this package, with planted replacing or adding
// named files, and returns each stop door it calls as "function: door".
func stopDoorsIn(t *testing.T, planted map[string]string) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") {
			sources[file] = ""
		}
	}
	if len(sources) == 0 {
		t.Fatal("no production Go files found in the workflow package")
	}
	maps.Copy(sources, planted)
	fset := gotoken.NewFileSet()
	var sites []string
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		var src any
		if sources[name] != "" {
			src = sources[name]
		}
		parsed, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if door := stopDoorOf(node); door != "" {
					sites = append(sites, fn.Name.Name+": "+door)
				}
				return true
			})
		}
	}
	slices.Sort(sites)
	return sites
}

func stopDoorOf(node ast.Node) string {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	arg := func(at int) string {
		if at < len(call.Args) {
			return types.ExprString(call.Args[at])
		}
		return "?"
	}
	onEngine := false
	if x, ok := sel.X.(*ast.Ident); ok && x.Name == "e" {
		onEngine = true
	}
	switch sel.Sel.Name {
	case "MarkStopped", "MarkStoppedBy":
		return sel.Sel.Name
	case "dispatchIssue", "stopReached", "labelRemoved", "verificationPark", "managingParentPark", "parkedLabelStop", "ApplyStop", "applyStop":
		if onEngine {
			return sel.Sel.Name
		}
	case "stopLeaving":
		if onEngine {
			return fmt.Sprintf("stopLeaving(%s)", arg(3))
		}
	case "leaveHolding":
		if !onEngine {
			return ""
		}
		if arg(5) == "true" {
			return fmt.Sprintf("leaveHolding(%s, true)", arg(3))
		}
		return fmt.Sprintf("leaveHolding(%s)", arg(3))
	}
	return ""
}
