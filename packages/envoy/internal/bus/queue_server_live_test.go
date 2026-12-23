//go:build natslive

package bus

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// queueAnswer is what a request to a queue server came to: its answer, or why it has none.
type queueAnswer struct {
	msg *nats.Msg
	err error
}

// requestLater sends data on subject from conn on a goroutine of its own, and returns the channel
// its answer comes on.
func requestLater(t *testing.T, conn *nats.Conn, subject string, data []byte) <-chan queueAnswer {
	t.Helper()
	answers := make(chan queueAnswer, 1)
	ctx := testwait.Context(t)
	go func() {
		msg, err := conn.RequestWithContext(ctx, subject, data)
		answers <- queueAnswer{msg: msg, err: err}
	}()
	return answers
}

// A queue server hands each request on its subject to its handler, under the context ServeQueue
// was given, and the handler answers it as an endpoint's request is answered: a body with headers,
// or a NATS Services error in micro's headers. Drain stops delivery: once it returns, a request
// gets no responder, while a request the server delivered before it, held behind a handler that
// has not returned, is still handed to the handler and answered, under a context Drain did not end.
func TestAQueueServerDrainStopsDelivery(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client := serverClient(t, uri)
	served, stopServing := context.WithCancel(context.Background())
	t.Cleanup(stopServing)
	seen := make(chan seenRequest, 8)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	server, err := client.ServeQueue(served, "svc.read", "readers", func(ctx context.Context, request *ServiceRequest) {
		seen <- seenRequest{subject: request.Subject(), reply: request.Reply(), data: request.Data(), ctx: ctx}
		var err error
		switch string(request.Data()) {
		case "refuse":
			err = request.Error("400", "bad_request", []byte("why"))
		case "hold":
			<-release
			fallthrough
		default:
			err = request.Respond(append([]byte("read: "), request.Data()...), map[string][]string{"Envoy-Answer": {"yes"}})
		}
		if err != nil {
			t.Errorf("answer %q: %v", request.Data(), err)
		}
	})
	if err != nil {
		t.Fatalf("ServeQueue: %v", err)
	}
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testwait.Context(t)

	answer, err := conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: "svc.read", Data: []byte("ping")})
	if err != nil {
		t.Fatalf("request svc.read: %v", err)
	}
	if string(answer.Data) != "read: ping" || answer.Header.Get("Envoy-Answer") != "yes" {
		t.Errorf("svc.read answered %q with %v, want \"read: ping\" with Envoy-Answer yes", answer.Data, answer.Header)
	}
	request := testwait.Receive(t, "the request the handler read", seen)
	if request.subject != "svc.read" || !strings.HasPrefix(request.reply, "_INBOX.") || string(request.data) != "ping" || request.ctx != served {
		t.Errorf("the handler read %+v, want svc.read with an inbox reply and the body ping, under ServeQueue's context", request)
	}

	answer, err = conn.RequestWithContext(ctx, "svc.read", []byte("refuse"))
	if err != nil {
		t.Fatalf("request svc.read to refuse: %v", err)
	}
	if answer.Header.Get(micro.ErrorCodeHeader) != "400" || answer.Header.Get(micro.ErrorHeader) != "bad_request" || string(answer.Data) != "why" {
		t.Errorf("the refusal answered %q with %v, want the error 400 bad_request with the body why", answer.Data, answer.Header)
	}
	testwait.Receive(t, "the refused request", seen)

	held := requestLater(t, conn, "svc.read", []byte("hold"))
	testwait.Receive(t, "the held request at its handler", seen)
	// The subscription hands its requests over one at a time, so this one waits behind the held
	// handler once the server has delivered it. nats.go counts a request as pending until its
	// handler returns, so the held one counts too.
	pending := requestLater(t, conn, "svc.read", []byte("pending"))
	testwait.Until(t, "the pending request to reach the queue server's connection", func() (int, bool) {
		n, _, err := server.sub.Pending()
		if err != nil {
			t.Fatalf("the subscription's pending count: %v", err)
		}
		return n, n == 2
	})

	if err := server.Drain(); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	close(release)
	for name, answers := range map[string]<-chan queueAnswer{"hold": held, "pending": pending} {
		got := testwait.Receive(t, "the answer to the "+name+" request", answers)
		if got.err != nil || string(got.msg.Data) != "read: "+name {
			t.Errorf("the %s request delivered before Drain was answered %v (%v), want \"read: %s\"", name, got.msg, got.err, name)
		}
	}
	after := testwait.Receive(t, "the pending request at its handler", seen)
	if string(after.data) != "pending" || after.ctx.Err() != nil {
		t.Errorf("after Drain the handler read %q under a context ended with %v, want the pending request under ServeQueue's context, still live", after.data, after.ctx.Err())
	}
	if answer, err := conn.RequestWithContext(ctx, "svc.read", []byte("after")); !errors.Is(err, nats.ErrNoResponders) {
		var body []byte
		if answer != nil {
			body = answer.Data
		}
		t.Errorf("a request after Drain was answered %q (%v), want no responder", body, err)
	}
}
