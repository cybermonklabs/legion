//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type contextBoundSubscription struct{ done chan struct{} }

func (s *contextBoundSubscription) stop() { <-s.done }

// Every way a socket ends, the page's close and the server's 4001 among them, ends the context its
// subscriptions run on before the socket waits for them, so a subscription that ends on that
// context alone ends, and the socket's handler returns.
func TestASubscriptionsContextEndsWhenItsSocketEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, rig *liveSocketRig, client *socketClient){
		"the page closes it": func(t *testing.T, _ *liveSocketRig, client *socketClient) {
			closing := gws.FormatCloseMessage(gws.CloseGoingAway, "")
			if err := client.conn.WriteControl(gws.CloseMessage, closing, time.Time{}); err != nil {
				t.Fatalf("the page's close: %v", err)
			}
		},
		"the rotate hook closes it": func(t *testing.T, rig *liveSocketRig, _ *socketClient) {
			if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/live/_test/rotate", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("POST /api/v1/live/_test/rotate: status=%d body=%s", response.Code, response.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			started := make(chan *contextBoundSubscription, 1)
			release := make(chan struct{})
			bound := liveKind{resumes: true, start: func(ctx context.Context, _ liveStreamer, _ string, _ LiveView, _ *EventsLiveResume) (liveSubscription, *LiveError) {
				running := &contextBoundSubscription{done: make(chan struct{})}
				go func() {
					defer close(running.done)
					select {
					case <-ctx.Done():
					case <-release:
					}
				}()
				started <- running
				return running, nil
			}}
			rig := newLiveSocketRig(t, testServerOptions{testHooks: true, liveKinds: map[string]liveKind{liveEventsView: bound}}, nil)
			testcleanup.Add(t, func() { close(release) })
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.send(t, liveSubscribe("e", eventsView(), ""))
			testwait.Receive(t, "the events subscription's start", started)

			end(t, rig, client)
			returned := make(chan struct{})
			go func() {
				rig.served.liveSockets.wait()
				close(returned)
			}()
			testwait.Receive(t, "the socket's handler to return once the socket ended: its subscription's context ends, so its stop returns", returned)
		})
	}
}
