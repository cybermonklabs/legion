package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func graphCheckAddress(value string) (string, bool) {
	ref, ok := text.ParseRef(value, text.Origins{})
	return ref.ID, ok && ref.Kind == graphstore.KindCheck && value == refs.StoreRef(ref.Kind, ref.ID)
}

func graphResultCheck(ctx context.Context, q queryer, caller, id string, scope []string) (resolvedCheck, error) {
	address := refs.StoreRef(graphstore.KindCheck, id)
	readCtx, err := freshResultViewer(ctx, q)
	if err != nil {
		return resolvedCheck{}, err
	}
	node, found, err := refs.Node(readCtx, q, resultGraphReader(readCtx), graphstore.KindCheck, id, true)
	if err != nil {
		return resolvedCheck{}, err
	}
	if !found || node.IssueKey == nil || node.State == graphstore.StateGone || !slices.Contains(scope, *node.IssueKey) {
		return resolvedCheck{}, unknownCheck(address)
	}
	if err := refuseHiddenResultCheck(readCtx, q, caller, *node.IssueKey, address); err != nil {
		return resolvedCheck{}, err
	}
	check, err := graphCheckForResults(node)
	if err != nil {
		return resolvedCheck{}, err
	}
	return resolvedCheck{
		checkBlockRef: checkBlockRef{IssueKey: *node.IssueKey, BlockID: id},
		checkResolution: checkResolution{
			indexedCheck: indexedCheck{SHA256: check.SHA256, revision: node.Revision},
			Attributes:   docs.CheckAttributesOfBlock(check),
		},
	}, nil
}

func resultGraphReader(ctx context.Context) model.Actor {
	reader := model.Actor{}
	if viewer, held := viewerFrom(ctx); held {
		reader.Viewer = &viewer
	}
	return reader
}

func graphCheckForResults(node model.GraphNode) (displaymodel.CheckBlock, error) {
	check := displaymodel.CheckBlock{
		BlockID: node.ID, Ref: node.Ref, IssueKey: deref(node.IssueKey), Text: node.Text,
		When: node.Fields["when"], Surface: node.Fields["surface"], Run: node.Fields["run"],
		NegativeControl: node.Fields["negative_control"], Serves: node.Serves,
		CICheck: node.Fields["ci_check"], CIRepo: node.Fields["ci_repo"],
		Subject: node.Fields["subject"], Program: node.Fields["program"],
	}
	if check.When == "" {
		check.When = docs.CheckWhenBeforeMerge
	}
	if branches := node.Fields["branches"]; branches != "" {
		if err := json.Unmarshal([]byte(branches), &check.Branches); err != nil {
			return displaymodel.CheckBlock{}, fmt.Errorf("decode check %s branches: %w", node.Ref, err)
		}
	}
	definition, err := json.Marshal(struct {
		Text, Surface, Revision string
		Attributes              docs.CheckAttributes
		Branches                []string
	}{check.Text, check.Surface, node.Revision, docs.CheckAttributesOfBlock(check), check.Branches})
	if err != nil {
		return displaymodel.CheckBlock{}, err
	}
	check.SHA256 = fmt.Sprintf("%x", sha256.Sum256(definition))
	check.RemovedServes = node.RemovedServes
	check.Parent = node.Parent
	check.State = node.State
	return check, nil
}

func graphChecksForResults(ctx context.Context, q queryer, issue string) ([]displaymodel.CheckBlock, error) {
	nodes, err := refs.ConversationProjection(ctx, q, resultGraphReader(ctx), issue, graphstore.KindCheck)
	if err != nil {
		return nil, err
	}
	checks := make([]displaymodel.CheckBlock, 0, len(nodes))
	for _, node := range nodes {
		check, err := graphCheckForResults(node.GraphNode)
		if err != nil {
			return nil, err
		}
		for _, requirement := range node.Requirements {
			check.Requirements = append(check.Requirements, displaymodel.ServedRequirement{
				Ref: refs.StoreRef(graphstore.KindRequirement, requirement.ID), Text: requirement.Text, Removed: requirement.Removed,
			})
		}
		checks = append(checks, check)
	}
	return checks, nil
}
