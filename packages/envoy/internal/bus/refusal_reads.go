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
)

// jsAPI is the subject a JetStream API request of the given kind and names is sent on, under the
// default API prefix every connection of this package uses: jsAPI("STREAM.INFO", "KV_x") is
// "$JS.API.STREAM.INFO.KV_x". The kinds are nats.go's own (nats.go@v1.55.0 js.go:145-225).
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

// readsRefusals is js with the JetStream API requests this package sends through it that the bus
// makes once in a while (the methods below) sent through refusedBy, each under the subject that
// request publishes to, so a request the connection's grant refuses ends at once with the server's
// refusal (ErrPublishDenied) rather than at the end of its own wait as a request nothing answered:
// the requests of a start, a raise or a repair, a durable consumer's create and delete (the
// listener's start, Dispatch's take-over of a held durable), and a health check's read of a
// consumer. It is the one path for those: the client's own JetStream context is one (install,
// ensureConnWithContext), and EnsureKeyValue, SetKeyValueMaxAge, OpenKeyValue, the stream's ensure
// and the stream's subject read take one over the context their caller hands them. A context
// already wrapped is returned as it is. Every other method is js's own: the listing methods, such
// as ConsumerNames, which no path of this package calls, since their list reports no error a
// refusal could answer (a start's migration lists the consumers with a page request that reads the
// refusal itself, consumerNamesOn); Publish and the asynchronous publishes, which the
// bus makes for every message it stores and whose refusal they read off the same record
// themselves, as the refusal arrives (sendStored, window.acknowledged);
// GetLastMsg, a read of one key that GetFromLeader reads the record for after the read
// (refusedAfter); and CreateKeyValue, whose requests EnsureKeyValue makes one at a time through
// the methods below (createBucketStream), since nats.go makes them in one call that no single
// subject names. On a connection no client owns, every method sends as js does.
//
// The wrapper is the outermost layer of each call through it, so it counts each call's outcome
// once, with its final answer (refusalReads.operations), and the context it holds counts none
// (withoutOperations): a compound call such as AddConsumer is one operation, and a refusal that
// answers a call before its send does is that call's outcome.
func readsRefusals(conn *nats.Conn, js nats.JetStreamContext) nats.JetStreamContext {
	if _, ok := js.(refusalReads); ok {
		return js
	}
	inner, bank := withoutOperations(js)
	return refusalReads{JetStreamContext: inner, owner: clientOwning(conn), conn: conn, operations: bank, unwatched: jetStreamUnwatched(js)}
}

// readsOwnRefusals is readsRefusals with c named as the client whose record is read, for c's own
// JetStream context on conn and its stream ensure: the constructor ensures the stream on the
// connection it is installing before c owns it (install), when clientOwning cannot find c yet.
func (c *Client) readsOwnRefusals(conn *nats.Conn, js nats.JetStreamContext) refusalReads {
	if wrapped, ok := js.(refusalReads); ok {
		wrapped.owner, wrapped.conn = c, conn
		return wrapped
	}
	inner, bank := withoutOperations(js)
	return refusalReads{JetStreamContext: inner, owner: c, conn: conn, operations: bank, unwatched: jetStreamUnwatched(js)}
}

// refusalReads is a JetStream context whose requests read the record of owner, the client that
// owns its connection, found once when it is built; nil when no client owns it. conn is that
// connection, whose server's version decides which subject a consumer's create is sent to
// (consumerCreateSubject). operations is the bank each method of the inventory counts its call's
// outcome in, once, under the method's fixed caller, as namedRequests' do (countedOperation); nil
// where nothing counts them. Publish leaves sendStored to read its own refusals; the embedded
// namedRequests takes its watch.
type refusalReads struct {
	nats.JetStreamContext
	owner      *Client
	conn       *nats.Conn
	operations *JetStreamAPIBank
	unwatched  bool
}

// refusalCall watches the whole refusal-reading call, including any pre-send version read. Its
// inner named requests keep their reconnect names but take no second watch.
func refusalCall[T any](r refusalReads, ctx context.Context, send func(refusalReads) (T, error)) (T, error) {
	return watchedRequest(namedRequests{conn: r.conn, unwatched: r.unwatched}, ctx, func() (T, error) {
		r.unwatched = true
		r.JetStreamContext = unwatchedJetStream(r.JetStreamContext)
		return send(r)
	})
}

// refusedVia is refusedBy through r's owner.
func refusedVia[T any](r refusalReads, subjects []string, send func() (T, error)) (T, error) {
	return refusedBy(r.owner, subjects, send)
}

func (r refusalReads) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, []string{jsAPI("STREAM.INFO", stream)}, func() (*nats.StreamInfo, error) {
			return r.JetStreamContext.StreamInfo(stream, opts...)
		})
	})
	return countedOperation(r.operations, CallerStreamSubjects, info, err)
}

func (r refusalReads) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, []string{jsAPI("STREAM.CREATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.JetStreamContext.AddStream(cfg, opts...)
		})
	})
	return countedOperation(r.operations, CallerStreamSubjects, info, err)
}

// createStream reads the grant refusal of a copied bucket's STREAM.CREATE, the whole call watched
// as every other request of r is (refusalCall).
func (r refusalReads) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	outcome, err := refusalCall(r, context.Background(), func(r refusalReads) (streamCreateOutcome, error) {
		return refusedVia(r, []string{jsAPI("STREAM.CREATE", cfg.Name)}, func() (streamCreateOutcome, error) {
			return createStream(r.JetStreamContext, cfg)
		})
	})
	return countedOperation(r.operations, CallerStreamSubjects, outcome, err)
}

func (r refusalReads) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.StreamInfo, error) {
		return refusedVia(r, []string{jsAPI("STREAM.UPDATE", cfg.Name)}, func() (*nats.StreamInfo, error) {
			return r.JetStreamContext.UpdateStream(cfg, opts...)
		})
	})
	return countedOperation(r.operations, CallerStreamSubjects, info, err)
}

func (r refusalReads) PurgeStream(stream string, opts ...nats.JSOpt) error {
	_, err := refusalCall(r, requestContext(opts), func(r refusalReads) (struct{}, error) {
		return refusedVia(r, []string{jsAPI("STREAM.PURGE", stream)}, func() (struct{}, error) {
			return struct{}{}, r.JetStreamContext.PurgeStream(stream, opts...)
		})
	})
	r.operations.operationReturned(CallerStreamSubjects, OperationAPI, err)
	return err
}

func (r refusalReads) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := r.consumerInfo(stream, consumer, opts...)
	return countedOperation(r.operations, CallerDurable, info, err)
}

// consumerInfo is ConsumerInfo's call, which counts no operation: AddConsumer's read of the
// consumer is part of the one operation AddConsumer counts.
func (r refusalReads) consumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		return refusedVia(r, []string{jsAPI("CONSUMER.INFO", stream, consumer)}, func() (*nats.ConsumerInfo, error) {
			return r.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
		})
	})
}

// consumerCreateSubject is the one subject a create or an update of the named consumer cfg, on
// stream, is sent to, chosen as nats.go chooses it as it sends (nats.go@v1.55.0 jsm.go:505-534):
// when serverVersion, what the connection reports of its server, is 2.9.0 or later
// (natsServerMinVersion), the consumer's create, with the filter subject in it when cfg has one
// other than ">"; on an older server, the durable create for a durable and the legacy create of an
// unnamed consumer otherwise. Only that one subject is listed: a create takes the refusal of any
// subject it lists, and a refusal of a subject it never sends is another request's to answer.
// nats.go also sends a durable's create to the durable create on a newer server when its context
// carries UseLegacyDurableConsumers, which no context of this package does.
//
// nats.go reads the version off the connection just before it sends the create (jsm.go:511), and
// a caller that hands the create to nats.go reads it just before that, with no request between the
// two reads. A connection that is not CONNECTED reports no version (ConnectedServerVersion answers
// "", nats.go:2828-2830), which nats.go reads as a server older than 2.9.0, and so does this. While
// the connection reconnects nothing is sent: a bus connection buffers nothing then
// (ReconnectBufSize -1, internal/bus Connect), so nats.go fails the create at once with
// nats.ErrReconnectBufExceeded and there is no refusal to read
// (TestACreateBeforeTheFirstConnectEndsAtOnceWithItsOwnError). Nor is anything sent once a drain
// has reached the publishes, or the connection is closed (nats.go:4738-4746). While a drain
// unsubscribes, a publish still goes out, to the subject nats.go picks for an older server, which
// this picks too. So the two reads choose differently only when the connection's state changes in
// the moment between them: a first connect, a drain that starts, or a reconnect to a server of
// another version. The create then goes to a subject this did not list, its refusal is not named,
// and it ends at its own wait with its own error. The version is read before the send, not when
// the record is read: the record is read when any refusal arrives or once the send's own wait has
// ended, up to RequestTimeout after the send, and the connection's state could change over all of
// that.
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

// natsVersionPattern, natsVersionComponents and natsServerMinVersion copy nats.go's semVerRe,
// versionComponents and serverMinVersion (nats.go@v1.55.0 nats.go:2788-2817), which it does not
// export, by which nats.go picks a consumer create's subject (consumerCreateSubject) and a bucket
// stream's discard policy (bucketStreamConfig). A version with no number at its start, the empty
// one among them, reads as 0.0.0, and one that misses its minor or its patch as -1.-1.-1: each is
// older than any minimum. nats.go reads an empty version as a server too old; the bus classifies it
// as ErrNoServerVersion at both reads a bucket's create makes (addBucketStream), reserving
// errKeyValueServerTooOld for a server that reports a version before 2.6.2, so an operator tells no
// version from an old server without reading the connection again. Each of those reads is before
// every send of that call, so a call ending at one sent nothing; a create sent by an earlier call
// of the same create, whose answer was lost, is marked instead (ErrStreamCreateSent).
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
	return !(gotMajor < major || (gotMajor == major && gotMinor < minor) || (gotMajor == major && gotMinor == minor && gotPatch < patch))
}

// UpdateConsumer's request goes to the consumer's create subject (consumerCreateSubject). A
// consumer with no config or no name is sent as js sends it: nats.go refuses it before it sends
// anything (nats.go@v1.55.0 jsm.go:474-486).
func (r refusalReads) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := r.updateConsumer(stream, cfg, opts...)
	return countedOperation(r.operations, CallerDurable, info, err)
}

// updateConsumer is UpdateConsumer's call, which counts no operation: AddConsumer's create is part
// of the one operation AddConsumer counts.
func (r refusalReads) updateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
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
// However many requests it sends, the call is one operation, counted with what it returns.
func (r refusalReads) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := r.addConsumer(stream, cfg, opts...)
	return countedOperation(r.operations, CallerDurable, info, err)
}

func (r refusalReads) addConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.ConsumerInfo, error) {
		if cfg == nil || cmp.Or(cfg.Name, cfg.Durable) == "" {
			return r.JetStreamContext.AddConsumer(stream, cfg, opts...)
		}
		read := jsAPI("CONSUMER.INFO", stream, cmp.Or(cfg.Name, cfg.Durable))
		_, err := r.consumerInfo(stream, cmp.Or(cfg.Name, cfg.Durable), opts...)
		switch {
		case errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, nats.ErrStreamNotFound):
			return r.updateConsumer(stream, cfg, opts...)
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
	r.operations.operationReturned(CallerDurable, OperationAPI, err)
	return err
}

// createConsumer sends cfg, a named consumer, as one create with action create, on the consumer's
// create subject (consumerCreateSubject), so a grant's refusal of that subject ends it at once. The
// server answers a consumer it already holds, or is creating, with the same configuration with that
// consumer, and one of another configuration with JSConsumerAlreadyExists (10148), changing
// nothing. AddConsumer instead reads the consumer and then sends a create with no action, which
// two concurrent callers turn into a create and an update of a consumer still being created.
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

// consumerActionBody is the request of a consumer create or update that names its action:
// {"stream_name": stream, "config": cfg, "action": action}.
func consumerActionBody(stream string, cfg *nats.ConsumerConfig, action string) ([]byte, error) {
	return json.Marshal(struct {
		Stream string               `json:"stream_name"`
		Config *nats.ConsumerConfig `json:"config"`
		Action string               `json:"action"`
	}{Stream: stream, Config: cfg, Action: action})
}

// consumerActionAnswer reads the server's answer to a consumer request with an action: the
// consumer; the *nats.APIError the server answered, unchanged; or
// nats.ErrConsumerCreationResponseEmpty for an answer that holds neither.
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
	return countedOperation(r.operations, CallerKV, kv, err)
}

// AccountInfo is one request, the account's JetStream info (nats.go@v1.55.0 jsm.go:400-430): the
// first request of a bucket's create (createBucketStream).
func (r refusalReads) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	info, err := refusalCall(r, requestContext(opts), func(r refusalReads) (*nats.AccountInfo, error) {
		return refusedVia(r, []string{jsAPI("INFO")}, func() (*nats.AccountInfo, error) {
			return r.JetStreamContext.AccountInfo(opts...)
		})
	})
	return countedOperation(r.operations, CallerKV, info, err)
}

// GetLastMsg, GetMsg, CreateKeyValue and Subscribe are js's own calls, as readsRefusals says of
// every method it reads no record for, with each call's outcome counted, since the context under
// this one counts none (withoutOperations).
func (r refusalReads) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	msg, err := r.JetStreamContext.GetLastMsg(stream, subject, opts...)
	return countedOperation(r.operations, CallerKV, msg, err)
}

func (r refusalReads) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	msg, err := r.JetStreamContext.GetMsg(stream, seq, opts...)
	return countedOperation(r.operations, CallerKV, msg, err)
}

func (r refusalReads) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := r.JetStreamContext.CreateKeyValue(cfg)
	return countedOperation(r.operations, CallerKV, kv, err)
}

func (r refusalReads) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	sub, err := r.JetStreamContext.Subscribe(subject, handler, opts...)
	return countedOperation(r.operations, CallerDurable, sub, err)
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
// (ensureConnWithContext). A connection nats.go is reconnecting reports none, which reads as a
// server older than 2.9.0, so a version read then would send the update, once the connection is
// back, to an older server's create subject, which Dispatch's grant does not admit.
//
// Its request is a raw request of the caller durable (requestConfirmed), and its outcome, whatever
// it returns, a check before the send included, one operation of that caller.
func (c *Client) UpdateExistingConsumer(ctx context.Context, stream string, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	info, err := c.updateExistingConsumer(ctx, stream, config)
	return countedOperation(c.apiBank(), CallerDurable, info, err)
}

func (c *Client) updateExistingConsumer(ctx context.Context, stream string, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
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
	if err := c.ensureConnWithContext(ctx); err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	subject := consumerCreateSubject(c.Connection().ConnectedServerVersion(), stream, &config)
	reply, err := c.requestConfirmed(ctx, CallerDurable, subject, data)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	info, err := consumerActionAnswer(reply.Data)
	if err != nil {
		return nil, fmt.Errorf("bus: update consumer %s of %s: %w", name, stream, err)
	}
	return info, nil
}
