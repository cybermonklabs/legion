package lists

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const preferIndexReads = `set_config('random_page_cost', '1.1', true)`

type issueListRead struct {
	snapshot *store.ReadSnapshot
	tx       pgx.Tx
}

func (s *Server) beginIssueListRead(ctx context.Context, queue func(ctx context.Context, batch *pgx.Batch)) (context.Context, *issueListRead, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	batch := &pgx.Batch{}
	queue(ctx, batch)
	snapshotViewer, err := core.QueueSnapshotViewer(ctx, batch)
	if err != nil {
		return ctx, nil, err
	}
	snapshot, err := s.StoreOf(ctx).Pool.ReadSnapshot(ctx, batch)
	if err != nil {
		return ctx, nil, err
	}
	snapshot.HoldUntilRelease()
	read := &issueListRead{snapshot: snapshot, tx: snapshot.Tx()}
	seen, changed, err := snapshotViewer()
	if err == nil && changed {
		batch = &pgx.Batch{}
		queue(seen, batch)
		err = read.send(seen, batch, false)
	}
	if err != nil {
		read.release(ctx)
		return ctx, nil, err
	}
	return seen, read, nil
}

func (read *issueListRead) send(ctx context.Context, batch *pgx.Batch, last bool) error {
	if last {
		return read.snapshot.Commit(ctx, batch)
	}
	return read.tx.SendBatch(ctx, batch).Close()
}

func (read *issueListRead) release(ctx context.Context) {
	read.snapshot.Release(ctx)
}

// ReadIssuePageByKeys reads the issues of one page. Its context carries the viewer that the page's own snapshot holds, for
// whom listing names the statement of the keys, and by whom the caller shapes the answer. The keys' own plan follows the
// filters that are set. What is read of the keys keeps one plan, as planning it for each page costs about as much as reading it.
func (s *Server) ReadIssuePageByKeys(ctx context.Context, listing func(ctx context.Context) (query string, arguments []any), moved bool, beside func(batch *pgx.Batch, keys []string) []string) (context.Context, []displaymodel.IssueSummary, error) {
	var keys []string
	ctx, read, err := s.beginIssueListRead(ctx, func(ctx context.Context, batch *pgx.Batch) {
		store.QueueExec(batch, "set the limits of an issue page's transaction", PlainReadSettings+", "+preferIndexReads)
		query, arguments := listing(ctx)
		queueIssueKeys(batch, &keys, query, arguments...)
	})
	if err != nil {
		return ctx, nil, err
	}
	defer read.release(ctx)
	batch, issues := &pgx.Batch{}, []displaymodel.IssueSummary{}
	if keys = beside(batch, keys); len(keys) > 0 {
		store.QueueLocalSetting(batch, "plan_cache_mode", "force_generic_plan")
		queueIssuesByKey(ctx, batch, keys, moved, &issues)
	}
	if err := read.send(ctx, batch, true); err != nil {
		return ctx, nil, err
	}
	return ctx, issues, nil
}

func (s *Server) ReadIssuePage(ctx context.Context, listing func(ctx context.Context) (ListingText, []any), page *IssuePage, moved bool) (_ context.Context, issues []displaymodel.IssueSummary, total int, err error) {
	var read ListingText
	var arguments []any
	ctx, issues, err = s.ReadIssuePageByKeys(ctx, func(ctx context.Context) (string, []any) {
		read, arguments = listing(ctx)
		return read.page, append(slices.Clone(arguments), page.limit, page.offset)
	}, moved, func(batch *pgx.Batch, keys []string) []string {
		if len(keys) < page.limit && (len(keys) > 0 || page.offset == 0) {
			total = page.offset + len(keys)
		} else {
			batch.Queue(read.count, arguments...).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
		}
		return keys
	})
	return ctx, issues, total, err
}
