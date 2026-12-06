package api

// read_instant.go holds the instant that the read of an /api/v2 list that answers as_of stood at,
// which its answer at the present names in Dispatch-As-Of.
//
// A list that answers as_of is read at a cut with as_of=<cut>, and answers what the records held
// by then. A reader that pages such a list names the cut of the first page on every later page, so
// the pages are one list as it stood at one time and not several lists as they stood while the
// reader went through them. The first page is read at the present, so the answer names the instant
// that its read stood at, in the form the route takes back as as_of (asof.Cut.String): a read at
// that cut answers the rows the read at the present answered, when no write ran between the two.
//
// The instant is the database's own statement_timestamp(), never a time the server's process
// read. The gate refuses a cut later than the database's now() (asOfGate), and the process's clock
// can stand ahead of the database's.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// readInstantStatement is the one statement that takes the instant of a read at the present. The
// layer sends it as a statement of its own, just before the handler's first one, so that every row
// the handler reads is one the database held at or after the instant. A handler that reads in one
// repeatable-read transaction sends it as that transaction's first statement and names the result
// (readStoodAt), which is then the instant of the snapshot its rows are read at; the layer sends
// none for it (readEntry.OwnInstant).
const readInstantStatement = `select statement_timestamp()`

// namesReadInstant reports whether the answer of route at the present names the instant of its
// read: a /api/v2 GET route of kind answers (asOfAnswers) whose query declares offset, which
// is every /api/v2 list that answers as_of. The reads of one record (an issue, an ask, a comment,
// a message, a document and a version of one) page nothing and name none; a route that answers no
// cut names none. A route whose query the decoder cannot read is refused when the table is
// mounted (undecodableRoutes), so it is none here.
func (route apiRoute) namesReadInstant() bool {
	if route.Version != apiV2 || route.Method != http.MethodGet || route.Read.AsOf != asOfAnswers || !route.decoded() {
		return false
	}
	schema, err := compileV2Query(route.Query)
	if err != nil {
		return false
	}
	_, pages := schema.field("offset")
	return pages
}

// readInstantHeaderDescription is what the document says of Dispatch-As-Of on the answer of a list
// that names the instant of its read.
const readInstantHeaderDescription = "The time the answer stands at, in UTC with six fractional digits, the form as_of takes. " +
	"An answer at the present names the instant of its read: the database's statement_timestamp() of a statement that runs just before the handler's reads, " +
	"or, where one transaction builds the answer, of the first statement of that transaction. " +
	"A read of the same route and query with that instant as its as_of answers the rows this answer holds, " +
	"where no write ran between the two reads. " +
	"An answer at a cut, from as_of or from a read-only token's cut, names the cut."

// readInstantHeaders is the response header the document declares on the success of a list that
// names the instant of its read (namesReadInstant): Dispatch-As-Of, with what it says of an answer
// at the present and of one at a cut.
func readInstantHeaders() map[string]openapi31.HeaderOrReference {
	header := (&openapi31.Header{Schema: map[string]any{"type": "string", "format": "date-time"}}).
		WithDescription(readInstantHeaderDescription)
	return map[string]openapi31.HeaderOrReference{contracts.DispatchAsOfHeader: {Header: header}}
}

// presentAnswerKey is the context key of the presentAnswer of a request at the present.
type presentAnswerKey struct{}

// nameReadInstant is the layer of a route that names the instant of its read (namesReadInstant),
// just outside the route's handler. A request at a cut runs next as it is, and its answer names
// the cut (serveAtCut). A request at the present takes the instant (readInstantStatement), unless
// the handler takes its own (readEntry.OwnInstant), and runs next behind the writer that names it
// on an answer (presentAnswer), a 2xx or a 304, and on no refusal. Every other route returns next,
// so no other route's request pays the statement.
//
// A request whose caller does not resolve (no credential, a credential Dispatch does not know, an
// identity service that does not answer) takes no statement and runs next as it is. Every handler
// this layer wraps resolves its caller before it reads anything, and answers a caller that does
// not resolve with the refusal of that resolution (writeAuthenticationError, through
// requireAuthenticated, actingPerson or actingReader, or optionalActor in listAsksV2). So the
// handler answers such a request with the refusal of its caller, and a database that does not
// answer cannot make it a 500. The caller the layer resolved rides on the request
// (resolvedCallerKey), so the handler reads it and resolves nothing twice. A request that the
// handler refuses for another reason (an issue that does not exist, a position that is no
// position) has taken the statement already.
func (s *server) nameReadInstant(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if !route.namesReadInstant() {
		return next
	}
	ownInstant := route.Read.OwnInstant
	return func(w http.ResponseWriter, r *http.Request) {
		if _, atCut := asof.CutFrom(r.Context()); atCut {
			next(w, r)
			return
		}
		var instant asof.Cut
		if !ownInstant {
			var resolved bool
			if r, resolved = s.callerResolves(r); !resolved {
				next(w, r)
				return
			}
			var statementTime time.Time
			if err := s.deps.Store.Pool.QueryRow(r.Context(), readInstantStatement).Scan(&statementTime); err != nil {
				s.writeHandlerError(w, r, fmt.Errorf("read the database's statement time for the instant of the read: %w", err))
				return
			}
			instant = asof.CutAt(statementTime)
		}
		answer := &presentAnswer{ResponseWriter: w, instant: instant}
		answer.serve(r.WithContext(context.WithValue(r.Context(), presentAnswerKey{}, answer)), next)
	}
}

// callerResolves is r carrying its caller, resolved as optionalActor resolves it where nothing has
// decided it yet (withResolvedCaller), and whether that caller resolved: the refusal of a caller
// that did not, which the handler answers, rides on the request as well.
func (s *server) callerResolves(r *http.Request) (*http.Request, bool) {
	if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
		r = s.withResolvedCaller(r)
	}
	caller, _ := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	return r, caller.err == nil
}

// readStoodAt says that the read of the request ctx belongs to stood at instant, the
// statement_timestamp() of the first statement of the one repeatable-read transaction it reads
// in: the rows of that read are those the database held at that statement, so that is the instant
// a read at the cut answers. It is the answer's instant for a route that takes its own
// (readEntry.OwnInstant), and replaces the one the layer took before the handler ran for any other.
// It does nothing for a request at a cut, whose answer names its cut, or for a route that names
// none.
func readStoodAt(ctx context.Context, instant time.Time) {
	if answer, ok := ctx.Value(presentAnswerKey{}).(*presentAnswer); ok {
		answer.instant = asof.CutAt(instant)
	}
}

// presentAnswer is the writer of one request that a list serves at the present. It writes
// Dispatch-As-Of, the instant of the read, on an answer: a 2xx, or a 304, which says that the
// answer the caller holds stands as of that instant. A refusal answers no list, and carries none.
type presentAnswer struct {
	http.ResponseWriter
	instant asof.Cut
	decided bool
}

// serve runs next behind the writer, and ends the answer once next returns: a handler that wrote
// nothing is answered 200, as net/http answers it, naming the instant.
func (a *presentAnswer) serve(r *http.Request, next http.HandlerFunc) {
	next(a, r)
	a.start()
}

// start decides a body written with no status of its own as a 200, as net/http answers it.
func (a *presentAnswer) start() {
	if !a.decided {
		a.WriteHeader(http.StatusOK)
	}
}

// WriteHeader decides the answer: the instant goes in the headers of an answer before its status
// is sent. An informational status goes out as it is and decides nothing.
func (a *presentAnswer) WriteHeader(status int) {
	if status >= http.StatusOK && !a.decided {
		a.decided = true
		if isAnswer(status) {
			a.Header().Set(contracts.DispatchAsOfHeader, a.instant.String())
		}
	}
	a.ResponseWriter.WriteHeader(status)
}

// Write sends the body, deciding a body written with no status of its own as a 200, as net/http
// answers it.
func (a *presentAnswer) Write(body []byte) (int, error) {
	a.start()
	return a.ResponseWriter.Write(body)
}

// ReadFrom decides the answer as Write does, then reads the body through the writer's own
// ReadFrom where it has one, so a body written as it is read still reaches the writer below as it
// did before this layer.
func (a *presentAnswer) ReadFrom(body io.Reader) (int64, error) {
	a.start()
	if reader, ok := a.ResponseWriter.(io.ReaderFrom); ok {
		return reader.ReadFrom(body)
	}
	return io.Copy(writeOnly{a.ResponseWriter}, body)
}

// Flush sends what the answer has so far, naming the instant first where nothing has gone out.
func (a *presentAnswer) Flush() {
	a.start()
	_ = http.NewResponseController(a.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController the server's own writer.
func (a *presentAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }
