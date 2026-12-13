package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// namingTheReviewRound is task as role is given it, standing in phase at with row its phases row
// and stored the plan in force of the issue's run, nil for a run with no plan rows, which gives the
// step row runs its type (stepTypeOf). For the reviewer it is task followed by the daemon's two
// sentences of the review round (reviewround.Sentences), always its last two, in each phase. In
// reviewing they name this review agent's last reviewed commit on this task, from explicit
// history (PhaseRow.Reviews), or `none` on its first round, then the entry of the selected run
// while that run still holds its task. Outside reviewing they name `none` for both: a wake queued
// there is no task of the round, and the outbox can deliver it after the issue is back in
// reviewing, since a wake names no phase (wakeRow). The entry's sentence is the task's last. For
// any other role it is task as it is, but for a review step of a deployment- or plan-defined role
// (below).
//
// The two sentences are the task's last two whatever the row holds, so no text of the task can
// stand where one of the daemon's sentences stands: a retry's reason or a title that ends with the
// words ` Last reviewed commit: <sha>.` is followed by the daemon's own sentence, `none` where the
// row holds no commit. A `none` changes nothing a review can move: the commit moves only for a
// review of the reviewer's own whose footer names the entry its run stands at while the run holds
// that entry's task (reviewedCommitStays), which reads the run, never the task.
//
// It is one of the two places the sentences enter a task, and its two callers are the places every
// reviewer's task this release composes passes: the queue, for every task it queues (queuedRow,
// through RoundTask, which the daemon's start of a role queued for news alone reads too),
// and the raise of an entry, which stores its task through it (enter). The other is the claim's
// send of a task no such queue named (supervise's Delivery.message), which names `none` for both.
// So the reviewer reads the difference from the commit to the head, or the whole change for
// `none`, and writes the number of the newest entry a task of its session named into the footer of
// its review.
//
// Each sentence is in a task once because of a fact the start carries, never a reading of its
// text: the stored task of an entry (enter), which already holds them, is sent marked so
// (record.SuperviseRequest.RoundNamed), and the queue hands it none. It is then sent as stored,
// naming the commit it was stored with, or `none`, though the row's commit has moved since, so
// the record holds exactly what the worker is sent.
//
// A role the deployment or the issue's plan defines whose step at step is of the type review gets
// one sentence (reviewround.CommitSentence), ` Last reviewed commit: <sha>.`, naming the commit
// its row holds (record.PhaseRow.ReviewedHead, written by the workflow's recordStepReview for a
// review step alone): a deployment role's row holds the commit its step's newest run read
// (keepsOneCommit), and a plan role's row holds its own agent's newest review on the same task
// and role, kept in the review history of the row's agent (recordReview). It gets that sentence
// only where the commit is spelled as a head (reviewround.IsHead), and none where its row holds no
// head, as in the step's first run of a generation. Where its row holds no commit, other is the
// newest head another agent reviewed on that task and role (record.AnotherAgentsReview), the same
// place included, named where it is spelled as a head in a sentence of its own, ` Commit another
// agent's review read: <sha>.` (reviewround.AnotherAgentsSentence); an agent with no review of its
// own reads the whole change. Such a step reports with its verdict and submits no review of
// GitHub's, so it gets no entry's sentence. The commit sentence is the task's last, as the
// reviewer's two are, and the daemon's render of a task that carries news of the approved design
// reads it back (reviewround.Split) to put that news before it. A step of any other type gets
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
		return task + reviewround.Sentences("", 0)
	}
	var entry int64
	if row.EntryTask != "" {
		entry = row.Entry
	}
	return task + reviewround.Sentences(row.ReviewedHead, entry)
}

func namingReviewHead(task, head, other string) string {
	switch {
	case reviewround.IsHead(head):
		return task + reviewround.CommitSentence(head)
	case reviewround.IsHead(other):
		return task + reviewround.AnotherAgentsSentence(other)
	}
	return task
}

// namingTheReviewBefore attributes the task's preceding review independently of this agent's
// comparison baseline. enter reads it before raising the next run, then appends Sentences last.
func namingTheReviewBefore(task string, agent claim.Agent, worker claim.Token, own string, previous record.PhaseRow, run record.Run) string {
	if previous.ReviewedHead == "" || run.Claim == "" || run.Claim == worker {
		return task
	}
	prior, ok := run.Claim.Slot()
	if !ok {
		return task
	}
	task += fmt.Sprintf(" The review before this run read commit %s and was agent %s's.", previous.ReviewedHead, prior)
	if own == "" {
		return task + fmt.Sprintf(" %s reads the whole change in this round.", agent)
	}
	return task + fmt.Sprintf(" %s reads the change since its own last review in this round.", agent)
}

// roundEntry is the entry a reviewer's task names of run, the reviewer's run (record.Run.Entry):
// its entry while the run holds the task of that entry, and 0, which the round names `none`, where
// it holds none, as a run a generation's clear emptied does until the next entry is raised, and
// the zero Run of no entry.
func roundEntry(run record.Run) int64 {
	if run.Entry.Task == "" {
		return 0
	}
	return run.Entry.Entry
}

// reviewRunRow supplies run-owned metadata to history readers without storing an entry on phases.
func reviewRunRow(row record.PhaseRow, run record.Run) record.PhaseRow {
	if len(row.Reviews) != 0 {
		row.ReviewedHead = row.Reviews[run.Claim].Head
	}
	row.Entry, row.EntryTask, row.Claim = run.Entry.Entry, run.Entry.Task, run.Claim
	return row
}

// A retained head needs a complete, session-bearing historical review record. Builtin reviews
// also need their deciding footer: accepting a decision does not prove that its range advanced.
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
	var entry int64
	var session string
	if row.Role == claim.RoleReviewer {
		decision := row.Decision
		if decision == nil || decision.Person || decision.Head != head ||
			decision.State != "approved" && decision.State != "changes_requested" {
			return row, nil
		}
		review := intake.PullRequestReview{Body: decision.Body}
		entry, session = review.LegionEntry(), review.LegionSession()
		if review.LegionHead() != head || entry == 0 || session == "" {
			return row, nil
		}
	} else if !claim.IsDeploymentRole(row.Role) {
		return row, nil
	}
	matches := func(run record.Run) bool {
		return run.Ref.Issue() == issue.Key && run.Ref.Generation() == issue.Generation &&
			run.Ref.Task().String() == task && run.Ref.Kind() == record.PlaceStep && run.Role == row.Role &&
			(row.StepTask == "" || row.StepTask == task && run.Ref.Position() == row.StepPlace) &&
			run.Entry.Task != "" && run.Entry.Entry > 0 && (entry == 0 || run.Entry.Entry == entry) &&
			run.Mark == record.RunEnded && run.EndCommit == head &&
			run.Kept.Task == task && run.Kept.Kind == record.PlaceStep && run.Kept.Step == run.Ref.Position() &&
			run.Kept.Generation == run.Ref.Generation() && run.Kept.Role == string(run.Role) &&
			plan.Type(run.Kept.Type) == plan.TypeReview && run.Kept.Agent == string(run.Claim) &&
			run.Kept.Session != nil && *run.Kept.Session != "" && (session == "" || *run.Kept.Session == session) &&
			run.Kept.EndCommit != nil && *run.Kept.EndCommit == head &&
			run.Kept.EndedAt != nil && run.Kept.Result != nil &&
			(*run.Kept.Result == string(ResultPassed) || *run.Kept.Result == string(ResultFailed))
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

// reviewHistoryRows prepares only snapshots read by this task and role's history lookup.
func reviewHistoryRows(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, task string, role claim.Role, rows []record.PhaseRow, runs []record.Run) error {
	read := runs != nil
	for i, row := range rows {
		if row.Issue != issue.Key || row.Role != role || row.StepTask != task && row.StepTask != "" ||
			len(row.Reviews) != 0 || row.ReviewedHead == "" {
			continue
		}
		if !read && store != nil && row.Role == claim.RoleReviewer && row.Decision != nil {
			var err error
			if runs, err = store.EntryRuns(ctx, tx, []string{issue.Key}); err != nil {
				return err
			}
			read = true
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
