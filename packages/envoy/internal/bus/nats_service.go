// NATS Services endpoints a service answers requests on: AddService adds a service, built on
// nats.go's micro package, on the client's connection, AddEndpoint adds an endpoint to it, and Stop
// ends it. ServeQueue takes requests on a queue subscription of its own instead, which Drain ends,
// for a subject whose subscriptions a service adds and drains one by one. The catch-up service
// answers every one of its requests one of these two ways. A handler is handed a ServiceRequest,
// which holds the request and answers it, and sees no type of nats.go's.

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
)

// ErrPingRefused is PingService's refusal by the server: of the subscription of its reply inbox,
// which the client's inbox prefix names (WithInboxPrefix), or of the publish of its ping. It wraps
// the server's own text, which names the subject it refused.
var ErrPingRefused = errors.New("bus: the server refused the ping's reply inbox or its publish")

// ServiceConfig names a service: its name and version (a semantic version), which NATS Services'
// discovery requests answer, its description, and the queue group each of its endpoints
// subscribes in, so the replicas of one service share its requests (micro's default group where it
// is empty).
type ServiceConfig struct {
	Name, Version, Description, QueueGroup string
	// ReplyGate is the in-memory permission checked immediately before Respond or Error hands
	// an answer to nats.go. It must not wait or read a connection. Stop alone does not refuse an
	// admitted answer, so healthy drains still answer under cancelled handler contexts.
	ReplyGate func() error
}

// Service is a NATS service AddService added, until Stop.
type Service struct {
	service micro.Service
	client  *Client
	// conn is the connection that owns the service's subscriptions, never a replacement.
	conn *nats.Conn
	// ctx is the context every handler of the service runs under, which Stop ends.
	ctx       context.Context
	cancel    context.CancelFunc
	replyGate func() error
	mu        sync.Mutex
	stopped   bool
}

// ServiceRequest is one request an endpoint or a queue server received, with its answer. Respond
// and Error may be called after the handler returns, by a goroutine the service runs. An endpoint's
// request holds micro's request, and a queue server's the message itself (msg), which it answers
// in the same form.
type ServiceRequest struct {
	request   micro.Request
	msg       *nats.Msg
	replyGate func() error
}

// QueueServer is a queue subscription ServeQueue made, until Drain.
type QueueServer struct {
	client *Client
	conn   *nats.Conn
	sub    *nats.Subscription
}

// AddService adds the NATS service config names on the client's connection (micro.AddService),
// which subscribes NATS Services' discovery requests, PING, INFO and STATS, each for every service,
// for config's name and for the service's instance id. An asynchronous error nats.go hands one of
// the service's subscriptions, such as a slow consumer's, is logged at ERROR with the client's
// logger (WithLogger), naming the service, the subject and the error. nats.go hands a subscription
// the server refused to no subscription but to the connection's error handler, where the client
// logs it at ERROR; the refused discovery subscriptions other than the service's two own pings, the
// bare PING and each form of INFO and STATS, which a grant that keeps the service's pings alone
// refuses, are logged once at INFO instead, naming the service and the first subject
// (withoutDiscoveryRefusals). A name or version micro refuses is its error. The service lives on
// the connection it was added on: a connection that closes stops it.
func (c *Client) AddService(config ServiceConfig) (*Service, error) {
	conn, err := c.liveConnection()
	if err != nil {
		return nil, fmt.Errorf("bus: add the NATS service %s: %w", config.Name, err)
	}
	logger := c.log()
	conn.SetErrorHandler(withoutDiscoveryRefusals(config.Name, logger, conn.ErrorHandler()))
	service, err := micro.AddService(conn, micro.Config{
		Name:        config.Name,
		Version:     config.Version,
		Description: config.Description,
		QueueGroup:  config.QueueGroup,
		ErrorHandler: func(_ micro.Service, failure *micro.NATSError) {
			logger.Error("envoy nats service subscription failed",
				slog.String("service", config.Name),
				slog.String("subject", failure.Subject),
				slog.String("error", failure.Description))
		},
	})
	if err != nil {
		return nil, fmt.Errorf("bus: add the NATS service %s: %w", config.Name, Reconnecting(err))
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{service: service, client: c, conn: conn, ctx: ctx, cancel: cancel, replyGate: config.ReplyGate}, nil
}

// withoutDiscoveryRefusals is next with the server's refusals of the discovery subscriptions of
// the service name that a grant may refuse (refusableDiscovery) taken out of it: the first is
// logged at INFO, naming the service and the subject, and the others are dropped. It is set before
// micro.AddService, which hands the connection's errors on to the handler it found.
func withoutDiscoveryRefusals(name string, logger *slog.Logger, next nats.ErrHandler) nats.ErrHandler {
	var once sync.Once
	return func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if refusal, ok := readSubscriptionRefusal(err); ok && refusableDiscovery(name, refusal.subject) {
			once.Do(func() {
				logger.Info("envoy nats service discovery subscriptions refused",
					slog.String("service", name), slog.String("subject", refusal.subject))
			})
			return
		}
		if next != nil {
			next(nc, sub, err)
		}
	}
}

// refusableDiscovery reports whether subject is one of micro's discovery subscriptions for the
// service name other than the service's two own pings: $SRV.PING, which every service's ping
// reaches, and $SRV.INFO and $SRV.STATS, for every service, for name and for an instance id under
// name.
func refusableDiscovery(name, subject string) bool {
	tokens := strings.Split(subject, ".")
	if len(tokens) < 2 || len(tokens) > 4 || tokens[0] != "$SRV" {
		return false
	}
	switch tokens[1] {
	case micro.PingVerb.String():
		return len(tokens) == 2
	case micro.InfoVerb.String(), micro.StatsVerb.String():
		return len(tokens) == 2 || tokens[2] == name
	}
	return false
}

// AddEndpoint adds the endpoint name to the service, subscribed on subject in the service's queue
// group: each request on subject is handed to handle, with a context that ends at Stop, on the
// endpoint's subscription, one request at a time; a handler that answers later hands its
// ServiceRequest to a goroutine of its own. Before it returns nil, it flushes the subscription on
// the service's original connection, bounded by the client's request wait (flushBound) and Stop.
// A call once Stop has begun subscribes nothing and returns an error. A name or subject micro
// refuses, a subscription nats.go refuses, or a failed flush is its error; a refusal while the
// connection reconnects is ErrReconnecting. It never retries a failed add or flush.
func (s *Service) AddEndpoint(name, subject string, handle func(context.Context, *ServiceRequest)) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return fmt.Errorf("bus: add the endpoint %s on %s: the service has stopped", name, subject)
	}
	err := s.service.AddEndpoint(name, micro.HandlerFunc(func(request micro.Request) {
		handle(s.ctx, &ServiceRequest{request: request, replyGate: s.replyGate})
	}), micro.WithEndpointSubject(subject))
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("bus: add the endpoint %s on %s: %w", name, subject, Reconnecting(err))
	}
	ctx, cancel := s.client.flushBound(s.ctx)
	defer cancel()
	if err := s.conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("bus: add the endpoint %s on %s: flush its subscription: %w", name, subject, Reconnecting(err))
	}
	return nil
}

// Connected reports whether the connection the service was added on is the client's connected
// connection now (Client.ConnectedConn). It is false while that connection reconnects, and for good
// once it has closed: the client then serves on a replacement, and the service's subscriptions,
// endpoints and discovery alike, stay on the closed connection.
func (s *Service) Connected() bool {
	return s.client.ConnectedConn() == s.conn
}

// Stop ends the context of every handler of the service and stops the service: it refuses later
// AddEndpoint calls and drains each of its subscriptions, so the server sends it no request once
// it has read the drain, and a request that the server had sent before is still handed to its
// handler, under the ended context.
func (s *Service) Stop() error {
	s.cancel()
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	if err := s.service.Stop(); err != nil {
		return fmt.Errorf("bus: stop the NATS service: %w", err)
	}
	return nil
}

// ID is the instance id NATS Services' discovery names the service by, which its answers to
// $SRV.PING, $SRV.INFO and $SRV.STATS carry: one for each AddService, so a service added again on
// the same connection has another.
func (s *Service) ID() string { return s.service.Info().ID }

// ServeQueue subscribes on subject in queue on the client's connection: the servers hand each
// request on subject to one subscription of queue across the cluster, weighted by how many each
// holds, and each one this subscription receives is handed to handle under ctx, on the
// subscription's goroutine, one request at a time; a handler that answers later hands its
// ServiceRequest to a goroutine of its own. Before it returns, it flushes the subscription while
// the connection is connected, bounded by ctx or, where ctx carries none, by the client's request
// wait (flushBound); nats.go sends the subscription of a connection it reconnects at the
// reconnect. A subscription nats.go refuses or a failed flush is its error, with nothing left
// subscribed.
func (c *Client) ServeQueue(ctx context.Context, subject, queue string, handle func(context.Context, *ServiceRequest)) (*QueueServer, error) {
	named := func(err error) error { return fmt.Errorf("bus: serve %s in the queue %s: %w", subject, queue, err) }
	conn, err := c.liveConnection()
	if err != nil {
		return nil, named(err)
	}
	sub, err := conn.QueueSubscribe(subject, queue, func(msg *nats.Msg) {
		handle(ctx, &ServiceRequest{msg: msg})
	})
	if err != nil {
		return nil, named(Reconnecting(err))
	}
	server := &QueueServer{client: c, conn: conn, sub: sub}
	if err := server.flush(ctx); err != nil {
		_ = sub.Unsubscribe()
		return nil, named(err)
	}
	return server, nil
}

// Drain ends the queue subscription: once it returns nil, the server hands it no request, and a
// request the server had already handed it is still handed to the handler, under ServeQueue's
// context, which Drain leaves alone. It sends the subscription's end and flushes it while the
// connection is connected, bounded by the client's request wait; a connection nats.go reconnects
// does not send the subscription again at the reconnect. A failed flush is its error.
func (q *QueueServer) Drain() error {
	if err := q.sub.Drain(); err != nil {
		return fmt.Errorf("bus: drain the queue subscription on %s: %w", q.sub.Subject, Reconnecting(err))
	}
	if err := q.flush(context.Background()); err != nil {
		return fmt.Errorf("bus: drain the queue subscription on %s: %w", q.sub.Subject, err)
	}
	return nil
}

// flush flushes the subscription's connection, bounded by ctx (flushBound), while it is the
// client's connected connection: a connection nats.go reconnects sends nothing before its reconnect.
func (q *QueueServer) flush(ctx context.Context) error {
	if q.client.ConnectedConn() != q.conn {
		return nil
	}
	ctx, cancel := q.client.flushBound(ctx)
	defer cancel()
	return Reconnecting(q.conn.FlushWithContext(ctx))
}

// PingService asks NATS Services' discovery which instances of the service name answer
// ($SRV.PING.<name>), and answers the id of each one whose answer arrives within wait of the ping,
// each once, in sorted order; an answer that names another service is left out. The answers come
// to one inbox under the client's inbox prefix. The server reports its refusal of that inbox's
// subscription, or of the ping's publish, on the connection and in no answer, so each is sent and
// flushed before the next step, and a refusal of either is ErrPingRefused, with nothing collected.
// ctx bounds the flushes and the wait.
func (c *Client) PingService(ctx context.Context, name string, wait time.Duration) ([]string, error) {
	named := func(err error) error { return fmt.Errorf("bus: ping the NATS service %s: %w", name, err) }
	conn, err := c.liveConnection()
	if err != nil {
		return nil, named(err)
	}
	inbox := conn.NewInbox()
	before := conn.LastError()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, named(Reconnecting(err))
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := c.flushRefusing(ctx, conn, before, func(err error) bool {
		refusal, ok := readSubscriptionRefusal(err)
		return ok && refusal.subject == inbox
	}); err != nil {
		return nil, named(err)
	}
	ping, err := micro.ControlSubject(micro.PingVerb, name, "")
	if err != nil {
		return nil, named(err)
	}
	before = conn.LastError()
	if err := conn.PublishRequest(ping, inbox, nil); err != nil {
		return nil, named(Reconnecting(err))
	}
	sent := time.Now()
	if err := c.flushRefusing(ctx, conn, before, func(err error) bool {
		subject, ok := RefusedPublishSubject(err)
		return ok && subject == ping
	}); err != nil {
		return nil, named(err)
	}
	collect, cancel := context.WithDeadline(ctx, sent.Add(wait))
	defer cancel()
	var ids []string
	for {
		msg, err := sub.NextMsgWithContext(collect)
		if err != nil {
			break
		}
		var answer micro.Ping
		if json.Unmarshal(msg.Data, &answer) != nil || answer.Type != micro.PingResponseType || answer.Name != name || answer.ID == "" {
			continue
		}
		if !slices.Contains(ids, answer.ID) {
			ids = append(ids, answer.ID)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, named(err)
	}
	slices.Sort(ids)
	return ids, nil
}

// flushRefusing flushes conn under ctx (flushBound) and answers ErrPingRefused, with the server's
// text, where the error conn recorded since before is one refused says is the refusal of what the
// caller just sent.
func (c *Client) flushRefusing(ctx context.Context, conn *nats.Conn, before error, refused func(error) bool) error {
	flushCtx, cancel := c.flushBound(ctx)
	defer cancel()
	if err := conn.FlushWithContext(flushCtx); err != nil {
		return Reconnecting(err)
	}
	if after := conn.LastError(); !sameError(after, before) && refused(after) {
		return fmt.Errorf("%w: %w", ErrPingRefused, after)
	}
	return nil
}

// Subject is the subject the request was sent on.
func (r *ServiceRequest) Subject() string {
	if r.msg != nil {
		return r.msg.Subject
	}
	return r.request.Subject()
}

// Reply is the subject the request's answer goes to.
func (r *ServiceRequest) Reply() string {
	if r.msg != nil {
		return r.msg.Reply
	}
	return r.request.Reply()
}

// Data is the request's body.
func (r *ServiceRequest) Data() []byte {
	if r.msg != nil {
		return r.msg.Data
	}
	return r.request.Data()
}

// Respond answers the request with data and header (none where header is nil). A send nats.go
// refuses while it reconnects the connection is ErrReconnecting.
func (r *ServiceRequest) Respond(data []byte, header map[string][]string) error {
	if r.replyGate != nil {
		if err := r.replyGate(); err != nil {
			return err
		}
	}
	var err error
	if r.msg != nil {
		err = r.msg.RespondMsg(&nats.Msg{Data: data, Header: header})
	} else {
		var options []micro.RespondOpt
		if header != nil {
			options = append(options, micro.WithHeaders(header))
		}
		err = r.request.Respond(data, options...)
	}
	if err != nil {
		return fmt.Errorf("bus: answer the request on %s: %w", r.Subject(), Reconnecting(err))
	}
	return nil
}

// Error answers the request with a NATS Services error: code and description in the answer's
// Nats-Service-Error-Code and Nats-Service-Error headers, and data as its body. A send nats.go
// refuses while it reconnects the connection is ErrReconnecting.
func (r *ServiceRequest) Error(code, description string, data []byte) error {
	if r.replyGate != nil {
		if err := r.replyGate(); err != nil {
			return err
		}
	}
	var err error
	if r.msg != nil {
		err = r.msg.RespondMsg(&nats.Msg{Data: data, Header: nats.Header{micro.ErrorCodeHeader: {code}, micro.ErrorHeader: {description}}})
	} else {
		err = r.request.Error(code, description, data)
	}
	if err != nil {
		return fmt.Errorf("bus: answer the request on %s with the error %s: %w", r.Subject(), code, Reconnecting(err))
	}
	return nil
}
