package docs

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

// SettlementResumeInterval is the default interval at which the server arms the settlements
// documents still owe that no settlement committed. RunSettlementResumption uses it when neither
// the service's resume period nor its interval is set. Either, which only a test sets (the
// server's DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD, else DISPATCH_TEST_LEASE_INTERVAL), replaces the
// ticker and lease period, not settlementResumeAge.
const SettlementResumeInterval = time.Minute

const settlementResumeAge = time.Minute

const settlementResumeBatch = 50

const fullDocumentResumeWait = 10 * time.Minute

const settlementResumptionLease = "settlement-resumption"

func (s *Service) RunSettlementResumption(ctx context.Context, leases duty.Leases, interval time.Duration) {
	period := cmp.Or(s.resumePeriod, interval)
	if period <= 0 {
		period = SettlementResumeInterval
	}
	duty.RunLeasedTo(ctx, s.logger, leases, settlementResumptionLease, period, duty.TickAtStart, func(ctx context.Context) {
		if err := s.resumeOwedSettlements(ctx, settlementResumeAge); err != nil && ctx.Err() == nil {
			s.log().Error("dispatch: resume owed document settlements", "error", err)
		}
	})
}

func (s *Service) resumeOwedSettlements(ctx context.Context, age time.Duration) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	rows, err := s.store.Pool.Query(ctx, `
		select p.artifact_id::text from doc_settlements_pending p
		where coalesce(p.retry_at <= $3, p.marked_at <= now() - make_interval(secs => $1))
			and (p.tried_at is null or p.tried_at <= now())
			and not exists (
				select from artifact_deletions d
				where d.artifact_id = p.artifact_id and d.deleted_at is not null
			)
		order by p.tried_at is not null, p.tried_at, p.marked_at
		limit $2
	`, age.Seconds(), settlementResumeBatch, s.clock.Now())
	if err != nil {
		return fmt.Errorf("read owed document settlements: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read owed document settlements: %w", err)
	}
	if len(candidates) == 0 {
		return nil
	}
	rows, err = s.store.Pool.Query(ctx, `
		with picked as (
			select artifact_id from doc_settlements_pending
			where artifact_id = any($1::uuid[])
				and coalesce(retry_at <= $3, marked_at <= now() - make_interval(secs => $2))
				and (tried_at is null or tried_at <= now())
			for update skip locked
		)
		update doc_settlements_pending p set tried_at = now()
		from picked where p.artifact_id = picked.artifact_id
		returning p.artifact_id::text, p.retry_at
	`, candidates, age.Seconds(), s.clock.Now())
	if err != nil {
		return fmt.Errorf("pick owed document settlements: %w", err)
	}
	var rooms []string
	var due []*time.Time
	for rows.Next() {
		var room string
		var retryAt *time.Time
		if err := rows.Scan(&room, &retryAt); err != nil {
			rows.Close()
			return fmt.Errorf("scan owed document settlement: %w", err)
		}
		rooms, due = append(rooms, room), append(due, retryAt)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("pick owed document settlements: %w", err)
	}
	for index, room := range rooms {
		s.scheduleSettleAfter(room, func(state *roomState) {
			if due[index] != nil && state.settleNext.IsZero() {
				state.settleNext = *due[index]
			}
		})
	}
	if len(rooms) > 0 {
		s.hooks.countSettlementResumption(rooms, s.clock.Now())
		s.log().Info("dispatch: resumed owed document settlements", "documents", len(rooms))
	}
	return nil
}

func (s *Service) postponeFullDocument(ctx context.Context, room string) {
	if err := pgx.BeginFunc(ctx, s.store.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			update doc_settlements_pending set tried_at = now() + make_interval(secs => $2) where artifact_id = $1
		`, room, fullDocumentResumeWait.Seconds())
		return err
	}); err != nil {
		s.log().Warn("dispatch: the next resumption tries a full document again, because its wait could not be stored", "room", room, "error", err)
	}
}
