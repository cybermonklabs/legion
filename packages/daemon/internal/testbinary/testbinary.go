package testbinary

import (
	"runtime/debug"
	"strings"
	"testing"
)

const forbidden = "github.com/testcontainers/"

func LinksNoTestcontainers(t testing.TB) {
	t.Helper()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("this test binary carries no build information to read its modules from")
	}
	if len(info.Deps) == 0 {
		t.Fatal("this test binary's build information lists no module, so it cannot say what is linked")
	}
	pkg := strings.TrimSuffix(info.Path, ".test")
	for _, dep := range info.Deps {
		if strings.HasPrefix(dep.Path, forbidden) {
			t.Errorf("the test binary of %s links %s %s; `go list -deps -test -f '{{.ImportPath}} {{.Imports}}' %s` lists its imports", pkg, dep.Path, dep.Version, pkg)
		}
	}
}
