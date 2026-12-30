package api

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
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
	DefaultIssueStreamBound = 130 * time.Second
	issueStreamCursor       = "issue_list_stream"
)

const issueStreamPlanSettings = `set_config('cursor_tuple_fraction', '1', true), set_config('work_mem', '` + issueStreamWorkMem + `', true), set_config('plan_cache_mode', 'force_custom_plan', true), ` + preferIndexReads

type issueStream struct {
	s                      *server
	w                      http.ResponseWriter
	r                      *http.Request
	line                   accesslog.Stream
	listing                string
	arguments              []any
	reader                 *issueBlock
	keys                   []string
	ended                  bool
	keyed                  issueRun
	sight                  issueKeySight
	read                   int
	roster                 core.RouteRoster
	now                    time.Time
	issues                 []displaymodel.IssueSummary
	encoder                entryJSON
	began, opened, flushed bool
	written                int
}

func (s *server) issueStreamBound() time.Duration {
	return cmp.Or(s.Deps.IssueStreamBound, DefaultIssueStreamBound)
}

func (s *server) streamIssues(w http.ResponseWriter, r *http.Request, deadline time.Time, listing string, arguments []any, moved bool, roster *core.RouteRoster) {
	line := accesslog.StartStream(r.Context())
	if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Warn("dispatch: a streamed issue listing could not set its connection's write deadline", "error", err)
	}
	line.Deadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	if roster == nil {
		current := s.RouteRosterOrUnknown(ctx)
		roster = &current
	}
	stream := &issueStream{
		s: s, w: w, r: r, line: line, listing: listing, arguments: arguments, reader: newIssueBlock(moved), roster: *roster, now: s.Clock().Now(),
	}
	if cause, err := stream.run(ctx, s.issueStreamBound()); err != nil {
		stream.fail(ctx, cause, err)
	}
}

func (stream *issueStream) run(ctx context.Context, bound time.Duration) (string, error) {
	statementBound := cmp.Or(stream.s.IssueStreamStatementTimeout, defaultIssueStreamStatementTimeout)
	first := max(cmp.Or(stream.s.IssueStreamBlockSize, defaultIssueStreamBlockSize), cmp.Or(stream.s.IssueStreamBlockCap, defaultIssueStreamBlockCap))
	ctx, read, err := stream.s.openIssueListRead(ctx, func(batch *pgx.Batch) {
		store.QueueExec(batch, "set the limits of a streamed issue listing's transaction",
			"select set_config('statement_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $2, true), "+issueStreamPlanSettings,
			fmt.Sprintf("%dms", wholeMilliseconds(statementBound)), fmt.Sprintf("%dms", wholeMilliseconds(bound)))
		store.QueueExec(batch, "declare the cursor of a streamed issue listing",
			"declare "+issueStreamCursor+" no scroll cursor for "+stream.listing, stream.arguments...)
		queueIssueKeys(batch, &stream.keys, issueStreamFetch(first))
	})
	if err != nil {
		return accesslog.StreamEndDatabase, fmt.Errorf("open the snapshot of a streamed issue listing: %w", err)
	}
	stream.line.Hold()
	release := sync.OnceFunc(func() {
		read.Rollback(ctx)
		stream.line.Release()
	})
	defer release()
	stream.ended = len(stream.keys) < first

	withoutAConnection, shaped := poolguard.HoldsConnection(poolguard.ForConcurrentWorker(ctx))
	defer shaped()
	shapingRequest := stream.r.WithContext(withoutAConnection)
	for blocks := 1; ; blocks++ {
		if hook := stream.s.IssueStreamBeforeFetch; hook != nil {
			if err := hook(ctx, blocks, read.Tx()); err != nil {
				return accesslog.StreamEndDatabase, err
			}
		}
		issues, last, err := stream.next(ctx, read)
		stream.line.Fetched()
		if err != nil {
			return accesslog.StreamEndDatabase, err
		}
		if len(issues) > 0 {
			stream.line.RowsAfterFirstByte()
		}
		stream.s.shapeComponentsReasons(shapingRequest, issues)
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
		}
		var q store.Queryer = read.Tx()
		if last {
			release()
			q = stream.s.Deps.Store.Pool
		}
		if err := stream.write(ctx, q, issues, last); err != nil {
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

func issueStreamFetch(keys int) string {
	return fmt.Sprintf("fetch forward %d from %s", keys, issueStreamCursor)
}

func (stream *issueStream) next(ctx context.Context, read *store.ReadSnapshot) (issues []displaymodel.IssueSummary, last bool, err error) {
	batch := &pgx.Batch{}
	if stream.read == len(stream.keyed.keys) {
		if err := stream.nextRun(ctx, read.Tx()); err != nil {
			return nil, false, err
		}
		if len(stream.keyed.keys) == 0 {
			return nil, true, sendIssueListRead(ctx, read, batch, true)
		}
		stream.keyed.queue(batch)
	}
	to := min(stream.read+cmp.Or(stream.s.IssueStreamBlockCap, defaultIssueStreamBlockCap), len(stream.keyed.keys))
	last = stream.ended && len(stream.keys) == 0 && to == len(stream.keyed.keys)
	stream.reader.queue(batch, &stream.keyed, stream.read, to, &stream.issues)
	hides := core.ViewerHidesRows(ctx)
	if err := sendIssueListRead(ctx, read, batch, last && !hides); err != nil {
		return nil, false, err
	}
	if hides {
		if err := stream.sight.hide(ctx, read, stream.issues, last); err != nil {
			return nil, false, err
		}
	}
	stream.read = to
	for index := range stream.issues {
		stream.roster.Judge(&stream.issues[index], stream.now)
	}
	return stream.issues, last, nil
}

func (stream *issueStream) nextRun(ctx context.Context, tx pgx.Tx) error {
	size := cmp.Or(stream.s.IssueStreamRun, defaultIssueStreamRun)
	if stream.keyed.keys == nil && !stream.ended {
		size = cmp.Or(stream.s.IssueStreamBlockSize, defaultIssueStreamBlockSize)
	}
	if wanted := size - len(stream.keys); wanted > 0 && !stream.ended {
		fetched, err := readIssueKeys(ctx, tx, issueStreamFetch(wanted), pgx.QueryExecModeExec)
		if err != nil {
			return err
		}
		stream.ended = len(fetched) < wanted
		stream.keys = append(stream.keys, fetched...)
	}
	size = min(size, len(stream.keys))
	clear(stream.issues[:cap(stream.issues)])
	stream.keyed, stream.read, stream.keys, stream.sight = newIssueRun(stream.keys[:size:size]), 0, stream.keys[size:], issueKeySight{}
	return nil
}

func (stream *issueStream) write(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary, last bool) error {
	out := &stream.encoder
	out.out = out.out[:0]
	hides := core.ViewerHidesRows(ctx)
	var texts [][]byte
	for index := range issues {
		if stream.opened {
			out.out = append(out.out, ',')
		} else {
			out.out = append(out.out, '[')
			stream.opened = true
		}
		start := len(out.out)
		writeIssueSummaryJSON(out, &issues[index])
		if out.err != nil {
			return fmt.Errorf("encode the issue %s of a streamed listing: %w", issues[index].Key, out.err)
		}
		if hides {
			texts = append(texts, out.out[start:])
		}
	}
	if len(texts) > 0 {
		if err := core.HideAgents(ctx, q, texts); err != nil {
			return fmt.Errorf("hide the agents of a streamed listing: %w", err)
		}
		out.out = append(out.out[:1], bytes.Join(texts, []byte(","))...)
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
		core.PassProjectedAnswer(stream.w)
		stream.w.Header().Set("Content-Type", "application/json")
		stream.w.WriteHeader(http.StatusOK)
		stream.began = true
	}
	written, err := stream.w.Write(out.out)
	stream.written += written
	if err != nil {
		return err
	}
	if !last && (stream.flushed || stream.written >= core.CompressibleMinimum) {
		stream.flushed = true
		if err := http.NewResponseController(stream.w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	return nil
}

func (stream *issueStream) fail(ctx context.Context, cause string, err error) {
	if !stream.began {
		stream.s.WriteHandlerError(stream.w, stream.r, err)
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
