package record

//ci:reads packages/daemon/internal/**/*.go !**/*_test.go TestEveryProducerOfAControllerNoticeNamesAClassedKind walks .. and parses every file but the test files

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// wantControllerNoticeClasses records the classes: the controller gets wakes and escalations.
// The people who run the deployment get alerts.
var wantControllerNoticeClasses = map[NoticeKind]NoticeClass{
	TriageNotice:              ClassWake,
	SlotFreeNotice:            ClassWake,
	TodoNotice:                ClassWake,
	TickNotice:                ClassWake,
	ParkedDecisionNotice:      ClassWake,
	ProjectPausedNotice:       ClassWake,
	ProjectResumedNotice:      ClassWake,
	TreeStalledNotice:         ClassWake,
	ArchitectStalledNotice:    ClassWake,
	IntakeGaveUpNotice:        ClassWake,
	"worker-died":             ClassWake,
	WorkspaceKeptNotice:       ClassWake,
	WorkspaceTakenNotice:      ClassWake,
	"held":                    ClassEscalation,
	ArchitectEscalationNotice: ClassEscalation,
	UpdateStalledNotice:       ClassWake,
	MemoryGuardKillNotice:     ClassWake,
	ProviderErrorsNotice:      ClassWake,
	ClaimWriteRefusedNotice:   ClassAlert,
	"session-store-fault":     ClassAlert,
	"worker-stalled":          ClassAlert,
}

// The daemon's table classes each kind as R12 does, and classes no kind it does not name: a kind
// added to the table without a row here, or a row here the table lacks, is named.
func TestEachControllerNoticeKindHasItsClass(t *testing.T) {
	t.Parallel()
	for kind, want := range wantControllerNoticeClasses {
		if got, classed := ControllerNoticeClass(kind); !classed || got != want {
			t.Errorf("ControllerNoticeClass(%s) = %q, %t; want %q", kind, got, classed, want)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(controllerNoticeClasses)) {
		if _, named := wantControllerNoticeClasses[kind]; !named {
			t.Errorf("the table classes %s as %s, and this test names no class for it", kind, controllerNoticeClasses[kind])
		}
	}
}

// A controller notice of a kind the table classes nowhere is refused when its row is built, and
// so when a row is decoded: an architect's kind that reaches no controller, such as a phase
// worker's end or a filling volume, is no controller notice. The control is the validation
// before the table, which took every architect kind as a controller notice.
func TestAControllerNoticeOfAKindNoRowClassesIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []NoticeKind{"phase-finished", "worker-silent", VolumeNearFullNotice, "pr-merged"} {
		_, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: kind, Role: "planner"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "unknown controller notice kind") || !strings.Contains(err.Error(), "class") {
			t.Errorf("NewOutboxRow(ControllerNotice{Kind: %s}) = %v, want a refusal naming the kind's missing class", kind, err)
		}
	}
}

// controllerNoticeConversions is every place outside the tests that turns a notice held in a
// variable into a ControllerNotice, by file under internal/ and the function it stands in, with
// the kinds that variable can hold, each read from the function and its doc comment. A literal
// ControllerNotice, or a conversion of a literal Notice, names its kind itself and needs no row.
var controllerNoticeConversions = map[string][]NoticeKind{
	// A notice of an issue pod's disk whose architect will not hold its role again.
	"daemon/parked_decision.go tellControllerOfKeptPod": {WorkspaceKeptNotice, WorkspaceTakenNotice},
	// The tree root architect's stall whose end failed its claim over an unconfirmed stop.
	"daemon/stallbackstop.go enqueueStallNotice": {"worker-stalled"},
	// A run of provider errors.
	"daemon/workflow.go providerErrorRunReached": {ProviderErrorsNotice},
	// The escalation of a hold, the tree root architect's failed claim, a refused claim write.
	"workflow/effects.go noticeWithController": {"held", "worker-died", ClaimWriteRefusedNotice},
	// A refused claim write of the tree root's own architect, told to the controller alone.
	"workflow/engine.go claimWriteRefused": {ClaimWriteRefusedNotice},
}

// noticeKindConstants is each NoticeKind constant a producer names its kind by, by name.
var noticeKindConstants = map[string]NoticeKind{
	"TriageNotice": TriageNotice, "SlotFreeNotice": SlotFreeNotice, "TodoNotice": TodoNotice, "TickNotice": TickNotice,
	"ParkedDecisionNotice": ParkedDecisionNotice, "UpdateStalledNotice": UpdateStalledNotice,
	"ProviderErrorsNotice": ProviderErrorsNotice, "TreeStalledNotice": TreeStalledNotice,
	"ArchitectStalledNotice": ArchitectStalledNotice, "MemoryGuardKillNotice": MemoryGuardKillNotice,
	"ProjectPausedNotice": ProjectPausedNotice, "ProjectResumedNotice": ProjectResumedNotice,
	"IntakeGaveUpNotice": IntakeGaveUpNotice, "ClaimWriteRefusedNotice": ClaimWriteRefusedNotice,
	"WorkspaceKeptNotice": WorkspaceKeptNotice, "WorkspaceTakenNotice": WorkspaceTakenNotice,
	"ArchitectEscalationNotice": ArchitectEscalationNotice,
}

// Every producer of a controller notice outside the tests names a classed kind, so no row of an
// unclassed kind is written and refused at run time. The source under internal/ is read: a
// literal ControllerNotice, or a conversion of a literal Notice, is held to the class of the kind
// it names; a conversion of a notice held in a variable is held to its row of
// controllerNoticeConversions, so a new such site fails here until it is read and listed. The
// control: a site the list does not name is reported, and the list's own sites are each found.
func TestEveryProducerOfAControllerNoticeNamesAClassedKind(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..")
	found := map[string]bool{}
	literals := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		relative = filepath.ToSlash(relative)
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CompositeLit:
					if isControllerNoticeType(node.Type) && len(node.Elts) > 0 {
						literals++
						checkProducedKind(t, relative, function.Name.Name, node)
					}
				case *ast.CallExpr:
					if !isControllerNoticeType(node.Fun) || len(node.Args) != 1 {
						return true
					}
					if literal, ok := node.Args[0].(*ast.CompositeLit); ok {
						literals++
						checkProducedKind(t, relative, function.Name.Name, literal)
						return true
					}
					site := relative + " " + function.Name.Name
					found[site] = true
					kinds, listed := controllerNoticeConversions[site]
					if !listed {
						t.Errorf("%s converts a notice held in a variable into a ControllerNotice, and controllerNoticeConversions names no kinds for it: read which kinds it can carry and list them", site)
					}
					for _, kind := range kinds {
						if _, classed := ControllerNoticeClass(kind); !classed {
							t.Errorf("%s can carry %s, which the table classes nowhere", site, kind)
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the source under %s: %v", root, err)
	}
	for _, site := range slices.Sorted(maps.Keys(controllerNoticeConversions)) {
		if !found[site] {
			t.Errorf("controllerNoticeConversions names %s, which converts no notice into a ControllerNotice any more: take its row out", site)
		}
	}
	if literals == 0 {
		t.Fatalf("read no literal ControllerNotice under %s: the scan read nothing, so it proves nothing", root)
	}
}

// isControllerNoticeType is whether expr names the type ControllerNotice, in this package or as
// record.ControllerNotice.
func isControllerNoticeType(expr ast.Expr) bool {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name == "ControllerNotice"
	case *ast.SelectorExpr:
		pkg, ok := expr.X.(*ast.Ident)
		return ok && pkg.Name == "record" && expr.Sel.Name == "ControllerNotice"
	}
	return false
}

// checkProducedKind holds a literal notice's Kind to a classed kind.
func checkProducedKind(t *testing.T, file, function string, literal *ast.CompositeLit) {
	t.Helper()
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := pair.Key.(*ast.Ident); !ok || key.Name != "Kind" {
			continue
		}
		kind, read := literalKind(pair.Value)
		if !read {
			t.Errorf("%s %s builds a controller notice whose kind this test cannot read: name it by a NoticeKind constant or a string", file, function)
			return
		}
		if _, classed := ControllerNoticeClass(kind); !classed {
			t.Errorf("%s %s builds a controller notice of kind %s, which the table classes nowhere", file, function, kind)
		}
		return
	}
	t.Errorf("%s %s builds a controller notice with no kind", file, function)
}

// literalKind is the kind expr names: a NoticeKind constant of noticeKindConstants, bare or as
// record.<name>, or a string literal.
func literalKind(expr ast.Expr) (NoticeKind, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		value, err := strconv.Unquote(expr.Value)
		return NoticeKind(value), err == nil
	case *ast.Ident:
		kind, ok := noticeKindConstants[expr.Name]
		return kind, ok
	case *ast.SelectorExpr:
		kind, ok := noticeKindConstants[expr.Sel.Name]
		return kind, ok
	}
	return "", false
}
