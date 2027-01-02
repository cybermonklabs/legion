package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type DailyBudget struct {
	KeyPrefix string  `yaml:"key_prefix"`
	DailyUSD  float64 `yaml:"daily_usd"`
}

type DailyBudgets []DailyBudget

func (b DailyBudgets) Validate() error {
	seen := make(map[string]bool, len(b))
	for _, row := range b {
		if row.KeyPrefix == "" || !(row.DailyUSD > 0) || math.IsInf(row.DailyUSD, 0) || seen[row.KeyPrefix] {
			return fmt.Errorf("harness.budgets: invalid or duplicate daily budget for prefix %q", row.KeyPrefix)
		}
		seen[row.KeyPrefix] = true
	}
	return nil
}

// Limit uses the most specific matching key prefix; no match means no daily limit.
func (b DailyBudgets) Limit(key string) float64 {
	var limit float64
	var length int
	for _, row := range b {
		if len(row.KeyPrefix) > length && strings.HasPrefix(key, row.KeyPrefix) {
			length, limit = len(row.KeyPrefix), row.DailyUSD
		}
	}
	return limit
}

func (s *session) dailyBudgetBlocked() (bool, error) {
	key := s.head.Spec.BudgetKey
	limit := s.d.cfg.Budgets.Limit(key)
	if limit == 0 {
		return false, nil
	}
	usd, err := s.log().Spend(s.ctx(), key, time.Time{})
	if err != nil {
		return false, fmt.Errorf("read the daily budget: %w", err)
	}
	return usd >= limit, nil
}

func (s *session) modelWaitHandlers() (func(context.Context, time.Time, string), func(context.Context) error) {
	sid, turn, lease := s.id, int(s.state.Turn), s.lease
	live, log, logger := s.d.live, s.log(), s.d.cfg.Logger
	relay, _ := log.(interface {
		NotifyWait(context.Context, uuid.UUID, int64, sessionlog.WaitNotice) error
		CheckModelLease(context.Context, uuid.UUID, int64) error
	})
	wait := func(ctx context.Context, until time.Time, reason string) {
		live.Wait(sid, turn, until, reason)
		if _, split := live.(noLive); split && relay != nil && ctx.Err() == nil {
			ctx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			err := relay.NotifyWait(ctx, sid, lease.epoch, sessionlog.WaitNotice{Turn: turn, Until: until, Reason: reason})
			if err != nil && ctx.Err() == nil {
				logger.Warn("driver: publish model wait", "session", sid, "error", err)
			}
		}
	}
	check := func(ctx context.Context) error {
		if relay == nil {
			return ctx.Err()
		}
		err := relay.CheckModelLease(ctx, sid, lease.epoch)
		if errors.Is(err, sessionlog.ErrFenced) {
			lease.lose()
			return context.Canceled
		}
		return err
	}
	return wait, check
}
