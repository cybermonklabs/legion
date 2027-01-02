package documentkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func CheckBlocksOfTree(ctx context.Context, codec doctext.Codec, artifactID string, tree *pmdoc.Node, texts map[string]string, trees *texttrees.Reader) ([]displaymodel.CheckBlock, error) {
	var checks []displaymodel.CheckBlock
	var typedTrees []TypedBlockTree
	err := visitTypedBlocks(ctx, codec, artifactID, tree, "check", texts, trees != nil, func(node *pmdoc.Node, _ string, tree TypedBlockTree) {
		check := docs.CheckBlockOf(node)
		check.ArtifactID, check.Text, check.Results = artifactID, checkText(node), []displaymodel.CheckResult{}
		if check.When == docs.CheckWhenBeforeMerge {
			check.RequiredWords, check.Words = checkapply.RequiredWords(node), checkapply.Words(node)
		}
		checks = append(checks, check)
		if trees != nil {
			typedTrees = append(typedTrees, tree)
		}
	})
	if err != nil {
		return nil, err
	}
	for index, tree := range typedTrees {
		core.RegisterBlockTree(trees, pmdoc.DisplayLatest, &checks[index].TextTree, tree.markdown, tree.source)
	}
	return checks, nil
}
