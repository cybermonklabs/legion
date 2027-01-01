//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func EventFeedFrame(t *testing.T, client *SocketClient, what string) any {
	t.Helper()
	if client.database == nil {
		t.Fatalf("waiting for %s on a socket whose server's database no one named (servedBy)", what)
	}
	arrived := horizontest.WaitInProcess(t, what, client.Arrival(), client.database)
	if arrived.Ended {
		t.Fatalf("the socket ended (%v) waiting for %s", arrived.Err, what)
	}
	return DecodeSocketFrame(t, arrived.Data)
}

func EventFeedEvent(t *testing.T, client *SocketClient, sub string) core.LiveEventFrame {
	t.Helper()
	frame := EventFeedFrame(t, client, "an event of "+sub)
	event, ok := frame.(core.LiveEventFrame)
	if !ok || event.Sub != sub {
		t.Fatalf("frame = %+v, want an event of %s", frame, sub)
	}
	return event
}

func (c *SocketClient) ServedBy(database *store.Store) *SocketClient {
	c.database = database
	return c
}

func SubscribeEvents(t *testing.T, client *SocketClient, sub string, since *int64) int64 {
	t.Helper()
	SendEventsSubscribe(t, client, sub, since)
	return EventsStartID(t, client, sub)
}

func SubscribeEventsStart(t *testing.T, client *SocketClient, sub string, since *int64) access.LiveEventsStart {
	t.Helper()
	SendEventsSubscribe(t, client, sub, since)
	return EventsStart(t, client, sub)
}

func SendEventsSubscribe(t *testing.T, client *SocketClient, sub string, since *int64) {
	t.Helper()
	resume := ""
	if since != nil {
		resume = `{"since":"` + strconv.FormatInt(*since, 10) + `"}`
	}
	client.Send(t, LiveSubscribe(sub, EventsView(), resume))
}

func EventsStart(t *testing.T, client *SocketClient, sub string) access.LiveEventsStart {
	t.Helper()
	frame := EventFeedFrame(t, client, "the events_start of "+sub)
	start, ok := frame.(access.LiveEventsStart)
	if !ok || start.Sub != sub {
		t.Fatalf("the first frame of %s = %+v, want its events_start", sub, frame)
	}
	return start
}

func EventsStartID(t *testing.T, client *SocketClient, sub string) int64 {
	t.Helper()
	start := EventsStart(t, client, sub)
	id, err := strconv.ParseInt(start.Since, 10, 64)
	if err != nil {
		t.Fatalf("events_start.since = %q, not a decimal event id: %v", start.Since, err)
	}
	return id
}

func NextEvent(t *testing.T, client *SocketClient, sub string) (core.LiveEventFrame, apitest.FeedEvent) {
	t.Helper()
	frame := EventFeedEvent(t, client, sub)
	var event apitest.FeedEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil {
		t.Fatalf("decode the event of %s's frame %+v: %v", sub, frame, err)
	}
	if frame.ID != strconv.FormatInt(event.ID, 10) {
		t.Fatalf("%s's frame names id %q for event %d", sub, frame.ID, event.ID)
	}
	return frame, event
}

func NextEventID(t *testing.T, client *SocketClient, sub string) int64 {
	t.Helper()
	_, event := NextEvent(t, client, sub)
	return event.ID
}

func EventOfType(t *testing.T, client *SocketClient, sub, eventType string) (core.LiveEventFrame, apitest.FeedEvent) {
	t.Helper()
	for range access.MaxLiveReplayForTest {
		frame, event := NextEvent(t, client, sub)
		if event.Type == eventType {
			return frame, event
		}
	}
	t.Fatalf("no %s event reached %s", eventType, sub)
	return core.LiveEventFrame{}, apitest.FeedEvent{}
}

func CreatePlainIssue(t *testing.T, handler http.Handler, project string) string {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": "Issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

type GatedStream struct {
	Gate   chan struct{}
	Frames chan any
}

func NewGatedStream() *GatedStream {
	return &GatedStream{Gate: make(chan struct{}), Frames: make(chan any, 4096)}
}

func (stream *GatedStream) SendWait(ctx context.Context, frame any) error {
	select {
	case <-stream.Gate:
	case <-ctx.Done():
		return ctx.Err()
	}
	if queued, ok := frame.(core.QueuedLiveEventForTest); ok {
		frame = core.QueuedLiveEventWireForTest(&queued)
	}
	select {
	case stream.Frames <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (stream *GatedStream) Holds(string) bool { return false }

func (stream *GatedStream) Next(t *testing.T, what string) any {
	t.Helper()
	return testwait.Receive(t, what, stream.Frames)
}

func (stream *GatedStream) FeedNext(t *testing.T, database *store.Store, what string) any {
	t.Helper()
	return horizontest.WaitInProcess(t, what, stream.Frames, database)
}

func LiveFixtureEventFrame(t *testing.T) core.LiveEventFrame {
	t.Helper()
	pmdoc.SetBlockIDGenerator(func() string { return apitest.LiveFixtureBlockID })
	defer pmdoc.SetBlockIDGenerator(nil)
	event := apitest.LiveFixtureEvent()
	encoded, err := core.EncodeLiveEventForTest(event)
	if err != nil {
		t.Fatalf("encode the event frame: %v", err)
	}
	return access.LiveEventFrameForTest("events-1", events.RelayedEvent{Event: event, Encoded: encoded})
}
