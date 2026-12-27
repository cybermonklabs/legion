package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// EffectOperation is the external call of an effect reconciliation: the call a lease that expired
// after the old executor sent it leaves uncertain.
type EffectOperation string

const (
	EffectSuperviseStart   EffectOperation = "supervise_start"
	EffectSuspend          EffectOperation = "suspend"
	EffectLaunchUncertain  EffectOperation = "launch_uncertain"
	EffectReleaseTeardown  EffectOperation = "release_teardown"
	EffectWorkspaceRemoval EffectOperation = "workspace_removal"
	EffectNotice           EffectOperation = "notice"
)

// EffectReconciliation is one external call that the upgrade conversion found uncertain, with the
// lease the old executor held. Only that lease settles it.
type EffectReconciliation struct {
	ID           int64
	ConversionID string
	Operation    EffectOperation
	Project      string
	Issue        string
	Claim        claim.Token
	Incarnation  string
	OutboxRow    int64
	LeaseToken   string
	LeaseUntil   time.Time
	Attempts     int
	NextAt       time.Time
	Payload      []byte
	ReleaseID    int64
	PodUID       string
	Reason       string
	WrittenAt    time.Time
}

// EffectSettlement is the evidence under which one pending effect reconciliation settles.
type EffectSettlement struct {
	ID         int64
	LeaseToken string
	Outcome    string
	Evidence   map[string]string
}

const effectColumns = `id, conversion_id::text, operation, project, issue, claim_token, incarnation,
	coalesce(outbox_row, 0), coalesce(lease_token, ''), lease_until, coalesce(attempts, 0), next_at,
	payload, coalesce(release_id, 0), pod_uid, reason, written_at`

func scanEffect(row pgx.Row) (EffectReconciliation, error) {
	var e EffectReconciliation
	var operation, token string
	var leaseUntil, nextAt *time.Time
	err := row.Scan(&e.ID, &e.ConversionID, &operation, &e.Project, &e.Issue, &token, &e.Incarnation,
		&e.OutboxRow, &e.LeaseToken, &leaseUntil, &e.Attempts, &nextAt, &e.Payload, &e.ReleaseID,
		&e.PodUID, &e.Reason, &e.WrittenAt)
	e.Operation, e.Claim = EffectOperation(operation), claim.Token(token)
	if leaseUntil != nil {
		e.LeaseUntil = *leaseUntil
	}
	if nextAt != nil {
		e.NextAt = *nextAt
	}
	return e, err
}

// PendingEffects reads the project's unsettled effect reconciliations, the oldest first.
func (s *Store) PendingEffects(ctx context.Context, project string) ([]EffectReconciliation, error) {
	var effects []EffectReconciliation
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		effects = nil
		rows, err := tx.Query(ctx, `select `+effectColumns+` from effect_reconciliations
			where project = $1 and state = 'pending' order by id`, project)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			effect, err := scanEffect(rows)
			if err != nil {
				return err
			}
			effects = append(effects, effect)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read the pending effect reconciliations of %s: %w", project, err)
	}
	return effects, nil
}

// SettleEffect writes one pending row's outcome, evidence and settlement time in one statement
// guarded by its state and its original lease token, and answers whether this call settled it.
func (s *Store) SettleEffect(ctx context.Context, settlement EffectSettlement) (bool, error) {
	if settlement.Outcome == "" {
		return false, fmt.Errorf("settle effect reconciliation %d: a settlement names its outcome", settlement.ID)
	}
	evidence, err := json.Marshal(settlement.Evidence)
	if err != nil {
		return false, fmt.Errorf("settle effect reconciliation %d: %w", settlement.ID, err)
	}
	settled := false
	err = TransactScoped(ctx, s.pool, "settle an effect reconciliation", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update effect_reconciliations
				set state = 'settled', outcome = $3, evidence = $4::jsonb, settled_at = now()
				where id = $1 and state = 'pending' and coalesce(lease_token, '') = $2`,
				settlement.ID, settlement.LeaseToken, settlement.Outcome, string(evidence))
			settled = tag.RowsAffected() == 1
			return err
		})
	if err != nil {
		return false, fmt.Errorf("settle effect reconciliation %d as %s: %w", settlement.ID, settlement.Outcome, err)
	}
	return settled, nil
}

// KeepEffectPending records why a row the sweep could not settle is still pending, which is what
// an operator reads of the outstanding work.
func (s *Store) KeepEffectPending(ctx context.Context, id int64, leaseToken, reason string) error {
	if reason == "" {
		return fmt.Errorf("keep effect reconciliation %d pending: a pending row names its reason", id)
	}
	err := TransactScoped(ctx, s.pool, "keep an effect reconciliation pending", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update effect_reconciliations set reason = $3
				where id = $1 and state = 'pending' and coalesce(lease_token, '') = $2 and reason <> $3`,
				id, leaseToken, reason)
			return err
		})
	if err != nil {
		return fmt.Errorf("keep effect reconciliation %d pending: %w", id, err)
	}
	return nil
}

// ReleaseObligation is an idle or project release's owed work that the upgrade conversion kept,
// with the pod UID the release recorded as its target where it reached that stage.
type ReleaseObligation struct {
	ID           int64
	ConversionID string
	ReleaseID    int64
	Kind         string
	Stage        string
	Project      string
	Issue        string
	PodUID       string
	Claim        claim.Token
	OwedStartRow int64
	Receipt      []byte
	WrittenAt    time.Time
}

const releaseObligationColumns = `id, conversion_id::text, release_id, kind, stage, project, issue, pod_uid,
	claim_token, coalesce(owed_start_row, 0), receipt, written_at`

func scanReleaseObligation(row pgx.Row) (ReleaseObligation, error) {
	var o ReleaseObligation
	var token string
	err := row.Scan(&o.ID, &o.ConversionID, &o.ReleaseID, &o.Kind, &o.Stage, &o.Project, &o.Issue, &o.PodUID,
		&token, &o.OwedStartRow, &o.Receipt, &o.WrittenAt)
	o.Claim = claim.Token(token)
	return o, err
}

// PendingReleaseObligations reads the project's unsettled release obligations, the oldest first.
func (s *Store) PendingReleaseObligations(ctx context.Context, project string) ([]ReleaseObligation, error) {
	var owed []ReleaseObligation
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		owed = nil
		rows, err := tx.Query(ctx, `select `+releaseObligationColumns+` from release_obligations
			where project = $1 and settled_at is null order by id`, project)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			obligation, err := scanReleaseObligation(rows)
			if err != nil {
				return err
			}
			owed = append(owed, obligation)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read the pending release obligations of %s: %w", project, err)
	}
	return owed, nil
}

// SettleReleaseObligation closes one owed release, and answers whether this call closed it.
func (s *Store) SettleReleaseObligation(ctx context.Context, id int64, as string) (bool, error) {
	if as == "" {
		return false, fmt.Errorf("settle release obligation %d: a settlement names how it ended", id)
	}
	settled := false
	err := TransactScoped(ctx, s.pool, "settle a release obligation", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update release_obligations set settled_at = now(), settled_as = $2
				where id = $1 and settled_at is null`, id, as)
			settled = tag.RowsAffected() == 1
			return err
		})
	if err != nil {
		return false, fmt.Errorf("settle release obligation %d as %s: %w", id, as, err)
	}
	return settled, nil
}
