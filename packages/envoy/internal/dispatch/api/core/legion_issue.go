package core

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// ReadLegionIssue reads the Legion state of an issue from content, as ReadLegionBoard does. Its runs_revision counts as the tables' owner
// on every pool, because a route and a live view have to give one reader the same number.
func (s *Server) ReadLegionIssue(ctx context.Context, content *store.Pool, key string, detail *model.Issue) (LegionIssueResponse, error) {
	tx, err := content.Snapshot(ctx)
	if err != nil {
		return LegionIssueResponse{}, err
	}
	defer tx.Rollback(ctx)
	if _, carried := ViewerFrom(ctx); carried {
		if ctx, _, err = SnapshotViewerOf(ctx, tx); err != nil {
			return LegionIssueResponse{}, err
		}
	}
	answer := LegionIssueResponse{Issue: key}
	if answer.Project, err = issues.ProjectOf(ctx, tx, key); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LegionIssueResponse{}, Errorf(apicode.NotFound, "not found")
		}
		return LegionIssueResponse{}, err
	}
	var current legion.IssueCurrent
	_, err = legion.GetSettings(ctx, tx, answer.Project)
	switch {
	case errors.Is(err, legion.ErrNoSettings):
	case err != nil:
		return LegionIssueResponse{}, err
	default:
		answer.Configured = true
		misses, err := CallerMissesProject(ctx, tx)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		viewer, _ := ViewerFrom(ctx)
		read, err := readDaemonRead(ctx, tx, answer.Project, viewer, misses)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		if read != nil {
			answer.Read = &legionIssueRead{At: read.At.UTC(), OK: read.Ok, Error: read.Failure}
		}
		current, err = legion.ReadIssue(ctx, tx, answer.Project, key)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		answer.State = legionIssueStateOf(key, current)
		var line []string
		if current.Admission != nil {
			line = current.Admission.Waiting
		}
		if err := holdLegionIssueToSight(ctx, tx, key, line, answer.State); err != nil {
			return LegionIssueResponse{}, err
		}
	}
	if detail != nil && detail.Status == "todo" && detail.Parent != nil && s.Deps.ParentStatusRule.Holds(answer.Project) &&
		(!current.Recorded || current.State.Phase == legion.PhaseUnrecorded || current.State.Phase == legion.PhaseHeld ||
			(current.State.Phase == legion.PhaseAdmitted && current.State.Slot == nil)) {
		var managed bool
		err := tx.QueryRow(ctx, LegionManagedStatusOfRowSQL, detail.Parent, detail.Labels, detail.Project).Scan(&managed)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		if managed {
			blockers := current.Admission.BlockersOf(key)
			if answer.State != nil {
				blockers = answer.State.BlockedBy
			} else if blockers, err = legionBlockersSeen(ctx, tx, blockers); err != nil {
				return LegionIssueResponse{}, err
			}
			reason, err := seenHoldReason(ctx, tx, detail, current.Admission.HoldReasonOf(key))
			if err != nil {
				return LegionIssueResponse{}, err
			}
			answer.StartWait, answer.StartHoldReason = childStartWait(&answer, current.Admission, len(blockers) != 0, reason)
		}
	}
	if err := store.AsOwnerIn(ctx, tx, store.OwnerCountsIssueRuns, func(owner store.Queryer) (err error) {
		answer.RunsRevision, err = workflowstore.IssueRunsRevision(ctx, owner, key)
		return err
	}); err != nil {
		return LegionIssueResponse{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return LegionIssueResponse{}, err
	}
	return answer, nil
}

func seenHoldReason(ctx context.Context, q store.Queryer, issue *model.Issue, reason string) (string, error) {
	if !ViewerHidesRows(ctx) {
		return reason, nil
	}
	var told bool
	var keys, seen []string
	var err error
	switch reason {
	case "label_off", "task_stopped", "close_waits", "at_work", "unclassified":
		told = true
	case "dispatch_blocker":
		told = len(issue.UnmetBlockers) != 0
	case "children_first", "awaiting_children":
		_, seen, err = issuesAroundSeen(ctx, q, issue.Key, openChildrenOf)
		told = len(seen) != 0
	case legion.HoldDesignGate, "tree_closed", "tree_parked", "ancestry", "root_awaiting_person":
		keys, seen, err = issuesAroundSeen(ctx, q, issue.Key, refs.IssueAncestors)
		told = len(seen) == len(keys)
	}
	if !told {
		reason = ""
	}
	return reason, err
}

func issuesAroundSeen(ctx context.Context, q store.Queryer, key string, around func(context.Context, store.Queryer, string) ([]string, error)) (keys, seen []string, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) error {
		var err error
		if keys, err = around(ctx, owner, key); err != nil {
			return err
		}
		seen, err = SeenIssueKeys(ctx, owner, keys)
		return err
	})
	return keys, seen, err
}

func openChildrenOf(ctx context.Context, q store.Queryer, key string) (children []string, err error) {
	err = q.QueryRow(ctx, `select coalesce(array_agg(key), '{}') from issues where parent_key = $1 and status not in ('done', 'icebox')`, key).Scan(&children)
	return children, err
}

func legionBlockersSeen(ctx context.Context, q store.Queryer, blockers []string) (seen []string, err error) {
	if len(blockers) == 0 || !ViewerHidesRows(ctx) {
		return blockers, nil
	}
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) (err error) {
		seen, err = SeenIssueKeys(ctx, owner, blockers)
		return err
	})
	return seen, err
}
