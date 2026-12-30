package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// Each control of the merge bot's runtime test finds each of its anchors exactly once, applied as
// the control's overlay applies them (runtimePatched): in order, each to the text the mutations
// before it left, after print mode's step line in an inactive case. A change that moves an anchor
// then fails here, in the merge group that moves it, and not at the next run of that control. The
// test reads the files and builds nothing, so a planted line that no longer compiles passes it.
// The control: an anchor taken out of its file, or written into it twice, fails the test, which
// names the control.
func TestEachRuntimeControlFindsEachAnchorOnce(t *testing.T) {
	t.Parallel()
	root := testcheckout.RepositoryRoot(t)
	keep := func(text string) string { return text }
	if _, err := runtimePatched(root, []runtimeMutation{runtimeInactiveStepLine}, keep); err != nil {
		t.Errorf("print mode's step line: %v", err)
	}
	applied := 0
	for _, name := range slices.Sorted(maps.Keys(runtimeControls)) {
		control := runtimeControls[name]
		if len(control.Mutations) == 0 {
			t.Errorf("control %s plants nothing", name)
		}
		modes := []bool{false}
		if control.Subtest == "inactive" {
			modes = append(modes, true)
		}
		for _, printInactive := range modes {
			mutations := runtimeOverlayMutations(control.Component, printInactive, control)
			if _, err := runtimePatched(root, mutations, keep); err != nil {
				t.Errorf("control %s (print mode's step line first: %t): %v", name, printInactive, err)
				continue
			}
			applied += len(mutations)
		}
	}
	if applied == 0 {
		t.Errorf("applied no mutation of the %d controls", len(runtimeControls))
	}
}
