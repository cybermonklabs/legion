package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (s *server) declareTaskWait(w http.ResponseWriter, r *http.Request, held supervise.Claim, reason string, wakeAt time.Time) bool {
	ctx := r.Context()
	launches, err := store.TaskWaitLaunches(ctx, s.pool, held.Token, held.Generation, held.Session)
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	if len(launches) == 0 {
		return false
	}
	if reason == "" {
		s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_TEXT_REQUIRED", "waitingOn must say what you wait for; nothing was recorded")
		return true
	}
	if wakeAt.Sub(s.now()) > wait.MaxWaitAhead {
		s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_TOO_FAR", "wakeAt must be at most 24 hours after the declaration; nothing was recorded")
		return true
	}
	client, snapshot, err := s.taskWaitSnapshot(ctx, held)
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	var current store.SavedTaskLaunch
	for _, launch := range launches {
		if !taskWaitLaunchCurrent(snapshot, launch) {
			continue
		}
		if current.BindingID != "" {
			s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "this session holds more than one current task launch; nothing was recorded")
			return true
		}
		current = launch
	}
	if current.BindingID == "" {
		s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "this session holds no current task launch; nothing was recorded")
		return true
	}
	ok, err := store.TaskDeliveryHeld(ctx, s.pool, current.TaskLaunch, current.TaskLaunchProof, held.Token, held.Generation, held.Session)
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	if !ok {
		s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "this session lost its task launch; nothing was recorded")
		return true
	}
	wait, err := client.DeclareTaskWait(ctx, held.Issue, uuid.NewString(), report.TaskWaitDeclaration{
		TaskWaitProof: current.TaskWaitProof(), WaitingOn: reason, WakeAt: wakeAt.UTC().Truncate(time.Microsecond),
	})
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	if err := s.scheduleTaskWaitDeadline(ctx, held.Issue, wait); err != nil {
		s.logRequestFailure(r, err, "api: write the deadline of a declared task wait; the next read of its issue writes it", "claim", held.Token, "wait", wait.ID)
	}
	s.writeAnswer(w, r, AnswerWait, http.StatusOK, WaitResponse{Wait: &WaitView{
		ID: wait.ID, Issue: held.Issue, Generation: held.ServingRun(), Claim: held.Token, Kind: "task",
		Task: wait.Task, TaskAttempt: wait.Attempt, TaskLaunch: wait.Launch, WaitingOn: wait.WaitingOn,
		WakeAt: wait.WakeAt, DeclaredAt: wait.DeclaredAt,
	}})
	return true
}

func taskWaitLaunchCurrent(snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) bool {
	for _, attempt := range snapshot.Attempts {
		if attempt.ID != launch.Attempt || attempt.TaskKey != launch.Task || attempt.TeamRun != launch.TeamRun ||
			!attempt.Current || attempt.Report != nil || len(attempt.Launches) == 0 {
			continue
		}
		last := attempt.Launches[len(attempt.Launches)-1]
		return last.Number == launch.Launch && !last.Retired && last.Session == launch.Session
	}
	return false
}

func (s *server) scheduleTaskWaitDeadline(ctx context.Context, issue string, declared report.TaskWait) error {
	row, err := record.NewOutboxRow(issue, record.WaitDue{ID: declared.ID}, declared.WakeAt)
	if err != nil {
		return err
	}
	return store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := s.records.MarkProcessed(ctx, tx, "task-wait-deadline", declared.ID)
		if err != nil || !fresh {
			return err
		}
		return s.records.Enqueue(ctx, tx, row)
	})
}

func (s *server) endTaskWait(w http.ResponseWriter, r *http.Request, held supervise.Claim, id string) bool {
	ctx := r.Context()
	launches, err := store.TaskWaitLaunches(ctx, s.pool, held.Token, held.Generation, held.Session)
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	if len(launches) == 0 {
		return false
	}
	client, snapshot, err := s.taskWaitSnapshot(ctx, held)
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	for _, wait := range snapshot.TaskWaits() {
		if wait.ID != id {
			continue
		}
		for _, launch := range launches {
			if wait.Attempt == launch.Attempt && wait.Task == launch.Task && wait.Launch == launch.Launch && wait.Session == held.Session && wait.Current {
				ended, err := client.EndTaskWait(ctx, held.Issue, id, launch.TaskWaitProof())
				if err != nil {
					s.taskWaitWriteFailed(w, r, held, err)
					return true
				}
				s.writeAnswer(w, r, AnswerWaitNews, http.StatusOK, WaitNewsResponse{Ended: ended.EndedAt != nil})
				return true
			}
		}
		s.writeAnswer(w, r, AnswerWaitNews, http.StatusOK, WaitNewsResponse{})
		return true
	}
	retained, err := store.ReadOnly(ctx, s.pool, "check the imported wait identity", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var retained bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from task_workflow_imports i
			cross join lateral jsonb_array_elements(i.legacy->'runs') as legacy(run)
			where i.issue = $1 and i.imported_at is not null and run->>'claim' = $2 and run->>'run' = 'open'
			and run->'declared_wait'->>'session' = $3 and run->'declared_wait'->>'id' = $4
			and run->'declared_wait'->>'endedAt' is null
		)`, held.Issue, held.Token, held.Session, id).Scan(&retained)
		return retained, err
	})
	if err != nil {
		s.taskWaitWriteFailed(w, r, held, err)
		return true
	}
	if retained {
		return false
	}
	s.writeAnswer(w, r, AnswerWaitNews, http.StatusOK, WaitNewsResponse{})
	return true
}

func (s *server) taskWaitSnapshot(ctx context.Context, held supervise.Claim) (dispatch.TaskWaitClient, dispatch.WorkflowSnapshot, error) {
	client, ok := s.dispatch.(dispatch.TaskWaitClient)
	if !ok {
		return nil, dispatch.WorkflowSnapshot{}, errors.New("the daemon has no current task wait authority")
	}
	snapshot, err := client.WorkflowSnapshot(ctx, held.Issue)
	return client, snapshot, err
}

func (s *server) taskWaitWriteFailed(w http.ResponseWriter, r *http.Request, held supervise.Claim, err error) {
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
		s.refuseWait(w, r, held.Token, refusal.Status, "WAIT_NOT_OPEN_PHASE", "Dispatch refused the task wait under this session's current launch authority")
		return
	}
	s.logRequestFailure(r, err, "api: a task wait request failed", "claim", held.Token)
	s.writeFailure(w, r, http.StatusServiceUnavailable, "WAIT_WRITE_FAILED", "Dispatch could not record the task wait")
}
