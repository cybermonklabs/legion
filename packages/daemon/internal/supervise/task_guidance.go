package supervise

import "github.com/sjawhar/legion/daemon/internal/phase"

const workerTaskGuidance = "\n\nBefore acting, read your plan task thread and any issue comments addressed to your role. See `skill://using-dispatch`. " +
	"Follow the latest recorded architect decision. On a wake or relaunch, refresh the issue with `read_record`. " +
	"Use the task's working copy. If no directory is named, use `LEGION_WORKSPACE`. Use the pod's wrappers and grants. Report refusals. " +
	"If the step asks for a handoff, give the head and at most one paragraph of 1,000 characters of unrecorded facts. " +
	"Keep evidence, reviews and plans in their own records. Tell the architect if a recorded answer still produces reminders."

const phaseWaitGuidance = " When blocked, call `declare_wait` once and end the turn. Renew only if a wake leaves you blocked. Do not poll."

const firstCommitGuidance = "\n\nFetch the task branch before your first commit. " +
	"Start from the newest comparable local head, remote head or working-copy parent. Set aside edits you cannot attribute. " +
	"If fetch fails or the heads diverge, stop and tell the architect."

const outsideJobGuidance = "\n\nRetry a job only if evidence shows a failure outside the repository. " +
	"Allow one retry per job and head across all roles. Record the job link and failure line on the pull request. " +
	"The implementer fixes failures the change causes. The merger fixes required failures reproduced on the base."

const neutralCleanupGuidance = "\n\nFor neutral cleanup, check the original head first. " +
	"Keep the cleanup in one commit and reviewer prose deletions in a separate commit. " +
	"Give a fresh reader each diff and the applicable non-CI checks. Omit uncertain hunks and any that can affect behavior, safety, authorization or a check. " +
	"Record the earlier pass, cleanup commit, report and negative control. Read CI at the new head. " +
	"Let the next deciding role that did not make the new head decide which results still apply."

// stepGuidance applies to an assigned phase task, so a saved task gets the same instructions as
// a new one. A parallel or post-close retro has its own run, not a phase assignment.
func (d Delivery) stepGuidance() string {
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
