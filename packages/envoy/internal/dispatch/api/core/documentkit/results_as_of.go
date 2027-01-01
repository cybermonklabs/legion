package documentkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkapply"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func CheckBlocksOfTree(artifactID string, tree *pmdoc.Node, texts map[string]string, trees *texttrees.Reader) []displaymodel.CheckBlock {
	var checks []displaymodel.CheckBlock
	var typedTrees []TypedBlockTree
	visitTypedBlocks(tree, "check", texts, trees != nil, func(node *pmdoc.Node, _ string, tree TypedBlockTree) {
		check := docs.CheckBlockOf(node)
		check.ArtifactID, check.Text, check.Results = artifactID, blockWords(node), []displaymodel.CheckResult{}
		if check.When == docs.CheckWhenBeforeMerge {
			check.RequiredWords = checkapply.RequiredWords(node)
		}
		checks = append(checks, check)
		if trees != nil {
			typedTrees = append(typedTrees, tree)
		}
	})
	for index, tree := range typedTrees {
		core.RegisterBlockTree(trees, pmdoc.DisplayLatest, &checks[index].TextTree, tree.markdown, tree.source)
	}
	return checks
}
