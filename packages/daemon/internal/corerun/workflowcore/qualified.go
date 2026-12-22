package workflowcore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// qualified is each task of another issue's selected plan that a task of tasks needs, once each, as
// its own issue's state reads it: Core.task over that issue's plan at that issue's generation, read
// in tx, so the waiting issue judges the same rows the needed issue's own steps write. A need whose
// issue the record does not hold, whose issue has no plan at its generation, or whose plan holds no
// task at its block has no entry: the core reads it as not done.
func (c Core) qualified(ctx context.Context, tx pgx.Tx, issue record.Issue, tasks []workflow.Task) ([]workflow.QualifiedTask, error) {
	type source struct {
		issue  *record.Issue
		stored *record.StoredPlan
		lines  []line
	}
	var read []workflow.QualifiedTask
	sources := map[string]*source{}
	for _, t := range tasks {
		for _, ref := range t.Qualified {
			if slices.ContainsFunc(read, func(q workflow.QualifiedTask) bool { return q.Ref == ref }) {
				continue
			}
			src, ok := sources[ref.Issue]
			if !ok {
				src = &source{}
				sources[ref.Issue] = src
				other, err := c.store.Issue(ctx, tx, ref.Issue)
				if err != nil {
					return nil, err
				}
				if other != nil {
					if src.stored, err = c.store.Plan(ctx, tx, other.Key, other.Generation); err != nil {
						return nil, err
					}
					src.issue = other
				}
				if src.stored != nil {
					src.lines = linesOf(src.stored)
				}
			}
			i := slices.IndexFunc(src.lines, func(l line) bool {
				return l.task.Task == ref.Task && (ref.Block == "" || l.task.BlockID == ref.Block)
			})
			if i < 0 {
				continue
			}
			need, err := c.task(ctx, tx, *src.issue, src.lines[i])
			if err != nil {
				return nil, err
			}
			pr, err := c.store.PullRequestRowOfTask(ctx, tx, src.lines[i].task.ID)
			if err != nil {
				return nil, err
			}
			q := workflow.QualifiedTask{Ref: ref, Task: need, Attests: src.stored.TaskAttestations,
				SameRepository: sameRepository(issue, *src.issue)}
			if pr != nil && pr.State == record.PullRequestMerged && !pr.MergedIntoIssueBase {
				q.MainRevision = pr.MergeSHA
			}
			read = append(read, q)
		}
	}
	return read, nil
}

// sameRepository says whether a and b record one GitHub repository, as GitHub compares names: without
// regard to letter case.
func sameRepository(a, b record.Issue) bool {
	ra, errA := a.Repository()
	rb, errB := b.Repository()
	return errA == nil && errB == nil && strings.EqualFold(ra.String(), rb.String())
}
