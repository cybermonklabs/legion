package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
)

func jsAPI(kind string, names ...string) string {
	subject := "$JS.API." + kind
	for _, name := range names {
		subject += "." + name
	}
	return subject
}

// JetStreamReadingRefusals builds a context that returns a bus Client's recorded publish
// refusals for JetStream requests rather than waiting for a reply the server will not send.
func JetStreamReadingRefusals(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	js, err := JetStreamOn(conn, opts...)
	if err != nil {
		return nil, err
	}
	return readsRefusals(conn, js), nil
}

func readsRefusals(conn *nats.Conn, js nats.JetStreamContext) nats.JetStreamContext {
	if _, ok := js.(refusalReads); ok {
		return js
	}
	return refusalReads{JetStreamContext: js, owner: clientOwning(conn), conn: conn, unwatched: jetStreamUnwatched(js)}
}

func (c *Client) readsOwnRefusals(conn *nats.Conn, js nats.JetStreamContext) refusalReads {
	if wrapped, ok := js.(refusalReads); ok {
		js = wrapped.JetStreamContext
	}
	return refusalReads{JetStreamContext: js, owner: c, conn: conn, unwatched: jetStreamUnwatched(js)}
}

type refusalReads struct {
	nats.JetStreamContext
	owner          *Client
	conn           *nats.Conn
	unwatched      bool
	createsMissing bool
}

func refusalCall[T any](r refusalReads, ctx context.Context, send func(refusalReads) (T, error)) (T, error) {
	return watchedRequest(namedRequests{conn: r.conn, unwatched: r.unwatched}, ctx, func() (T, error) {
		r.unwatched = true
		r.JetStreamContext = unwatchedJetStream(r.JetStreamContext)
		return send(r)
	})
}

func refusedVia[T any](r refusalReads, subjects []string, send func() (T, error)) (T, error) {
	return refusedBy(r.owner, subjects, send)
}

func (r refusalReads) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, []string{jsAPI("STREAM.INFO", stream)}, func() (*nats.StreamInfo, error) {
			return r.JetStreamContext.StreamInfo(stream, opts...)
		})
	})
	return info, r.missing(stream, err)
}

// missing is err, r's answer to a read of stream (KV_<bucket> for a bucket), as MissingStore names
// it where the answer is that the stream is not there and r's owner has StreamsOperatorMadeEnvVar
// set; an answer a refusalReads under r named already is left as it is. The owner makes the store
// with the variable unset where it owns the notification stream (ConnectOwningStream) or keeps the
// bucket (WithKeptBuckets), or where the open r serves creates it (createsMissing).
func (r refusalReads) missing(stream string, err error) error {
	if r.owner == nil || !r.owner.operatorMade || !BucketMissing(err) || errors.Is(err, ErrStreamNotMade) || errors.Is(err, ErrBucketMissing) {
		return err
	}
	bucket, isBucket := strings.CutPrefix(stream, "KV_")
	makes := r.createsMissing || stream == Stream && r.owner.streamConfig != nil || isBucket && slices.Contains(r.owner.keptBuckets, bucket)
	return MissingStore(stream, true, makes, err)
}

func (r refusalReads) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, []string{jsAPI("STREAM.CREATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.JetStreamContext.AddStream(cfg, opts...)
		})
	})
}

func (r refusalReads) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	return refusalCall(r, context.Background(), func(r refusalReads) (streamCreateOutcome, error) {
		return refusedVia(r, []string{jsAPI("STREAM.CREATE", cfg.Name)}, func() (streamCreateOutcome, error) {
			return createStream(r.JetStreamContext, cfg)
		})
	})
}

func (r refusalReads) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, []string{jsAPI("STREAM.UPDATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.JetStreamContext.UpdateStream(cfg, opts...)
		})
	})
}

func (r refusalReads) PurgeStream(stream string, opts ...nats.JSOpt) error {
	_, err := refusalCall(r, requestContext(opts), func(r refusalReads) (struct{}, error) {
		return refusedVia(r, []string{jsAPI("STREAM.PURGE", stream)}, func() (struct{}, error) {
			return struct{}{}, r.JetStreamContext.PurgeStream(stream, opts...)
		})
	})
	return err
}

func (r refusalReads) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		return refusedVia(r, []string{jsAPI("CONSUMER.INFO", stream, consumer)}, func() (*nats.ConsumerInfo, error) {
			return r.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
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

// UpdateConsumer's request goes to the consumer's create subject (consumerCreateSubject). A
// consumer with no config or no name is sent as js sends it: nats.go refuses it before it sends
// anything (nats.go@v1.55.0 jsm.go:474-486).
func (r refusalReads) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		if cfg == nil || cmp.Or(cfg.Name, cfg.Durable) == "" {
			return r.JetStreamContext.UpdateConsumer(stream, cfg, opts...)
		}
		return refusedVia(r, []string{consumerCreateSubject(r.conn.ConnectedServerVersion(), stream, cfg)}, func() (*nats.ConsumerInfo, error) {
			return r.JetStreamContext.UpdateConsumer(stream, cfg, opts...)
		})
	})
}

// AddConsumer of a named consumer is nats.go's AddConsumer made one request at a time
// (nats.go@v1.55.0 jsm.go:447-471), each under its own subject: the read of the consumer
// (ConsumerInfo), and then, when the read answers that the consumer or its stream is not there,
// the create, the request nats.go's AddConsumer sends then, on the create subject
// (UpdateConsumer, consumerCreateSubject). So a refusal of the create does not answer the call
// while its read is still in flight, nor once the read has found the consumer and no create is
// sent. A found consumer is handed to js's own AddConsumer, under the read's subject alone: nats.go
// compares the found configuration with cfg by a check it does not export, and that call reads the
// consumer again first. A consumer deleted between the two reads is created by that call, and a
// refusal of that create is then not named: the create ends at its own wait. An unnamed consumer,
// an ephemeral one, is sent as js sends it: no start or repair makes one through this context.
func (r refusalReads) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		if cfg == nil || cmp.Or(cfg.Name, cfg.Durable) == "" {
			return r.JetStreamContext.AddConsumer(stream, cfg, opts...)
		}
		read := jsAPI("CONSUMER.INFO", stream, cmp.Or(cfg.Name, cfg.Durable))
		_, err := r.ConsumerInfo(stream, cmp.Or(cfg.Name, cfg.Durable), opts...)
		switch {
		case errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, nats.ErrStreamNotFound):
			return r.UpdateConsumer(stream, cfg, opts...)
		case err != nil:
			return nil, err
		}
		return refusedVia(r, []string{read}, func() (*nats.ConsumerInfo, error) {
			return r.JetStreamContext.AddConsumer(stream, cfg, opts...)
		})
	})
}

// DeleteConsumer is one request, the consumer's delete (nats.go@v1.55.0 jsm.go:599-630).
func (r refusalReads) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	_, err := refusalCall(r, requestContext(opts), func(r refusalReads) (struct{}, error) {
		return refusedVia(r, []string{jsAPI("CONSUMER.DELETE", stream, consumer)}, func() (struct{}, error) {
			return struct{}{}, r.JetStreamContext.DeleteConsumer(stream, consumer, opts...)
		})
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
		return refusedVia(r, []string{subject}, func() (*nats.ConsumerInfo, error) {
			reply, err := r.conn.RequestWithContext(ctx, subject, data)
			if err != nil {
				return nil, fmt.Errorf("create consumer %s of %s: %w", name, stream, err)
			}
			info, err := consumerActionAnswer(reply.Data)
			if err != nil {
				return nil, fmt.Errorf("create consumer %s of %s: %w", name, stream, err)
			}
			return info, nil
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

// KeyValue is the lookup of a bucket: one read of its stream (nats.go@v1.55.0 kv.go:397-418,
// js.go:193-199).
func (r refusalReads) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := refusalCall(r, context.Background(), func(r refusalReads) (nats.KeyValue, error) {
		return refusedVia(r, []string{bucketOpenSubject(bucket)}, func() (nats.KeyValue, error) {
			return r.JetStreamContext.KeyValue(bucket)
		})
	})
	return kv, r.missing("KV_"+bucket, err)
}

// AccountInfo is one request, the account's JetStream info (nats.go@v1.55.0 jsm.go:400-430): the
// first request of a bucket's create (createBucketStream).
func (r refusalReads) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.AccountInfo, error) {
		return refusedVia(r, []string{jsAPI("INFO")}, func() (*nats.AccountInfo, error) {
			return r.JetStreamContext.AccountInfo(opts...)
		})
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
// It goes through requestConfirmed, so a request the connection's grant refuses ends at once with
// ErrPublishDenied rather than at the end of ctx, and one whose connection is lost before the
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
	if err := c.connForRequest(ctx); err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	conn := c.Connection()
	beforeHeldStateRead(conn)
	var version string
	if c.lockHeld(ctx) {
		read, answered := readHeldWithin(ctx, true, conn, conn.ConnectedServerVersion)
		if !answered {
			return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, c.unreadBeforeSend(ctx, conn))
		}
		version = read
	} else {
		version = conn.ConnectedServerVersion()
	}
	subject := consumerCreateSubject(version, stream, &config)
	reply, err := c.requestConfirmed(ctx, subject, data)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	info, err := consumerActionAnswer(reply.Data)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	return info, nil
}
