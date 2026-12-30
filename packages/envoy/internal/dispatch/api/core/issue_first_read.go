package core

import "context"

type firstIssueRead struct {
	done, foldUnseen bool
	absent           map[string]bool
}

func (first *firstIssueRead) once(ctx context.Context, q Queryer, writer IssueWriter, read *issueWriteRead) error {
	if !first.done {
		if err := first.look(ctx, q, writer, *read); err != nil {
			return err
		}
	}
	read.targets.absent = first.absent
	read.parentAbsent = first.absent[read.parentKey]
	if read.fold != nil {
		read.fold.unseen = first.foldUnseen
	}
	return nil
}

func (first *firstIssueRead) look(ctx context.Context, q Queryer, writer IssueWriter, read issueWriteRead) error {
	if read.fold != nil {
		sees, err := read.fold.seesTarget(ctx, q, writer)
		if err != nil {
			return err
		}
		first.foldUnseen = !sees
	}
	keys := read.targets.targets
	if read.parentKey != "" {
		keys = append([]string{read.parentKey}, keys...)
	}
	named, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	first.absent = map[string]bool{}
	for _, issue := range named {
		if issue.project == "" {
			first.absent[issue.key] = true
		}
	}
	first.done = true
	return nil
}
