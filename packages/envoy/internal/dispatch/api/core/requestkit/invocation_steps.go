package requestkit

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	invocationStateInFlight  = "in_flight"
	invocationStateAnswered  = "answered"
	invocationStateCommitted = "committed"
	invocationStateRecovered = "recovered"
)

func invocationStepState(status *int, liveLease, hasRecovery bool) string {
	switch {
	case status != nil:
		return invocationStateAnswered
	case liveLease:
		return invocationStateInFlight
	case hasRecovery:
		return invocationStateRecovered
	default:
		return invocationStateCommitted
	}
}

// durableInvocationSteps is the steps of input's invocation that a refusal lists: those that wrote.
// A step that outlived its invocation is refused under the generation it was claimed in, and a later
// invocation of the same id is none of its own, so a generation that is no longer bound lists none.
func (s *Server) durableInvocationSteps(ctx context.Context, owner string, input *invocationInput, generation string) ([]invocations.Step, error) {
	var rows pgx.Rows
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) (err error) {
		rows, err = q.Query(ctx, `
		select step.step_key, step.status, step.live_lease, step.has_recovery
		from request_invocations i
		join lateral (
			select s.step_key, k.status,
			       k.status is null and coalesce(k.leased_at >= statement_timestamp() - make_interval(secs => $3), false) as live_lease,
			       k.recovery is not null and not (k.recovery ? '`+core.PointOutside+`' and k.committed_at is not null) as has_recovery
			from request_invocation_steps s
			join request_keys k on k.login = s.login and k.idempotency_key = s.physical_key
			where s.login = i.login and s.generation = i.generation
			  and (k.committed_at is not null or k.recovery is not null or k.status between 200 and 299)
		) step on true
		where i.login = $1 and i.invocation_id = $2
		  and i.created_at >= statement_timestamp() - make_interval(secs => $4)
		  and i.digest = $5 and ($6 = '' or i.generation::text = $6)
	`, owner, input.id, s.KeyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds(), input.digest, generation)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the steps of an invocation: %w", err)
	}
	defer rows.Close()
	steps := []invocations.Step{}
	for rows.Next() {
		var key string
		var status *int
		var liveLease, hasRecovery bool
		if err := rows.Scan(&key, &status, &liveLease, &hasRecovery); err != nil {
			return nil, fmt.Errorf("scan an invocation step: %w", err)
		}
		steps = append(steps, invocations.Step{Key: key, State: invocationStepState(status, liveLease, hasRecovery), Status: status})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read an invocation's steps: %w", err)
	}
	slices.SortFunc(steps, func(left, right invocations.Step) int { return strings.Compare(left.Key, right.Key) })
	return steps, nil
}
