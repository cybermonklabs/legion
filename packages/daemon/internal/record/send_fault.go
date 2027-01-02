package record

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

// FaultUndecided is the Fault of a role message that waits because no answer has decided anything about it. It takes
// the place of no fault of the setup, since such an answer does not say that the setup is right.
const FaultUndecided = "undecided"

// FaultOverdue is the Fault of a role message that is past its hour and that the listener has decided nothing about.
const FaultOverdue = "overdue"

const (
	undecidedBeforeKey     = "undecided_before"
	hasUndecidedBeforeSQL  = `send_fault ? '` + undecidedBeforeKey + `'`
	markUndecidedBeforeSQL = `'{"` + undecidedBeforeKey + `": true}'`
	undecidedBeforeSQL     = `case when ` + hasUndecidedBeforeSQL + ` then ` + markUndecidedBeforeSQL + `::jsonb end`
)

// MarkOutboxUndecided keeps the uncertainty of a send across later retries.
func MarkOutboxUndecided(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	tag, err := tx.Exec(ctx, `update outbox set send_fault = coalesce(send_fault, '{}'::jsonb) || `+markUndecidedBeforeSQL+`
		where id = $1 and `+heldUnder("$2"), row.ID, row.LeaseToken)
	if err != nil {
		return fmt.Errorf("keep that an attempt of outbox row %d got no decision: %w", row.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return ErrOutboxLeaseLost
	}
	return nil
}

// SendFault is what a role message waits for since Since: a fault of the daemon's setup, FaultUndecided or
// FaultOverdue. Answer is the last answer that decided nothing, and empty for a fault of the setup. NotBefore is the
// time before which that answer wants no other attempt, and zero where it names none.
type SendFault struct {
	Fault     string
	Role      string
	Answer    string
	Since     time.Time
	NotBefore time.Time
}

// WaitingFault is a fault with the role that has waited for it longest, that role's last answer, and the number of
// roles that wait.
type WaitingFault struct {
	SendFault
	Roles int
}

// SettleSendFault keeps on an outbox row the fault that its attempt met, and the role of that attempt, nil for none.
// The row keeps the Since of the first of the attempts that met the same fault one after the other. Its NotBefore is
// always that of the last attempt, also where the row keeps an earlier fault.
func (s *Postgres) SettleSendFault(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, met *SendFault) error {
	var err error
	if met == nil {
		_, err = tx.Exec(ctx, `update outbox set send_fault = `+undecidedBeforeSQL+` where id = $1 and send_fault is not null and `+heldUnder("$2"), id, leaseToken)
	} else {
		var notBefore *time.Time
		if !met.NotBefore.IsZero() {
			notBefore = &met.NotBefore
		}
		_, err = tx.Exec(ctx, `update outbox set send_fault = case
				when $3::text = $7::text and send_fault->>'fault' not in ($7::text, $9::text) then send_fault - 'not_before'
				else coalesce(`+undecidedBeforeSQL+`, '{}'::jsonb) || jsonb_build_object('fault', $3::text, 'role', $4::text, 'answer', $5::text,
					'since', case when send_fault->>'fault' = $3::text then send_fault->'since' else to_jsonb($6::timestamptz) end) end
				|| jsonb_strip_nulls(jsonb_build_object('not_before', $8::timestamptz))
			where id = $1 and `+heldUnder("$2"),
			id, leaseToken, met.Fault, met.Role, met.Answer, met.Since, FaultUndecided, notBefore, FaultOverdue)
	}
	if err != nil {
		return fmt.Errorf("keep the fault that outbox row %d met: %w", id, err)
	}
	return nil
}

// DropSendFaults takes each fault of faults off the outbox rows of project.
func (s *Postgres) DropSendFaults(ctx context.Context, tx pgx.Tx, project string, faults []string) error {
	if _, err := tx.Exec(ctx, `update outbox set send_fault = `+undecidedBeforeSQL+` where project = $1 and send_fault->>'fault' = any($2)`, project, faults); err != nil {
		return fmt.Errorf("drop the faults that role messages of %s waited for: %w", project, err)
	}
	return nil
}

func (s *Postgres) SendFaults(ctx context.Context, tx pgx.Tx, project string) ([]WaitingFault, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select fault, (array_agg(role order by since, role))[1], (array_agg(answer order by since, role))[1], min(since), count(distinct role)
		from (select send_fault->>'fault' as fault, send_fault->>'role' as role, send_fault->>'answer' as answer, (send_fault->>'since')::timestamptz as since
			from outbox where project = $1 and send_fault ? 'fault') waiting
		group by fault order by fault`, project)
	if err != nil {
		return nil, fmt.Errorf("read the faults that role messages of %s wait for: %w", project, err)
	}
	faults, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaitingFault, error) {
		var f WaitingFault
		err := row.Scan(&f.Fault, &f.Role, &f.Answer, &f.Since, &f.Roles)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the faults that role messages of %s wait for: %w", project, err)
	}
	return faults, nil
}
