package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldStepRole finds the worker of this task, not another task at the same phase.
func heldStepRole(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope) (claim.Role, error) {
	at := s.standsAt()
	for _, step := range s.issue.RunningAt(at) {
		if step.Task == s.walk.Task {
			return step.Role, nil
		}
	}
	roles := workingRoles(s, at)
	if len(roles) == 0 {
		return s.walk.endingRole(at), nil
	}
	return roles[0], nil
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
