//go:build testhooks

package documentstest

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var OutsideSchemaCorruptions = slices.Concat(docs.OutsideSchemaCorruptionsForTest, []docs.OutsideSchemaCorruptionForTest{
	{Name: "a tree one level past the depth bound", Corrupt: apitest.AppendDeepChain(pmdoc.MaxTreeDepth + 1),
		Refusal: "a node 1001 levels deep; a document nests at most 1000 levels"},
	{Name: "a mark nested past the bound on text at the depth bound", Corrupt: func(ctx context.Context, database *store.Store, artifactID string) error {
		if err := apitest.AppendDeepChain(pmdoc.MaxTreeDepth)(ctx, database, artifactID); err != nil {
			return err
		}
		return docs.AppendNestedLinkForTest(ctx, database, artifactID)
	}, Refusal: `mark "link" attribute "nested" nests more than 99 arrays and objects`},
})
