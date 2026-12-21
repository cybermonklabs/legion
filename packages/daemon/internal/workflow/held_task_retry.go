package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldStepRole is the role of the step that works s's task at the phase it stands at: the step of
// this task that runs there, not another task's at the same phase, else the first role the issue
// records there (record.Issue.RolesAt), else the role the task's walk ends there.
func heldStepRole(s TaskScope) claim.Role {
	at := s.standsAt()
	for _, step := range s.issue.RunningAt(at) {
		if step.Task == s.walk.Task {
			return step.Role
		}
	}
	if roles := s.issue.RolesAt(at); len(roles) > 0 {
		return roles[0]
	}
	return s.walk.endingRole(at)
}

// waitAtNoAct keeps the reason and readmission of a retry whose first step has not started.
func (e *Engine) waitAtNoAct(ctx context.Context, tx pgx.Tx, s *TaskScope, reason string) (record.Issue, error) {
	if err := e.moveTask(ctx, tx, s, phase.Admitted, record.TaskPlace{}, record.TaskWaiting); err != nil {
		return record.Issue{}, err
	}
	readmission := readmissionIn(ctx, s.issue.Key)
	if reason != "" || readmission != nil {
		if err := e.store.KeepStartAtNoAct(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, reason, readmission); err != nil {
			return record.Issue{}, err
		}
	}
	written, err := e.putScope(ctx, tx, s)
	if err != nil {
		return record.Issue{}, err
	}
	return written, e.store.MarkIssueMoved(ctx, tx, written.Key, e.now())
}
