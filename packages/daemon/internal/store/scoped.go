package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type factGated interface {
	FactGate(ctx context.Context, exclusive bool) (release func(), err error)
}

type stepClaimFencesKey struct{}

type stepClaimFences struct {
	projects []string
	claims   []string
}

func (f stepClaimFences) Error() string {
	return fmt.Sprintf("settle runs after fencing workflow projects %v and claims %v", f.projects, f.claims)
}

// RequireStepClaimFences replays a scoped write that found counted runs it must end.
// On replay it locks the existing workflow composition rows before the claims,
// ahead of any handler writes to steps or deliveries.
func RequireStepClaimFences(ctx context.Context, project string, claims ...claim.Token) error {
	if len(claims) == 0 {
		return nil
	}
	fenced, ok := ctx.Value(stepClaimFencesKey{}).(stepClaimFences)
	if !ok {
		return fmt.Errorf("settle counted runs of %v outside a scoped write", claims)
	}
	var missing stepClaimFences
	if !slices.Contains(fenced.projects, project) {
		missing.projects = append(missing.projects, project)
	}
	for _, token := range claims {
		if key := string(token); !slices.Contains(fenced.claims, key) && !slices.Contains(missing.claims, key) {
			missing.claims = append(missing.claims, key)
		}
	}
	if len(missing.projects) != 0 || len(missing.claims) != 0 {
		return missing
	}
	return nil
}

func TransactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, pgx.ReadWrite, write)
}

func ReadScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, read func(context.Context, pgx.Tx) error) error {
	return transactScoped(ctx, pool, what, scope, pgx.ReadOnly, read)
}

func transactScoped(ctx context.Context, pool TxPool, what string, scope treelock.Scope, mode pgx.TxAccessMode, write func(context.Context, pgx.Tx) error) error {
	if options, joining := pg.CommitOptions(ctx); joining {
		if mode != pgx.ReadOnly {
			options = pgx.TxOptions{}
		}
		return pg.TransactRaw(ctx, pool, options, scopedWrite(what, scope, write, nil))
	}
	ctx = pg.InClass(ctx, pg.ClassFacts)
	var stepClaims stepClaimFences
	for attempt := 1; ; {
		err := scopedAttempt(ctx, pool, what, scope, mode, stepClaims, write)
		if err == nil {
			return nil
		}
		if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
			return err
		}
		var missing stepClaimFences
		if errors.As(err, &missing) {
			stepClaims.projects = append(stepClaims.projects, missing.projects...)
			stepClaims.claims = append(stepClaims.claims, missing.claims...)
			continue
		}
		next, reason, retry := treelock.Next(scope, err, attempt)
		if !retry {
			return err
		}
		treelock.NoteFallback(what, reason)
		scope = next
		attempt++
	}
}

func scopedAttempt(ctx context.Context, pool TxPool, what string, scope treelock.Scope, mode pgx.TxAccessMode,
	stepClaims stepClaimFences, write func(context.Context, pgx.Tx) error) error {
	release := func() {}
	if gate, ok := pool.(factGated); ok {
		var err error
		if release, err = gate.FactGate(ctx, scope.Kind == treelock.KindExclusive); err != nil {
			return fmt.Errorf("%s: wait for the pool's fact gate: %w", what, err)
		}
	}
	defer release()
	fenced := func(ctx context.Context, tx pgx.Tx) error {
		if len(stepClaims.claims) != 0 {
			if _, err := tx.Exec(ctx, `select project from core_obligation_tables
				where core = 'workflow' and project = any($1::text[]) order by project for update`, stepClaims.projects); err != nil {
				return fmt.Errorf("%s: lock the workflow obligations of %v before fencing their claims: %w", what, stepClaims.projects, err)
			}
			if _, err := tx.Exec(ctx, `select token from claims where token = any($1::text[]) order by token for share`, stepClaims.claims); err != nil {
				return fmt.Errorf("%s: fence the generations of %v: %w", what, stepClaims.claims, err)
			}
		}
		return write(context.WithValue(ctx, stepClaimFencesKey{}, stepClaims), tx)
	}
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: mode}, scopedWrite(what, scope, fenced, release))
}

func scopedWrite(what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error, release func()) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if release != nil {
			pg.OnCommitReleasing(ctx, release)
			treelock.HeldOf(ctx).MarkRunner()
		}
		if err := treelock.Take(ctx, tx, scope); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return write(ctx, tx)
	}
}
