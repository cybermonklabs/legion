//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	ItemsUnderTheBlockBound = 1_998
	ItemsOverTheBlockBound  = 2_000
	BlocksOverTheBound      = ItemsOverTheBlockBound + 1
)

func DeferralList(items int, target string) string {
	var body strings.Builder
	for item := 1; item < items; item++ {
		body.WriteString("- x\n")
	}
	body.WriteString("- Last " + target + "\n")
	return body.String()
}

func BlockIndexVersion(t *testing.T, database *store.Store, artifactID string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the block index version of %s: %v", artifactID, err)
	}
	return version
}
