package leakguard

import (
	"strings"
	"testing"
)

func TestAPromisorFetchFailureNamesACommitIDOfEitherFormat(t *testing.T) {
	t.Parallel()
	for _, width := range []int{39, 40, 41, 63, 64, 65, 104} {
		id := strings.Repeat("a", width)
		stderr := "fatal: could not fetch " + id + " from promisor remote"
		got, ok := diedLacking(stderr)
		want := width == 40 || width == 64
		if ok != want || ok && got != id {
			t.Errorf("missing object of %d digits = %q, %t; want admitted=%t", width, got, ok, want)
		}
		if _, ok := diedLacking(stderr + "\n" + stderr); ok {
			t.Errorf("two missing-object lines of %d digits were read as one", width)
		}
		if _, ok := diedLacking("fatal: could not fetch " + strings.ToUpper(id) + " from promisor remote"); ok {
			t.Errorf("uppercase missing-object line of %d digits was admitted", width)
		}
	}
}
