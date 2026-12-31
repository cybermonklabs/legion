//go:build testhooks

package apitest

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

type AskedRun struct {
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	Words     string    `json:"words"`
	CreatedAt time.Time `json:"created_at"`
	EndsAt    time.Time `json:"ends_at"`
}

type GoingStreamSink struct {
	HeaderField http.Header
	Flushed     chan struct{}

	mu   sync.Mutex
	body strings.Builder
}

func (s *GoingStreamSink) Header() http.Header { return s.HeaderField }

func (s *GoingStreamSink) WriteHeader(int) {}

func (s *GoingStreamSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.Write(p)
}

func (s *GoingStreamSink) Flush() {
	select {
	case s.Flushed <- struct{}{}:
	default:
	}
}

func (s *GoingStreamSink) Text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.String()
}
