package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
)

const (
	// durableModule is this module's import path, and durableModuleRoot its directory from this
	// package's: a constant another package of the module declares is read from that package's
	// source, which dispatch_test's data holds (the go_files of cievidence, consumernames and
	// internal/bus, and the tree of internal/dispatch).
	durableModule     = "github.com/sjawhar/envoy/"
	durableModuleRoot = "../.."
	// natsGoPath is nats.go's import path, whose Durable and Bind options name a durable.
	natsGoPath = "github.com/nats-io/nats.go"
	// plantedDir is the package directory the control's planted source is read as: no directory
	// of the module has that name.
	plantedDir = "<planted>"
	// runnerDurable is independently granted and never deleted by Dispatch.
	runnerDurable = "merge-bot-runner-events"
)

// The control binds the old CI revisions name through an imported constant, binds the merge bot's
// fixed name from the wrong owner, and creates an unknown name by literal.
const plantedDurableSource = `package planted

import (
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

func bind(js natsgo.JetStreamContext) error {
	_, err := js.PullSubscribe("ci.revisions", cievidence.DispatchDurable, natsgo.Bind("ENVOY_CI_REVISIONS", cievidence.DispatchDurable))
	return err
}

func bindRunner(js natsgo.JetStreamContext) error {
	_, err := js.PullSubscribe("runner.events", "merge-bot-runner-events", natsgo.Bind("ENVOY_NOTIFICATIONS", "merge-bot-runner-events"))
	return err
}

func create(js natsgo.JetStreamContext) error {
	_, err := js.AddConsumer("ENVOY_NOTIFICATIONS", &natsgo.ConsumerConfig{Durable: "planted-durable"})
	return err
}
`

// A durableSite is one place Dispatch's source names, by a constant, a JetStream durable its code
// makes or binds.
type durableSite struct {
	name string
	pos  token.Position
}

func (s durableSite) String() string { return fmt.Sprintf("%s at %s", s.name, s.pos) }

// TestEveryDurableDispatchMakesOrBindsIsOfTheDispatchFamily reads the source of Dispatch's code,
// this command and every package under internal/dispatch but test helpers and other commands, and
// fails on each durable that code makes or binds by a constant name outside the Dispatch family
// unless it is the merge bot runner durable in its owner. It reports the durable and the site. A
// make is a ConsumerConfig literal's Durable or Name; a bind is nats.go's Durable or Bind option,
// PullSubscribe, ConsumerInfo or jetstream's Consumer. So a reader that only binds a durable
// another program made is read as well as a creator. A name the code computes, such as a fresh
// generation or the name a held durable took from its config, is no constant: it comes from one of
// the sites the test reads. The control runs first and exercises both bind and create detection.
func TestEveryDurableDispatchMakesOrBindsIsOfTheDispatchFamily(t *testing.T) {
	t.Parallel()
	t.Run("control: a planted bind and create outside the family are named", func(t *testing.T) {
		outside := outsideDispatchFamily(dispatchDurables(t, plantedDurableSource))
		for _, want := range []string{"dispatch-ci-revisions", "merge-bot-runner-events", "planted-durable"} {
			if !slices.ContainsFunc(outside, func(site durableSite) bool { return site.name == want && site.pos.Filename == "planted.go" }) {
				t.Errorf("the planted durable %q is not among the durables found outside the family: %v", want, outside)
			}
		}
	})
	t.Run("only the exact runner durable in its owner is exempt", func(t *testing.T) {
		pos := token.Position{Filename: "../../internal/dispatch/mergebot/consumer.go", Line: 1}
		exempt := durableSite{name: "merge-bot-runner-events", pos: pos}
		outside := durableSite{name: "merge-bot-runner-events-new", pos: pos}
		if got := outsideDispatchFamily([]durableSite{exempt, outside}); !slices.Equal(got, []durableSite{outside}) {
			t.Errorf("out-of-family sites = %v, want only %v", got, outside)
		}
	})
	sites := dispatchDurables(t, "")
	if len(sites) == 0 {
		t.Fatal("no durable made or bound by a constant name was found in Dispatch's source, so the read found none of its code")
	}
	for _, want := range []string{"delivery-events", "delivery-jobs", "legion-state-events"} {
		if !slices.ContainsFunc(sites, func(site durableSite) bool { return site.name == want }) {
			t.Errorf("the scan did not find a create or bind of the held durable %q", want)
		}
	}
	t.Logf("durables Dispatch's source makes or binds by a constant name: %v", sites)
	for _, site := range outsideDispatchFamily(sites) {
		t.Errorf("%s: Dispatch makes or binds the durable %q outside consumernames' %q family and the fixed runner exception",
			site.pos, site.name, consumernames.DispatchFamily)
	}
}

// The permanently fixed merge bot runner is granted separately with no delete permission. The
// CI intake's other permanent durable, dispatch-ci, is also granted without delete permission
// but its constant config lives in internal/bus, outside this scan, so it needs no exemption.
func outsideDispatchFamily(sites []durableSite) []durableSite {
	var outside []durableSite
	for _, site := range sites {
		if site.name == runnerDurable && site.pos.Filename == filepath.Join(durableModuleRoot, "internal", "dispatch", "mergebot", "consumer.go") {
			continue
		}
		if _, err := consumernames.FamilyNaming(consumernames.DispatchFamily, site.name); err != nil {
			outside = append(outside, site)
		}
	}
	return outside
}

// dispatchDurables is every site of Dispatch's source, and of planted when it is not empty, that
// makes or binds a durable by a constant name.
func dispatchDurables(t *testing.T, planted string) []durableSite {
	t.Helper()
	scan := &durableScan{fileSet: token.NewFileSet(), consts: map[string]map[string]constDecl{}}
	var sites []durableSite
	if planted != "" {
		file, err := parser.ParseFile(scan.fileSet, "planted.go", planted, 0)
		if err != nil {
			t.Fatalf("parse the planted source: %v", err)
		}
		consts := map[string]constDecl{}
		addConsts(consts, file, plantedDir)
		scan.consts[plantedDir] = consts
		sites = append(sites, scan.sites(t, file, plantedDir)...)
	}
	for _, root := range []string{".", filepath.Join(durableModuleRoot, "internal", "dispatch")} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != root && (root == "." || skipDispatchDir(entry.Name())) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(scan.fileSet, path, nil, 0)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			sites = append(sites, scan.sites(t, file, filepath.Dir(path))...)
			return nil
		})
		if err != nil {
			t.Fatalf("read Dispatch's source under %s: %v", root, err)
		}
	}
	return sites
}

// skipDispatchDir is whether a directory under internal/dispatch holds no code of Dispatch's
// process: test data, another program (cmd) or a test helper package (a name ending in test).
func skipDispatchDir(name string) bool {
	return name == "testdata" || name == "cmd" || strings.HasSuffix(name, "test")
}

// durableScan reads the sites of a source and resolves the constants they name.
type durableScan struct {
	fileSet *token.FileSet
	// consts holds each package's package-level constants, by the package's directory, read once.
	consts map[string]map[string]constDecl
}

// constDecl is a package-level constant's value and the file and package directory that declare
// it, which resolve the names its value holds.
type constDecl struct {
	value ast.Expr
	file  *ast.File
	dir   string
}

// sites is each site of file, in the package of dir, that makes or binds a durable by a constant.
func (s *durableScan) sites(t *testing.T, file *ast.File, dir string) []durableSite {
	t.Helper()
	var sites []durableSite
	judge := func(expr ast.Expr) {
		if name, ok := s.resolve(t, expr, file, dir); ok {
			sites = append(sites, durableSite{name: name, pos: s.fileSet.Position(expr.Pos())})
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			if config, ok := node.Type.(*ast.SelectorExpr); !ok || config.Sel.Name != "ConsumerConfig" {
				return true
			}
			for _, element := range node.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := field.Key.(*ast.Ident); ok && (key.Name == "Durable" || key.Name == "Name") {
					judge(field.Value)
				}
			}
		case *ast.CallExpr:
			selector, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Obj == nil {
				if path, ok := importPath(file, pkg.Name); ok {
					switch {
					case path == natsGoPath && selector.Sel.Name == "Durable" && len(node.Args) == 1:
						judge(node.Args[0])
					case path == natsGoPath && selector.Sel.Name == "Bind" && len(node.Args) == 2:
						judge(node.Args[1])
					}
					return true
				}
			}
			switch {
			case (selector.Sel.Name == "PullSubscribe" || selector.Sel.Name == "ConsumerInfo") && len(node.Args) >= 2:
				judge(node.Args[1])
			case selector.Sel.Name == "Consumer" && len(node.Args) == 3:
				judge(node.Args[2])
			}
		}
		return true
	})
	return sites
}

// resolve is the string value of expr, in file of the package of dir, when expr is a constant: a
// string literal, a sum of constants, or a package-level constant of the module, read from its
// package's source. Anything else, such as a variable, a parameter or a field, is no constant.
func (s *durableScan) resolve(t *testing.T, expr ast.Expr, file *ast.File, dir string) (string, bool) {
	t.Helper()
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(expr.Value)
		return value, err == nil
	case *ast.ParenExpr:
		return s.resolve(t, expr.X, file, dir)
	case *ast.BinaryExpr:
		if expr.Op != token.ADD {
			return "", false
		}
		left, ok := s.resolve(t, expr.X, file, dir)
		if !ok {
			return "", false
		}
		right, ok := s.resolve(t, expr.Y, file, dir)
		return left + right, ok
	case *ast.Ident:
		// The parser resolves a name declared in the same file: a variable, a parameter or a
		// function there is no constant. A name it leaves unresolved may be a constant of
		// another file of the package.
		if expr.Obj != nil && expr.Obj.Kind != ast.Con {
			return "", false
		}
		decl, ok := s.packageConsts(t, dir)[expr.Name]
		if !ok {
			return "", false
		}
		return s.resolve(t, decl.value, decl.file, decl.dir)
	case *ast.SelectorExpr:
		pkg, ok := expr.X.(*ast.Ident)
		if !ok || pkg.Obj != nil {
			return "", false
		}
		path, ok := importPath(file, pkg.Name)
		if !ok || !strings.HasPrefix(path, durableModule) {
			return "", false
		}
		target := filepath.Join(durableModuleRoot, filepath.FromSlash(strings.TrimPrefix(path, durableModule)))
		decl, ok := s.packageConsts(t, target)[expr.Sel.Name]
		if !ok {
			return "", false
		}
		return s.resolve(t, decl.value, decl.file, decl.dir)
	}
	return "", false
}

// packageConsts is the package-level constants of the package in dir, from its non-test files.
func (s *durableScan) packageConsts(t *testing.T, dir string) map[string]constDecl {
	t.Helper()
	if consts, ok := s.consts[dir]; ok {
		return consts
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s, a package whose constant Dispatch's source names (dispatch_test's data must hold its go_files): %v", dir, err)
	}
	consts := map[string]constDecl{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(s.fileSet, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		addConsts(consts, file, dir)
	}
	s.consts[dir] = consts
	return consts
}

// addConsts adds each package-level constant file declares with a value to consts.
func addConsts(consts map[string]constDecl, file *ast.File, dir string) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range value.Names {
				if i < len(value.Values) {
					consts[name.Name] = constDecl{value: value.Values[i], file: file, dir: dir}
				}
			}
		}
	}
}

// importPath is the path of the package file imports as name.
func importPath(file *ast.File, name string) (string, bool) {
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		local := importedName(path)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == name {
			return path, true
		}
	}
	return "", false
}

// importedName is the name a package is imported as when its import gives none: its path's last
// element, less a major version element (v2) and nats.go's ".go".
func importedName(path string) string {
	parts := strings.Split(path, "/")
	last := parts[len(parts)-1]
	if len(parts) > 1 && len(last) > 1 && last[0] == 'v' && strings.Trim(last[1:], "0123456789") == "" {
		last = parts[len(parts)-2]
	}
	return strings.TrimSuffix(last, ".go")
}
