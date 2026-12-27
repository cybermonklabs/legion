package daemon

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const sendFaultAlertAfter = time.Hour

func (r *outbox) sendFault(topic string, published error) *record.SendFault {
	var setup *notify.SetupError
	if !errors.As(published, &setup) {
		return nil
	}
	return &record.SendFault{Fault: setup.Fault, Role: strings.TrimPrefix(topic, notify.RoleTopicPrefix), Since: r.now().UTC()}
}

func (r *outbox) watchSendFaults(ctx context.Context) {
	if r.setupAlerts == nil {
		return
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
