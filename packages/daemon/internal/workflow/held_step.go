package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldStepRole is the role of the step that works s's task at the phase it stands at
// (TaskScope.standsAt: the phase its hold is from while it is held, and its retro for a parent
// held for its children): that task's running step there, held or not, else the first of the
// roles of the running steps of s's issue there (record.Issue.RolesAt), and where no step stands
// there, the role that works that phase on s's walk (Walk.endingRole, the plan's steps). It is the
// role a held task's notice names (heldNoticeOf) and a retry starts again (retryPhase), which of a
// plan of several tasks is the role of the held task's own step, whatever other task works a step
// of the same phase.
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

// waitAtNoAct ends the hold of s's task into a wait at no act, in the caller's transaction, and
// answers the issue as written: the task waits again (moveTask), the issue is written where its
// tasks put it (putScope), and the move is marked as a movement (the rule in dispatchIssue). Its
// caller, a held task's release at no act (retryPhaseAs), logs its own act. The task's row keeps
// reason for its first start and, where a held root's release ends the hold (withReadmission), that
// person's re-admission (record.Store.KeepStartAtNoAct). Admission or the completion of a need makes
// that start on a later fact (startReady), which reads both before moving the task, so that start
// names them.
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
