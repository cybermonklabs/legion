package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ClearGeneration clears the work-start receipt for a fresh design without dropping approval evidence.
func (e *Engine) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.clearGeneration(ctx, tx, issue, e.store.ClearGeneration)
}

func (e *Engine) clearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue,
	clear func(context.Context, pgx.Tx, record.Issue, record.KeptForget) error,
) error {
	if err := clear(ctx, tx, issue, e.forgetSuperseded); err != nil {
		return err
	}
	if err := e.rereadLinks(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	return nil
}

// ClearTreeGeneration clears the run facts of every issue of a re-admitted tree.
func (e *Engine) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, now time.Time) error {
	if err := e.store.ClearTreeGeneration(ctx, tx, tree, generation, e.forgetSuperseded); err != nil {
		return err
	}
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	var open *bool
	var readOpening bool
	for _, member := range members {
		if member.DispatchStatus != record.DoneStatus {
			if !readOpening {
				open, err = record.ReadDesignOpening(ctx, tx, member.Project, tree)
				if err != nil {
					return fmt.Errorf("read the design opening of %s: %w", tree, err)
				}
				readOpening = true
			}
			if err := e.store.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: member.Key, Open: open}, now); err != nil {
				return fmt.Errorf("publish cleared gate of %s: %w", member.Key, err)
			}
		}
		if err := e.rereadLinks(ctx, tx, member.Key); err != nil {
			return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
		}
	}
	return nil
}

// rereadLinks queues, in the transaction of the clear of issue's generation (ClearGeneration,
// ClearTreeGeneration, and the start of a next change: StartNextChange), the read of each pull
// request issue links (record.PullRequestLinkRead), in its own repository, marked as the clear's
// read (record.PullRequestLinkRead.Cleared): the clear deletes the row of each linked pull request
// that merged or closed in the old run and keeps its link (dispatch://INFRA-5910 decision 23), and
// a link whose pull request the record holds no row of is a read still owed, which holds the close
// (setHolds). The read records the pull request only where GitHub shows it open, for the new run
// (pullRequestLinkRead, D3): one reopened since the clear joins the new run's set, and a merge or a
// close the clear deleted is the earlier run's and does not come back, so no leave of the new run
// opens the check of a merge of the old one. Such a read records nothing of its pull request and
// marks the link read (record.PullRequestLink.ClearedRead), so a link whose pull request merged or
// closed in an earlier run holds nothing of the next run's close. A link refused as a fork's or
// another issue's is read again by nothing, since its read records nothing (it stays refused); one
// held refused as unserved or unreadable is read again, as at each change of the issue's links.
func (e *Engine) rereadLinks(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused.OutOfSet() {
			continue
		}
		if err := e.enqueue(ctx, tx, issue, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number, Cleared: true}); err != nil {
			return err
		}
	}
	return nil
}

// A generation clear can remove obsolete decisions even when there is no architect to tell.
func (e *Engine) forgetSuperseded(ctx context.Context, tx pgx.Tx, tree string, owed record.KeptDecisions,
	queued []record.QueuedChanges) error {
	if _, _, err := ForgetSuperseded(ctx, tx, e.store, e.cfg.Steps, tree, owed); err != nil {
		return err
	}
	return e.dropSupersededChanges(ctx, tx, tree, queued)
}

// A delivery that already checked the notice may still publish it, as it would
// if the approval committed after its read.
func (e *Engine) dropSupersededChanges(ctx context.Context, tx pgx.Tx, tree string, queued []record.QueuedChanges) error {
	if len(queued) == 0 {
		return nil
	}
	var issues []string
	for _, request := range queued {
		if !slices.Contains(issues, request.Issue) {
			issues = append(issues, request.Issue)
		}
	}
	gates, err := e.store.Gates(ctx, tx, issues)
	if err != nil {
		return err
	}
	var spent []int64
	for _, request := range queued {
		superseded, err := CurrentNoticeSuperseded(ctx, tx, e.store, gates[request.Issue], e.cfg.Steps, request.Issue, request.Notice,
			record.DecisionDesignChangesRequested)
		if err != nil {
			return err
		}
		if superseded == nil {
			continue
		}
		spent = append(spent, request.Row)
		e.logOnCommit(ctx, "workflow: a queued changes request finished unpublished at its generation's clear: "+
			"the person's approval followed it", "row", request.Row, "kind", request.Kind,
			"issue", request.Issue, "root", tree, "ref", request.Notice.Ref,
			"version", request.Notice.Version, "approved", superseded.By.Version)
	}
	if len(spent) == 0 {
		return nil
	}
	return e.store.DropOutboxRows(ctx, tx, spent)
}
