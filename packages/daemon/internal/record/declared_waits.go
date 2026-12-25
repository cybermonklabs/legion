package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

type StartedWait struct {
	Issues    []string
	WaitingOn string
}

func (w StartedWait) Waits() bool {
	return len(w.Issues) > 0 || w.WaitingOn != ""
}

func readDeclaredWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue,
) (map[string][]Run, error) {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	waiting := make(map[string][]Run)
	for _, run := range open {
		issue, ours := byKey[run.Ref.Issue()]
		if !ours || run.Wait == nil {
			continue
		}
		cause, err := WaitEndCause(ctx, store, tx, issue, run)
		if err != nil {
			return nil, err
		}
		if cause == "" {
			waiting[issue.Key] = append(waiting[issue.Key], run)
		}
	}
	for _, issue := range issues {
		if runs := waiting[issue.Key]; len(runs) != 0 && hasOtherTaskWork(issue, runs) {
			delete(waiting, issue.Key)
		}
	}
	return waiting, nil
}

func hasOtherTaskWork(issue Issue, waiting []Run) bool {
	if issue.Hold != nil {
		return false
	}
	for _, step := range issue.Running {
		if step.Held {
			continue
		}
		if _, waits := RunOfStep(waiting, issue.Key, step); waits {
			continue
		}
		if slices.ContainsFunc(waiting, func(run Run) bool { return run.Ref.Task().String() != step.Task }) {
			return true
		}
	}
	return false
}
