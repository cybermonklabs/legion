package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// namingTheReviewRound is task as role is given it, standing in phase at with row its phases row
// and stored the plan in force of the issue's run, nil for a run with no plan rows, which gives the
// step row runs its type (stepTypeOf). For the reviewer it is task followed by the
// daemon's two sentences of the review round (reviewround.Sentences), always its last two, in each
// phase. In reviewing, which is where a review step of a join stands for this (the start of the
// reviewer of tester+reviewer on its own view of the step, stepView, and RoundTask read it so while
// the join's review step runs), they name the commit the daemon last recorded for the reviewer
// (record.PhaseRow.ReviewedHead), or `none` where the row holds none, as in the first round of a
// generation, and then the entry the row stands at while the row holds the task of that entry
// (record.PhaseRow.EntryTask), or `none` where it holds no entry's task, as a row a clear emptied
// (record.Store.ClearGeneration) does until the next entry is raised. Outside reviewing they name
// `none` for both: a wake queued there is no task of the round, and the outbox can deliver it
// after the issue is back in reviewing, since a wake names no phase (wakeRow). The entry's
// sentence is the task's last, the shape the reviewer reads it in. For any other role it is task
// as it is, but for a review step of a role the deployment or the issue's plan defines (below).
//
// The two sentences are the task's last two whatever the row holds, so no text of the task can
// stand where one of the daemon's sentences stands: a retry's reason or a title that ends with the
// words ` Last reviewed commit: <sha>.` is followed by the daemon's own sentence, `none` where the
// row holds no commit. A `none` changes nothing a review can move: the commit moves only for a
// review of the reviewer's own whose footer names the entry its row stands at while the row holds
// that entry's task (reviewedCommitStays), which reads the row, never the task.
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
		switch {
		case reviewround.IsHead(row.ReviewedHead):
			return task + reviewround.CommitSentence(row.ReviewedHead)
		case reviewround.IsHead(other):
			return task + reviewround.AnotherAgentsSentence(other)
		}
		return task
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

// otherReviewForRound reads the other-agent head only for a custom review step. The builtin
// reviewer receives only its own head or none, and other step types receive no review sentence.
func otherReviewForRound(issue record.Issue, at phase.Phase, stored *record.StoredPlan, rows []record.PhaseRow, row record.PhaseRow) (string, error) {
	if !recordsSteps(issue) || row.Role == claim.RoleReviewer || !stepTypeNamesTheRound(row.Role, at) || stepTypeOf(stored, row) != plan.TypeReview ||
		row.ReviewedHead != "" || row.StepTask == "" {
		return "", nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.AnotherAgentsReview(project, rows, row)
}

// recordReview writes head as the commit the review of row's worker read: into the row's history
// under that worker (record.RecordReview) and as the row's own commit. An issue whose key names no
// claim (recordsSteps) has no worker to file it under, and no entry of it reads the history, so
// it keeps only the row's own commit.
func recordReview(issue record.Issue, row *record.PhaseRow, head string) error {
	if !recordsSteps(issue) {
		row.ReviewedHead = head
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	return record.RecordReview(project, row, head)
}

// keepsOneCommit says whether role keeps the one commit its row holds rather than a review history
// for each agent: a role whose definition for the issue is the deployment's (plan.RoleOf over the
// role of w's plan of its name, Walk.planRole, and the engine's deployment), whose row holds the
// commit its review step's newest run read (recordStepReview) and is raised with it as it stands
// (stepRunRow). Legion's reviewer and a role of the issue's plan keep each agent's history instead
// (recordReview, record.LatestReview), so an agent that enters a step reads its own newest review
// on the task, and another agent's only as another agent's (otherReviewForRound). A role the plan
// defines keeps its history even where the deployment later takes its name, as the plan's role is
// read first.
func (e *Engine) keepsOneCommit(w Walk, role claim.Role) bool {
	name := string(role)
	_, source := plan.RoleOf(name, w.planRole(name), e.cfg.Deployment)
	return source == plan.SourceDeployment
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
// (record.PhaseRow.StepTask and StepPlace): the type of the plan step there, as recordStepReview
// reads it for a completion. A row of no step, the retro's, the merge's and each row of a run with
// no plan rows, has none, and nor does a row whose step stored does not hold.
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
