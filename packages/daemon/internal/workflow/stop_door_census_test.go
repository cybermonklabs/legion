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

// authorizedStopDoors is an inventory: each call in this package's production source that can
// impose a stop or take the holding leave, named by the function that makes it, with how many such
// calls were reviewed. A holding leave whose holds argument is the literal true is named with it.
// The private mutator applyStop, which ApplyStop wraps, is a door of its own: a call of it imposes
// the stop without the public door.
// The census fails on a door it does not list, so a new door cannot land without review. It reads
// call sites only and proves no authority decision: a listed door that stops for any writer passes.
//
// The authority of each door is shown by behaviour tests, each driving a refused writer's real fact
// through intake.ApplyFact and the engine beside the authorized writer's control on the same rig
// (stop_door_authority_test.go): labelRemoved by
// TestOnlyAPersonOrTheControllerStopsByRemovingTheLegionLabel; the status leave of dispatchIssue by
// TestOnlyAPersonOrTheControllerHoldsWhatIsBeneathAMoveOutOfTheWorkflow; managingParentPark by
// TestOnlyTheParkDispatchNamesForTheManagingParentHoldsWhatIsBeneathTheChild; verificationPark by
// TestOnlyTheControllersParkOfAVerifyingIssueKeepsItInVerificationStopped; and stopReached by
// TestAStopOfAnotherProjectWithNoOrAnOlderSourceSequenceChangesNothing, whose refused arms stop at
// stopReached's sequence gate, before its stopLeaving and ApplyStop doors. stopBeneathUnrecorded's
// MarkStopped is shown by TestAStopFromAnotherProjectWalksBeneathARecipientItDoesNotStop
// (stop_reached_replay_test.go), which refuses its replay and its stop with no source sequence.
//
// This is the stop part of E6's (f4630431) workflow/close_judge_doors_test.go:272-279 and its
// planted control at :355-377. The rest of that census classified the writes of done for the
// final close, which is held with the close decision and not ported.
var authorizedStopDoors = map[string]int{
	"apply: dispatchIssue":                                1, // the one handler of a Dispatch issue fact
	"apply: stopReached":                                  1, // the one handler of another project's stop
	"dispatchIssue: labelRemoved":                         1, // reached once per issue fact
	"dispatchIssue: verificationPark":                     1, // reached once per issue fact
	"dispatchIssue: managingParentPark":                   1, // reached once per issue fact; checks Dispatch's managing_parent role itself
	"dispatchIssue: leaveHolding(fact.Status)":            1, // holds only where the status writer has the stop's authority
	"labelRemoved: leaveHolding(labelRemovedLeave, true)": 1, // a person or the controller removed the label; checked first
	"leaveHolding: stopLeaving(status)":                   1, // the holding leave of an authorized writer
	"stopLeaving: ApplyStop":                              1, // apply the stop before leaving its issue
	"verificationPark: ApplyStop":                         1, // the controller's park keeps the issue's phase
	"managingParentPark: ApplyStop":                       1, // R35's park holds what is beneath the child (R36), sparing the child
	"ApplyStop: applyStop":                                1, // the public door's own body; ApplyStop's callers are its doors above
	"applyStop: MarkStopped":                              1, // the one workflow write of a stop source

	"stopReached: stopLeaving(receivedLeave(fact.Cause))": 1, // a stop another project supplied, fenced per source sequence
	"stopReached: ApplyStop":                              1, // an issue at done here that Dispatch shows open is marked, not left again
	"stopReached: applyStop":                              1, // an issue a stop already holds keeps that stop; this stop reaches what runs beneath it
	"stopBeneathUnrecorded: MarkStopped":                  1, // a stop naming an issue this project does not record marks the trees beneath it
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
	case "MarkStopped":
		return sel.Sel.Name
	case "dispatchIssue", "stopReached", "labelRemoved", "verificationPark", "managingParentPark", "ApplyStop", "applyStop":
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
