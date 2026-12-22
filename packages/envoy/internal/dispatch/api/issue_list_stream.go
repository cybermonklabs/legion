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

// An unpaged GET /api/v1/issues listing of the present streams its body: it answers the same
// bytes WriteJSON writes for the same list, but writes each block of rows as it reads it, so the
// first rows reach the client before the last are read and the server holds one block of the list
// at a time, however long the list is. The buffered read (readIssueListing with WriteJSON) keeps
// the paged forms, a read at a cut, and a route_status filter for a judged state: a cut names
// the members it leaves out by each row's place in the array before it writes the first byte
// (issueSummariesAtTheCut), and the base refuses a judged filter only where some listed issue has
// a route, which a stream cannot know before it writes.
//
// The rows come from one server-side cursor over the request's unpaged statement (an unpaged text
// of listingTextsV1, pinned or not), declared in one `repeatable read, read only` transaction on one
// pooled connection and fetched in blocks until a fetch answers fewer rows than a block holds.
// The statement is the base's own text with the base's arguments, so the database reads the list
// once and one snapshot gives every row its value and its place: pages cut at different moments
// could show an issue twice or lose one while the list moves, and offset pages would read and
// count the whole filtered list again on each page. cursor_tuple_fraction is 1, so the cursor's
// plan is the plan of the whole result, which the base's statement runs, and not the fast-start
// plan PostgreSQL makes for a cursor's first tenth of its rows. A server-side cursor is the answer
// here because a statement streamed in one pass would hold its statement_timeout for as long as a
// slow client reads, and key-set pages need an index in the list's order, which the status case
// of issueListOrder has none of.
//
// The connection is held from the transaction's begin to its end, and the stream takes no second
// one while it holds it (store.ErrNestedAcquire), so it reads the route roster first, as the base
// reads it for a listing that holds a routed issue (routeRosterOrUnknown): a stale roster is
// refreshed through the pool, and a stream that held a connection while it waited for that
// refresh could leave every connection of the pool held by a stream that waits for one. The
// stream applies the roster's reach to each routed row as it writes it, so a listing that holds no
// routed issue reads the stored roster once, which the base skips, and its bytes do not change.
//
// The stream's bound (Deps.IssueStreamBound, DISPATCH_ISSUE_STREAM_BOUND) is the context's
// deadline from the stream's start, the connection's write deadline, which ends a write that a
// client that stopped reading blocks, and the transaction's idle_in_transaction_session_timeout,
// which ends the snapshot in the database if the process does not while it waits on such a write.
// Each fetch also runs under a statement_timeout of its own. The stream records its deadline on
// its request line (accesslog.Stream.Deadline), because net/http cancels the request's context
// when a write fails at that deadline as it does when the client closes: a cancel at or after it
// is the server's timeout, never the client's close.
//
// A stream that fails after its first write cannot answer another status: it records the cause on
// its line (accesslog.Stream.End) and panics with http.ErrAbortHandler, so net/http drops the
// connection, the client reads a body cut before its end, and the line reads aborted=true. That
// covers a fetch's database error, a fetch over its statement_timeout, the bound, a write that
// fails, and a row the listing refuses while it resolves it (issueSummaryRow.resolve): a stored
// parent chain past refs.IssueDepthCap or a claim that does not decode as an actor, which no
// write of this release makes. The base answers 500 for such a row before it writes, and so does
// the stream where the row is in its first block, which it reads before its first write. A cancel
// of the request's context before the deadline is the client's close: the line reads 499 with no
// aborted, and the body is cut all the same, so a client that only half-closed and still reads
// does not take the array as a whole answer, which net/http's terminal chunk would make it. A
// failure before the first write answers as it does at the base
// (writeHandlerError). Each exit rolls back or commits the transaction and gives the connection
// back.

// The stream's limits and names.
const (
	// defaultIssueStreamBlockSize is how many rows each fetch of a streamed listing reads,
	// issueStreamBlockSize in a test.
	defaultIssueStreamBlockSize = 500
	// defaultIssueStreamStatementTimeout is the statement_timeout of each statement of the stream's
	// transaction, which bounds each fetch: the 30 s the database's read limits give a statement.
	defaultIssueStreamStatementTimeout = 30 * time.Second
	// DefaultIssueStreamBound is the bound of one streamed listing (Deps.IssueStreamBound): twice
	// the longest unpaged listing of the 7 days before 2026-12-03 (60,158 ms), rounded up to a whole
	// 10 s, so it cuts no read that succeeds today.
	DefaultIssueStreamBound = 130 * time.Second
	// issueStreamCursor is the name of the stream's cursor, one for every stream, since each
	// declares its own in its own transaction: the statements it sends then repeat byte for byte
	// and the connection's statement cache keeps each.
	issueStreamCursor = "issue_list_stream"
	// issueStreamRollbackBound bounds the rollback of a stream that ended early, which runs on
	// a context of its own because the request's has often ended.
	issueStreamRollbackBound = 5 * time.Second
)

// issueStream is one streamed listing: where it writes, the roster it judges routes by, and what
// it has written so far.
type issueStream struct {
	s           *server
	w           http.ResponseWriter
	r           *http.Request
	line        accesslog.Stream
	listing     string
	arguments   []any
	routeStatus string
	roster      routeRoster
	blockSize   int
	// issues holds one fetch's issues, which fetch resets and refills: each block is written
	// before the next fetch reads its rows.
	issues  []displaymodel.IssueSummary
	row     issueSummaryRow
	targets []any
	actors  actorDecodeCache
	// block holds one fetch's bytes: the stream builds each block of the body in it, then
	// writes it with one Write. encoder writes each issue into block.
	block   bytes.Buffer
	encoder *json.Encoder
	// began is whether the status and the headers are written, and so whether the answer can still
	// be another. opened is whether the body's `[` is in a block, and written how many body
	// bytes have been written to the response writer. flushed is whether the stream has flushed
	// once: the first flush carries at least compressibleMinimum bytes, so the gzip layer, which
	// settles on the bytes it holds at a flush, does not choose identity for the rest.
	began, opened, flushed bool
	written                int
}

// streamIssues answers an unpaged GET /api/v1/issues of the present with the stream the comment
// above describes. listing is the request's unpaged statement and arguments its arguments;
// routeStatus is "" or model.RouteUnknown, the two states a stream judges (a judged state keeps
// the buffered read).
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
		roster:    s.routeRosterOrUnknown(r.Context()),
		blockSize: cmp.Or(s.issueStreamBlockSize, defaultIssueStreamBlockSize),
	}
	stream.issues = make([]displaymodel.IssueSummary, 0, stream.blockSize)
	stream.targets = stream.row.targets()
	stream.actors = make(actorDecodeCache)
	stream.encoder = json.NewEncoder(&stream.block)
	if cause, err := stream.run(ctx, bound); err != nil {
		stream.fail(ctx, cause, err)
	}
}

// run reads the listing and writes it, answering the cause and the error of the failure that
// ended it, or nil.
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

	// The transaction's limits and the cursor's declaration go in one round trip, run in order: a
	// limit the database refuses ends the batch before the cursor is declared. The three limits
	// are one statement (set_config with is_local true is SET LOCAL), so the line's db_calls counts
	// the round trip as two statements, the limits and the cursor.
	statementBound := cmp.Or(stream.s.issueStreamStatementTimeout, defaultIssueStreamStatementTimeout)
	batch := &pgx.Batch{}
	store.QueueExec(batch, "set the limits of a streamed issue listing's transaction",
		"select set_config('cursor_tuple_fraction', '1', true), set_config('statement_timeout', $1, true), set_config('idle_in_transaction_session_timeout', $2, true)",
		fmt.Sprintf("%dms", wholeMilliseconds(statementBound)), fmt.Sprintf("%dms", wholeMilliseconds(bound)))
	store.QueueExec(batch, "declare the cursor of a streamed issue listing",
		"declare "+issueStreamCursor+" no scroll cursor for "+stream.listing, stream.arguments...)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return accesslog.StreamEndDatabase, err
	}

	fetch := fmt.Sprintf("fetch forward %d from %s", stream.blockSize, issueStreamCursor)
	for fetches := 1; ; fetches++ {
		if hook := stream.s.issueStreamBeforeFetch; hook != nil {
			if err := hook(ctx, fetches, tx); err != nil {
				return accesslog.StreamEndDatabase, err
			}
		}
		issues, fetched, err := stream.fetch(ctx, tx, fetch)
		stream.line.Fetched()
		if err != nil {
			return accesslog.StreamEndDatabase, err
		}
		if stream.began && fetched > 0 {
			stream.line.RowsAfterFirstWrite()
		}
		last := fetched < stream.blockSize
		if last {
			// The last block is written to a client that may be slow, which needs no connection:
			// the transaction ends first.
			open = false
			if err := tx.Commit(ctx); err != nil {
				return accesslog.StreamEndDatabase, fmt.Errorf("end the transaction of a streamed issue listing: %w", err)
			}
			release()
		}
		// Each block carries its rows' components reason trees as the buffered answer does. While
		// the transaction holds the connection the reader neither reads nor stores the table
		// (storedTrees, treesStorable), so it takes no second connection.
		stream.s.shapeComponentsReasons(stream.r, issues)
		if err := stream.write(issues, last); err != nil {
			return accesslog.StreamEndWrite, err
		}
		if last {
			return "", nil
		}
	}
}

// fetch reads one block of the cursor and resolves each row, answering the block and how many
// rows the fetch read, of which the block holds those route_status keeps. A row the listing
// refuses while it resolves it ends the block's read: the block is resolved whole before any of
// it is written.
func (stream *issueStream) fetch(ctx context.Context, tx pgx.Tx, fetch string) ([]displaymodel.IssueSummary, int, error) {
	// Described and run each time rather than prepared and cached by its text: the statement's
	// result is the cursor's, which belongs to this transaction.
	rows, err := tx.Query(ctx, fetch, pgx.QueryExecModeDescribeExec)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	stream.issues = stream.issues[:0]
	// Distinct actors across a listing must not make the cache grow with the project.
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
		if issue.Route != nil {
			issue.IssueRouteReach = stream.roster.reach(issue.Route)
		}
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

// write builds the bytes that WriteJSON writes for this block's issues and writes them with one
// Write: `[` before the stream's first issue, a comma before each other, each issue as
// json.Marshal writes it (stream.encoder, whose Encode writes those bytes and a newline, which
// write drops), and, for the last block, `]` and a newline, or `[]` and a newline for a list of
// no issue. Nothing is written, the status and `[` included, before the first issue. A block that
// the fetch filled is flushed once the first flush would carry compressibleMinimum bytes, so the
// client reads it while the stream reads the next; the last block is not, since the answer ends
// with it, and a list that one block holds is one write.
func (stream *issueStream) write(issues []displaymodel.IssueSummary, last bool) error {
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

// fail ends a stream that failed with err, of cause. Before its first write it answers as the
// base does (writeHandlerError). After it, the body ends early whatever the cause, so that
// net/http drops the connection: a cancel of the request's context before any deadline the
// stream recorded is the client's close, which the line reads 499 with no aborted
// (accesslog.MarkClosedByClient); any other failure is a fault, where the stream's own bound is
// the timeout wherever it ended the stream, and the line names the cause it is given
// (accesslog.Stream.End), timeout instead where the request's context ended at or after the
// stream's deadline.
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

// wholeMilliseconds is d in whole milliseconds, rounded up and at least 1: Postgres counts a
// timeout in milliseconds and reads 0 as none.
func wholeMilliseconds(d time.Duration) int64 {
	return max(int64((d+time.Millisecond-1)/time.Millisecond), 1)
}
