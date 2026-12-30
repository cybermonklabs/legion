package core

import (
	"context"
	"errors"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func assertNoWaitPath(ctx context.Context, tx pgx.Tx, from []workflowstore.DependencyNode, goal workflowstore.DependencyNode) error {
	if len(from) == 0 {
		return nil
	}
	var path []workflowstore.DependencyNode
	err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		var err error
		path, err = workflowstore.NewDependencyGraph(q).Path(ctx, from, goal, ParentDepthCap)
		return err
	})
	if errors.Is(err, workflowstore.ErrDependencyPathDepth) {
		return Errorf(apicode.DependencyCycle, "the dependency graph is deeper than %d links", ParentDepthCap)
	}
	if err != nil || len(path) == 0 {
		return err
	}
	if slices.ContainsFunc(path, func(node workflowstore.DependencyNode) bool { return node.TaskKey != "" }) {
		return Errorf(apicode.DependencyCycle, "%s would wait on itself through issue and plan dependencies", goal.Issue)
	}
	return Errorf(apicode.DependencyCycle, "%s would wait on itself through blocked_by and parent links", goal.Issue)
}
