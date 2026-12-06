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
// step row runs its type (stepTypeOf). For the reviewer it is task followed by the daemon's two
// sentences of the review round (reviewround.Sentences), always its last two, in each phase. In
// reviewing they name the commit the daemon last recorded for the reviewer on row
// (record.PhaseRow.ReviewedHead; where claims go by task, the commit the newest deciding review of
// row's task read, at any place of the task, which the raise of row's entry wrote: stepRunRow), or
// `none` where the row holds none, as in the first round of a generation, and then the entry the
// row stands at while the row holds the task of that entry (record.PhaseRow.EntryTask), or `none`
// where it holds no entry's task, as a row a clear emptied (record.Store.ClearGeneration) does
// until the next entry is raised. Outside reviewing they name `none` for both: a wake queued there
// is no task of the round, and the outbox can deliver it after the issue is back in reviewing,
// since a wake names no phase (wakeRow). The entry's sentence is the task's last, the shape the
// reviewer reads it in. For any other role it is task as it is, but for a review step of a role the
// deployment or the issue's plan defines (below).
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
// through RoundTask, which the daemon's start of a reviewer queued for news alone reads too),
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
// A role the deployment or the issue's plan defines whose step at step is of the type review
// is named the commit its row holds, read by the same rules, in its own sentence, ` Last reviewed
// commit: <sha>.` (record.PhaseRow.ReviewedHead, which the workflow's recordStepReview writes for
// a review step alone), and where its row holds none, the commit another agent's review step on
// the task read, ` Commit another agent's review read: <sha>.` (record.AnotherAgentsReview over
// rows, the issue's phases rows), so a review step whose agent has no review of its own on the
// task reads the whole change and sees what changed since, as the reviewer does. It is told no
// `none`: where it gets neither sentence it has no commit to read from, as in its first run of a
// generation with no other agent's review before it. Such a step reports with its verdict and
// submits no review of GitHub's, so it gets no entry's sentence. A step of any other type gets
// neither sentence, though its row can hold a commit: a version of the plan that gives a stopped
// task's role another type keeps the row of each of its steps, and the commit an earlier review
// step of the role read with it, since only the clear of a generation empties the commit. So the
// type is the one stored, the plan in force as the task is named, gives the step, never a type the
// row was written under.
func namingTheReviewRound(task string, role claim.Role, at phase.Phase, stored *record.StoredPlan, row record.PhaseRow, rows []record.PhaseRow) string {
	if role != claim.RoleReviewer {
		switch {
		case !stepTypeNamesTheRound(role, at) || stepTypeOf(stored, row) != plan.TypeReview:
			return task
		case row.ReviewedHead != "":
			return task + reviewround.CommitSentence(row.ReviewedHead)
		}
		return task + reviewround.AnotherAgentsSentence(record.AnotherAgentsReview(rows, row))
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

// taskReviewer is the phase the copy of s's task stands in and the reviewer's phases row among rows,
// its issue's, where that task stands (phaseRowIn): the round of s's task, which a start of its
// reviewer names (RoundTask, which reads the row of any role it names this way) and a read of its
// pull request's conflicting head weighs (ConflictReviewer) where claims go by task, and whose
// phase the send of an owed entry names beside the row its caller read (sendOwedEntry). A ready
// reviewer's resume (readyWorkerTask) names the same phase and row from the scope and the row it
// read already. The reviewer's row now (record.PhaseRowOf) is the row of whichever task's reviewer
// entered last, and the issue's phase the phase of whichever running task comes first in today's
// order (issuePhaseOfTasks).
func taskReviewer(s TaskScope, rows []record.PhaseRow) (phase.Phase, record.PhaseRow) {
	return s.issue.Phase, phaseRowIn(rows, s.issue, s.walk, claim.RoleReviewer)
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
	step, ok := record.StepOfPlace(stored.Steps[row.StepTask], record.TaskPlace{Kind: record.PlaceStep, Position: row.StepPlace})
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
