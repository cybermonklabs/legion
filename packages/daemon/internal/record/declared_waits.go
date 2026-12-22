package record

import (
	"context"
	"maps"
	"slices"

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
// WaitReconciler). A declaration is its task's: an issue waits on its workers' declared waits only
// while no task of its plan is at work beside them (atWork), read in one statement for the issues
// that have a standing declaration (Store.PlansOf); an issue with no plan rows, whose one run is
// its work, waits while its declaration stands. A waiting issue keeps the first standing
// declaration of its own, whose text the line shows. The returns are read only where an issue a
// wait released does not wait on a declaration, from the latest runs of those issues
// (Store.Runs): one whose declaration at the issue's generation ended at or after the release, or
// has no recorded end, returns from that wait, so a task that goes to work again beside a standing
// declaration takes the issue's row back. An issue that is not among issues reads neither.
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
	waitingAt := make(map[string]map[StepPlace]struct{})
	for _, run := range open {
		issue, ours := byKey[run.Ref.Issue()]
		if !ours || run.Wait == nil {
			continue
		}
		cause, err := WaitEndCause(ctx, store, tx, issue, run)
		if err != nil {
			return nil, nil, err
		}
		if cause != "" {
			continue
		}
		if _, kept := standing[issue.Key]; !kept {
			standing[issue.Key] = *run.Wait
			waitingAt[issue.Key] = make(map[StepPlace]struct{})
		}
		waitingAt[issue.Key][run.Ref.Place()] = struct{}{}
	}
	plans, err := store.PlansOf(ctx, tx, slices.Sorted(maps.Keys(standing)))
	if err != nil {
		return nil, nil, err
	}
	for key, plan := range plans {
		if atWork(plan, waitingAt[key]) {
			delete(standing, key)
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

// atWork says whether a task of p is at work beside the runs at waiting, whose workers declared a
// wait: a running task (TaskRunning) whose step waits for nothing (StepWaitNone) and whose run at
// its place declared no wait. Its start, owed or delivered, needs the issue's admission slot, so
// no other task's wait gives the slot back. A task whose needs passed is no exception: the
// workflow writes it running in the transition that passed them (workflow's startReady), and one
// it leaves waiting cannot start. A task whose step waits for its agent, its join, an attestation
// or a verifying is at no work of its own: what it waits on holds the slot where that is at work.
// A held, passed, done or stopped task is at no work.
func atWork(p *StoredPlan, waiting map[StepPlace]struct{}) bool {
	for _, task := range p.Tasks {
		if task.State != TaskRunning || task.StepWait != StepWaitNone {
			continue
		}
		if _, waits := waiting[task.Place.StepPlace(task.Task)]; !waits {
			return true
		}
	}
	return false
}
