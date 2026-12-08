package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A repository's pull requests stand on two base branches whose walks pass through the same
// commits. Each such commit is read once, however many walks meet it: one GET of the pull
// requests GitHub lists of it, and one `git diff-tree` of the paths it changes. The merges file
// holds it under each branch all the same.
func TestACommitTwoBranchWalksShareIsReadOnce(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureSharing(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("Collect: %v", err)
	}

	branches := map[string]int{}
	for _, merge := range writtenMerges(t, out, "acme__repo-1") {
		if merge.SHA == fixture.base2 {
			branches[merge.Branch]++
		}
	}
	if len(branches) != 2 {
		t.Fatalf("the merges of acme/repo-1 hold the commit %s under the branches %v; this test means nothing "+
			"unless two walks meet it", fixture.base2, branches)
	}

	listings := map[string]int{}
	for _, sent := range fixture.github.all() {
		if strings.Contains(sent.path, "/commits/") && strings.HasSuffix(sent.path, "/pulls") {
			listings[sent.path]++
		}
	}
	want := fmt.Sprintf("/repos/acme/repo-1/commits/%s/pulls", fixture.base2)
	if listings[want] != 1 {
		t.Errorf("the collector read the pull requests of the shared commit %d times, want once; it read %v",
			listings[want], listings)
	}

	diffs := map[string]int{}
	for _, argv := range fixture.gitCommands() {
		if gitSubcommand(argv) == "diff-tree" {
			diffs[argv[len(argv)-1]]++
		}
	}
	if diffs[fixture.base2] != 1 {
		t.Errorf("the collector ran `git diff-tree` of the shared commit %d times, want once; it ran %v",
			diffs[fixture.base2], diffs)
	}
}

// writtenMerges is the merges the collector wrote of the repository, by branch, each branch's in
// the order the file holds them.
func writtenMerges(t *testing.T, dir, repo string) []raw.RawMerge {
	t.Helper()
	var merges []raw.RawMerge
	for _, line := range rawLines(t, dir, filepath.Join(raw.RawMergesDir, repo+".jsonl")) {
		var merge raw.RawMerge
		if err := json.Unmarshal([]byte(line), &merge); err != nil {
			t.Fatalf("the merge line %s: %v", line, err)
		}
		merges = append(merges, merge)
	}
	slices.SortStableFunc(merges, func(a, b raw.RawMerge) int { return strings.Compare(a.Branch, b.Branch) })
	return merges
}
