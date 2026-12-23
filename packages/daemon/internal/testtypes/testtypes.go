// Package testtypes tells a test that type-checks one package's source where the compiler left
// the types of everything that package imports, so the test reads those instead of type-checking
// the whole dependency tree from source as well. admit's held-reason tests read the record
// package's words that way, and supervise's ProcessEnds guard reads its own package's. Where the
// test's target names a go_export_data (bazel/go/export_data.bzl) in ExportDataEnv, the test opens
// the files rules_go's own compile wrote and runs no go command; elsewhere, under go test and under
// a Bazel target that names none, the go command answers where (go list -deps -export).
// CheckPackage then type-checks a package's own directory against whichever types the test's
// importer opens: supervise's outcome source test, ProcessEnds guard and sealed all ask it, so they
// choose the files they read by one rule. ModulePackages lists every package of a module as
// `go list ./...` does, without the go command. CheckFiles is the check CheckPackage makes, for a
// test that parsed its source itself.
//
// It is an ordinary package rather than a _test.go file so every test package can import it; Go
// cannot share test-only code across packages.
package testtypes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/testcheckout"
)

// ExportDataEnv names the manifest of a go_export_data target (bazel/go/export_data.bzl) as a
// runfiles path, which a Bazel test sets with $(rlocationpath <target>) to read compiled types
// without the go command. Set, CompiledDependencies reads the manifest and runs no go command.
const ExportDataEnv = "LEGION_TEST_GO_EXPORT_DATA"

// lists is the answer for each list of patterns asked in this process, keyed by the patterns one
// a line, each asked on first use.
var lists struct {
	mu        sync.Mutex
	byPattern map[string]func() (importer.Lookup, error)
}

// CompiledDependencies is the lookup of the types the compiler left for patterns and for each
// package they import: what importer.ForCompiler(fileset, "gc", lookup) opens when a test
// type-checks the source of the packages that import them. A test reads those rather than
// type-checking the dependency tree from its source, which supervise's dependencies make tens of
// seconds of a test binary's run (the source read supervise's sealed makes, in its table_test.go,
// is the longest test in that package by itself); the record package imports supervise, so its
// tree holds all of that.
//
// With ExportDataEnv set, the lookup opens the files the target's go_export_data names, and each
// of patterns that is an import path must be one of its packages or of the standard library.
// Without it, patterns are import paths or patterns, which the go command resolves in the test
// package's own directory (testcheckout.Find: under Bazel, the checkout's copy of it). The
// go command reports the file of each from its build cache, building any the test binary's own
// build did not. A test that type-checks many packages' source names what those packages import,
// rather than the packages themselves, so the go command builds no package whose own types no
// check reads. Either way the answer is read once per list of patterns for the life of the
// process however many tests ask, and every caller gets that one answer, or that one failure. It
// takes no *testing.T, so the caller decides how to fail.
func CompiledDependencies(patterns ...string) (importer.Lookup, error) {
	key := strings.Join(patterns, "\n")
	lists.mu.Lock()
	list, found := lists.byPattern[key]
	if !found {
		list = sync.OnceValues(func() (importer.Lookup, error) {
			if os.Getenv(ExportDataEnv) != "" {
				return manifestLookup(patterns)
			}
			return listExports(patterns)
		})
		if lists.byPattern == nil {
			lists.byPattern = make(map[string]func() (importer.Lookup, error))
		}
		lists.byPattern[key] = list
	}
	lists.mu.Unlock()
	return list()
}

// listExports asks the go command where the compiler left the types of patterns and of each
// package they import, and answers the lookup that opens them by import path.
func listExports(patterns []string) (importer.Lookup, error) {
	named := strings.Join(patterns, " ")
	if len(patterns) > 1 {
		named = fmt.Sprintf("%s and %d more", patterns[0], len(patterns)-1)
	}
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	list := exec.Command("go", append([]string{"list", "-deps", "-export", "-json=ImportPath,Export"}, patterns...)...)
	list.Dir = dir
	listed, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("ask the go command where the dependencies of %s were compiled: %w: %s", named, err, exit.Stderr)
		}
		return nil, fmt.Errorf("ask the go command where the dependencies of %s were compiled: %w", named, err)
	}
	exports := make(map[string]string)
	decoder := json.NewDecoder(bytes.NewReader(listed))
	for decoder.More() {
		var dependency struct{ ImportPath, Export string }
		if err := decoder.Decode(&dependency); err != nil {
			return nil, fmt.Errorf("read the go command's answer for %s: %w", named, err)
		}
		if dependency.Export != "" {
			exports[dependency.ImportPath] = dependency.Export
		}
	}
	return func(path string) (io.ReadCloser, error) {
		export, found := exports[path]
		if !found {
			return nil, fmt.Errorf("the go command reported no compiled types for %s", path)
		}
		return os.Open(export)
	}, nil
}

// manifest is a go_export_data's manifest, read with each path made a file of the runfiles: the
// export data of each package by import path, and the directory the standard library's archives
// sit in.
type manifest struct {
	path     string
	packages map[string]string
	stdlib   string
}

// readManifest reads the manifest ExportDataEnv names, once for the life of the process.
var readManifest = sync.OnceValues(func() (manifest, error) {
	runfiles, relative := os.Getenv("TEST_SRCDIR"), os.Getenv(ExportDataEnv)
	if runfiles == "" {
		return manifest{}, fmt.Errorf("%s names %s, and TEST_SRCDIR, the runfiles it is a path of, is unset", ExportDataEnv, relative)
	}
	return parseManifest(runfiles, relative)
})

// parseManifest reads the manifest at relative, a path in the runfiles tree runfiles, as the
// paths of that tree.
func parseManifest(runfiles, relative string) (manifest, error) {
	data := manifest{path: filepath.Join(runfiles, filepath.FromSlash(relative))}
	text, err := os.ReadFile(data.path)
	if err != nil {
		return manifest{}, fmt.Errorf("read the export data %s names: %w", ExportDataEnv, err)
	}
	var read struct {
		Packages map[string]string `json:"packages"`
		Stdlib   string            `json:"stdlib"`
	}
	if err := json.Unmarshal(text, &read); err != nil {
		return manifest{}, fmt.Errorf("read %s: %w", data.path, err)
	}
	if len(read.Packages) == 0 || read.Stdlib == "" {
		return manifest{}, fmt.Errorf("%s names no package or no standard library: a go_export_data over nothing type-checks nothing", data.path)
	}
	data.packages = make(map[string]string, len(read.Packages))
	for path, file := range read.Packages {
		data.packages[path] = filepath.Join(runfiles, filepath.FromSlash(file))
	}
	// rules_go installs the standard library under <goos>_<goarch>[_<suffix>], beside the tool
	// and include directories it copies from the SDK.
	root := filepath.Join(runfiles, filepath.FromSlash(read.Stdlib))
	entries, err := os.ReadDir(root)
	if err != nil {
		return manifest{}, fmt.Errorf("read the standard library %s names: %w", data.path, err)
	}
	var installed []string
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), "_") {
			installed = append(installed, entry.Name())
		}
	}
	if len(installed) != 1 {
		return manifest{}, fmt.Errorf("the standard library %s holds %d installed platforms (%v), not one", root, len(installed), installed)
	}
	data.stdlib = filepath.Join(root, installed[0])
	return data, nil
}

// manifestLookup is the lookup of the export data the manifest ExportDataEnv names, refusing each
// of patterns that is an import path whose export data neither the manifest nor the standard
// library holds.
func manifestLookup(patterns []string) (importer.Lookup, error) {
	data, err := readManifest()
	if err != nil {
		return nil, err
	}
	for _, pattern := range patterns {
		// unsafe has no export data: the gc importer answers it without the lookup.
		if pattern == "unsafe" || strings.HasPrefix(pattern, ".") || strings.Contains(pattern, "...") {
			continue
		}
		if _, err := data.file(pattern); err != nil {
			return nil, err
		}
	}
	return func(path string) (io.ReadCloser, error) {
		file, err := data.file(path)
		if err != nil {
			return nil, err
		}
		return os.Open(file)
	}, nil
}

// file is the file of the export data of the package path: the manifest's, else the standard
// library's archive of it.
func (data manifest) file(path string) (string, error) {
	if file, found := data.packages[path]; found {
		return file, nil
	}
	archive := filepath.Join(data.stdlib, filepath.FromSlash(path)+".a")
	if _, err := os.Stat(archive); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("the export data %s holds no %s, and the standard library has no such package: name its target, or one that imports it, in the go_export_data that %s names", data.path, path, ExportDataEnv)
		}
		return "", err
	}
	return archive, nil
}

// ModulePackage is one package of a module as `go list` lists it: its import path, its absolute
// directory, and the import paths its non-test files import.
type ModulePackage struct {
	Path, Dir string
	Imports   []string
}

// ModulePackages is every package of the module whose import path is module and whose root is
// dir (relative to the test's package, or absolute), as `go list ./...` run there lists them: each
// directory below it holding a Go file this build compiles, test files included, other than
// testdata, vendor, a directory whose name starts with . or _, and a directory of another module
// (one holding a go.mod) and everything below it. The packages are sorted by import path. It runs
// no go command and takes no *testing.T.
func ModulePackages(module, dir string) ([]ModulePackage, error) {
	root, err := testcheckout.Path(dir)
	if err != nil {
		return nil, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	var found []ModulePackage
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		name := entry.Name()
		if path != root {
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		listed, err := build.ImportDir(path, 0)
		if err != nil {
			var none *build.NoGoError
			if errors.As(err, &none) {
				return nil
			}
			return fmt.Errorf("list the package in %s: %w", path, err)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		importPath := module
		if relative != "." {
			importPath += "/" + filepath.ToSlash(relative)
		}
		found = append(found, ModulePackage{Path: importPath, Dir: path, Imports: listed.Imports})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("%s holds no package of %s", root, module)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	return found, nil
}

// Package is one package's non-test source as this build compiles it, type-checked
// (CheckPackage), or the files a test parsed, type-checked (CheckFiles).
type Package struct {
	// Types is the package the source declares.
	Types *types.Package
	// Info is what the check recorded of every expression's type and value, every definition,
	// every use and every selection: what a test reads to tell which constant, field or function
	// a line names, rather than how the line spells it.
	Info *types.Info
	// Files is each file the build compiles, parsed, in the order go/build lists them, which is
	// the order of their names: a test that walks them reads them, and reports what it finds, in
	// the same order on every run. CheckFiles keeps the files in the order it was given them. A
	// test reads a file's name from its position, through the FileSet the check was given.
	Files []*ast.File
}

// CheckPackage parses the non-test Go files in dir that this build compiles, chosen by their
// build constraints as the go command chooses them (go/build's ImportDir), and type-checks them
// (CheckFiles) as the package path against imports, which for a test that reads the compiler's
// types of the package's imports is importer.ForCompiler over CompiledDependencies. The files
// are parsed into fset, so a test reads their positions through it. Every test that type-checks
// a package from its directory asks this one function, so no two of them read a different set of
// files as the same package; admit's held-reason test parses the record package's files itself,
// because it type-checks them with a word planted in their text as well. Like
// CompiledDependencies, it takes no *testing.T, so the caller decides how to fail.
func CheckPackage(fset *token.FileSet, imports types.Importer, path, dir string) (*Package, error) {
	dir, err := testcheckout.Path(dir)
	if err != nil {
		return nil, err
	}
	listed, err := build.ImportDir(dir, 0)
	if err != nil {
		return nil, fmt.Errorf("list the source of %s in %s: %w", path, dir, err)
	}
	files := make([]*ast.File, 0, len(listed.GoFiles))
	for _, name := range listed.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s of %s: %w", name, path, err)
		}
		files = append(files, file)
	}
	return CheckFiles(fset, imports, path, files)
}

// CheckFiles type-checks files, parsed into fset, as the package path against imports, and
// records in its Info every expression's type and value, every definition, every use and every
// selection. It is the one check CheckPackage makes of the files it chooses, for a test that
// parses its source itself, so a test that reads both its own source and a package's reads one
// record of each. Like CheckPackage, it takes no *testing.T, so the caller decides how to fail.
func CheckFiles(fset *token.FileSet, imports types.Importer, path string, files []*ast.File) (*Package, error) {
	checked := &Package{Files: files, Info: &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}}
	config := types.Config{Importer: imports}
	var err error
	if checked.Types, err = config.Check(path, fset, files, checked.Info); err != nil {
		return nil, fmt.Errorf("type-check %s: %w", path, err)
	}
	return checked, nil
}
