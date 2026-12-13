package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The durable relaunch attempt's storage. Every transition rule is supervise's (BeginAttempt,
// RelaunchAttempt.Dispatch, Record, Hold, Settle and ApplyClaimWrite); this file locks, reads and
// writes rows, and commits a settlement's claim write in the attempt's own transaction.

// relaunchSettlementKey marks the claim write of a settlement, which may move the process or
// launch its own attempt owns.
type relaunchSettlementKey struct{}

// lockRelaunchOperation orders every transaction over one claim's attempt, including the gaps
// before a claim's first row and an attempt's first row, which no row lock covers.
func lockRelaunchOperation(ctx context.Context, tx pgx.Tx, token claim.Token) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.relaunch'), hashtext($1))`, string(token)); err != nil {
		return fmt.Errorf("lock the relaunch of %s: %w", token, err)
	}
	return nil
}

func readRelaunchAttemptTx(ctx context.Context, tx pgx.Tx, token claim.Token) (*supervise.RelaunchAttempt, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `select payload from claim_relaunch_attempts where claim_token = $1`, string(token)).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the relaunch attempt of %s: %w", token, err)
	}
	var a supervise.RelaunchAttempt
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("read the relaunch attempt of %s: %w", token, err)
	}
	if err := a.Validate(); err != nil {
		return nil, fmt.Errorf("read the relaunch attempt of %s: %w", token, err)
	}
	return &a, nil
}

func writeRelaunchAttemptTx(ctx context.Context, tx pgx.Tx, a supervise.RelaunchAttempt) error {
	if err := a.Validate(); err != nil {
		return refusedRow(supervise.RuleRelaunchFence, "write the relaunch attempt of %s: %w", a.Claim, err)
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return refusedRow(supervise.RuleJSONEncode, "encode the relaunch attempt of %s: %w", a.Claim, err)
	}
	if _, err := tx.Exec(ctx, `insert into claim_relaunch_attempts (claim_token, project, payload) values ($1, $2, $3)
		on conflict (claim_token) do update set project = excluded.project, payload = excluded.payload`,
		string(a.Claim), a.Project, raw); err != nil {
		return fmt.Errorf("write the relaunch attempt of %s: %w", a.Claim, err)
	}
	return nil
}

// ReadRelaunchAttempt is the attempt the store holds for token's claim, current or latest terminal.
func (s *Store) ReadRelaunchAttempt(ctx context.Context, token claim.Token) (supervise.RelaunchAttempt, bool, error) {
	var held *supervise.RelaunchAttempt
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = readRelaunchAttemptTx(ctx, tx, token)
		return err
	})
	if err != nil || held == nil {
		return supervise.RelaunchAttempt{}, false, err
	}
	return *held, true, nil
}

// relaunchTx takes the operation lock before the claim row and attempt, then returns the
// coherent stored claim after the operation's transaction.
func (s *Store) relaunchTx(ctx context.Context, token claim.Token,
	operate func(context.Context, pgx.Tx, supervise.Claim, *supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error)) (supervise.AttemptWrite, error) {
	var w supervise.AttemptWrite
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		w = supervise.AttemptWrite{}
		if err := lockRelaunchOperation(ctx, tx, token); err != nil {
			return err
		}
		locked, err := lockedClaim(ctx, tx, supervise.Claim{Token: token}, nil)
		if err != nil {
			return err
		}
		if locked.state == "" {
			w.Disposition = supervise.AttemptMissing
			return nil
		}
		stored, err := ClaimTx(ctx, tx, token)
		if err != nil {
			return err
		}
		held, err := readRelaunchAttemptTx(ctx, tx, token)
		if err != nil {
			return err
		}
		a, disposition, err := operate(ctx, tx, stored, held)
		if err != nil {
			return err
		}
		w.Disposition, w.Attempt = disposition, a
		if disposition == supervise.AttemptMissing {
			return nil
		}
		read, err := ClaimTx(ctx, tx, token)
		if err != nil {
			return err
		}
		w.Claim = &read
		return nil
	})
	return w, err
}

// BeginRelaunchAttempt persists a prepared attempt before any stop is sent, bound to its tree's
// open epoch.
func (s *Store) BeginRelaunchAttempt(ctx context.Context, expected supervise.Claim, a supervise.RelaunchAttempt) (supervise.AttemptWrite, error) {
	return s.relaunchTx(ctx, expected.Token, func(ctx context.Context, tx pgx.Tx, stored supervise.Claim, held *supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
		if !claim.IsController(stored.Role, stored.Issue, stored.Tree) {
			if err := treelifecycle.CheckWork(ctx, tx, stored.Project, stored.Tree, stored.TreeEpoch); err != nil {
				return a, supervise.AttemptSuperseded, err
			}
		}
		next, disposition, err := supervise.BeginAttempt(held, stored, a)
		if err == nil && disposition == supervise.AttemptApplied {
			err = writeRelaunchAttemptTx(ctx, tx, next)
		}
		return next, disposition, err
	})
}

// mutateRelaunchAttempt applies change to the stored attempt of id, answering Missing with none
// and Superseded for another attempt.
func (s *Store) mutateRelaunchAttempt(ctx context.Context, token claim.Token, id string,
	change func(context.Context, pgx.Tx, supervise.Claim, supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error)) (supervise.AttemptWrite, error) {
	return s.relaunchTx(ctx, token, func(ctx context.Context, tx pgx.Tx, stored supervise.Claim, held *supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
		switch {
		case held == nil:
			return supervise.RelaunchAttempt{}, supervise.AttemptMissing, nil
		case held.ID != id:
			return *held, supervise.AttemptSuperseded, nil
		}
		return change(ctx, tx, stored, *held)
	})
}

func attemptOnly(ctx context.Context, tx pgx.Tx, next supervise.RelaunchAttempt, disposition supervise.AttemptDisposition, err error) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
	if err == nil && disposition == supervise.AttemptApplied {
		err = writeRelaunchAttemptTx(ctx, tx, next)
	}
	return next, disposition, err
}

// DispatchRelaunchAttempt durably authorizes one stop invocation before its runtime effect.
func (s *Store) DispatchRelaunchAttempt(ctx context.Context, token claim.Token, id, dispatchID string, plan runtime.RelaunchStopPlan) (supervise.AttemptWrite, error) {
	return s.mutateRelaunchAttempt(ctx, token, id, func(ctx context.Context, tx pgx.Tx, _ supervise.Claim, a supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
		next, disposition, err := a.Dispatch(dispatchID, plan)
		return attemptOnly(ctx, tx, next, disposition, err)
	})
}

// RecordRelaunchEvidence keeps the strongest original-target evidence across later reads.
func (s *Store) RecordRelaunchEvidence(ctx context.Context, token claim.Token, id string, evidence runtime.Observation) (supervise.AttemptWrite, error) {
	return s.mutateRelaunchAttempt(ctx, token, id, func(ctx context.Context, tx pgx.Tx, _ supervise.Claim, a supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
		next, disposition, err := a.Record(evidence)
		return attemptOnly(ctx, tx, next, disposition, err)
	})
}

// HoldRelaunchEnding saves the machine's held ending of a dispatched stop.
func (s *Store) HoldRelaunchEnding(ctx context.Context, token claim.Token, id string, ending supervise.HeldEnding) (supervise.AttemptWrite, error) {
	return s.mutateRelaunchAttempt(ctx, token, id, func(ctx context.Context, tx pgx.Tx, _ supervise.Claim, a supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
		next, disposition, err := a.Hold(ending)
		return attemptOnly(ctx, tx, next, disposition, err)
	})
}

// SettleRelaunchAttempt commits one sealed settlement with its claim, delivery and accounting in
// one transaction, through the same claim funnel as every claim write.
func (s *Store) SettleRelaunchAttempt(ctx context.Context, token claim.Token, id string, settlement supervise.RelaunchSettlement) (supervise.AttemptWrite, error) {
	return s.mutateRelaunchAttempt(ctx, token, id, func(ctx context.Context, tx pgx.Tx, stored supervise.Claim, a supervise.RelaunchAttempt) (supervise.RelaunchAttempt, supervise.AttemptDisposition, error) {
		next, write, disposition, err := a.Settle(stored, settlement)
		if err != nil || disposition != supervise.AttemptApplied {
			return next, disposition, err
		}
		if err := writeRelaunchAttemptTx(ctx, tx, next); err != nil {
			return next, disposition, err
		}
		if write == nil {
			return next, disposition, nil
		}
		ctx = context.WithValue(ctx, relaunchSettlementKey{}, next.ID)
		switch {
		case write.RetireDelivery != "":
			err = s.retireDeliveryTx(ctx, tx, write.Claim, write.RetireDelivery)
		case write.Delivery != nil:
			err = s.PutClaimAndDeliveryTx(ctx, tx, write.Claim, *write.Delivery)
		default:
			err = s.putClaim(ctx, tx, write.Claim)
		}
		return next, disposition, err
	})
}

// UnresolvedRelaunchAttempts is the project's rollback precondition after the release halts:
// every attempt still pending or owning a queued or reserved continuation.
func (s *Store) UnresolvedRelaunchAttempts(ctx context.Context, project string) ([]supervise.RelaunchAttempt, error) {
	return ReadOnly(ctx, s.pool, "read the unresolved relaunch attempts of project "+project, func(ctx context.Context, tx pgx.Tx) ([]supervise.RelaunchAttempt, error) {
		rows, err := tx.Query(ctx, `select payload from claim_relaunch_attempts where project = $1
			and (phase in ('prepared', 'dispatching') or continuation in ('queued', 'reserved')) order by claim_token`, project)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var attempts []supervise.RelaunchAttempt
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return nil, err
			}
			var a supervise.RelaunchAttempt
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			if err := a.Validate(); err != nil {
				return nil, err
			}
			attempts = append(attempts, a)
		}
		return attempts, rows.Err()
	})
}

// guardRelaunchClaimWrite is the claim funnel's attempt rule (supervise.ApplyClaimWrite) inside
// the write's own transaction. The attempt records the process it owns, so it reads no claim row.
func guardRelaunchClaimWrite(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if err := lockRelaunchOperation(ctx, tx, c.Token); err != nil {
		return err
	}
	held, err := readRelaunchAttemptTx(ctx, tx, c.Token)
	if err != nil {
		return err
	}
	settlement := held != nil && ctx.Value(relaunchSettlementKey{}) == held.ID
	next, err := supervise.ApplyClaimWrite(held, c, settlement)
	if err != nil || next == nil || next.Continuation == held.Continuation {
		return err
	}
	return writeRelaunchAttemptTx(ctx, tx, *next)
}
