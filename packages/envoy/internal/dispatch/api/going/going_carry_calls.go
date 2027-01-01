package going

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func (s *Server) goingCarriedCalls(ctx context.Context, q core.Queryer, login string, carry *goingCarried) (map[int]goingplan.CarriedCall, error) {
	created := goingCreatedRecords(carry.plan.Number, carry.landings)
	rows := make(map[int]goingplan.Row, len(carry.plan.Rows))
	for _, row := range carry.plan.Rows {
		rows[row.Number] = row
	}
	calls := make(map[int]goingplan.CarriedCall, len(carry.from))
	for _, number := range carry.from {
		row := rows[number]
		if !goingplan.IsCall(row.Tool) || row.Kept() {
			continue
		}
		sent, err := goingplan.ResolveCreates(row, created)
		if err != nil {
			continue
		}
		key := goingplan.CallKey(carry.plan.Run, carry.plan.Number, sent)
		var unsure bool
		if _, operation, err := s.goingRowCall(sent); err == nil && operation.Keyed {
			if err := q.QueryRow(ctx, `select exists (select from request_keys where login = $1
					and (idempotency_key = $2 or starts_with(idempotency_key, $2 || '.')) and (status is null or status between 200 and 299))
				or exists (select from going_runs where id = $3::uuid and created_at <= now() - make_interval(secs => $4))`,
				login, key, carry.plan.Run, contracts.IdempotencyKeyTTL.Seconds()).Scan(&unsure); err != nil {
				return nil, err
			}
		}
		calls[number] = goingplan.CarriedCall{Key: key, Arguments: sent.Arguments, Unsure: unsure}
	}
	return calls, nil
}
