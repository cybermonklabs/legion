package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type invocationInput struct {
	id      string
	digest  string
	session string
}

func (input *invocationInput) physicalKey(generation, logicalKey string) string {
	if input.session == "" {
		return "/" + generation + "/" + logicalKey
	}
	return "/" + generation + "/" + sessionLoginPrefix + input.session + "/" + logicalKey
}

type invocationInputKey struct{}

func withInvocation(r *http.Request, input *invocationInput) *http.Request {
	if input == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), invocationInputKey{}, input))
}

func invocationOf(r *http.Request) *invocationInput {
	input, _ := r.Context().Value(invocationInputKey{}).(*invocationInput)
	return input
}

func parseInvocation(r *http.Request) (*invocationInput, error) {
	if core.RequestAPIVersion(r) != core.ApiV2 {
		return nil, nil
	}
	ids := r.Header.Values(contracts.DispatchInvocationIDHeader)
	digests := r.Header.Values(contracts.DispatchInvocationDigestHeader)
	if len(ids) == 0 && len(digests) == 0 {
		return nil, nil
	}
	invalid := core.Errorf(apicode.KeyInvalid,
		"%s and %s must each be sent once with a valid %s; the invocation id is 1 to %d letters, digits, '.', '_', ':' or '-', and its digest is exactly 64 ASCII hexadecimal digits",
		contracts.DispatchInvocationIDHeader, contracts.DispatchInvocationDigestHeader,
		contracts.IdempotencyKeyHeader, contracts.IdempotencyKeyMax)
	if len(ids) != 1 || len(digests) != 1 || !core.RequestKeyPattern.MatchString(ids[0]) || !validInvocationDigest(digests[0]) {
		return nil, invalid
	}
	if _, present, err := core.RequestKeyHeader(r); !present || err != nil {
		return nil, invalid
	}
	return &invocationInput{id: ids[0], digest: digests[0]}, nil
}

func validInvocationDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for i := range len(digest) {
		c := digest[i]
		if !('0' <= c && c <= '9') && !('a' <= c && c <= 'f') && !('A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

func invocationDigestReused(id string) error {
	return core.Errorf(apicode.KeyReused,
		"%s %q was already bound to a different digest; this request was not run: changed invocation inputs need a new invocation id",
		contracts.DispatchInvocationIDHeader, id)
}

func (s *server) resolveInvocationKey(ctx context.Context, owner string, input *invocationInput, logicalKey string) (physical string, found bool, err error) {
	if input == nil {
		return logicalKey, true, nil
	}
	var generation, digest string
	err = s.Deps.Store.Pool.QueryRow(ctx, `
		select generation::text, digest from request_invocations
		where login = $1 and invocation_id = $2
		  and created_at >= statement_timestamp() - make_interval(secs => $3)
	`, owner, input.id, contracts.IdempotencyKeyTTL.Seconds()).Scan(&generation, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("resolve an invocation step key: %w", err)
	}
	if digest != input.digest {
		return "", false, invocationDigestReused(input.id)
	}
	return input.physicalKey(generation, logicalKey), true, nil
}

func (s *server) claimInvocationStep(ctx context.Context, owner string, input *invocationInput, logicalKey, requestDigest, method, path string) (claim core.RequestKeyClaim, inserted bool, err error) {
	ctx = store.WithoutBeforeCommit(ctx)
	tx, err := s.Deps.Store.Pool.Begin(ctx)
	if err != nil {
		return claim, false, fmt.Errorf("begin an invocation step claim: %w", err)
	}
	defer tx.Rollback(ctx)
	var generation string
	err = tx.QueryRow(ctx, `
		insert into request_invocations (login, invocation_id, generation, digest)
		values ($1, $2, gen_random_uuid(), $3)
		on conflict (login, invocation_id) do nothing
		returning generation::text
	`, owner, input.id, input.digest).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		var digest string
		err = tx.QueryRow(ctx, `
			select generation::text, digest from request_invocations
			where login = $1 and invocation_id = $2 for update
		`, owner, input.id).Scan(&generation, &digest)
		if errors.Is(err, pgx.ErrNoRows) {
			return claim, false, pgx.ErrNoRows
		}
		if err != nil {
			return claim, false, fmt.Errorf("lock an invocation: %w", err)
		}
		var expired bool
		if err := tx.QueryRow(ctx, `
			select created_at < statement_timestamp() - make_interval(secs => $3)
			from request_invocations where login = $1 and invocation_id = $2
		`, owner, input.id, contracts.IdempotencyKeyTTL.Seconds()).Scan(&expired); err != nil {
			return claim, false, fmt.Errorf("read the locked invocation's deadline: %w", err)
		}
		if expired {
			if _, err := tx.Exec(ctx, `delete from request_invocations where login = $1 and invocation_id = $2`, owner, input.id); err != nil {
				return claim, false, fmt.Errorf("expire an invocation: %w", err)
			}
			err = tx.QueryRow(ctx, `
				insert into request_invocations (login, invocation_id, generation, digest, created_at)
				values ($1, $2, gen_random_uuid(), $3, statement_timestamp())
				returning generation::text
			`, owner, input.id, input.digest).Scan(&generation)
			if err != nil {
				return claim, false, fmt.Errorf("bind a fresh invocation generation: %w", err)
			}
		} else if digest != input.digest {
			return claim, false, invocationDigestReused(input.id)
		}
	} else if err != nil {
		return claim, false, fmt.Errorf("bind an invocation: %w", err)
	}
	claim = core.RequestKeyClaim{Login: owner, Key: input.physicalKey(generation, logicalKey), Logical: logicalKey, Generation: generation}
	err = tx.QueryRow(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path, created_at, leased_at)
		values ($1, $2, $3, $4, $5, statement_timestamp(), statement_timestamp())
		on conflict do nothing
		returning attempt, created_at
	`, owner, claim.Key, requestDigest, method, path).Scan(&claim.Attempt, &claim.CreatedAt)
	if err == nil {
		inserted = true
		bound, err := tx.Exec(ctx, `
			insert into request_invocation_steps (login, generation, step_key, physical_key)
			values ($1, $2::uuid, $3, $4)
			on conflict do nothing
		`, owner, generation, logicalKey, claim.Key)
		if err != nil {
			return claim, false, fmt.Errorf("bind an invocation step to its request key: %w", err)
		}
		if bound.RowsAffected() == 0 {
			return claim, false, core.Errorf(apicode.KeyReused,
				"%s %q already names a step that another session sent in %s %q; this request was not run: send this session's step under a key of its own",
				contracts.IdempotencyKeyHeader, logicalKey, contracts.DispatchInvocationIDHeader, input.id)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return claim, false, fmt.Errorf("claim an invocation step key: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return claim, false, fmt.Errorf("commit an invocation step claim: %w", err)
	}
	return claim, inserted, nil
}

func sweepRequestInvocations(ctx context.Context, pool *store.Pool) error {
	if err := deleteSweepBatches(ctx, pool, `
		delete from request_invocation_steps where ctid = any(array(
			select step.ctid from request_invocation_steps step
			join request_invocations invocation using (login, generation)
			where invocation.created_at < now() - make_interval(secs => $1)
			limit $2 for update of invocation skip locked
		))
	`, contracts.IdempotencyKeyTTL.Seconds(), maintenanceSweepBatch); err != nil {
		return err
	}
	return deleteSweepBatches(ctx, pool, `
		delete from request_invocations where ctid in (
			select ctid from request_invocations invocation
			where created_at < now() - make_interval(secs => $1)
			and not exists (
				select from request_invocation_steps step
				where step.login = invocation.login and step.generation = invocation.generation
			) limit $2
		)
	`, contracts.IdempotencyKeyTTL.Seconds(), maintenanceSweepBatch)
}
