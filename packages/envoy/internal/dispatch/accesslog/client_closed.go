package accesslog

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

// MarkedClosedByClient reports whether ctx's request was marked closed by its client
// (MarkClosedByClient, which ClosedByClient calls), so its line names StatusClientClosed. A
// search's record reads it, so the record of a search and the line of its request name one
// status. A context no request made and one Detached masks answer false. Call it on the
// handler's goroutine, once the handler has written its answer, as the mark is set there.
func MarkedClosedByClient(ctx context.Context) bool {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	return rec != nil && rec.closedByClient.Load()
}

// ClientEnded reports whether ctx has itself ended canceled because the client it works for left. For
// a request, ctx carries the request's line and the request's own context has ended canceled: its
// client ended it while its handler ran (MarkClosedByClient), or net/http did once the handler
// returned. For a socket, the context that ends with it has ended canceled (EndsWithItsClient). A
// context no request made, one Detached masks, and a context.WithoutCancel of the request's context,
// which carries its line but never ends, answer false. A child of that last one, which the server
// cancels itself, answers true once the client has left. A request that the read deadline ended
// (ErrReadDeadline) answers false.
// Once a stream's recorded deadline is reached (Stream.Deadline), the end of its request is the server's
// timeout, and ClientEnded reports false.
func ClientEnded(ctx context.Context) bool {
	if ctx.Err() != context.Canceled {
		return false
	}
	socket, _ := ctx.Value(socketEndKey{}).(context.Context)
	return requestEnded(ctx) || socket != nil && socket.Err() == context.Canceled
}

func requestEnded(ctx context.Context) bool {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil || !endedByClient(rec.request) {
		return false
	}
	rec.mu.Lock()
	deadline := rec.stream.deadline
	rec.mu.Unlock()
	return deadline.IsZero() || time.Now().Before(deadline)
}

type socketEndKey struct{}

// EndsWithItsClient returns ctx, a context that ends when a socket ends, marked so that its end counts
// as the client's (ClientEnded) for each statement that runs on it or on a child of it. net/http ends
// no request's context while the handler that took over its connection runs, so a socket's own context
// is the only sign that its client left. A child that the server cancels alone, as it does to stop one
// subscription, has no such end.
func EndsWithItsClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, socketEndKey{}, ctx)
}

// MarkClientEnded marks the line of ctx's request closed by its client when that client has ended the
// request: it ended while a statement ran on ctx, so the line says StatusClientClosed whatever that
// statement then answers, a result included, and whatever the handler then writes. The end of a socket
// marks nothing, since its line names the upgrade. store's request-abort handler calls it, on pgx's
// context-watcher goroutine, when it takes over such a statement; the mark is an atomic, so the line
// reads it from the handler's goroutine.
func MarkClientEnded(ctx context.Context) {
	if ctx.Err() == context.Canceled && requestEnded(ctx) {
		ctx.Value(callerKey{}).(*recorder).closedByClient.Store(true)
	}
}

// Detached returns ctx with its request's recorder and its socket's end masked (ClientEnded), so a
// caller resolved on it names no one on the line. A connection that resolves its caller again on its credential check
// (usecases.WhileCallerResolves: the document socket and the live socket, every api.Deps.CredentialCheck)
// does so on it: the line names the caller the request was admitted as, and a check that resolves
// only the bearer's credential would otherwise replace the session the request named. A record that a
// request makes for every process runs on it too, where the request's own bounds on a wait for a
// pooled connection (connwait) must not lose it: the record of a limit that GitHub answered, and the
// give-back of a GitHub permit that no request used.
func Detached(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, callerKey{}, (*recorder)(nil)), socketEndKey{}, nil)
}

// ClientFollower is a writer that holds a request's answer back (core.KeyedAnswer) and names the writer
// it stands in for. follows is false where the work behind it runs on past its client: a failure of
// that work is then never the client's close.
type ClientFollower interface {
	ClientWriter() (w http.ResponseWriter, follows bool)
}

func requestRecorder(w http.ResponseWriter) (rec *recorder, part bool) {
	for {
		switch layer := w.(type) {
		case *recorder:
			return layer, part
		case Part:
			w, part = layer.PartOf(), true
		case ClientFollower:
			client, follows := layer.ClientWriter()
			if !follows {
				return nil, part
			}
			w = client
		case interface{ Unwrap() http.ResponseWriter }:
			w = layer.Unwrap()
		default:
			return nil, part
		}
	}
}

func endedByClient(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled) && !EndedByReadDeadline(ctx)
}

// MarkClosedByClient reports whether the client of the request that w answers closed it before
// its answer, and when it did, gives the request's line StatusClientClosed in place of the status
// the request is answered with, whether that status was written before the close or after it.
// It changes nothing the client is sent. It reads the request's own context, which only the client,
// a deadline set on its connection and the answer boundary's read deadline end while the handler
// runs. The read deadline ends it with its own cause (ErrReadDeadline), which is never the
// client's close: MarkClosedByClient reports false for it. net/http cancels it when the
// connection fails a read or a write: the client closed the connection, half-closed its side (a
// read that meets the end of the stream), or reset the stream, or a deadline set on the connection
// ran out. A client that gives up waiting - a page at its own deadline, a proxy at its timeout -
// closes the same way, so a 499 says the client left, and its line's elapsed_ms says how long it
// waited. Streamed listings set one deadline for reading and writing and record that same deadline
// on the log line (Stream.Deadline). A cancel at or after it is the server's timeout:
// MarkClosedByClient reports false, and the line of an early end reads stream_end=timeout and
// aborted=true. A cancel before it is the client's close. Dispatch shuts down without closing a
// connection under a request (cmd/dispatch's shutdown). A cancel that Dispatch makes - a handler's
// own context, the server's lifetime - leaves it live. w is the writer a handler was given: the
// walk follows each layer's Unwrap, as http.ResponseController does. A Part answers for the
// request it is a part of and marks nothing: the request's own handler marks it, on its goroutine,
// once its parts are done. A writer this package did not wrap, or one that holds the answer of
// work that runs on past its client (ClientFollower), reports false. A streamed listing that ends
// the body it has begun when its client closes panics with http.ErrAbortHandler
// after it marks the request closed, so net/http drops the connection and a client that only
// half-closed does not read the cut body as whole; the line of a marked request reads 499 and
// carries no aborted, unless the answer boundary recorded an outcome that outranks it
// (AnswerObservation.Outcome).
func MarkClosedByClient(w http.ResponseWriter) bool {
	return markClosedByClient(w) != nil
}

func markClosedByClient(w http.ResponseWriter) *recorder {
	rec, part := requestRecorder(w)
	if rec == nil || rec.answer.outranksClientClose() || !endedByClient(rec.request) {
		return nil
	}
	if part {
		return rec
	}
	if rec.timedOut() {
		return nil
	}
	rec.closedByClient.Store(true)
	if rec.answer != nil {
		rec.answer.Record(ClientClosed)
	}
	return rec
}

const closedByClientMessage = "dispatch: request closed by its client"

// ClosedByClient reports whether err failed the request w answers because the request had ended
// before its answer, so that a guard of a warning or error line writes none: its own client closed
// it, or the answer boundary's read deadline ended it.
//
// Its client closed it (a page that navigated away, a closed tab, a search the bar replaced): err
// is context.Canceled, a 57014 (query_canceled) or pgconn.ErrConnClosed, and the
// client ended the request (MarkClosedByClient). Whether a 57014 came from the server's cancel of
// the statement (store's request-abort handler) or from the statement's own bound, which can end
// it while that cancel is on its way, the request's own context decides, as store.ClientLeft's
// does. pgconn.ErrConnClosed is what a statement answers on a connection that handler closed
// because it did not keep it, whatever context the request ran the statement on.
// When it did, the request's line says StatusClientClosed and one debug line stands in for the
// warning or error line a failure writes, written to the logger the request's line goes to
// (HandlerOn); for a Part, the line and the logger are its request's, and that request's handler
// marks the line. The caller still answers the request as it answers any other failure, so a
// client that only half-closed its side and still reads gets the error rather than an empty 200
// that would read as success (net/http ends the request's context on that half-close too). Any
// other failure that reaches a request its client also ended, as a dependency's answer can land
// together with the close, is that failure and reports false; so does a cancel the client did not
// cause - a handler's own context, the server's lifetime - which leaves the request's context
// live, a cancel at or after the deadline a stream
// recorded (Stream.Deadline), which is the server's timeout, and a writer that holds the
// answer of work that runs on past its client (ClientFollower). The debug line carries no part of
// err: its chain carries whatever the request wrapped it in, the caller's own identity among it, and
// the request line already names the route and the caller (CodeQL go/clear-text-logging).
//
// The read deadline ended it: err is ErrReadDeadline, or one of the errors above on a request whose
// context ended with that cause. It marks no client close and writes no debug line, since the
// boundary answers the request with its 503.
func ClosedByClient(w http.ResponseWriter, err error) bool {
	if errors.Is(err, ErrReadDeadline) {
		return true
	}
	if !errors.Is(err, context.Canceled) && !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) && !errors.Is(err, pgconn.ErrConnClosed) {
		return false
	}
	if rec := markClosedByClient(w); rec != nil {
		rec.log().Debug(closedByClientMessage)
		return true
	}
	rec, _ := requestRecorder(w)
	return rec != nil && EndedByReadDeadline(rec.request)
}
