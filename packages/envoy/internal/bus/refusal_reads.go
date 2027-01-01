package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

func jsAPI(kind string, names ...string) string {
	subject := "$JS.API." + kind
	for _, name := range names {
		subject += "." + name
	}
	return subject
}

func JetStreamReadingRefusals(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	js, err := jetStreamOn(conn, 0, opts...)
	if err != nil {
		return nil, err
	}
	return readsRefusals(conn, js), nil
}

func readsRefusals(conn *nats.Conn, js servedJetStream) servedJetStream {
	if _, ok := js.(refusalReads); ok {
		return js
	}
	return refusalReads{servedJetStream: js, owner: clientOwning(conn), conn: conn, unwatched: jetStreamUnwatched(js)}
}

func (c *Client) readsOwnRefusals(conn *nats.Conn, js servedJetStream) refusalReads {
	if wrapped, ok := js.(refusalReads); ok {
		js = wrapped.servedJetStream
	}
	return refusalReads{servedJetStream: js, owner: c, conn: conn, unwatched: jetStreamUnwatched(js)}
}

type refusalReads struct {
	servedJetStream
	owner          *Client
	conn           *nats.Conn
	unwatched      bool
	createsMissing bool
}

func refusalCall[T any](r refusalReads, ctx context.Context, send func(refusalReads) (T, error)) (T, error) {
	return watchedRequest(namedRequests{conn: r.conn, unwatched: r.unwatched}, ctx, func() (T, error) {
		r.unwatched = true
		r.servedJetStream = unwatchedJetStream(r.servedJetStream)
		return send(r)
	})
}

// refusedVia runs send, a call on r's connection, open to refusals of subjects (refusedByMatch). A
// call that is safe to send twice (sendsSafelyTwice) and that nats.go makes as one request passes
// repeat, the same call on a JetStream context of the same options on another connection: where a
// refusal left the call uncertain, the repeat on a connection that carries its one publish gives the
// definite answer (answeredDefinitely), also on a connection that Dial opened (definiteOwner). ctx
// bounds the repeat. A stream create or update, a delete, a purge, and nats.go's AddConsumer, which
// reads the consumer before it creates it, pass none.
func refusedVia[T any](r refusalReads, ctx context.Context, subjects []string, send func() (T, error), repeat func(servedJetStream) (T, error)) (T, error) {
	value, err := refusedByMatch(r.owner, r.conn, subjectIn(subjects), send, nil, subjects...)
	if repeat == nil {
		return value, err
	}
	return answeredDefinitely(ctx, definiteOwner(r.owner, r.conn), value, err, func(_ context.Context, nc *nats.Conn) (T, error) {
		js, err := jetStreamLike(r.servedJetStream, nc)
		if err != nil {
			var none T
			return none, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
		}
		return repeat(js)
	})
}

// jetStreamLike opens a JetStream context on nc with the options js was opened with. A context that
// keeps no options, one its caller opened, gets nats.go's defaults: the bus hears refusals of the
// default API subjects ($JS.API) alone, so a call that heard one sent to them, and a wait of its own
// ends no later than the definite call's context (definiteCall).
func jetStreamLike(js nats.JetStreamContext, nc *nats.Conn) (servedJetStream, error) {
	switch wrapped := js.(type) {
	case namedRequests:
		if wrapped.opts != nil {
			return jetStreamOn(nc, 0, *wrapped.opts...)
		}
	case refusalReads:
		return jetStreamLike(wrapped.servedJetStream, nc)
	case contextRequests:
		return jetStreamLike(wrapped.servedJetStream, nc)
	}
	return jetStreamOn(nc, 0)
}

func (r refusalReads) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("STREAM.INFO", stream)}, func() (*nats.StreamInfo, error) {
			return r.servedJetStream.StreamInfo(stream, opts...)
		}, func(js servedJetStream) (*nats.StreamInfo, error) { return js.StreamInfo(stream, opts...) })
	})
	return info, r.missing(stream, err)
}

func (r refusalReads) missing(stream string, err error) error {
	own, operatorMade := operatorMadeOn(r.conn)
	if !operatorMade || !BucketMissing(err) || errors.Is(err, ErrStreamNotMade) || errors.Is(err, ErrBucketMissing) {
		return err
	}
	return MissingStore(stream, true, r.createsMissing || own.holds(stream), err)
}

func (r refusalReads) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("STREAM.CREATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.servedJetStream.AddStream(cfg, opts...)
		}, nil)
	})
}

// createStream sends cfg's create on r's connection, open to refusals of its subject (refusedVia). A
// stream create is not sent twice (sendsSafelyTwice). Where a refusal of the subject left the create
// uncertain, a probe on a connection of its own gives the grant's answer (createRefusedDefinitely), and
// a probe that the grant refuses makes the create's refusal definite.
func (r refusalReads) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	subject := jsAPI("STREAM.CREATE", cfg.Name)
	outcome, err := refusalCall(r, context.Background(), func(r refusalReads) (streamCreateOutcome, error) {
		return refusedVia(r, context.Background(), []string{subject}, func() (streamCreateOutcome, error) {
			return createStream(r.servedJetStream, cfg)
		}, nil)
	})
	if denial := createRefusedDefinitely(context.Background(), definiteOwner(r.owner, r.conn), subject, err); denial != nil {
		return streamCreateUnconfirmed, denial
	}
	return outcome, err
}

// createRefusedDefinitely is the definite refusal of subject, a stream create's subject, where err, the
// create's outcome, is uncertain (ErrPublishUncertain). It sends a create with no body to subject as the
// one publish of a connection of its own (definiteRequest). The server answers a create with no body
// with a name mismatch and creates nothing, so the probe changes nothing whatever the grant. A probe the
// grant refuses is ErrPublishDenied, and the create's refusal was its own, on the assumption that the
// grant did not change between the two sends. It is nil where err is not uncertain, where the grant
// takes the probe, and where the probe gives no verdict: the create's uncertain outcome then stands.
func createRefusedDefinitely(ctx context.Context, owner *Client, subject string, err error) error {
	if owner == nil || !errors.Is(err, ErrPublishUncertain) {
		return nil
	}
	if _, probed := owner.definiteRequest(ctx, &nats.Msg{Subject: subject}, nil); errors.Is(probed, ErrPublishDenied) {
		return probed
	}
	return nil
}

func (r refusalReads) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("STREAM.UPDATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.servedJetStream.UpdateStream(cfg, opts...)
		}, nil)
	})
}

func (r refusalReads) streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (servedStream, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("STREAM.INFO", stream)}, func() (servedStream, error) {
			return r.servedJetStream.streamInfoServed(stream, opts...)
		}, func(js servedJetStream) (servedStream, error) { return js.streamInfoServed(stream, opts...) })
	})
}

func (r refusalReads) updateStreamServed(cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("STREAM.UPDATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.servedJetStream.updateStreamServed(cfg, settings, opts...)
		}, nil)
	})
}

func (r refusalReads) PurgeStream(stream string, opts ...nats.JSOpt) error {
	_, err := refusalCall(r, requestContext(opts), func(r refusalReads) (struct{}, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("STREAM.PURGE", stream)}, func() (struct{}, error) {
			return struct{}{}, r.servedJetStream.PurgeStream(stream, opts...)
		}, nil)
	})
	return err
}

func (r refusalReads) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("CONSUMER.INFO", stream, consumer)}, func() (*nats.ConsumerInfo, error) {
			return r.servedJetStream.ConsumerInfo(stream, consumer, opts...)
		}, func(js servedJetStream) (*nats.ConsumerInfo, error) {
			return js.ConsumerInfo(stream, consumer, opts...)
		})
	})
}

func consumerCreateSubject(serverVersion, stream string, cfg *nats.ConsumerConfig) string {
	name := cmp.Or(cfg.Name, cfg.Durable)
	if !natsServerMinVersion(serverVersion, 2, 9, 0) {
		if cfg.Durable != "" {
			return jsAPI("CONSUMER.DURABLE.CREATE", stream, name)
		}
		return jsAPI("CONSUMER.CREATE", stream)
	}
	if cfg.FilterSubject == "" || cfg.FilterSubject == ">" {
		return jsAPI("CONSUMER.CREATE", stream, name)
	}
	return jsAPI("CONSUMER.CREATE", stream, name, cfg.FilterSubject)
}

var natsVersionPattern = regexp.MustCompile(`\Av?([0-9]+)\.?([0-9]+)?\.?([0-9]+)?`)

func natsVersionComponents(version string) (major, minor, patch int) {
	match := natsVersionPattern.FindStringSubmatch(version)
	if match == nil {
		return 0, 0, 0
	}
	var components [3]int
	for index := range components {
		number, err := strconv.Atoi(match[index+1])
		if err != nil {
			return -1, -1, -1
		}
		components[index] = number
	}
	return components[0], components[1], components[2]
}

func natsServerMinVersion(version string, major, minor, patch int) bool {
	gotMajor, gotMinor, gotPatch := natsVersionComponents(version)
	return gotMajor >= major && (gotMajor != major || gotMinor >= minor) && (gotMajor != major || gotMinor != minor || gotPatch >= patch)
}

func (r refusalReads) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		if cfg == nil || cmp.Or(cfg.Name, cfg.Durable) == "" {
			return r.servedJetStream.UpdateConsumer(stream, cfg, opts...)
		}
		// An update is not sent twice: a second copy could overwrite a newer configuration.
		return refusedVia(r, requestContext(opts), []string{consumerCreateSubject(r.conn.ConnectedServerVersion(), stream, cfg)}, func() (*nats.ConsumerInfo, error) {
			return r.servedJetStream.UpdateConsumer(stream, cfg, opts...)
		}, nil)
	})
}

func (r refusalReads) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		if cfg == nil || cmp.Or(cfg.Name, cfg.Durable) == "" {
			return r.servedJetStream.AddConsumer(stream, cfg, opts...)
		}
		name := cmp.Or(cfg.Name, cfg.Durable)
		read := jsAPI("CONSUMER.INFO", stream, name)
		_, err := r.ConsumerInfo(stream, name, opts...)
		eventline.APIError("refusalReads.AddConsumer", "CONSUMER.INFO", err)
		switch {
		case consumerOrStreamMissing(err):
			return r.UpdateConsumer(stream, cfg, opts...)
		case err != nil:
			return nil, eventline.Written(err)
		}
		created := false
		js, err := tracedJetStream(r.servedJetStream, nats.ClientTrace{RequestSent: func(_ string, body []byte) {
			created = created || len(body) != 0
		}})
		if err != nil {
			return nil, err
		}
		return refusedVia(r, requestContext(opts), []string{read}, func() (*nats.ConsumerInfo, error) {
			info, err := js.AddConsumer(stream, cfg, opts...)
			if created {
				return info, err
			}
			eventline.APIError("refusalReads.AddConsumer", "CONSUMER.INFO", err)
			return info, eventline.Written(err)
		}, nil)
	})
}

func consumerOrStreamMissing(err error) bool {
	return errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, nats.ErrStreamNotFound)
}

func (r refusalReads) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	_, err := refusalCall(r, requestContext(opts), func(r refusalReads) (struct{}, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("CONSUMER.DELETE", stream, consumer)}, func() (struct{}, error) {
			return struct{}{}, r.servedJetStream.DeleteConsumer(stream, consumer, opts...)
		}, nil)
	})
	return err
}

func (r refusalReads) createConsumer(ctx context.Context, stream string, cfg nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	name := cmp.Or(cfg.Name, cfg.Durable)
	if name == "" {
		return nil, nats.ErrConsumerNameRequired
	}
	data, err := consumerActionBody(stream, &cfg, "create")
	if err != nil {
		return nil, err
	}
	return refusalCall(r, ctx, func(r refusalReads) (*nats.ConsumerInfo, error) {
		subject := consumerCreateSubject(r.conn.ConnectedServerVersion(), stream, &cfg)
		answered := func(reply *nats.Msg, err error) (*nats.ConsumerInfo, error) {
			if err != nil {
				return nil, fmt.Errorf("create consumer %s of %s: %w", name, stream, err)
			}
			info, err := consumerActionAnswer(reply.Data)
			if err != nil {
				return nil, fmt.Errorf("create consumer %s of %s: %w", name, stream, err)
			}
			return info, nil
		}
		info, err := refusedVia(r, ctx, []string{subject}, func() (*nats.ConsumerInfo, error) {
			return answered(r.conn.RequestWithContext(ctx, subject, data))
		}, nil)
		return answeredDefinitely(ctx, r.owner, info, err, func(ctx context.Context, nc *nats.Conn) (*nats.ConsumerInfo, error) {
			return answered(askDefinitely(ctx, nc, &nats.Msg{Subject: subject, Data: data}, nil))
		})
	})
}

func consumerActionBody(stream string, cfg *nats.ConsumerConfig, action string) ([]byte, error) {
	return json.Marshal(struct {
		Stream string               `json:"stream_name"`
		Config *nats.ConsumerConfig `json:"config"`
		Action string               `json:"action"`
	}{Stream: stream, Config: cfg, Action: action})
}

func consumerActionAnswer(data []byte) (*nats.ConsumerInfo, error) {
	var response struct {
		*nats.ConsumerInfo
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("read the answer: %w", err)
	}
	if response.Error != nil {
		return nil, response.Error
	}
	if response.ConsumerInfo == nil {
		return nil, nats.ErrConsumerCreationResponseEmpty
	}
	return response.ConsumerInfo, nil
}

func (r refusalReads) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := refusalCall(r, context.Background(), func(r refusalReads) (nats.KeyValue, error) {
		return refusedVia(r, context.Background(), []string{bucketOpenSubject(bucket)}, func() (nats.KeyValue, error) {
			return r.servedJetStream.KeyValue(bucket)
		}, func(js servedJetStream) (nats.KeyValue, error) {
			if _, err := js.KeyValue(bucket); err != nil {
				return nil, err
			}
			return r.servedJetStream.KeyValue(bucket)
		})
	})
	return kv, r.missing("KV_"+bucket, err)
}

func (r refusalReads) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.AccountInfo, error) {
		return refusedVia(r, requestContext(opts), []string{jsAPI("INFO")}, func() (*nats.AccountInfo, error) {
			return r.servedJetStream.AccountInfo(opts...)
		}, func(js servedJetStream) (*nats.AccountInfo, error) { return js.AccountInfo(opts...) })
	})
}

// UpdateExistingConsumer sends config to stream as the update of the consumer config names, and
// returns the consumer as the server answers it. The request is {"stream_name": stream, "config":
// config, "action": "update"}, sent on the consumer's create subject as the version of the
// connection's server picks it (consumerCreateSubject). On a server that reads the action, the
// update never creates a consumer: a consumer the stream does not hold is the server's refusal
// ("consumer does not exist"), where nats.go's legacy UpdateConsumer, which sends no action,
// creates it. Dispatch's take-over sends with it the update that moves a durable it keeps
// (internal/dispatch/delivery, keepDurable).
//
// It goes through requestConfirmed, so a refusal of its subject while it is open ends it at once
// with ErrPublishUncertain rather than at the end of ctx (the bus does not send an update twice, since
// a second copy could overwrite a newer configuration), and one whose connection is lost before the
// answer comes ends as requestConfirmed's request does; its errors come back wrapped, and errors.Is
// finds them. An API error the server answers, that refusal among them, comes back wrapped as the
// *nats.APIError it is. A config that names no consumer is nats.ErrConsumerNameRequired, and
// nothing is sent. A ctx with no deadline waits c.confirmedWait(), as requestConfirmed's does.
//
// The server's version is read once the client has a connection that can take the request
// (connForRequest). A connection nats.go is reconnecting reports none, which reads as a
// server older than 2.9.0, so a version read then would send the update, once the connection is
// back, to an older server's create subject, which Dispatch's grant does not admit.
func (c *Client) UpdateExistingConsumer(ctx context.Context, stream string, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	name := cmp.Or(config.Name, config.Durable)
	if name == "" {
		return nil, nats.ErrConsumerNameRequired
	}
	data, err := consumerActionBody(stream, &config, "update")
	if err != nil {
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.confirmedWait())
		defer cancel()
	}
	subject, err := c.consumerSubject(ctx, stream, &config)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	reply, err := c.requestConfirmed(ctx, subject, data)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	info, err := consumerActionAnswer(reply.Data)
	eventline.APIError("Client.UpdateExistingConsumer", "CONSUMER.CREATE", err)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	return info, nil
}

// CreateConsumer sends config to stream as the create of the consumer config names, and returns
// the consumer as the server answers it. The request is {"stream_name": stream, "config": config,
// "action": "create"}, sent on the consumer's create subject as UpdateExistingConsumer sends its
// update. On a server that reads the action, the create never updates a consumer: the server
// answers the consumer the stream holds where it has config already, and refuses the create
// ("consumer already exists") where it has another. A second copy of the create thus changes
// nothing (sendsSafelyTwice), so where a refusal of its subject while it is open leaves it
// uncertain, the bus sends it once more as the one publish of a connection of its own for the
// definite answer (requestedDefinitely): a refusal there is ErrPublishDenied. Its errors, a config
// that names no consumer and a ctx with no deadline are as UpdateExistingConsumer's.
func (c *Client) CreateConsumer(ctx context.Context, stream string, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	name := cmp.Or(config.Name, config.Durable)
	if name == "" {
		return nil, nats.ErrConsumerNameRequired
	}
	data, err := consumerActionBody(stream, &config, "create")
	if err != nil {
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.confirmedWait())
		defer cancel()
	}
	subject, err := c.consumerSubject(ctx, stream, &config)
	if err != nil {
		return nil, fmt.Errorf("bus: create consumer %s of %s: %w", name, stream, err)
	}
	reply, err := c.requestConfirmed(ctx, subject, data)
	if err != nil {
		return nil, fmt.Errorf("bus: create consumer %s of %s: %w", name, stream, err)
	}
	info, err := consumerActionAnswer(reply.Data)
	eventline.APIError("Client.CreateConsumer", "CONSUMER.CREATE", err)
	if err != nil {
		return nil, fmt.Errorf("bus: create consumer %s of %s: %w", name, stream, err)
	}
	return info, nil
}

// ConsumerWriteRefusal asks the server whether the client's grant refuses the subject on which
// config's consumer of stream is created and updated, the subject that UpdateExistingConsumer and
// nats.go's UpdateConsumer send to. It sends an empty request there as the one publish of a
// connection of its own (definiteRequest). The server refuses a publish by its subject alone, so its
// refusal there is the grant's answer for every create and update of the consumer. An empty request
// names no stream, so the JetStream API answers it with an error (the stream in the subject does not
// match the request's) and changes no consumer; that answer is written as UpdateExistingConsumer
// writes one. The bus does not send an update twice, since a second copy could overwrite a newer
// configuration, so an update whose refusal another send could have drawn stays uncertain
// (ErrPublishUncertain); its caller asks this for the definite answer. As with a definite answer of
// a send the bus repeats, that answer holds for the update while the subject's grant does not change
// between the update and the ask. A refusal is ErrPublishDenied, an answer is nil, and any other
// error is the ask's own failure, which gives no answer. A ctx with no deadline waits
// c.confirmedWait().
func (c *Client) ConsumerWriteRefusal(ctx context.Context, stream string, config nats.ConsumerConfig) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.confirmedWait())
		defer cancel()
	}
	subject, err := c.consumerSubject(ctx, stream, &config)
	if err != nil {
		return fmt.Errorf("bus: ask whether the grant refuses the create subject of consumer %s of %s: %w", cmp.Or(config.Name, config.Durable), stream, err)
	}
	reply, err := c.definiteRequest(ctx, &nats.Msg{Subject: subject}, nil)
	if err != nil {
		return err
	}
	_, answer := consumerActionAnswer(reply.Data)
	eventline.APIError("Client.ConsumerWriteRefusal", "CONSUMER.CREATE", answer)
	return nil
}

// consumerSubject is the create subject of config's consumer of stream as the version of the
// client's server picks it (consumerCreateSubject). The version is read once the client has a
// connection that can take the request (connForRequest): a connection nats.go is reconnecting
// reports none, which reads as a server older than 2.9.0, whose create subject a grant can refuse.
func (c *Client) consumerSubject(ctx context.Context, stream string, config *nats.ConsumerConfig) (string, error) {
	if err := c.connForRequest(ctx); err != nil {
		return "", err
	}
	conn := c.Connection()
	beforeHeldStateRead(conn)
	version, answered := readHeldWithin(ctx, c.lockHeld(ctx), conn, conn.ConnectedServerVersion)
	if !answered {
		return "", c.unreadBeforeSend(ctx, conn)
	}
	return consumerCreateSubject(version, stream, config), nil
}
