package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

type dequeueListener struct {
	notices  *noticeListener
	mu       sync.Mutex
	held     map[string]bool
	refusals map[string]int
}

func (l *dequeueListener) unheld(topic string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[topic] = false
}

func (l *dequeueListener) holds(topic string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[topic] = true
}

func (l *dequeueListener) refused(topic string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.refusals[topic]
}

func (l *dequeueListener) accepted(topic string) []listenerPublish {
	return l.notices.acceptedOn(topic)
}

func (l *dequeueListener) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
		l.notices.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	var published listenerPublish
	if err == nil {
		err = json.Unmarshal(body, &published)
	}
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"read the publish: %v"}`, err), http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	held, merger := l.held[published.Topic]
	refused := merger && !held
	if refused {
		l.refusals[published.Topic]++
	}
	l.mu.Unlock()
	if !refused {
		req.Body = io.NopCloser(bytes.NewReader(body))
		l.notices.ServeHTTP(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"error":"no live session holds the role","reason":"unclaimed"}`)
}
