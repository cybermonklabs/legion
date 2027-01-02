package supervise

import (
	"context"
	"crypto/rand"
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

// TaskByCommand serves a living process as ordered and chooses a new process from the setting.
func TaskByCommand(c Claim, configured, ordered bool) bool {
	if c.Locator != nil && c.ProcessEndedAt().IsZero() {
		return ordered
	}
	if p := c.Pending; p != nil && p.TaskLaunch == nil && !p.Relaunch() {
		return false
	}
	return configured
}

// ServedRole is the built-in role whose program and way to get a task the agent of this claim has. It is
// empty for a role of a plan or a repository that the worker shim runs, or that has not started yet.
func (c Claim) ServedRole() claim.Role {
	if claim.IsBuiltin(c.Role) || c.Role == claim.RoleController {
		return c.Role
	}
	return c.SessionRun.ServesAs
}

// ErrTaskByCommand refuses a typed task for a process that reads its tasks from Dispatch.
var ErrTaskByCommand = errors.New("this process gets tasks by command; send a message to its session or role instead")

// TakesTasksByCommand reports how the living process, or its next start, gets work.
func (m *Machine) TakesTasksByCommand() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deps.TaskByCommand != nil && m.deps.TaskByCommand(m.claim)
}

func (m *Machine) queueRelaunch(ctx context.Context) error {
	ended := m.claim.EndedWork
	if m.agentRun() {
		if ended.Tells() && ended.AgentRun && m.claim.Locator != nil && m.claim.ProcessEndedAt().IsZero() {
			m.claim.EndedWork.Told, m.claim.EndedWork.ToldBy = true, "agent-run"
			return m.persist(ctx)
		}
		return nil
	}
	if m.deps.TaskByCommand != nil && m.deps.TaskByCommand(m.claim) {
		return nil
	}
	if !ended.Tells() || m.claim.Pending != nil || m.claim.Role == claim.RoleController {
		return nil
	}
	if held, err := m.importedDeliveryHeld(ctx); held || err != nil {
		return err
	}
	if m.deps.ImportedTaskText != nil {
		if owed, err := m.deps.ImportedTaskText(ctx, m.claim); owed || err != nil {
			return err
		}
	}
	m.log.Info("supervise: the claim holds no task; a delivery of the daemon's own tells its agent what the relaunch ended",
		"cause", ended.Cause, "ended", ended.Generation)
	return m.queue(ctx, RequestDeliver{Claim: m.claim.Token, ID: relaunchTaskID(), Task: RelaunchSentence(ended)})
}

func (m *Machine) agentRun() bool {
	return m.deps.AgentRun != nil && m.deps.AgentRun(m.claim.Token, m.claim.Generation)
}

// DropAgentRelaunch retires the old delivery when the runner owns the interruption.
func (m *Machine) DropAgentRelaunch(ctx context.Context, byCommand bool) error {
	m.mu.Lock()
	defer m.unlock()
	p := m.claim.Pending
	if !byCommand || p == nil || !p.Relaunch() || p.TaskLaunch != nil {
		return nil
	}
	if m.claim.EndedWork.AgentRun && m.agentRun() && m.claim.Locator != nil && m.claim.ProcessEndedAt().IsZero() {
		m.claim.EndedWork.Told, m.claim.EndedWork.ToldBy = true, "agent-run"
	}
	return m.retirePending(ctx)
}

// TaskMessageBlocked records why a held delivery prevents binding a command task once per state.
func (m *Machine) TaskMessageBlocked(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.claim.Pending
	if p == nil {
		return
	}
	key := fmt.Sprintf("%d/%s/%s/%s", m.claim.Generation, m.claim.State, p.ID, reason)
	if key == m.taskBlockedTold {
		return
	}
	m.taskBlockedTold = key
	m.log.Warn("supervise: a held message prevents binding a task by command", "claim", m.claim.Token,
		"delivery", p.ID, "state", m.claim.State, "reason", reason)
}
