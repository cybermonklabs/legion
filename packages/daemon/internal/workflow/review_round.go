package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// namingTheReviewRound is task as role is given it, standing in phase at with row its phases row
// and stored the plan in force of the issue's run, nil for a run with no plan rows, which gives the
// step row runs its type (stepTypeOf). For the reviewer it is task followed by the daemon's
// sentence of the review round (reviewround.RoundSentence), always its last, in each phase. In
// reviewing, which is where a review step of a join stands for this (the start of the reviewer of
// tester+reviewer on its own view of the step, stepView, and RoundTask read it so while the join's
// review step runs), it names this task's last reviewed commit (PhaseRow.ReviewedHead), or `none`
// for the first round. Outside reviewing it names `none`: a wake queued there is no task of the
// round, and the outbox can deliver it after the issue is back in reviewing, since a wake names no
// phase (wakeRow). For any other role it is task as it is, but for a review step of a role the
// deployment or the issue's plan defines (below).
//
// The sentence is the task's last whatever the row holds, so no text of the task can stand where
// the daemon's sentence stands: a retry's reason or a title that ends with the words ` Last
// reviewed commit: <sha>.` is followed by the daemon's own sentence, `none` where the row holds no
// commit. A `none` changes nothing a review can move: the commit moves only for a review of the
// reviewer's own submitted while its claim served the entry its run stands at
// (reviewedCommitStays), which reads the run and the review's record, never the task.
//
// It is one of the two places the sentence enters a task, and its two callers are the places every
// reviewer's task this release composes passes: the queue, for every task it queues (queuedRow,
// through RoundTask, which the daemon's start of a role queued for news alone reads too),
// and the raise of an entry, which stores its task through it (enter). The other is the claim's
// send of a task no such queue named (supervise's Delivery.message), which names `none`. So the
// reviewer reads the difference from the commit to the head, or the whole change for `none`.
//
// The sentence is in a task once because of a fact the start carries, never a reading of its
// text: the stored task of an entry (enter), which already holds it, is sent marked so
// (record.SuperviseRequest.RoundNamed), and the queue hands it none. It is then sent as stored,
// naming the commit it was stored with, or `none`, though the row's commit has moved since, so
// the record holds exactly what the worker is sent.
//
// A role the deployment or the issue's plan defines whose step at step is of the type review gets
// one sentence (reviewround.CommitSentence), ` Last reviewed commit: <sha>.`, naming the commit
// its row holds (record.PhaseRow.ReviewedHead, written when the workflow core takes a review
// step's report): a deployment role's row holds the commit its step's newest run read
// (keepsOneCommit), and a plan role's row holds its own agent's newest review on the same task
// and role, kept in the review history of the row's agent (recordReview). It gets that sentence
// only where the commit is spelled as a head (reviewround.IsHead), and none where its row holds no
// head, as in the step's first run of a generation. Where its row holds no commit, other is the
// newest head another agent reviewed on that task and role (record.AnotherAgentsReview), the same
// place included, named where it is spelled as a head in a sentence of its own, ` Commit another
// agent's review read: <sha>.` (reviewround.AnotherAgentsSentence); an agent with no review of its
// own reads the whole change. Such a step reports with its verdict and submits no review of
// GitHub's. The commit sentence is the task's last, as the reviewer's is, and the daemon's render
// of a task that carries news of the approved design reads it back (reviewround.Split) to put that
// news before it. A step of any other type gets
// neither sentence, though its row keeps what earlier review steps wrote: changing back to review
// restores a deployment role's one commit, or a plan role's agent its own history, and only a new
// generation clears it. The type is the one stored, the plan in force, gives the row's step
// (stepTypeOf), never a type the row was written under; a row the plan gives no step, the row of
// no step that stands for a step's row until its entry moves it there, is named by its head alone.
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

const reviewCleanupTask = "\n\nBefore pushing neutral cleanup, read the base branch rules at `repos/<owner>/<repo>/rules/branches/<base>`. " +
	"Push nothing if a `pull_request` rule sets `require_last_push_approval`. " +
	"Push nothing if `repos/<owner>/<repo>/branches/<base>` shows `protection.enabled`. " +
	"The repository's `permissions` field does not show the GitHub App's grant. " +
	"If you cannot push, leave the fix in a review thread. Quote the command and any refusal.\n\n" +
	"Use the shared first-commit procedure in the task's working copy. " +
	"Do not commit or push unless its starting commit is `LEGION_REVIEW_HEAD`. " +
	"`<copy>` and `<branch>` are the directory and branch in your task's `Working copy:` line. " +
	"Set the task's bookmark with `jj -R \"<copy>\" bookmark set <branch> -r @-`. " +
	"Then push it with `jj -R \"<copy>\" git push --remote origin --bookmark <branch>`. " +
	"If either command refuses, report the refusal. Do not force it. " +
	"Use the same procedure for an empty commit needed to make the pull request carry the pushed head. " +
	"Compare GitHub's `headRefOid` with the pushed bookmark. Do not submit while GitHub still names the old head. " +
	"Wait for Legion to record the new head before reviewing it or handing off."

func namingReviewHead(task, head, other string) string {
	switch {
	case reviewround.IsHead(head):
		return task + reviewround.CommitSentence(head)
	case reviewround.IsHead(other):
		return task + reviewround.AnotherAgentsSentence(other)
	}
	return task
}

// reviewRunRow supplies run-owned metadata to history readers without storing an entry on phases.
func reviewRunRow(row record.PhaseRow, run record.Run) record.PhaseRow {
	if len(row.Reviews) != 0 {
		row.ReviewedHead = row.Reviews[run.Claim].Head
	}
	row.Entry, row.EntryTask, row.Claim = run.Entry.Entry, run.Entry.Task, run.Claim
	return row
}

// A retained head needs a complete, session-bearing historical review record. The builtin
// reviewer's head from before the review history was proven by the footer of its decision's body,
// which nothing reads now, so such a head stays uncredited.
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
	if !claim.IsDeploymentRole(row.Role) {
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

// provenReview is the head run proved it reviewed: its end commit, where run is ended, was given
// its entry's work, and is kept as a review step of its own claim and place, with a session, the
// same end commit and a passed or failed result; else "".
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

// reviewHistoryRows prepares only snapshots read by this task and role's history lookup.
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

// PrepareCarriedReviewHistory resolves legacy provenance before an orphan's generation changes,
// while its historical runs can still prove the review's owner and original entry.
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
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	var roles []record.PlanRole
	if stored != nil {
		roles = stored.Roles
	}
	runs, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for i, row := range rows {
		if row.StepTask == "" || len(row.Reviews) != 0 || row.ReviewedHead == "" || keepsOneReviewCommit(roles, row.Role) {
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
		if row.StepTask != "" || row.StepPlace != 0 || len(row.Reviews) != 0 || row.ReviewedHead == "" || keepsOneReviewCommit(roles, row.Role) {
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

// taskReviewer reads this task's phase and reviewer report row. A review on another task does not
// change the round or range this task receives.
func taskReviewer(s TaskScope, rows []record.PhaseRow) (phase.Phase, record.PhaseRow) {
	return s.at(), phaseRowIn(rows, s.issue, s.walk, claim.RoleReviewer)
}

// otherReviewForRound reads the other-agent head only for a custom review step. The builtin
// reviewer receives only its own head or none, and other step types receive no review sentence.
func otherReviewForRound(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, at phase.Phase, stored *record.StoredPlan, rows []record.PhaseRow, row record.PhaseRow) (string, error) {
	if !recordsSteps(issue) || row.Role == claim.RoleReviewer || !stepTypeNamesTheRound(row.Role, at) || stepTypeOf(stored, row) != plan.TypeReview ||
		row.ReviewedHead != "" || row.StepTask == "" {
		return "", nil
	}
	if stored == nil || keepsOneReviewCommit(stored.Roles, row.Role) {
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

// recordReview writes head as the commit the review of row's worker read: into the row's history
// under that worker (record.RecordReview) and as the row's own commit. An issue whose key names no
// claim (recordsSteps) has no worker to file it under, and no entry of it reads the history, so
// it keeps only the row's own commit.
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

// A custom role absent from the stored plan belongs to the deployment, even if the current
// configuration no longer defines it. Stored plan roles take precedence over deployment names.
func keepsOneReviewCommit(roles []record.PlanRole, role claim.Role) bool {
	planned := slices.ContainsFunc(roles, func(defined record.PlanRole) bool { return defined.Role == string(role) })
	return plan.SourceOf(string(role), planned, true) == plan.SourceDeployment
}

func (e *Engine) keepsOneCommit(w Walk, role claim.Role) bool {
	return keepsOneReviewCommit(w.Roles, role)
}

// stepTypeNamesTheRound says whether the type of the step a task of role runs decides the sentences
// namingTheReviewRound adds to it while its issue stands in phase at: a role the deployment or the
// issue's plan defines, at step, whose step of the type review is named its commit. The reviewer's
// sentences, and the task of every other role and phase, read no type, so RoundTask reads the plan
// in force only where this holds.
func stepTypeNamesTheRound(role claim.Role, at phase.Phase) bool {
	return at == phase.Step && claim.IsDeploymentRole(role)
}

// stepTypeOf is the type stored, the plan in force of an issue's run, gives the step row runs
// (record.PhaseRow.StepTask and StepPlace). A row of no step, the retro's, the merge's and each row
// of a run with no plan rows, has none, and nor does a row whose step stored does not hold.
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

// NamesTheRound says whether namingTheReviewRound can add a sentence to a task of role: the
// reviewer's, and a role the deployment or the issue's plan defines, whose review step names its
// commit. So a stored task of such a role is marked as named (record.SuperviseRequest.RoundNamed),
// the queue names the others (queuedRow), and the daemon's start executor names such a start queued
// for news alone (its newsForStart).
func NamesTheRound(role claim.Role) bool {
	return role == claim.RoleReviewer || claim.IsDeploymentRole(role)
}
