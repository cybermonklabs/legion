package engine

import (
	"slices"
	"testing"
)

// The in-process scheduler sorts a task's keys by text and removes duplicates.
func TestATasksKeysAreSortedAndDeduplicated(t *testing.T) {
	t.Parallel()
	named := []Key{Tree("b"), Admission("p"), Tree("a"), Tree("b"), Base("r", "main"), Tree("a/x")}
	want := []Key{Admission("p"), Base("r", "main"), Tree("a"), Tree("a/x"), Tree("b")}
	if got := lockOrder(named); !slices.Equal(got, want) {
		t.Fatalf("lockOrder(%v) = %v, want %v", named, got, want)
	}
	if named[0] != Tree("b") {
		t.Fatalf("lockOrder changed the slice it was given: %v", named)
	}
}
