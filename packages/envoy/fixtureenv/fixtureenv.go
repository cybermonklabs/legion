// Package fixtureenv changes a variable in a test process's environment and puts
// back its previous value when the test ends. Both Go modules use its Unset helper.
// It is an ordinary package so command packages can import it too.
package fixtureenv

import (
	"os"
	"testing"
)

// Unset takes every variable in names out of the test process's own environment: t.Setenv of an
// empty value, so Go puts back whatever the process held when the test ends, and then
// os.Unsetenv, so code that tells an empty value from an absent one (os.LookupEnv) finds none.
// It is variadic because a test that clears one of these usually clears a set of them together.
// Like t.Setenv, which it uses, it cannot be used in a parallel test. It is for a test and takes
// the test for that reason: a TestMain has no *testing.T, so nothing there would put the
// process's own values back, and a TestMain that wants a variable gone calls os.Unsetenv itself.
func Unset(t testing.TB, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}
