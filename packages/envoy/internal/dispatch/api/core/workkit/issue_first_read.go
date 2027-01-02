package workkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

type FirstIssueRead struct {
	done, foldUnseen bool
	absent           map[string]bool
}

func (first *FirstIssueRead) Once(ctx context.Context, q wirekit.Queryer, writer IssueWriter, read *IssueWriteRead) error {
	if !first.done {
		if err := first.look(ctx, q, writer, *read); err != nil {
			return err
		}
	}
	read.Targets.Absent = first.absent
	read.ParentAbsent = first.absent[read.ParentKey]
	if read.Fold != nil {
		read.Fold.Unseen = first.foldUnseen
	}
	return nil
}

func (first *FirstIssueRead) look(ctx context.Context, q wirekit.Queryer, writer IssueWriter, read IssueWriteRead) error {
	if read.Fold != nil {
		sees, err := read.Fold.seesTarget(ctx, q, writer)
		if err != nil {
			return err
		}
		first.foldUnseen = !sees
	}
	keys := read.Targets.Targets
	if read.ParentKey != "" {
		keys = append([]string{read.ParentKey}, keys...)
	}
	named, err := ReadDependencyKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	first.absent = map[string]bool{}
	for _, issue := range named {
		if issue.project == "" {
			first.absent[issue.Key] = true
		}
	}
	first.done = true
	return nil
}
