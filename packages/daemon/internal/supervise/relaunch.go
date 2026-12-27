package supervise

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func RelaunchSentence(ended EndedWork) string { return relaunchSentence(ended, false) }

func relaunchSentence(ended EndedWork, task bool) string {
	failed := failedStartsSentence(ended)
	if ended.Cause == "" {
		return failed
	}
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
	if failed != "" {
		said = append(said, failed)
	}
	if task {
		said = append(said, "Before you do any of that work again, check what it already did.", "Then continue the task.")
	} else {
		said = append(said, "Before you start any of that work again, check what it already did.")
	}
	return strings.Join(said, " ")
}

func failedStartsSentence(ended EndedWork) string {
	switch ended.FailedStarts {
	case 0:
		return ""
	case 1:
		return "Before this start, one start of you failed: " + strconv.Quote(ended.StartFailure) + "."
	}
	return fmt.Sprintf("Before this start, %d starts of you failed; the last failed with %s.", ended.FailedStarts, strconv.Quote(ended.StartFailure))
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

func (d Delivery) Relaunch() bool { return relaunchTask(d.ID) }

func HoldsTask(pending *Delivery) bool { return pending != nil && !pending.Relaunch() }

func HoldsWork(pending *Delivery) bool { return HoldsTask(pending) && !pending.NewsOnly }

func (m *Machine) queueRelaunch(ctx context.Context) error {
	ended := m.claim.EndedWork
	if !ended.Tells() || ended.Cause == "" || m.claim.Pending != nil || m.claim.Role == claim.RoleController {
		return nil
	}
	m.log.Info("supervise: the claim holds no task; a delivery of the daemon's own tells its agent what the relaunch ended",
		"cause", ended.Cause, "ended", ended.Generation)
	return m.queue(ctx, RequestDeliver{Claim: m.claim.Token, ID: relaunchTaskID(), Task: RelaunchSentence(ended)})
}
