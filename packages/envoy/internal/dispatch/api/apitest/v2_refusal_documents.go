//go:build testhooks

package apitest

import (
	"bufio"
	"bytes"
	"net"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

type V2RefusalMismatch struct {
	Count int
	First string
}

type RefusalSeen struct {
	http.ResponseWriter
	Code    int
	Refusal *bytes.Buffer
}

func (s *RefusalSeen) WriteHeader(code int) {
	s.seen(code)
	s.ResponseWriter.WriteHeader(code)
}

func (s *RefusalSeen) Write(body []byte) (int, error) {
	s.seen(http.StatusOK)
	if s.Refusal != nil {
		s.Refusal.Write(body)
	}
	return s.ResponseWriter.Write(body)
}

func (s *RefusalSeen) seen(code int) {
	if s.Code != 0 {
		return
	}
	s.Code = code
	if code >= http.StatusBadRequest || strings.HasPrefix(s.Header().Get("Content-Type"), apirefusal.ProblemContentType) {
		s.Refusal = &bytes.Buffer{}
	}
}

func (s *RefusalSeen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *RefusalSeen) Flush() { _ = http.NewResponseController(s.ResponseWriter).Flush() }

func (s *RefusalSeen) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}
