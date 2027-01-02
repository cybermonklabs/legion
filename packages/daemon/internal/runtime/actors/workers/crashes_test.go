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
// payload, with the entry's time and operation, and acknowledges it once the runtime took it. It
// acknowledges a record of another state and a message that is no log entry unread, and leaves a
// crash that the runtime holds for a transition, or failed to take, to come again.
func TestReadCrashesGivesTheRuntimeEachCrashEventAndAcknowledgesWhatItTook(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 21, 30, 0, 0, time.UTC)
	server := &pubsubServer{messages: []*pubsub.ReceivedMessage{
		entry(t, "a-crash", map[string]any{"timestamp": at, "labels": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": "uid-a", "ate.actor.operation.name": "ResumeActor"}}),
		entry(t, "b-running", map[string]any{"timestamp": at, "labels": map[string]string{"ate.actor.state": "running", "ate.actor.uid": "uid-b"}}),
		entry(t, "c-held", map[string]any{"jsonPayload": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": "uid-c"}}),
		entry(t, "d-failed", map[string]any{"labels": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": "uid-d"}}),
		entry(t, "e-garbage", "not base64 !"),
		entry(t, "f-no-uid", map[string]any{"labels": map[string]string{"ate.actor.state": "crashed"}}),
	}}
	service := serve(t, server)
	events := &eventLog{answer: map[string]error{
		"uid-c": fmt.Errorf("crash event: %w", actors.ErrCrashHeld),
		"uid-d": errors.New("the owner store did not take the write"),
	}}
	read(t, service, events, func() bool {
		pulls, acked := server.state()
		return pulls >= 2 && len(acked) >= 4
	})
	_, acked := server.state()
	if want := []string{"a-crash", "b-running", "e-garbage", "f-no-uid"}; !slices.Equal(acked, want) {
		t.Fatalf("acknowledged %q, want %q", acked, want)
	}
	events.mu.Lock()
	defer events.mu.Unlock()
	if got, want := slices.Sorted(slices.Values(events.crashed)), []string{"uid-a|ResumeActor", "uid-c|", "uid-d|"}; !slices.Equal(got, want) {
		t.Fatalf("ActorCrashed calls = %q, want %q", got, want)
	}
	for i, call := range events.crashed {
		if wantAt := call == "uid-a|ResumeActor"; events.at[i].Equal(at) != wantAt || !wantAt && !events.at[i].IsZero() {
			t.Fatalf("the crash %s came with the time %v", call, events.at[i])
		}
	}
}

// A crash event whose actor the runtime holds up holds up no other actor's crash event and no
// later pull: ReadCrashes acknowledges the other event, and pulls again, while the first is held,
// and acknowledges the first once the runtime takes it.
func TestReadCrashesTakesOtherActorsWhileOneIsHeld(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 21, 30, 0, 0, time.UTC)
	crash := func(ackID, uid string) *pubsub.ReceivedMessage {
		return entry(t, ackID, map[string]any{"timestamp": at, "labels": map[string]string{"ate.actor.state": "crashed", "ate.actor.uid": uid}})
	}
	server := &pubsubServer{messages: []*pubsub.ReceivedMessage{crash("a-held", "uid-a"), crash("b-free", "uid-b")}}
	service := serve(t, server)
	release := make(chan struct{})
	events := &eventLog{hold: map[string]chan struct{}{"uid-a": release}}
	var held []string
	read(t, service, events, func() bool {
		pulls, acked := server.state()
		if held == nil && pulls >= 3 && slices.Equal(acked, []string{"b-free"}) {
			held = acked
			close(release)
		}
		return held != nil && slices.Equal(acked, []string{"a-held", "b-free"})
	})
	if !slices.Equal(held, []string{"b-free"}) {
		t.Fatalf("while uid-a was held, the acknowledged events were %q, want only b-free", held)
	}
}

func serve(t *testing.T, server *pubsubServer) *pubsub.Service {
	t.Helper()
	srv := httptest.NewServer(server)
	t.Cleanup(srv.Close)
	service, err := pubsub.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication(), option.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func read(t *testing.T, service *pubsub.Service, events *eventLog, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ReadCrashes(ctx, service, "projects/proj-a/subscriptions/actor-crashes", events, quiet())
	}()
	until(t, "the pulls and acknowledgements", done)
	cancel()
	<-stopped
}
