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
}

// tested is what the record holds of the issue's check states at each head a testing move reads
// (State.Tested): for each task whose tester's row waits on the check states (a completed row at a
// step of testing that holds a serial and no verdict), its row's tested head; and for a report that
// carries a serial (e's), the head that report tests, which its own step writes onto the row. Each
// is read under the key Dispatch keeps its states under (ghrepo.Renames.CanonicalKey of the task's
// pull request's repository, else the issue's), with the fence through the serial read from the
// serials the record holds (record.Store.StatesFenceReached), and each state's job's end read from
// its CI case (cicase.Ended), so the step reads no table and no CI case word.
func (c Core) tested(ctx context.Context, tx pgx.Tx, issue record.Issue, s workflow.State, e workflow.Event) ([]workflow.TestedStates, error) {
	var wants []testedAt
	for _, t := range s.Tasks {
		if row, ok := waitingRow(s, t); ok && row.TestedHead != "" {
			wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: row.TestedHead, serial: row.Serial})
		}
	}
	if e.Kind == workflow.EventReport && e.Report.SerialKnown {
		if ti := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == reportTask(s, e.Report) }); ti >= 0 {
			t := s.Tasks[ti]
			head := workflow.TestedHeadOf(t, e.Report)
			if head != "" {
				wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: head, serial: e.Report.Serial})
			}
		}
	}
	if s.LeavesCI {
		for _, t := range s.Tasks {
			if head := workflow.CIHead(t); head != "" && (t.State == workflow.TaskRunning || t.State == workflow.TaskPassed) {
				wants = append(wants, testedAt{task: t.ID, repo: repoOfTask(issue, t), head: head})
			}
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
		reached := true
		if want.serial != 0 {
			reached, err = c.store.StatesFenceReached(ctx, tx, issue.Key, want.serial)
			if err != nil {
				return nil, err
			}
		}
		ts := workflow.TestedStates{Task: want.task, Repo: key, Head: want.head, FenceReached: reached, SetKnown: held.Checks != nil,
			Checks: slices.Clone(held.Checks)}
		for check, state := range held.States {
			ts.States = append(ts.States, workflow.CheckState{Check: check, State: state.State, Reason: state.Reason, CICase: state.CICase,
				Ended: state.CICase != "" && cicase.Ended(state.CICase), Seq: state.Seq})
		}
		slices.SortFunc(ts.States, func(x, y workflow.CheckState) int { return cmp.Compare(x.Check, y.Check) })
		tested = append(tested, ts)
	}
	slices.SortFunc(tested, func(x, y workflow.TestedStates) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Head, y.Head))
	})
	return tested, nil
}

// waitingRow is the row of the step t stands at where it is a step of testing whose completed row
// holds a serial and no verdict: the row the core's testing move decides by.
func waitingRow(s workflow.State, t workflow.Task) (workflow.Row, bool) {
	if t.At < 1 || t.At > int64(len(t.Line)) || t.State != workflow.TaskRunning {
		return workflow.Row{}, false
	}
	step := t.Line[t.At-1]
	if step.Phase != workflow.Testing {
		return workflow.Row{}, false
	}
	for _, row := range s.Rows {
		if row.Task == t.ID && row.Place == t.At && row.Role == step.Role {
			return row, row.Completed != 0 && row.SerialKnown && row.Verdict == ""
		}
	}
	return workflow.Row{}, false
}

// repoOfTask is the repository the check states of t's tested head are published under: its own
// pull request's, else the issue's.
func repoOfTask(issue record.Issue, t workflow.Task) string {
	return cmp.Or(t.PullRepo, issue.Repo)
}
