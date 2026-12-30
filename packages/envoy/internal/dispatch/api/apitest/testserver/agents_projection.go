//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type RosterListener struct {
	Url    string
	answer atomic.Pointer[func(http.ResponseWriter)]
	Calls  atomic.Int32
}

func NewRosterListener(t *testing.T) *RosterListener {
	t.Helper()
	listener := &RosterListener{}
	listener.Fail()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		listener.Calls.Add(1)
		(*listener.answer.Load())(w)
	}))
	testcleanup.Add(t, server.Close)
	listener.Url = server.URL
	return listener
}

func (l *RosterListener) Answers(t *testing.T, roster []envoy.Session) {
	t.Helper()
	encoded := []byte(apitest.ListenerAnswer(t, roster))
	answer := func(w http.ResponseWriter) { _, _ = w.Write(encoded) }
	l.answer.Store(&answer)
}

func (l *RosterListener) Fail() {
	answer := func(w http.ResponseWriter) { http.Error(w, "the listener is down", http.StatusInternalServerError) }
	l.answer.Store(&answer)
}

func (l *RosterListener) Refill() {
	answer := func(w http.ResponseWriter) { AnswerListRefilling(w, "7") }
	l.answer.Store(&answer)
}
