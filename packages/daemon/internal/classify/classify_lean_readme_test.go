//go:build leanlink

package classify

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/leanwire"
)

const (
	classifyPath   = "github.com/sjawhar/legion/daemon/internal/classify"
	recordPath     = "github.com/sjawhar/legion/daemon/internal/record"
	commitIDPath   = "github.com/sjawhar/envoy/commitid"
	ciEvidencePath = "github.com/sjawhar/envoy/cievidence"
)

var foldRoots = []string{
	"AdvancePullRequestHead", "MovesBy", "NameMove", "ApplyPush", "ApplyPushDropping", "ApplyCheckSettlement", "Reopen",
	"JudgementChanged", "Settled", "HeadRuns", "ChecksConcludedOnHead", "CodeOnItsWay", "ApprovalStands", "ApprovalSetAside",
	"HeadPushKnown", "LateLifecycle", "LatestClock", "RepeatedClose", "ClassifySettlement", "CompareAttemptSets",
	"EffectiveOutcome", "SettlementFor", "ApplySettlement",
	"SynchronizeNeedsHeadRead",
}

// TestTheLeanREADMENamesEveryFunction holds lean/README.md to every function and method of this
// package's non-test files, exported or not, and to each of those files: each has a row, which
// names the Lean definitions that copy it, each of which a Lean file defines, or a gap and its
// reason. Every function of the fold's call tree - each function the fold's exported functions
// call, directly or through others, as the type checker resolves each call, record's among them -
// has a row that names its Lean copy, never a gap. It needs no Lean toolchain: it reads the Go and
// the Lean as text, and runs `go list -export` for the packages' dependencies' export data.
func TestTheLeanREADMENamesEveryFunction(t *testing.T) {
	fset := token.NewFileSet()
	parsed, files := parsePackage(t, fset, ".")
	var functions []string
	for _, fd := range funcDecls(parsed) {
		functions = append(functions, declName(fd))
	}
	if len(functions) == 0 {
		t.Fatal("parsed no function of this package; the parse read nothing rather than an empty package")
	}
	tree := foldCallTree(t, fset, parsed, foldRoots...)
	for _, fn := range []string{"redundantSettlement", "gapPath", "stampedRuns", "concludedBy", "verdictOf",
		"withJudgement", "record.CommitStatus.StampedWith", "record.AttemptRun.RanNothing",
		"record.PullRequest.ReviewForward", "commitid.Zero", "cievidence.Conclusion.RanNothing"} {
		if !slices.Contains(tree, fn) {
			t.Fatalf("the call tree missed %s, so it cannot judge the README", fn)
		}
	}
	leanwire.CheckCoverage(t, "lean/README.md", "lean", append(slices.Clone(functions), tree...), files)
	for _, fn := range tree {
		if row, ok := readmeRow(t, "lean/README.md", fn); ok && row == "gap" {
			t.Errorf("lean/README.md calls %s a gap, but the fold calls it: the copy must hold it", fn)
		}
	}
	checkRegisteredAxioms(t)
}

func checkRegisteredAxioms(t *testing.T) {
	t.Helper()
	source, err := os.ReadFile("lean/Axioms.lean")
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`(?m)^#print axioms (\S+)$`).FindAllStringSubmatch(string(source), -1)
	if len(names) == 0 {
		t.Fatal("read no axiom audit declarations in lean/Axioms.lean")
	}
	printed := make([]string, 0, len(names))
	for _, m := range names {
		printed = append(printed, m[1])
	}
	raw, err := os.ReadFile("../../../../tests/models/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Models []struct {
			ID         string
			Properties []struct{ Theorem string }
		}
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	var registered []string
	for _, model := range catalog.Models {
		if model.ID == "classify-fold" {
			for _, p := range model.Properties {
				if p.Theorem != "" {
					registered = append(registered, p.Theorem)
				}
			}
		}
	}
	slices.Sort(printed)
	slices.Sort(registered)
	if !slices.Equal(printed, registered) {
		t.Errorf("the classify-fold manifest must register exactly the audited theorems: audited %v, registered %v", printed, registered)
	}
}

var readmeRowCell = regexp.MustCompile(`\s*\|\s*`)

func readmeRow(t *testing.T, readme, fn string) (string, bool) {
	t.Helper()
	text, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(text), "\n") {
		cells := readmeRowCell.Split(strings.Trim(strings.TrimSpace(line), "|"), -1)
		if strings.HasPrefix(line, "|") && len(cells) >= 4 && strings.TrimSpace(cells[0]) == "`"+fn+"`" {
			return strings.TrimSpace(cells[2]), true
		}
	}
	return "", false
}

func parsePackage(t *testing.T, fset *token.FileSet, dir string) (files []*ast.File, names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		names = append(names, name)
	}
	return files, names
}

func funcDecls(files []*ast.File) []*ast.FuncDecl {
	var decls []*ast.FuncDecl
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				decls = append(decls, fd)
			}
		}
	}
	return decls
}

func declName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	recv := fd.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

func funcName(fn *types.Func) string {
	name := fn.Name()
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		recv := sig.Recv().Type()
		if p, ok := recv.(*types.Pointer); ok {
			recv = p.Elem()
		}
		if n, ok := recv.(*types.Named); ok {
			name = n.Obj().Name() + "." + name
		}
	}
	switch fn.Pkg().Path() {
	case recordPath, commitIDPath, ciEvidencePath:
		name = fn.Pkg().Name() + "." + name
	}
	return name
}

func exportImporter(t *testing.T, fset *token.FileSet) types.Importer {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export", classifyPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -export: %v\n%s", err, stderr.String())
	}
	exports := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p struct{ ImportPath, Export string }
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	})
}

func foldCallTree(t *testing.T, fset *token.FileSet, files []*ast.File, roots ...string) []string {
	t.Helper()
	deps := exportImporter(t, fset)
	recordFiles, _ := parsePackage(t, fset, "../record")
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := &types.Config{Importer: deps}
	if _, err := conf.Check(classifyPath, fset, files, info); err != nil {
		t.Fatalf("type-check %s: %v", classifyPath, err)
	}
	if _, err := conf.Check(recordPath, fset, recordFiles, info); err != nil {
		t.Fatalf("type-check %s: %v", recordPath, err)
	}
	decls := map[string]*ast.FuncDecl{}
	for _, fd := range funcDecls(files) {
		decls[declName(fd)] = fd
	}
	for _, fd := range funcDecls(recordFiles) {
		decls["record."+declName(fd)] = fd
	}
	seen := map[string]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		fd := decls[name]
		if fd == nil || fd.Body == nil {
			switch name {
			case "commitid.Zero", "cievidence.Conclusion.RanNothing":
				continue
			default:
				t.Fatalf("the fold calls %s, but the coverage walk cannot read its body", name)
			}
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var obj types.Object
			switch f := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				obj = info.Uses[f]
			case *ast.IndexExpr:
				if id, ok := f.X.(*ast.Ident); ok {
					obj = info.Uses[id]
				}
			case *ast.SelectorExpr:
				if sel := info.Selections[f]; sel != nil {
					obj = sel.Obj()
				} else {
					obj = info.Uses[f.Sel]
				}
			}
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil {
				return true
			}
			switch fn.Pkg().Path() {
			case classifyPath, recordPath, commitIDPath, ciEvidencePath:
				queue = append(queue, funcName(fn))
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(seen))
}
