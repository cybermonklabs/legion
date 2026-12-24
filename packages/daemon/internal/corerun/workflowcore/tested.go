package workflowcore

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type testedAt struct {
	task, repo, head string
	serial           int64
}

func (c Core) tested(ctx context.Context, tx pgx.Tx, issue record.Issue, s workflow.State, e workflow.Event) ([]workflow.TestedStates, error) {
	var wants []testedAt
	if e.Kind == workflow.EventReport && e.Report.SerialKnown {
		if site, found := workflow.ReportSiteOf(s, e.Report); found {
			t := s.Tasks[site.Task]
			head := workflow.TestedHeadOf(t, e.Report)
			if head != "" {
				wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: head, serial: e.Report.Serial})
			}
		}
	}
	for _, t := range s.Tasks {
		if row, _, ok := workflow.StandingTester(s, t); ok && row.TestedHead != "" {
			wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: row.TestedHead, serial: row.Serial})
		}
	}
	for _, row := range workflow.LateTesters(s) {
		if i := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == row.Task }); i >= 0 {
			wants = append(wants, testedAt{task: row.Task, repo: repoOfTask(issue, s.Tasks[i]), head: row.TestedHead, serial: row.Serial})
		}
	}
	renames := c.flow.RepositoryRenames()
	var tested []workflow.TestedStates
	for _, want := range wants {
		if slices.ContainsFunc(tested, func(ts workflow.TestedStates) bool { return ts.Task == want.task && ts.Head == want.head }) {
			continue
		}
		key := renames.CanonicalKey(want.repo)
		held, err := c.store.HeadStates(ctx, tx, issue.Key, key, want.head)
		if err != nil {
			return nil, err
		}
		reached, err := c.store.StatesFenceReached(ctx, tx, issue.Key, want.serial)
		if err != nil {
			return nil, err
		}
		ts := workflow.TestedStates{Task: want.task, Repo: key, Head: want.head, FenceReached: reached, SetKnown: held.Checks != nil,
			Checks: slices.Clone(held.Checks)}
		for check, state := range held.States {
			ts.States = append(ts.States, workflow.CheckState{Check: check, State: state.State, Reason: state.Reason, CICase: state.CICase,
				Ended: state.CICase != "" && cicase.Ended(state.CICase)})
		}
		slices.SortFunc(ts.States, func(x, y workflow.CheckState) int { return cmp.Compare(x.Check, y.Check) })
		tested = append(tested, ts)
	}
	slices.SortFunc(tested, func(x, y workflow.TestedStates) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Head, y.Head))
	})
	return tested, nil
}

func repoOfTask(issue record.Issue, t workflow.Task) string {
	return cmp.Or(t.PullRepo, issue.Repo)
}
