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

func addsWorkingStepWait(issue Issue, waiting []Run, run Run) bool {
	return slices.ContainsFunc(issue.Running, func(step RunningStep) bool {
		if !issue.TakesWork(step) {
			return false
		}
		if _, matches := RunOfStep([]Run{run}, issue.Key, step); !matches {
			return false
		}
		_, waits := RunOfStep(waiting, issue.Key, step)
		return !waits
	})
}

func (f *LineFacts) readDeclaredWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) error {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return err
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
			return err
		}
		for _, issue := range retros {
			byKey[issue.Key] = issue
		}
	}
	open = slices.DeleteFunc(open, func(run Run) bool {
		issue, ours := byKey[run.Ref.Issue()]
		return !ours || run.Wait == nil || run.Mark != RunOpen || run.Ref.Generation() != issue.Generation
	})
	f.WaitBlockers = make(map[string][]string, len(open))
	for _, run := range open {
		f.WaitBlockers[run.Ref.Issue()] = append(f.WaitBlockers[run.Ref.Issue()], run.Wait.Blockers...)
	}
	var state waitStateReader = store
	if len(open) > 1 {
		state, err = readWaitState(ctx, tx, project, open)
		if err != nil {
			return err
		}
	}
	waiting := make(map[string][]Run)
	blockerWaiters := make(map[string]bool)
	for _, run := range open {
		key := run.Ref.Issue()
		issue := byKey[key]
		waits := waiting[key]
		addsBlockerWaiter := len(run.Wait.Blockers) > 0 && !blockerWaiters[key]
		if len(waits) != 0 && !addsBlockerWaiter && !addsWorkingStepWait(issue, waits, run) {
			continue
		}
		cause, err := waitEndCause(ctx, state, tx, issue, run)
		if err != nil {
			return err
		}
		if cause != "" {
			continue
		}
		waiting[key] = append(waits, run)
		if addsBlockerWaiter {
			blockerWaiters[key] = true
			f.BlockerWaiters = append(f.BlockerWaiters, key)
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
	f.DeclaredWaits = standing
	f.DeclaredWaitReturns, err = store.DeclaredWaitReleases(ctx, tx, released)
	return err
}
