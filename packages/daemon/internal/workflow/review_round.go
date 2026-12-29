package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
)

func namingTheReviewRound(task string, role claim.Role, at phase.Phase, stored *record.StoredPlan, row record.PhaseRow, other string) string {
	if role != claim.RoleReviewer {
		typ := stepTypeOf(stored, row)
		if !stepTypeNamesTheRound(role, at) || row.StepTask != "" && typ != plan.TypeReview {
			return task
		}
		return namingReviewHead(task, row.ReviewedHead, other)
	}
	if at != phase.Reviewing {
		return task + reviewround.RoundSentence("")
	}
	return task + reviewround.RoundSentence(row.ReviewedHead)
}

const reviewCleanupTask = "\n\n**Neutral cleanup: permission to push.** Read `repos/<owner>/<repo>/rules/branches/<base>` before pushing. " +
	"Do not push if a `pull_request` rule sets `require_last_push_approval` or `repos/<owner>/<repo>/branches/<base>` shows `protection.enabled`. " +
	"The repository's `permissions` field does not show the GitHub App's grant. " +
	"If you cannot push, leave the fix in a review thread. Quote the command and any refusal.\n\n" +
	"**Publish neutral cleanup.** Commit and push in the task's working copy only if its starting commit is `LEGION_REVIEW_HEAD`. " +
	"Use the directory `<copy>` and branch `<branch>` from the task's `Working copy:` line. " +
	"Set the bookmark with `jj -R \"<copy>\" bookmark set <branch> -r @-`. " +
	"Push with `jj -R \"<copy>\" git push --remote origin --bookmark <branch>`. " +
	"If either command refuses, report the refusal without forcing it. " +
	"Use the same procedure if an empty commit is needed for the pull request to carry the pushed head. " +
	"Compare GitHub's `headRefOid` with the pushed bookmark. If GitHub still names the old head, wait to submit. " +
	"Review or hand off the new head only after Legion records it."

func namingReviewHead(task, head, other string) string {
	switch {
	case commitid.Valid(head):
		return task + reviewround.CommitSentence(head)
	case commitid.Valid(other):
		return task + reviewround.AnotherAgentsSentence(other)
	}
	return task
}

func reviewRunRow(row record.PhaseRow, run record.Run) record.PhaseRow {
	if len(row.Reviews) != 0 {
		row.ReviewedHead = row.Reviews[run.Claim].Head
	}
	row.Entry, row.EntryTask, row.Claim = run.Entry.Entry, run.Entry.Task, run.Claim
	return row
}

func reviewHistoryRow(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, task string, row record.PhaseRow, runs []record.Run) (record.PhaseRow, error) {
	if len(row.Reviews) != 0 || row.ReviewedHead == "" {
		return row, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return record.PhaseRow{}, err
	}
	if _, err := record.ReviewHistory(project, row); err != nil {
		return record.PhaseRow{}, err
	}
	head := row.ReviewedHead
	row.ReviewedHead = ""
	if !claim.IsPlanRoleName(row.Role) {
		return row, nil
	}
	matches := func(run record.Run) bool {
		return run.Ref.Issue() == issue.Key && run.Ref.Generation() == issue.Generation &&
			run.Ref.Task().String() == task && run.Ref.Kind() == record.PlaceStep && run.Role == row.Role &&
			(row.StepTask == "" || row.StepTask == task && run.Ref.Position() == row.StepPlace) &&
			provenReview(run) == head
	}
	var selected record.Run
	found := false
	for _, run := range runs {
		if matches(run) {
			selected, found = run, true
			break
		}
	}
	if !found && store != nil {
		run, ran, err := store.LastRunOfRole(ctx, tx, issue.Key, issue.Generation, task, row.Role)
		if err != nil {
			return record.PhaseRow{}, err
		}
		if ran && matches(run) {
			selected, found = run, true
		}
	}
	if !found && store != nil && row.StepTask == task && row.StepPlace > 0 {
		latest, ran, err := store.LatestRun(ctx, tx, issue.Key, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: row.StepPlace})
		if err != nil {
			return record.PhaseRow{}, err
		}
		if ran {
			for starts := latest.Ref.Starts(); starts >= 0; starts-- {
				run := latest
				if starts != latest.Ref.Starts() {
					var exists bool
					run, exists, err = store.RunOfNotice(ctx, tx, issue.Key, record.NoticeStep{
						Task: task, Kind: record.PlaceStep, Place: row.StepPlace, Starts: starts})
					if err != nil {
						return record.PhaseRow{}, err
					}
					if !exists {
						break
					}
				}
				if matches(run) {
					selected, found = run, true
					break
				}
			}
		}
	}
	if found {
		recorded := row
		recorded.Claim, recorded.Entry = selected.Claim, selected.Entry.Entry
		if err := record.RecordReview(project, &recorded, head); err != nil {
			return record.PhaseRow{}, err
		}
		row.Reviews, row.ReviewedHead = recorded.Reviews, head
	}
	return row, nil
}

func provenReview(run record.Run) string {
	if run.Entry.Task == "" || run.Entry.Entry <= 0 || run.Mark != record.RunEnded ||
		run.Kept.Task != run.Ref.Task().String() || run.Kept.Kind != record.PlaceStep || run.Kept.Step != run.Ref.Position() ||
		run.Kept.Generation != run.Ref.Generation() || run.Kept.Role != string(run.Role) ||
		plan.Type(run.Kept.Type) != plan.TypeReview || run.Kept.Agent != string(run.Claim) ||
		run.Kept.Session == nil || *run.Kept.Session == "" ||
		run.Kept.EndCommit == nil || *run.Kept.EndCommit != run.EndCommit ||
		run.Kept.EndedAt == nil || run.Kept.Result == nil ||
		*run.Kept.Result != string(ResultPassed) && *run.Kept.Result != string(ResultFailed) {
		return ""
	}
	return run.EndCommit
}

func reviewHistoryRows(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, task string, role claim.Role, rows []record.PhaseRow, runs []record.Run) error {
	for i, row := range rows {
		if row.Issue != issue.Key || row.Role != role || row.StepTask != task && row.StepTask != "" ||
			len(row.Reviews) != 0 || row.ReviewedHead == "" {
			continue
		}
		prepared, err := reviewHistoryRow(ctx, tx, store, issue, task, row, runs)
		if err != nil {
			return err
		}
		rows[i].Reviews = prepared.Reviews
	}
	return nil
}

func (e *Engine) PrepareCarriedReviewHistory(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !recordsSteps(issue) {
		return nil
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(rows, func(row record.PhaseRow) bool { return len(row.Reviews) == 0 && row.ReviewedHead != "" }) {
		return nil
	}
	runs, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for i, row := range rows {
		if row.StepTask == "" || len(row.Reviews) != 0 || row.ReviewedHead == "" {
			continue
		}
		prepared, err := reviewHistoryRow(ctx, tx, e.store, issue, row.StepTask, row, runs)
		if err != nil {
			return err
		}
		if len(prepared.Reviews) == 0 {
			continue
		}
		row.Reviews = prepared.Reviews
		if err := e.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		rows[i] = row
	}
	for _, row := range rows {
		if row.StepTask != "" || row.StepPlace != 0 || len(row.Reviews) != 0 || row.ReviewedHead == "" {
			continue
		}
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return err
		}
		if _, err := record.ReviewHistory(project, row); err != nil {
			return err
		}
		var proven record.PhaseRow
		found, ambiguous := false, false
		for _, run := range runs {
			if run.Role != row.Role || run.Ref.Kind() != record.PlaceStep {
				continue
			}
			scoped := row
			scoped.StepTask, scoped.StepPlace = run.Ref.Task().String(), run.Ref.Position()
			prepared, err := reviewHistoryRow(ctx, tx, e.store, issue, scoped.StepTask, scoped, []record.Run{run})
			if err != nil {
				return err
			}
			if len(prepared.Reviews) == 0 {
				continue
			}
			if found {
				ambiguous = true
				break
			}
			proven, found = prepared, true
		}
		if !found || ambiguous {
			continue
		}
		target := -1
		for j, scoped := range rows {
			if scoped.Role == row.Role && scoped.StepTask == proven.StepTask && scoped.StepPlace == proven.StepPlace {
				target = j
				break
			}
		}
		scoped := record.PhaseRow{Issue: issue.Key, Role: row.Role, StepTask: proven.StepTask, StepPlace: proven.StepPlace,
			ReviewedHead: proven.ReviewedHead}
		if target >= 0 {
			scoped = rows[target]
		}
		changed := false
		for owner, read := range proven.Reviews {
			if read.Entry > scoped.Reviews[owner].Entry {
				changed = true
			}
		}
		if !changed {
			continue
		}
		history := proven.Reviews
		if target >= 0 {
			history, err = record.ReviewHistory(project, scoped)
			if err != nil {
				return err
			}
		}
		if history == nil {
			history = make(map[claim.Token]record.ReviewRead, len(proven.Reviews))
		}
		for owner, read := range proven.Reviews {
			if read.Entry > history[owner].Entry {
				history[owner] = read
			}
		}
		scoped.Reviews = history
		if err := e.store.PutPhase(ctx, tx, scoped); err != nil {
			return err
		}
		if target >= 0 {
			rows[target] = scoped
		}
	}
	return nil
}

func taskReviewer(s TaskScope, rows []record.PhaseRow) (phase.Phase, record.PhaseRow) {
	return s.at(), phaseRowIn(rows, s.issue, s.walk, claim.RoleReviewer)
}

func otherReviewForRound(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, at phase.Phase, stored *record.StoredPlan, rows []record.PhaseRow, row record.PhaseRow) (string, error) {
	if !recordsSteps(issue) || row.Role == claim.RoleReviewer || !stepTypeNamesTheRound(row.Role, at) || stepTypeOf(stored, row) != plan.TypeReview ||
		row.ReviewedHead != "" || row.StepTask == "" {
		return "", nil
	}
	if stored == nil {
		return "", nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	if err := reviewHistoryRows(ctx, tx, store, issue, row.StepTask, row.Role, rows, nil); err != nil {
		return "", err
	}
	return record.AnotherAgentsReview(project, rows, row)
}

func recordReview(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, row *record.PhaseRow, run record.Run, head string) error {
	if !recordsSteps(issue) {
		row.ReviewedHead = head
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	prepared, err := reviewHistoryRow(ctx, tx, store, issue, run.Ref.Task().String(), *row, []record.Run{run})
	if err != nil {
		return err
	}
	recorded := reviewRunRow(prepared, run)
	if err := record.RecordReview(project, &recorded, head); err != nil {
		return err
	}
	row.ReviewedHead, row.Reviews = recorded.ReviewedHead, recorded.Reviews
	return nil
}

func stepTypeNamesTheRound(role claim.Role, at phase.Phase) bool {
	return at == phase.Step && claim.IsPlanRoleName(role)
}

func stepTypeOf(stored *record.StoredPlan, row record.PhaseRow) plan.Type {
	if stored == nil {
		return ""
	}
	step, ok := record.StepAt(stored.Steps[row.StepTask], record.TaskPlace{Kind: record.PlaceStep, Position: row.StepPlace})
	if !ok {
		return ""
	}
	return step.Type
}

func NamesTheRound(role claim.Role) bool {
	return role == claim.RoleReviewer || claim.IsPlanRoleName(role)
}
