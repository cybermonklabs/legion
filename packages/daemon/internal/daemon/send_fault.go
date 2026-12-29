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
		if undecided.AfterMS > 0 {
			met.NotBefore = undecided.NotBefore(met.Since)
		}
	}
	return r.records.SettleSendFault(ctx, tx, row.ID, row.LeaseToken, met)
}

func sendFaultAlert(fault string) (fleetalert.Case, time.Duration) {
	if fault == record.FaultUndecided {
		return fleetalert.SendUndecided, undecidedAlertAfter
	}
	return fleetalert.SendFault(fault), setupFaultAlertAfter
}

func (r *outbox) watchSendFaults(ctx context.Context) {
	if r.sendAlerts == nil {
		return
	}
	var waiting []record.WaitingFault
	switch {
	case r.notices.WaitsForAnswer():
		var err error
		if waiting, err = store.ReadOnly(ctx, r.pool, "read the faults that role messages wait for", func(ctx context.Context, tx pgx.Tx) ([]record.WaitingFault, error) {
			return r.records.SendFaults(ctx, tx, r.dispatchProject)
		}); err != nil {
			if ctx.Err() == nil {
				r.log.Error("outbox sweep could not read what role messages wait for; the next sweep tries again", "error", err)
			}
			return
		}
	case !r.sendFaultsDropped:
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
