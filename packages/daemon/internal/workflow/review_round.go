package workflow

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// namingTheReviewRound is task as role is given it, standing in phase at, reviewed being the commit
// its phases row holds (record.PhaseRow.ReviewedHead) and entry the entry the task is of. For the
// reviewer it is task followed by the daemon's two sentences of the review round
// (reviewround.Sentences), always its last two, in each phase. In reviewing they name the commit
// the daemon last recorded for this review agent on the task, carried from its own runs
// by stepRunRow, or `none` on its first round, and then entry, the entry its run stands at while it holds
// the task of that entry (roundEntry, record.RunEntry.Task), or `none` for 0, where it holds no
// entry's task, as a run a clear emptied (record.Store.ClearGeneration) does until the next entry
// is raised. Outside reviewing they name `none` for both: a wake queued there is no task of the
// round, and the outbox can deliver it after the issue is back in reviewing, since a wake names no
// phase (wakeRow). The entry's sentence is the task's last, the shape the reviewer reads it in.
// A custom review step names only its previous reviewed commit, when known; its verdict does not
// submit a GitHub review and needs no entry sentence.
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
func namingTheReviewRound(task string, role claim.Role, at phase.Phase, reviewed string, entry int64) string {
	if role != claim.RoleReviewer {
		if at == phase.Step && claim.IsDeploymentRole(role) && reviewround.IsHead(reviewed) {
			return task + reviewround.CommitSentence(reviewed)
		}
		return task
	}
	if at != phase.Reviewing {
		return task + reviewround.Sentences("", 0)
	}
	return task + reviewround.Sentences(reviewed, entry)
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

// taskReviewer reads this task's phase and reviewer report row. A review on another task does not
// change the round or range this task receives.
func taskReviewer(s TaskScope, rows []record.PhaseRow) (phase.Phase, record.PhaseRow) {
	return s.at(), phaseRowIn(rows, s.issue, s.walk, claim.RoleReviewer)
}

// NamesTheRound says whether namingTheReviewRound can add a sentence to a task of role: the
// reviewer's, and a role the deployment defines, whose review step names its commit. So a stored
// task of such a role is marked as named (record.SuperviseRequest.RoundNamed), the queue names
// the others (queuedRow), and the daemon's start executor names such a start queued for news alone
// (its newsForStart).
func NamesTheRound(role claim.Role) bool {
	return role == claim.RoleReviewer || claim.IsDeploymentRole(role)
}
