package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// SendFault is a fault of the daemon's setup that a role message waits for, first met at Since.
type SendFault struct {
	Fault string
	Role  string
	Since time.Time
}

// WaitingFault is a fault of the setup with the role that has waited for it longest, and the number of roles that wait.
type WaitingFault struct {
	SendFault
	Roles int
}

// SettleSendFault keeps on an outbox row the fault of the setup that its attempt met, and the role of that attempt,
// nil for none. The row keeps the time at which it first met a fault for as long as each attempt since then has met
// the same one.
func (s *Postgres) SettleSendFault(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, met *SendFault) error {
	var err error
	if met == nil {
		_, err = tx.Exec(ctx, `update outbox set send_fault = null where id = $1 and send_fault is not null and `+heldUnder("$2"), id, leaseToken)
	} else {
		_, err = tx.Exec(ctx, `update outbox set send_fault = jsonb_build_object('fault', $3::text, 'role', $4::text,
			'since', case when send_fault->>'fault' = $3 then send_fault->'since' else to_jsonb($5::timestamptz) end)
			where id = $1 and (send_fault->>'fault', send_fault->>'role') is distinct from ($3::text, $4::text) and `+heldUnder("$2"),
			id, leaseToken, met.Fault, met.Role, met.Since)
	}
	if err != nil {
		return fmt.Errorf("keep the setup fault that outbox row %d met: %w", id, err)
	}
	return nil
}

// DropSendFaults takes the fault off each outbox row of project.
func (s *Postgres) DropSendFaults(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `update outbox set send_fault = null where project = $1 and send_fault is not null`, project); err != nil {
		return fmt.Errorf("drop the setup faults that role messages of %s waited for: %w", project, err)
	}
	return nil
}

func (s *Postgres) SendFaults(ctx context.Context, tx pgx.Tx, project string) ([]WaitingFault, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select fault, (array_agg(role order by since, role))[1], min(since), count(distinct role)
		from (select send_fault->>'fault' as fault, send_fault->>'role' as role, (send_fault->>'since')::timestamptz as since
			from outbox where project = $1 and send_fault is not null) waiting
		group by fault order by fault`, project)
	if err != nil {
		return nil, fmt.Errorf("read the setup faults that role messages of %s wait for: %w", project, err)
	}
	faults, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaitingFault, error) {
		var f WaitingFault
		err := row.Scan(&f.Fault, &f.Role, &f.Since, &f.Roles)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the setup faults that role messages of %s wait for: %w", project, err)
	}
	return faults, nil
}
