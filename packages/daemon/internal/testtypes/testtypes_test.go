package testtypes

import (
	"encoding/json"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeFiles writes each file of files, by its path under dir, making the directories it needs.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, source := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// CheckPackages checks a set so that a package of it that another imports is the other's own
// check, not a second package of the same path: the function b calls is the object a's check
// declared. An overlay file not on disk joins its directory's package, and an overlay file on disk
// replaces that file's text. The control checks b alone with a's types from a separate check, where
// the two objects differ, so the test can fail.
func TestCheckPackagesGivesEachPackageTheOthersOwnObjects(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a/a.go": "package a\n\nfunc F() int { return 1 }\n",
		"b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nvar V = a.F()\n",
	})
	overlay := map[string][]byte{
		filepath.Join(dir, "a", "a.go"):       []byte("package a\n\nfunc F() int { return G() }\n"),
		filepath.Join(dir, "a", "planted.go"): []byte("package a\n\nfunc G() int { return 2 }\n"),
	}
	fset := token.NewFileSet()
	// a imports nothing and b only a, so the check needs no importer of its own.
	checked, err := CheckPackages(fset, nil, []Source{
		{Path: "example.com/m/b", Dir: filepath.Join(dir, "b")},
		{Path: "example.com/m/a", Dir: filepath.Join(dir, "a")},
	}, overlay)
	if err != nil {
		t.Fatalf("CheckPackages: %v", err)
	}
	if len(checked) != 2 || checked[0].Types.Path() != "example.com/m/b" || checked[1].Types.Path() != "example.com/m/a" {
		t.Fatalf("CheckPackages answered %v, want b then a, in the order asked", checked)
	}
	if checked[1].Types.Scope().Lookup("G") == nil {
		t.Errorf("a has no G: the overlay's planted.go, not on disk, was not read as a file of a")
	}
	declared := checked[1].Types.Scope().Lookup("F")
	if used := calledF(t, checked[0]); used != declared {
		t.Errorf("b calls %v, and a's check declared %v: b read a second package a", used, declared)
	}

	// The control: a checked apart, b against it through an importer of its own.
	apart, err := CheckPackages(token.NewFileSet(), nil, []Source{{Path: "example.com/m/a", Dir: filepath.Join(dir, "a")}}, overlay)
	if err != nil {
		t.Fatal(err)
	}
	other, err := CheckPackages(fset, importerOf{apart[0].Types}, []Source{{Path: "example.com/m/b", Dir: filepath.Join(dir, "b")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calledF(t, other[0]) == declared {
		t.Errorf("b checked apart calls the very F the set's a declared: the test cannot tell one package from two")
	}
}

// calledF is the object b's call of a.F names.
func calledF(t *testing.T, b *Package) types.Object {
	t.Helper()
	for ident, object := range b.Info.Uses {
		if ident.Name == "F" {
			return object
		}
	}
	t.Fatal("b uses no F")
	return nil
}

// importerOf is an importer that gives its package for its path.
type importerOf struct{ pkg *types.Package }

func (p importerOf) Import(path string) (*types.Package, error) {
	if p.pkg.Path() == path {
		return p.pkg, nil
	}
	return nil, os.ErrNotExist
}

// ModulePackages lists the module as `go list ./...` does: each directory holding a Go file, test
// files included, and none of testdata, vendor, a directory whose name starts with . or _, or
// another module's tree.
func TestModulePackagesListsTheModuleAsGoListDoes(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":                  "module example.com/m\n",
		"root.go":                 "package m\n",
		"a/a.go":                  "package a\n",
		"a/deep/d.go":             "package deep\n",
		"onlytests/x_test.go":     "package onlytests\n",
		"empty/README":            "no Go here\n",
		"a/testdata/t.go":         "package t\n",
		"vendor/v/v.go":           "package v\n",
		"_hidden/h.go":            "package h\n",
		".dot/d.go":               "package d\n",
		"nested/go.mod":           "module example.com/nested\n",
		"nested/n.go":             "package nested\n",
		"nested/inner/i.go":       "package inner\n",
		"constrained/never.go":    "//go:build never\n\npackage constrained\n",
		"constrained/sub/s.go":    "package sub\n",
		"a/deep/testdata/more.go": "package more\n",
	})
	listed, err := ModulePackages("example.com/m", dir)
	if err != nil {
		t.Fatalf("ModulePackages: %v", err)
	}
	var got []string
	for _, source := range listed {
		got = append(got, source.Path)
		if !filepath.IsAbs(source.Dir) {
			t.Errorf("%s's directory %s is not absolute", source.Path, source.Dir)
		}
	}
	want := []string{"example.com/m", "example.com/m/a", "example.com/m/a/deep", "example.com/m/constrained/sub", "example.com/m/onlytests"}
	if !slices.Equal(got, want) {
		t.Errorf("ModulePackages listed %v, want %v", got, want)
	}
}

// Under Bazel the lookup opens the files a go_export_data's manifest names, and the standard
// library's archives under its one installed platform; a package it holds neither of is refused by
// name, and so is a pattern the manifest does not hold.
func TestTheManifestLookupOpensWhatTheManifestNames(t *testing.T) {
	runfiles := t.TempDir()
	writeFiles(t, runfiles, map[string]string{
		"_main/pkg/m.x":                          "export data of m",
		"rules_go/stdlib_/pkg/linux_amd64/fmt.a": "export data of fmt",
		"rules_go/stdlib_/pkg/tool/compile":      "a tool, no package",
		"rules_go/stdlib_/pkg/include/h.h":       "a header, no package",
	})
	manifest, err := json.Marshal(map[string]any{
		"packages": map[string]string{"example.com/m": "_main/pkg/m.x"},
		"stdlib":   "rules_go/stdlib_/pkg",
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, runfiles, map[string]string{"_main/export.json": string(manifest)})
	data, err := parseManifest(runfiles, "_main/export.json")
	if err != nil {
		t.Fatalf("parseManifest: %v", err)
	}
	lookup, err := data.lookup("example.com/m")
	if err != nil {
		t.Fatalf("lookup of a held pattern: %v", err)
	}
	for path, want := range map[string]string{"example.com/m": "export data of m", "fmt": "export data of fmt"} {
		file, err := lookup(path)
		if err != nil {
			t.Errorf("lookup(%s): %v", path, err)
			continue
		}
		read, _ := io.ReadAll(file)
		file.Close()
		if string(read) != want {
			t.Errorf("lookup(%s) read %q, want %q", path, read, want)
		}
	}
	if _, err := lookup("example.com/missing"); err == nil || !strings.Contains(err.Error(), "example.com/missing") {
		t.Errorf("lookup of a package the manifest does not hold = %v, want a refusal naming it", err)
	}
	if _, err := data.lookup("example.com/other"); err == nil || !strings.Contains(err.Error(), "example.com/other") {
		t.Errorf("a pattern the manifest does not hold = %v, want a refusal naming it", err)
	}
}

// CheckPackage reads the files the build compiles and no other. A test file and a file a build
// constraint leaves out are no part of the package the build makes, so a test that read them
// would hold the daemon to code it never runs. Each of the two here declares A again, so reading
// either one fails the check on the redeclaration rather than passing unseen.
func TestCheckPackageReadsTheFilesTheBuildCompilesAndNoOther(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, source := range map[string]string{
		"a.go":      "package p\n\nconst A = 1\n",
		"a_test.go": "package p\n\nconst A = 2\n",
		"never.go":  "//go:build never\n\npackage p\n\nconst A = 3\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The files import nothing, so the check needs no importer.
	fset := token.NewFileSet()
	checked, err := CheckPackage(fset, nil, "example.com/p", dir)
	if err != nil {
		t.Fatalf("CheckPackage: %v", err)
	}
	var read []string
	for _, file := range checked.Files {
		read = append(read, filepath.Base(fset.Position(file.Pos()).Filename))
	}
	if !slices.Equal(read, []string{"a.go"}) {
		t.Errorf("CheckPackage read %v, want a.go alone: the build compiles no test file and no file its constraints leave out", read)
	}
	if checked.Types.Path() != "example.com/p" {
		t.Errorf("CheckPackage checked the package as %q, want the path it was given", checked.Types.Path())
	}
	if a, ok := checked.Types.Scope().Lookup("A").(*types.Const); !ok || a.Val().ExactString() != "1" {
		t.Errorf("the checked package's A is %v, want the constant 1 that a.go declares", checked.Types.Scope().Lookup("A"))
	}
}
