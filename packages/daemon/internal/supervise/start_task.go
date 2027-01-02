package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// StartTask is the work that a start names for its agent.
type StartTask struct {
	// Row is the stored start, and zero where a launch asks only whether its own step stands.
	Row                  int64
	Task                 string
	Generation           uint64
	Entry                int64
	Role                 claim.Role
	Phase                phase.Phase
	PhaseAssignment      bool
	PhaseAssignmentEntry int64
	PlanTask             string
	NewsOnly             bool
	OwnerStep            *OwnerStepRun
	CheckLook            CheckLook
	LookID               string
	RetroRun             RetroRun
	RetroWake            bool
	WaitID               string
}

// RetroRun is the run of an issue whose retro a start after the close is for, or zero.
type RetroRun uint64

// CheckLook is one look of a production check.
type CheckLook struct {
	Look     int
	OpenedAt time.Time
}

func (l CheckLook) newerThan(other CheckLook) bool {
	if l.Look <= 0 {
		return false
	}
	if other.Look <= 0 {
		return true
	}
	if !l.OpenedAt.Equal(other.OpenedAt) {
		return l.OpenedAt.After(other.OpenedAt)
	}
	return l.Look > other.Look
}

// StartTaskHolds says why task no longer holds, or "" when it holds. With compose, a task that holds comes back with
// the plan's text and the working copy as they are now.
func (m *Machine) StartTaskHolds(ctx context.Context, task StartTask, compose bool) (StartTask, string, error) {
	if !m.mu.TryLock() {
		return StartTask{}, "", ErrMachineBusy
	}
	defer m.mu.Unlock()
	task.Role = m.claim.otherRole(task.Role)
	why, err := m.startTaskLeft(ctx, task)
	if err != nil || why != "" {
		return StartTask{}, why, err
	}
	if !compose {
		return task, "", nil
	}
	if m.deps.TaskText != nil && (task.RetroRun != 0 || task.Phase != "" && task.Generation != 0) {
		if task.Task, err = m.deps.TaskText(ctx, m.claim, task); err != nil {
			return StartTask{}, "", fmt.Errorf("read the text of the task of %s's start now: %w", m.claim.Token, err)
		}
	}
	if m.deps.WorkingCopy != nil && (task.Phase != "" || task.RetroRun != 0) && !task.NewsOnly {
		if task.Task, err = m.deps.WorkingCopy(ctx, m.claim, task.Task); err != nil {
			return StartTask{}, "", fmt.Errorf("write the working copy line of the task of %s's start: %w", m.claim.Token, err)
		}
	}
	return task, "", nil
}

func (m *Machine) startTaskLeft(ctx context.Context, task StartTask) (why string, err error) {
	if task.WaitID != "" && m.deps.WaitTaskCurrent != nil {
		if current, err := m.deps.WaitTaskCurrent(ctx, m.claim, task.WaitID); err != nil || !current {
			return unlessFailed("the declaration, session or run of the wait it was written for changed", err)
		}
	}
	if stands, err := m.stepStands(ctx, task); err != nil || !stands {
		return unlessFailed("the issue left the phase, run or entry it was written for", err)
	}
	if holds, err := m.lookHolds(ctx, task); err != nil || !holds {
		return unlessFailed("the production check look it was written for no longer holds", err)
	}
	if task.RetroWake && m.deps.RetroWakeHolds != nil {
		holds, err := m.deps.RetroWakeHolds(ctx, m.claim.Issue)
		if err != nil {
			return "", fmt.Errorf("read whether the tree of %s takes a retro's wake: %w", m.claim.Token, err)
		}
		if !holds {
			return "its tree takes a retro's wake no more", nil
		}
	}
	if task.RetroRun > 0 && m.deps.RetroAfterCloseHolds != nil {
		holds, err := m.deps.RetroAfterCloseHolds(ctx, m.claim, task)
		if err != nil {
			return "", fmt.Errorf("read whether the retro of no phase of run %d of %s is open: %w", task.RetroRun, m.claim.Token, err)
		}
		if !holds {
			return "the retro it was written for no longer holds", nil
		}
	}
	return "", nil
}

func unlessFailed(why string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return why, nil
}

func (m *Machine) stepStands(ctx context.Context, task StartTask) (bool, error) {
	if m.deps.StepStands == nil || task.Phase == "" {
		return true, nil
	}
	stands, err := m.deps.StepStands(ctx, m.claim, task)
	if err != nil {
		return false, fmt.Errorf("read whether the step of %s's task stands: %w", m.claim.Token, err)
	}
	return stands, nil
}

func (m *Machine) lookHolds(ctx context.Context, task StartTask) (bool, error) {
	if m.deps.LookHolds == nil || task.CheckLook.Look <= 0 {
		return true, nil
	}
	if task.LookID == "" {
		return false, nil
	}
	holds, err := m.deps.LookHolds(ctx, m.claim.Issue, m.claim.Role, task.CheckLook, task.LookID)
	if err != nil {
		return false, fmt.Errorf("read the production check look of %s: %w", m.claim.Token, err)
	}
	return holds, nil
}

// EndLook stores an ended look of a production check as the one that the claim served last.
func (m *Machine) EndLook(ctx context.Context, look CheckLook) error {
	m.mu.Lock()
	defer m.unlock()
	if m.evicted.Load() {
		return ErrEvicted
	}
	m.section = "EndLook"
	if !look.newerThan(m.claim.ServingCheckLook) {
		return nil
	}
	m.claim.ServingCheckLook = look
	return m.persist(ctx)
}
