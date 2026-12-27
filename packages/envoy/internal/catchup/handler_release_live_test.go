//go:build natslive

package catchup

import (
	"context"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// An endpoint's handler releases the admission of a request once: after the request is served and
// before its answer is sent, or as it ends where it owes no answer. A second release would free the
// place of the request that took it meanwhile.
func TestAHandlerReleasesItsAdmissionOnceBeforeItsAnswerIsSent(t *testing.T) {
	_, url := testnats.Start(t)
	conn, err := natsgo.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	requests := make(chan *bus.ServiceRequest, 1)
	if _, err := (&bus.Client{Conn: conn}).ServeQueue(testwait.Context(t), "handler.release", "handlers", func(_ context.Context, req *bus.ServiceRequest) { requests <- req }); err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest("handler.release", "handler.reply", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	received := testwait.Receive(t, "the request to reach its handler", requests)
	for _, row := range []struct {
		name string
		owed bool
		want []string
	}{
		{"an answer", true, []string{"serve", "release", "send"}},
		{"no answer owed", false, []string{"serve", "release"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var steps []string
			step := func(name string) { steps = append(steps, name) }
			a := answering[listenerwire.CatchupTextsRequest, listenerwire.CatchupTextsAnswer]{
				decode: func([]byte) (listenerwire.CatchupTextsRequest, error) {
					return listenerwire.CatchupTextsRequest{RequestID: "0123456789abcdef0123456789abcdef"}, nil
				},
				send: func(context.Context, bus.SubjectWrite) error {
					step("send")
					return nil
				},
				admit: func(*bus.ServiceRequest, listenerwire.CatchupTextsRequest) (func(), *listenerwire.CatchupRefusal) {
					return func() { step("release") }, nil
				},
			}
			serve := func(_ context.Context, _ *bus.ServiceRequest, request listenerwire.CatchupTextsRequest) (listenerwire.CatchupTextsAnswer, bool) {
				step("serve")
				return listenerwire.CatchupTextsAnswer{RequestID: request.RequestID, Refusal: badRequest()}, row.owed
			}
			if err := handler(&Service{}, a, serve)(testwait.Context(t), received); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(steps, row.want) {
				t.Errorf("the handler ran %v, want %v", steps, row.want)
			}
		})
	}
}
