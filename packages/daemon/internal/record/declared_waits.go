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
) (map[string]RunWait, map[string]struct{}, error) {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return nil, nil, err
	}
	waiting := make(map[string][]Run)
	for _, run := range open {
		issue, ours := byKey[run.Ref.Issue()]
		if !ours || run.Wait == nil {
			continue
		}
		cause, err := WaitEndCause(ctx, store, tx, issue, run)
		if err != nil {
			return nil, nil, err
		}
		if cause == "" {
			waiting[issue.Key] = append(waiting[issue.Key], run)
		}
	}
	standing := make(map[string]RunWait, len(waiting))
	var released []string
	for _, issue := range issues {
		runs := waiting[issue.Key]
		if len(runs) != 0 && !hasOtherTaskWork(issue, runs) {
			standing[issue.Key] = *runs[0].Wait
		} else if issue.ReleasedForWaitAt != nil {
			released = append(released, issue.Key)
		}
	}
	latest, err := store.Runs(ctx, tx, released)
	if err != nil {
		return nil, nil, err
	}
	returns := make(map[string]struct{})
	for _, run := range latest {
		issue := byKey[run.Ref.Issue()]
		if run.Wait == nil || run.Ref.Generation() != issue.Generation {
			continue
		}
		if run.Wait.EndedAt == nil && slices.ContainsFunc(waiting[issue.Key], func(standing Run) bool {
			return standing.Ref == run.Ref
		}) {
			continue
		}
		if run.Wait.EndedAt == nil || !run.Wait.EndedAt.Before(*issue.ReleasedForWaitAt) {
			returns[issue.Key] = struct{}{}
		}
	}
	return standing, returns, nil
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
