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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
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

func referenceReadsMux(s *server, routes []core.ApiRoute) *http.ServeMux {
	byName := make(map[string]core.ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	for _, name := range referenceReadRoutes {
		route, held := byName[name]
		if !held {
			panic("api.Register: the read of several records names " + name + ", a route the table does not hold")
		}
		var read http.Handler = withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.routeLayers(route))
		if gate := s.Deps.ReferenceReadGate; gate != nil {
			read = gate(read)
		}
		mux.Handle(name, read)
	}
	return mux
}

type referenceReadsQuery struct {
	core.PageQuery `dispatch:"private"`
	Read           []string `query:"read"`
}

type referenceRead struct {
	Read       string          `json:"read"`
	Status     int             `json:"status"`
	Body       json.RawMessage `json:"body" required:"true"`
	RetryAfter string          `json:"retry_after,omitempty"`
}

func (s *server) listReferenceReads(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[referenceReadsQuery](r)
	if len(query.Read) == 0 {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "read is required, once per single read"))
		return
	}
	if len(query.Read) > core.ReferenceTargetsMax {
		s.WriteHandlerError(w, r, apiform.CountExceeded(apicode.CapExceeded, "read", len(query.Read), core.ReferenceTargetsMax))
		return
	}
	if s.ReferenceReads == nil {
		s.WriteHandlerError(w, r, fmt.Errorf("the read of several records is served by a server register built"))
		return
	}
	listed := core.PageOf(query.Read, query.PageQuery)
	ctx := r.Context()
	answers := make([]referenceRead, len(listed.Items))
	var panicked atomic.Pointer[memberPanic]
	var group errgroup.Group
	group.SetLimit(referenceReadsAtOnce)
	for index, read := range listed.Items {
		group.Go(func() error {
			defer func() {
				if recovered := recover(); recovered != nil {
					escaped, _, _ := strings.Cut(read, "?")
					_, route, _ := referenceReadRequest(ctx, r, read, s.ReferenceReads)
					(&memberPanic{path: logform.Path(route, escaped), value: recovered, stack: debug.Stack()}).holdIn(&panicked)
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
	core.WriteJSON(w, http.StatusOK, core.NewPage(answers, listed.Total, core.PageQuery{Limit: listed.Limit, Offset: listed.Offset}))
}

func (s *server) referenceRead(ctx context.Context, w http.ResponseWriter, r *http.Request, read string) referenceRead {
	started := s.Clock().Now()
	answer := &readAnswer{header: http.Header{}, request: w}
	sub, route, refusal := referenceReadRequest(ctx, r, read, s.ReferenceReads)
	if refusal != nil {
		s.WriteHandlerError(answer, r, refusal)
	} else {
		if readCtx, err := poolguard.ForConcurrentRead(sub.Context()); err != nil {
			s.WriteHandlerError(answer, r, err)
		} else {
			s.ReferenceReads.ServeHTTP(answer, sub.WithContext(readCtx))
			if !json.Valid(answer.body.Bytes()) {
				answer = &readAnswer{header: http.Header{}, request: w}
				s.WriteHandlerError(answer, r, fmt.Errorf("the single read %s answered no JSON body", route))
			}
		}
		accesslog.Member(r, route, sub.URL.EscapedPath(), answer.status, s.Clock().Now().Sub(started), answer.body.Len())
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
	return core.Errorf(apicode.InvalidQuery, "read %q is no single read this route answers: name one of %s, by its path under /api/v1 and its query",
		read, strings.Join(referenceReadRoutes, ", "))
}

type readAnswer struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	request http.ResponseWriter
}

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
