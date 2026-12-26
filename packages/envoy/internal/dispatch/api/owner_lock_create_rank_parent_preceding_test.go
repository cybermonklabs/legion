package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func createRankPrecedingLockProjectIssueDependencies(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`, project); err != nil {
		return fmt.Errorf("lock project issue dependencies: %w", err)
	}
	return nil
}

func createRankPrecedingLockDeploymentIssueDependencies(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`); err != nil {
		return fmt.Errorf("lock deployment issue dependencies: %w", err)
	}
	return nil
}

func createRankPrecedingLockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, waits issueWaitsInput, parent string) error {
	foreign, err := createRankPrecedingForeignDependencyTargets(ctx, tx, project, caller, waits, parent)
	if err != nil {
		return err
	}
	projects := make([]string, 0, len(foreign)+1)
	projects = append(projects, project)
	for _, target := range foreign {
		projects = append(projects, target.project)
	}
	ordered, err := docs.ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return err
	}
	for _, p := range ordered {
		if err := createRankPrecedingLockProjectIssueDependencies(ctx, tx, p); err != nil {
			return err
		}
	}
	return createRankPrecedingLockDeploymentIssueDependencies(ctx, tx)
}

func createRankPrecedingForeignDependencyTargets(ctx context.Context, q queryer, project, caller string, waits issueWaitsInput, parent string) ([]dependencyKey, error) {
	keys := waits.targets
	if parent != "" {
		keys = append([]string{parent}, waits.targets...)
	}
	named, err := createRankPrecedingReadDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := referenceSeen(ctx)
	credential := listedCredential(ctx, caller)
	unseen := func(dependency dependencyKey) bool {
		if caller != "" && (dependency.project == "" ||
			!access.CredentialCovers(credential, dependency.project, dependency.private)) {
			return true
		}
		return !seen(dependency.project)
	}
	namedTargets := named
	if parent != "" {
		namedTargets = named[1:]
		if unseen(named[0]) {
			return nil, parentNotFound(parent)
		}
	}
	for _, target := range namedTargets {
		if unseen(target) {
			return nil, waits.notFound(target.key)
		}
	}
	foreign := make([]dependencyKey, 0, len(named))
	for _, dependency := range named {
		if dependency.project != "" && dependency.project != project {
			foreign = append(foreign, dependency)
		}
	}
	return foreign, nil
}

func createRankPrecedingReadDependencyKeys(ctx context.Context, q queryer, keys []string) ([]dependencyKey, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select named.key, coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from unnest($1::text[]) with ordinality as named(key, position)
		left join issues i on i.key = named.key
		left join projects p on p.key = i.project_key
		order by named.position
	`, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependencyKey, error) {
		var target dependencyKey
		return target, row.Scan(&target.key, &target.project, &target.private)
	})
}

func createRankPrecedingLockIssueOwners(ctx context.Context, tx pgx.Tx, key string, others ...string) (*string, error) {
	var parent *string
	err := createRankPrecedingLockIssueOwnersAndRead(ctx, tx, key, others, parentKeyRead, &parent)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return parent, nil
}

func createRankPrecedingLockIssueOwnersAndRead(ctx context.Context, tx pgx.Tx, key string, others []string, read string, dest ...any) error {
	owners := make([]store.Owner, 0, len(others)+1)
	owners = append(owners, store.IssueOwner(key))
	for _, other := range others {
		owners = append(owners, store.IssueOwner(other))
	}
	return store.LockOwnersAndRead(ctx, tx, owners, read, []any{key}, dest...)
}

func createRankPrecedingLockPatchOwners(ctx context.Context, tx pgx.Tx, key string, named ...string) error {
	_, err := createRankPrecedingLockIssueOwners(ctx, tx, key, named...)
	return err
}

func createRankPrecedingLockPatchOwnersAndParent(ctx context.Context, tx pgx.Tx, key string, chainOnReopen, authorityChain bool, named ...string) ([]string, error) {
	checkChain := chainOnReopen || authorityChain
	rows := make([]string, 0, len(named)+2)
	for range parentLockAttempts {
		var (
			parent, lockedParent *string
			closed, lockedClosed bool
			chain, lockedChain   []string
			err                  error
		)
		read := lockChainRead
		if authorityChain {
			read = authorityLockChainRead
		}
		if checkChain {
			err = tx.QueryRow(ctx, read, key).Scan(&parent, &closed, &chain)
		} else {
			err = tx.QueryRow(ctx, parentKeyRead, key).Scan(&parent)
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows[:0], named...)
		if parent != nil {
			rows = append(rows, *parent)
		}
		chainLocked := authorityChain || closed
		if chainLocked {
			rows = append(rows, chain...)
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if checkChain {
			err = createRankPrecedingLockIssueOwnersAndRead(ctx, attempt, key, rows, read, &lockedParent, &lockedClosed, &lockedChain)
		} else {
			lockedParent, err = createRankPrecedingLockIssueOwners(ctx, attempt, key, rows...)
		}
		if err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		chainNeeded := authorityChain || lockedClosed
		chainHeld := !chainNeeded || (chainLocked && slices.Equal(chain, lockedChain))
		if stringPointersEqual(parent, lockedParent) && chainHeld {
			return lockedChain, attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
	}
	if !checkChain {
		return nil, errorf(apicode.ParentContended,
			"%s's parent changed at each of %d attempts while this request waited to lock it, so nothing was applied: read the issue and retry", key, parentLockAttempts)
	}
	return nil, errorf(apicode.ParentContended,
		"%s's parent or the issues above it changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, parentLockAttempts)
}
