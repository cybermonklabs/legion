package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ErrExecutionScopeChanged means the requested change cannot be applied to the recorded scope.
var ErrExecutionScopeChanged = errors.New("execution scope identity changed or is no longer open")

const executionScopeColumns = `claim_token, generation, project, issue, tree, start_binding, locator,
	issued_at, stop_requested_at, ended_at, end_kind`

// OpenExecutionScope records the scope under the same transaction that reserves or recovers it.
func OpenExecutionScope(ctx context.Context, tx pgx.Tx, scope runtime.ExecutionScope) error {
	return openExecutionScope(ctx, tx, scope, true)
}

func openExecutionScope(ctx context.Context, tx pgx.Tx, scope runtime.ExecutionScope, allowNewPermit bool) error {
	if scope.Project == "" || !validScopeIdentity(scope.Claim, scope.Generation, scope.Locator) {
		return ErrExecutionScopeChanged
	}
	if scope.StartBinding == "" || allowNewPermit {
		inserted, err := tx.Exec(ctx, `insert into execution_scopes
			(claim_token, generation, project, issue, tree, start_binding, locator)
			values ($1, $2, $3, $4, $5, $6, $7::jsonb) on conflict (claim_token, generation) do nothing`,
			scope.Claim, scope.Generation, scope.Project, scope.Issue, scope.Tree, scope.StartBinding, scope.Locator)
		if err != nil || inserted.RowsAffected() != 0 {
			return err
		}
	}
	stored, err := lockExecutionScope(ctx, tx, scope.Claim, scope.Generation)
	if err != nil {
		return err
	}
	if stored.Project != scope.Project || stored.Issue != scope.Issue {
		return ErrExecutionScopeChanged
	}
	bindLocator := scope.Locator != nil && stored.Locator == nil
	if scope.StartBinding != "" && scope.StartBinding != stored.StartBinding ||
		scope.Locator != nil && stored.Locator != nil && !sameScopeLocator(scope.Locator, stored.Locator) ||
		bindLocator && !stored.EndedAt.IsZero() {
		return ErrExecutionScopeChanged
	}
	if !bindLocator {
		return nil
	}
	_, err = tx.Exec(ctx, `update execution_scopes set locator = $3::jsonb
		where claim_token = $1 and generation = $2`, scope.Claim, scope.Generation, scope.Locator)
	return err
}

// OpenExecutionScope records an exact scope in its own transaction.
func (s *Store) OpenExecutionScope(ctx context.Context, scope runtime.ExecutionScope) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return OpenExecutionScope(ctx, tx, scope)
	})
}

// MarkExecutionScopeIssued consumes a permit once while the caller holds the issue and claim locks.
func MarkExecutionScopeIssued(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64, binding string) (bool, error) {
	if binding == "" || !validScopeIdentity(token, generation, nil) {
		return false, ErrExecutionScopeChanged
	}
	tag, err := tx.Exec(ctx, `update execution_scopes set issued_at = now()
		where claim_token = $1 and generation = $2 and start_binding = $3
		and issued_at is null and stop_requested_at is null and ended_at is null`, token, generation, binding)
	return tag.RowsAffected() == 1, err
}

// RequestExecutionScopeStop makes the obligation durable before a stop or a write that loses its locator.
func RequestExecutionScopeStop(ctx context.Context, tx pgx.Tx, scope runtime.ExecutionScope) error {
	if err := openExecutionScope(ctx, tx, scope, false); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update execution_scopes set stop_requested_at = now()
		where claim_token = $1 and generation = $2 and ended_at is null and stop_requested_at is null`, scope.Claim, scope.Generation)
	return err
}

// RequestExecutionScopeStop records a stop obligation in its own transaction.
func (s *Store) RequestExecutionScopeStop(ctx context.Context, scope runtime.ExecutionScope) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RequestExecutionScopeStop(ctx, tx, scope)
	})
}

// ResolveExecutionScope settles the record after the caller verifies exact runtime evidence or seals an unissued permit.
func ResolveExecutionScope(ctx context.Context, tx pgx.Tx, proof runtime.ExecutionScopeEnd) error {
	if proof.At.IsZero() || !validScopeIdentity(proof.Claim, proof.Generation, proof.Locator) {
		return ErrExecutionScopeChanged
	}
	stored, err := lockExecutionScope(ctx, tx, proof.Claim, proof.Generation)
	if errors.Is(err, ErrExecutionScopeChanged) && proof.Locator != nil && proof.StartBinding == "" {
		stored, err = importLegacyExecutionScope(ctx, tx, proof)
	}
	if err != nil {
		return err
	}
	if proof.StartBinding != stored.StartBinding || !matchesScopeEnd(stored, proof) {
		return ErrExecutionScopeChanged
	}
	if !stored.EndedAt.IsZero() {
		return nil
	}
	_, err = tx.Exec(ctx, `update execution_scopes set ended_at = $3, end_kind = $4
		where claim_token = $1 and generation = $2`, proof.Claim, proof.Generation, proof.At, proof.Kind)
	if err != nil {
		return err
	}
	return recordScopedTaskEnds(ctx, tx, stored, proof)
}

// ResolveExecutionScope settles an exact scope in its own transaction.
func (s *Store) ResolveExecutionScope(ctx context.Context, proof runtime.ExecutionScopeEnd) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return ResolveExecutionScope(ctx, tx, proof)
	})
}

func matchesScopeEnd(scope runtime.ExecutionScope, proof runtime.ExecutionScopeEnd) bool {
	if proof.Kind == runtime.ScopeSealedNoStart {
		return scope.StartBinding != "" && scope.IssuedAt.IsZero() &&
			(proof.Locator == nil || sameScopeLocator(scope.Locator, proof.Locator))
	}
	if !sameScopeLocator(scope.Locator, proof.Locator) {
		return false
	}
	switch proof.Kind {
	case runtime.ScopeEnded:
		return proof.Locator != nil
	case runtime.ScopePodLost:
		return proof.Locator != nil && proof.Locator.Sandbox != nil
	case runtime.ScopeLocalEnded:
		return proof.Locator != nil && proof.Locator.Tmux != nil
	case runtime.ScopeStartRefused:
		return scope.StartBinding != "" || proof.Locator != nil
	default:
		return false
	}
}

func validScopeIdentity(token claim.Token, generation uint64, loc *runtime.Locator) bool {
	return token != "" && generation != 0 && generation <= math.MaxInt64 &&
		(loc == nil || loc.Claim == token && loc.Validate() == nil &&
			(loc.Sandbox == nil || loc.Sandbox.Generation == generation) &&
			(loc.Tmux == nil || loc.Tmux.Generation == 0 || loc.Tmux.Generation == generation))
}

func sameScopeLocator(a, b *runtime.Locator) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Runtime != b.Runtime || a.Claim != b.Claim || a.Incarnation != b.Incarnation {
		return false
	}
	if a.Sandbox != nil && b.Sandbox != nil {
		x, y := a.Sandbox, b.Sandbox
		return x.Namespace == y.Namespace && x.Name == y.Name && x.PodUID == y.PodUID &&
			x.Container == y.Container && x.Generation == y.Generation
	}
	return a.Tmux != nil && b.Tmux != nil && *a.Tmux == *b.Tmux
}

func lockExecutionScope(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64) (runtime.ExecutionScope, error) {
	row := tx.QueryRow(ctx, `select `+executionScopeColumns+` from execution_scopes
		where claim_token = $1 and generation = $2 for update`, token, generation)
	scope, err := scanExecutionScope(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return scope, ErrExecutionScopeChanged
	}
	return scope, err
}

func scanExecutionScope(row pgx.Row) (runtime.ExecutionScope, error) {
	var scope runtime.ExecutionScope
	var issued, stopped, ended *time.Time
	var endKind *runtime.ExecutionScopeEndKind
	err := row.Scan(&scope.Claim, &scope.Generation, &scope.Project, &scope.Issue, &scope.Tree, &scope.StartBinding,
		&scope.Locator, &issued, &stopped, &ended, &endKind)
	if endKind != nil {
		scope.EndKind = *endKind
	}
	scope.IssuedAt, scope.StopRequestedAt, scope.EndedAt = orZero(issued), orZero(stopped), orZero(ended)
	return scope, err
}

// UnresolvedClaimScopes reads every generation that still holds an exact claim.
func (s *Store) UnresolvedClaimScopes(ctx context.Context, token claim.Token) ([]runtime.ExecutionScope, error) {
	return s.readUnresolvedScopes(ctx, `claim_token = $1`, token)
}

// UnresolvedClaimScopes includes scope changes in the caller's transaction.
func UnresolvedClaimScopes(ctx context.Context, tx pgx.Tx, token claim.Token) ([]runtime.ExecutionScope, error) {
	return readUnresolvedScopes(ctx, tx, `claim_token = $1`, token)
}

// UnresolvedIssueScopes reads the unresolved generations of one issue.
func (s *Store) UnresolvedIssueScopes(ctx context.Context, project, issue string) ([]runtime.ExecutionScope, error) {
	return s.readUnresolvedScopes(ctx, `project = $1 and issue = $2`, project, issue)
}

// UnresolvedIssueScopes includes scope changes in the caller's transaction.
func UnresolvedIssueScopes(ctx context.Context, tx pgx.Tx, project, issue string) ([]runtime.ExecutionScope, error) {
	return readUnresolvedScopes(ctx, tx, `project = $1 and issue = $2`, project, issue)
}

// UnresolvedProjectScopes reads the unresolved generations of one project.
func (s *Store) UnresolvedProjectScopes(ctx context.Context, project string) ([]runtime.ExecutionScope, error) {
	return s.readUnresolvedScopes(ctx, `project = $1`, project)
}

// UnresolvedProjectScopes includes scope changes in the caller's transaction.
func UnresolvedProjectScopes(ctx context.Context, tx pgx.Tx, project string) ([]runtime.ExecutionScope, error) {
	return readUnresolvedScopes(ctx, tx, `project = $1`, project)
}

func (s *Store) readUnresolvedScopes(ctx context.Context, predicate string, args ...any) ([]runtime.ExecutionScope, error) {
	return ReadOnly(ctx, s.pool, "read unresolved execution scopes", func(ctx context.Context, tx pgx.Tx) ([]runtime.ExecutionScope, error) {
		return readUnresolvedScopes(ctx, tx, predicate, args...)
	})
}

func readUnresolvedScopes(ctx context.Context, tx pgx.Tx, predicate string, args ...any) ([]runtime.ExecutionScope, error) {
	rows, err := tx.Query(ctx, `with unresolved as (
		select `+executionScopeColumns+` from execution_scopes where ended_at is null
		union all
		select c.token, identity.generation, c.project, c.issue, c.tree, '', legacy.locator,
			null::timestamptz, case when legacy.stopping then c.updated_at end, null::timestamptz, null::text
		from claims c
		cross join lateral (values
			(c.locator, false),
			(c.infrastructure_failure #> '{pendingStop,locator}', true)
		) legacy(locator, stopping)
		cross join lateral (select coalesce(
			case when legacy.stopping then nullif(c.infrastructure_failure #>> '{pendingStop,generation}', '')::bigint end,
			nullif(legacy.locator #>> '{sandbox,generation}', '')::bigint,
			nullif(legacy.locator #>> '{tmux,generation}', '')::bigint, c.generation) as generation
		) identity
		where (legacy.stopping and (c.infrastructure_failure ? 'pendingStop') is true
			or not legacy.stopping and legacy.locator is not null and (
				(c.infrastructure_failure ? 'pendingStop') is not true
				or legacy.locator->>'incarnation' is distinct from c.infrastructure_failure #>> '{pendingStop,locator,incarnation}'))
		and not exists (select 1 from execution_scopes e where e.claim_token = c.token and (
			e.locator->>'incarnation' = legacy.locator->>'incarnation'
			or e.generation = identity.generation and (not legacy.stopping or legacy.locator->>'incarnation' is null)))
	)
	select `+executionScopeColumns+` from unresolved where `+predicate+` order by claim_token, generation`, args...)
	if err != nil {
		return nil, fmt.Errorf("read unresolved execution scopes: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (runtime.ExecutionScope, error) {
		return scanExecutionScope(row)
	})
}

func importLegacyExecutionScope(ctx context.Context, tx pgx.Tx, proof runtime.ExecutionScopeEnd) (runtime.ExecutionScope, error) {
	scopes, err := UnresolvedClaimScopes(ctx, tx, proof.Claim)
	if err != nil {
		return runtime.ExecutionScope{}, err
	}
	for _, scope := range scopes {
		if scope.Generation != proof.Generation || !sameScopeLocator(scope.Locator, proof.Locator) {
			continue
		}
		if err := OpenExecutionScope(ctx, tx, scope); err != nil {
			return runtime.ExecutionScope{}, err
		}
		return lockExecutionScope(ctx, tx, proof.Claim, proof.Generation)
	}
	return runtime.ExecutionScope{}, ErrExecutionScopeChanged
}
