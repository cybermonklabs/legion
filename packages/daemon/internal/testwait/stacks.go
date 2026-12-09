package testwait

import (
	"reflect"
	"testing"

	shared "github.com/sjawhar/envoy/testwait"
)

// fail fails t with text through t.Fatalf and, once t has failed, prints wait's diagnostics after
// that line (shared.Fail).
func fail(t testing.TB, text string, wait shared.Wait) {
	t.Helper()
	shared.Fail(t, text, wait)
}

// packagePrefix begins the name of each function of this package, its closures and the instances
// of its generic functions among them.
var packagePrefix = reflect.TypeFor[standInDeadline]().PkgPath() + "."
