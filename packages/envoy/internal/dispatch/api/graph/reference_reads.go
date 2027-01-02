package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/poolguard"
)

var ReferenceReadRoutes = []string{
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

// SingleRead is a read under /api/v2 that GET /api/v2/reference-reads takes. Query is what a read of
// Route must carry to be a single read: a key whose value stands in braces takes any value but the
// empty one, and any other key takes its value alone.
type SingleRead struct {
	Route string
	Query string
}

func (read SingleRead) String() string {
	if read.Query == "" {
		return read.Route
	}
	return read.Route + "?" + read.Query
}

func (read SingleRead) carriedBy(given url.Values) bool {
	if read.Query == "" {
		return true
	}
	for required := range strings.SplitSeq(read.Query, "&") {
		key, value, _ := strings.Cut(required, "=")
		if strings.HasPrefix(value, "{") {
			if given.Get(key) == "" {
				return false
			}
		} else if !slices.Equal(given[key], []string{value}) {
			return false
		}
	}
	return true
}

// ReferenceReadRoutesV2 are the reads under /api/v2 that GET /api/v2/reference-reads takes besides
// ReferenceReadRoutes.
var ReferenceReadRoutesV2 = []SingleRead{
	{Route: "GET /api/v2/agents/{session_id}/artifacts", Query: "slug={slug}"},
	{Route: "GET /api/v2/asks/{id}"},
	{Route: "GET /api/v2/asks", Query: "source={source}"},
	{Route: "GET /api/v2/comments/{id}"},
	{Route: "GET /api/v2/issues/{key}"},
	{Route: "GET /api/v2/issues/{key}/artifacts", Query: "slug={slug}"},
	{Route: "GET /api/v2/messages/{id}"},
	{Route: "GET /api/v2/projects/{key}/architecture"},
	{Route: "GET /api/v2/projects/{key}/artifacts", Query: "issue=none&slug={slug}"},
	{Route: "GET /api/v2/reference-targets"},
	{Route: "GET /api/v2/references"},
}

// ReferenceReadNames are the names of the reads that GET /api/v2/reference-reads takes under /api/v2,
// each with the query that a read of it must carry.
func ReferenceReadNames() []string {
	names := make([]string, len(ReferenceReadRoutesV2))
	for index, read := range ReferenceReadRoutesV2 {
		names[index] = read.String()
	}
	return names
}

func singleReadOf(route string) (SingleRead, bool) {
	if slices.Contains(ReferenceReadRoutes, route) {
		return SingleRead{Route: route}, true
	}
	index := slices.IndexFunc(ReferenceReadRoutesV2, func(read SingleRead) bool { return read.Route == route })
	if index < 0 {
		return SingleRead{}, false
	}
	return ReferenceReadRoutesV2[index], true
}

const referenceReadsAtOnce = 6

type referenceReadsQuery struct {
	core.PageQuery `dispatch:"private"`
	Read           []string `query:"read"`
}

type ReferenceRead struct {
	Read       string          `json:"read"`
	Status     int             `json:"status"`
	Body       json.RawMessage `json:"body" required:"true"`
	RetryAfter string          `json:"retry_after,omitempty"`
}

func (s *Server) ListReferenceReads(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[referenceReadsQuery](r)
	if len(query.Read) == 0 {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "read is required, once per single read"))
		return
	}
	if len(query.Read) > graphkit.ReferenceTargetsMax {
		s.WriteHandlerError(w, r, apiform.CountExceeded(apicode.CapExceeded, "read", len(query.Read), graphkit.ReferenceTargetsMax))
		return
	}
	if s.ReferenceReads == nil {
		s.WriteHandlerError(w, r, fmt.Errorf("the read of several records is served by a server register built"))
		return
	}
	if read, route := s.endedReadOf(r, query.Read); route != "" {
		code := apicode.APIV1Ended
		if core.RequestAPIVersion(r) == core.ApiV2 {
			code = apicode.APIRouteEnded
		}
		w.Header().Set("Cache-Control", "no-store")
		s.WriteHandlerError(w, r, core.Errorf(code, "read %q names %s, which Dispatch no longer serves: a request of its own for that address gets the address to use instead", read, route))
		return
	}
	listed := core.PageOf(query.Read, query.PageQuery)
	ctx := r.Context()
	answers := make([]ReferenceRead, len(listed.Items))
	var panicked atomic.Pointer[memberPanic]
	group, _ := duty.NewGroup(ctx, referenceReadsAtOnce)
	for index, read := range listed.Items {
		group.Go(func() error {
			defer func() {
				if recovered := recover(); recovered != nil {
					escaped, _, _ := strings.Cut(read, "?")
					_, route, _ := s.referenceReadRequest(ctx, r, read)
					(&memberPanic{path: logform.Path(route, escaped), value: recovered, stack: debug.Stack()}).holdIn(&panicked)
				}
			}()
			answers[index] = s.ReferenceRead(ctx, w, r, read)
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
	routing.WriteJSON(w, http.StatusOK, core.NewPage(answers, listed.Total, core.PageQuery{Limit: listed.Limit, Offset: listed.Offset}))
}

func (s *Server) ReferenceRead(ctx context.Context, w http.ResponseWriter, r *http.Request, read string) ReferenceRead {
	started := s.Clock().Now()
	answer := &readAnswer{header: http.Header{}, request: w}
	sub, route, refusal := s.referenceReadRequest(ctx, r, read)
	accesslog.NoteMemberRoute(ctx, route)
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
	return ReferenceRead{
		Read:       read,
		Status:     answer.status,
		Body:       bytes.TrimSpace(answer.body.Bytes()),
		RetryAfter: answer.header.Get("Retry-After"),
	}
}

func (s *Server) endedReadOf(r *http.Request, reads []string) (string, string) {
	if core.ReachesEndedRoutes(r) {
		return "", ""
	}
	for _, read := range reads {
		if _, route, _ := s.referenceReadRequest(r.Context(), r, read); s.EndedRoutes[http.MethodGet+" "+route] {
			return read, http.MethodGet + " " + route
		}
	}
	return "", ""
}

func (s *Server) referenceReadRequest(ctx context.Context, r *http.Request, read string) (*http.Request, string, error) {
	target, err := url.Parse(read)
	if err != nil || target.Scheme != "" || target.Host != "" || target.User != nil || target.Fragment != "" ||
		!servesReadVersion(r, target.Path) || path.Clean(target.Path) != target.Path {
		return nil, "", s.referenceReadRefusal(r, read)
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
	_, pattern := s.ReferenceReads.Handler(sub)
	if single, taken := singleReadOf(pattern); !taken || !single.carriedBy(target.Query()) {
		return nil, "", s.referenceReadRefusal(r, read)
	}
	return sub, strings.TrimPrefix(pattern, http.MethodGet+" "), nil
}

func servesReadVersion(r *http.Request, readPath string) bool {
	return strings.HasPrefix(readPath, "/api/v1/") ||
		core.RequestAPIVersion(r) == core.ApiV2 && strings.HasPrefix(readPath, "/api/v2/")
}

func (s *Server) referenceReadRefusal(r *http.Request, read string) error {
	served := slices.DeleteFunc(slices.Clone(ReferenceReadRoutes), func(route string) bool { return s.EndedRoutes[route] })
	if core.RequestAPIVersion(r) == core.ApiV2 {
		for _, single := range ReferenceReadRoutesV2 {
			if !s.EndedRoutes[single.Route] {
				served = append(served, single.String())
			}
		}
		return core.Errorf(apicode.InvalidQuery, "read %q is no single read this route answers: name one of %s, by its path and its query",
			read, strings.Join(served, ", "))
	}
	return core.Errorf(apicode.InvalidQuery, "read %q is no single read this route answers: name one of %s, by its path under /api/v1 and its query",
		read, strings.Join(served, ", "))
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
