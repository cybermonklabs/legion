package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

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

// ServedRole is the built-in role whose program and way to get a task the agent of this claim has. It is
// empty for a role of a plan or a repository that has not started yet.
func (c Claim) ServedRole() claim.Role {
	if claim.IsBuiltin(c.Role) || c.Role == claim.RoleController {
		return c.Role
	}
	return c.SessionRun.ServesAs
}

// ErrTaskByCommand refuses a typed task, which no task launch of Dispatch stands behind.
var ErrTaskByCommand = errors.New("an agent reads its task from Dispatch; send a message to its session or role instead")

func (m *Machine) queueRelaunch(ctx context.Context) error {
	ended := m.claim.EndedWork
	if !m.agentRun() || !ended.Tells() || !ended.AgentRun || m.claim.Locator == nil || !m.claim.ProcessEndedAt().IsZero() {
		return nil
	}
	m.claim.EndedWork.Told, m.claim.EndedWork.ToldBy = true, "agent-run"
	return m.persist(ctx)
}

func (m *Machine) agentRun() bool {
	return m.deps.AgentRun != nil && m.deps.AgentRun(m.claim.Token, m.claim.Generation)
}
