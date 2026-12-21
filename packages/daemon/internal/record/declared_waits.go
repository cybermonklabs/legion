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
// fact's own transaction caused is recorded only when the fact settles (workflow's WaitReconciler).
// A declaration on one run cannot give back the slot while another open step still needs work.
// Only an issue whose open steps all have standing declarations enters DeclaredWaits; use its
// first step's declaration to describe the wait. An issue released for a wait that is no longer
// waiting can return as before, including when another step needs work while the declaration
// that released the issue still stands. Issues outside this admission pass read neither fact.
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
	type issuePlace struct {
		issue string
		place StepPlace
	}
	waitingRuns := make(map[issuePlace]*Run)
	for i := range open {
		run := &open[i]
		issue, ours := byKey[run.Ref.Issue()]
		if !ours || run.Wait == nil {
			continue
		}
		cause, err := WaitEndCause(ctx, store, tx, issue, *run)
		if err != nil {
			return nil, nil, err
		}
		if cause == "" {
			waitingRuns[issuePlace{issue.Key, run.Ref.Place()}] = run
		}
	}
	standing := make(map[string]RunWait)
	var released []string
	for _, issue := range issues {
		var first *RunWait
		if issue.Hold == nil && len(waitingRuns) > 0 {
			for _, step := range issue.Running {
				if step.Held {
					continue
				}
				at := step.At
				if at == (TaskPlace{}) {
					at = step.Place
				}
				waiting := waitingRuns[issuePlace{issue.Key, at.StepPlace(step.Task)}]
				// WaitingRuns and WaitEndCause give one valid open attempt and its declaring
				// claim at this place. An unstarted step has no matching attempt and needs its slot.
				if waiting == nil || waiting.Role != step.Role {
					first = nil
					break
				}
				if first == nil {
					first = waiting.Wait
				}
			}
		}
		if first != nil {
			standing[issue.Key] = *first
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
		if run.Wait.EndedAt == nil || !run.Wait.EndedAt.Before(*issue.ReleasedForWaitAt) {
			returns[issue.Key] = struct{}{}
		}
	}
	return standing, returns, nil
}
