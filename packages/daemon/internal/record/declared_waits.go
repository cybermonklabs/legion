package record

import (
	"context"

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
	var missing []string
	for _, run := range open {
		if _, live := byKey[run.Ref.Issue()]; !live && run.Ref.Kind() == PlaceRetro && run.Wait != nil && len(run.Wait.Blockers) > 0 {
			missing = append(missing, run.Ref.Issue())
		}
	}
	if len(missing) != 0 {
		retros, err := store.IssuesOf(ctx, tx, project, missing)
		if err != nil {
			return nil, nil, err
		}
		for _, issue := range retros {
			byKey[issue.Key] = issue
		}
	}
	standing := make(map[string]RunWait)
	for _, run := range open {
		issue, ours := byKey[run.Ref.Issue()]
		if !ours || run.Wait == nil {
			continue
		}
		if _, kept := standing[issue.Key]; kept {
			continue
		}
		cause, err := WaitEndCause(ctx, store, tx, issue, run)
		if err != nil {
			return nil, nil, err
		}
		if cause == "" {
			standing[issue.Key] = *run.Wait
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
