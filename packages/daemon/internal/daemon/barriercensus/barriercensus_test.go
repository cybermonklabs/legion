package barriercensus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"
)

type censusReader struct{}

// Discover tables independently of the packages the receipt or Go loader names.
func censusDirectories(t *testing.T, root string, fromCheckout bool) []string {
	t.Helper()
	// Bazel can stage tables from packages that Go's ./... does not load.
	start := root
	if fromCheckout {
		start = filepath.Join(root, "internal")
	}
	var dirs []string
	err := filepath.WalkDir(start, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if fromCheckout && entry.IsDir() && name != start {
			if part := entry.Name(); part == "testdata" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(name, "go.mod")); !os.IsNotExist(err) {
				if err != nil {
					return err
				}
				return filepath.SkipDir
			}
		}
		if !entry.IsDir() && entry.Name() == "barrier_census.go" {
			dir, err := filepath.Rel(root, filepath.Dir(name))
			if err != nil {
				return err
			}
			dirs = append(dirs, filepath.ToSlash(dir))
		}
		return nil
	})
	if err != nil || len(dirs) == 0 {
		t.Fatalf("UNKNOWN: discover barrier census tables at %s: %v (%d packages)", start, err, len(dirs))
	}
	slices.Sort(dirs)
	return dirs
}

func TestCensusRunfilesIncludeConfiguredOwnersOutsideInternal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	want := []string{"cmd/tool/testdata/writer", "internal/store"}
	for _, dir := range want {
		owner := filepath.Join(root, dir)
		if err := os.MkdirAll(owner, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(owner, "barrier_census.go"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := censusDirectories(t, root, false); !slices.Equal(got, want) {
		t.Fatalf("Bazel census owners = %v; want %v", got, want)
	}
	if got := censusDirectories(t, root, true); !slices.Equal(got, []string{"internal/store"}) {
		t.Fatalf("native census owners = %v; want [internal/store]", got)
	}
}

func TestEveryTreeWriterTakesTheBarrier(t *testing.T) {
	t.Parallel()
	if here := reflect.TypeFor[censusReader]().PkgPath(); !strings.HasPrefix(here, Module+"/") {
		t.Fatalf("UNKNOWN: the barrier census reads the packages of %s, and this test's package is %s", Module, here)
	}
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" {
		receipt := os.Getenv("LEGION_BARRIER_CENSUS_VALIDATION")
		workspace, _, found := strings.Cut(receipt, "/")
		if !found || workspace == "" {
			t.Fatal("UNKNOWN: the Bazel target did not declare a barrier census validation receipt")
		}
		data, err := os.ReadFile(filepath.Join(runfiles, receipt))
		if err != nil {
			t.Fatalf("UNKNOWN: read the barrier census validation receipt %q: %v", receipt, err)
		}
		dirs := censusDirectories(t, filepath.Join(runfiles, workspace, "packages", "daemon"), false)
		want := "barriercensus validated\npackages/daemon/" + strings.Join(dirs, "\npackages/daemon/") + "\n"
		if string(data) != want {
			t.Fatalf("UNKNOWN: the barrier census validation receipt %q reads %q, want %q", receipt, data, want)
		}
		return
	}
	root := testcheckout.In(t, "../../..")
	dirs := censusDirectories(t, root, true)
	loaded, err := packages.Load(&packages.Config{
		Dir:  root,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("load Go packages for the barrier census: %v (%d packages)", err, len(loaded))
	}
	seen := map[string]int{}
	sites := 0
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("load %s for the barrier census: %v", pkg.PkgPath, pkg.Errors)
		}
		if pkg.TypesInfo == nil {
			t.Fatalf("load %s for the barrier census: no type information", pkg.PkgPath)
		}
		dir := strings.TrimPrefix(pkg.PkgPath, Module+"/")
		count := Check(dir, pkg.Syntax, pkg.IgnoredFiles, pkg.TypesInfo, pkg.Fset, os.ReadFile, func(d analysis.Diagnostic) {
			t.Errorf("%s: %s", pkg.Fset.Position(d.Pos), d.Message)
		})
		seen[dir] = count
		sites += count
	}
	if sites == 0 {
		t.Fatal("the walk saw no lock sites")
	}
	t.Logf("barrier census: %d sites", sites)
	for _, dir := range dirs {
		if seen[dir] == 0 {
			t.Errorf("UNKNOWN: the barrier census did not check any lock sites in %s", dir)
		}
	}
}

func TestCheckReportsStalePackageCensus(t *testing.T) {
	t.Parallel()
	const dir = "internal/census_fixture"
	const row = dir + "/writer.go writer store.TransactScoped(treelock.Exclusive())"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "barrier_census.go", "package censusfixture\nconst barrierCensus = `"+row+"`\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics []string
	Check(dir, []*ast.File{file}, nil, &types.Info{}, fset, os.ReadFile, func(d analysis.Diagnostic) {
		diagnostics = append(diagnostics, d.Message)
	})
	if want := "a site of the table takes neither barrier: " + row; len(diagnostics) != 1 || diagnostics[0] != want {
		t.Fatalf("stale package census: got %q, want [%q]", diagnostics, want)
	}
}
