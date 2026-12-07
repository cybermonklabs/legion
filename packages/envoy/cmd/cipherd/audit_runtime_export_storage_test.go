//go:build multiprocess

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/gcstest"
)

// exportStorage wraps the one shared GCS stand. Its barriers operate at the real
// HTTP boundary. It does not replace the Google client or the archive codec.
// Request bodies stay in this process and never enter saved evidence.
type exportStorage struct {
	gcs      *gcstest.GCS
	server   *httptest.Server
	mu       sync.Mutex
	rules    []*exportStorageBarrier
	allRules []*exportStorageBarrier
	calls    []exportStorageCall
	keys     map[string]bool
	hidden   map[string]bool
}

type exportStorageCall struct {
	Method, Key   string
	Media         bool
	At, End       time.Time
	Status, Bytes int
	Created       bool
}

type exportStorageRequest struct {
	Method, Key string
	Media       bool
	Body        []byte
	Metadata    map[string]string
}

type exportStorageAction struct {
	Hold, Fail, Lose bool
	// Cut is a media-body byte count. A nonzero value sends that prefix with
	// the original Content-Length, then closes the socket without an EOF.
	Cut int
}

type exportStorageBarrier struct {
	match   func(exportStorageRequest) bool
	action  exportStorageAction
	entered chan exportStorageRequest
	release chan struct{}
	once    sync.Once
}

func newExportStorage(t *testing.T) *exportStorage {
	t.Helper()
	s := &exportStorage{gcs: gcstest.ServeGCS(t, "audit-runtime"), keys: map[string]bool{}, hidden: map[string]bool{}}
	s.server = httptest.NewServer(s)
	t.Cleanup(s.server.Close)
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, b := range s.allRules {
			b.Release()
		}
	})
	return s
}

func (s *exportStorage) arm(match func(exportStorageRequest) bool, action exportStorageAction) *exportStorageBarrier {
	b := &exportStorageBarrier{match: match, action: action, entered: make(chan exportStorageRequest, 1), release: make(chan struct{})}
	s.mu.Lock()
	s.rules = append(s.rules, b)
	s.allRules = append(s.allRules, b)
	s.mu.Unlock()
	return b
}
func (b *exportStorageBarrier) Release() { b.once.Do(func() { close(b.release) }) }
func (s *exportStorage) hide(key string, hidden bool) {
	s.mu.Lock()
	s.hidden[key] = hidden
	s.mu.Unlock()
}
func (s *exportStorage) callsSince(at int) []exportStorageCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]exportStorageCall(nil), s.calls[at:]...)
}
func (s *exportStorage) indexKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for key := range s.keys {
		if strings.HasSuffix(key, ".ndjson") {
			keys = append(keys, key)
		}
	}
	return keys
}
func (s *exportStorage) callCount() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.calls) }
func (s *exportStorage) inventory() map[string]gcstest.StoredObject {
	s.mu.Lock()
	keys := maps.Clone(s.keys)
	s.mu.Unlock()
	out := make(map[string]gcstest.StoredObject, len(keys))
	for key := range keys {
		if o, ok := s.gcs.Inspect(key); ok {
			out[key] = o
		}
	}
	return out
}
func (s *exportStorage) seed(key string, seed gcstest.Seed) {
	s.gcs.SeedObject(key, seed)
	s.mu.Lock()
	s.keys[key] = true
	s.mu.Unlock()
}

func (s *exportStorage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request := exportStorageRequest{Method: r.Method, Media: r.URL.Query().Get("alt") == "media"}
	var raw []byte
	if r.Method == http.MethodPost {
		var err error
		raw, err = io.ReadAll(io.LimitReader(r.Body, (8<<20)+(64<<10)))
		if err != nil {
			http.Error(w, "read fixture upload", http.StatusBadRequest)
			return
		}
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			http.Error(w, "fixture upload content type", http.StatusBadRequest)
			return
		}
		reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
		part, err := reader.NextPart()
		if err != nil {
			http.Error(w, "fixture upload metadata", http.StatusBadRequest)
			return
		}
		var meta struct {
			Name     string            `json:"name"`
			Metadata map[string]string `json:"metadata"`
		}
		if err := json.NewDecoder(part).Decode(&meta); err != nil {
			http.Error(w, "fixture upload metadata", http.StatusBadRequest)
			return
		}
		part, err = reader.NextPart()
		if err != nil {
			http.Error(w, "fixture upload media", http.StatusBadRequest)
			return
		}
		request.Body, err = io.ReadAll(part)
		if err != nil {
			http.Error(w, "fixture upload media", http.StatusBadRequest)
			return
		}
		request.Key, request.Metadata = meta.Name, meta.Metadata
		r.Body = io.NopCloser(bytes.NewReader(raw))
	} else {
		_, request.Key, _ = strings.Cut(r.URL.Path, "/o/")
	}
	call := exportStorageCall{Method: r.Method, Key: request.Key, Media: request.Media, At: time.Now(), Bytes: len(request.Body)}
	s.mu.Lock()
	index := len(s.calls)
	s.calls = append(s.calls, call)
	hidden := s.hidden[request.Key] && r.Method == http.MethodGet
	var barrier *exportStorageBarrier
	for i, candidate := range s.rules {
		if candidate.match(request) {
			barrier = candidate
			s.rules = append(s.rules[:i], s.rules[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	status, created := 0, false
	defer func() {
		s.mu.Lock()
		s.calls[index].End, s.calls[index].Status, s.calls[index].Created = time.Now(), status, created
		if created {
			s.keys[request.Key] = true
		}
		s.mu.Unlock()
	}()
	if hidden {
		status = http.StatusNotFound
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"code":404,"message":"No such fixture object","errors":[{"reason":"notFound"}]}}`)
		return
	}
	if barrier != nil {
		barrier.entered <- request
		close(barrier.entered)
		if barrier.action.Hold {
			select {
			case <-barrier.release:
			case <-r.Context().Done():
				return
			}
		}
		if barrier.action.Fail {
			status = http.StatusForbidden
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":403,"message":"audit fixture storage unavailable","errors":[{"reason":"forbidden"}]}}`)
			return
		}
	}
	_, existed := s.gcs.Inspect(request.Key)
	response := httptest.NewRecorder()
	s.gcs.ServeHTTP(response, r)
	status = response.Code
	created = request.Method == http.MethodPost && !existed && status >= 200 && status < 300
	if barrier != nil && barrier.action.Lose {
		panic(http.ErrAbortHandler)
	}
	for key, values := range response.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(status)
	body := response.Body.Bytes()
	if barrier != nil && barrier.action.Cut > 0 && request.Media {
		cut := min(barrier.action.Cut, len(body)-1)
		_, _ = w.Write(body[:cut])
		if flush, ok := w.(http.Flusher); ok {
			flush.Flush()
		}
		panic(http.ErrAbortHandler)
	}
	_, _ = w.Write(body)
}

func exportUpload(keySuffix string) func(exportStorageRequest) bool {
	return func(r exportStorageRequest) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.Key, keySuffix)
	}
}
func exportIndexUpload(r exportStorageRequest) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.Key, ".ndjson")
}
