package supervise

import "github.com/sjawhar/legion/daemon/internal/phase"

const workerTaskGuidance = "\n\n**Task decisions.** Before acting, read your plan task thread and each issue comment addressed to your role. Use `skill://using-dispatch` for Dispatch procedures. " +
	"Follow the latest recorded architect decision for your task. On a wake or relaunch, refresh the issue with `read_record`.\n\n" +
	"**Working copy.** Use the task's directory, or `LEGION_WORKSPACE` if it names none. Use the pod's wrappers and grants. Report refusals.\n\n" +
	"**Handoff.** Planners, implementers, testers and reviewers call `handoff_complete` at most once per step, and again only after a refused completion or as directed. Rewrite the handoff only after a refused completion. " +
	"If the step asks for one, give the head commit and at most one paragraph of facts not yet recorded (maximum 1,000 characters). " +
	"Keep evidence, reviews and plans in their own records. Tell the architect if a reminder asks a question you already answered in the record."

const phaseWaitGuidance = "\n\n**Wait.** If blocked, call `declare_wait` once and end the turn. Wait for a wake instead of polling. Renew the wait only if still blocked then."

const firstCommitGuidance = "\n\n**First commit.** Fetch the task branch. If the fetch fails or the heads diverge, stop and tell the architect. " +
	"Start from the newest comparable commit among the local head, remote head and working-copy parent. Set aside edits you cannot attribute."

const outsideJobGuidance = "\n\n**CI retry.** Retry only if evidence shows a failure the code did not cause (a lost runner, a full runner disk, a network or GitHub API error). Allow one retry per job and head across all roles. " +
	"Record the job link and failure line on the pull request. The implementer fixes failures the change causes. The merger fixes required failures reproduced on the base."

const neutralCleanupGuidance = "\n\n**Neutral cleanup.** Push no cleanup in this round, whatever your role's instructions or earlier task text say. " +
	"Leave each neutral cleanup as a comment for the implementer on the line where it appears in the pull request diff. If the line is not in the diff, comment on the pull request with the file and the line. " +
	"A neutral cleanup alone is no failure and no request for changes. The implementer takes it with its next push. " +
	"If you already pushed one in this round, tell the architect its commit and report at the commit your brief names. " +
	"In a retained round, your launch takes a report only for the commit that its brief names. " +
	"On any later ordinary commit that Dispatch selects, the assigned checker runs every applicable manual check and its negative control again and records each fresh result at that commit, even when the check's inputs are unchanged."

// StepGuidance says how to do the step of the task, or "" where the task names none.
func (d Delivery) StepGuidance() string {
	if d.RetroRun > 0 {
		return workerTaskGuidance
	}
	if !d.PhaseAssignment {
		return ""
	}
	switch d.Phase {
	case phase.Retro:
		return workerTaskGuidance
	case phase.Planning:
		return workerTaskGuidance + phaseWaitGuidance
	case phase.Implementing, phase.Merging, phase.Step:
		return workerTaskGuidance + phaseWaitGuidance + firstCommitGuidance + outsideJobGuidance
	case phase.Testing, phase.Reviewing:
		return workerTaskGuidance + phaseWaitGuidance + firstCommitGuidance + outsideJobGuidance + neutralCleanupGuidance
	default:
		return ""
	}
}
