//go:build envoy_observation_test

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// APIObservationClient runs native repository and SDK calls for the observation
// build's process tests. It never replaces a send, reply, error, context or wait.
// The process supplies its existing bank; there is no second production bank.
type APIObservationClient struct {
	Client *Client
	Conn   *nats.Conn
	// SubjectsRead reports whether Connect's read of the deployed stream's subjects was answered
	// before Connect returned: the client kept an answer of it (deployedSubjects), and no other read
	// of the subjects had started yet.
	SubjectsRead bool
	legacy       nats.JetStreamContext
	typed        jetstream.JetStream
	mu           sync.Mutex
	sub          *nats.Subscription
}

// NewAPIObservationClient connects before constructing either SDK context.
func NewAPIObservationClient(uri, prefix, seed string, bank *JetStreamAPIBank) (*APIObservationClient, error) {
	options := []ConnectOption{WithJetStreamAPIBank(bank), WithInboxPrefix(prefix)}
	if seed != "" {
		options = append(options, WithEnvironment(func(key string) (string, bool) { return seed, key == "NATS_NKEY_SEED" }))
	}
	client, err := Connect([]string{uri}, options...)
	if err != nil {
		return nil, err
	}
	legacy := client.JS()
	typed, err := NewJetStreamOn(client.Connection())
	if err != nil {
		client.Close()
		return nil, err
	}
	return &APIObservationClient{Client: client, Conn: client.Connection(), SubjectsRead: client.deployedSubjects.Load() != nil, legacy: legacy, typed: typed}, nil
}

// APIObservationResult records native returns, including errors.Is evidence.
type APIObservationResult struct {
	Error           string `json:"error"`
	Draining        bool   `json:"draining"`
	MaxPayload      bool   `json:"max_payload"`
	ReconnectBuffer bool   `json:"reconnect_buffer"`
	Canceled        bool   `json:"canceled"`
	Closed          bool   `json:"closed"`
	Deadline        bool   `json:"deadline"`
	Consumer        string `json:"consumer,omitempty"`
	Status          string `json:"status"`
}

func apiNativeResult(conn *nats.Conn, err error) APIObservationResult {
	r := APIObservationResult{Draining: errors.Is(err, nats.ErrConnectionDraining), MaxPayload: errors.Is(err, nats.ErrMaxPayload) || errors.Is(err, ErrTooLarge), ReconnectBuffer: errors.Is(err, nats.ErrReconnectBufExceeded), Canceled: errors.Is(err, context.Canceled), Closed: errors.Is(err, nats.ErrConnectionClosed), Deadline: errors.Is(err, context.DeadlineExceeded), Status: conn.Status().String()}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

// Call passes ctx unchanged to the native call. A request's cancellation is owned
// by the HTTP fixture, not by its accounting observer.
func (c *APIObservationClient) Call(ctx context.Context, method, stream, name string, oversized bool) APIObservationResult {
	var err error
	description := ""
	if oversized {
		description = strings.Repeat("x", int(c.Conn.MaxPayload())+1)
	}
	switch method {
	case "legacy_stream_info":
		_, err = c.legacy.StreamInfo(stream, nats.Context(ctx))
	case "legacy_consumer_info":
		_, err = c.legacy.ConsumerInfo(stream, name, nats.Context(ctx))
	case "legacy_add_consumer":
		_, err = c.legacy.AddConsumer(stream, &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}, nats.Context(ctx))
	case "legacy_add_stream":
		_, err = c.legacy.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"jsapi." + stream}, Description: description}, nats.Context(ctx))
	case "typed_stream_info":
		_, err = c.typed.Stream(ctx, stream)
	case "typed_consumer_info":
		_, err = c.typed.Consumer(ctx, stream, name)
	case "typed_create_stream":
		_, err = c.typed.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{"jsapi." + stream}, Description: description})
	case "raw_consumer_names":
		_, err = consumerNamesOn(c.Client, c.Conn)(ctx, 0)
	case "raw_update_consumer":
		_, err = c.Client.UpdateExistingConsumer(ctx, stream, nats.ConsumerConfig{Durable: name, Description: description, AckPolicy: nats.AckExplicitPolicy})
	case "raw_stream_state":
		_, err = c.Client.FirstStoredSequence(ctx)
	case "publish":
		_, err = c.Client.PublishStoredAck(ctx, name, contracts.Envelope{EventID: "jsapi-fixture", Topic: name, Source: "envoy"}, "jsapi-fixture")
	case "next":
		_, err = c.Conn.RequestWithContext(ctx, "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+name, []byte(`{"batch":1,"no_wait":true}`))
	case "direct_get":
		_, err = c.legacy.GetLastMsg(stream, name, nats.DirectGet(), nats.Context(ctx))
	case "ordered":
		delivered := make(chan struct{}, 1)
		var sub *nats.Subscription
		sub, err = c.legacy.Subscribe(name, func(*nats.Msg) {
			select {
			case delivered <- struct{}{}:
			default:
			}
		}, nats.OrderedConsumer(), nats.IdleHeartbeat(5*time.Second))
		if err == nil {
			c.mu.Lock()
			c.sub = sub
			c.mu.Unlock()
			select {
			case <-delivered:
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		if err == nil {
			var info *nats.ConsumerInfo
			info, err = sub.ConsumerInfo()
			if err == nil {
				result := apiNativeResult(c.Conn, nil)
				result.Consumer = info.Name
				return result
			}
		}
	default:
		err = fmt.Errorf("no native API fixture method %q", method)
	}
	return apiNativeResult(c.Conn, err)
}

// SubscriptionClosed reports native subscription closure, never a timer-based guess.
func (c *APIObservationClient) SubscriptionClosed() bool {
	c.mu.Lock()
	sub := c.sub
	c.mu.Unlock()
	return sub != nil && !sub.IsValid()
}
