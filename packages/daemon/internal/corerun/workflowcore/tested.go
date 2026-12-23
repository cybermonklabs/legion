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

// testedAt names one tested head the testing move of a task reads: the task, the repository its
// states are keyed under, the head, and the serial the fence waits for.
type testedAt struct {
	task, repo, head string
	serial           int64
	pullHead         string
}

// tested is what the record holds of the issue's check states at each head a testing move reads
// (State.Tested): for a report that carries a serial (e's), the head that report tests on the task
// its step reads it on (workflow.ReportSiteOf), which that step writes onto the row; and for each
// task whose tester's report stands (workflow.StandingTester), its row's tested head. e's report
// comes first, so where it and a standing report name one task and head, the fence is read through
// e's serial: e's step replaces that row with e's report before it decides. Each is read under the
// key Dispatch keeps its states under (ghrepo.Renames.CanonicalKey of the task's pull request's
// repository, else the issue's), with the fence through the serial read from the serials the record
// holds (record.Store.StatesFenceReached), and each state's job's end read from its CI case
// (cicase.Ended), so the step reads no table and no CI case word.
func (c Core) tested(ctx context.Context, tx pgx.Tx, issue record.Issue, s workflow.State, e workflow.Event) ([]workflow.TestedStates, error) {
	var wants []testedAt
	if e.Kind == workflow.EventReport && e.Report.SerialKnown {
		if site, found := workflow.ReportSiteOf(s, e.Report); found {
			t := s.Tasks[site.Task]
			head := workflow.TestedHeadOf(t, e.Report)
			if head != "" {
				wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: head, serial: e.Report.Serial, pullHead: openHeadOf(t)})
			}
		}
	}
	for _, t := range s.Tasks {
		if row, _, ok := workflow.StandingTester(s, t); ok && row.TestedHead != "" {
			wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: row.TestedHead, serial: row.Serial, pullHead: openHeadOf(t)})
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
		if want.pullHead != "" && want.pullHead != want.head {
			atPull, err := c.store.HeadStates(ctx, tx, issue.Key, key, want.pullHead)
			if err != nil {
				return nil, err
			}
			for i, state := range ts.States {
				if pulled, ok := atPull.States[state.Check]; ok && state.CICase != "" && pulled.CICase != "" {
					ts.States[i] = workflow.CheckState{Check: state.Check, State: pulled.State, Reason: pulled.Reason, CICase: pulled.CICase,
						Ended: cicase.Ended(pulled.CICase)}
				}
			}
		}
		tested = append(tested, ts)
	}
	slices.SortFunc(tested, func(x, y workflow.TestedStates) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Head, y.Head))
	})
	return tested, nil
}

func openHeadOf(t workflow.Task) string {
	if t.PullState == workflow.PullRequestOpen {
		return t.PullHead
	}
	return ""
}

// repoOfTask is the repository the check states of t's tested head are published under: its own
// pull request's, else the issue's.
func repoOfTask(issue record.Issue, t workflow.Task) string {
	return cmp.Or(t.PullRepo, issue.Repo)
}
