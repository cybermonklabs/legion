//go:build !race

// The test is static: it compares two lists of anchors, so the race detector adds nothing to it.

package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/approvalreaders"
)

// approvalInventoryFile is packages/contracts/testdata/approval-readers.json from this package: the
// approval reader inventory, whose members packages/contracts/src/approval-readers.test.ts
// describes. Each path in it is relative to packages/.
var approvalInventoryFile = filepath.Join("..", "..", "..", "..", "contracts", "testdata", "approval-readers.json")

// TestTheApprovalReadersAnalyzersAnchorsAreTheInventorys holds approvalreaders.Anchors to the
// inventory's anchors of the envoy module's files (those whose path starts envoy/), each anchor
// as often in one as in the other. The code-rule analyzer approvalreaders holds each declaration
// of the module that holds model.ArtifactReview, and each file whose strings name
// artifact_reviews, to an anchor that stands in it, and fails on an anchor whose text its file
// does not hold; go vet gives it no file outside the module, so it reads the anchors from its own
// list. Another package's scans read the anchors of its files: a daemon file's in
// TestEveryDaemonFileThatDecodesAnApprovalIsInTheInventory (packages/daemon/internal/dispatch), a
// contracts file's in "every anchor of a contracts file cites text that file holds"
// (packages/contracts/src/approval-readers.test.ts), and one of a file under a tree of
// deployed_sources in the approval-readers test of the package that holds the tree, through
// deployedApprovalReaders (packages/envoy-client/test/approval-readers.ts).
func TestTheApprovalReadersAnalyzersAnchorsAreTheInventorys(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(approvalInventoryFile)
	if err != nil {
		t.Fatalf("read the inventory: %v", err)
	}
	var inventory struct {
		Readers []struct {
			ID      string     `json:"id"`
			Anchors [][]string `json:"anchors"`
		} `json:"readers"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		t.Fatalf("decode the inventory: %v", err)
	}
	var envoy []approvalreaders.Anchor
	for _, reader := range inventory.Readers {
		for _, anchor := range reader.Anchors {
			if len(anchor) != 2 {
				t.Fatalf("an anchor of entry %s of the inventory is not [file, text]: %q", reader.ID, anchor)
			}
			if strings.HasPrefix(anchor[0], "envoy/") {
				envoy = append(envoy, approvalreaders.Anchor{ID: reader.ID, File: anchor[0], Text: anchor[1]})
			}
		}
	}
	if len(envoy) == 0 {
		t.Fatalf("%s holds no anchor of an envoy file: point the test at the inventory", approvalInventoryFile)
	}
	if differences := anchorDifferences(envoy, approvalreaders.Anchors); len(differences) > 0 {
		t.Errorf("approvalreaders.Anchors (internal/lint/approvalreaders) is not the inventory's anchors of envoy files, so the analyzer holds the module to another list than %s:\n\t%s",
			approvalInventoryFile, strings.Join(differences, "\n\t"))
	}
	t.Logf("%d anchors of envoy files, the same in the inventory and in approvalreaders.Anchors", len(envoy))
}

// anchorDifferences names each anchor that inventory holds more often than census, or census more
// often than inventory, sorted.
func anchorDifferences(inventory, census []approvalreaders.Anchor) []string {
	counts := map[approvalreaders.Anchor]int{}
	for _, anchor := range inventory {
		counts[anchor]++
	}
	for _, anchor := range census {
		counts[anchor]--
	}
	var differences []string
	for anchor, count := range counts {
		switch {
		case count > 0:
			differences = append(differences, fmt.Sprintf("the inventory holds anchor %s %s %q %d time(s) more: add it to approvalreaders.Anchors", anchor.ID, anchor.File, anchor.Text, count))
		case count < 0:
			differences = append(differences, fmt.Sprintf("approvalreaders.Anchors holds anchor %s %s %q %d time(s) more than the inventory: take it off", anchor.ID, anchor.File, anchor.Text, -count))
		}
	}
	slices.Sort(differences)
	return differences
}

// TestTheAnchorComparisonSeesEachDifference is the comparison's control: a list that lacks an
// anchor of the inventory, holds one the inventory does not, or holds one twice differs, once for
// each, and the inventory's own anchors in another order do not.
func TestTheAnchorComparisonSeesEachDifference(t *testing.T) {
	t.Parallel()
	first := approvalreaders.Anchor{ID: "G1", File: "envoy/a.go", Text: "func a("}
	second := approvalreaders.Anchor{ID: "G2", File: "envoy/b.go", Text: "func b("}
	stray := approvalreaders.Anchor{ID: "G3", File: "envoy/c.go", Text: "func c("}
	inventory := []approvalreaders.Anchor{first, second}
	if got := anchorDifferences(inventory, []approvalreaders.Anchor{second, first}); len(got) != 0 {
		t.Errorf("the inventory's own anchors in another order differ: %q", got)
	}
	for _, census := range [][]approvalreaders.Anchor{
		{first},
		{first, second, stray},
		{first, second, second},
	} {
		if got := anchorDifferences(inventory, census); len(got) != 1 {
			t.Errorf("the comparison of %v with %v names %q, want one difference", inventory, census, got)
		}
	}
}
