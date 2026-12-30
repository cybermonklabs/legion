package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func FindNodeUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, error) {
	ctx = refs.WithResultNodes(ctx)
	kind, address, ok := core.DecodeNodeAddress(id)
	if !ok {
		return model.GraphNode{}, core.NodeNotFound(key, id)
	}
	if kind == string(refs.ItemMessage) {
		ctx = refs.MessageUnderIssue(ctx, key)
	}
	node, found, err := core.NodeOf(ctx, q, who, key, kind, address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found || node.IssueKey == nil || *node.IssueKey != key {
		return model.GraphNode{}, core.NodeNotFound(key, id)
	}
	return node, nil
}

func owedDocuments(ctx context.Context, q store.Queryer, targets []refs.Target) ([]string, error) {
	documents := make([]string, 0, len(targets))
	for _, target := range targets {
		if document, _, addressed := strings.Cut(target.ID, "#"); addressed && !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	if len(documents) == 0 {
		return nil, nil
	}
	return refs.OwedDocuments(ctx, q, documents)
}
