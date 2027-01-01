package issues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	defaultIssueStreamBlockSize        = 50
	defaultIssueStreamBlockCap         = 4000
	defaultIssueStreamRun              = 40000
	DefaultIssueStreamStatementTimeout = 30 * time.Second
	issueStreamWorkMem                 = "16MB"
	// DefaultIssueStreamBound is the bound of one streamed listing (Deps.IssueStreamBound): twice
	// the longest unpaged listing of the 7 days before 2026-12-03 (60,158 ms), rounded up to a whole
	// 10 s, so it cuts no read that succeeds today.
	DefaultIssueStreamBound = 130 * time.Second
	issueStreamCursor       = "issue_list_stream"
)

const issueStreamPlanSettings = `set_config('cursor_tuple_fraction', '1', true), set_config('work_mem', '` + issueStreamWorkMem + `', true), set_config('plan_cache_mode', 'force_custom_plan', true), ` + preferIndexReads

var measuredIssueStreamBlockCap = func() int {
	issues, _ := strconv.Atoi(os.Getenv("DISPATCH_MEASURE_ISSUE_STREAM_BLOCK"))
	return max(issues, 0)
}()

func (stream *IssueStream) blockCap() int {
	return cmp.Or(stream.S.IssueStreamBlockCap, measuredIssueStreamBlockCap, defaultIssueStreamBlockCap)
}

type issueStreamBlock struct {
	issues        []displaymodel.IssueSummary
	fetched, last bool
	err           error
	panicked      any
}

type IssueStream struct {
	S                      *core.Server `json:"-" dispatch:"private"`
	w                      http.ResponseWriter
	r                      *http.Request
	line                   accesslog.Stream
	listing                string
	arguments              []any
	Reader                 *IssueBlock `json:"-" dispatch:"private"`
	keys                   []string
	ended                  bool
	keyed                  issueRun
	read                   int
	roster                 core.RouteRoster
	now, deadline          time.Time
	issues                 []displaymodel.IssueSummary
	encoder                entryJSON
	origins                *core.StreamOrigins
	began, opened, flushed bool
	written                int
}

func (s *Server) IssueStreamBound() time.Duration {
	return cmp.Or(s.Deps.IssueStreamBound, DefaultIssueStreamBound)
}

func BeginListingStream(w http.ResponseWriter, line accesslog.Stream, deadline time.Time) {
	httpanswer.DeclareUntil(w, deadline)
	line.Deadline(deadline)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) streamIssues(w http.ResponseWriter, r *http.Request, deadline time.Time, listing string, arguments []any, moved bool, roster *core.RouteRoster) {
	line := accesslog.StartStream(r.Context())
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	if roster == nil {
		current, err := s.ReadRouteRoster(ctx)
		current = core.RouteRosterOrUnknown(ctx, current, err)
		roster = &current
	}
	stream := &IssueStream{
		S: s.Server, w: w, r: r, line: line, listing: listing, arguments: arguments, Reader: newIssueBlock(moved), roster: *roster, now: s.Clock().Now(), deadline: deadline,
		origins: s.StreamOriginsFor(ctx, w),
	}
	if cause, err := stream.run(ctx, s.IssueStreamBound()); err != nil {
		stream.fail(ctx, cause, err)
	}
}

func (stream *IssueStream) run(ctx context.Context, bound time.Duration) (string, error) {
	ctx, read, err := (&Server{Server: stream.S}).takeIssueListRead(ctx)
	if err != nil {
		return accesslog.StreamEndDatabase, fmt.Errorf("take the connection of a streamed issue listing: %w", err)
	}
	stream.line.Hold()
	release := sync.OnceFunc(func() {
		read.release(ctx)
		stream.line.Release()
	})
	defer release()

	statementBound := cmp.Or(stream.S.IssueStreamStatementTimeout, DefaultIssueStreamStatementTimeout)
	first := max(cmp.Or(stream.S.IssueStreamBlockSize, defaultIssueStreamBlockSize), stream.blockCap())
	if err := read.begin(ctx, func(batch *pgx.Batch) {
		store.QueueExec(batch, "set the limits of a streamed issue listing's transaction",
			"select set_config('statement_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $2, true), "+issueStreamPlanSettings,
			fmt.Sprintf("%dms", WholeMilliseconds(statementBound)), fmt.Sprintf("%dms", WholeMilliseconds(bound)))
		store.QueueExec(batch, "declare the cursor of a streamed issue listing",
			"declare "+issueStreamCursor+" no scroll cursor for "+stream.listing, stream.arguments...)
		queueIssueKeys(batch, &stream.keys, issueStreamFetch(first))
	}); err != nil {
		return accesslog.StreamEndDatabase, err
	}
	stream.ended = len(stream.keys) < first

	reading, endRead := context.WithCancel(ctx)
	shapingRequest := stream.r.WithContext(reading)
	var reads duty.Work
	defer reads.Wait()
	defer endRead()
	var ahead issueStreamBlock
	readAhead := func(number int) {
		ahead = issueStreamBlock{}
		reads.Go(func() {
			defer func() { ahead.panicked = recover() }()
			stream.readBlock(reading, shapingRequest, read, number, &ahead)
		})
	}
	readAhead(1)
	for blocks := 1; ; blocks++ {
		reads.Wait()
		block := ahead
		if block.panicked != nil {
			panic(block.panicked)
		}
		if block.fetched {
			stream.line.Fetched()
		}
		if block.err != nil {
			return accesslog.StreamEndDatabase, block.err
		}
		if len(block.issues) > 0 {
			stream.line.RowsAfterFirstByte()
		}
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
		}
		if block.last && stream.origins == nil {
			release()
		}
		if err := stream.encode(ctx, read.tx, block.issues, block.last); err != nil {
			return accesslog.StreamEndWrite, err
		}
		if block.last {
			release()
		} else {
			readAhead(blocks + 1)
		}
		if err := stream.write(ctx, block.last); err != nil {
			return accesslog.StreamEndWrite, err
		}
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
		}
		if block.last {
			return "", nil
		}
	}
}

func (stream *IssueStream) readBlock(ctx context.Context, shapingRequest *http.Request, read *issueListRead, number int, block *issueStreamBlock) {
	if block.err = stream.S.Hooks.RunBeforeIssueStreamFetch(ctx, number, read.tx); block.err != nil {
		return
	}
	block.fetched = true
	if block.issues, block.last, block.err = stream.next(ctx, read); block.err != nil {
		return
	}
	projectIssueSummaries(ctx, block.issues)
	(&Server{Server: stream.S}).ShapeComponentsReasons(shapingRequest, block.issues)
}

func issueStreamFetch(keys int) string {
	return fmt.Sprintf("fetch forward %d from %s", keys, issueStreamCursor)
}

func (stream *IssueStream) next(ctx context.Context, read *issueListRead) (issues []displaymodel.IssueSummary, last bool, err error) {
	batch := &pgx.Batch{}
	if stream.read == len(stream.keyed.keys) {
		if err := stream.nextRun(ctx, read.tx); err != nil {
			return nil, false, err
		}
		if len(stream.keyed.keys) == 0 {
			return nil, true, read.send(ctx, batch, true)
		}
		stream.keyed.queue(batch)
	}
	to := min(stream.read+stream.blockCap(), len(stream.keyed.keys))
	last = stream.ended && len(stream.keys) == 0 && to == len(stream.keyed.keys)
	stream.Reader.queue(batch, &stream.keyed, stream.read, to, &stream.issues)
	if err := read.send(ctx, batch, last && stream.origins == nil); err != nil {
		return nil, false, err
	}
	stream.read = to
	for index := range stream.issues {
		stream.roster.Judge(&stream.issues[index], stream.now)
	}
	return stream.issues, last, nil
}

func (stream *IssueStream) nextRun(ctx context.Context, tx pgx.Tx) error {
	size := cmp.Or(stream.S.IssueStreamRun, defaultIssueStreamRun)
	if stream.keyed.keys == nil && !stream.ended {
		size = cmp.Or(stream.S.IssueStreamBlockSize, defaultIssueStreamBlockSize)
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
	stream.keyed, stream.read, stream.keys = newIssueRun(stream.keys[:size:size]), 0, stream.keys[size:]
	return nil
}

func (stream *IssueStream) encode(ctx context.Context, tx pgx.Tx, issues []displaymodel.IssueSummary, last bool) error {
	if stream.origins != nil {
		if err := stream.hideOrigins(ctx, tx, issues); err != nil {
			return fmt.Errorf("hide the origins of agents in a streamed listing: %w", err)
		}
	}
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
	return nil
}

func (stream *IssueStream) hideOrigins(ctx context.Context, tx pgx.Tx, issues []displaymodel.IssueSummary) error {
	var trees []*[]byte
	actors := make([]*model.Actor, 0, 3*len(issues))
	for index := range issues {
		issue := &issues[index]
		if len(issue.ComponentsReasonTree) > 0 {
			trees = append(trees, (*[]byte)(&issue.ComponentsReasonTree))
		}
		actors = append(actors, issue.MovedBy, issue.CreatedBy)
		if issue.Claim != nil {
			actors = append(actors, &issue.Claim.Actor)
		}
	}
	return stream.origins.Hide(ctx, tx, trees, actors...)
}

func (stream *IssueStream) write(ctx context.Context, last bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !stream.began {
		BeginListingStream(stream.w, stream.line, stream.deadline)
		stream.began = true
	}
	written, err := stream.w.Write(stream.encoder.out)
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

func (stream *IssueStream) fail(ctx context.Context, cause string, err error) {
	if !stream.began {
		stream.S.WriteHandlerError(stream.w, stream.r, err)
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

func WholeMilliseconds(d time.Duration) int64 {
	return max(int64((d+time.Millisecond-1)/time.Millisecond), 1)
}
