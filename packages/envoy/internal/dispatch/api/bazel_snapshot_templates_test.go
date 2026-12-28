package api

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// snapshotBuildEnv names the set of snapshotSets that TestBuildBazelSnapshotTemplates makes. Only
// the action of a postgres_filled_snapshot target sets it, in its builder_env
// (bazel/postgres/BUILD.bazel).
const snapshotBuildEnv = "DISPATCH_TEST_BAZEL_SNAPSHOT_BUILD"

// snapshotSets is each archive's Snapshot templates, by the name its postgres_filled_snapshot target
// gives snapshotBuildEnv, in the order the builder makes them: a template that copies another's
// (its From) comes after it. Each Filled of a set sets Snapshot, and the target whose service
// restores the archive runs the tests that read them.
var snapshotSets = map[string]func(t *testing.T) []storetest.Filled{
	// //bazel/postgres:cut_reads_snapshot, for api_cut_reads_test: the corpus of cutReadsCounts
	// with no option (cutReadsCorpusFilled), then the copy of it with the nodes of a reader who may
	// see few (cutReadsFewFilled).
	"cut_reads": func(t *testing.T) []storetest.Filled {
		return []storetest.Filled{cutReadsCorpusFilled(t, cutReadsCounts, cutReadsCorpusOptions{}), cutReadsFewFilled(t)}
	},
}

// TestBuildBazelSnapshotTemplates is the builder of a postgres_filled_snapshot action, not a check.
// With DISPATCH_TEST_BAZEL_SNAPSHOT_BUILD naming a set of snapshotSets, it makes each template of
// that set (storetest.BuildSnapshotFilled) on the action's private server, whose data directory the
// action then archives; the service that restores the archive serves those templates to the tests
// that clone them. Without the variable it skips, which packages/envoy/scripts/database-skips.sh
// expects of it.
func TestBuildBazelSnapshotTemplates(t *testing.T) {
	name := os.Getenv(snapshotBuildEnv)
	if name == "" {
		t.Skipf("%s is not set: only a postgres_filled_snapshot action makes the Snapshot templates", snapshotBuildEnv)
	}
	set, ok := snapshotSets[name]
	if !ok {
		names := make([]string, 0, len(snapshotSets))
		for known := range snapshotSets {
			names = append(names, known)
		}
		slices.Sort(names)
		t.Fatalf("%s=%q names no set of Snapshot templates; the sets are %s", snapshotBuildEnv, name, strings.Join(names, ", "))
	}
	for _, filled := range set(t) {
		storetest.BuildSnapshotFilled(t, filled)
	}
}
