package catchup_test

import (
	"go/build"
	"slices"
	"testing"
)

// The walk's seam for fan-out's row C6 builds only under the hooked-server harness's tag: a build
// with odatrace takes controlwalk_odatrace.go, and a build without it, as every image build is,
// takes none of it.
func TestTheControlWalkSeamBuildsOnlyUnderTheHarnessTag(t *testing.T) {
	for _, tags := range [][]string{nil, {"natslive"}, {"odatrace"}, {"natslive", "odatrace"}} {
		context := build.Default
		context.BuildTags = tags
		matched, err := context.MatchFile(".", "controlwalk_odatrace.go")
		if err != nil {
			t.Fatalf("match controlwalk_odatrace.go under the tags %v: %v", tags, err)
		}
		if want := slices.Contains(tags, "odatrace"); matched != want {
			t.Errorf("a build with the tags %v takes controlwalk_odatrace.go: %t, want %t", tags, matched, want)
		}
	}
}
