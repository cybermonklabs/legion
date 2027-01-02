package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const keptRoleMessageHoldBound = time.Hour

const keptCopyReportBound = 2*time.Hour + 5*time.Minute

const keptCopyNoHolder = "Envoy found no live session that holds the role after its "

const keptRoleMessageUndecided = "an attempt to send them got no decision"

type keptRoleMessage struct {
	what    string
	subject string
	who     string
	after   string
	took    string
	role    claim.Role
	message string
	kept    string
	fields  []any
	over    func(ctx context.Context, tx pgx.Tx, issue record.Issue, change *record.RunRetro) (string, error)
}

type keptRoleMessageUndelivered struct {
	what    string
	why     string
	cause   error
	refusal error
	doubt   string
}

func (e *keptRoleMessageUndelivered) Error() string {
	outcome := " is not delivered, because "
	if e.doubt != "" {
		outcome = " ended with no word whether it was delivered, because "
	}
	said := e.what + outcome + e.why + ": " + e.cause.Error()
	if e.refusal != nil {
		said += "; its last send was refused: " + e.refusal.Error()
	}
	return said
}

func (e *keptRoleMessageUndelivered) Unwrap() error { return e.cause }

func (e *keptRoleMessageUndelivered) reason() string {
	if e.refusal != nil {
		return e.why + "; its last send was refused"
	}
	return e.why
}

func (r *outbox) logUndelivered(message string, ended *keptRoleMessageUndelivered, fields []any) {
	line, why := "no live session holds the role", ended.why
	switch {
	case ended.refusal != nil:
		line, why = "its last send was refused", why+"; the refusal: "+ended.refusal.Error()
	case errors.Is(ended, errKeptRoleMessageWorkOver):
		line = "the work it is about has ended"
	case errors.Is(ended, errKeptRoleMessageDropped):
		line = "Envoy dropped the copy it kept for the role"
	case errors.Is(ended, errKeptRoleMessageUnreported):
		line = "Envoy sent no report of the copy it kept for the role"
	}
	outcome := " finished undelivered: "
	if ended.doubt != "" {
		outcome = " finished with no word whether it was delivered: "
	}
	r.log.Info(message+outcome+line, append(fields, "why", why)...)
}

var (
	errKeptRoleMessagePastItsHour   = errors.New("the message's hour has passed")
	errKeptRoleMessageRoleNotComing = errors.New("the role's claim failed to start or is over")
	errKeptRoleMessageWorkOver      = errors.New("the work that the message is about has ended")
	errKeptRoleMessageDropped       = errors.New("Envoy dropped the copy it kept for the role")
	errKeptRoleMessageUnreported    = errors.New("Envoy sent no report of the copy it kept for the role")
)

type keptCopyDeadline struct {
	message keptRoleMessage
}

func (e *keptCopyDeadline) Error() string { return errKeptRoleMessageUnreported.Error() }
func (e *keptCopyDeadline) Unwrap() error { return errKeptRoleMessageUnreported }

type pastItsHour struct{ after string }

func (e pastItsHour) Error() string { return "the hour after " + e.after + " has passed" }

func (pastItsHour) Is(target error) bool { return target == errKeptRoleMessagePastItsHour }

func (r *outbox) keptRoleMessageEnded(ctx context.Context, token claim.Token, launch claimLaunch, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	view := launch.view
	if launch.machine == nil {
		stored, err := r.heldClaim(ctx, nil, token)
		if err != nil {
			return nil, err
		}
		view = stored
	}
	gone, err := r.claimNotComing(ctx, view)
	if err != nil {
		return nil, err
	}
	if gone != "" {
		return &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageRoleNotComing,
			why: fmt.Sprintf("%s's claim %s, so no session of it will hold the role again", m.who, gone)}, nil
	}
	return nil, nil
}

func (r *outbox) keptRoleMessageWorkOver(ctx context.Context, row record.OutboxRow, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	why, err := store.ReadOnly(ctx, r.pool, "read whether the work that a kept message is about has ended", func(ctx context.Context, tx pgx.Tx) (string, error) {
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return "", err
		}
		root, err := r.records.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return "", err
		}
		switch end, err := record.WorkEnded(ctx, r.records, tx, *issue, root); {
		case err != nil:
			return "", err
		case end == record.WorkEndLeft:
			return issue.Key + " left the workflow", nil
		case end == record.WorkEndRootDone:
			return fmt.Sprintf("the root %s of %s closed done", root.Key, issue.Key), nil
		case end == record.WorkEndRootStopped:
			return fmt.Sprintf("the stop of the root %s reached %s", root.Key, issue.Key), nil
		}
		change, err := r.records.NewestRunRetro(ctx, tx, issue.Key)
		if err != nil {
			return "", err
		}
		newRun, err := r.records.RunBeganAfter(ctx, tx, *issue, change, row.CreatedAt)
		if err != nil {
			return "", err
		}
		if newRun {
			return fmt.Sprintf("a new run of %s started after %s", issue.Key, m.after), nil
		}
		if m.over == nil {
			return "", nil
		}
		return m.over(ctx, tx, *issue, change)
	})
	if err != nil || why == "" {
		return nil, err
	}
	return &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageWorkOver, why: why}, nil
}

func (r *outbox) finishedStepSince(ctx context.Context, tx pgx.Tx, issue record.Issue, change *record.RunRetro, token claim.Token, since time.Time) (bool, error) {
	runs, err := r.records.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return false, err
	}
	runs = slices.DeleteFunc(runs, func(run record.Run) bool {
		return run.Claim != token || run.Ref.Generation() != issue.Generation && (change == nil || run.StartedAt.Before(change.StartedAt))
	})
	plan, err := r.records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	tasks := map[string]bool{}
	for _, run := range runs {
		tasks[run.Ref.Task().String()] = true
	}
	if _, agent, named := token.Cut(); named && plan != nil {
		for task, steps := range plan.Steps {
			if slices.ContainsFunc(steps, func(step record.PlanStep) bool { return step.AgentName() == agent }) {
				tasks[task] = true
			}
		}
	}
	if len(tasks) != 1 {
		return false, nil
	}
	rows, err := r.records.Phases(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(runs, func(run record.Run) bool {
		if run.Ref.Kind() != record.PlaceStep || run.StartedAt.Before(since) {
			return false
		}
		row, found := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Position())
		return found == record.RowOfTheStep && !row.CompletedAt.Before(run.StartedAt)
	}) {
		return true, nil
	}
	return workflowcore.CompletedStepSince(ctx, tx, issue.Key, token, since)
}

func (r *outbox) keptRoleMessagePastItsHour(row record.OutboxRow, launch claimLaunch) bool {
	start := row.CreatedAt
	if launch.machine != nil && launch.view.LastReady.After(start) {
		start = launch.view.LastReady
	}
	return r.now().Sub(start) >= keptRoleMessageHoldBound
}

func refusesMessage(err error) bool {
	if fault := (*notify.SetupError)(nil); errors.As(err, &fault) {
		return false
	}
	return errors.Is(err, notify.ErrPublishRefused) || errors.Is(err, notify.ErrNoHolder)
}

func (r *outbox) claimNotComing(ctx context.Context, view supervise.ClaimView) (string, error) {
	switch view.State {
	case supervise.StateFailed:
		return "failed to start", nil
	case supervise.StateExhausted:
		return "exhausted its retries", nil
	case supervise.StateQueued:
		over, err := r.overClaimsOf(ctx, view.Issue)
		if err != nil {
			return "", fmt.Errorf("read whether claim %s is over: %w", view.Token, err)
		}
		if over[view.Token] {
			return "is over", nil
		}
	}
	return "", nil
}

func (r *outbox) overClaimsOf(ctx context.Context, issue string) (map[claim.Token]bool, error) {
	var claims []record.IssueClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		claims, err = r.records.IssueClaims(ctx, tx, r.project, issue)
		return err
	}); err != nil {
		return nil, err
	}
	over := make(map[claim.Token]bool)
	for _, c := range claims {
		if c.Over {
			over[c.Token] = true
		}
	}
	return over, nil
}

func (r *outbox) publishKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	if before, sent := r.sentBefore(ctx, row); sent {
		if before.published.Kept && before.published.Reported {
			return r.keptCopyHeld(ctx, row, m)
		}
		if before.published.Kept {
			r.log.Info(m.kept, m.fields...)
		}
		return nil, nil
	}
	if row.FirstPublish != nil {
		kept, err := r.keptCopyOf(ctx, row)
		if err != nil {
			return nil, err
		}
		if !kept.Until.IsZero() || kept.Dropped != "" || kept.Taken {
			return r.keptCopyReported(ctx, row, m, kept)
		}
		delivered, err := store.ReadOnly(ctx, r.pool, "read whether a kept message is recorded as delivered", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return r.records.DeliveryRecorded(ctx, tx, row.ID)
		})
		if err != nil || delivered {
			return nil, err
		}
	}
	ended, err := r.sendKeptToRole(ctx, row, token, m)
	if err != nil || ended == nil {
		return nil, err
	}
	undecided := row.FirstPublish != nil
	if !undecided {
		if undecided, err = r.undecidedBefore(ctx, row); err != nil {
			return nil, err
		}
	}
	switch {
	case undecided:
		ended.doubt = keptRoleMessageUndecided
	case errors.Is(ended, errKeptRoleMessagePastItsHour):
		ended.why += fmt.Sprintf(" and no session of %s took %s", m.who, m.took)
	}
	return ended, nil
}

func (r *outbox) undecidedBefore(ctx context.Context, row record.OutboxRow) (bool, error) {
	return store.ReadOnly(ctx, r.pool, "read whether an attempt of a kept message got no decision", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.UndecidedBefore(ctx, tx, row.ID)
	})
}

func (r *outbox) keptCopyOf(ctx context.Context, row record.OutboxRow) (record.KeptCopy, error) {
	return store.ReadOnly(ctx, r.pool, "read what the listener reported of a kept message's copy", func(ctx context.Context, tx pgx.Tx) (record.KeptCopy, error) {
		return record.KeptCopyOf(ctx, tx, row.ID)
	})
}

func (r *outbox) sendKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	launch, err := r.deliveryLaunchOf(ctx, token)
	if err != nil {
		return nil, err
	}
	if ended, err := r.keptRoleMessageEnded(ctx, token, launch, m); err != nil || ended != nil {
		return ended, err
	}
	if ended, err := r.keptRoleMessageWorkOver(ctx, row, m); err != nil || ended != nil {
		return ended, err
	}
	if launch.parked {
		return nil, r.parkedWait(launch.turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			m.subject, m.role, launch.turn.UTC().Format(time.RFC3339)))
	}
	if launch.bootStart {
		return nil, bootStartWait(m.subject, launch.view, launch.bootUntil)
	}
	taken, err := r.publishKept(ctx, row, notify.RoleTopicPrefix+string(token), m.message, m.message, m.role)
	if r.keptRoleMessagePastItsHour(row, launch) {
		if refusesMessage(err) && !messageRefused(row.Kind, err) {
			ended := &keptRoleMessageUndelivered{what: m.what, cause: pastItsHour{after: m.after},
				why: "the hour after " + m.after + " passed"}
			if !errors.Is(err, notify.ErrNoHolder) && !errors.Is(err, notify.ErrHolderUnresponsive) {
				ended.refusal = err
			}
			return ended, nil
		}
		if err != nil {
			err = &sendPastItsHour{err}
		}
	}
	switch _, over := unreadEnd(taken, err); {
	case over || err == nil:
		if taken.Kept && taken.Reported && err == nil {
			return r.keptCopyHeld(ctx, row, m)
		}
		if taken.Kept {
			r.log.Info(m.kept, m.fields...)
		}
		return nil, nil
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return nil, wait.Errorf("%s waits for a session to hold its %s's role: %w", m.subject, m.role, err)
	}
	return nil, fmt.Errorf("publish %s to its %s: %w", m.subject, m.role, err)
}

func (r *outbox) keptCopyHeld(ctx context.Context, row record.OutboxRow, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	kept, err := r.keptCopyOf(ctx, row)
	if err != nil {
		return nil, err
	}
	if kept.Until.IsZero() {
		kept.Until = r.now().Add(keptCopyReportBound).UTC()
	}
	return r.keptCopyReported(ctx, row, m, kept)
}

func (r *outbox) keptCopyReported(ctx context.Context, row record.OutboxRow, m keptRoleMessage, kept record.KeptCopy) (*keptRoleMessageUndelivered, error) {
	switch {
	case kept.Dropped != "":
		undecided, err := r.undecidedBefore(ctx, row)
		if err != nil {
			return nil, err
		}
		return keptCopyDropped(m, kept.Dropped, undecided), nil
	case kept.Taken:
		r.log.Info(m.kept, m.fields...)
		return nil, nil
	case !r.now().Before(kept.Until):
		return nil, &keptCopyDeadline{message: m}
	}
	return nil, keptCopyWait(m, kept.Until)
}

func keptCopyWait(m keptRoleMessage, deadline time.Time) error {
	return wait.Until(deadline, fmt.Sprintf("%s is kept for its %s's next holder, and its row waits for the listener's report of that copy until %s",
		m.subject, m.role, deadline.UTC().Format(time.RFC3339)))
}

func keptCopyDropped(m keptRoleMessage, dropped string, undecided bool) *keptRoleMessageUndelivered {
	ended := &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageDropped,
		why: fmt.Sprintf("Envoy kept it for the next session of %s and dropped it: %s", m.who, dropped)}
	switch {
	case undecided:
		ended.doubt = keptRoleMessageUndecided
	case !strings.HasPrefix(dropped, keptCopyNoHolder) || !strings.HasSuffix(dropped, " ended"):
		ended.doubt = "the cause Envoy gave is not that it found no live session that holds the role"
	}
	return ended
}

func (r *outbox) finishKeptCopyDeadline(ctx context.Context, row record.OutboxRow, m keptRoleMessage) error {
	return r.finishing(ctx, row, func(ctx context.Context, tx pgx.Tx) error {
		kept, err := record.LockLeasedKeptCopy(ctx, tx, row)
		if errors.Is(err, record.ErrOutboxLeaseLost) {
			return nil
		}
		if err != nil {
			return err
		}
		var ended *keptRoleMessageUndelivered
		switch {
		case kept.Taken:
			return r.finishRefusedRow(ctx, tx, row, func() { r.log.Info(m.kept, m.fields...) })
		case kept.Dropped != "":
			undecided, err := r.records.UndecidedBefore(ctx, tx, row.ID)
			if err != nil {
				return err
			}
			ended = keptCopyDropped(m, kept.Dropped, undecided)
		case r.now().Before(kept.Until):
			_, err := r.records.RetryLeasedOutbox(ctx, tx, row.ID, row.LeaseToken, kept.Until, keptCopyWait(m, kept.Until).Error(), nil)
			return err
		default:
			ended = &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageUnreported,
				why: fmt.Sprintf("Envoy kept it for the next session of %s, and the daemon waited for Envoy's report of that copy until %s",
					m.who, kept.Until.UTC().Format(time.RFC3339)),
				doubt: "the daemon received neither a take receipt nor a dead letter before the deadline"}
		}
		var told func()
		switch row.Kind {
		case record.OutboxKindHookPrompt:
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				return err
			}
			if err := r.recordHookPromptUndelivered(ctx, tx, row, payload.(record.HookPrompt), ended); err != nil {
				return err
			}
		case record.OutboxKindPhaseEnded:
			told = func() { r.logUndelivered("outbox phase-ended message", ended, m.fields) }
		case record.OutboxKindCapPrompt:
			told = func() { r.logUndelivered("outbox cap prompt", ended, m.fields) }
		}
		return r.finishRefusedRow(ctx, tx, row, told)
	})
}
