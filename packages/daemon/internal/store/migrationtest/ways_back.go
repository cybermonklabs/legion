package migrationtest

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// WaysBackAsOne answers the ways back of versions, in that order, in the one transaction in which a
// rollback past all of them runs them.
func WaysBackAsOne(t *testing.T, versions ...int) string {
	t.Helper()
	blocks := []string{"begin;"}
	for _, version := range versions {
		block, err := migrations.WayBack(version)
		if err != nil {
			t.Fatalf("read the way back of %d: %v", version, err)
		}
		block, begins := strings.CutPrefix(strings.TrimSpace(block), "begin;")
		block, commits := strings.CutSuffix(block, "commit;")
		if !begins || !commits {
			t.Fatalf("the way back of %d is not one transaction", version)
		}
		blocks = append(blocks, block)
	}
	return strings.Join(append(blocks, "commit;"), "\n")
}
