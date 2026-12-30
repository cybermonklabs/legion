package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// issueTreesOf names the trees that the write of key locks. changes says whether the write can
// change what a reader of the wait graph reads of key; one that only reads it, for an admission,
// lets other readers go on.
func issueTreesOf(key string, read issueWriteRead, changes bool) treelocks.Write {
	if !changes {
		return treelocks.Write{Shared: []string{key}}
	}
	write := treelocks.Write{Exclusive: []string{key}}
	switch {
	case read.parent != nil:
		write.Exclusive = append(write.Exclusive, *read.parent)
	case read.parentProvided:
		write.NewRoots = []string{key}
	}
	if read.parent != nil || read.waits.Provided || read.changesBlockers {
		write.Walk = func(ctx context.Context, tx pgx.Tx, holder treelocks.Holder) error {
			return walkIssueWrite(ctx, tx, holder, key, read)
		}
	}
	return write
}

func walkIssueWrite(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, key string, read issueWriteRead) error {
	sources := deliveriesOf(read.targets.targets)
	if read.parent != nil {
		sources = append(sources,
			workflowstore.DependencyNode{Issue: key, Milestone: workflowstore.IssueClose},
			workflowstore.DependencyNode{Issue: *read.parent, Milestone: workflowstore.IssueStart})
	}
	if read.waits.Provided || len(read.blockerRemoves) > 0 {
		held, err := readAdmissionBlockerKeys(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := holder.Hold(ctx, slices.DeleteFunc(held, func(blocker string) bool {
			return !read.waits.Provided && !slices.Contains(read.blockerRemoves, blocker)
		})); err != nil {
			return err
		}
	}
	return workflowstore.NewDependencyGraph(tx, holder).ReadAll(ctx, sources, ParentDepthCap)
}
