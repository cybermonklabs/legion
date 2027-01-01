//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TableBlockOf(t *testing.T, blocks []model.ArtifactBlock) model.ArtifactBlock {
	t.Helper()
	for _, block := range blocks {
		if block.Type == "table" {
			return block
		}
	}
	t.Fatalf("blocks = %#v, want a table", blocks)
	return model.ArtifactBlock{}
}
