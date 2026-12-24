package pg

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

func daemonModule(t *testing.T) (loaded []*packages.Package, module, repository string) {
	t.Helper()
	module = testcheckout.In(t, "../../..")
	repository = filepath.Dir(filepath.Dir(module))
	loaded, err := packages.Load(&packages.Config{
		Dir:  module,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("UNKNOWN: load the daemon module's packages: %v (%d packages)", err, len(loaded))
	}
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("UNKNOWN: load %s: %v", pkg.PkgPath, pkg.Errors)
		}
	}
	return loaded, module, repository
}
