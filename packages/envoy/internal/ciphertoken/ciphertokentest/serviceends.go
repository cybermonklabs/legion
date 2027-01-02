package ciphertokentest

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
)

// ServiceEnds answers the broker's route that says whether a pod or a Google account has ended. Its zero value
// has ended nobody.
type ServiceEnds struct {
	mu    sync.Mutex
	ended map[string]time.Time
	asked []string
	write http.HandlerFunc
}

func serviceEndName(pod, account string) string { return "pod " + pod + " account " + account }

func (e *ServiceEnds) serves(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != cipherwire.ServiceEndsPath {
		return false
	}
	query := r.URL.Query()
	name := serviceEndName(query.Get(cipherwire.ServiceEndPod), query.Get(cipherwire.ServiceEndAccount))
	e.mu.Lock()
	e.asked = append(e.asked, r.URL.RawQuery)
	at, ended := e.ended[name]
	write := e.write
	e.mu.Unlock()
	if write != nil {
		write(w, r)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cipherwire.ServiceEnd{Ended: ended, EndedAt: at})
	return true
}

func (e *ServiceEnds) end(name string, at time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ended == nil {
		e.ended = map[string]time.Time{}
	}
	e.ended[name] = at.UTC()
}

// EndPod ends the pod of the uid pod.
func (e *ServiceEnds) EndPod(pod string) { e.end(serviceEndName(pod, ""), time.Now()) }

// EndAccount ends each token that Google issued to the account at address by at.
func (e *ServiceEnds) EndAccount(address string, at time.Time) {
	e.end(serviceEndName("", address), at)
}

// AnswersServiceEnds makes write answer each later question whether a service has ended; nil answers it from the
// ends again.
func (e *ServiceEnds) AnswersServiceEnds(write http.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.write = write
}

// ServiceEndQuestions is the query of each question whether a service has ended, in their order.
func (e *ServiceEnds) ServiceEndQuestions() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string{}, e.asked...)
}
