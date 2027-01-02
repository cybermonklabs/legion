package publishfixture

import (
	"io"
	"net/http"
	"sync"
)

// Replay stands in for the listener's publish route: it answers each publish with its captured
// Response and keeps each body it was sent.
type Replay struct {
	mu       sync.Mutex
	answer   Response
	received [][]byte
}

// NewReplay returns a Replay that answers each publish with answer.
func NewReplay(answer Response) *Replay {
	return &Replay{answer: answer}
}

func (r *Replay) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(request.Body)
	if err != nil || request.Method != http.MethodPost || request.URL.Path != "/v1/messages/publish" {
		http.Error(w, "the stand-in takes a publish alone", http.StatusTeapot)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received = append(r.received, body)
	for name, value := range r.answer.Headers {
		if name != "Content-Length" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(r.answer.Status)
	_, _ = io.WriteString(w, r.answer.Body)
}

// Answers makes each later publish get answer.
func (r *Replay) Answers(answer Response) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

// Received returns the bodies of the publishes the Replay was sent, in order.
func (r *Replay) Received() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]byte(nil), r.received...)
}
