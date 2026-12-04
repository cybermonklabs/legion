package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// completionPosition is where issue key stands as the completion route reads it, in one repeatable-read
// snapshot: the issue record, its tree's generation (the root's) and whether the tree lingers, the
// task the issue runs (record.StoredPlan.Task; "" for an issue with no plan rows at its
// generation, which walks today's line), its pass — that task's count of returns to an earlier
// step, which an issue with no plan rows keeps on its implementer's phases row
// (record.ImplementerCounts), which tells each implementing, testing, and reviewing pass from the
// last — the place the task stands at (record.PlanTask.Place) and the task's steps, the issue's
// phases rows, its pull request record, nil while none is recorded — the completion route judges
// the head a completion names against it, and the owed route reads it in merging, where a merged
// pull request is what finishes the phase (record.MergedInMerging), and for the merge forward that
// holds the asking role (record.MergeForwardHolds) — its production check, nil while none was ever
// opened, and the record of its newest run that holds a retro Legion opened after the issue's
// close (record.RunRetro.AfterClose), open or ended, nil while no close opened one. Each route
// reads a role's row where the task stands from these (roleRow, stepClaim).
type completionPosition struct {
	issue          *record.Issue
	treeGeneration uint64
	lingers        bool
	task           string
	pass           int
	at             record.TaskPlace
	steps          []record.PlanStep
	merges         bool
	rows           []record.PhaseRow
	pullRequest    *record.PullRequest
	check          *record.ProductionCheck
	retro          *record.RunRetro
}

// roleRow is role's row where the task stands (record.PhaseRowAt, on the task's place, its steps
// and the phase the issue stands in, by the rule of record.RoleRowAt). The routes read from it the
// phase entry the role's current phase is on (record.PhaseRow.Entry, 0 on a row no start has
// stamped) and whether the start that raised it moved the issue back
// (record.PhaseRow.EntryMovedBack), whether the row records its completion of that phase
// (record.PhaseRow.Completed, which the owed route reads and the completion route does not), and,
// of the implementer's row, the handoff record it last named for a file-backed phase
// (record.PhaseRow.LastHandoff). p holds an issue.
func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	return record.PhaseRowAt(p.rows, role, p.task, p.at, p.steps, p.merges, record.StandsAt(*p.issue))
}

// stepClaim is the claim role's row where the task stands names while that row runs a step of the
// plan (record.PhaseRow.Claim, set with StepTask), and "" for a row that runs no step. The owed
// route holds the asking claim to it as the completion route holds a completion to it (workflow's
// HANDOFF_NOT_THE_STEPS_WORKER), from the row each reads in the same snapshot. p holds an issue.
func (p completionPosition) stepClaim(role claim.Role) claim.Token {
	if row := p.roleRow(role); row.StepTask != "" {
		return row.Claim
	}
	return ""
}

// handoffPosition reads key's position (completionPosition) for the completing role or the role
// asking what it owes; an issue the workflow does not record is a position with no issue and no
// error. The pull request is its row alone (record.Store.PullRequestRow): each route reads its head
// and its state and writes nothing of it.
func (s *server) handoffPosition(ctx context.Context, key string) (completionPosition, error) {
	var position completionPosition
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		root := issue
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			if root, err = s.records.Issue(ctx, tx, issue.Tree); err != nil {
				return err
			}
			if root == nil {
				return fmt.Errorf("the tree root %s of %s is not recorded", issue.Tree, issue.Key)
			}
		}
		rows, err := s.records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		var task string
		var at record.TaskPlace
		var steps []record.PlanStep
		var merges bool
		counts := record.ImplementerCounts(rows)
		if stored != nil {
			running, err := stored.Task()
			if err != nil {
				return err
			}
			merging, ok := stored.MergingTask()
			task, counts, steps, at, merges = running.Task, running.Counts, stored.Steps[running.Task], running.Place, ok && running.Task == merging
		}
		pr, err := s.records.PullRequestRow(ctx, tx, key)
		if err != nil {
			return err
		}
		check, err := s.records.ProductionCheck(ctx, tx, key)
		if err != nil {
			return err
		}
		retro, err := s.records.NewestRetroAfterClose(ctx, tx, key)
		if err != nil {
			return err
		}
		position = completionPosition{issue: issue, treeGeneration: root.Generation, lingers: root.Lingers(), task: task, pass: counts.Pass,
			at: at, steps: steps, merges: merges, rows: rows, pullRequest: pr, check: check, retro: retro}
		return nil
	})
	return position, err
}
