package engine

import (
	"slices"
	"testing"
)

// A task's keys are taken in the order of their text forms, each once, whatever order the task
// names them in: two tasks that share keys take them in one order, so their locks never wait in a
// cycle.
func TestATasksKeysAreTakenInTheOrderOfTheirTextEachOnce(t *testing.T) {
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
