package workers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
)

type pubsubServer struct {
	mu       sync.Mutex
	messages []*pubsub.ReceivedMessage
	pulls    int
	acked    []string
}

func (s *pubsubServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const sub = "/v1/projects/proj-a/subscriptions/actor-crashes"
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case sub + ":pull":
		s.pulls++
		response := &pubsub.PullResponse{}
		if s.pulls == 1 {
			response.ReceivedMessages = s.messages
		} else {
			time.Sleep(20 * time.Millisecond)
		}
		_ = json.NewEncoder(w).Encode(response)
	case sub + ":acknowledge":
		var request pubsub.AcknowledgeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.acked = append(s.acked, request.AckIds...)
		_, _ = w.Write([]byte("{}"))
	default:
		http.NotFound(w, r)
	}
}

func (s *pubsubServer) state() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pulls, slices.Sorted(slices.Values(s.acked))
}

func entry(t *testing.T, ackID string, value any) *pubsub.ReceivedMessage {
	t.Helper()
	data, ok := value.(string)
	if !ok {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		data = base64.StdEncoding.EncodeToString(raw)
	}
	return &pubsub.ReceivedMessage{AckId: ackID, Message: &pubsub.PubsubMessage{MessageId: ackID, Data: data}}
}

// ReadCrashes gives the runtime each crash event of an actor, from the entry's labels or its JSON
// payload, with the entry's time and operation, and acknowledges it once the runtime took it or
// could not confirm the old worker's stop. It acknowledges a record of another state and a message
// that is no log entry unread, and leaves a crash that the runtime failed to take to come again.
func TestReadCrashesGivesTheRuntimeEachCrashEventAndAcknowledgesWhatItTook(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 21, 30, 0, 0, time.UTC)
	server := &pubsubServer{messages: []*pubsub.ReceivedMessage{
		entry(t, "a-crash", map[string]any{"timestamp": at, "labels": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": "uid-a", "ate.actor.operation.name": "ResumeActor"}}),
		entry(t, "b-running", map[string]any{"timestamp": at, "labels": map[string]string{"ate.actor.state": "running", "ate.actor.uid": "uid-b"}}),
		entry(t, "c-unconfirmed", map[string]any{"jsonPayload": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": "uid-c"}}),
		entry(t, "d-failed", map[string]any{"labels": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": "uid-d"}}),
		entry(t, "e-garbage", "not base64 !"),
		entry(t, "f-no-uid", map[string]any{"labels": map[string]string{"ate.actor.state": "crashed"}}),
	}}
	srv := httptest.NewServer(server)
	t.Cleanup(srv.Close)
	service, err := pubsub.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication(), option.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	events := &eventLog{answer: map[string]error{
		"uid-c": fmt.Errorf("recover: %w", actors.ErrStopUnconfirmed),
		"uid-d": errors.New("the owner store did not take the write"),
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ReadCrashes(ctx, service, "projects/proj-a/subscriptions/actor-crashes", events, quiet())
	}()
	until(t, "a second pull after the acknowledgement", func() bool {
		pulls, acked := server.state()
		return pulls >= 2 && len(acked) > 0
	})
	cancel()
	<-done
	_, acked := server.state()
	if want := []string{"a-crash", "b-running", "c-unconfirmed", "e-garbage", "f-no-uid"}; !slices.Equal(acked, want) {
		t.Fatalf("acknowledged %q, want %q", acked, want)
	}
	events.mu.Lock()
	defer events.mu.Unlock()
	if want := []string{"uid-a|ResumeActor", "uid-c|", "uid-d|"}; !slices.Equal(events.crashed, want) {
		t.Fatalf("ActorCrashed calls = %q, want %q", events.crashed, want)
	}
	if !events.at[0].Equal(at) || !events.at[1].IsZero() {
		t.Fatalf("the crash times are %v, want %s and none", events.at, at)
	}
}
