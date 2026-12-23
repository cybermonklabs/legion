package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ClearGeneration empties the facts one generation of issue owns (record.Store.ClearGeneration):
// a merged or closed pull request, the last generation's reading of a still-open one, its design
// gates, and each role's handoff, review rounds, verdict and summary. If the clear deletes gate
// rows of issue, the empty set of design-gate documents is queued for it, due at now
// (publishEmptied). issue is the record as tx holds it.
//
// It and ClearTreeGeneration are the only callers that clear a generation: one issue's, for an
// adopted member and a re-entered child, or a whole tree's, for a re-admitted root. The record
// owns the statements, and each takes the one forget as an input it requires (forgetSuperseded),
// which it runs over every decision kept on a cleared issue and every changes request the outbox
// holds on one while the issue's gates still stand, so each one that is no longer the person's
// word is deleted before the clear deletes the gate that records what took its place. Asked after
// the clear, a gate that is gone or new would make the decision read as the person's word again: a
// person who requested changes and then approved the latest version as their hand-over would send
// the new architect, or the controller, to revise the spec they approved. That holds as much for a
// request still queued, for the tree's architect while its pod is released or relaunching or for
// the controller while no session holds its claim, as for a kept one: its delivery asks the gates
// as they stand when it runs (the daemon's readNoticeTree and controllerNotice).
func (e *Engine) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue, now time.Time) error {
	emptied, err := e.store.ClearGeneration(ctx, tx, issue, e.forgetSuperseded)
	if err != nil {
		return err
	}
	if err := e.publishEmptied(ctx, tx, emptied, now); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	if err := e.rereadLinks(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	return nil
}

// ClearTreeGeneration empties them for every issue of tree, and forgets first as ClearGeneration
// says. A root set back to todo starts a new generation of the whole tree, and its children
// carried the old one's pull request, gate and handoffs into it — a child re-entered at the new
// generation read a handoff of the last. generation is the generation the root, tree, leaves
// (record.Store.ClearTreeGeneration).
func (e *Engine) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, now time.Time) error {
	emptied, err := e.store.ClearTreeGeneration(ctx, tx, tree, generation, e.forgetSuperseded)
	if err != nil {
		return err
	}
	if err := e.publishEmptied(ctx, tx, emptied, now); err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	for _, member := range members {
		if member.DispatchStatus != record.DoneStatus {
			if err := record.QueueGatePublication(ctx, e.store, tx, e.cfg.Steps, member, now); err != nil {
				return fmt.Errorf("publish cleared gate of %s: %w", member.Key, err)
			}
		}
		if err := e.rereadLinks(ctx, tx, member.Key); err != nil {
			return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
		}
	}
	return nil
}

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

func (e *Engine) forgetSuperseded(ctx context.Context, tx pgx.Tx, tree string, owed record.KeptDecisions,
	queued []record.QueuedChanges) error {
	if _, err := ForgetSuperseded(ctx, tx, e.store, e.cfg.Steps, tree, owed); err != nil {
		return err
	}
	return e.dropSupersededChanges(ctx, tx, tree, queued)
}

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
		superseded := NoticeSuperseded(gates[request.Issue], e.cfg.Steps, request.Issue, request.Notice,
			record.DecisionDesignChangesRequested)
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

func (e *Engine) publishEmptied(ctx context.Context, tx pgx.Tx, emptied []string, now time.Time) error {
	for _, issue := range emptied {
		row, err := e.store.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if row == nil {
			continue
		}
		if err := record.QueueGatePublication(ctx, e.store, tx, e.cfg.Steps, *row, now); err != nil {
			return err
		}
	}
	return nil
}
