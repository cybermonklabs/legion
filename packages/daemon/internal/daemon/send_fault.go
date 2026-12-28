package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	setupFaultAlertAfter = time.Hour
	undecidedAlertAfter  = 15 * time.Minute
)

// settleSendFault keeps on row what the attempt that ended with cause made it wait for, at its send or at the question
// before it: a fault of the setup, or an answer that decides nothing. Every other end of an attempt takes it off.
func (r *outbox) settleSendFault(ctx context.Context, tx pgx.Tx, row record.OutboxRow, cause error) error {
	if !row.Kind.WaitsForRole() {
		return nil
	}
	var met *record.SendFault
	setup, undecided := (*notify.SetupError)(nil), (*notify.UndecidedError)(nil)
	switch {
	case errors.As(cause, &setup):
		met = &record.SendFault{Fault: setup.Fault, Role: setup.Role, Since: r.now().UTC()}
	case errors.As(cause, &undecided):
		met = &record.SendFault{Fault: record.FaultUndecided, Role: undecided.Role, Answer: undecided.Answer, Since: r.now().UTC()}
	}
	return r.records.SettleSendFault(ctx, tx, row.ID, row.LeaseToken, met)
}

func sendFaultAlert(fault string) (fleetalert.Case, time.Duration) {
	if fault == record.FaultUndecided {
		return fleetalert.SendUndecided, undecidedAlertAfter
	}
	return fleetalert.SendFault(fault), setupFaultAlertAfter
}

// watchSendFaults opens an alert for each fault that a message has waited long enough for, and closes the others. Only
// the role service gives such an outcome. So a daemon that sends to the listener first drops the marks of an earlier start.
func (r *outbox) watchSendFaults(ctx context.Context) {
	if r.sendAlerts == nil || r.sendFaultsDropped {
		return
	}
	if !r.notices.WaitsForAnswer() {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.DropSendFaults(ctx, tx, r.dispatchProject)
		}); err != nil {
			if ctx.Err() == nil {
				r.log.Error("outbox sweep could not drop what role messages waited for in the time with the role service; the next sweep tries again", "error", err)
			}
			return
		}
		r.sendFaultsDropped = true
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
	for _, fault := range append([]string{record.FaultUndecided}, notify.SetupFaults...) {
		if !holds[fault] {
			alert, _ := sendFaultAlert(fault)
			r.sendAlerts.Close(alert, "")
		}
	}
}
