package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// StartedWait is what a started issue waits on and gives its admission slot back for
// (blockers.waitsOf, LineFacts.Waits): the Dispatch issues, by key, and the text of its worker's
// declared wait (LineFacts.DeclaredWaits). The declared wait names no issue, so it is held apart
// from Issues, which every reader of a wait's issues reads as keys.
type StartedWait struct {
	Issues    []string
	WaitingOn string
}

// Waits says whether w names any wait at all.
func (w StartedWait) Waits() bool {
	return len(w.Issues) > 0 || w.WaitingOn != ""
}

// readDeclaredWaits keeps the first declaration of each issue that still stands.
// It judges each open declaration by WaitEndCause because a fact can end a wait before
// its settlement records that end (workflow's WaitReconciler).
func readDeclaredWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue) (map[string]RunWait, error) {
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	if len(open) == 0 {
		return nil, nil
	}
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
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
			return nil, err
		}
		if cause == "" {
			standing[issue.Key] = *run.Wait
		}
	}
	return standing, nil
}
