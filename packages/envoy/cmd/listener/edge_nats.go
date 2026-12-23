package main

// Edge listeners have no grant for the role lane or the delivery lease. They use their
// machine's inbox prefix and publish only to subjects in their grant.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsgrant"
)

// Hosts and edge listeners read the stream instead of reconciling it because
// their grants cannot create or update it.
func connectListenerBus(cfg config.Service, edge *edgeGrant, instance string, start *natsStart) (*bus.Client, error) {
	name := bus.WithName("envoy-listener " + instance)
	var reader streamReader
	switch {
	case edge != nil:
		reader = edgeReader
	case cfg.HostListener:
		reader = hostReader
	default:
		return bus.ConnectOwningStream(cfg.NATSURLs, slices.Concat(listenerStreamOptions(cfg), []bus.ConnectOption{name}, publishAckWaitOptions(), start.options())...)
	}
	readStream := bus.WithStartCheck(func(client *bus.Client) error {
		if err := reader.present(client, start.clock, streamRead); err != nil {
			return streamReadFailed{err}
		}
		return nil
	})
	return bus.Connect(cfg.NATSURLs, slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithSilentCutDetection(), name, bus.WithConsumerNames(cfg.ConsumerNames), readStream}, publishAckWaitOptions(), start.options())...)
}

// The wrapper distinguishes a stream read from an earlier dial refusal when
// the connection's final attempt contains both errors.
type streamReadFailed struct{ err error }

func (e streamReadFailed) Error() string { return e.err.Error() }
func (e streamReadFailed) Unwrap() error { return e.err }

type streamReader struct{ mode, who string }

var (
	edgeReader = streamReader{mode: "edge mode", who: "an edge listener"}
	hostReader = streamReader{mode: bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost, who: "a host's listener"}
)

const streamRead = 10 * time.Second

type missingNotificationStream struct{ reader streamReader }

func (e missingNotificationStream) Error() string {
	return fmt.Sprintf("%s: the server holds no %s stream, and %s may not create it: a shared listener creates it", e.reader.mode, bus.Stream, e.reader.who)
}

var errEdgeStreamMissing = missingNotificationStream{edgeReader}

const edgeStreamMissingLine = "notification stream not held by the NATS server, and an edge listener may not create it; retrying until a shared listener creates it"

// A lost read can get its authorization refusal at the next handshake. Wait for that
// connection's result only within the read's original deadline.
func (r streamReader) present(client *bus.Client, c clock.Timeouts, timeout time.Duration) error {
	ctx, cancel := clock.WithShownTimeout(c, context.Background(), timeout)
	defer cancel()
	conn := client.Connection()
	reconnected := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(reconnected)
	_, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nats.ErrStreamNotFound):
		return missingNotificationStream{r}
	}
	if errors.Is(err, bus.ErrRequestLostWithConnection) {
		select {
		case <-reconnected:
		case <-ctx.Done():
		}
	}
	if last := conn.LastError(); last != nil {
		return fmt.Errorf("%s: read the %s stream: %w (the connection's last error: %w)", r.mode, bus.Stream, err, last)
	}
	return fmt.Errorf("%s: read the %s stream: %w", r.mode, bus.Stream, err)
}

// edgeGrant is an edge listener's own NATS grant (natsgrant.Edge) as the listener holds itself to
// it, beside the server's refusal of every subject the grant leaves out: its machine's inbox
// prefix, the subjects it publishes, and the count of the delivery exceptions it withheld because
// their lane is not among them (withhold). Only an edge listener holds one; every other listener's
// is nil, and each method answers for it as that listener does.
type edgeGrant struct {
	// inboxPrefix is natsgrant.EdgeInboxPrefix(machine id).
	inboxPrefix string
	// publish is natsgrant.Edge(machine id, ENVOY_EDGE_PROJECTS).Publish.
	publish []string
	// withheld is envoy_edge_exceptions_withheld_total{topic_prefix, reason}.
	withheld *metrics.Counter
}

// newEdgeGrant is the grant of the edge listener of machineID serving projects, counting what it
// withholds on met. It refuses what natsgrant.Edge refuses: a machine id holding a space, a
// wildcard, a control character or '%', and a project list config.Load would not have read. It
// takes a dotted machine id, such as a fully qualified host name: its inbox prefix spells the id as
// its durable does (natsgrant.EdgeInboxPrefix, bus.ListenerSpelling), so the prefix is one token.
func newEdgeGrant(machineID string, projects []string, met *metrics.Registry) (*edgeGrant, error) {
	grant, err := natsgrant.Edge(machineID, projects)
	if err != nil {
		return nil, fmt.Errorf("edge mode: the edge listener's grant for ENVOY_MACHINE_ID %q and ENVOY_EDGE_PROJECTS %q: %w", machineID, strings.Join(projects, ","), err)
	}
	return &edgeGrant{
		inboxPrefix: natsgrant.EdgeInboxPrefix(machineID),
		publish:     grant.Publish,
		withheld: met.NewCounter("envoy_edge_exceptions_withheld_total",
			"Delivery exceptions the edge listener did not publish because its NATS grant holds no publish of their lane, by the topic prefix of the message each reports and its reason; the message is finalized as if the exception had gone out"),
	}, nil
}

// connectOptions are the options every NATS connection of the listener takes, the main client's
// and the session consumers' alike: an edge listener's inbox prefix, the one inbox family its
// grant subscribes, and stream message reads of its buckets, since its grant holds no direct get
// (bus.WithStreamMessageReads); none for every other listener.
func (g *edgeGrant) connectOptions() []bus.ConnectOption {
	if g == nil {
		return nil
	}
	return []bus.ConnectOption{bus.WithInboxPrefix(g.inboxPrefix), bus.WithStreamMessageReads()}
}

// publishesException reports whether the listener publishes item's delivery exception: whether
// the exception's lane (bus.ExceptionTopicPrefix followed by item.Topic) is under one of its
// grant's publish entries, which every other listener's (a nil grant) is. The edge's grant
// publishes the exception lanes of the agent subjects and of its projects' role subjects, so what
// it does not publish is the report of a fan-out refusal on any other topic a session follows - a
// GitHub or Dispatch event whose delivery mode the session does not advertise, or that no one can
// read (fanoutRefusalOutcome) - and the refusal of a role topic that names none of its projects.
// The server would refuse that publish, and the listener would log exceptionPublishFailedLine,
// which the deployed publish-failure alarm matches, for a lane the grant leaves out on purpose.
func (g *edgeGrant) publishesException(item contracts.Envelope) bool {
	if g == nil {
		return true
	}
	lane := bus.ExceptionTopicPrefix + item.Topic
	return slices.ContainsFunc(g.publish, func(entry string) bool { return bus.SubjectContains(entry, lane) })
}

// withhold counts and logs item's delivery exception for reason as withheld, in place of its
// publish, when publishesException answered false. The delivery it reports is finalized as it
// would be had it gone out: the message is acknowledged, undelivered to that session.
func (g *edgeGrant) withhold(logger *logging.Logger, item contracts.Envelope, reason string) {
	g.withheld.Inc([2]string{"topic_prefix", metrics.TopicPrefix(item.Topic)}, [2]string{"reason", reason})
	logger.Info("edge listener withheld a delivery exception its grant does not publish",
		slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("reason", reason))
}
