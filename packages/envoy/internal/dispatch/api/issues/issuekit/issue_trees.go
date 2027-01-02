package issuekit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func createTrees(parent string, blockers []string) treelocks.Write {
	trees := treelocks.Write{Named: treelocks.Named{Shared: blockers}, Creates: true, Walk: walkBlockers(blockers)}
	switch {
	case parent == "":
	case len(blockers) != 0:
		trees.Exclusive = []string{parent}
	default:
		trees.Shared = []string{parent}
	}
	return trees
}

// PlanTrees are the issue trees of a write of issue's plan, whose walk reads what the plan names.
func PlanTrees(issue string, walk func(context.Context, pgx.Tx, treelocks.Holder) error) treelocks.Write {
	return treelocks.Write{Named: treelocks.Named{Exclusive: []string{issue}}, Walk: walk}
}

// StatusChangeTrees are the issue trees of a state write that takes steps. It adds no edge, so it has
// no walk, and a write that changes no tree names none.
func StatusChangeTrees(ctx context.Context, q core.Queryer, steps []core.StatusChangeStep) (treelocks.Named, error) {
	var named treelocks.Named
	keys := make([]string, len(steps))
	for i, step := range steps {
		keys[i] = step.Key
	}
	rows, err := ReadIssueWriteRows(ctx, q, keys)
	if err != nil {
		return named, err
	}
	for _, step := range steps {
		row, found := rows[step.Key]
		if !found {
			continue
		}
		open := row.Status != "done" && !row.Closed
		if step.Reparent || step.StatusAfter != nil && StatusWriteLocksDependencies(row.Status, open, *step.StatusAfter) {
			named.Exclusive = append(named.Exclusive, step.Key)
		}
		if step.Reparent {
			named.NewRoots = append(named.NewRoots, step.Key)
		}
	}
	return named, nil
}

func issueTreesOf(key string, read core.IssueWriteRead, input core.UpdateIssueInput, changesGraph bool) (treelocks.Write, bool) {
	if !changesGraph && !read.SetsTreeFields() {
		return treelocks.Write{Named: treelocks.Named{Shared: []string{key}}}, input.CheckAdmission
	}
	write := treelocks.Write{Named: treelocks.Named{Exclusive: []string{key}}}
	switch {
	case read.Parent != nil:
		write.Exclusive = append(write.Exclusive, *read.Parent)
	case read.ParentProvided:
		write.NewRoots = []string{key}
	}
	if read.Parent != nil || read.Waits.Provided || read.ChangesBlockers {
		write.Walk = func(ctx context.Context, tx pgx.Tx, holder treelocks.Holder) error {
			return walkIssueWrite(ctx, tx, holder, key, read)
		}
	}
	return write, true
}

func walkIssueWrite(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, key string, read core.IssueWriteRead) error {
	sources := deliveriesOf(read.Targets.Targets)
	if read.Parent != nil {
		for _, path := range waitsOfParent(key, *read.Parent) {
			sources = append(sources, path.from)
		}
	}
	if read.Waits.Provided || len(read.BlockerRemoves) > 0 {
		held, err := legionkit.ReadAdmissionBlockerKeys(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := holder.Hold(ctx, slices.DeleteFunc(held, func(blocker string) bool {
			return !read.Waits.Provided && !slices.Contains(read.BlockerRemoves, blocker)
		})); err != nil {
			return err
		}
	}
	return workflowstore.NewDependencyGraph(tx, holder).ReadAll(ctx, sources, core.ParentDepthCap)
}
