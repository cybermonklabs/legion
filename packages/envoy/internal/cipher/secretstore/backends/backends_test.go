package backends_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
)

// TestTheRegistryHoldsAStore: the registry holds at least one store, sorted by name, Lookup answers
// each by its name, and a name it does not hold is refused naming every name it does.
func TestTheRegistryHoldsAStore(t *testing.T) {
	all := backends.All()
	if len(all) == 0 {
		t.Fatal("the registry holds no store")
	}
	var names []string
	for _, b := range all {
		names = append(names, b.Name())
		got, err := backends.Lookup(b.Name())
		if err != nil || got.ID() != b.ID() {
			t.Errorf("Lookup(%s) = %v, %v; want the %s store", b.Name(), got, err, b.ID())
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("All() = %v, want it sorted by name", names)
	}
	_, err := backends.Lookup("example-store")
	want := `BROKER_SECRETS_STORE must be one of ` + strings.Join(names, ", ") + `, got "example-store"`
	if err == nil || err.Error() != want {
		t.Fatalf("Lookup(example-store) = %v, want %q", err, want)
	}
}

// TestEachRegistryFileIsBehindItsStoresTag: every file of the registry but backends.go starts with
// the build line that leaves its store out (//go:build !cipher_no_<file base>) and registers, with
// var _ = register(<package>.Backend{}), a store whose package is named for the file and whose ID
// is the file's base, so one tag removes one store with its SDK.
func TestEachRegistryFileIsBehindItsStoresTag(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, b := range backends.All() {
		registered[b.ID()] = true
	}
	checked := 0
	for _, file := range files {
		if file == "backends.go" || strings.HasSuffix(file, "_test.go") {
			continue
		}
		checked++
		id := strings.TrimSuffix(file, ".go")
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed.Comments) == 0 || parsed.Comments[0].Pos() != parsed.FileStart || parsed.Comments[0].List[0].Text != "//go:build !cipher_no_"+id {
			t.Errorf("%s does not start with //go:build !cipher_no_%s", file, id)
		}
		imports := map[string]string{}
		for _, spec := range parsed.Imports {
			importPath, _ := strconv.Unquote(spec.Path.Value)
			name := importPath[strings.LastIndex(importPath, "/")+1:]
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports[name] = importPath
		}
		var registers []string
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "register" {
				return true
			}
			if lit, ok := call.Args[0].(*ast.CompositeLit); ok {
				if sel, ok := lit.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Backend" {
					if pkg, ok := sel.X.(*ast.Ident); ok {
						registers = append(registers, imports[pkg.Name])
					}
				}
			}
			return true
		})
		if len(registers) != 1 || !strings.HasSuffix(registers[0], "/secretstore/"+id) {
			t.Errorf("%s registers %v; want one register(%s.Backend{}) of the package secretstore/%s", file, registers, id, id)
		}
		if !registered[id] {
			t.Errorf("%s: no store in All() has the ID %s", file, id)
		}
	}
	if checked == 0 {
		t.Fatal("UNKNOWN: the registry directory holds no store file")
	}
}

// findModule walks up from the package directory to the first go.mod and reads its module path.
func findModule() (path, root string, err error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", "", fmt.Errorf("UNKNOWN: working directory: %w", err)
	}
	for {
		modFile := filepath.Join(dir, "go.mod")
		data, err := os.ReadFile(modFile)
		if err == nil {
			path := parseModulePath(data)
			if path == "" {
				return "", "", fmt.Errorf("UNKNOWN: %s holds no module directive", modFile)
			}
			return path, dir, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("UNKNOWN: read %s: %w", modFile, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", errors.New("UNKNOWN: no go.mod found above the package directory")
		}
		dir = parent
	}
}

// parseModulePath reads the module directive's path from go.mod's bytes, supporting bare,
// double-quoted and backtick-quoted paths. It returns "" when no module directive is found.
func parseModulePath(data []byte) string {
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "module")
		if !ok || len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		rest = strings.TrimSpace(rest)
		if rest == "" || strings.HasPrefix(rest, "//") {
			continue
		}
		switch rest[0] {
		case '"':
			escaped := false
			for i := 1; i < len(rest); i++ {
				if escaped {
					escaped = false
					continue
				}
				if rest[i] == '\\' {
					escaped = true
					continue
				}
				if rest[i] == '"' {
					if path, err := strconv.Unquote(rest[:i+1]); err == nil {
						return path
					}
					return ""
				}
			}
			return ""
		case '`':
			if end := strings.IndexByte(rest[1:], '`'); end >= 0 {
				if path, err := strconv.Unquote(rest[:end+2]); err == nil {
					return path
				}
			}
			return ""
		default:
			if i := strings.Index(rest, "//"); i >= 0 {
				rest = rest[:i]
			}
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return fields[0]
			}
		}
	}
	return ""
}

// module answers the path and the root directory of the module this package is in.
func module(t *testing.T) (path, root string) {
	t.Helper()
	path, root, err := findModule()
	if err != nil {
		t.Fatal(err)
	}
	return path, root
}

// under reports whether path is prefix or a package below it.
func under(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// testSupport reports whether path is a test-support package: one whose last path element ends in
// "test" (awstest, gcptest, policytest, secretstoretest, ciphertest, …).
func testSupport(path string) bool {
	return strings.HasSuffix(path[strings.LastIndex(path, "/")+1:], "test")
}

// storeBinaries are the module-relative packages of the binaries that carry a store.
var storeBinaries = []string{"cmd/cipherd", "cmd/cipher"}

// listedPackage is one package row from the shared go list call: its import path, its direct
// imports, and for the store binaries its transitive dependencies (.Deps).
type listedPackage struct {
	importPath string
	imports    []string
	deps       []string
	hasDeps    bool
}

// sharedListing runs go list once per test binary so the store-boundary and binary-dependency tests
// share one walk of the module graph rather than spawning separate go list processes.
var sharedListing = sync.OnceValues(loadListing)

// loadListing walks the module's packages once from the module root, requesting each package's
// direct imports and, for the store binaries, their transitive dependencies in a separate
// tab-delimited column so .Deps is never read as imports.
func loadListing() ([]listedPackage, error) {
	modulePath, root, err := findModule()
	if err != nil {
		return nil, err
	}
	format := fmt.Sprintf(
		"{{.ImportPath}}\t{{join .Imports \" \"}}{{if or (eq .ImportPath %q) (eq .ImportPath %q)}}\t{{join .Deps \" \"}}{{end}}",
		modulePath+"/"+storeBinaries[0],
		modulePath+"/"+storeBinaries[1],
	)
	args := []string{"-f", format, "./..."}
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		return nil, fmt.Errorf("go list %s: %v: %s", strings.Join(args, " "), err, stderr)
	}
	trimmed := strings.TrimRight(string(out), "\r\n")
	if trimmed == "" {
		return nil, nil
	}
	lines := strings.Split(trimmed, "\n")
	pkgs := make([]listedPackage, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		// Split strictly on tabs so a binary's .Deps column is never read as direct imports.
		parts := strings.Split(line, "\t")
		pkg := listedPackage{importPath: parts[0]}
		if len(parts) >= 2 {
			pkg.imports = strings.Fields(parts[1])
		}
		if len(parts) >= 3 {
			pkg.deps = strings.Fields(parts[2])
			pkg.hasDeps = true
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

// moduleListing answers the memoised module package listing, failing t if the shared walk failed.
func moduleListing(t *testing.T) []listedPackage {
	t.Helper()
	pkgs, err := sharedListing()
	if err != nil {
		t.Fatalf("%v", err)
	}
	return pkgs
}

// TestEachStoreStaysInItsPackage (c-store-boundary): no package of the module but a store's own
// package and those under it, the registry and the test-support packages imports that store's
// package or one of its ServiceSDKs, so a store's code and its SDK enter a binary through the
// registry alone, and a build tag that leaves the store out leaves them out.
func TestEachStoreStaysInItsPackage(t *testing.T) {
	modulePath, _ := module(t)
	all := backends.All()
	if len(all) == 0 {
		t.Fatal("the registry holds no store")
	}
	registry := modulePath + "/internal/cipher/secretstore/backends"
	pkgs := moduleListing(t)
	if len(pkgs) < 10 {
		t.Fatalf("go list listed %d packages of the module; the walk read nothing", len(pkgs))
	}
	for _, b := range all {
		own := reflect.TypeOf(b).PkgPath()
		forbidden := append([]string{own}, b.ServiceSDKs()...)
		for _, pkg := range pkgs {
			if under(pkg.importPath, own) || pkg.importPath == registry || testSupport(pkg.importPath) {
				continue
			}
			for _, imp := range pkg.imports {
				for _, f := range forbidden {
					if under(imp, f) {
						t.Errorf("%s imports %s, which only the %s store may import", pkg.importPath, imp, b.ID())
					}
				}
			}
		}
	}
}

// TestNoBinaryLinksATestSupportPackage: neither binary that carries a store (cipherd, agent-secrets)
// links a test-support package, whose fakes stand in for a store.
func TestNoBinaryLinksATestSupportPackage(t *testing.T) {
	modulePath, _ := module(t)
	pkgs := moduleListing(t)
	byPath := make(map[string]listedPackage, len(pkgs))
	for _, pkg := range pkgs {
		byPath[pkg.importPath] = pkg
	}
	var missing []string
	seen := map[string]bool{}
	var deps []string
	for _, rel := range storeBinaries {
		bin := modulePath + "/" + rel
		pkg, ok := byPath[bin]
		if !ok {
			missing = append(missing, bin)
			continue
		}
		if !pkg.hasDeps {
			t.Fatalf("go list ./... returned no deps column for %s", bin)
		}
		for _, dep := range pkg.deps {
			if !seen[dep] {
				seen[dep] = true
				deps = append(deps, dep)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("go list ./... did not list %s", strings.Join(missing, ", "))
	}
	if len(deps) < 10 {
		t.Fatalf("go list listed %d dependencies for the store binaries; the walk read nothing", len(deps))
	}
	for _, dep := range deps {
		if under(dep, modulePath) && testSupport(dep) {
			t.Errorf("a binary links %s, a test-support package", dep)
		}
	}
}
