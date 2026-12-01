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
// last — the place the task stands at and its steps, the issue's phases rows, its pull request
// record, nil while none is recorded — the completion route judges the head a completion names
// against it, and the owed route reads it in merging, where a merged pull request is what finishes
// the phase (record.MergedInMerging), and for the merge forward that holds the asking role
// (record.MergeForwardHolds) — its production check, nil while none was ever opened, and the record
// of its newest run that holds a retro Legion opened after the issue's close
// (record.RunRetro.AfterClose), open or ended, nil while no close opened one. The row a completion
// is held to is read from these once the entry its claim serves is known (run), and the row the
// owed route reads is the asking role's row where the task stands (roleRow), as is the
// implementer's row whose handoff record (record.PhaseRow.LastHandoff), the one it last named for a
// file-backed phase, the completion route compares a report with.
type completionPosition struct {
	issue          *record.Issue
	treeGeneration uint64
	lingers        bool
	task           string
	pass           int
	at             record.TaskPlace
	steps          []record.PlanStep
	rows           []record.PhaseRow
	pullRequest    *record.PullRequest
	check          *record.ProductionCheck
	retro          *record.RunRetro
}

// roleRow is role's row where the task stands (record.PhaseRowAt): the row of the step role works
// there, since a role that stands at two steps of a task has a row for each, and the role's one row
// for an issue with no plan rows. The owed route reads from it the phase entry the role's current
// phase is on (record.PhaseRow.Entry, 0 on a row no start has stamped), whether the row records its
// completion of that phase (record.PhaseRow.Completed) and the claim it names while it runs a step
// of the plan (record.PhaseRow.Claim, set with StepTask), the row the completion route holds a
// completion of a role that works the issue's phase to (run).
func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	return record.PhaseRowAt(p.rows, role, p.task, p.at, p.steps)
}

// completingRun is the run a completion of a role is of, read from its position: that run's row
// (record.CompletionRow), whose entry, move-back mark and claim the entry fence reads
// (intake.EntryFence), the highest entry another row of that role holds, another step's or the
// implementer's retro row (record.OtherStepsEntry), the claim of the run the served entry is of
// (record.ServedClaim, served), and the place of its step where the task names the role at two
// places (0 otherwise), which the completion's key names.
type completingRun struct {
	row             record.PhaseRow
	otherStepsEntry int64
	served          claim.Token
	place           int
}

// run is the run role's completion serving entry is of (record.CompletionRow), as the workflow
// reads it: where role works the place the task stands at (works), its row there, so a role that
// stands at two steps is held to the entry of the step it works and a turn of its other step is
// told apart; otherwise the row of the entry it serves, so a late report of either of its steps is
// held to that step's run and keyed by that step's place.
func (p completionPosition) run(role claim.Role, entry int64, works bool) completingRun {
	row := record.CompletionRow(p.rows, role, entry, works, p.task, p.at, p.steps)
	run := completingRun{row: row, otherStepsEntry: record.OtherStepsEntry(p.rows, row), served: record.ServedClaim(p.rows, role, entry)}
	if record.StandsTwice(role, p.steps) {
		run.place = record.RunPlace(row, p.task, p.at, p.steps)
	}
	return run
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
		root, err := s.treeRootOf(ctx, tx, *issue)
		if err != nil {
			return err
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
		counts := record.ImplementerCounts(rows)
		if stored != nil {
			running, err := stored.Task()
			if err != nil {
				return err
			}
			task, counts, at, steps = running.Task, running.Counts, running.Place, stored.Steps[running.Task]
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
		position = completionPosition{issue: issue, treeGeneration: root.Generation, lingers: root.Lingers(), task: task, pass: counts.Pass, at: at, steps: steps,
			rows: rows, pullRequest: pr, check: check, retro: retro}
		return nil
	})
	return position, err
}

// treeRootOf is the root of issue's tree as tx reads it: issue itself where it is its tree's root,
// else the recorded root, an error where none is recorded. Every key that names a tree's
// generation reads the root this way: a worker's completion's (handoffPosition) and the owner's
// report's (readOwnerPlace).
func (s *server) treeRootOf(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return issue, nil
	}
	root, err := s.records.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return record.Issue{}, err
	}
	if root == nil {
		return record.Issue{}, fmt.Errorf("the tree root %s of %s is not recorded", issue.Tree, issue.Key)
	}
	return *root, nil
}
