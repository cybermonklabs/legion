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

const referenceReadsAtOnce = 6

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

type referenceReadsQuery struct {
	pageQuery
	Read []string `query:"read"`
}

type referenceRead struct {
	Read       string          `json:"read"`
	Status     int             `json:"status"`
	Body       json.RawMessage `json:"body" required:"true"`
	RetryAfter string          `json:"retry_after,omitempty"`
}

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
	if p := panicked.Load(); p != nil {
		p.raise()
	}
	if err := r.Context().Err(); err != nil {
		accesslog.ClosedByClient(w, err)
	}
	WriteJSON(w, http.StatusOK, newPage(answers, listed.Total, pageQuery{Limit: listed.Limit, Offset: listed.Offset}))
}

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

func referenceReadRefusal(read string) error {
	return errorf(apicode.InvalidQuery, "read %q is no single read this route answers: name one of %s, by its path under /api/v1 and its query",
		read, strings.Join(referenceReadRoutes, ", "))
}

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

type memberPanic struct {
	path  string
	value any
	stack []byte
}

func (p *memberPanic) Error() string {
	return fmt.Sprintf("the single read %s panicked: %v\n\n%s", p.path, p.value, p.stack)
}

func (p *memberPanic) raise() {
	if p.aborts() {
		panic(http.ErrAbortHandler)
	}
	panic(p)
}

func (p *memberPanic) aborts() bool {
	return p.value == http.ErrAbortHandler
}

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
