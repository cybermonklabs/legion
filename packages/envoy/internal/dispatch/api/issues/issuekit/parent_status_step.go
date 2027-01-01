package issuekit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteParentStatusRepair reopens one issue as a step of the server's own work. The step takes in its
// opening each lock that the write below asks for, so the write waits for none of them while it holds
// an issue.
func (s *Server) WriteParentStatusRepair(ctx context.Context, call core.IssueWriteCall) (_ IssueWriteResult, err error) {
	ctx, ended := core.MarkDependencyWrites(ctx)
	defer ended()
	MarkDependencyWrite(ctx)
	defer func() { err = s.RefuseWriteConflict(ctx, err) }()
	pool, err := s.ReadyPool()
	if err != nil {
		return IssueWriteResult{}, err
	}
	read, err := ReadIssueWrite(ctx, pool, call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	call.FirstRead = &core.FirstIssueRead{}
	if err := call.FirstRead.Once(ctx, pool, call.Writer, &read); err != nil {
		return IssueWriteResult{}, err
	}
	scope := &loneIssueWrite{server: s.Server}
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (written IssueWriteResult, err error) {
		err = pool.InBackground(ctx, store.BackgroundStep{
			Name: "parent-statuses", Subject: call.Key, OutsidePlaces: true,
			Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
			Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
				return s.lockParentStatusRepair(ctx, tx, scope, call, read)
			},
			Work: func(ctx context.Context, tx pgx.Tx) (err error) {
				defer tx.Rollback(ctx)
				tx = docs.FenceTransactionSchema(ctx, tx)
				documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
				defer ledger.Discard()
				opened := OpenedIssueWrite{
					Tx: tx, Ledger: ledger, DocumentCtx: documentCtx,
					ownersLocked: func() error { return nil },
				}
				written, err = s.PrepareIssueWrite(ctx, call, read, opened, scope, func(apply PreparedIssueWrite) (IssueWriteResult, error) {
					return apply()
				})
				return err
			},
		})
		return written, err
	})
}

func (s *Server) lockParentStatusRepair(ctx context.Context, tx pgx.Tx, scope issueWriteScope, call core.IssueWriteCall, read core.IssueWriteRead) error {
	key, actor := call.Key, call.Writer.Actor
	var project string
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
		return err
	}
	if _, err := scope.readProvenSessions(ctx, tx, key, project); err != nil {
		return err
	}
	if trees, takes := issueTreesOf(key, read, call.Fields, true); takes {
		if _, err := scope.lockDependencies(ctx, tx, key, trees); err != nil {
			return err
		}
	}
	reached, err := scope.reachedOwners(ctx, tx, key, issueWriteReach{reopens: true})
	if err != nil {
		return err
	}
	chain, err := scope.lockOwners(ctx, tx, key, issueOwnerChain{parent: true, onReopen: true, authority: true}, reached)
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
	return scope.lockEventOwners(ctx, tx, rankOrderOwners(projects, actor))
}
