// NATS Services endpoints a service answers requests on: AddService adds a service, built on
// nats.go's micro package, on the client's connection, AddEndpoint adds an endpoint to it, and Stop
// ends it. The catch-up service answers every one of its requests this way. A handler is handed a
// ServiceRequest, which holds the request and answers it, and sees no type of nats.go's.

package bus

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
)

// ServiceConfig names a service: its name and version (a semantic version), which NATS Services'
// discovery requests answer, its description, and the queue group each of its endpoints
// subscribes in, so the replicas of one service share its requests (micro's default group where it
// is empty).
type ServiceConfig struct {
	Name, Version, Description, QueueGroup string
}

// Service is a NATS service AddService added, until Stop.
type Service struct {
	service micro.Service
	client  *Client
	// conn is the connection that owns the service's subscriptions, never a replacement.
	conn *nats.Conn
	// ctx is the context every handler of the service runs under, which Stop ends.
	ctx    context.Context
	cancel context.CancelFunc
}

// ServiceRequest is one request an endpoint received, with its answer. Respond and Error may be
// called after the handler returns, by a goroutine the service runs.
type ServiceRequest struct {
	request micro.Request
}

// AddService adds the NATS service config names on the client's connection (micro.AddService),
// which answers NATS Services' discovery requests (PING, INFO, STATS) under config's name. Each
// asynchronous error of one of the service's subscriptions, a subscription the server refused among
// them, is logged at ERROR with the client's logger (WithLogger), naming the service, the subject
// and the error. A name or version micro refuses is its error. The service lives on the connection
// it was added on: a connection that closes stops it.
func (c *Client) AddService(config ServiceConfig) (*Service, error) {
	conn, err := c.liveConnection()
	if err != nil {
		return nil, fmt.Errorf("bus: add the NATS service %s: %w", config.Name, err)
	}
	logger := c.log()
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
	return &Service{service: service, client: c, conn: conn, ctx: ctx, cancel: cancel}, nil
}

// AddEndpoint adds the endpoint name to the service, subscribed on subject in the service's queue
// group: each request on subject is handed to handle, with a context that ends at Stop, on the
// endpoint's subscription, one request at a time; a handler that answers later hands its
// ServiceRequest to a goroutine of its own. Before it returns nil, it flushes the subscription on
// the service's original connection, bounded by the client's request wait (flushBound) and Stop.
// A name or subject micro refuses, a subscription nats.go refuses, or a failed flush is its error;
// a refusal while the connection reconnects is ErrReconnecting. It never retries a failed add or
// flush.
func (s *Service) AddEndpoint(name, subject string, handle func(context.Context, *ServiceRequest)) error {
	err := s.service.AddEndpoint(name, micro.HandlerFunc(func(request micro.Request) {
		handle(s.ctx, &ServiceRequest{request: request})
	}), micro.WithEndpointSubject(subject))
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

// Stop ends the context of every handler of the service and stops the service: it drains each of
// its subscriptions, so the server sends it no request after Stop, and a request an endpoint had
// already received is still handed to its handler, under the ended context.
func (s *Service) Stop() error {
	s.cancel()
	if err := s.service.Stop(); err != nil {
		return fmt.Errorf("bus: stop the NATS service: %w", err)
	}
	return nil
}

// Subject is the subject the request was sent on.
func (r *ServiceRequest) Subject() string { return r.request.Subject() }

// Reply is the subject the request's answer goes to.
func (r *ServiceRequest) Reply() string { return r.request.Reply() }

// Data is the request's body.
func (r *ServiceRequest) Data() []byte { return r.request.Data() }

// Respond answers the request with data and header (none where header is nil). A send nats.go
// refuses while it reconnects the connection is ErrReconnecting.
func (r *ServiceRequest) Respond(data []byte, header map[string][]string) error {
	var options []micro.RespondOpt
	if header != nil {
		options = append(options, micro.WithHeaders(header))
	}
	if err := r.request.Respond(data, options...); err != nil {
		return fmt.Errorf("bus: answer the request on %s: %w", r.request.Subject(), Reconnecting(err))
	}
	return nil
}

// Error answers the request with a NATS Services error: code and description in the answer's
// Nats-Service-Error-Code and Nats-Service-Error headers, and data as its body. A send nats.go
// refuses while it reconnects the connection is ErrReconnecting.
func (r *ServiceRequest) Error(code, description string, data []byte) error {
	if err := r.request.Error(code, description, data); err != nil {
		return fmt.Errorf("bus: answer the request on %s with the error %s: %w", r.request.Subject(), code, Reconnecting(err))
	}
	return nil
}
