package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	defaultIssueStreamBlockSize        = 500
	defaultIssueStreamBlockCap         = 1000
	defaultIssueStreamStatementTimeout = 30 * time.Second
	issueStreamWorkMem                 = "16MB"
	// DefaultIssueStreamBound is the bound of one streamed listing (Deps.IssueStreamBound): twice
	// the longest unpaged listing of the 7 days before 2026-12-03 (60,158 ms), rounded up to a whole
	// 10 s, so it cuts no read that succeeds today.
	DefaultIssueStreamBound  = 130 * time.Second
	issueStreamCursor        = "issue_list_stream"
	issueStreamRollbackBound = 5 * time.Second
)

type issueStream struct {
	s                      *server
	w                      http.ResponseWriter
	r                      *http.Request
	line                   accesslog.Stream
	listing                string
	arguments              []any
	routeStatus            string
	roster                 routeRoster
	now                    time.Time
	issues                 []displaymodel.IssueSummary
	row                    issueSummaryRow
	targets                []any
	actors                 actorDecodeCache
	block                  bytes.Buffer
	encoder                *json.Encoder
	began, opened, flushed bool
	written                int
}

func (s *server) streamIssues(w http.ResponseWriter, r *http.Request, listing string, arguments []any, routeStatus string) {
	line := accesslog.StartStream(r.Context())
	bound := cmp.Or(s.deps.IssueStreamBound, DefaultIssueStreamBound)
	deadline := time.Now().Add(bound)
	if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Warn("dispatch: a streamed issue listing could not set its connection's write deadline", "error", err)
	}
	line.Deadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	stream := &issueStream{
		s: s, w: w, r: r, line: line, listing: listing, arguments: arguments, routeStatus: routeStatus,
		roster: s.routeRosterOrUnknown(ctx),
		now:    s.clock().Now(),
	}
	stream.targets = stream.row.targets()
	stream.actors = make(actorDecodeCache)
	stream.encoder = json.NewEncoder(&stream.block)
	if cause, err := stream.run(ctx, bound); err != nil {
		stream.fail(ctx, cause, err)
	}
}

func (stream *issueStream) run(ctx context.Context, bound time.Duration) (string, error) {
	pool := stream.s.deps.Store.Pool
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return accesslog.StreamEndDatabase, fmt.Errorf("begin the transaction of a streamed issue listing: %w", err)
	}
	stream.line.Hold()
	open, released := true, false
	release := func() {
		if !released {
			released = true
			stream.line.Release()
		}
	}
	defer func() {
		if open {
			rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), issueStreamRollbackBound)
			defer cancel()
			_ = tx.Rollback(rollback)
		}
		release()
	}()

	statementBound := cmp.Or(stream.s.issueStreamStatementTimeout, defaultIssueStreamStatementTimeout)
	paged := ""
	for _, shapes := range []listingShapes{listingTextsV1.walk, listingTextsV1.stored, listingTextsV1.resolved} {
		switch stream.listing {
		case shapes.unpaged:
			paged = shapes.paged
		case shapes.pinned:
			paged = shapes.pinnedPaged
		}
	}
	batch := &pgx.Batch{}
	store.QueueExec(batch, "set the limits of a streamed issue listing's transaction",
		"select set_config('cursor_tuple_fraction', '1', true), set_config('statement_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $2, true), set_config('work_mem', '"+issueStreamWorkMem+"', true)",
		fmt.Sprintf("%dms", wholeMilliseconds(statementBound)), fmt.Sprintf("%dms", wholeMilliseconds(bound)))
	if paged == "" {
		store.QueueExec(batch, "declare the cursor of a streamed issue listing",
			"declare "+issueStreamCursor+" no scroll cursor for "+stream.listing, stream.arguments...)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return accesslog.StreamEndDatabase, err
	}

	block := cmp.Or(stream.s.issueStreamBlockSize, defaultIssueStreamBlockSize)
	largest := cmp.Or(stream.s.issueStreamBlockCap, defaultIssueStreamBlockCap)
	if paged != "" {
		block, largest = 250, 250
	}
	fetch := issueStreamFetch(block)
	stream.issues = make([]displaymodel.IssueSummary, 0, block)
	shapingRequest := stream.r.WithContext(ctx)
	for fetches := 1; ; fetches++ {
		if hook := stream.s.issueStreamBeforeFetch; hook != nil {
			if err := hook(ctx, fetches, tx); err != nil {
				return accesslog.StreamEndDatabase, err
			}
		}
		var issues []displaymodel.IssueSummary
		var fetched int
		var err error
		if paged != "" {
			issues, fetched, err = stream.fetchPage(ctx, tx, paged, block, (fetches-1)*block)
		} else {
			issues, fetched, err = stream.fetch(ctx, tx, fetch)
		}
		stream.line.Fetched()
		if err != nil {
			return accesslog.StreamEndDatabase, err
		}
		if fetched > 0 {
			stream.line.RowsAfterFirstByte()
		}
		if err := projectIssueSummaries(ctx, tx, issues); err != nil {
			return accesslog.StreamEndDatabase, err
		}
		stream.s.shapeComponentsReasons(shapingRequest, issues)
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
		}
		last := fetched < block
		if next := min(2*block, largest); next > block {
			block, fetch = next, issueStreamFetch(next)
		}
		if last {
			open = false
			if err := tx.Commit(ctx); err != nil {
				return accesslog.StreamEndDatabase, fmt.Errorf("end the transaction of a streamed issue listing: %w", err)
			}
			release()
		}
		if err := stream.write(ctx, issues, last); err != nil {
			return accesslog.StreamEndWrite, err
		}
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
		}
		if last {
			return "", nil
		}
	}
}

func issueStreamFetch(rows int) string {
	return fmt.Sprintf("fetch forward %d from %s", rows, issueStreamCursor)
}

func (stream *issueStream) fetch(ctx context.Context, tx pgx.Tx, fetch string) ([]displaymodel.IssueSummary, int, error) {
	rows, err := tx.Query(ctx, fetch, pgx.QueryExecModeDescribeExec)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	stream.issues = stream.issues[:0]
	clear(stream.actors)
	fetched := 0
	for rows.Next() {
		stream.row = issueSummaryRow{}
		if err := rows.Scan(stream.targets...); err != nil {
			return nil, 0, err
		}
		fetched++
		issue, err := stream.row.resolveWith(stream.actors)
		if err != nil {
			return nil, 0, err
		}
		stream.roster.judge(&issue, stream.now)
		if stream.routeStatus != "" && (issue.RouteStatus == nil || *issue.RouteStatus != stream.routeStatus) {
			continue
		}
		stream.issues = append(stream.issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return stream.issues, fetched, nil
}

func (stream *issueStream) write(ctx context.Context, issues []displaymodel.IssueSummary, last bool) error {
	stream.block.Reset()
	for index := range issues {
		if stream.opened {
			stream.block.WriteByte(',')
		} else {
			stream.block.WriteByte('[')
			stream.opened = true
		}
		if err := stream.encoder.Encode(issues[index]); err != nil {
			return fmt.Errorf("encode the issue %s of a streamed listing: %w", issues[index].Key, err)
		}
		stream.block.Truncate(stream.block.Len() - 1)
	}
	switch {
	case !last:
	case stream.opened:
		stream.block.WriteString("]\n")
	default:
		stream.block.WriteString("[]\n")
	}
	if stream.block.Len() == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !stream.began {
		stream.w.Header().Set("Content-Type", "application/json")
		stream.w.WriteHeader(http.StatusOK)
		stream.began = true
	}
	written, err := stream.w.Write(stream.block.Bytes())
	stream.written += written
	if err != nil {
		return err
	}
	if !last && (stream.flushed || stream.written >= compressibleMinimum) {
		stream.flushed = true
		if err := http.NewResponseController(stream.w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	return nil
}

func (stream *issueStream) fail(ctx context.Context, cause string, err error) {
	if !stream.began {
		stream.s.writeHandlerError(stream.w, stream.r, err)
		return
	}
	if stream.r.Context().Err() != nil && accesslog.MarkClosedByClient(stream.w) {
		panic(http.ErrAbortHandler)
	}
	if ctx.Err() != nil && stream.r.Context().Err() == nil {
		cause = accesslog.StreamEndTimeout
	}
	slog.Warn("dispatch: a streamed issue listing ended before its last byte", "cause", cause, "error", err)
	stream.line.End(cause)
	panic(http.ErrAbortHandler)
}

func wholeMilliseconds(d time.Duration) int64 {
	return max(int64((d+time.Millisecond-1)/time.Millisecond), 1)
}

func (stream *issueStream) fetchPage(ctx context.Context, tx pgx.Tx, paged string, limit, offset int) ([]displaymodel.IssueSummary, int, error) {
	arguments := append(append(make([]any, 0, len(stream.arguments)+2), stream.arguments...), limit, offset)
	rows, err := tx.Query(ctx, paged, arguments...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	stream.issues = stream.issues[:0]
	clear(stream.actors)
	var total int
	var inPage bool
	targets := stream.row.targets(&total, &inPage)
	fetched := 0
	for rows.Next() {
		stream.row = issueSummaryRow{}
		if err := rows.Scan(targets...); err != nil {
			return nil, 0, err
		}
		if !inPage {
			continue
		}
		fetched++
		issue, err := stream.row.resolveWith(stream.actors)
		if err != nil {
			return nil, 0, err
		}
		stream.roster.judge(&issue, stream.now)
		if stream.routeStatus != "" && (issue.RouteStatus == nil || *issue.RouteStatus != stream.routeStatus) {
			continue
		}
		stream.issues = append(stream.issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return stream.issues, fetched, nil
}
