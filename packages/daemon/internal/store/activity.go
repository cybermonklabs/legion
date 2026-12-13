package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// PutClaimActivity dates safety decisions by daemon receipt, not the session's clock.
// Bounded session time orders concurrent reports within their authenticated generation.
// A large backward clock step must not leave the previous background-work reading in force.
// Known reports that lose the ordering race still succeed; a replaced generation does not.
func (s *Store) PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, a claim.SessionActivity, received time.Time) (bool, error) {
	if generation > math.MaxInt64 {
		return false, nil
	}
	var reminder *time.Time
	if a.Phase.NextReminderAt != nil && !a.Phase.NextReminderAt.IsZero() {
		at := a.Phase.NextReminderAt.UTC()
		reminder = &at
	}
	received = received.UTC()
	sent := a.At.UTC()
	if sent.After(received) {
		sent = received
	}
	var known bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `with reported as (
			update claims set activity_at = $2, activity_sent_at = $7, activity_sent_generation = $6,
				activity_background = $3, activity_kinds = $4, activity_next_reminder_at = $5, updated_at = now()
			where token = $1 and generation = $6
				and (activity_sent_at is null or activity_sent_generation is distinct from $6 or activity_sent_at <= $7
					or $2 - $7 > activity_at - activity_sent_at + $8::interval) returning token)
			select exists (select 1 from claims where token = $1 and generation = $6)`,
			string(token), received, a.BackgroundWork.Running,
			strings.Join(a.BackgroundWork.KnownKinds(), ","), reminder, int64(generation), sent, reportOvertakenWithin,
		).Scan(&known)
	})
	if err != nil {
		return false, fmt.Errorf("put the activity of claim %s: %w", token, err)
	}
	return known, nil
}

// One heartbeat bounds reordering; a larger increase in receipt-minus-sent time is treated
// as a backward clock step so reports resume before the twenty-minute safety guard expires.
const reportOvertakenWithin = 5 * time.Minute

func (s *Store) ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	if generation > math.MaxInt64 {
		return supervise.ActivityReport{}, false, nil
	}
	var (
		reportedAt *time.Time
		report     supervise.ActivityReport
		kinds      string
	)
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select activity_at, activity_background, activity_kinds from claims
			where token = $1 and generation = $2`, string(token), int64(generation)).Scan(&reportedAt, &report.Background, &kinds)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.ActivityReport{}, false, nil
	}
	if err != nil {
		return supervise.ActivityReport{}, false, fmt.Errorf("read the activity of claim %s at generation %d: %w", token, generation, err)
	}
	if reportedAt == nil {
		return supervise.ActivityReport{}, false, nil
	}
	report.At = *reportedAt
	if kinds != "" {
		report.Kinds = strings.Split(kinds, ",")
	}
	return report, true, nil
}
