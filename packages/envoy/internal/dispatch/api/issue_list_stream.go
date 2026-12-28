package api

import (
	"cmp"
	"context"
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
	defaultIssueStreamBlockSize        = 50
	defaultIssueStreamBlockCap         = 4000
	defaultIssueStreamRun              = 40000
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
	reader                 *issueBlock
	keyed                  issueRun
	read                   int
	fetch                  int
	ended                  bool
	roster                 routeRoster
	now                    time.Time
	issues                 []displaymodel.IssueSummary
	encoder                entryJSON
	began, opened, flushed bool
	written                int
}

func (s *server) streamIssues(w http.ResponseWriter, r *http.Request, listing string, arguments []any, moved bool, roster *routeRoster) {
	line := accesslog.StartStream(r.Context())
	bound := cmp.Or(s.deps.IssueStreamBound, DefaultIssueStreamBound)
	deadline := time.Now().Add(bound)
	if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Warn("dispatch: a streamed issue listing could not set its connection's write deadline", "error", err)
	}
	line.Deadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	if roster == nil {
		current := s.routeRosterOrUnknown(ctx)
		roster = &current
	}
	stream := &issueStream{
		s: s, w: w, r: r, line: line, listing: listing, arguments: arguments, reader: newIssueBlock(moved), roster: *roster, now: s.clock().Now(),
	}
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
	batch := &pgx.Batch{}
	store.QueueExec(batch, "set the limits of a streamed issue listing's transaction",
		"select set_config('cursor_tuple_fraction', '1', true), set_config('statement_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $2, true), set_config('work_mem', '"+issueStreamWorkMem+"', true), set_config('plan_cache_mode', 'force_custom_plan', true)",
		fmt.Sprintf("%dms", wholeMilliseconds(statementBound)), fmt.Sprintf("%dms", wholeMilliseconds(bound)))
	store.QueueExec(batch, "declare the cursor of a streamed issue listing",
		"declare "+issueStreamCursor+" no scroll cursor for "+stream.listing, stream.arguments...)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return accesslog.StreamEndDatabase, err
	}

	stream.fetch = cmp.Or(stream.s.issueStreamBlockSize, defaultIssueStreamBlockSize)
	shapingRequest := stream.r.WithContext(ctx)
	for blocks := 1; ; blocks++ {
		if hook := stream.s.issueStreamBeforeFetch; hook != nil {
			if err := hook(ctx, blocks, tx); err != nil {
				return accesslog.StreamEndDatabase, err
			}
		}
		issues, last, err := stream.next(ctx, tx)
		stream.line.Fetched()
		if err != nil {
			return accesslog.StreamEndDatabase, err
		}
		if len(issues) > 0 {
			stream.line.RowsAfterFirstByte()
		}
		if err := projectIssueSummaries(ctx, tx, issues); err != nil {
			return accesslog.StreamEndDatabase, err
		}
		stream.s.shapeComponentsReasons(shapingRequest, issues)
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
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

func (stream *issueStream) next(ctx context.Context, tx pgx.Tx) (issues []displaymodel.IssueSummary, last bool, err error) {
	if stream.read == len(stream.keyed.keys) {
		if err := stream.nextRun(ctx, tx); err != nil {
			return nil, false, err
		}
	}
	keys := len(stream.keyed.keys)
	if keys == 0 {
		return nil, true, nil
	}
	to := min(stream.read+cmp.Or(stream.s.issueStreamBlockCap, defaultIssueStreamBlockCap), keys)
	if stream.issues, err = stream.reader.read(ctx, tx, &stream.keyed, stream.read, to, stream.issues); err != nil {
		return nil, false, err
	}
	stream.read = to
	for index := range stream.issues {
		stream.roster.judge(&stream.issues[index], stream.now)
	}
	return stream.issues, stream.ended && to == keys, nil
}

func (stream *issueStream) nextRun(ctx context.Context, tx pgx.Tx) error {
	clear(stream.issues[:cap(stream.issues)])
	stream.keyed, stream.read = issueRun{}, 0
	keys, err := readIssueKeys(ctx, tx, fmt.Sprintf("fetch forward %d from %s", stream.fetch, issueStreamCursor), pgx.QueryExecModeDescribeExec)
	if err != nil {
		return err
	}
	stream.ended = len(keys) < stream.fetch
	stream.fetch = cmp.Or(stream.s.issueStreamRun, defaultIssueStreamRun)
	if len(keys) > 0 {
		stream.keyed, err = readIssueRun(ctx, tx, keys)
	}
	return err
}

func (stream *issueStream) write(ctx context.Context, issues []displaymodel.IssueSummary, last bool) error {
	out := &stream.encoder
	out.out = out.out[:0]
	for index := range issues {
		if stream.opened {
			out.out = append(out.out, ',')
		} else {
			out.out = append(out.out, '[')
			stream.opened = true
		}
		writeIssueSummaryJSON(out, &issues[index])
		if out.err != nil {
			return fmt.Errorf("encode the issue %s of a streamed listing: %w", issues[index].Key, out.err)
		}
	}
	switch {
	case !last:
	case stream.opened:
		out.out = append(out.out, "]\n"...)
	default:
		out.out = append(out.out, "[]\n"...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !stream.began {
		stream.w.Header().Set("Content-Type", "application/json")
		stream.w.WriteHeader(http.StatusOK)
		stream.began = true
	}
	written, err := stream.w.Write(out.out)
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
