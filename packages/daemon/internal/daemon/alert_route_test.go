package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
)

type pubsubStandin struct {
	mu       sync.Mutex
	attempts int
	messages []map[string]string
}

func (a *pubsubStandin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts++
	var request struct {
		Messages []struct {
			Data string `json:"data"`
		} `json:"messages"`
	}
	body, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(body, &request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, message := range request.Messages {
		data, _ := base64.StdEncoding.DecodeString(message.Data)
		var notification map[string]string
		if err := json.Unmarshal(data, &notification); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.messages = append(a.messages, notification)
	}
	_, _ = w.Write([]byte(`{"messageIds":["1"]}`))
}

func (a *pubsubStandin) state() (int, []map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts, append([]map[string]string(nil), a.messages...)
}

func alertRouteTo(t *testing.T, logged *bytes.Buffer, topic *pubsubStandin) *alertline.Route {
	t.Helper()
	server := httptest.NewServer(topic)
	t.Cleanup(server.Close)
	route, err := alertline.NewRoute(context.Background(), slog.New(slog.NewJSONHandler(logged, nil)), "LEGION",
		"projects/scratch-project/topics/alerts-to-slack", option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	return route
}

func TestTheAlertRouteTakesItsTopicFromTheEnvironment(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	t.Setenv(alertline.TopicVariable, "")
	route, err := alertRouteFromEnvironment(context.Background(), logger, "LEGION")
	if err != nil || route.Topic() != "" {
		t.Fatalf("with %s unset the route is %v with topic %q, want a route with none", alertline.TopicVariable, err, route.Topic())
	}
	t.Setenv(alertline.TopicVariable, "projects/scratch-project/topics/alerts-to-slack")
	route, err = alertRouteFromEnvironment(context.Background(), logger, "LEGION", option.WithoutAuthentication())
	if err != nil || route.Topic() != "projects/scratch-project/topics/alerts-to-slack" {
		t.Fatalf("with %s set the route is %v with topic %q, want that topic", alertline.TopicVariable, err, route.Topic())
	}
	t.Setenv(alertline.TopicVariable, "alerts-to-slack")
	if _, err := alertRouteFromEnvironment(context.Background(), logger, "LEGION"); err == nil ||
		!strings.Contains(err.Error(), alertline.TopicVariable) {
		t.Fatalf("with %s naming no topic the route = %v, want a refusal naming the variable", alertline.TopicVariable, err)
	}
}
