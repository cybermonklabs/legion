package evaladapter

import (
	"context"
	"iter"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (*deliveryProvider) DrainPending(ctx context.Context, pool *store.Pool) (int64, error) {
	return delivery.DrainPending(ctx, pool)
}

func (*deliveryProvider) DrainAfterCommit(ctx context.Context, pool *store.Pool, warning string) {
	delivery.DrainAfterCommit(ctx, pool, warning)
}

func (*deliveryProvider) PruneChanges(ctx context.Context, pool *store.Pool) (int64, error) {
	return delivery.PruneChanges(ctx, pool)
}

func (*deliveryProvider) ChangesHead(ctx context.Context, q store.Queryer) (ports.ChangeCursor, error) {
	cursor, err := delivery.ChangesHead(ctx, q)
	return ports.ChangeCursor{Seq: cursor.Seq, At: cursor.At, ReadAt: cursor.ReadAt}, err
}

func (*deliveryProvider) CursorLost(ctx context.Context, q store.Queryer, cursor ports.ChangeCursor, now time.Time) (bool, error) {
	return delivery.CursorLost(ctx, q, delivery.ChangeCursor{Seq: cursor.Seq, At: cursor.At, ReadAt: cursor.ReadAt}, now)
}

func (*deliveryProvider) ChangesSince(ctx context.Context, q store.Queryer, seq int64, limit int) (ports.ChangePage, error) {
	changes, err := delivery.ChangesSince(ctx, q, seq, limit)
	return changePage(changes), err
}

type changePage []delivery.Change

func (p changePage) Len() int { return len(p) }

func (p changePage) Through(cursor ports.ChangeCursor, limit int, checked time.Time) ports.ChangeCursor {
	moved := (delivery.ChangeCursor{Seq: cursor.Seq, At: cursor.At, ReadAt: cursor.ReadAt}).Through(p, limit, checked)
	return ports.ChangeCursor{Seq: moved.Seq, At: moved.At, ReadAt: moved.ReadAt}
}

func (p changePage) All() iter.Seq[ports.Change] {
	return func(yield func(ports.Change) bool) {
		for _, change := range p {
			kind := ports.OtherChange
			switch change.Kind {
			case delivery.ChangeKindPullRequest:
				kind = ports.PullRequestChange
			case delivery.ChangeKindRun:
				kind = ports.RunChange
			case delivery.ChangeKindRunJob:
				kind = ports.RunJobChange
			case delivery.ChangeKindSettings:
				kind = ports.SettingsChange
			case delivery.ChangeKindIssueFacts:
				kind = ports.IssueFactsChange
			case delivery.ChangeKindIssueFilings:
				kind = ports.IssueFilingsChange
			}
			if !yield(ports.Change{Kind: kind, Repo: change.Repo, Ref: change.Ref, TOld: change.TOld, TNew: change.TNew}) {
				return
			}
		}
	}
}
