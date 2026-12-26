//go:build natslive

package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAServiceReplyGateRefusesCancelledAnswersButNotHealthyDrain(t *testing.T) {
	t.Parallel()
	for _, refusal := range []bool{false, true} {
		for _, errorReply := range []bool{false, true} {
			name := "healthy drain"
			if refusal {
				name = "bad record"
			}
			if errorReply {
				name += " error"
			}
			t.Run(name, func(t *testing.T) {
				uri := testnats.URL(t)
				client := serverClient(t, uri)
				var closed atomic.Bool
				held := errors.New("the record form refuses replies")
				service := addService(t, client, ServiceConfig{Name: "replygate", Version: "1.0.0", ReplyGate: func() error {
					if closed.Load() {
						return held
					}
					return nil
				}})
				entered := make(chan context.Context, 1)
				release := make(chan struct{})
				returned := make(chan error, 1)
				if err := service.AddEndpoint("reply", "gate.reply", func(ctx context.Context, req *ServiceRequest) {
					entered <- ctx
					go func() {
						<-release
						if errorReply {
							returned <- req.Error("400", "bad_request", nil)
						} else {
							returned <- req.Respond([]byte("drained"), nil)
						}
					}()
				}); err != nil {
					t.Fatal(err)
				}
				requester := testnats.Connect(t, uri)
				t.Cleanup(requester.Close)
				answers, err := requester.SubscribeSync("gate.answers")
				if err != nil {
					t.Fatal(err)
				}
				if err := requester.PublishRequest("gate.reply", "gate.answers", nil); err != nil {
					t.Fatal(err)
				}
				handlerCtx := testwait.Receive(t, "the admitted handler", entered)
				closed.Store(refusal)
				if err := service.Stop(); err != nil {
					t.Fatal(err)
				}
				if handlerCtx.Err() == nil {
					t.Fatal("the stopped endpoint's handler was not cancelled")
				}
				close(release)
				err = testwait.Receive(t, "the direct reply's result", returned)
				if refusal && !errors.Is(err, held) || !refusal && err != nil {
					t.Fatalf("the reply answered %v, refusal %t", err, refusal)
				}
				if refusal {
					if err := client.Send(SubjectWrite{Subject: "gate.answers", Data: []byte("marker")}); err != nil {
						t.Fatal(err)
					}
				}
				if err := client.Flush(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
				msg, err := answers.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("read on the reply subject: %v", err)
				}
				if refusal && string(msg.Data) != "marker" {
					t.Fatalf("a refused reply reached the requester before the marker: %q (%v)", msg.Data, msg.Header)
				}
			})
		}
	}
}
