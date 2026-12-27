package supervise

import (
	"context"
	"fmt"
)

type TaskHold string

const (
	TaskHeldByPause   TaskHold = "pause"
	TaskHeldByRelease TaskHold = "release"
)

// CurrentTask is what a claim's agent should be doing. Held and Delivery are never both set, and a
// zero value is no task. Text is the task as the daemon would send it now.
type CurrentTask struct {
	Delivery Delivery
	Text     string
	Held     TaskHold
}

func (t CurrentTask) Started() bool { return !t.Delivery.ConfirmedAt.IsZero() }

// CurrentTask answers in any state of the claim, a running turn too, and changes nothing: it leaves
// no mark of the question and writes no row, so a plugin can ask as often as it likes.
func (m *Machine) CurrentTask(ctx context.Context, asker Claim) (CurrentTask, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "CurrentTask"
	if err := m.rereadWait(); err != nil {
		return CurrentTask{}, err
	}
	if askerMoved(m.claim, asker) {
		return CurrentTask{}, nil
	}
	if _, paused := m.pauseHolds(); paused {
		return CurrentTask{Held: TaskHeldByPause}, nil
	}
	if m.deps.ProjectReleaseHolds != nil && m.deps.ProjectReleaseHolds() {
		return CurrentTask{Held: TaskHeldByRelease}, nil
	}
	if m.claim.Pending == nil {
		return CurrentTask{}, nil
	}
	d := *m.claim.Pending
	drop, err := m.pendingDrop(ctx, d)
	if err != nil {
		return CurrentTask{}, fmt.Errorf("read whether task %s of %s still stands: %w", d.ID, m.claim.Token, err)
	}
	if drop != keepsTask {
		return CurrentTask{}, nil
	}
	if m.deps.WorkingCopy != nil && (d.Phase != "" || d.RetroRun != 0) && !d.NewsOnly {
		if d.Task, d.News, err = m.deps.WorkingCopy(ctx, m.claim, d); err != nil {
			return CurrentTask{}, fmt.Errorf("read the working copy of task %s of %s: %w", d.ID, m.claim.Token, err)
		}
	}
	prefix, body, _ := d.message(m.claim, m.deps.CommentReviews)
	return CurrentTask{Delivery: d, Text: prefix + body}, nil
}
