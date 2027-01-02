package requestkit

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/invocations"
)

const (
	invocationStateNone      = "none"
	invocationStateInFlight  = "in_flight"
	invocationStateAnswered  = "answered"
	invocationStateCommitted = "committed"
	invocationStateRecovered = "recovered"
)

type InvocationReadV2Query struct {
	StepKey []string `query:"step_key"`
}

func (s *Server) GetInvocationV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !core.RequestKeyPattern.MatchString(id) {
		core.WriteError(w, r, apicode.KeyInvalid, fmt.Sprintf("the invocation id must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax))
		return
	}
	requested := core.V2Query[InvocationReadV2Query](r).StepKey
	if len(requested) > core.MaxListLimitForAPI {
		core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("step_key names at most %d values (%d named)", core.MaxListLimitForAPI, len(requested)))
		return
	}
	for _, key := range requested {
		if !core.RequestKeyPattern.MatchString(key) {
			core.WriteError(w, r, apicode.KeyInvalid, fmt.Sprintf("each step_key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
				contracts.IdempotencyKeyMax))
			return
		}
	}
	digest, steps, err := s.readInvocationSteps(r.Context(), core.RequestKeyLogin(actor, human), id, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, invocations.Response{ID: id, Digest: digest, Steps: unionInvocationSteps(steps, requested)})
}

func invocationStepState(status *int, liveLease, hasRecovery, committed bool) string {
	switch {
	case status != nil:
		return invocationStateAnswered
	case liveLease:
		return invocationStateInFlight
	case hasRecovery:
		return invocationStateRecovered
	case committed:
		return invocationStateCommitted
	default:
		return invocationStateNone
	}
}

type invocationBinding struct{ digest, generation string }

func (s *Server) readInvocationSteps(ctx context.Context, owner, id string, refused *invocationBinding) (*string, []invocations.Step, error) {
	var rows pgx.Rows
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) (err error) {
		rows, err = q.Query(ctx, `
			select i.digest, i.generation::text, step.step_key, step.status, coalesce(step.live_lease, false),
			       coalesce(step.has_recovery, false), coalesce(step.committed, false)
			from request_invocations i
			left join lateral (
				select s.step_key, k.status,
				       k.status is null and coalesce(k.leased_at >= statement_timestamp() - make_interval(secs => $3), false) as live_lease,
				       k.recovery is not null and not (k.recovery ? '`+core.PointOutside+`' and k.committed_at is not null) as has_recovery,
				       k.committed_at is not null as committed
				from request_invocation_steps s
				join request_keys k on k.login = s.login and k.idempotency_key = s.physical_key
				where s.login = i.login and s.generation = i.generation
				  and (not $5::boolean or k.committed_at is not null or k.recovery is not null or k.status between 200 and 299)
			) step on true
			where i.login = $1 and i.invocation_id = $2
			  and i.created_at >= statement_timestamp() - make_interval(secs => $4)
		`, owner, id, s.KeyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds(), refused != nil)
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read an invocation and its steps: %w", err)
	}
	defer rows.Close()
	var bound *string
	steps := []invocations.Step{}
	for rows.Next() {
		var digest, generation string
		var key *string
		var status *int
		var liveLease, hasRecovery, committed bool
		if err := rows.Scan(&digest, &generation, &key, &status, &liveLease, &hasRecovery, &committed); err != nil {
			return nil, nil, fmt.Errorf("scan an invocation step: %w", err)
		}
		if refused != nil && (digest != refused.digest || refused.generation != "" && generation != refused.generation) {
			return nil, []invocations.Step{}, nil
		}
		bound = &digest
		if key != nil {
			steps = append(steps, invocations.Step{Key: *key, State: invocationStepState(status, liveLease, hasRecovery, committed), Status: status})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read an invocation's steps: %w", err)
	}
	slices.SortFunc(steps, func(left, right invocations.Step) int { return strings.Compare(left.Key, right.Key) })
	return bound, steps, nil
}

func unionInvocationSteps(stored []invocations.Step, requested []string) []invocations.Step {
	if len(requested) == 0 {
		return stored
	}
	keys := slices.Clone(requested)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	steps := make([]invocations.Step, 0, len(stored)+len(keys))
	at := 0
	for _, key := range keys {
		for at < len(stored) && stored[at].Key < key {
			steps = append(steps, stored[at])
			at++
		}
		if at < len(stored) && stored[at].Key == key {
			steps = append(steps, stored[at])
			at++
		} else {
			steps = append(steps, invocations.Step{Key: key, State: invocationStateNone})
		}
	}
	return append(steps, stored[at:]...)
}

// durableInvocationSteps is the steps of input's invocation that a refusal lists: those that wrote.
// A step that outlived its invocation is refused under the generation it was claimed in, and a later
// invocation of the same id is none of its own, so a generation that is no longer bound lists none.
func (s *Server) durableInvocationSteps(ctx context.Context, owner string, input *invocationInput, generation string) ([]invocations.Step, error) {
	_, steps, err := s.readInvocationSteps(ctx, owner, input.id, &invocationBinding{digest: input.digest, generation: generation})
	return steps, err
}
