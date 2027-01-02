package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteParentStatusRepair reopens one issue as a step of the server's own work.
func (s *Server) WriteParentStatusRepair(ctx context.Context, call core.IssueWriteCall) (_ IssueWriteResult, err error) {
	ctx, ended := core.CountTreesOfIssue(ctx, call.Key)
	defer ended()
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
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (written IssueWriteResult, err error) {
		var w *issueWrite
		err = pool.InBackground(ctx, store.BackgroundStep{
			Name: "parent-statuses", Subject: call.Key, OutsidePlaces: true,
			Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, Settings: s.issueWriteSettings(),
			Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
				w = &issueWrite{server: s, call: call, read: read, scope: &loneIssueWrite{server: s.Server}, opened: OpenedIssueWrite{Tx: docs.FenceTransactionSchema(ctx, tx)}}
				return w.open(ctx)
			},
			Work: func(ctx context.Context, tx pgx.Tx) (err error) {
				defer tx.Rollback(ctx)
				tx = docs.FenceTransactionSchema(ctx, tx)
				documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
				defer ledger.Discard()
				w.opened = OpenedIssueWrite{Tx: tx, Ledger: ledger, DocumentCtx: documentCtx}
				written, err = w.prepare(ctx, func(apply PreparedIssueWrite) (IssueWriteResult, error) {
					return apply()
				})
				return err
			},
		})
		return written, err
	})
}
