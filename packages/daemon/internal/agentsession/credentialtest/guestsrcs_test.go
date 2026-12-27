package credentialtest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The guest package's sources are a glob now, so no list can go stale against the directory. Two
// things still must agree with it, and this checks both.
//
// Enumerating them was the defect three times — swap_linux_test.go missing, then
// stop_linux_test.go, then swap again when survivor replaced it instead of joining it. The shape
// is always a replacement where an addition was meant, which reads correctly either way, and no
// local `go build`, `go vet` or `go test` can catch it: those compile every _test.go in the
// directory whatever the BUILD file says. Only Bazel compiles the list.
func TestTheGuestBuildCoversEveryCase(t *testing.T) {
	t.Parallel()
	const dir = "cgroupprobe"
	body, err := os.ReadFile(filepath.Join(dir, "BUILD.bazel"))
	if err != nil {
		t.Fatal(err)
	}
	build := string(body)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var present []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			present = append(present, entry.Name())
		}
	}
	slices.Sort(present)
	if len(present) == 0 {
		t.Fatalf("no test sources in %s, so this check compared nothing", dir)
	}

	// The glob must cover every source. A file named outside the pattern would be silently left
	// out of the guest binary exactly as a missing list entry was.
	if !strings.Contains(build, `srcs = glob(["*_linux_test.go"])`) {
		t.Error("the guest's srcs are not the glob; an enumerated list goes stale against this directory and nothing local catches it")
	}
	for _, name := range present {
		if !strings.HasSuffix(name, "_linux_test.go") {
			t.Errorf("%s is a test source the guest's glob does not cover", name)
		}
	}

	// Gazelle would otherwise rewrite these files' rules, so each source needs its exclusion.
	var excluded []string
	for _, line := range strings.Split(build, "\n") {
		if name, found := strings.CutPrefix(strings.TrimSpace(line), "# gazelle:exclude "); found {
			excluded = append(excluded, strings.TrimSpace(name))
		}
	}
	slices.Sort(excluded)
	if !slices.Equal(excluded, present) {
		t.Errorf("the gazelle:exclude lines name %v; the package holds %v", excluded, present)
	}
}
