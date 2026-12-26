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
	byKey := make(map[string]*Issue, len(issues))
	for i := range issues {
		byKey[issues[i].Key] = &issues[i]
	}
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return nil, nil, err
	}
	open = slices.DeleteFunc(open, func(run Run) bool {
		issue := byKey[run.Ref.Issue()]
		return issue == nil || run.Wait == nil || run.Mark != RunOpen || run.Ref.Generation() != issue.Generation
	})
	standing := make(map[string]RunWait)
	if len(open) == 1 {
		run := &open[0]
		key := run.Ref.Issue()
		cause, err := WaitEndCause(ctx, store, tx, *byKey[key], *run)
		if err != nil {
			return nil, nil, err
		}
		if cause == "" {
			standing[key] = *run.Wait
		}
	} else if len(open) > 1 {
		causes, err := store.WaitEndCauses(ctx, tx, project, open)
		if err != nil {
			return nil, nil, err
		}
		for i := range open {
			run := &open[i]
			key := run.Ref.Issue()
			if _, kept := standing[key]; !kept && causes[run.Ref] == "" {
				standing[key] = *run.Wait
			}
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
		if run.Wait.EndedAt == nil || !run.Wait.EndedAt.Before(*issue.ReleasedForWaitAt) {
			returns[issue.Key] = struct{}{}
		}
	}
	return standing, returns, nil
}
