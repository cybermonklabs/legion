package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// retryStart serves a plain retry of a queued or failed claim. The effect may restart the issue's
// phase so the role has work, or retry the claim directly. A start that waits for an admission
// slot names the wait for callers that can read it.
func (s *server) retryStart(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker) (status int, notRestarted string, ok bool) {
	return s.serveRecoveryStart(w, r, m, token, s.retryStartEffect(r.Context(), m, token, false, by, nil))
}

func (s *server) serveRecoveryStart(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, result recoveryStart) (int, string, bool) {
	if result.refusal != nil {
		s.writeRecoveryRefusal(w, r, result.refusal)
		return 0, "", false
	}
	if result.oldRefusal != nil {
		if at, below := s.answersAsBefore(r); below {
			if result.oldOperation != nil {
				s.operationFailure(w, r, result.oldOperation.by, result.oldOperation.request, token, result.oldOperation.err)
			} else {
				s.writeRecoveryRefusal(w, r, result.oldRefusal)
			}
			s.servedAsBefore(r, at, token, servedTheRefusal)
			return 0, "", false
		}
		state := m.View().State
		s.log.Warn("api: a fresh session left the claim's recorded session behind, and its start was refused",
			"claim", token, "session", result.forgot, "state", state, "refusal", result.refusalText)
		result.note = refusedAfterForgetNote(token, result.forgot, result.refusalText, state)
	}
	if result.waiting {
		result.note = s.waitNamed(r, token, result.note)
	}
	return result.status, result.note, true
}

// restartWorkedPhase starts again the phase the claim's role works, which is what hands a
// relaunched phase worker that phase's task. Both recoveries run it: the retry of a failed or
// queued agent (retryStartEffect), and the fresh session of a phase worker that comes back owing
// no task (startFreshEffect). restarted is false if no phase start reaches the agent.
//
//   - for an operator or controller, an issue held for that worker's own role (a running step of the role held at the phase the
//     issue is held from, record.Issue.RunningAt, at step a role the deployment or the issue's
//     plan defines, or the step a stop of its task ended there, record.Store.StoppedStep:
//     worksPhase) is
//     retried as its architect's retry_or_escalate retries it (intake.RetryOrEscalate): the phase
//     it was held from comes back, and its role is started on it. The retry names the held task
//     the retried claim is of, if any (heldTaskOfClaim), whatever the plan's count of tasks, at
//     whatever phase its hold is from, so it releases that task alone, whether the issue itself
//     stands held or another of its tasks runs; where it is of none, it names none, and the
//     workflow judges it as an owner's retry that names none;
//   - an issue standing in that worker's own phase has that phase started again
//     (intake.RestartPhase). It is where an operator's stop leaves an issue, since a stop is no
//     death and holds nothing, and where a failure the workflow could not hold leaves one.
//     Daemon recovery always asks to restart, not to release a hold; the workflow can refuse it.
//
// Either way the start is the workflow's, so a restart that ran reports 202, for its caller to
// answer with the claim as it is until that start runs. A restart that did not run returns a
// refusal without writing it. The retry gives it as its own answer (retryStart), while the fresh
// session has already started the agent and answers success with the refusal named in it
// (freshSessionEffect). beforeRestart is only for a recovery whose first write is this restart's
// fact. A restart that leaves the issue held relaunched
// nothing (a lingering tree's members stay where they stood), so it is refused naming the issue
// rather than reported as a restart. So is one that moved the issue to awaiting_children: a
// Dispatch child of it is open, so the workflow started no phase of it and holds the start
// instead (workflow's awaitChildren, dispatch://INFRA-3320 R9), and the answer says that the issue
// waits on its children, naming them through the reason the held start keeps, and where the
// return takes it: a held testing, reviewing or accepting (record.ReturnsPastImplementing) to the
// first step of its walk after implementing where that step stands at or before that start,
// testing on today's line, and to that start where the walk holds no such step or its pull
// request merged during the wait (record.ReturnStep, R12); a held planning or implementing to
// that start. The answer says this without reading the walk.
//
// A restart that ran can still start nothing yet: the workflow writes the worker's start marked
// for the issue's admission slot wherever the issue's phase keeps one (workflow.StartOrOwe), and
// the outbox runs no such row while the issue holds no slot (record's outboxInOrder). So the slot
// is read after the restart is applied, with the issue's record (restartedIssue), and a start
// that waits for it is reported as waits, for the caller to name in its answer: before
// dispatch://INFRA-5649 the answer said nothing of it, and the controller read a restart that had
// not happened. The line this logs says the start waits and for what.
func (s *server) restartWorkedPhase(ctx context.Context, token claim.Token, c supervise.Claim, fresh bool, by supervise.Asker,
	beforeRestart func(context.Context) *Refusal) (status int, refusal *Refusal, waits *slotWait, restarted bool) {
	if !isPhaseWorker(c.Role) || s.pool == nil {
		return 0, nil, nil, false
	}
	if stopping := s.stopRefusal("retry"); stopping != "" {
		return 0, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}, nil, true
	}
	recorded, err := s.recordedIssue(ctx, c.Issue)
	if err != nil {
		s.logContextFailure(ctx, err, "api: read the issue of a phase worker to retry", "claim", token)
		return 0, &Refusal{Status: http.StatusInternalServerError, Message: fmt.Sprintf("could not read %s's record: %v", c.Issue, err)}, nil, true
	}
	held, heldOfClaim, err := s.heldTaskOfClaim(ctx, recorded, c.Role, c.Token)
	if err != nil {
		s.logContextFailure(ctx, err, "api: read the held tasks of a phase worker to retry", "claim", token)
		return 0, &Refusal{Status: http.StatusInternalServerError, Message: fmt.Sprintf("could not read %s's plan: %v", c.Issue, err)}, nil, true
	}
	works := heldOfClaim
	if !works {
		if works, err = s.worksPhase(ctx, recorded, c.Role); err != nil {
			s.logContextFailure(ctx, err, "api: read the steps of a phase worker to retry", "claim", token)
			return 0, &Refusal{Status: http.StatusInternalServerError, Message: fmt.Sprintf("could not read %s's steps: %v", c.Issue, err)}, nil, true
		}
	}
	if !works {
		return 0, nil, nil, false
	}
	working := record.StandsAt(*recorded)
	if heldOfClaim {
		working = held.From
	}
	// The workflow fences the retry by the actual claim, including the role's own claim.
	restart := intake.RestartPhase{Issue: c.Issue, Role: c.Role, FreshSession: fresh, Claim: c.Token}
	if by == supervise.AskedByDaemon {
		restart.Asker = by
	}
	fact := intake.Fact(restart)
	if by != supervise.AskedByDaemon && (heldOfClaim || recorded.Phase == phase.Held) {
		fact = intake.RetryOrEscalate{Issue: c.Issue, Decision: intake.RetryDecision, Task: held.Task, Claim: c.Token}
	}
	if beforeRestart != nil {
		if refusal := beforeRestart(ctx); refusal != nil {
			return 0, refusal, nil, true
		}
	}
	result, err := s.apply(ctx, "api", requestFactID("operator/retry"), fact)
	if err != nil {
		s.logContextFailure(ctx, err, "api: apply the operator's retry of a phase", "claim", token, "issue", c.Issue)
		return 0, &Refusal{Status: http.StatusInternalServerError, Message: fmt.Sprintf("could not retry %s's phase %s: %v", c.Issue, working, err)}, nil, true
	}
	if result.Refusal != nil {
		return 0, &Refusal{Status: result.Refusal.Status, Message: result.Refusal.Message}, nil, true
	}
	after, waits, err := s.restartedIssue(ctx, c.Issue, working)
	if err != nil {
		s.logContextFailure(ctx, err, "api: read the issue after the operator's retry of its phase", "claim", token, "issue", c.Issue)
		return 0, &Refusal{Status: http.StatusInternalServerError, Message: fmt.Sprintf("could not read %s's record after the retry: %v", c.Issue, err)}, nil, true
	}
	if after != nil && after.Phase == phase.Held {
		return 0, &Refusal{Status: http.StatusConflict, Message: fmt.Sprintf("%s is still held after the retry of its phase %s, so nothing relaunched %s: its tree lingers, and a lingering tree's members stay where they stood", c.Issue, working, token)}, nil, true
	}
	if after != nil && after.Phase == phase.AwaitingChildren && after.ChildrenWait != nil {
		back := "the daemon goes back to that start by itself"
		if record.ReturnsPastImplementing(after.ChildrenWait.Start) {
			back = "the daemon takes it back by itself to the first step of its walk after implementing, where that step stands at or before that start (testing on today's line), or to that start where the walk holds none or its pull request merged during the wait (a merge into another issue's branch is no merge of it),"
		}
		return 0, &Refusal{Status: http.StatusConflict, Message: fmt.Sprintf("%s waits on its open children after the retry of its phase %s, so no phase of it was started for %s: the retry moved it to awaiting_children, holding the start of %s (%s), and %s once no Dispatch child of %s is open",
			c.Issue, working, token, after.ChildrenWait.Start, after.ChildrenWait.Reason, back, c.Issue)}, nil, true
	}
	if waits != nil {
		s.log.Info("api: a retry restarted a phase, and its start was not run: it waits for the issue's admission slot",
			"claim", token, "issue", c.Issue, "phase", working, "waitsOn", waits.waitsOn)
		return http.StatusAccepted, nil, waits, true
	}
	s.log.Info("api: a retry restarted a phase", "claim", token, "issue", c.Issue, "phase", working)
	return http.StatusAccepted, nil, nil, true
}

// worksPhase says whether role works a step of recorded at the phase it stands at
// (record.StandsAt), by the workflow's rule (record.WorksAt): a running step of the
// role stands there, held or not (record.Issue.RunsAt), or the issue is held there for its stopped
// task and the step the stop ended is the role's (record.Store.StoppedStep). The stop's step is
// read in a short read-only transaction of its own, and only for an issue held for its stopped
// task. A stopped task's step is no running step, and a retry of its role is the workflow's to
// refuse with the stop's own answer. A record the daemon does not hold works no step.
func (s *server) worksPhase(ctx context.Context, recorded *record.Issue, role claim.Role) (bool, error) {
	if recorded == nil {
		return false, nil
	}
	if recorded.RunsAt(record.StandsAt(*recorded), role) {
		return true, nil
	}
	if !record.HeldFor(*recorded, record.HoldTaskStopped) {
		return false, nil
	}
	var works bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		works, err = record.WorksAt(ctx, s.records, tx, *recorded, record.StandsAt(*recorded), role)
		return err
	})
	return works, err
}

// heldTaskOfClaim is the held task a retry of token, a claim of role on recorded, is of, read in a
// short read-only transaction of its own, whatever the count of tasks of the plan of recorded's
// run, and ok, whether recorded itself stands held or another of its tasks runs, so that the issue
// stands in that task's phase. It is the held task of the open run that claim runs
// (record.Store.RunOfClaim; a held task's run stays open while its hold stands) where that run is
// role's (record.Run.Role); and for a claim that runs no open run of role, the one held task whose
// held step is role's. Which tasks stand held is record.HeldTasks, the rule the owner's
// retry_or_escalate reads them by, less a stopped task and a task held for its children
// (record.HoldForChildren). Such a task is held for no claim's failure: the end of its children's
// work releases it, the workflow refuses its retry (intake.HeldParentWaitsBefore), and its issue
// stands at its retro on every line (record.StandsAt), where worksPhase reads it, while the hold is
// from merging on the line of the retro beside the merge and from retro on the other, so a retry
// that named it would answer the two lines apart. ok is false for an issue the daemon does not
// record, where its run holds no plan rows, where the claim's open run is of a task that is not so
// held, and where the claim runs no open run of role and no held task's step, or two or more, are
// role's: the retry then names no task.
func (s *server) heldTaskOfClaim(ctx context.Context, recorded *record.Issue, role claim.Role, token claim.Token) (held record.HeldTask, ok bool, err error) {
	if recorded == nil {
		return record.HeldTask{}, false, nil
	}
	err = store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := s.records.Plan(ctx, tx, recorded.Key, recorded.Generation)
		if err != nil || stored == nil {
			return err
		}
		ofRole := slices.DeleteFunc(record.HeldTasks(*recorded, stored), func(task record.HeldTask) bool {
			return task.Stopped || task.Role != role || task.Reason == record.HoldForChildren
		})
		run, ran, err := s.records.RunOfClaim(ctx, tx, recorded.Key, recorded.Generation, token)
		if err != nil {
			return err
		}
		if ran && run.Mark == record.RunOpen && run.Role == role {
			if at := slices.IndexFunc(ofRole, func(task record.HeldTask) bool { return task.Task == run.Ref.Task().String() }); at >= 0 {
				held, ok = ofRole[at], true
			}
			return nil
		}
		if len(ofRole) == 1 {
			held, ok = ofRole[0], true
		}
		return nil
	})
	if err != nil {
		return record.HeldTask{}, false, err
	}
	return held, ok, nil
}

// restartedIssue reads issue's record after the restart of its phase working, and, in the same
// read-only transaction, what the start that restart wrote waits for: the issue's admission slot,
// where the issue's phase keeps one (record.KeepsSlot) and no slot row names the issue
// (record.Store.Slots), which is the rule the outbox holds such a start by; and then the issues the
// mirror of Dispatch says it waits on that are not done (blockers.Load, blockers.Unfinished),
// which is what keeps a started issue from getting its slot back. waits is nil where the start
// waits for no slot, and for an issue the daemon does not record.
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

// slotWait is a phase start the workflow queued behind its issue's admission slot
// (restartWorkedPhase): the issue, the phase the start is for, and the issues the issue waits on
// that are not done, in the order Dispatch lists them.
type slotWait struct {
	issue   string
	phase   phase.Phase
	waitsOn []string
}

// showsItsState ends a sentence of what became of a claim: the list its state is published on,
// in the forms both callers have, and no moment of what comes next (askAgainLater says why).
const showsItsState = "`read_state` (`legion claims list`) shows its state"

// slot is the wait in words: the slot the issue does not hold, and the issues it waits on.
func (w slotWait) slot() string {
	said := fmt.Sprintf("waits for an admission slot of %s, which holds none", w.issue)
	if len(w.waitsOn) > 0 {
		said += " and waits on " + strings.Join(w.waitsOn, ", ")
	}
	return said
}

// stays is the sentence of a claim that runs nothing and is left so, its start waiting for the
// slot: one queued or failed, with the session a retry in a new session left behind named where
// there is one (forgot).
func (w slotWait) stays(token claim.Token, state supervise.ClaimState, forgot string) string {
	left := ""
	if forgot != "" {
		left = " with its recorded session " + forgot + " left behind"
	}
	return fmt.Sprintf("%s stays %s%s, and the start of its phase %s %s; %s", token, state, left, w.phase, w.slot(), showsItsState)
}

// runs is the sentence of a claim that runs again at once, in a new session, while the task of
// its phase waits for the slot.
func (w slotWait) runs(token claim.Token) string {
	return fmt.Sprintf("%s is back in a new session, and the task of its phase %s %s; %s", token, w.phase, w.slot(), showsItsState)
}

// refusedByTheMachine is whether err is the machine declining a start it was asked for: a state
// that does not allow it (supervise.RefusedError), or a wait, such as a tree whose cleanup is
// reserved (wait.ErrWaiting). A failed launch write is a failure, not a refusal.
func refusedByTheMachine(err error) bool {
	var refused *supervise.RefusedError
	return errors.As(err, &refused) || errors.Is(err, wait.ErrWaiting)
}

// failedAfterTheForget is err with leftBehind's words, for a failure the daemon answers as an
// error after a retry in a new session left the session behind: the claim changed, so the error
// says so.
func failedAfterTheForget(err error, token claim.Token, forgot string) error {
	if forgot == "" {
		return err
	}
	return fmt.Errorf("%w%s", err, leftBehind(token, forgot))
}

// leftBehind is what a failure after a retry in a new session adds to its error: the session the
// claim recorded is gone, so the agent starts in a new one (dispatch://INFRA-5649 R2). It is ""
// where no session was left behind.
func leftBehind(token claim.Token, forgot string) string {
	if forgot == "" {
		return ""
	}
	return fmt.Sprintf("; %s had already left its recorded session %s behind for a fresh session, so the agent starts in a new session once it is started", token, forgot)
}
