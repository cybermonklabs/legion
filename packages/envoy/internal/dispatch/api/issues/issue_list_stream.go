package issues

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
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
	priorityStreamFirstBlocks          = 3
	issueStreamParts                   = 3
	issueStreamPartMinimum             = 250
	DefaultIssueStreamStatementTimeout = 30 * time.Second
	issueStreamWorkMem                 = "16MB"
	// DefaultIssueStreamBound is the bound of one streamed listing (Deps.IssueStreamBound): twice
	// the longest unpaged listing of the 7 days before 2026-12-03 (60,158 ms), rounded up to a whole
	// 10 s, so it cuts no read that succeeds today.
	DefaultIssueStreamBound = 130 * time.Second
	issueStreamCursor       = "issue_list_stream"
)

const issueStreamPlanSettings = `set_config('cursor_tuple_fraction', '1', true), set_config('work_mem', '` + issueStreamWorkMem + `', true), set_config('plan_cache_mode', 'force_custom_plan', true), ` + preferIndexReads

type issueStreamPart struct {
	text     entryJSON
	deflated bytes.Buffer
}

type IssueStream struct {
	S              *core.Server `json:"-" dispatch:"private"`
	w              http.ResponseWriter
	r              *http.Request
	line           accesslog.Stream
	listing        string
	arguments      []any
	Reader         *IssueBlock `json:"-" dispatch:"private"`
	keys           []string
	ended          bool
	keyed          issueRun
	read           int
	roster         core.RouteRoster
	now, deadline  time.Time
	firstBlocks    int
	issues         []displaymodel.IssueSummary
	gzipped        bool
	parts          []issueStreamPart
	member         *wirekit.GzipMember
	origins        *core.StreamOrigins
	began, flushed bool
	written        int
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

func (s *Server) streamIssues(w http.ResponseWriter, r *http.Request, deadline time.Time, listing string, arguments []any, moved bool, roster *core.RouteRoster, firstBlocks int) {
	line := accesslog.StartStream(r.Context())
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()

	if roster == nil {
		current, err := s.ReadRouteRoster(ctx)
		current = core.RouteRosterOrUnknown(ctx, current, err)
		roster = &current
	}
	stream := &IssueStream{
		S: s.Server, w: w, r: r, line: line, listing: listing, arguments: arguments, Reader: newIssueBlock(moved), roster: *roster, now: s.Clock().Now(), deadline: deadline, firstBlocks: firstBlocks,
		gzipped: wirekit.AcceptsEncoding(r.Header.Get("Accept-Encoding"), wirekit.CompressedEncoding), origins: s.StreamOriginsFor(ctx, w),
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
	first := max(cmp.Or(stream.S.IssueStreamBlockSize, defaultIssueStreamBlockSize), stream.firstBlocks*cmp.Or(stream.S.IssueStreamBlockCap, defaultIssueStreamBlockCap))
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

	shapingRequest := stream.r.WithContext(ctx)
	for blocks := 1; ; blocks++ {
		var issues []displaymodel.IssueSummary
		var last bool
		err := stream.S.Hooks.RunBeforeIssueStreamFetch(ctx, blocks, read.tx)
		if err == nil {
			issues, last, err = stream.next(ctx, read)
			stream.line.Fetched()
		}
		if err != nil {
			return accesslog.StreamEndDatabase, err
		}
		if len(issues) > 0 {
			stream.line.RowsAfterFirstByte()
		}
		projectIssueSummaries(ctx, issues)
		(&Server{Server: stream.S}).ShapeComponentsReasons(shapingRequest, issues)
		if err := ctx.Err(); err != nil {
			return accesslog.StreamEndTimeout, err
		}
		if err := stream.hideOrigins(ctx, read.tx, issues); err != nil {
			return accesslog.StreamEndWrite, err
		}
		if last {
			release()
		}
		if err := stream.encode(issues, last); err != nil {
			return accesslog.StreamEndWrite, err
		}
		if err := stream.write(ctx, last); err != nil {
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
	to := min(stream.read+cmp.Or(stream.S.IssueStreamBlockCap, defaultIssueStreamBlockCap), len(stream.keyed.keys))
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
	stream.keyed, stream.read, stream.keys = newIssueRun(ctx, stream.keys[:size:size]), 0, stream.keys[size:]
	return nil
}

func (stream *IssueStream) encode(issues []displaymodel.IssueSummary, last bool) error {
	if stream.parts == nil {
		stream.parts = make([]issueStreamPart, min(max(len(issues)/issueStreamPartMinimum, 1), issueStreamParts))
		if stream.gzipped && len(stream.parts) > 1 {
			stream.member = &wirekit.GzipMember{}
		}
	}
	count := len(stream.parts)
	duty.Each(count, func(place int) {
		part := &stream.parts[place]
		closes := last && place == count-1
		part.encode(issues[place*len(issues)/count:(place+1)*len(issues)/count], !stream.began && place == 0, closes)
		if stream.member != nil && part.text.err == nil {
			part.deflate(closes)
		}
	})
	for place := range stream.parts {
		if err := stream.parts[place].text.err; err != nil {
			return err
		}
	}
	return nil
}

func (part *issueStreamPart) encode(issues []displaymodel.IssueSummary, opens, closes bool) {
	out := &part.text
	out.out = out.out[:0]
	if opens {
		out.out = append(out.out, '[')
	}
	for index := range issues {
		if index > 0 || !opens {
			out.out = append(out.out, ',')
		}
		writeIssueSummaryJSON(out, &issues[index])
		if out.err != nil {
			out.err = fmt.Errorf("encode the issue %s of a streamed listing: %w", issues[index].Key, out.err)
			return
		}
	}
	if closes {
		out.out = append(out.out, "]\n"...)
	}
}

func (part *issueStreamPart) deflate(closes bool) {
	part.deflated.Reset()
	writer := wirekit.AcquireDeflater(&part.deflated)
	defer wirekit.ReleaseDeflater(writer)
	_, _ = writer.Write(part.text.out)
	if closes {
		_ = writer.Close()
		return
	}
	_ = writer.Flush()
}

func (stream *IssueStream) hideOrigins(ctx context.Context, tx pgx.Tx, issues []displaymodel.IssueSummary) error {
	if stream.origins == nil {
		return nil
	}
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
	if err := stream.origins.Hide(ctx, tx, trees, actors...); err != nil {
		return fmt.Errorf("hide the origins of agents in a streamed listing: %w", err)
	}
	return nil
}

func (stream *IssueStream) write(ctx context.Context, last bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !stream.began {
		if stream.member != nil {
			stream.w.Header().Set("Content-Encoding", wirekit.CompressedEncoding)
		}
		BeginListingStream(stream.w, stream.line, stream.deadline)
		stream.began = true
	}
	for place := range stream.parts {
		if err := stream.writePart(&stream.parts[place], last && place == len(stream.parts)-1); err != nil {
			return err
		}
	}
	if !last && (stream.flushed || stream.written >= core.CompressibleMinimum) {
		stream.flushed = true
		if err := http.NewResponseController(stream.w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
	}
	return nil
}

func (stream *IssueStream) writePart(part *issueStreamPart, closes bool) error {
	stream.written += len(part.text.out)
	if stream.member != nil {
		return stream.member.WritePart(stream.w, part.text.out, part.deflated.Bytes(), closes)
	}
	_, err := stream.w.Write(part.text.out)
	return err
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
