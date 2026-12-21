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

// readDeclaredWaits is the two declared-wait facts of one admission pass over issues
// (LineFacts.DeclaredWaits, LineFacts.DeclaredWaitReturns). The declarations with no recorded end
// are one read of the project's (Store.WaitingRuns), each judged by WaitEndCause, since an end the
// fact's own transaction caused is recorded only when the fact settles (workflow's
// WaitReconciler); an issue keeps the first declaration of its own that stands. The returns are
// read only where an issue a wait released has no standing declaration, from the latest runs of
// those issues (Store.Runs): one whose declaration at the issue's generation ended at or after
// the release, or has no recorded end and no longer stands, returns from that wait. An issue
// that is not among issues reads neither.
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
