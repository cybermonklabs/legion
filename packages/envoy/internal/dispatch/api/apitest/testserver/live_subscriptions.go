//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type FakeLiveKind struct {
	frames  int
	pad     int
	started chan *FakeLiveSubscription
}

func NewFakeLiveKind(frames, pad int) *FakeLiveKind {
	return &FakeLiveKind{frames: frames, pad: pad, started: make(chan *FakeLiveSubscription, 256)}
}

func (k *FakeLiveKind) Kind(resumes bool) api.LiveKindForTest {
	return *api.NewLiveKindForTest(api.LiveKindFieldsForTest{Resumes: resumes, Start: k.start})
}

func (k *FakeLiveKind) start(ctx context.Context, stream api.LiveStreamerForTest, sub string, view api.LiveView, resume *api.EventsLiveResume) (api.LiveSubscriptionForTest, *api.LiveError) {
	ctx, cancel := context.WithCancel(ctx)
	running := &FakeLiveSubscription{
		Sub: sub, View: view, Resume: resume, HoldsPerson: stream.Holds(model.ScopePerson), cancel: cancel,
		Done: make(chan struct{}), FirstQueued: make(chan struct{}), Goroutine: make(chan uint64, 1),
	}
	event := json.RawMessage(`{"pad":"` + strings.Repeat("x", k.pad) + `"}`)
	go func() {
		defer close(running.Done)
		running.Goroutine <- goroutinetest.ID()
		for n := 1; k.frames < 0 || n <= k.frames; n++ {
			if err := stream.SendWait(ctx, api.LiveEventFrame{Type: "event", Sub: sub, ID: strconv.Itoa(n), Event: event}); err != nil {
				running.Err = err
				return
			}
			running.Sent.Add(1)
			if n == 1 {
				close(running.FirstQueued)
			}
		}
		<-ctx.Done()
	}()
	k.started <- running
	return running, nil
}

func (k *FakeLiveKind) Next(t *testing.T, what string) *FakeLiveSubscription {
	t.Helper()
	return testwait.Receive(t, "a subscription started: "+what, k.started)
}

func (k *FakeLiveKind) None(t *testing.T, what string) {
	t.Helper()
	select {
	case running := <-k.started:
		t.Fatalf("%s: started %q", what, running.Sub)
	default:
	}
}

type FakeLiveSubscription struct {
	Sub         string
	View        api.LiveView
	Resume      *api.EventsLiveResume
	HoldsPerson bool
	cancel      context.CancelFunc
	Done        chan struct{}
	Err         error
	Sent        atomic.Int64
	Stops       atomic.Int32
	FirstQueued chan struct{}
	Goroutine   chan uint64
}

func (f *FakeLiveSubscription) Stop() {
	f.Stops.Add(1)
	f.cancel()
	<-f.Done
}

func (f *FakeLiveSubscription) Ended(t *testing.T) error {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("subscription %q to stop running", f.Sub), f.Done)
	return f.Err
}

func LiveSubscribe(sub string, view api.LiveView, resume string) api.LiveSubscribe {
	frame := api.LiveSubscribe{Type: "subscribe", Sub: sub, View: view}
	if resume != "" {
		frame.Resume = json.RawMessage(resume)
	}
	return frame
}

func EventsView() api.LiveView {
	return api.LiveView{DeliveryLiveView: api.DeliveryLiveView{Kind: api.LiveEventsViewForTest}}
}

func AgentView(session string) api.LiveView {
	return api.LiveView{DeliveryLiveView: api.DeliveryLiveView{Kind: api.LiveAgentViewForTest}, SessionID: &session}
}
