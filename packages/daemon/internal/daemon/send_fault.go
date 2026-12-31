package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fleetalert"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

const (
	setupFaultAlertAfter = time.Hour
	undecidedAlertAfter  = 15 * time.Minute
)

var (
	listenerFaults    = []string{record.FaultOverdue}
	roleServiceFaults = append([]string{record.FaultUndecided}, notify.SetupFaults...)
)

type overdueSend struct {
	mark record.SendFault
	error
}

func (e *overdueSend) Unwrap() error { return e.error }

func (r *outbox) settleSendFault(ctx context.Context, tx pgx.Tx, row record.OutboxRow, cause error) error {
	if !row.Kind.WaitsForRole() {
		return nil
	}
	var met *record.SendFault
	setup, undecided, overdue := (*notify.SetupError)(nil), (*notify.UndecidedError)(nil), (*overdueSend)(nil)
	switch {
	case errors.As(cause, &overdue):
		met = &overdue.mark
	case errors.As(cause, &setup):
		met = &record.SendFault{Fault: setup.Fault, Role: setup.Role, Since: r.now().UTC()}
	case errors.As(cause, &undecided) && r.notices.WaitsForAnswer():
		met = &record.SendFault{Fault: record.FaultUndecided, Role: undecided.Role, Answer: undecided.Answer, Since: r.now().UTC()}
		if undecided.AfterMS > 0 {
			met.NotBefore = undecided.NotBefore(met.Since)
		}
	case cause == nil, refusesMessage(cause), errors.Is(cause, wait.ErrWaiting) && (!row.Kind.KeptForRole() || r.notices.WaitsForAnswer()):
	default:
		return nil
	}
	return r.records.SettleSendFault(ctx, tx, row.ID, row.LeaseToken, met)
}

func sendFaultAlert(fault string) (fleetalert.Case, time.Duration) {
	switch fault {
	case record.FaultUndecided:
		return fleetalert.SendUndecided, undecidedAlertAfter
	case record.FaultOverdue:
		return fleetalert.SendOverdue, keptRoleMessageHoldBound
	}
	return fleetalert.SendFault(fault), setupFaultAlertAfter
}

func (r *outbox) watchSendFaults(ctx context.Context) {
	if r.sendAlerts == nil {
		return
	}
	met, left := listenerFaults, roleServiceFaults
	if r.notices.WaitsForAnswer() {
		met, left = left, met
	}
	if !r.sendFaultsDropped {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.DropSendFaults(ctx, tx, r.dispatchProject, left)
		}); err != nil {
			if ctx.Err() == nil {
				r.log.Error("outbox sweep could not drop what role messages waited for in the time with the other side; the next sweep tries again", "error", err)
			}
			return
		}
		r.sendFaultsDropped = true
	}
	for _, fault := range left {
		alert, _ := sendFaultAlert(fault)
		r.sendAlerts.Close(alert, "")
	}
	waiting, err := store.ReadOnly(ctx, r.pool, "read the faults that role messages wait for", func(ctx context.Context, tx pgx.Tx) ([]record.WaitingFault, error) {
		return r.records.SendFaults(ctx, tx, r.dispatchProject)
	})
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("outbox sweep could not read what role messages wait for; the next sweep tries again", "error", err)
		}
		return
	}
	holds := map[string]bool{}
	for _, fault := range waiting {
		holds[fault.Fault] = true
		alert, after := sendFaultAlert(fault.Fault)
		if r.now().Sub(fault.Since) < after {
			continue
		}
		about := []any{"fault", fault.Fault, "roles", fault.Roles, "oldestRole", fault.Role, "waitingSince", fault.Since.UTC().Format(time.RFC3339)}
		if fault.Answer != "" {
			about = append(about, "lastAnswer", fault.Answer)
		}
		r.sendAlerts.Open(alert, "", about...)
	}
	for _, fault := range met {
		if !holds[fault] {
			alert, _ := sendFaultAlert(fault)
			r.sendAlerts.Close(alert, "")
		}
	}
}
