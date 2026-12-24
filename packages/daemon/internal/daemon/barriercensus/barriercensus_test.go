package barriercensus_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/daemon/barriercensus"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"
)

type censusReader struct{}

func TestEveryTreeWriterTakesTheBarrier(t *testing.T) {
	t.Parallel()
	if here := reflect.TypeFor[censusReader]().PkgPath(); !strings.HasPrefix(here, barriercensus.Module+"/") {
		t.Fatalf("UNKNOWN: the barrier census reads the packages of %s, and this test's package is %s", barriercensus.Module, here)
	}
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" {
		receipt := os.Getenv("LEGION_BARRIER_CENSUS_VALIDATION")
		if receipt == "" {
			t.Fatal("UNKNOWN: the Bazel target did not declare a barrier census validation receipt")
		}
		data, err := os.ReadFile(filepath.Join(runfiles, receipt))
		if err != nil {
			t.Fatalf("UNKNOWN: read the barrier census validation receipt %q: %v", receipt, err)
		}
		if got, want := string(data), barriercensus.Receipt(); got != want {
			t.Fatalf("UNKNOWN: the barrier census validation receipt %q reads %q, want %q", receipt, got, want)
		}
		return
	}
	loaded, err := packages.Load(&packages.Config{
		Dir:  testcheckout.In(t, "../../.."),
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("load Go packages for the barrier census: %v (%d packages)", err, len(loaded))
	}
	seen := map[string]bool{}
	sites := 0
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("load %s for the barrier census: %v", pkg.PkgPath, pkg.Errors)
		}
		if pkg.TypesInfo == nil {
			t.Fatalf("load %s for the barrier census: no type information", pkg.PkgPath)
		}
		dir := strings.TrimPrefix(pkg.PkgPath, barriercensus.Module+"/")
		seen[dir] = true
		sites += barriercensus.Check(dir, pkg.Syntax, pkg.IgnoredFiles, pkg.TypesInfo, pkg.Fset, os.ReadFile, func(d analysis.Diagnostic) {
			t.Errorf("%s: %s", pkg.Fset.Position(d.Pos), d.Message)
		})
	}
	if sites == 0 {
		t.Fatal("the walk saw no lock sites")
	}
	t.Logf("barrier census: %d sites", sites)
	for _, dir := range barriercensus.RequiredPackages() {
		if !seen[dir] {
			t.Errorf("UNKNOWN: the barrier census did not read %s", dir)
		}
	}
}
