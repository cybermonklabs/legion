package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteParentStatusRepair reopens one issue as a step of the server's own work. The step takes in its
// opening each lock that the write below asks for, so the write waits for none of them while it holds
// an issue.
func (s *Server) WriteParentStatusRepair(ctx context.Context, call IssueWriteCall) (written IssueWriteResult, err error) {
	ctx = MarkDependencyWrites(ctx)
	defer func() { err = s.RefuseWriteConflict(ctx, err) }()
	pool, err := s.ReadyPool()
	if err != nil {
		return IssueWriteResult{}, err
	}
	read, err := ReadIssueWrite(ctx, pool, call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := new(firstIssueRead).once(ctx, pool, call.Writer, &read); err != nil {
		return IssueWriteResult{}, err
	}
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "parent-statuses", Subject: call.Key, OutsidePlaces: true,
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return s.lockParentStatusRepair(ctx, tx, call.Key, read)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
			defer ledger.Discard()
			opened := OpenedIssueWrite{
				Tx: tx, Ledger: ledger, DocumentCtx: documentCtx,
				ownersLocked: func() error { return nil },
			}
			written, err = s.PrepareIssueWrite(ctx, call, read, opened, nil, func(apply PreparedIssueWrite) (IssueWriteResult, error) {
				return apply()
			})
			return err
		},
	})
	return written, err
}

func (s *Server) lockParentStatusRepair(ctx context.Context, tx pgx.Tx, key string, read issueWriteRead) error {
	var project string
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
		return err
	}
	if _, err := ReadProvenSessionsShared(ctx, tx, project); err != nil {
		return err
	}
	if _, err := s.LockDependencyWrite(ctx, tx, issueTreesOf(key, read, true), apicode.DependencyCycle); err != nil {
		return err
	}
	above, err := refs.IssueAncestors(ctx, tx, key)
	if err != nil {
		return err
	}
	waiting, err := IssuesWaitingOn(ctx, tx, append([]string{key}, above...))
	if err != nil {
		return err
	}
	chain, err := lockPatchOwnersAndParent(ctx, tx, key, true, true, waiting...)
	if err != nil {
		return err
	}
	before, err := s.LoadIssue(ctx, tx, key)
	if err != nil {
		return err
	}
	projects, err := rankOrderProjects(ctx, tx, slices.Concat([]string{key}, before.BlockedBy, chain))
	if err != nil {
		return err
	}
	return s.Deps.Events.LockOwners(ctx, tx, rankOrderOwners(projects, ParentStatusRuleActor)...)
}
