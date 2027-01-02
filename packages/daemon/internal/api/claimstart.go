package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (s *server) retryStart(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, fresh bool,
	by supervise.Asker) (status int, notRestarted string, started, ok bool) {
	if err := m.ReadStoredStop(r.Context()); err != nil {
		s.logRequestFailure(r, err, "api: read the stored stop of a worker to retry", "claim", token)
		s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("could not read the stop of %s before its retry: %v", token, err))
		return 0, "", false, false
	}
	c := m.Claim()
	if c.Issue != "" {
		if _, err := s.letPodTriesGoOn(r.Context(), c.Issue, by); err != nil {
			s.logRequestFailure(r, err, "api: let the tries to start the pod of a retried agent's issue go on", "claim", token)
			s.refuse(w, r, http.StatusInternalServerError,
				fmt.Sprintf("could not let the tries to start the pod of %s go on before the retry of %s: %v", c.Issue, token, err))
			return 0, "", false, false
		}
	}
	forgot := ""
	if supervise.RunsNothingState(c.State) {
		launch, issues, taskHeld, err := s.taskHeldRetry(r, c)
		if err != nil {
			s.logRequestFailure(r, err, "api: read the task custody of a worker to retry", "claim", token)
			s.refuse(w, r, http.StatusInternalServerError,
				fmt.Sprintf("could not read the task custody of %s before its retry: %v", token, err))
			return 0, "", false, false
		}
		if taskHeld {
			return s.retryHeldTask(w, r, m, c, launch, issues, fresh, by)
		}
		if isPhaseWorker(c.Role) || fresh {
			ctx, decided := s.decision(r, token)
			left, err := m.PrepareAskedRetry(ctx, by, fresh)
			decided()
			if err != nil {
				s.operationFailure(w, r, by, "retry", token, err)
				return 0, "", false, false
			}
			if forgot = left; forgot != "" {
				s.log.Info("api: a fresh session left the claim's recorded session behind", "claim", token, "session", forgot)
			}
		}
		if status, refusal, waits, restarted := s.restartWorkedPhase(r, token, c, fresh); restarted {
			switch {
			case refusal != "" && status == http.StatusInternalServerError:
				s.refuse(w, r, status, refusal+leftBehind(token, forgot))
				return 0, "", false, false
			case refusal != "":
				return s.refusedAfterTheForget(w, r, m, token, forgot, refusal, func() { s.refuse(w, r, status, refusal) })
			case waits != nil:
				return status, s.waitNamed(r, token, waits.stays(token, c.State, forgot)), false, true
			}
			return status, "", true, true
		}
	}
	return s.machineRetry(w, r, m, token, fresh, forgot, by)
}

func (s *server) retryHeldTask(w http.ResponseWriter, r *http.Request, m *supervise.Machine, c supervise.Claim, launch *claim.TaskLaunch,
	issues []string, fresh bool, by supervise.Asker) (status int, notRestarted string, started, ok bool) {
	token := c.Token
	if s.stopped(w, r, "retry") {
		return 0, "", false, false
	}
	retry := supervise.TaskRetry{Launch: launch, Generation: c.Generation, StoppedRow: c.StoppedStartRow,
		Stopped: c.StopHolds(), Fresh: fresh, By: by}
	if launch != nil {
		retry.Binding = c.Pending.ID
	}
	if pool := s.pool; pool != nil {
		retry.StartRow = func(ctx context.Context, worker claim.Token, mark int64) (int64, error) {
			return store.StartTaskRetryPastStop(ctx, pool, worker, mark)
		}
	}
	ctx, cancel := s.decision(r, token)
	decided := sync.OnceFunc(cancel)
	defer decided()
	if err := m.CheckTaskRetry(ctx, retry); err != nil {
		s.operationFailure(w, r, by, "retry", token, err)
		return 0, "", false, false
	}
	if launch != nil {
		if err := s.endRetriedTaskWaits(r.Context(), *launch); err != nil {
			s.logRequestFailure(r, err, "api: end the task waits of a launch the operator retries", "claim", token)
			s.refuse(w, r, http.StatusServiceUnavailable, fmt.Sprintf("could not end the wait of %s's launch before its retry, so nothing changed: %v", token, err))
			return 0, "", false, false
		}
	}
	if launch != nil && (c.StopHolds() || fresh) && s.endStoppedTaskLaunch != nil {
		if err := s.endTheStoppedLaunch(r.Context(), c, *launch); err != nil {
			s.operationFailure(w, r, by, "retry", token, err)
			return 0, "", false, false
		}
	}
	err := m.PrepareTaskRetry(ctx, retry)
	decided()
	if err != nil {
		s.operationFailure(w, r, by, "retry", token, err)
		return 0, "", false, false
	}
	for _, issue := range issues {
		if err := s.wakeTaskIssue(r.Context(), issue); err != nil {
			s.logRequestFailure(r, err, "api: read the task of a stopped worker again after the operator's retry",
				"claim", token, "issue", issue)
			s.refuse(w, r, http.StatusInternalServerError,
				fmt.Sprintf("could not read the tasks of %s again after the retry of %s: %v", issue, token, err))
			return 0, "", false, false
		}
	}
	s.log.Info("api: a retry gave the stopped worker's task back to its reconcile, which gives it its next launch",
		"claim", token, "issues", issues, "launch", launchNumber(launch), "freshSession", fresh)
	return http.StatusAccepted, "", true, true
}

func (s *server) endTheStoppedLaunch(ctx context.Context, c supervise.Claim, launch claim.TaskLaunch) error {
	err := s.endStoppedTaskLaunch(ctx, c.Token, launch, c.Pending.TaskLaunchProof, c.StoppedStartRow, c.StopHolds(), c.Generation)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return &supervise.RefusedError{State: c.State, Request: "retry the task launch", Err: fmt.Errorf(
			"%w; this retry ended neither its stop nor its launch: read the claim's state (`read_state`, or `legion claims list`), then send the retry again", err)}
	}
	return err
}

func (s *server) endRetriedTaskWaits(ctx context.Context, launch claim.TaskLaunch) error {
	client, ok := s.dispatch.(dispatch.TaskWaitClient)
	if !ok || s.pool == nil {
		return nil
	}
	saved, found, err := store.TaskWaitLaunch(ctx, s.pool, launch.Issue, launch.Task, launch.Attempt, launch.Launch)
	if err != nil || !found {
		return err
	}
	snapshot, err := client.WorkflowSnapshot(ctx, launch.Issue)
	if err != nil {
		return err
	}
	for _, wait := range snapshot.TaskWaits() {
		if !wait.Current || wait.Task != launch.Task || wait.Attempt != launch.Attempt || wait.Launch != launch.Launch {
			continue
		}
		end := report.TaskWaitEnd{TaskWaitProof: saved.TaskWaitProof(), EndReason: report.WaitEndOperatorRetry}
		ended, err := client.EndTaskWait(ctx, launch.Issue, wait.ID, end)
		if dispatch.EndReasonUnsupported(err, end.EndReason) {
			s.log.Warn("Dispatch refused the operator_retry end reason and probably predates it; the wait ends with no reason stored",
				"issue", launch.Issue, "attempt", launch.Attempt, "launch", launch.Launch, "wait", wait.ID, "refusal", err.Error())
			end.EndReason = ""
			ended, err = client.EndTaskWait(ctx, launch.Issue, wait.ID, end)
		}
		if err != nil {
			return fmt.Errorf("end the wait %s of launch %d of %s: %w", wait.ID, launch.Launch, launch.Issue, err)
		}
		if ended.EndedAt != nil && ended.EndReason == end.EndReason {
			s.log.Info("a declared wait is over", "issue", launch.Issue, "attempt", launch.Attempt, "launch", launch.Launch,
				"wait", wait.ID, "reason", report.WaitEndOperatorRetry)
		}
	}
	return nil
}

func (s *server) taskHeldRetry(r *http.Request, c supervise.Claim) (*claim.TaskLaunch, []string, bool, error) {
	if s.wakeTaskIssue == nil || !isPhaseWorker(c.Role) {
		return nil, nil, false, nil
	}
	if c.Pending != nil && c.Pending.TaskLaunch != nil {
		launch := *c.Pending.TaskLaunch
		return &launch, []string{launch.Issue}, true, nil
	}
	if s.taskRetryIssues == nil {
		return nil, nil, false, nil
	}
	issues, err := s.taskRetryIssues(r.Context(), c.Token)
	if err != nil {
		return nil, nil, false, err
	}
	if s.reconcilesTaskIssue != nil {
		issues = slices.DeleteFunc(issues, func(issue string) bool { return !s.reconcilesTaskIssue(issue) })
	}
	if len(issues) == 0 {
		return nil, nil, false, nil
	}
	return nil, issues, true, nil
}

func launchNumber(launch *claim.TaskLaunch) uint64 {
	if launch == nil {
		return 0
	}
	return launch.Launch
}

func (s *server) restartWorkedPhase(r *http.Request, token claim.Token, c supervise.Claim, fresh bool) (status int, refusal string,
	waits *slotWait, restarted bool) {
	if !isPhaseWorker(c.Role) || s.pool == nil {
		return 0, "", nil, false
	}
	if stopping := s.stopRefusal("retry"); stopping != "" {
		return http.StatusServiceUnavailable, stopping, nil, true
	}
	recorded, err := s.recordedIssue(r.Context(), c.Issue)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the issue of a phase worker to retry", "claim", token)
		return http.StatusInternalServerError, fmt.Sprintf("could not read %s's record: %v", c.Issue, err), nil, true
	}
	working, err := s.phaseForRetry(r.Context(), recorded, c.Role, c.Token)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the steps of a phase worker to retry", "claim", token)
		return http.StatusInternalServerError, fmt.Sprintf("could not read %s's steps: %v", c.Issue, err), nil, true
	}
	if working == "" {
		return 0, "", nil, false
	}
	fact := intake.RestartPhase{Issue: c.Issue, Role: c.Role, FreshSession: fresh, Claim: c.Token}
	result, err := s.apply(r.Context(), "api", requestFactID("operator/retry"), fact)
	if err != nil {
		s.logRequestFailure(r, err, "api: apply the operator's retry of a phase", "claim", token, "issue", c.Issue)
		return http.StatusInternalServerError, fmt.Sprintf("could not retry %s's phase %s: %v", c.Issue, working, err), nil, true
	}
	if result.Refusal != nil {
		return result.Refusal.Status, result.Refusal.Message, nil, true
	}
	after, waits, err := s.restartedIssue(r.Context(), c.Issue, working)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the issue after the operator's retry of its phase", "claim", token, "issue", c.Issue)
		return http.StatusInternalServerError, fmt.Sprintf("could not read %s's record after the retry: %v", c.Issue, err), nil, true
	}
	if after != nil && after.Phase == phase.AwaitingChildren && after.ChildrenWait != nil {
		back := "the daemon goes back to that start by itself"
		if record.ReturnsPastImplementing(after.ChildrenWait.Start) {
			back = "the daemon takes it back by itself to the first step of its walk after implementing, where that step stands at or before that start (testing on today's line), or to that start where the walk holds none or its pull request merged during the wait,"
		}
		return http.StatusConflict, fmt.Sprintf("%s waits on its open children after the retry of its phase %s, so no phase of it was started for %s: the retry moved it to awaiting_children, holding the start of %s (%s), and %s once no Dispatch child of %s is open",
			c.Issue, working, token, after.ChildrenWait.Start, after.ChildrenWait.Reason, back, c.Issue), nil, true
	}
	if waits != nil {
		s.log.Info("api: a retry restarted a phase, and its start was not run: it waits for the issue's admission slot",
			"claim", token, "issue", c.Issue, "phase", working, "waitsOn", waits.waitsOn)
		return http.StatusAccepted, "", waits, true
	}
	s.log.Info("api: a retry restarted a phase", "claim", token, "issue", c.Issue, "phase", working)
	return http.StatusAccepted, "", nil, true
}

func (s *server) phaseForRetry(ctx context.Context, recorded *record.Issue, role claim.Role, token claim.Token) (phase.Phase, error) {
	if recorded == nil {
		return "", nil
	}
	at := record.StandsAt(*recorded)
	if recorded.RunsAt(at, role) {
		return at, nil
	}
	otherStep := slices.ContainsFunc(recorded.Running, func(step record.RunningStep) bool {
		return step.Role == role && !step.Held
	})
	stopped := record.HeldFor(*recorded, record.HoldTaskStopped)
	if !otherStep && !stopped {
		return "", nil
	}
	return store.ReadOnly(ctx, s.pool, "read the phase worked by the claim to retry", func(ctx context.Context, tx pgx.Tx) (phase.Phase, error) {
		if stopped {
			works, err := record.WorksAt(ctx, s.records, tx, *recorded, at, role)
			if err != nil || works {
				return at, err
			}
		}
		if !otherStep {
			return "", nil
		}
		run, found, err := s.records.RunOfClaim(ctx, tx, recorded.Key, recorded.Generation, token)
		if err != nil || !found || run.Mark != record.RunOpen || run.Role != role {
			return "", err
		}
		if worker, ours := run.ClaimOf(s.project); !ours || worker != token {
			return "", nil
		}
		open := []record.Run{run}
		for _, step := range recorded.Running {
			if step.Role == role && !step.Held {
				if _, matches := record.RunOfStep(open, recorded.Key, step); matches {
					return step.Phase, nil
				}
			}
		}
		return "", nil
	})
}

// startNeedsSlot reports whether the claim's phase runs on an admission slot that its issue does not hold.
func (s *server) startNeedsSlot(ctx context.Context, c supervise.Claim) (bool, error) {
	if !isPhaseWorker(c.Role) || s.pool == nil {
		return false, nil
	}
	recorded, err := s.recordedIssue(ctx, c.Issue)
	if err != nil {
		return false, err
	}
	working, err := s.phaseForRetry(ctx, recorded, c.Role, c.Token)
	if err != nil || working == "" {
		return false, err
	}
	_, waits, err := s.restartedIssue(ctx, c.Issue, working)
	return waits != nil, err
}

func (s *server) restartedIssue(ctx context.Context, issue string, working phase.Phase) (recorded *record.Issue, waits *slotWait, err error) {
	err = store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		waits = nil
		var err error
		if recorded, err = s.records.Issue(ctx, tx, issue); err != nil || recorded == nil || !record.KeepsSlot(*recorded) {
			return err
		}
		slots, err := s.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			if slot.Issue == issue {
				return nil
			}
		}
		rows, err := blockers.Load(ctx, tx, s.records, s.dispatchProject, []string{issue})
		if err != nil {
			return err
		}
		waits = &slotWait{issue: issue, phase: working, waitsOn: blockers.Unfinished(rows, issue)}
		return nil
	})
	return recorded, waits, err
}

type slotWait struct {
	issue   string
	phase   phase.Phase
	waitsOn []string
}

const showsItsState = "`read_state` (`legion claims list`) shows its state"

func (w slotWait) slot() string {
	said := fmt.Sprintf("waits for an admission slot of %s, which holds none", w.issue)
	if len(w.waitsOn) > 0 {
		said += " and waits on " + strings.Join(w.waitsOn, ", ")
	}
	return said
}

func (w slotWait) stays(token claim.Token, state supervise.ClaimState, forgot string) string {
	left := ""
	if forgot != "" {
		left = " with its recorded session " + forgot + " left behind"
	}
	return fmt.Sprintf("%s stays %s%s, and the start of its phase %s %s; %s", token, state, left, w.phase, w.slot(), showsItsState)
}

func (w slotWait) runs(token claim.Token) string {
	return fmt.Sprintf("%s is back in a new session, and the task of its phase %s %s; %s", token, w.phase, w.slot(), showsItsState)
}

func (s *server) machineRetry(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, fresh bool,
	forgot string, by supervise.Asker) (status int, notRestarted string, started, ok bool) {
	underWay, stopping, err := s.startUnderWay(r, m, token, "retry", supervise.RequestAskedRetry{Claim: token, FreshSession: fresh, By: by})
	switch {
	case stopping != "":
		return s.refusedAfterTheForget(w, r, m, token, forgot, stopping, func() { s.refuse(w, r, http.StatusServiceUnavailable, stopping) })
	case underWay:
		return http.StatusAccepted, "", true, true
	case err != nil && !refusedByTheMachine(err):
		s.operationFailure(w, r, by, "retry", token, failedAfterTheForget(err, token, forgot))
		return 0, "", false, false
	case err != nil:
		return s.refusedAfterTheForget(w, r, m, token, forgot, err.Error(), func() { s.operationFailure(w, r, by, "retry", token, err) })
	}
	return http.StatusOK, "", true, true
}

func refusedByTheMachine(err error) bool {
	var refused *supervise.RefusedError
	return errors.As(err, &refused) || errors.Is(err, wait.ErrWaiting)
}

func failedAfterTheForget(err error, token claim.Token, forgot string) error {
	if forgot == "" {
		return err
	}
	return fmt.Errorf("%w%s", err, leftBehind(token, forgot))
}

func leftBehind(token claim.Token, forgot string) string {
	if forgot == "" {
		return ""
	}
	return fmt.Sprintf("; %s had already left its recorded session %s behind for a fresh session, so the agent starts in a new session once it is started", token, forgot)
}

func (s *server) refusedAfterTheForget(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, forgot,
	refusal string, asBefore func()) (status int, notRestarted string, started, ok bool) {
	if forgot == "" {
		asBefore()
		return 0, "", false, false
	}
	if at, below := s.answersAsBefore(r); below {
		asBefore()
		s.servedAsBefore(r, at, token, servedTheRefusal)
		return 0, "", false, false
	}
	state := m.View().State
	s.log.Warn("api: a fresh session left the claim's recorded session behind, and its start was refused",
		"claim", token, "session", forgot, "state", state, "refusal", refusal)
	return http.StatusOK, fmt.Sprintf("%s left its recorded session %s behind for a fresh session, and its start was refused: %s. It is %s now, with no session recorded; %s",
		token, forgot, refusal, state, showsItsState), false, true
}
