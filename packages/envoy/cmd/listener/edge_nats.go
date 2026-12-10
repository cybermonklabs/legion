package main

// edge_nats.go is what an edge listener does differently on NATS, so that it runs under the edge's
// grant (natsgrant.Edge) and asks the server for nothing that grant leaves out: every connection
// names its inboxes under its machine's prefix, the main client reads the stream and never
// creates or changes it, and the start opens no role lane, publishes no Legion wake report and
// runs no task relay (startTaskRelay). Its
// delivery handlers keep no role message and hand no kept lane over, and publish a delivery
// exception only on a lane the grant holds (edgeGrant). main builds the edgeGrant once, when
// ENVOY_EDGE_PROJECTS names a project, and every part of the listener that differs at the edge
// branches on it being set.

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsgrant"
)

// connectListenerBus opens the listener's main client as instance. Its start, every listener's, an
// edge one's included, waits out a refusal of its credential for up to start's wait (natsStart.options,
// bus.WithCredentialWait), handing each refusal to start, which /healthz answers 503 naming while
// it lasts and which forgets it once the connect has got in (natsStart.admitted). No listener makes
// or changes a stream or a bucket: the provisioning step makes every store at its row's copies and
// limits (envoy-infra topology apply), and no listener's grant allows a create or an update. So
// every listener connects with bus.Connect, and its start reads the stream (bus.StreamPresent, the
// one start check of every serving program), on each try's client, inside the same wait
// (bus.WithStartCheck). A refusal of the connect, and a permissions or authorization refusal of
// that read (bus.ErrPublishDenied, an authorization error), are waited out; a stream the server
// does not hold (bus.ErrStreamMissing), a read that timed out (listenerStreamRead, on the start's
// clock), or any other error ends the start at once, naming the stream. A try that failed closed its
// client, which stops everything it ran. A copied bucket the server lacks holds the start
// (awaitCopiedBuckets), except the known-session bucket (optionalCopiedBucket), and a bucket the
// listener does not copy that the server lacks ends the open, naming the bucket
// (bus.ErrBucketMissing).
// An edge listener (edge not nil) names its inboxes under its machine's prefix
// (edgeGrant.connectOptions); every other takes listenerClientOptions. Either client runs the
// consumer naming mode cfg read (bus.WithConsumerNames), which the session consumers' connection
// takes from it (connectSessionDelivery). The client is named envoy-listener and this listener's
// instance. In a test build that set publishAckWaitBuild, the client, on either branch, waits that
// build's wait for each stored publish's acknowledgement (publishAckWaitOptions); in every other
// build it waits the bus's own bound. Through natsStart.options it takes storeRequestWaitBuild's
// wait as its request wait, its start's hang guard and its bucket reads' bound, except that in a
// build whose route budget is above production, listenerRequestWaitOptions' scaled request wait
// comes later in start.extra and wins for the request wait; every deployed build keeps the bus's
// 10 s, 36 s and 10 s.
func connectListenerBus(cfg config.Service, edge *edgeGrant, instance string, start *natsStart) (*bus.Client, error) {
	options := listenerClientOptions(cfg)
	if edge != nil {
		options = slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithSilentCutDetection(), bus.WithConsumerNames(cfg.ConsumerNames)})
	}
	name := bus.WithName("envoy-listener " + instance)
	readStream := bus.WithStartCheck(func(client *bus.Client) error { return bus.StreamPresent(client, start.clock, listenerStreamRead) })
	return bus.Connect(cfg.NATSURLs, slices.Concat(options, []bus.ConnectOption{name, readStream}, publishAckWaitOptions(), start.options())...)
}

// listenerStreamRead bounds a listener's read of the stream at its start (bus.StreamPresent), on
// the start's clock (natsStart.clock): the process's in main, and in a test of the start the held
// fake it moves (heldStart), so the read's deadline costs the test no wall time.
const listenerStreamRead = 10 * time.Second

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
