package supervise

import "github.com/sjawhar/legion/daemon/internal/phase"

const workerTaskGuidance = "\n\n**Task decisions.** Before acting, read your plan task thread and each issue comment addressed to your role. Use `skill://using-dispatch` for Dispatch procedures. " +
	"Follow the latest recorded architect decision for your task. On a wake or relaunch, refresh the issue with `read_record`.\n\n" +
	"**Working copy.** Use the task's directory, or `LEGION_WORKSPACE` if it names none. Use the pod's wrappers and grants. Report refusals.\n\n" +
	"**Handoff.** Planners, implementers, testers and reviewers call `handoff_complete` at most once per step, and again only after a refused completion or as directed. Rewrite the handoff only after a refused completion. " +
	"If the step asks for one, give the head commit and at most one paragraph of facts not yet recorded (maximum 1,000 characters). " +
	"Keep evidence, reviews and plans in their own records. Tell the architect if a reminder asks a question you already answered in the record."

// RetroGuidance says how to do a retro, or "" where the task is none.
func (task StartTask) RetroGuidance() string {
	if task.RetroRun > 0 || task.PhaseAssignment && task.Phase == phase.Retro {
		return workerTaskGuidance
	}
	return ""
}
