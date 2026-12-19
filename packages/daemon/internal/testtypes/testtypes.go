// Package testtypes tells a test that type-checks one package's source where the compiler left
// the types of everything that package imports, so the test reads those instead of type-checking
// the whole dependency tree from source as well. admit's held-reason tests read the record
// package's words that way, and supervise's ProcessEnds guard reads its own package's. Under go
// test the go command answers where (go list -deps -export); under Bazel the test's target names a
// go_export_data (bazel/go/export_data.bzl) in ExportDataEnv, whose files rules_go's own compile
// wrote, so the test runs no go command. CheckPackage then type-checks a package's own directory
// against whichever types the test's importer opens: supervise's outcome source test, ProcessEnds
// guard and sealed all ask it, so they choose the files they read by one rule. CheckPackages
// checks a set of packages so that each one's objects are the ones every other uses, as
// golang.org/x/tools/go/packages loads a set, and ModulePackages lists every package of a module
// as `go list ./...` does, without the go command. CheckFiles is the check CheckPackage makes, for
// a test that parsed its source itself.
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

// ExportDataEnv names the manifest of a go_export_data target (bazel/go/export_data.bzl) as a
// runfiles path, which a Bazel test that type-checks source sets with $(rlocationpath <target>).
// Set, CompiledDependencies and Dependencies read the manifest and run no go command.
const ExportDataEnv = "LEGION_TEST_GO_EXPORT_DATA"

// lists is the go command's answer for each pattern asked of it in this process, each asked on
// first use.
var lists struct {
	mu        sync.Mutex
	byPattern map[string]func() (importer.Lookup, error)
}

// CompiledDependencies is the lookup of the types the compiler left for pattern and for each
// package it imports: what importer.ForCompiler(fileset, "gc", lookup) opens when a test
// type-checks pattern's own source. A test reads those rather than type-checking the dependency
// tree from its source, which supervise's dependencies make tens of seconds of a test binary's run
// (the source read supervise's sealed made, in its table_test.go, was the longest test in that
// package by itself); the record package imports supervise, so its tree holds all of that.
//
// Under Bazel (ExportDataEnv set) the lookup opens the files the target's go_export_data names,
// and pattern, where it is an import path, must be one of its packages: the go_export_data is over
// the targets of pattern's packages. Under go test pattern is an import path or a pattern of them,
// which the go command resolves from the process's working directory (a test's is its package's
// own, inside this module), and the go command reports the file of each from its build cache,
// building any the test binary's own build did not. Either way the answer is read once per pattern
// for the life of the process however many tests ask, and every caller gets that one answer, or
// that one failure. It takes no *testing.T, so the caller decides how to fail.
func CompiledDependencies(pattern string) (importer.Lookup, error) {
	lists.mu.Lock()
	list, found := lists.byPattern[pattern]
	if !found {
		list = sync.OnceValues(func() (importer.Lookup, error) {
			if os.Getenv(ExportDataEnv) != "" {
				return manifestLookup(pattern)
			}
			return listExports(pattern)
		})
		if lists.byPattern == nil {
			lists.byPattern = make(map[string]func() (importer.Lookup, error))
		}
		lists.byPattern[pattern] = list
	}
	lists.mu.Unlock()
	return list()
}

// CompiledDependenciesOf is the lookup of the types the compiler left for each of patterns and
// each package they import (CompiledDependencies of each, the first that holds a package opening
// it), for a test that type-checks several packages' source, none of which imports all the others.
func CompiledDependenciesOf(patterns ...string) (importer.Lookup, error) {
	lookups := make([]importer.Lookup, 0, len(patterns))
	for _, pattern := range patterns {
		lookup, err := CompiledDependencies(pattern)
		if err != nil {
			return nil, err
		}
		lookups = append(lookups, lookup)
	}
	if len(lookups) == 1 {
		return lookups[0], nil
	}
	return func(path string) (io.ReadCloser, error) {
		var err error
		for _, lookup := range lookups {
			var file io.ReadCloser
			if file, err = lookup(path); err == nil {
				return file, nil
			}
		}
		return nil, err
	}, nil
}

// Dependencies is the import path of pattern's package and of every package it imports, the
// standard library's aside. Under Bazel (ExportDataEnv set) it is every package of the target's
// go_export_data, which must be over pattern's target alone, and pattern, an import path, must be
// one of them; under go test the go command lists them (go list -deps). Like CompiledDependencies
// it takes no *testing.T.
func Dependencies(pattern string) ([]string, error) {
	if os.Getenv(ExportDataEnv) != "" {
		data, err := readManifest()
		if err != nil {
			return nil, err
		}
		if _, found := data.packages[pattern]; !found {
			return nil, fmt.Errorf("the export data %s holds no %s: name its target in the go_export_data that %s names", data.path, pattern, ExportDataEnv)
		}
		paths := make([]string, 0, len(data.packages))
		for path := range data.packages {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		return paths, nil
	}
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	list := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", pattern)
	list.Dir = dir
	listed, err := list.Output()
	if err != nil {
		return nil, goCommandError("list the dependencies of "+pattern, err)
	}
	return strings.Fields(string(listed)), nil
}

// listExports asks the go command where the compiler left the types of pattern and of each
// package it imports, and answers the lookup that opens them by import path.
func listExports(pattern string) (importer.Lookup, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	list := exec.Command("go", "list", "-deps", "-export", "-json=ImportPath,Export", pattern)
	list.Dir = dir
	listed, err := list.Output()
	if err != nil {
		return nil, goCommandError("ask the go command where the dependencies of "+pattern+" were compiled", err)
	}
	exports := make(map[string]string)
	decoder := json.NewDecoder(bytes.NewReader(listed))
	for decoder.More() {
		var dependency struct{ ImportPath, Export string }
		if err := decoder.Decode(&dependency); err != nil {
			return nil, fmt.Errorf("read the go command's answer for %s: %w", pattern, err)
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

// goCommandError is err, the failure of a go command that did what, with what it printed.
func goCommandError(what string, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("%s: %w: %s", what, err, exit.Stderr)
	}
	return fmt.Errorf("%s: %w", what, err)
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

// manifestLookup is the lookup of the export data the manifest ExportDataEnv names (lookup).
func manifestLookup(pattern string) (importer.Lookup, error) {
	data, err := readManifest()
	if err != nil {
		return nil, err
	}
	return data.lookup(pattern)
}

// lookup is the lookup of the export data the manifest names, refusing pattern where it is an
// import path the manifest does not hold.
func (data manifest) lookup(pattern string) (importer.Lookup, error) {
	if !strings.HasPrefix(pattern, ".") && !strings.Contains(pattern, "...") {
		if _, found := data.packages[pattern]; !found {
			return nil, fmt.Errorf("the export data %s holds no %s: name its target in the go_export_data that %s names", data.path, pattern, ExportDataEnv)
		}
	}
	return func(path string) (io.ReadCloser, error) {
		if file, found := data.packages[path]; found {
			return os.Open(file)
		}
		file, err := os.Open(filepath.Join(data.stdlib, filepath.FromSlash(path)+".a"))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the export data %s holds no %s, and the standard library has no such package: name its target, or one that imports it, in the go_export_data that %s names", data.path, path, ExportDataEnv)
		}
		return file, err
	}, nil
}

// Package is one package's non-test source as this build compiles it, type-checked
// (CheckPackage, CheckPackages), or the files a test parsed, type-checked (CheckFiles).
type Package struct {
	// Types is the package the source declares.
	Types *types.Package
	// Info is what the check recorded of every expression's type and value, every definition,
	// every use, every implicit object, every selection and every instance of a generic: what a
	// test reads to tell which constant, field or function a line names, rather than how the line
	// spells it.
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
	files, err := parseDir(fset, build.Default, nil, path, dir)
	if err != nil {
		return nil, err
	}
	return CheckFiles(fset, imports, path, files)
}

// Source is one package a test type-checks from its source: its import path, and its directory,
// relative to the test's package or absolute, as CheckPackage takes it.
type Source struct {
	Path, Dir string
}

// CheckPackages type-checks each of sources from its directory, as CheckPackage does, with
// overlay's contents in place of the file on disk of each path it names, and each file it names
// that is not on disk added to its directory, as golang.org/x/tools/go/packages's Config.Overlay
// does. A package of sources is checked after every other one it imports, and the importer each
// check reads gives it that one's checked package rather than imports' compiled types, so a
// function, type or constant one package uses from another is the object the other's check
// declared: a test that walks calls across the set reaches the callee's own declaration. Every
// other import is imports'. The packages are answered in sources' order. It stops at the first
// package it cannot parse or check, and takes no *testing.T.
func CheckPackages(fset *token.FileSet, imports types.Importer, sources []Source, overlay map[string][]byte) ([]*Package, error) {
	context := overlaid(overlay)
	parsed := make(map[string][]*ast.File, len(sources))
	for _, source := range sources {
		if _, twice := parsed[source.Path]; twice {
			return nil, fmt.Errorf("check %s: it is named twice", source.Path)
		}
		files, err := parseDir(fset, context, overlay, source.Path, source.Dir)
		if err != nil {
			return nil, err
		}
		parsed[source.Path] = files
	}
	set := &packageSet{fallback: imports, checked: make(map[string]*Package, len(sources))}
	var visit func(path string, through []string) error
	visit = func(path string, through []string) error {
		if _, done := set.checked[path]; done {
			return nil
		}
		for _, seen := range through {
			if seen == path {
				return fmt.Errorf("check %s: an import cycle through %s", path, strings.Join(append(through, path), " -> "))
			}
		}
		for _, file := range parsed[path] {
			for _, spec := range file.Imports {
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return fmt.Errorf("check %s: read an import of %s: %w", path, fset.Position(spec.Pos()).Filename, err)
				}
				if _, inSet := parsed[imported]; inSet {
					if err := visit(imported, append(through, path)); err != nil {
						return err
					}
				}
			}
		}
		checked, err := CheckFiles(fset, set, path, parsed[path])
		if err != nil {
			return err
		}
		set.checked[path] = checked
		return nil
	}
	checked := make([]*Package, 0, len(sources))
	for _, source := range sources {
		if err := visit(source.Path, nil); err != nil {
			return nil, err
		}
		checked = append(checked, set.checked[source.Path])
	}
	return checked, nil
}

// packageSet is the importer of CheckPackages: each package of the set it has checked, else the
// fallback's.
type packageSet struct {
	fallback types.Importer
	checked  map[string]*Package
}

func (s *packageSet) Import(path string) (*types.Package, error) {
	if checked, found := s.checked[path]; found {
		return checked.Types, nil
	}
	return s.fallback.Import(path)
}

// ModulePackages is every package of the module whose import path is module and whose root is
// dir (relative to the test's package, or absolute), as `go list ./...` run there lists them: each
// directory below it holding a Go file, test files included, other than testdata, vendor, a
// directory whose name starts with . or _, and a directory of another module (one holding a
// go.mod) and everything below it. The packages are sorted by import path; Dir is absolute. It
// runs no go command and takes no *testing.T.
func ModulePackages(module, dir string) ([]Source, error) {
	root, err := testcheckout.Path(dir)
	if err != nil {
		return nil, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	var found []Source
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
		if _, err := build.ImportDir(path, 0); err != nil {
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
		found = append(found, Source{Path: importPath, Dir: path})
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

// parseDir parses the non-test Go files in dir that context's build compiles (CheckPackage), with
// overlay's contents in place of a file's on disk.
func parseDir(fset *token.FileSet, context build.Context, overlay map[string][]byte, path, dir string) ([]*ast.File, error) {
	dir, err := testcheckout.Path(dir)
	if err != nil {
		return nil, err
	}
	listed, err := context.ImportDir(dir, 0)
	if err != nil {
		return nil, fmt.Errorf("list the source of %s in %s: %w", path, dir, err)
	}
	files := make([]*ast.File, 0, len(listed.GoFiles))
	for _, name := range listed.GoFiles {
		filename := filepath.Join(dir, name)
		var source any
		if text, found := overlay[filename]; found {
			source = text
		}
		file, err := parser.ParseFile(fset, filename, source, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s of %s: %w", name, path, err)
		}
		files = append(files, file)
	}
	return files, nil
}

// overlaid is go/build's default context reading overlay's contents in place of the files on disk
// it names, and listing each file it names that is not on disk in its directory.
func overlaid(overlay map[string][]byte) build.Context {
	context := build.Default
	if len(overlay) == 0 {
		return context
	}
	context.OpenFile = func(path string) (io.ReadCloser, error) {
		if text, found := overlay[path]; found {
			return io.NopCloser(bytes.NewReader(text)), nil
		}
		return os.Open(path)
	}
	context.ReadDir = func(dir string) ([]fs.FileInfo, error) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		infos := make([]fs.FileInfo, 0, len(entries))
		listed := make(map[string]bool, len(entries))
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			infos = append(infos, info)
			listed[entry.Name()] = true
		}
		for path, text := range overlay {
			if filepath.Dir(path) == filepath.Clean(dir) && !listed[filepath.Base(path)] {
				infos = append(infos, overlayFile{name: filepath.Base(path), size: int64(len(text))})
			}
		}
		sort.Slice(infos, func(i, j int) bool { return infos[i].Name() < infos[j].Name() })
		return infos, nil
	}
	return context
}

// overlayFile is an overlay's file as a directory listing shows it.
type overlayFile struct {
	name string
	size int64
}

func (f overlayFile) Name() string       { return f.name }
func (f overlayFile) Size() int64        { return f.size }
func (f overlayFile) Mode() fs.FileMode  { return 0o644 }
func (f overlayFile) ModTime() time.Time { return time.Time{} }
func (f overlayFile) IsDir() bool        { return false }
func (f overlayFile) Sys() any           { return nil }

// CheckFiles type-checks files, parsed into fset, as the package path against imports, and
// records in its Info every expression's type and value, every definition, every use, every
// implicit object, every selection and every instance of a generic. It is the one check
// CheckPackage makes of the files it chooses, for a test that parses its source itself, so a test
// that reads both its own source and a package's reads one record of each. Like CheckPackage, it
// takes no *testing.T, so the caller decides how to fail.
func CheckFiles(fset *token.FileSet, imports types.Importer, path string, files []*ast.File) (*Package, error) {
	checked := &Package{Files: files, Info: &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
		Instances: map[*ast.Ident]types.Instance{},
	}}
	config := types.Config{Importer: imports}
	var err error
	if checked.Types, err = config.Check(path, fset, files, checked.Info); err != nil {
		return nil, fmt.Errorf("type-check %s: %w", path, err)
	}
	return checked, nil
}
