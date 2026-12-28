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

const sendFaultAlertAfter = time.Hour

// settleSendFault keeps on row whether the attempt that ended with cause met a fault of the setup, at its send or at
// the question before it. An attempt without an answer changes nothing, since it says nothing about the setup.
func (r *outbox) settleSendFault(ctx context.Context, tx pgx.Tx, row record.OutboxRow, cause error) error {
	if !row.Kind.WaitsForRole() || errors.As(cause, new(*notify.UndecidedError)) {
		return nil
	}
	var met *record.SendFault
	if setup := (*notify.SetupError)(nil); errors.As(cause, &setup) {
		met = &record.SendFault{Fault: setup.Fault, Role: setup.Role, Since: r.now().UTC()}
	}
	return r.records.SettleSendFault(ctx, tx, row.ID, row.LeaseToken, met)
}

// watchSendFaults opens an alert for each fault that a message has waited an hour for, and closes the others. Only the
// role service gives such a refusal. So a daemon that sends to the listener first drops the marks of an earlier start.
func (r *outbox) watchSendFaults(ctx context.Context) {
	if r.setupAlerts == nil || r.setupFaultsDropped {
		return
	}
	if !r.notices.WaitsForAnswer() {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.DropSendFaults(ctx, tx, r.dispatchProject)
		}); err != nil {
			if ctx.Err() == nil {
				r.log.Error("outbox sweep could not drop the setup faults of the time with role_service; the next sweep tries again", "error", err)
			}
			return
		}
		r.setupFaultsDropped = true
	}
	waiting, err := store.ReadOnly(ctx, r.pool, "read the setup faults that role messages wait for", func(ctx context.Context, tx pgx.Tx) ([]record.WaitingFault, error) {
		return r.records.SendFaults(ctx, tx, r.dispatchProject)
	})
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("outbox sweep could not read which setup faults role messages wait for; the next sweep tries again", "error", err)
		}
		return
	}
	holds := map[string]bool{}
	for _, fault := range waiting {
		holds[fault.Fault] = true
		if r.now().Sub(fault.Since) >= sendFaultAlertAfter {
			r.setupAlerts.Open(fleetalert.SendFault(fault.Fault), "", "fault", fault.Fault, "roles", fault.Roles,
				"oldestRole", fault.Role, "waitingSince", fault.Since.UTC().Format(time.RFC3339))
		}
	}
	for _, fault := range notify.SetupFaults {
		if !holds[fault] {
			r.setupAlerts.Close(fleetalert.SendFault(fault), "")
		}
	}
}
