package pg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg/gatewalk"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"
)

func checkGateCensus(t *testing.T) {
	t.Helper()
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" {
		receipt := os.Getenv("LEGION_PG_GATE_VALIDATION")
		if receipt == "" {
			t.Fatal("UNKNOWN: the Bazel target did not declare a gate validation receipt")
		}
		data, err := os.ReadFile(filepath.Join(runfiles, receipt))
		if err != nil {
			t.Fatalf("UNKNOWN: read the gate validation receipt %q: %v", receipt, err)
		}
		if got, want := string(data), gatewalk.Receipt(); got != want {
			t.Fatalf("UNKNOWN: the gate validation receipt %q reads %q, want %q", receipt, got, want)
		}
		return
	}
	module := testcheckout.In(t, "../../..")
	loaded, err := packages.Load(&packages.Config{
		Dir:  module,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("UNKNOWN: load the daemon module's packages: %v (%d packages)", err, len(loaded))
	}
	seen := make(map[string]bool, len(loaded))
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("UNKNOWN: load %s: %v", pkg.PkgPath, pkg.Errors)
		}
		dir := strings.TrimPrefix(pkg.PkgPath, gatewalk.Module+"/")
		seen[dir] = true
		gatewalk.Check(dir, pkg.Syntax, pkg.TypesInfo, pkg.Fset, func(d analysis.Diagnostic) {
			t.Errorf("%s: %s", pkg.Fset.Position(d.Pos), d.Message)
		})
	}
	for _, dir := range gatewalk.RequiredPackages() {
		if !seen[dir] {
			t.Errorf("UNKNOWN: the gate census did not read %s", dir)
		}
	}
}
