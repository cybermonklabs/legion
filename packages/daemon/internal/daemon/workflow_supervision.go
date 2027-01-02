package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const readyReleaseTimeout = 30 * time.Second

func (w *workflowRuntime) messageMarked(token claim.Token, mark time.Time) {
	if r := w.outboxWake.Load(); r != nil {
		r.supervisor.post(token, supervise.MessageMarked{Claim: token, At: mark})
	}
}

func (w *workflowRuntime) bootRelaunches(token claim.Token) bool {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return false
	}
	machine, ok := r.supervisor.supervisedMachine(token)
	return ok && machine.BootRelaunchOwed()
}

func (w *workflowRuntime) terminal(c supervise.Claim, state supervise.ClaimState) {
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	f := terminalFact(c, state)
	if w.heldBack(f) {
		return
	}
	err := w.applyLive(ctx, f, func(ctx context.Context) error { return w.applyTerminal(ctx, c, state) })
	w.settleLive(ctx, terminalUnappliedLine, terminalFactFailedAlert, f, err)
}

func (w *workflowRuntime) terminalUnapplied(ctx context.Context, c supervise.Claim, state supervise.ClaimState, cause error) {
	w.factUnapplied(ctx, terminalUnappliedLine, terminalFactFailedAlert, terminalFact(c, state), cause)
}

func (w *workflowRuntime) claimDurableState(c supervise.Claim, state supervise.ClaimState) {
	if w.taskIssues != nil && state == supervise.StateIdle && c.ServedEntry > 0 &&
		claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		w.readAdmittedTask(c.Issue)
	}
	if w.agentRuns != nil && (supervise.ClaimOver(&c) || !c.ProcessEndedAt().IsZero() ||
		c.Locator == nil && c.State == supervise.StateQueued) {
		w.agentRuns.Forgot(c.Token, !supervise.ClaimOver(&c) && c.Locator != nil && !supervise.IsGone(state))
	}
	if stopsChildArchitect(c) {
		w.terminal(c, architectStopped)
	}
	if w.taskClaimObservation(c, state) {
		return
	}
	if state == supervise.StateWorking || supervise.IsGone(state) {
		w.releaseStopped.settled(c.Token)
	}
	if state == supervise.StateReady || supervise.IsGone(state) {
		w.terminal(c, state)
	}
}

const architectStopped supervise.ClaimState = "stopped"

func stopsChildArchitect(c supervise.Claim) bool {
	return c.Role == claim.RoleArchitect && c.State == supervise.StateQueued && c.StopHolds() && !claim.IsTreeRoot(c.Issue, c.Tree)
}

func (w *workflowRuntime) applyTerminal(ctx context.Context, c supervise.Claim, state supervise.ClaimState) error {
	if c.Role == claim.RoleController {
		return nil
	}
	var fact intake.Fact
	switch state {
	case supervise.StateReady:
		ready := intake.ClaimReady{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Launch: c.Generation}
		if c.EndedWork.Tells() {
			ready.Relaunch = supervise.RelaunchSentence(c.EndedWork)
		}
		fact = ready
	case supervise.StateFailed, supervise.StateExhausted:
		fact = intake.ClaimFailedOf(c, w.limits)
	case architectStopped:
		fact = intake.ChildArchitectStopped{Issue: c.Issue, Claim: intake.NamedClaim(c), Generation: c.Generation}
	default:
		return fmt.Errorf("claim %s has non-terminal workflow state %s", c.Token, state)
	}
	_, err := intake.ApplyFact(ctx, w.pool, terminalSource, terminalEventID(c, state), fact, w.handlers...)
	if err != nil {
		return fmt.Errorf("apply %s for %s: %w", state, c.Token, err)
	}
	return nil
}

const terminalSource = "supervise"

// An exhausted claim's fact is keyed as the failed claim it is stored as, so that a daemon of the previous
// release, which reads the claim as failed, finds the fact applied at its boot and applies none again.
func terminalEventID(c supervise.Claim, state supervise.ClaimState) string {
	if state == supervise.StateExhausted {
		state = supervise.StateFailed
	}
	return fmt.Sprintf("supervise:%s:%d:%s", c.Token, c.Generation, state)
}

func (w *workflowRuntime) claimReady(c supervise.Claim) {
	if c.Role != claim.RoleArchitect {
		return
	}
	w.readied.add(c.Token)
}

func (w *workflowRuntime) taskConfirmed(ctx context.Context, c supervise.Claim) {
	if c.Pending != nil && c.Pending.TaskLaunch != nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	applying, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)
	defer cancel()
	fact := intake.TaskConfirmed{Issue: c.Issue, Role: c.Role, Generation: c.Generation}
	id, delivery := fmt.Sprintf("task-confirmed:%s:%d", c.Token, c.Generation), ""
	if p := c.Pending; p != nil {
		id, delivery = fmt.Sprintf("task-confirmed:%s:%s", c.Token, p.ID), p.ID
	}
	_, err := intake.ApplyFact(applying, w.pool, "supervise", id, fact, w.handlers...)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return
		}
		w.log.Warn("apply the confirmation of a task", "claim", c.Token, "error", err)
	}
	if w.taskConfirmedApplied != nil {
		w.taskConfirmedApplied(c.Token, delivery, err)
	}
}

type ownerToldStore struct {
	supervise.Store
	st      *store.Store
	records record.Store
}

func recordingOwnerTold(st *store.Store, records record.Store) ownerToldStore {
	return ownerToldStore{Store: st, st: st, records: records}
}

func (s ownerToldStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if d.OwnerStep == nil || d.ConfirmedAt.IsZero() {
		return s.Store.PutClaimAndDelivery(ctx, c, d)
	}
	var over bool
	err := s.st.TransactTask(ctx, c.Token, d.Kept, func(ctx context.Context, tx pgx.Tx) (err error) {
		var delivered bool
		if over, delivered, err = s.st.PutClaimAndDeliveryResultTx(ctx, tx, c, d); err != nil || !delivered {
			return err
		}
		return markOwnerToldTx(ctx, tx, s.records, c, d)
	})
	if err != nil {
		return false, err
	}
	return over, nil
}

type keptStartPrompt struct {
	Tree    string          `json:"tree"`
	Session string          `json:"session"`
	Kept    json.RawMessage `json:"kept"`
	First   bool            `json:"first,omitempty"`
}

func keptStartPromptKey(token claim.Token, generation uint64, sendID string) string {
	return fmt.Sprintf("kept-start-send:%s:%d:%s", token, generation, sendID)
}

func (s ownerToldStore) SaveKeptPrompt(ctx context.Context, c supervise.Claim, send runtime.Send, kept []byte, first bool) error {
	saved, err := json.Marshal(keptStartPrompt{Tree: c.Tree, Session: c.Session, Kept: kept, First: first})
	if err != nil {
		return fmt.Errorf("encode what the start of %s sent in %s: %w", c.Token, send.ID, err)
	}
	key := keptStartPromptKey(c.Token, c.Generation, send.ID)
	_, err = s.st.Pool().Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, key, string(saved))
	return err
}

func (s ownerToldStore) ReadKeptPrompt(ctx context.Context, c supervise.Claim, generation uint64, send runtime.Send, exact bool, at time.Time) error {
	key := keptStartPromptKey(c.Token, generation, send.ID)
	var saved string
	err := s.st.Pool().QueryRow(ctx, `select event_id from processed_events where source = $1`, key).Scan(&saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read what the start of %s sent in %s: %w", c.Token, send.ID, err)
	}
	var prompt keptStartPrompt
	if err := json.Unmarshal([]byte(saved), &prompt); err != nil {
		return fmt.Errorf("decode what the start of %s sent in %s: %w", c.Token, send.ID, err)
	}
	if !exact && !prompt.First {
		return nil
	}
	var kept record.KeptDecisions
	if err := json.Unmarshal(prompt.Kept, &kept); err != nil {
		return fmt.Errorf("decode what the start of %s told %s: %w", c.Token, prompt.Session, err)
	}
	return store.TransactKept(ctx, s.st.Pool(), "record a kept prompt received", func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := s.records.MarkProcessed(ctx, tx, "kept-start-read", key)
		if err != nil || !fresh {
			return err
		}
		receipt := fmt.Sprintf("kept-start:%s:%s:%s", c.Token, send.Delivery, prompt.Session)
		if _, err := record.TellTakenBackOfCatchUpWithGateApprovals(ctx, tx, s.records,
			prompt.Tree, receipt, string(c.Token), prompt.Session, kept, kept.GateApprovals, at); err != nil {
			return err
		}
		return record.MarkKeptToldTo(ctx, tx, s.records, receipt, prompt.Session)
	})
}

func markOwnerToldTx(ctx context.Context, tx pgx.Tx, records record.Store, c supervise.Claim, d supervise.Delivery) error {
	if d.OwnerStep == nil || d.ConfirmedAt.IsZero() {
		return nil
	}
	mark, ok := ownerToldMark(c, c.Session)
	if !ok {
		return nil
	}
	run, found, err := records.RunOfNotice(ctx, tx, c.Issue, record.NoticeStep(*d.OwnerStep))
	if err != nil || !found {
		return err
	}
	return records.MarkOwnerStepTold(ctx, tx, run.Ref, mark)
}

func (w *workflowRuntime) sessionLost(c supervise.Claim, cause supervise.SessionLoss, detail string) {
	w.applySessionFact(c, fmt.Sprintf("session-lost:%s:%s", c.Token, c.Abandoned.Session),
		intake.SessionLost{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Detail: detail, Cause: cause, Session: c.Abandoned.Session},
		"apply a claim's lost session", false)
}

func (w *workflowRuntime) sessionStoreFault(c supervise.Claim, detail string) {
	w.applySessionFact(c, fmt.Sprintf("session-store-fault:%s:%d", c.Token, time.Now().UnixNano()),
		intake.SessionStoreFault{Issue: c.Issue, Role: c.Role, Detail: detail}, "apply a session store fault", false)
}

func (w *workflowRuntime) claimWriteRefused(r supervise.WriteRefusal) {
	c := r.Claim
	w.applySessionFact(c, fmt.Sprintf("claim-write-refused:%s:%d:%s:%s", c.Token, c.Generation, r.SQLState, r.Constraint),
		intake.ClaimWriteRefused{Issue: c.Issue, Role: c.Role, Tree: c.Tree, Store: r.Store, Stored: r.Stored, Refused: c.State,
			Generation: c.Generation, SQLState: r.SQLState, Constraint: r.Constraint},
		"apply a claim write the store refused", true)
}

func (w *workflowRuntime) applySessionFact(c supervise.Claim, id string, fact intake.Fact, what string, repeats bool) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if repeats {
			if applied, err := intake.Applied(ctx, w.pool, "supervise", []string{id}); err == nil && applied[id] {
				return
			}
		}
		if _, err := intake.ApplyFact(ctx, w.pool, "supervise", id, fact, w.handlers...); err != nil {
			w.log.Warn(what, "claim", c.Token, "error", err)
		}
	}()
}

func (w *workflowRuntime) providerErrorRunReached(c supervise.Claim, reason string) {
	if c.Issue == "" || claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		return
	}
	notice := record.Notice{Kind: record.ProviderErrorsNotice, Role: c.Role, Reason: reason}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			row, err := record.NewOutboxRow(c.Issue, notice, time.Now().UTC())
			if err != nil {
				return err
			}
			return w.records.Enqueue(ctx, tx, row)
		}); err != nil {
			w.log.Warn("queue the provider-errors notice of a run of provider errors", "claim", c.Token, "error", err)
		}
	}()
}

func (w *workflowRuntime) queueArchitectFailure(ctx context.Context, tx pgx.Tx, c supervise.Claim, deaths bool) error {
	notice := architectFailingNotice(c, w.limits)
	if deaths {
		notice = architectDyingNotice(c, w.limits)
	}
	row, err := record.NewOutboxRow(c.Issue, notice, w.clockNow())
	if err != nil {
		return err
	}
	if err := w.records.Enqueue(ctx, tx, row); err != nil || deaths || !claim.IsTreeRoot(c.Issue, c.Tree) {
		return err
	}
	return w.tellRootArchitectCannotStart(ctx, tx, c)
}

func architectFailingNotice(c supervise.Claim, limits supervise.Limits) record.Notice {
	cause := cmp.Or(string(c.PendingCause), string(supervise.CauseLaunchRefused))
	if c.LastStartFailure != "" && !c.LastStartFailureAt.Before(c.LastDeathAt) {
		cause = string(supervise.CauseLaunchRefused)
	}
	return record.Notice{Kind: "worker-died", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("The last %d launches of the architect of %s failed. The daemon keeps launching it at a capped interval until it starts or a stop ends it.",
			c.Budgets.LaunchFailures, c.Issue),
		Failure: &record.NoticeFailure{
			Cause: cause, Detail: record.ArchitectLaunchesFailing,
			StartFailure: c.LastStartFailure, Death: c.LastDeathCause,
			LaunchFailures: record.FailureBudget{Count: c.Budgets.LaunchFailures, Limit: limits.LaunchFailures},
		},
	}
}

func architectDyingNotice(c supervise.Claim, limits supervise.Limits) record.Notice {
	return record.Notice{Kind: "worker-died", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("The architect of %s died with work outstanding %d times with no turn ended between. The daemon keeps launching it until a turn ends or a stop ends it.",
			c.Issue, c.Budgets.Deaths),
		Failure: &record.NoticeFailure{
			Cause: string(supervise.CauseDied), Detail: record.ArchitectDiesWithWork, Death: c.LastDeathCause,
			Deaths: record.FailureBudget{Count: c.Budgets.Deaths, Limit: limits.LaunchFailures},
		},
	}
}

const stallBackstopNotice = "worker-stalled"

func (s *supervision) promptAnswersReached(ctx context.Context, c supervise.Claim, reason string) (bool, error) {
	if c.Issue == "" || s.plan.enqueue == nil {
		s.log.Warn("supervise: a pending task keeps failing with an answer, and this daemon has no owner of its issue to tell",
			"claim", c.Token, "issue", c.Issue, "reason", reason)
		return false, nil
	}
	written, err := s.plan.enqueue(ctx, c.Issue, record.Notice{Kind: stallBackstopNotice, Role: c.Role, Reason: reason})
	if err == nil && !written {
		s.log.Warn("supervise: a pending task of a claim of another project's issue keeps failing with an answer; no owner is told",
			"claim", c.Token, "issue", c.Issue, "reason", reason)
	}
	return written, err
}

func (w *workflowRuntime) releaseReadied(ctx context.Context) {
	for {
		architects, ok := w.readied.take(ctx)
		if !ok {
			return
		}
		if len(architects) == 0 {
			continue
		}
		release, cancel := context.WithTimeout(ctx, readyReleaseTimeout)
		err := w.outbox.releaseWaiting(release, architects...)
		cancel()
		if err != nil && ctx.Err() == nil {
			w.log.Error("release the notices waiting for ready architects", "architects", architects, "error", err)
		}
	}
}
