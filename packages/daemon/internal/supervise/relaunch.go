package supervise

import (
	"context"
	"crypto/rand"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// RelaunchSentence is what a claim's next process is told of what the last let-go of its process
// ended (EndedWork, dispatch://INFRA-3276 R3), where the sentence stands alone: the delivery of the
// daemon's own that a claim holding no task is given at its ready (queueRelaunch), and a root
// architect's catch-up, which the workflow is handed through the ready's report
// (intake.ClaimReady.Relaunch, workflow's QueueCatchUp). In front of a task the same record is told
// by the same composer, ending in the task's own instruction instead (relaunchSentence,
// Delivery.message).
//
// It reads ended as the let-go recorded it, so the caller asks whether there is anything to tell
// (EndedWork.Tells) before it asks for the words.
func RelaunchSentence(ended EndedWork) string { return relaunchSentence(ended, false) }

func relaunchSentence(ended EndedWork, task bool) string {
	cutTask := task && ended.TaskTurn
	process := "Your previous process"
	if cutTask {
		process = "Your process"
	}
	because := process + " ended, and the daemon recorded no cause for it."
	if ended.Cause != "" {
		because = process + " ended because " + ended.Cause + "."
	}
	turn := ended.Turn || ended.TaskTurn
	var said []string
	switch {
	case cutTask:
		said = append(said, "Your previous turn on this task was interrupted.", because)
	case turn:
		said = append(said, because, "The turn you were in was interrupted.")
	default:
		said = append(said, because, "You were not in a turn then.")
	}
	var stopped string
	switch kinds := backgroundKinds(ended.Kinds); {
	case kinds != "":
		stopped = "Each " + kinds + " that you started stopped with that process."
	case ended.Background:
		stopped = "The background work that you started stopped with that process."
	}
	switch {
	case turn:
		said = append(said, "Your tool calls in flight were never answered.")
		if stopped != "" {
			said = append(said, stopped)
		}
		if ended.Reported {
			said = append(said, "The subagents and background jobs of that turn are gone.")
			break
		}
		said = append(said, "The daemon has no report of the background work of that turn.",
			"So the subagents and background jobs of that turn are gone.")
		if stopped == "" {
			said = append(said, "Every other subagent and background job that you started in that process is gone too.")
		}
	case !ended.Reported:
		if stopped != "" {
			said = append(said, stopped)
		}
		said = append(said, "The daemon has no report of the background work of your last turn.",
			"So every subagent and background job that you started in that process is gone.")
	case stopped != "":
		said = append(said, stopped)
	}
	said = append(said, "No result of that work will come to you.", "Your transcript does not say so.")
	if task {
		said = append(said, "Before you do any of that work again, check what it already did.", "Then continue the task.")
	} else {
		said = append(said, "Before you start any of that work again, check what it already did.")
	}
	return strings.Join(said, " ")
}

func (e EndedWork) inFrontOf(d Delivery) EndedWork {
	if !d.Interrupted {
		e.Turn, e.TaskTurn = e.Turn || e.TaskTurn, false
	}
	return e
}

func backgroundKinds(kinds []string) string {
	var named []string
	for _, kind := range kinds {
		if words := backgroundKind(kind); words != "" {
			named = append(named, words)
		}
	}
	return strings.Join(named, " and each ")
}

func backgroundKind(kind string) string {
	switch kind {
	case "subagent":
		return "subagent"
	case "async-job":
		return "background job"
	case "claude-background-task":
		return "Claude Code background task"
	}
	return ""
}

const relaunchTaskPrefix = "relaunch:"

func relaunchTaskID() string { return relaunchTaskPrefix + rand.Text() }

func relaunchTask(id string) bool { return strings.HasPrefix(id, relaunchTaskPrefix) }

// Relaunch is whether d is the daemon's own delivery of a relaunch's record (queueRelaunch): no
// work of the claim's — no phase, no run, no entry — only the sentence of what the last
// let-go of its process ended. A reader that asks whether a claim holds work it was given asks
// HoldsTask.
func (d Delivery) Relaunch() bool { return relaunchTask(d.ID) }

// HoldsTask is whether pending, the delivery a claim holds (Claim.Pending, or the pending task a
// role run reads, record.RoleClaim.Pending), is a task of the claim's: a delivery, and not the
// daemon's own delivery of a relaunch's record (Delivery.Relaunch), which is no work of the
// claim's. It is the one statement of that rule, and every reader that asks whether a claim holds
// a task to send or to take asks it: a death's charge (chargeDeath), the machine's refusal of a
// task of news alone behind another task (queue), the daemon's reconcile, which queues no news
// behind a task not yet taken, and api's heldTaskNotCurrent, which then tells a nil from a
// relaunch's delivery only to choose its reason text. A reader that asks whether the claim holds
// the work of its phase asks HoldsWork. It takes the pointer the claim holds, nil for none,
// because those readers hold two types of claim and the delivery is the one field they share.
func HoldsTask(pending *Delivery) bool { return pending != nil && !pending.Relaunch() }

// HoldsWork is whether pending is a task that hands the claim work: a task (HoldsTask) other than
// one of news alone (Delivery.NewsOnly), which hands the worker only the news of the approved
// design. Every reader that asks whether a claim still owes the work it was given asks it: the
// workflow's owed and readyWorkerTask, and so the admission sweep's reading of a root architect's
// start on its way (workflow.ArchitectStartPending), and api's freshSession. A claim that holds a
// task of news alone is read as owing no work, so the phase's task is sent to it as well, and is
// lost to neither: a task of an entry takes the news task's place while no turn has taken it,
// carrying that news itself (supervise's queue, Machine.supersedes), and any other task waits
// behind the news task until a turn has taken it.
func HoldsWork(pending *Delivery) bool { return HoldsTask(pending) && !pending.NewsOnly }

func (m *Machine) queueRelaunch(ctx context.Context) error {
	ended := m.claim.EndedWork
	if !ended.Tells() || m.claim.Pending != nil || m.claim.Role == claim.RoleController {
		return nil
	}
	m.log.Info("supervise: the claim holds no task; a delivery of the daemon's own tells its agent what the relaunch ended",
		"cause", ended.Cause, "ended", ended.Generation)
	return m.queue(ctx, RequestDeliver{Claim: m.claim.Token, ID: relaunchTaskID(), Task: RelaunchSentence(ended)})
}
