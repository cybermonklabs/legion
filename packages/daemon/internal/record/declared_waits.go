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

func stepWorksBeside(issue Issue, waiting []Run) bool {
	return slices.ContainsFunc(issue.Running, func(step RunningStep) bool {
		if !issue.TakesWork(step) {
			return false
		}
		_, waits := RunOfStep(waiting, issue.Key, step)
		return !waits
	})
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
	standing := make(map[string]RunWait)
	for key, runs := range waiting {
		if !stepWorksBeside(byKey[key], runs) {
			standing[key] = *runs[0].Wait
		}
	}
	var released []string
	for _, issue := range issues {
		if _, waits := standing[issue.Key]; issue.ReleasedForWaitAt != nil && !waits {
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
		if run.Wait.SlotReleasedAt != nil && run.Wait.SlotReleasedAt.Equal(*issue.ReleasedForWaitAt) &&
			(run.Wait.EndedAt == nil || !run.Wait.EndedAt.Before(*issue.ReleasedForWaitAt)) {
			returns[issue.Key] = struct{}{}
		}
	}
	return standing, returns, nil
}
