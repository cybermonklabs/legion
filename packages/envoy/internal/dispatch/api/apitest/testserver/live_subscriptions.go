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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type FakeLiveKind struct {
	frames  int
	pad     int
	started chan *FakeLiveSubscription
}

func NewFakeLiveKind(frames, pad int) *FakeLiveKind {
	return &FakeLiveKind{frames: frames, pad: pad, started: make(chan *FakeLiveSubscription, 256)}
}

func (k *FakeLiveKind) Kind(resumes bool) core.LiveKindForTest {
	return *core.NewLiveKindForTest(core.LiveKindFieldsForTest{Resumes: resumes, Start: k.start})
}

func (k *FakeLiveKind) start(ctx context.Context, stream core.LiveStreamerForTest, sub string, view core.LiveView, resume *core.EventsLiveResume) (core.LiveSubscriptionForTest, *dispatchwire.LiveError) {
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
			if err := stream.SendWait(ctx, core.LiveEventFrame{Type: "event", Sub: sub, ID: strconv.Itoa(n), Event: event}); err != nil {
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
	View        core.LiveView
	Resume      *core.EventsLiveResume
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

func LiveSubscribe(sub string, view core.LiveView, resume string) access.LiveSubscribe {
	frame := access.LiveSubscribe{Type: "subscribe", Sub: sub, View: view}
	if resume != "" {
		frame.Resume = json.RawMessage(resume)
	}
	return frame
}

func EventsView() core.LiveView {
	return core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveEventsViewForTest}}
}

func AgentView(session string) core.LiveView {
	return core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveAgentViewForTest}, SessionID: &session}
}
