//go:build natslive

// The NATS Services endpoints a client answers requests on (nats_service.go), against the in-process
// nats-server v2.15.1 packages/envoy/go.mod links. The catch-up service answers every one of its
// requests this way, and Verification checks of that service rely on it, so the file sits behind
// the natslive tag, and the envoy-go CI job runs the tests that tag adds to this package, their
// names read off the source by .github/scripts/go-tagged-tests.sh
// (.github/workflows/ci-job-envoy-go.yaml, "Test the container-backed NATS matrix (natslive)").

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// addService adds the service config names on client, stopped when the test ends.
func addService(t *testing.T, client *Client, config ServiceConfig) *Service {
	t.Helper()
	service, err := client.AddService(config)
	if err != nil {
		t.Fatalf("add the service %s: %v", config.Name, err)
	}
	t.Cleanup(func() { _ = service.Stop() })
	return service
}

// seenRequest is what a handler read of its request.
type seenRequest struct {
	subject, reply string
	data           []byte
	ctx            context.Context
}

// A service's endpoint hands each request on its subject to its handler, which reads the subject,
// the reply subject and the body and answers with a body and headers; an answer may be
// sent after the handler returns, from a goroutine of the handler's own; an answer may be a NATS
// Services error, its code and description in the error headers and its data as the body. The
// service answers NATS Services' discovery under its name, version and description, each endpoint
// on its subject in the service's queue group. Stop ends the handlers' context, and no request is
// answered after it.
func TestAServiceEndpointAnswersItsRequests(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client := serverClient(t, uri)
	service := addService(t, client, ServiceConfig{Name: "catchup", Version: "1.2.3", Description: "the catch-up service", QueueGroup: "catchup-replicas"})
	seen := make(chan seenRequest, 4)
	if err := service.AddEndpoint("echo", "svc.echo", func(ctx context.Context, request *ServiceRequest) {
		seen <- seenRequest{subject: request.Subject(), reply: request.Reply(), data: request.Data(), ctx: ctx}
		if err := request.Respond(append([]byte("echo: "), request.Data()...), map[string][]string{"Envoy-Answer": {"yes"}}); err != nil {
			t.Errorf("Respond: %v", err)
		}
	}); err != nil {
		t.Fatalf("add the endpoint echo: %v", err)
	}
	if err := service.AddEndpoint("later", "svc.later", func(_ context.Context, request *ServiceRequest) {
		returned := make(chan struct{})
		defer close(returned)
		go func() {
			<-returned
			if err := request.Respond([]byte("answered after the handler returned"), nil); err != nil {
				t.Errorf("Respond after the handler returned: %v", err)
			}
		}()
	}); err != nil {
		t.Fatalf("add the endpoint later: %v", err)
	}
	if err := service.AddEndpoint("refuse", "svc.refuse", func(_ context.Context, request *ServiceRequest) {
		if err := request.Error("400", "bad_request", []byte("why")); err != nil {
			t.Errorf("Error: %v", err)
		}
	}); err != nil {
		t.Fatalf("add the endpoint refuse: %v", err)
	}
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testwait.Context(t)

	answer, err := conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: "svc.echo", Header: nats.Header{"Envoy-Ask": {"1"}}, Data: []byte("ping")})
	if err != nil {
		t.Fatalf("request svc.echo: %v", err)
	}
	if string(answer.Data) != "echo: ping" || answer.Header.Get("Envoy-Answer") != "yes" {
		t.Errorf("svc.echo answered %q with %v, want \"echo: ping\" with Envoy-Answer yes", answer.Data, answer.Header)
	}
	request := testwait.Receive(t, "the request the handler read", seen)
	if request.subject != "svc.echo" || !strings.HasPrefix(request.reply, "_INBOX.") || string(request.data) != "ping" {
		t.Errorf("the handler read %+v, want svc.echo with an inbox reply and the body ping", request)
	}

	answer, err = conn.RequestWithContext(ctx, "svc.later", nil)
	if err != nil || string(answer.Data) != "answered after the handler returned" {
		t.Errorf("svc.later answered %v, %v; want the answer sent after the handler returned", answer, err)
	}

	answer, err = conn.RequestWithContext(ctx, "svc.refuse", nil)
	if err != nil {
		t.Fatalf("request svc.refuse: %v", err)
	}
	if answer.Header.Get(micro.ErrorCodeHeader) != "400" || answer.Header.Get(micro.ErrorHeader) != "bad_request" || string(answer.Data) != "why" {
		t.Errorf("svc.refuse answered %q with %v, want the error 400 bad_request with the body why", answer.Data, answer.Header)
	}

	answer, err = conn.RequestWithContext(ctx, "$SRV.INFO.catchup", nil)
	if err != nil {
		t.Fatalf("request the service's info: %v", err)
	}
	var info micro.Info
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		t.Fatalf("decode the service's info %s: %v", answer.Data, err)
	}
	if info.Name != "catchup" || info.Version != "1.2.3" || info.Description != "the catch-up service" || len(info.Endpoints) != 3 {
		t.Errorf("the service's info = %+v, want catchup 1.2.3, the catch-up service, three endpoints", info)
	}
	for _, endpoint := range info.Endpoints {
		if endpoint.QueueGroup != "catchup-replicas" || endpoint.Subject != "svc."+endpoint.Name {
			t.Errorf("the endpoint %+v, want svc.%s in the queue group catchup-replicas", endpoint, endpoint.Name)
		}
	}

	if request.ctx.Err() != nil {
		t.Fatalf("the handler's context ended before Stop: %v", request.ctx.Err())
	}
	if err := service.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if request.ctx.Err() == nil {
		t.Errorf("the handler's context did not end at Stop")
	}
	// The flush has the server take the service's unsubscriptions before the next request.
	if err := client.Flush(ctx); err != nil {
		t.Fatalf("flush the client: %v", err)
	}
	if _, err := conn.RequestWithContext(ctx, "svc.echo", []byte("after")); !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("a request after Stop = %v, want no responders", err)
	}
}

// An asynchronous error of one of a service's subscriptions, here the slow consumer an endpoint
// whose handler holds the subscription's delivery past its pending limit raises, is logged at ERROR
// with the client's logger (WithLogger), naming the service, the subject and the error.
func TestAServiceLogsAnAsynchronousSubscriptionErrorAtErrorWithTheClientsLogger(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	var logs logtest.Buffer
	client := serverClient(t, uri, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	service := addService(t, client, ServiceConfig{Name: "slow", Version: "1.0.0"})
	release := make(chan struct{})
	// Registered after the service's cleanup, so it runs first and lets the held handler return
	// before the service stops.
	t.Cleanup(func() { close(release) })
	if err := service.AddEndpoint("slow", "svc.slow", func(ctx context.Context, _ *ServiceRequest) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatalf("add the endpoint slow: %v", err)
	}
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	// nats.go holds up to 65,536 messages for a subscription whose delivery is held
	// (nats.DefaultSubPendingMsgsLimit), and drops past that as a slow consumer.
	for range nats.DefaultSubPendingMsgsLimit + 1024 {
		if err := conn.Publish("svc.slow", nil); err != nil {
			t.Fatalf("publish on svc.slow: %v", err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publishes: %v", err)
	}
	logtest.AwaitLogged(t, &logs, "the service's subscription error, logged at ERROR",
		`"level":"ERROR"`, `"msg":"envoy nats service subscription failed"`, `"service":"slow"`, `"subject":"svc.slow"`, "slow consumer")
}

// A service added on a connection whose grant subscribes its own pings alone, $SRV.PING.<name> and
// $SRV.PING.<name>.<id>, as catch-up's answering grant does, logs the server's refusals of its
// other discovery subscriptions, the bare PING and each form of INFO and STATS, once, at INFO,
// naming the service, and none of them at ERROR, and it answers its ping. Where its grant refuses
// its own named ping too, that refusal is still logged at ERROR. A later refusal of another
// subscription on the connection, logged at ERROR after the earlier ones, shows each has been
// logged.
func TestAServiceLogsItsRefusedDiscoverySubscriptionsOnceAtInfo(t *testing.T) {
	t.Parallel()
	const name = "granted"
	const asyncError = `"msg":"envoy nats async error"`
	for _, row := range []struct {
		name   string
		pings  []string
		errors int
	}{
		{"its own pings granted", []string{"$SRV.PING." + name, "$SRV.PING." + name + ".*"}, 1},
		{"its named ping refused", []string{"$SRV.PING." + name + ".*"}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{">"}},
				Subscribe: testnats.GrantRules{Allow: append([]string{"_INBOX.>"}, row.pings...)},
			}})
			var logs logtest.Buffer
			client := serverClient(t, server.URL(), WithEnvironment(testnats.SeedOnly(seed)), WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
			service := addService(t, client, ServiceConfig{Name: name, Version: "1.0.0"})
			if _, err := client.Connection().SubscribeSync("refused.after"); err != nil {
				t.Fatalf("subscribe to refused.after: %v", err)
			}
			if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the subscriptions: %v", err)
			}
			testwait.Until(t, "the refusal of refused.after to be logged after every earlier one", func() (string, bool) {
				return logs.String(), strings.Count(logs.Lines(asyncError), "\n") >= row.errors
			})
			if got := strings.Count(logs.Lines(asyncError), "\n"); got != row.errors {
				t.Errorf("the client logged %d asynchronous errors, want %d:\n%s", got, row.errors, logs.String())
			}
			refused := logs.Lines(`"msg":"envoy nats service discovery subscriptions refused"`)
			if strings.Count(refused, "\n") != 1 || !strings.Contains(refused, `"level":"INFO"`) || !strings.Contains(refused, `"service":"granted"`) {
				t.Errorf("the refused discovery subscriptions were logged as %q, want one INFO line naming the service:\n%s", refused, logs.String())
			}
			if row.errors != 1 {
				return
			}
			ids, err := serverClient(t, server.URL(), WithEnvironment(testnats.SeedOnly(seed))).PingService(testwait.Context(t), name, time.Second)
			if err != nil || !slices.Equal(ids, []string{service.ID()}) {
				t.Errorf("the ping of %s answered %v (%v), want the service's id %s", name, ids, err, service.ID())
			}
		})
	}
}

// An endpoint is not ready until its subscription is flushed on the connection that created the
// service. Holding that connection while the client holds another makes the flush fail within the
// client's request wait, rather than confirming the replacement connection or returning nil.
func TestAServiceEndpointWaitsForItsOriginalConnectionsFlush(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	client := serverClient(t, proxy.URL(), WithRequestWait(50*time.Millisecond))
	service := addService(t, client, ServiceConfig{Name: "held", Version: "1.0.0"})
	original := client.Connection()
	replacement := testnats.Connect(t, uri)
	t.Cleanup(replacement.Close)
	proxy.Freeze()
	t.Cleanup(proxy.Restore)
	client.mu.Lock()
	client.Conn = replacement
	client.mu.Unlock()
	t.Cleanup(func() {
		client.mu.Lock()
		client.Conn = original
		client.mu.Unlock()
	})

	_, err := runCall(func() (struct{}, error) {
		return struct{}{}, service.AddEndpoint("held", "svc.held", func(context.Context, *ServiceRequest) {})
	}).await(t, "the endpoint's unanswered flush to end within the request wait")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrReconnecting) ||
		!strings.Contains(err.Error(), "endpoint held on svc.held") {
		t.Fatalf("AddEndpoint while its original connection is held = %v, want the endpoint's flush deadline, not confirmation of the replacement connection", err)
	}
}

// A service's ID is the instance id NATS Services' discovery names it by: the id its answer to
// $SRV.PING.<name> carries, and its $SRV.INFO answer's. Two services of one name have two ids.
func TestAServiceReportsItsInstanceID(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	first := addService(t, serverClient(t, uri), ServiceConfig{Name: "catchup", Version: "1.0.0"})
	second := addService(t, serverClient(t, uri), ServiceConfig{Name: "catchup", Version: "1.0.0"})
	if first.ID() == "" || first.ID() == second.ID() {
		t.Fatalf("the two services' ids are %q and %q, want two ids that differ", first.ID(), second.ID())
	}
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testwait.Context(t)
	for _, discovery := range []string{"$SRV.PING.catchup.", "$SRV.INFO.catchup."} {
		answer, err := conn.RequestWithContext(ctx, discovery+first.ID(), nil)
		if err != nil {
			t.Fatalf("request %s%s: %v", discovery, first.ID(), err)
		}
		var named struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer.Data, &named); err != nil {
			t.Fatalf("decode the answer %s: %v", answer.Data, err)
		}
		if named.ID != first.ID() {
			t.Errorf("%s%s answered the id %q, want %q", discovery, first.ID(), named.ID, first.ID())
		}
	}
}

// PingService answers the instance id of each service of its name that answers its ping within the
// wait, each once and in sorted order: two services of the name are listed, a service of another
// name is not, and an instance that answers only after the wait has passed is left out.
func TestPingServiceAnswersEveryInstanceThatAnswersInTime(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	var want []string
	for range 2 {
		want = append(want, addService(t, serverClient(t, uri), ServiceConfig{Name: "catchup", Version: "1.0.0"}).ID())
	}
	slices.Sort(want)
	addService(t, serverClient(t, uri), ServiceConfig{Name: "other", Version: "1.0.0"})
	late := testnats.Connect(t, uri)
	t.Cleanup(late.Close)
	pinged := make(chan struct{})
	asked := make(chan struct{})
	lateAnswer, err := json.Marshal(micro.Ping{ServiceIdentity: micro.ServiceIdentity{Name: "catchup", ID: "late-instance", Version: "1.0.0"}, Type: micro.PingResponseType})
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	if _, err := late.Subscribe("$SRV.PING.catchup", func(msg *nats.Msg) {
		once.Do(func() { close(asked) })
		go func() {
			<-pinged
			_ = msg.Respond(lateAnswer)
		}()
	}); err != nil {
		t.Fatalf("subscribe the late instance: %v", err)
	}
	if err := late.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the late instance's subscription: %v", err)
	}

	client := serverClient(t, uri)
	ids, err := client.PingService(testwait.Context(t), "catchup", 500*time.Millisecond)
	close(pinged)
	if err != nil {
		t.Fatalf("PingService: %v", err)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("PingService answered %v, want the two instances of catchup %v, without the late one", ids, want)
	}
	testwait.Receive(t, "the late instance's ping, which it answers once PingService has returned", asked)
}
