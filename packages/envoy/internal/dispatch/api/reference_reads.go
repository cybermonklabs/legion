package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/poolguard"
)

// A read of several records, GET /api/v1/reference-reads and GET /api/v2/reference-reads: a page
// that draws many references at once - a document's links, each of which reads its own record -
// names the single read of each record in one request rather than sending one request each, and
// is answered, for each, what that single read answers the same reader. It is a read of the
// single reads themselves, not a second description of the records: a member is the status and
// the body the single read's own route would answer, written by the layers and the handler that
// answer that route (routeLayers), under that route's mount, on a request that carries the read of
// several's caller, headers and context. So a member answers what the single read withholds - a
// deleted post's text, a record nobody holds - exactly as the single read does, and adds no rule
// of its own about who may read what.
//
// The reads it answers are the reads a drawn reference makes of one record
// (referenceReadRoutes). Each is named by its path and query as the page's client writes it
// (`read=/api/v1/comments/<id>`), and a read naming another route, or no route, is that member's
// 400 INVALID_QUERY, which leaves every other member answered: a page reads one batch for a whole
// document, and one member must not blank the rest.

// referenceReadRoutes are the single reads a read of several records answers: the read of an ask,
// a comment, an issue message, an issue's summary, a project document's summary, a node's graph
// read (which a block reference reads its text by), a source's question map, an agent
// conversation's file, a project's architecture and the names read of a document neither summary
// lists (which answers whether a delete marked it). Each is what a drawn reference reads of one
// record (packages/dispatch/web/src/features/refs/reference-target.ts), at the path its client
// sends; that is what the page sends, not a bound: a names read's member answers every ref its
// read names, as its single read does. referenceReadsMux refuses a table that does not hold one of
// them.
var referenceReadRoutes = []string{
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v1/asks/{id}",
	"GET /api/v1/comments/{id}",
	"GET /api/v1/issues/{key}/messages/{id}",
	"GET /api/v1/issues/{key}/summary",
	"GET /api/v1/projects/{key}/architecture",
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary",
	"GET /api/v1/reference-targets",
	"GET /api/v1/references",
	"GET /api/v1/references/questions",
}

// referenceReadsAtOnce is how many of one request's reads run at one time, each on a connection
// of its own (poolguard.ForConcurrentRead). It is the most requests a browser keeps open to one origin
// over HTTP/1.1, so one read of several holds no more reads at once than a page sending each read
// as a request of its own could.
const referenceReadsAtOnce = 6

// referenceReadsMux is the mux of the single reads a read of several records answers: each route
// of referenceReadRoutes at its own pattern, behind its own layers (routeLayers) and under its own
// mount, so a member is answered as the route answers its single read; each member's mount carries
// the server's lone-CR warner, as its single read's does. Outside the mount each passes the gate
// the router holds that read to when it is sent alone (Deps.ReferenceReadGate), as the router's
// end of /api/v1 sits outside the mux that serves it, so a member the router would refuse is
// refused with the same answer. A name the table does not hold refuses the table, as register's
// other checks do, so a route renamed or removed cannot silently leave a page's reads unanswered.
func referenceReadsMux(s *server, routes []apiRoute) *http.ServeMux {
	byName := make(map[string]apiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	for _, name := range referenceReadRoutes {
		route, held := byName[name]
		if !held {
			panic("api.Register: the read of several records names " + name + ", a route the table does not hold")
		}
		var read http.Handler = withMountedRoute(route, loneCRWarner{callers: &s.loneCRCallers, clock: s.clock()}, s.routeLayers(route))
		if gate := s.deps.ReferenceReadGate; gate != nil {
			read = gate(read)
		}
		mux.Handle(name, read)
	}
	return mux
}

// referenceReadsQuery is GET /api/v2/reference-reads's query: the single reads, one page of them.
type referenceReadsQuery struct {
	pageQuery
	// Read is one single read, its path and query as the page's client writes them, given once
	// per read, at most referenceTargetsMax of them.
	Read []string `query:"read"`
}

// referenceRead is one member of a read of several records: the single read as the request named
// it, and the status and the JSON body that read's own route answers it. Every member carries a
// body (s.referenceRead answers a server fault where the route wrote no JSON), so the document
// requires it. RetryAfter is the one header of the single read's answer a client acts on: the
// Retry-After its route wrote, as it wrote it (whole seconds), absent where it wrote none. A read
// refused for a busy moment - 503 DATABASE_BUSY, a request timeout - says when to ask again, and
// the page waits that long before it reads the member again, as it waits for the single read.
// No other header of the answer is carried.
type referenceRead struct {
	Read       string          `json:"read"`
	Status     int             `json:"status"`
	Body       json.RawMessage `json:"body" required:"true"`
	RetryAfter string          `json:"retry_after,omitempty"`
}

// listReferenceReads answers GET /api/v2/reference-reads, and the same row at its /api/v1 path:
// one page of the members, in the request's order, a read named twice answered twice. Like the
// single reads it holds (authAny, requireAuthenticated in each handler), it answers only a signed-in
// caller: a request whose caller does not resolve is refused as a whole, with the refusal
// requireAuthenticated writes, before any member is read. It resolves the caller once and hands
// that decision to every member (resolvedCallerKey), as the layers of one route hand it on, so no
// member resolves a credential again: a broker token's DPoP proof is spent once. The reads run
// referenceReadsAtOnce at a time, each on a hold mark of its own (poolguard.ForConcurrentRead), so each
// takes one connection and the pool refuses it a second as it refuses any request.
func (s *server) listReferenceReads(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[referenceReadsQuery](r)
	if len(query.Read) == 0 {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "read is required, once per single read"))
		return
	}
	if len(query.Read) > referenceTargetsMax {
		s.writeHandlerError(w, r, countExceededError(apicode.CapExceeded, "read", len(query.Read), referenceTargetsMax))
		return
	}
	if s.referenceReads == nil {
		s.writeHandlerError(w, r, fmt.Errorf("the read of several records is served by a server register built"))
		return
	}
	listed := pageOf(query.Read, query.pageQuery)
	ctx := context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})
	answers := make([]referenceRead, len(listed.Items))
	var panicked atomic.Pointer[memberPanic]
	var group errgroup.Group
	group.SetLimit(referenceReadsAtOnce)
	for index, read := range listed.Items {
		group.Go(func() error {
			defer func() {
				if recovered := recover(); recovered != nil {
					escaped, _, _ := strings.Cut(read, "?")
					(&memberPanic{path: escaped, value: recovered, stack: debug.Stack()}).holdIn(&panicked)
				}
			}()
			answers[index] = s.referenceRead(ctx, w, r, read)
			return nil
		})
	}
	_ = group.Wait()
	// net/http recovers a handler's panic only on the request's own goroutine, so a member's panic,
	// held until every member settled, is raised again here: it ends this request, as it ends the
	// single read it came from, and not the process.
	if p := panicked.Load(); p != nil {
		p.raise()
	}
	// A member whose read met its client's close says so for the request (readAnswer is an
	// accesslog.Part) and marks nothing; the request is marked here, on its handler's goroutine,
	// so its line reads 499 with one debug line, as a single read its client closed does.
	if err := r.Context().Err(); err != nil {
		accesslog.ClosedByClient(w, err)
	}
	WriteJSON(w, http.StatusOK, newPage(answers, listed.Total, pageQuery{Limit: listed.Limit, Offset: listed.Offset}))
}

// referenceRead answers one member: the single read read names, run through s.referenceReads on a
// copy of the request r (its headers and its caller's context ctx) that names that read, with no
// body and none of the conditional headers, so a member is always the body and never a 304. Every
// read it answers writes JSON; a body that holds none is no answer a page could read, so the
// member says so as a server fault rather than passing on bytes no client reads. The member
// carries the Retry-After the answer wrote, and no other header. w is the request's own writer,
// which the member's answer reads the client's close from (readAnswer). Every path writes a
// status: a refusal and a failure through writeHandlerError, and a read that wrote none, or no
// JSON, through the server fault below. A member of a read this route answers writes the access
// line its single read would write when it answers a server fault (accesslog.Member).
func (s *server) referenceRead(ctx context.Context, w http.ResponseWriter, r *http.Request, read string) referenceRead {
	started := s.clock().Now()
	answer := &readAnswer{header: http.Header{}, request: w}
	sub, route, refusal := referenceReadRequest(ctx, r, read, s.referenceReads)
	if refusal != nil {
		s.writeHandlerError(answer, r, refusal)
	} else {
		if readCtx, err := poolguard.ForConcurrentRead(sub.Context()); err != nil {
			s.writeHandlerError(answer, r, err)
		} else {
			s.referenceReads.ServeHTTP(answer, sub.WithContext(readCtx))
			if !json.Valid(answer.body.Bytes()) {
				answer = &readAnswer{header: http.Header{}, request: w}
				s.writeHandlerError(answer, r, fmt.Errorf("the single read %s answered no JSON body", read))
			}
		}
		accesslog.Member(r, route, sub.URL.EscapedPath(), answer.status, s.clock().Now().Sub(started), answer.body.Len())
	}
	return referenceRead{
		Read:       read,
		Status:     answer.status,
		Body:       bytes.TrimSpace(answer.body.Bytes()),
		RetryAfter: answer.header.Get("Retry-After"),
	}
}

// referenceReadRequest is the request one member's single read runs as: a copy of r on ctx that
// names read, a path under /api/v1 and its query, whose route the mux holds, with that route's
// pattern as its access line names it; or the refusal of a read that is none of those, which
// writes no other member's answer. The path must be written as the mux reads it, with no segment
// to clean, since a path the mux would redirect names no read.
func referenceReadRequest(ctx context.Context, r *http.Request, read string, mux *http.ServeMux) (*http.Request, string, error) {
	target, err := url.Parse(read)
	if err != nil || target.Scheme != "" || target.Host != "" || target.User != nil || target.Fragment != "" ||
		!strings.HasPrefix(target.Path, "/api/v1/") || path.Clean(target.Path) != target.Path {
		return nil, "", referenceReadRefusal(read)
	}
	// A member's refusal is its single read's answer, a body inside this route's 200, so this
	// route's declared refusals do not hold it: the single read's own mount holds it where it has one.
	sub := r.Clone(apirefusal.WithRoutePolicy(ctx, nil))
	sub.Method = http.MethodGet
	sub.URL = &url.URL{Path: target.Path, RawPath: target.RawPath, RawQuery: target.RawQuery}
	sub.RequestURI = read
	sub.Body = http.NoBody
	sub.ContentLength = 0
	for _, header := range []string{"If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "If-Range"} {
		sub.Header.Del(header)
	}
	_, pattern := mux.Handler(sub)
	if pattern == "" {
		return nil, "", referenceReadRefusal(read)
	}
	return sub, strings.TrimPrefix(pattern, http.MethodGet+" "), nil
}

// referenceReadRefusal is the 400 INVALID_QUERY of one member that names no single read this route
// answers, naming the read and the reads it does answer.
func referenceReadRefusal(read string) error {
	return errorf(apicode.InvalidQuery, "read %q is no single read this route answers: name one of %s, by its path under /api/v1 and its query",
		read, strings.Join(referenceReadRoutes, ", "))
}

// readAnswer records what one member's single read answered: its status and its body. A read
// that writes a body without a status answers 200, as net/http does. It is an accesslog.Part of the
// request whose writer is request: a member's read that meets the client's close reads that close
// from the request, writes its debug line to the request's logger and marks nothing, since members
// run on goroutines of their own, and a member's refusal names no code on the request's line
// (accesslog.NoteRefusal), which reads the 200 the request is answered. It has no Unwrap to
// request, so a route layer inside the member that flushes its own writer
// (http.ResponseController) never flushes the request's answer mid-read.
type readAnswer struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	request http.ResponseWriter
}

// PartOf is the writer of the request this answer is a member of (accesslog.Part).
func (a *readAnswer) PartOf() http.ResponseWriter { return a.request }

func (a *readAnswer) Header() http.Header { return a.header }

func (a *readAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.body.Write(p)
}

func (a *readAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

// memberPanic is a panic one member's single read raised on its worker goroutine: the read's path,
// without the query its client wrote, which the access log leaves out too, the value it panicked
// with, and that goroutine's stack, which the request's goroutine that raises it again (raise) no
// longer has.
type memberPanic struct {
	path  string
	value any
	stack []byte
}

func (p *memberPanic) Error() string {
	return fmt.Sprintf("the single read %s panicked: %v\n\n%s", p.path, p.value, p.stack)
}

// raise panics with what the member panicked with as net/http reads it: http.ErrAbortHandler
// itself as itself, which aborts the answer with no log line, and any other value, an error that
// wraps that sentinel included (net/http compares with the sentinel, not errors.Is), as this panic,
// whose message names the read and its own stack in the line net/http logs.
func (p *memberPanic) raise() {
	if p.aborts() {
		panic(http.ErrAbortHandler)
	}
	panic(p)
}

func (p *memberPanic) aborts() bool {
	return p.value == http.ErrAbortHandler
}

// holdIn keeps p as the panic the request raises, unless one is held already: the first panic held
// stays, except that a panic net/http logs replaces a held http.ErrAbortHandler, which net/http
// would abort without a log line and so hide the other member's fault.
func (p *memberPanic) holdIn(held *atomic.Pointer[memberPanic]) {
	for {
		current := held.Load()
		if current != nil && (p.aborts() || !current.aborts()) {
			return
		}
		if held.CompareAndSwap(current, p) {
			return
		}
	}
}
