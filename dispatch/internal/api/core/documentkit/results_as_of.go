package documentkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/checkapply"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func CheckBlocksOfTree(artifactID string, tree *pmdoc.Node, texts map[string]string, trees *texttrees.Reader) []displaymodel.CheckBlock {
	var checks []displaymodel.CheckBlock
	var typedTrees []TypedBlockTree
	visitTypedBlocks(tree, "check", texts, trees != nil, func(node *pmdoc.Node, _ string, tree TypedBlockTree) {
		check := docs.CheckBlockOf(node)
		check.ArtifactID, check.Text, check.Results = artifactID, checkText(node), []displaymodel.CheckResult{}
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
