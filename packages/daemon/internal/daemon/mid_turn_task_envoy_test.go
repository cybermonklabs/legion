//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// Keep the listener and its observation point real without relying on a daemon that knows how
// to publish a task. The recorder never creates a task or substitutes a publish receipt.
type paneEnvoy struct {
	url, listener, natsURL string
	mu                     sync.Mutex
	tasks                  []paneTask
}

type paneTask struct {
	Claim               claim.Token
	Message, DeliveryID string
	Replaces            string `json:"replaces"`
	Holder              string `json:"holder"`
	EventID             string `json:"event_id"`
	Duplicate           bool   `json:"duplicate"`
	Status              int
	At                  time.Time
}

func startPaneEnvoy(t *testing.T, logs string, notices *noticeListener) *paneEnvoy {
	t.Helper()
	nats := startSessionsNATS(t, logs)
	e := &paneEnvoy{natsURL: nats, listener: startSessionsListener(t, logs, nats)}
	client := &http.Client{Timeout: 30 * time.Second}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			notices.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var publish listenerPublish
		var payload struct {
			DeliveryID string `json:"delivery_id"`
			Replaces   string `json:"replaces"`
		}
		if json.Unmarshal(body, &publish) != nil || !strings.HasPrefix(publish.Topic, notify.RoleTopicPrefix) ||
			json.Unmarshal([]byte(publish.Payload), &payload) != nil || payload.DeliveryID == "" {
			req.Body = io.NopCloser(bytes.NewReader(body))
			notices.ServeHTTP(w, req)
			return
		}
		task := paneTask{
			Claim: claim.Token(strings.TrimPrefix(publish.Topic, notify.RoleTopicPrefix)), Message: publish.Message,
			DeliveryID: payload.DeliveryID, Replaces: payload.Replaces, At: time.Now(),
		}
		defer func() {
			e.mu.Lock()
			e.tasks = append(e.tasks, task)
			e.mu.Unlock()
		}()
		forward, err := http.NewRequestWithContext(req.Context(), req.Method, e.listener+req.URL.Path, bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		forward.Header.Set("Content-Type", "application/json")
		response, err := client.Do(forward)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		task.Status = response.StatusCode
		if task.Status == http.StatusOK {
			_ = json.Unmarshal(answer, &task)
		}
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(answer)
	}))
	t.Cleanup(front.Close)
	e.url = front.URL
	return e
}

func (e *paneEnvoy) tasksTo(token claim.Token) []paneTask {
	e.mu.Lock()
	defer e.mu.Unlock()
	var tasks []paneTask
	for _, task := range e.tasks {
		if task.Claim == token {
			tasks = append(tasks, task)
		}
	}
	return tasks
}
