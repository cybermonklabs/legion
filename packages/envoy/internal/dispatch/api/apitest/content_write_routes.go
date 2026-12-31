//go:build testhooks

package apitest

import (
	"bufio"
	"net"
	"net/http"
	"sync"
)

type ContentWrite struct{ Route, Document, Entry string }

const SeedEntry = "SeedText"

var RecordedContentWrites = struct {
	sync.Mutex
	Calls map[ContentWrite]int
	Seen  int
}{Calls: map[ContentWrite]int{}}

type ContentWriteCensus struct {
	Requested, Answered, Recorded, Writing, Declared, Seen, Routed int
}

type RouteRequests struct {
	sync.Mutex
	Requests map[string]int
	answered map[string]int
}

func NewRouteRequests() *RouteRequests {
	return &RouteRequests{Requests: map[string]int{}, answered: map[string]int{}}
}

var ReachedRoutes = NewRouteRequests()

func (counts *RouteRequests) RequestsTo(route string) int {
	counts.Lock()
	defer counts.Unlock()
	return counts.Requests[route]
}

func RequestsTo(route string) int {
	return ReachedRoutes.RequestsTo(route)
}

func AnsweredTo(route string) int {
	ReachedRoutes.Lock()
	defer ReachedRoutes.Unlock()
	return ReachedRoutes.answered[route]
}

type RouteCounting struct {
	*http.ServeMux
	Own *RouteRequests
}

func (mux RouteCounting) Handle(pattern string, handler http.Handler) {
	mux.ServeMux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ReachedRoutes.Lock()
		ReachedRoutes.Requests[pattern]++
		ReachedRoutes.Unlock()
		if mux.Own != nil {
			mux.Own.Lock()
			mux.Own.Requests[pattern]++
			mux.Own.Unlock()
		}
		status := &statusSeen{ResponseWriter: w}
		handler.ServeHTTP(status, r)
		if status.code >= 200 && status.code < 300 {
			ReachedRoutes.Lock()
			ReachedRoutes.answered[pattern]++
			ReachedRoutes.Unlock()
		}
	}))
}

func (mux RouteCounting) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}

type statusSeen struct {
	http.ResponseWriter
	code int
}

func (s *statusSeen) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusSeen) Write(body []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(body)
}

func (s *statusSeen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusSeen) Flush() { _ = s.FlushError() }

func (s *statusSeen) FlushError() error { return http.NewResponseController(s.ResponseWriter).Flush() }

func (s *statusSeen) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}
