package cipherclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var machineEntryImports = []string{"github.com/sjawhar/envoy/cipherclient", "github.com/sjawhar/envoy/internal/cipherclient"}

var machineEntryCallers = []string{
	"packages/envoy/cipherclient: MachineIdentity calls MachineIdentity",
	"packages/envoy/cipherclient: MachineKey calls MachineKey",
	"packages/envoy/listenerclient: tradedCredential calls MachineIdentity",
	"packages/envoy/listenerclient: tradedCredential calls MachineKey",
}

func TestOnlyTheListedCallersTakeADeviceLoginThroughMachineIdentityOrMachineKey(t *testing.T) {
	t.Parallel()
	root := testcheckout.RepositoryRoot(t)
	fset := token.NewFileSet()
	var files int
	var found []string
	for _, tree := range []string{"packages/daemon", "packages/envoy"} {
		if err := filepath.WalkDir(filepath.Join(root, tree), func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if base := entry.Name(); base == "testdata" || base == "node_modules" || strings.HasPrefix(base, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files++
			rel, err := filepath.Rel(root, filepath.Dir(name))
			if err != nil {
				return err
			}
			found = append(found, machineEntryCalls(filepath.ToSlash(rel), file)...)
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", tree, err)
		}
	}
	if files == 0 {
		t.Fatal("UNKNOWN: the census read no Go file")
	}
	for _, want := range machineEntryCallers {
		if !slices.Contains(found, want) {
			t.Errorf("UNKNOWN: the census of %d files did not see %q, so it cannot be trusted to see another caller", files, want)
		}
	}
	for _, call := range found {
		if !slices.Contains(machineEntryCallers, call) {
			t.Errorf("%s: a program that proves its trades with a key of its own calls OwnKeyIdentity or OwnKeyMachineKey, which refuse a device login by name", call)
		}
	}
	t.Logf("read %d Go files; %d calls of MachineIdentity or MachineKey outside this package", files, len(found))
}

func machineEntryCalls(dir string, file *ast.File) []string {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !slices.Contains(machineEntryImports, path) {
			continue
		}
		name := "cipherclient"
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[name] = true
	}
	if len(names) == 0 {
		return nil
	}
	var calls []string
	for _, decl := range file.Decls {
		caller := "a package-level value"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			caller = fn.Name.Name
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && names[pkg.Name] && slices.Contains([]string{"MachineIdentity", "MachineKey"}, selector.Sel.Name) {
				calls = append(calls, dir+": "+caller+" calls "+selector.Sel.Name)
			}
			return true
		})
	}
	return calls
}
