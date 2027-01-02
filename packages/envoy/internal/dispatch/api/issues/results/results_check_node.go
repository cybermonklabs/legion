package results

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Node reports whether the check is a check node of a conversation tree, named by its address,
// and not a block of a Verification document.
func (c CheckBlockRef) Node() bool { return c.ArtifactID == "" }

func (s *Server) resolveCheckNode(ctx context.Context, q core.Queryer, issueKey string, caller core.ProjectTie, value string) (ResolvedCheck, error) {
	id, ok := checknodes.ParseAddress(value)
	if !ok {
		return ResolvedCheck{}, unknownCheck(value)
	}
	node, held, err := acceptedCheckNode(ctx, q, id)
	if err != nil {
		return ResolvedCheck{}, err
	}
	if !held {
		return ResolvedCheck{}, unknownCheck(value)
	}
	ancestors, err := refs.IssueAncestors(ctx, q, issueKey)
	if err != nil {
		return ResolvedCheck{}, err
	}
	if node.Issue != issueKey && !slices.Contains(ancestors, node.Issue) {
		return ResolvedCheck{}, unknownCheck(value)
	}
	if err := RefuseHiddenResultCheck(ctx, q, caller, node.Issue, value); err != nil {
		return ResolvedCheck{}, err
	}
	return ResolvedCheck{
		CheckBlockRef:   CheckBlockRef{IssueKey: node.Issue, BlockID: node.Address()},
		checkResolution: checkNodeResolution(node),
	}, nil
}

func acceptedCheckNode(ctx context.Context, q core.Queryer, id string) (checknodes.Node, bool, error) {
	nodes, err := checknodes.Read(ctx, q, []string{id})
	if err != nil {
		return checknodes.Node{}, false, err
	}
	node, held := nodes[id]
	return node, held && (node.State == graphstore.StateProposed || node.State == graphstore.StateSettled), nil
}

func checkNodeResolution(node checknodes.Node) checkResolution {
	return checkResolution{
		indexedCheck: indexedCheck{SHA256: node.Digest(), Revision: node.Revision},
		Attributes:   docs.CheckAttributesOfBlock(node.Block()),
	}
}

func lockedCheckNodeBasis(ctx context.Context, q core.Queryer, check CheckBlockRef) (indexedCheck, error) {
	id, _ := checknodes.ParseAddress(check.BlockID)
	node, held, err := acceptedCheckNode(ctx, q, id)
	if err != nil || !held || node.Issue != check.IssueKey {
		return indexedCheck{}, err
	}
	return checkNodeResolution(node).indexedCheck, nil
}
