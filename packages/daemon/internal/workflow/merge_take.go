package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) TakeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task, repo string, number int, final bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	pr, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil {
		return err
	}
	if pr == nil {
		return fmt.Errorf("apply merge of %s#%d to %s task %q: the pull request is not recorded", repo, number, issue.Key, task)
	}
	newest, err := e.newestMergeOfRun(ctx, tx, s.issue, nil)
	if err != nil {
		return err
	}
	if newest == nil {
		newest = pr
	}
	if err := e.completeSnapshotFromRow(ctx, tx, &s.issue, newest); err != nil {
		return err
	}
	if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *newest, pr.Linked && pr.Task == ""); err != nil {
		return err
	}
	place, _ := s.walk.PlaceOf(phase.Merging)
	entering := s.walk.Place != place
	if entering {
		if _, err := e.followsSignOff(ctx, tx, s, phase.Merging); err != nil {
			return err
		}
	}
	s.walk.Place, s.walk.State = place, record.TaskRunning
	if entering {
		step, ok := stepAt(s.walk, s.issue, placeNamed(place, phase.Merging))
		if ok {
			latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
			if err != nil {
				return err
			}
			if err := e.recordMadeMerge(ctx, tx, s.issue, step, latest, ran, pr.HeadSHA, pr); err != nil {
				return err
			}
		}
		if s.walk.RetroBesideMerge {
			if err := e.giveRetroBesideMerge(ctx, tx, s, pr, true); err != nil {
				return err
			}
		}
	}
	if final {
		return e.arriveMergedVerifying(ctx, tx, &s, place, pr)
	}
	merger, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleMerger)
	if err != nil {
		return err
	}
	if !merger.Completed() {
		run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleMerger)
		if err != nil {
			return err
		}
		_, given := run.GivenFor(s.issue.Generation)
		s.issue.MergerCompletionOwed = s.issue.MergerCompletionOwed || given
	}
	if binding := s.issue.LiveSlotBinding(); binding != nil && binding.Task == task {
		if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
			return err
		}
	}
	_, written, err := e.arrive(ctx, tx, &s, TriggerPullRequestMerged, phase.Done, place, record.PhaseRow{}, pr, "")
	if err != nil {
		return err
	}
	if e.checkRole() != "" {
		if err := e.openCheck(ctx, tx, written, e.mergeOf(written, *pr), false); err != nil {
			return err
		}
	}
	return e.queueMovedNews(ctx, tx, written)
}

func (e *Engine) EnterMergedVerification(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.arriveMergedVerifying(ctx, tx, &s, s.walk.Place, nil)
}

// arriveMergedVerifying moves a merged issue to verifying. The merge frees the issue's admission
// slot, and it marks the merger's completion owed when the merger's entry run holds a task and the
// merger has not completed: the defect call and the merger's unread completion read that mark.
func (e *Engine) arriveMergedVerifying(ctx context.Context, tx pgx.Tx, s *TaskScope, place record.TaskPlace, pr *record.PullRequest) error {
	if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
		return err
	}
	merger, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleMerger)
	if err != nil {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleMerger)
	if err != nil {
		return err
	}
	s.issue.MergerCompletionOwed = s.issue.MergerCompletionOwed || entry.Entry.Task != "" && !merger.Completed()
	_, _, err = e.arrive(ctx, tx, s, TriggerPullRequestMerged, phase.Verifying, place, record.PhaseRow{}, pr, "")
	return err
}

func (e *Engine) completeSnapshotFromRow(ctx context.Context, tx pgx.Tx, issue *record.Issue, pr *record.PullRequest) error {
	if !record.IssueMerged(pr) || issue.Merge.Complete() || (issue.Merge.Merged() && !e.snapshotNames(*issue, pr.Repo, pr.Number)) {
		return nil
	}
	merge, written, err := e.store.CompleteMergeSnapshot(ctx, tx, issue.Key, pr.MergeSnapshot())
	if err != nil || !written {
		return err
	}
	issue.Merge = merge
	e.logOnCommit(ctx, "workflow: an incomplete merge snapshot is completed from its merged pull request's row", "issue", issue.Key,
		"pullRequest", merge.Number, "head", merge.Head, "mergeCommit", merge.SHA, "base", merge.Base, "repo", merge.Repo)
	return e.deliveryOfRun(ctx, tx, *issue, merge, nil)
}
