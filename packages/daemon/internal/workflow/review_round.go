package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// namingTheReviewRound is task as role is given it, standing in phase at with row its phases row.
// For the reviewer it is task followed by the daemon's two sentences of the review round
// (reviewround.Sentences), always its last two, in each phase. In reviewing, which is where a
// review step of a join stands for this (the start of the reviewer of tester+reviewer on its own
// view of the step, stepView, and ReviewerTask read it so while the join's review step runs), they
// name the commit the daemon last recorded for the reviewer (record.PhaseRow.ReviewedHead), or `none` where the row
// holds none, as in the first round of a generation, and then the entry the row stands at while
// the row holds the task of that entry (record.PhaseRow.EntryTask), or `none` where it holds no
// entry's task, as a row a clear emptied (record.Store.ClearGeneration) does until the next entry
// is raised. Outside reviewing they name `none` for both: a wake queued there is no task of the
// round, and the outbox can deliver it after the issue is back in reviewing, since a wake names no
// phase (wakeRow). The entry's sentence is the task's last, the shape the reviewer reads it in.
// For any other role it is task as it is.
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
// A role the deployment defines whose step at step is of the type review gets one sentence
// (reviewround.CommitSentence), the commit its own step's newest run read,
// ` Last reviewed commit: <sha>.`, which its row holds (record.PhaseRow.ReviewedHead, written by
// the workflow's recordStepReview for a review step alone; a role runs at most one step of an
// issue), only where that commit is spelled as a head (reviewround.IsHead), and none where its row
// holds no head, as in the step's first run of a generation. Such a step reports with its verdict
// and submits no review of GitHub's, so it gets no entry's sentence. That sentence is the task's
// last, as the reviewer's two are, and the daemon's render of a task that carries news of the
// approved design reads it back (reviewround.Split) to put that news before it.
func namingTheReviewRound(task string, role claim.Role, at phase.Phase, row record.PhaseRow) string {
	if role != claim.RoleReviewer {
		if at == phase.Step && claim.IsDeploymentRole(role) && reviewround.IsHead(row.ReviewedHead) {
			return task + reviewround.CommitSentence(row.ReviewedHead)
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

// NamesTheRound says whether namingTheReviewRound can add a sentence to a task of role: the
// reviewer's, and a role the deployment defines, whose review step names its commit. So a stored
// task of such a role is marked as named (record.SuperviseRequest.RoundNamed), the queue names
// the others (queuedRow), and the daemon's start executor names such a start queued for news alone
// (its newsForStart).
func NamesTheRound(role claim.Role) bool {
	return role == claim.RoleReviewer || claim.IsDeploymentRole(role)
}
