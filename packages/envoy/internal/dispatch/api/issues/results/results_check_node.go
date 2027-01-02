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

// resolveCheckNode resolves value, a check node's address, as ResolveCheckRows resolves a block id:
// the node must be a proposed or settled check of issueKey or of an issue above it that the caller
// sees, else the value is an unknown check. A node has no pin, no index and no document, so no
// other refusal of a block's resolve applies. The node is resolved in its accepted version.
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
	checkNodeResolved(ctx)
	return ResolvedCheck{
		CheckBlockRef:   CheckBlockRef{IssueKey: node.Issue, BlockID: node.Address()},
		checkResolution: checkNodeResolution(node),
	}, nil
}

// acceptedCheckNode reads the check node id in its accepted version; false where the store holds
// no check of that id or it is gone.
func acceptedCheckNode(ctx context.Context, q core.Queryer, id string) (checknodes.Node, bool, error) {
	nodes, err := checknodes.Read(ctx, q, []string{id})
	if err != nil {
		return checknodes.Node{}, false, err
	}
	node, held := nodes[id]
	return node, held && (node.State == graphstore.StateProposed || node.State == graphstore.StateSettled), nil
}

// checkNodeResolution is what a result records of a check node: the digest and revision of its
// accepted version, at check version 0, and the attributes its fields give, as a block's give its.
func checkNodeResolution(node checknodes.Node) checkResolution {
	return checkResolution{
		indexedCheck: indexedCheck{SHA256: node.Digest(), Revision: node.Revision},
		Attributes:   docs.CheckAttributesOfBlock(node.Block()),
	}
}

// lockedCheckNodeBasis reads the check node again under the owner locks: its accepted version, or
// the zero basis where it is gone, no check, or no check of the issue it was resolved on.
func lockedCheckNodeBasis(ctx context.Context, q core.Queryer, check CheckBlockRef) (indexedCheck, error) {
	id, _ := checknodes.ParseAddress(check.BlockID)
	node, held, err := acceptedCheckNode(ctx, q, id)
	if err != nil || !held || node.Issue != check.IssueKey {
		return indexedCheck{}, err
	}
	return checkNodeResolution(node).indexedCheck, nil
}
