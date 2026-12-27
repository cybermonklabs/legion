package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
// lease the old executor held and, for a call on a claim's process, the locator the conversion
// captured for the incarnation the call may have reached. Only that lease settles it.
type EffectReconciliation struct {
	ID           int64
	ConversionID string
	Operation    EffectOperation
	Project      string
	Issue        string
	Claim        claim.Token
	Incarnation  string
	Locator      *runtime.Locator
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

// EffectSettlement is the evidence under which one pending effect reconciliation settles, and the
// release obligation, if any, that a teardown's settlement closes with it.
type EffectSettlement struct {
	ID                int64
	LeaseToken        string
	Outcome           string
	Evidence          map[string]string
	ReleaseObligation int64
}

const effectColumns = `id, conversion_id::text, operation, project, issue, claim_token, incarnation, locator,
	coalesce(outbox_row, 0), coalesce(lease_token, ''), lease_until, coalesce(attempts, 0), next_at,
	payload, coalesce(release_id, 0), pod_uid, reason, written_at`

func scanEffect(row pgx.Row) (EffectReconciliation, error) {
	var e EffectReconciliation
	var operation, token string
	var locator []byte
	var leaseUntil, nextAt *time.Time
	err := row.Scan(&e.ID, &e.ConversionID, &operation, &e.Project, &e.Issue, &token, &e.Incarnation, &locator,
		&e.OutboxRow, &e.LeaseToken, &leaseUntil, &e.Attempts, &nextAt, &e.Payload, &e.ReleaseID,
		&e.PodUID, &e.Reason, &e.WrittenAt)
	if err != nil {
		return e, err
	}
	e.Operation, e.Claim = EffectOperation(operation), claim.Token(token)
	if leaseUntil != nil {
		e.LeaseUntil = *leaseUntil
	}
	if nextAt != nil {
		e.NextAt = *nextAt
	}
	if len(locator) > 0 && string(locator) != "null" {
		e.Locator = &runtime.Locator{}
		if err := json.Unmarshal(locator, e.Locator); err != nil {
			return e, fmt.Errorf("decode the captured locator of effect reconciliation %d: %w", e.ID, err)
		}
	}
	return e, nil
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

// PendingProcessEffectOf reads the oldest pending call on a process of the claim that the runtime
// can still be asked about: a supervise start, an uncertain launch or a leased suspend whose
// incarnation has a captured locator, is the incarnation held names, or is the incarnation the
// stored claim holds now. While one stands, that incarnation of the claim may still run.
func (s *Store) PendingProcessEffectOf(ctx context.Context, token claim.Token, held string) (EffectReconciliation, bool, error) {
	var effect EffectReconciliation
	found := false
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		effect, err = scanEffect(tx.QueryRow(ctx, `select `+effectColumns+` from effect_reconciliations
			where claim_token = $1 and state = 'pending' and operation in ('supervise_start', 'launch_uncertain', 'suspend')
				and incarnation <> '' and (locator is not null or incarnation = $2
					or incarnation = (select c.locator->>'incarnation' from claims c where c.token = $1))
			order by id limit 1`, string(token), held))
		found = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return EffectReconciliation{}, false, fmt.Errorf("read the pending calls on a process of %s: %w", token, err)
	}
	return effect, found, nil
}

// SettleEffect writes one pending row's outcome, evidence and settlement time in one statement
// guarded by its state and its original lease token, and answers whether this call settled it.
// Where the settlement names a release obligation and the row settled, the same transaction closes
// that obligation with the outcome as how it ended, so neither settles without the other.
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
			settled = false
			tag, err := tx.Exec(ctx, `update effect_reconciliations
				set state = 'settled', outcome = $3, evidence = $4::jsonb, settled_at = now()
				where id = $1 and state = 'pending' and coalesce(lease_token, '') = $2`,
				settlement.ID, settlement.LeaseToken, settlement.Outcome, string(evidence))
			if err != nil || tag.RowsAffected() != 1 {
				return err
			}
			if settlement.ReleaseObligation != 0 {
				if _, err := tx.Exec(ctx, `update release_obligations set settled_at = now(), settled_as = $2
					where id = $1 and settled_at is null`, settlement.ReleaseObligation, settlement.Outcome); err != nil {
					return fmt.Errorf("close release obligation %d: %w", settlement.ReleaseObligation, err)
				}
			}
			settled = true
			return nil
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
