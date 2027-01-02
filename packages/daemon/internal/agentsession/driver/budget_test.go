package driver

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// seedSpend sets what key spent today, UTC, as the log's trigger would have charged it.
func seedSpend(t *testing.T, r *rig, key string, usd float64) {
	t.Helper()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `insert into budget_spend (key, day, usd) values ($1, (now() at time zone 'UTC')::date, $2)
		on conflict (key, day) do update set usd = excluded.usd`, key, usd); err != nil {
		t.Fatal(err)
	}
}

// TestDailyBudget checks a session's budget key against its daily budget (harness.budgets): a turn
// that starts when the key's day's spend is at the limit ends cost_limit with limit budget before
// it calls a model, and the log charges each model call's cost to the key, so a key at $49 spends
// exactly $50 after a $1 call and its next turn stops. Controls: ignore-daily-budget (the driver
// never reads the spend) fails spent-key; charge-nothing (the log's trigger charges no model call)
// fails charged-key.
func TestDailyBudget(t *testing.T) {
	t.Parallel()
	const daily = 50.0
	budgets := agentdef.Budgets{{KeyPrefix: "answers:", DailyUSD: daily}}
	run := func(t *testing.T, key string, seeded float64) (*rig, uuid.UUID) {
		t.Helper()
		r := newRig(t, rigOptions{lease: 2 * time.Second})
		r.agent("solo", "You answer.")
		r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
			reply := say("answered")
			reply.Step.Usage.CostUSD = 1.00
			return reply, nil
		}
		seedSpend(t, r, key, seeded)
		r.start("driver", func(c *Config) { c.Budgets = budgets })
		return r, r.session(sessionlog.SessionSpec{Agent: "solo", BudgetKey: key})
	}
	t.Run("spent-key", func(t *testing.T) {
		t.Parallel()
		r, sid := run(t, "answers:spent", daily)
		r.send(sid, "q1", "answer this")
		end := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1)))
		if seen := len(r.model.seen()); end.Code != event.CodeCostLimit || end.Limit != event.LimitBudget || seen != 0 {
			t.Fatalf("the spent budget key's turn ended %s with limit %q after %d model requests; want cost_limit with limit budget after none",
				end.Code, end.Limit, seen)
		}
	})
	t.Run("charged-key", func(t *testing.T) {
		t.Parallel()
		const key = "answers:charged"
		r, sid := run(t, key, daily-1)
		r.send(sid, "q1", "answer this")
		if end := decode[event.TurnEnded](t, r.await(sid, "the first turn to end", turnEnded(1))); end.Code != event.CodeDone {
			t.Fatalf("the first turn ended %s with limit %q; want done", end.Code, end.Limit)
		}
		spent, err := r.log.Spend(testwait.Context(t), key, time.Time{})
		if err != nil || spent != daily {
			t.Fatalf("the budget key spent $%v after a $1 model call from $49 (%v); want exactly $50", spent, err)
		}
		r.send(sid, "q2", "answer again")
		end := decode[event.TurnEnded](t, r.await(sid, "the second turn to end", turnEnded(2)))
		if seen := len(r.model.seen()); end.Code != event.CodeCostLimit || end.Limit != event.LimitBudget || seen != 1 {
			t.Fatalf("the second turn ended %s with limit %q after %d model requests in all; want cost_limit with limit budget after the first turn's one",
				end.Code, end.Limit, seen)
		}
	})
}
