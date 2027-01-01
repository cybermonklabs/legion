package githubtest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// HubDelivery records a completed webhook with its attempt count and final response.
// At is the start of the last attempt. Status is zero when it got no HTTP response.
type HubDelivery struct {
	At                time.Time
	Event, Action, ID string
	Payload           []byte
	Attempts          int
	Status            int
	Error             string
}

type hubPendingDelivery struct {
	HubDelivery
	url, secret string
}

// Deliveries returns one record per completed webhook in send order.
// A delivery that exhausts retries stops the queue.
func (h *Hub) Deliveries() []HubDelivery {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Clone(h.deliveries)
	for i := range out {
		out[i].Payload = slices.Clone(out[i].Payload)
	}
	return out
}

// WebhookState reports the first delivery the receiver never accepted, without its
// payload, and how many deliveries are queued or being sent. A failed delivery stops
// the queue, so no later delivery is sent.
func (h *Hub) WebhookState() (failed *HubDelivery, unsent int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, delivery := range h.deliveries {
		if delivery.Status < 200 || delivery.Status >= 300 || delivery.Error != "" {
			delivery.Payload = nil
			failed = &delivery
			break
		}
	}
	unsent = len(h.pending)
	if h.sending {
		unsent++
	}
	return failed, unsent
}

func (h *Hub) pullHook(g *hubRepository, pull PullRequest, action, actor, before string) {
	extra := map[string]any{}
	if before != "" {
		extra["before"], extra["after"] = before, pull.headSHA
	}
	h.emitPull(g, pull, action, actor, extra)
}

func (h *Hub) emitPull(g *hubRepository, pull PullRequest, action, actor string, extra map[string]any) {
	if h.spec.WebhookURL == "" {
		return
	}
	extra["number"], extra["pull_request"] = pull.Number, g.pullResource(pull)
	h.emit(g, "pull_request", action, actor, extra)
}

func (h *Hub) emit(g *hubRepository, event, action, actor string, payload map[string]any) {
	if h.spec.WebhookURL == "" {
		return
	}
	payload["action"], payload["repository"], payload["sender"] = action, g.metadata(), hubUser(actor)
	if id := h.spec.Installations[strings.ToLower(g.owner)]; id != 0 {
		payload["installation"] = map[string]int64{"id": id}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		h.deliveries = append(h.deliveries, HubDelivery{At: time.Now().UTC(), Event: event, Action: action, Error: err.Error()})
		return
	}
	h.pending = append(h.pending, hubPendingDelivery{
		HubDelivery: HubDelivery{Event: event, Action: action, ID: uuid.NewString(), Payload: body},
		url:         h.spec.WebhookURL, secret: h.spec.WebhookSecret,
	})
	h.webhookCond.Signal()
}

func (h *Hub) sendWebhooks() {
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		h.mu.Lock()
		for len(h.pending) == 0 && !h.closed {
			h.webhookCond.Wait()
		}
		if len(h.pending) == 0 {
			h.mu.Unlock()
			return
		}
		next := h.pending[0]
		h.pending[0] = hubPendingDelivery{}
		h.pending = h.pending[1:]
		h.sending = true
		h.mu.Unlock()
		accepted := next.deliverWithRetry(client)
		h.mu.Lock()
		h.deliveries = append(h.deliveries, next.HubDelivery)
		h.sending = false
		h.mu.Unlock()
		if !accepted {
			return
		}
	}
}

func (delivery *hubPendingDelivery) deliverWithRetry(client *http.Client) bool {
	const attempts = 8
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	delay := 100 * time.Millisecond
	for n := 1; n <= attempts; n++ {
		delivery.At = time.Now().UTC()
		delivery.Status, delivery.Error = delivery.send(ctx, client)
		delivery.Attempts = n
		if delivery.Status >= 200 && delivery.Status < 300 && delivery.Error == "" {
			return true
		}
		if n == attempts {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay = min(2*delay, 4*time.Second)
	}
	return false
}

func (delivery hubPendingDelivery) send(ctx context.Context, client *http.Client) (int, string) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, delivery.url, bytes.NewReader(delivery.Payload))
	if err != nil {
		return 0, err.Error()
	}
	mac := hmac.New(sha256.New, []byte(delivery.secret))
	mac.Write(delivery.Payload)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "GitHub-Hookshot/fixture")
	request.Header.Set("X-GitHub-Event", delivery.Event)
	request.Header.Set("X-GitHub-Delivery", delivery.ID)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := client.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		return response.StatusCode, err.Error()
	}
	return response.StatusCode, ""
}
