package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// probeBound bounds one probe's create (probes.last), from its first request to its answer, a
	// retry of a name still taken included. NATS refuses a request the daemon's user has no grant
	// for by not answering it, and a clustered server answers a direct consumer's create only from
	// the stream's leader, so a refused create, one on a server too loaded to answer, and one sent
	// while the stream has no leader all end here, unconfirmed.
	probeBound = 2 * time.Second
	// probeInactive is the probe's inactive threshold: with no interest on its delivery subject the
	// stream's leader deletes it this long after it made it (nats-server's deleteNotActive, which a
	// direct consumer runs locally). The reading is the create's own answer, so the probe has no use
	// once that answer is sent.
	probeInactive = 100 * time.Millisecond
	// probeRetry is how long a create whose name an earlier probe still holds waits before it tries
	// again: readings come back to back (the reconcile target, then the reconcile's position, and
	// the hold poller's tick), and the earlier reading's probe is gone once its inactive threshold
	// has passed. The tries end at probeBound, so a probe of the name that stands on (another
	// daemon's, or one made with a longer threshold) is unconfirmed.
	probeRetry = 3 * probeInactive
)

// ErrTargetUnconfirmed is the error DispatchTarget's error wraps when the probe of an open Dispatch
// consumer stayed unconfirmed to the end of the call's context, after it was tried again: the
// daemon could not read that consumer's filter, so it has no target, and no unconfirmed reading
// becomes a hold's target. The boot's reconcile treats it as transient and tries again.
var ErrTargetUnconfirmed = errors.New("the reconcile target is unconfirmed: the probe of a Dispatch consumer's filter got no answer of its own")

// ProbeConn is what a probe sends its create on and names its delivery subject from: the daemon's
// NATS connection (*nats.Conn), whose inbox prefix is the one its grant subscribes. A test stands
// in a connection that refuses, never answers, or answers another probe's info
// (ConsumerSpec.ProbeConn).
type ProbeConn interface {
	RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
	NewInbox() string
}

// probes reads last(filter), the last message the stream stores on a Dispatch consumer's filter,
// with no read of stream state and no read of a stored message: it creates a consumer of its own on
// the filter, named the table's Probe for it, at deliver policy last, and reads where the server
// starts that consumer. nats-server starts a last consumer at the filter's last stored sequence L
// (server/consumer.go, selectStartingSeqNo), and its info counts L and every later message on the
// filter pending and reports its delivered stream sequence as L-1; for a filter with nothing
// stored it counts nothing pending. So an answer with something pending reads L = Delivered.Stream
// + 1, and one with nothing pending reads nothing stored (probeAnswer.lastFor).
//
// The consumer is a direct push consumer (nats-server's ConsumerConfig.Direct, which nats.go's
// jetstream.ConsumerConfig does not carry, so the create is a request of its own): the server
// takes a direct create only at the stream's leader, where it starts the consumer from the leader's
// store and captures its info before the consumer delivers anything, which is what the create
// answers. The leader has stored every message whose publish it acknowledged, so the answer is the
// leader's own word on what the filter holds; a replica can be behind. nats-server counts no direct
// consumer against a stream's or an account's consumer cap. The probe is ephemeral, holds no
// store, takes no acknowledgement and has no interest on its delivery subject, so it delivers
// nothing, and the leader deletes it after probeInactive. Its create's subject names the probe and
// the filter, which is the one call a grant that holds the daemon to its projects allows on it
// (natsgrant.WithinProjects).
//
// Each create is create-only and carries a description and a delivery subject of its own, so an
// answer that does not name both is not this create's (an earlier probe's info, which a second
// create of an identical configuration would answer), and is an unconfirmed reading, never a
// reading of the filter now. A probe of the same name still standing with another configuration is
// refused by the server (consumer already exists), and the create is tried again (probeRetry).
// Probes of one daemon run one at a time (mu).
type probes struct {
	mu   sync.Mutex
	conn ProbeConn
}

// probeConfig is the probe consumer's configuration as nats-server reads it (server/consumer.go,
// ConsumerConfig): the filter's last stored message on, no acknowledgement, the one filter, a push
// delivery subject nobody subscribes, headers only, one replica in memory, and direct.
type probeConfig struct {
	Name              string        `json:"name"`
	Description       string        `json:"description"`
	DeliverPolicy     string        `json:"deliver_policy"`
	AckPolicy         string        `json:"ack_policy"`
	FilterSubject     string        `json:"filter_subject"`
	ReplayPolicy      string        `json:"replay_policy"`
	DeliverSubject    string        `json:"deliver_subject"`
	HeadersOnly       bool          `json:"headers_only"`
	InactiveThreshold time.Duration `json:"inactive_threshold"`
	Replicas          int           `json:"num_replicas"`
	MemoryStorage     bool          `json:"mem_storage"`
	Direct            bool          `json:"direct"`
}

// probeRequest is the create's body (server/jetstream_api.go, CreateConsumerRequest): the stream,
// the configuration and the create-only action.
type probeRequest struct {
	Stream string      `json:"stream_name"`
	Config probeConfig `json:"config"`
	Action string      `json:"action"`
}

// probeAnswer is the create's answer: an API error, or the consumer's info as the leader captured
// it when it made the consumer.
type probeAnswer struct {
	Error *jetstream.APIError `json:"error"`
	jetstream.ConsumerInfo
}

// lastStored is last(filter) as a probe read it: seq is the stream sequence of the last message
// stored on the filter, where stored says one is.
type lastStored struct {
	seq    uint64
	stored bool
}

// after reports whether the filter's last stored message stands after the stream sequence
// delivered, a consumer's delivered sequence: a message there is one the consumer has not
// delivered.
func (l lastStored) after(delivered uint64) bool { return l.stored && l.seq > delivered }

// errProbeAnswer is an answer that is not the create this probe sent: another probe's info.
var errProbeAnswer = errors.New("the probe's answer is not the consumer this create made")

// probeSubject is the create's API subject for row's probe: the stream, the probe's name and the
// filter, which nats-server holds the body's filter to and a grant names.
func probeSubject(row natsgrant.DaemonConsumer) string {
	return "$JS.API.CONSUMER.CREATE." + notificationStream + "." + row.Probe + "." + row.Filter
}

// last is last(row.Filter), read from row's probe created for this call alone, within probeBound.
// A failed, refused, unanswered, colliding or foreign create is an error, an unconfirmed reading.
func (p *probes) last(ctx context.Context, row natsgrant.DaemonConsumer) (lastStored, error) {
	answer, config, err := p.create(ctx, row)
	if err != nil {
		return lastStored{}, err
	}
	return answer.lastFor(config)
}

// create sends row's probe's create within probeBound, and answers the server's answer with the
// configuration it asked for; an answer that names an error is an error. A create the server
// refuses because a probe of the name still stands is tried again, with a description and a
// delivery subject of its own, after probeRetry, until the bound.
func (p *probes) create(ctx context.Context, row natsgrant.DaemonConsumer) (probeAnswer, probeConfig, error) {
	if row.Probe == "" {
		return probeAnswer{}, probeConfig{}, fmt.Errorf("the consumer %s has no probe: only a Dispatch consumer has one", row.Name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	bounded, cancel := context.WithTimeout(ctx, probeBound)
	defer cancel()
	for {
		answer, config, err := p.createOnce(bounded, row)
		var taken *jetstream.APIError
		if !errors.As(err, &taken) || taken.ErrorCode != jetstream.JSErrCodeConsumerExists {
			return answer, config, err
		}
		select {
		case <-bounded.Done():
			return answer, config, err
		case <-time.After(probeRetry):
		}
	}
}

// createOnce is one try of create, within ctx.
func (p *probes) createOnce(ctx context.Context, row natsgrant.DaemonConsumer) (probeAnswer, probeConfig, error) {
	inbox := p.conn.NewInbox()
	config := probeConfig{
		Name:              row.Probe,
		Description:       "legion probe " + inbox[strings.LastIndexByte(inbox, '.')+1:],
		DeliverPolicy:     "last",
		AckPolicy:         "none",
		FilterSubject:     row.Filter,
		ReplayPolicy:      "instant",
		DeliverSubject:    inbox,
		HeadersOnly:       true,
		InactiveThreshold: probeInactive,
		Replicas:          1,
		MemoryStorage:     true,
		Direct:            true,
	}
	body, err := json.Marshal(probeRequest{Stream: notificationStream, Config: config, Action: "create"})
	if err != nil {
		return probeAnswer{}, config, fmt.Errorf("encode the probe's create: %w", err)
	}
	reply, err := p.conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: probeSubject(row), Data: body})
	if err != nil {
		return probeAnswer{}, config, fmt.Errorf("create the probe %s: %w", row.Probe, err)
	}
	var answer probeAnswer
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return probeAnswer{}, config, fmt.Errorf("read the answer to the probe %s: %w", row.Probe, err)
	}
	if answer.Error != nil {
		return probeAnswer{}, config, fmt.Errorf("create the probe %s: %w", row.Probe, answer.Error)
	}
	return answer, config, nil
}

// lastFor is the answer's reading of last(filter), once the answer is the create config sent: the
// probe's name, this try's description and delivery subject, its filter and its deliver policy, and
// nothing delivered yet, which a consumer's info has only before it starts to deliver. A last
// consumer starts at the filter's last stored sequence, so one that counts a message pending
// stands one before it; one that counts none finds nothing stored on the filter.
func (a probeAnswer) lastFor(config probeConfig) (lastStored, error) {
	got := a.Config
	if a.Name != config.Name || got.Description != config.Description || got.DeliverSubject != config.DeliverSubject ||
		got.FilterSubject != config.FilterSubject || got.DeliverPolicy != jetstream.DeliverLastPolicy || a.Delivered.Consumer != 0 {
		return lastStored{}, fmt.Errorf("%w: %s, description %q, delivery subject %q, filter %q, deliver policy %s, delivered %d; want %s, %q, %q, %q, last, none",
			errProbeAnswer, a.Name, got.Description, got.DeliverSubject, got.FilterSubject, got.DeliverPolicy, a.Delivered.Consumer,
			config.Name, config.Description, config.DeliverSubject, config.FilterSubject)
	}
	if a.NumPending == 0 {
		return lastStored{}, nil
	}
	return lastStored{seq: a.Delivered.Stream + 1, stored: true}, nil
}
