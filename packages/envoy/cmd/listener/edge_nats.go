package main

// edge_nats.go is what an edge listener does differently on NATS, so that it runs under the edge's
// grant (natsgrant.Edge) and asks the server for nothing that grant leaves out: every connection
// names its inboxes under its machine's prefix, the main client reads the stream and never
// creates or changes it, and the start opens no role lane and publishes no Legion wake report. Its
// delivery handlers keep no role message and hand no kept lane over, and publish a delivery
// exception only on a lane the grant holds (edgeGrant). main builds the edgeGrant once, when
// ENVOY_EDGE_PROJECTS names a project, and every part of the listener that differs at the edge
// branches on it being set. A host's listener reads the stream as an edge listener's main client
// does, and differs from a shared listener in nothing else here (connectListenerBus).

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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// it lasts and which forgets it once the connect has got in (natsStart.admitted). Every listener
// but an edge one (edge nil) and a host's (cfg.HostListener) owns the stream
// (bus.ConnectOwningStream, listenerStreamOptions): it creates it when the server has none and
// keeps its configuration, and its start waits out a refusal of the connect and one of a request
// of the stream's reconcile. An edge listener's grant (natsgrant.Edge) and a host's
// (natsgrant.Host) hold no create or update of the stream, so such a listener's client owns none
// (bus.Connect), an edge listener's names its inboxes under its machine's prefix, and its start
// reads the stream in place of the reconcile (streamReader.present), on each try's client, inside
// the same wait (bus.WithStartCheck). A refusal of the connect, and a permissions or authorization
// refusal of that read (bus.ErrPublishDenied, an authorization error), are waited out; a stream the
// server does not hold, a read that timed out (streamRead, on the start's clock), or any other
// error ends the start at once, naming the stream. A try that failed closed its client, which
// stops everything it ran. Neither grant creates or raises a bucket's stream, and no listener
// creates a bucket it copies. A copied bucket the server lacks holds the start
// (awaitCopiedBuckets), except the known-session bucket (optionalCopiedBucket). A bucket held at
// fewer copies than ENVOY_NATS_REPLICAS, and a bucket the listener does not copy that the server
// lacks, end the open, naming the raise or the create the server refused (bus.EnsureKeyValue); no
// keeper raises a bucket later. Every client runs the consumer naming mode cfg read
// (bus.WithConsumerNames), which the session consumers' connection takes from it
// (connectSessionDelivery). The client is named envoy-listener and this listener's instance. In a
// test build that set publishAckWaitBuild, the client, on every branch, waits that build's wait
// for each stored publish's acknowledgement (publishAckWaitOptions); in every other build it waits
// the bus's own bound. Through natsStart.options it takes storeRequestWaitBuild's wait as its
// request wait, its start's hang guard and its bucket reads' bound, except that in a build whose
// route budget is above production, listenerRequestWaitOptions' scaled request wait comes later in
// start.extra and wins for the request wait; every deployed build keeps the bus's 10 s, 36 s and
// 10 s.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// it lasts and which forgets it once the connect has got in (natsStart.admitted). Every listener
// but an edge one (edge nil) owns the stream (bus.ConnectOwningStream, listenerStreamOptions): it
// creates it when the server has none and keeps its configuration, and its start waits out a
// refusal of the connect and one of a request of the stream's reconcile. An edge listener's grant
// holds no create or update of the stream, so its client owns none (bus.Connect), names its
// inboxes under its machine's prefix, and its start reads the stream in place of the reconcile
// (edgeStreamPresent), on each try's client, inside the same wait (bus.WithStartCheck). A refusal
// of the connect, and a permissions or authorization refusal of that read (bus.ErrPublishDenied,
// an authorization error), are waited out; a stream the server does not hold, a read that timed
// out (edgeStreamRead, on the start's clock), or any other error ends the start at once, naming
// the stream. A try that failed closed its client, which stops everything it ran. Its grant
// creates and raises no bucket's stream either, and no listener creates a bucket it copies.
// A copied bucket the server lacks holds the start (awaitCopiedBuckets), except the known-session
// bucket (optionalCopiedBucket). A bucket held at fewer copies than ENVOY_NATS_REPLICAS, and a
// bucket the listener does not copy that the server lacks, end the open, naming the raise or the
// create the server refused (bus.EnsureKeyValue); no keeper raises a bucket later. Either client
// runs the consumer naming mode cfg read (bus.WithConsumerNames), which the session consumers'
// connection takes from it (connectSessionDelivery). The client is named envoy-listener and this
// listener's instance. In a test build that set publishAckWaitBuild, the client, on either branch,
// waits that build's wait for each stored publish's acknowledgement (publishAckWaitOptions); in
// every other build it waits the bus's own bound. Through natsStart.options it takes
// storeRequestWaitBuild's wait as its request wait, its start's hang guard and its bucket reads'
// bound, except that in a build whose route budget is above production,
// listenerRequestWaitOptions' scaled request wait comes later in start.extra and wins for the
// request wait; every deployed build keeps the bus's 10 s, 36 s and 10 s.
=======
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func connectListenerBus(cfg config.Service, edge *edgeGrant, instance string, start *natsStart) (*bus.Client, error) {
	options := listenerClientOptions(cfg)
	if edge != nil {
		options = slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithSilentCutDetection(), bus.WithConsumerNames(cfg.ConsumerNames)})
	}
	name := bus.WithName("envoy-listener " + instance)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	var reader streamReader
	switch {
	case edge != nil:
		reader = edgeReader
	case cfg.HostListener:
		reader = hostReader
	default:
		return bus.ConnectOwningStream(cfg.NATSURLs, slices.Concat(listenerStreamOptions(cfg), []bus.ConnectOption{name}, publishAckWaitOptions(), start.options())...)
	}
	readStream := bus.WithStartCheck(func(client *bus.Client) error { return reader.present(client, start.clock, streamRead) })
	return bus.Connect(cfg.NATSURLs, slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithSilentCutDetection(), name, bus.WithConsumerNames(cfg.ConsumerNames), readStream}, publishAckWaitOptions(), start.options())...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	if edge == nil {
		return bus.ConnectOwningStream(cfg.NATSURLs, slices.Concat(listenerStreamOptions(cfg), []bus.ConnectOption{name}, publishAckWaitOptions(), start.options())...)
	}
	readStream := bus.WithStartCheck(func(client *bus.Client) error { return edgeStreamPresent(client, start.clock, edgeStreamRead) })
	return bus.Connect(cfg.NATSURLs, slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithSilentCutDetection(), name, bus.WithConsumerNames(cfg.ConsumerNames), readStream}, publishAckWaitOptions(), start.options())...)
=======
	readStream := bus.WithStartCheck(func(client *bus.Client) error { return bus.StreamPresent(client, start.clock, listenerStreamRead) })
	return bus.Connect(cfg.NATSURLs, slices.Concat(options, []bus.ConnectOption{name, readStream}, publishAckWaitOptions(), start.options())...)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// streamReader is a listener whose grant holds no create or update of the stream, so its start
// reads the stream and owns none (connectListenerBus), as its refusals name it: mode is the setting
// that makes it one, and who the listener it is.
type streamReader struct{ mode, who string }

// edgeReader is an edge listener (ENVOY_EDGE_PROJECTS, natsgrant.Edge), and hostReader a host's
// (ENVOY_LISTENER_ROLE=host, natsgrant.Host).
var (
	edgeReader = streamReader{mode: "edge mode", who: "an edge listener"}
	hostReader = streamReader{mode: bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost, who: "a host's listener"}
)

// streamRead bounds a reader's read of the stream at its start, on the start's clock
// (natsStart.clock): the process's in main, and in a test of the start the held fake it moves
// (heldStart), so the read's deadline costs the test no wall time.
const streamRead = 10 * time.Second

// present reads the stream's info within timeout on c and answers nil when the server holds it. A
// stream the server does not hold is refused naming it: the reader may not create one, and a
// shared listener creates it. A read that failed otherwise is refused naming the stream and the
// connection's last error, which is the server's refusal when the grant did not let the listener
// read the answer: a subscription to its own inboxes refused names the inbox prefix there. Both
// errors are wrapped, so the start's wait (bus.WithStartCheck) finds a refusal of the credential in
// either: the read's own refusal (bus.ErrPublishDenied), or an authorization violation the
// connection met while the read waited, as when the server took the reader's user away, which
// reaches the read only as the connection's last error beside a closed connection or a timeout. A
// read lost at the drop waits for that connection's reconnect or close before reading its last
// error: an authorization refusal can arrive only at the reconnect handshake. This caller's wait
// holds nothing and stays within the read's existing deadline on c (clock.WithShownTimeout),
// including on a test's fake clock.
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
		return fmt.Errorf("%s: the server holds no %s stream, and %s may not create it: a shared listener creates it", r.mode, bus.Stream, r.who)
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// edgeStreamRead bounds an edge listener's read of the stream at its start, on the start's clock
// (natsStart.clock): the process's in main, and in a test of the start the held fake it moves
// (heldStart), so the read's deadline costs the test no wall time.
const edgeStreamRead = 10 * time.Second

// edgeStreamPresent reads the stream's info within timeout on c and answers nil when the server
// holds it. A stream the server does not hold is refused naming it: an edge listener may not create
// one (natsgrant.Edge), and a shared listener or Dispatch, whose grants may, creates it. A read that
// failed otherwise is refused naming the stream and the connection's last error, which is the
// server's refusal when the grant did not let the listener read the answer: a subscription to its
// own inboxes refused names the inbox prefix there. Both errors are wrapped, so the start's wait
// (bus.WithStartCheck) finds a refusal of the credential in either: the read's own refusal
// (bus.ErrPublishDenied), or an authorization violation the connection met while the read waited,
// as when the server took the edge's user away, which reaches the read only as the connection's
// last error beside a closed connection or a timeout. The read's deadline is armed on c, the
// start's clock, and shown to nats.go as one it can read (clock.WithShownTimeout): on the
// process's clock it is the deadline itself, and on a test's fake, which keeps its own to itself,
// one that bounds nothing, so the read ends where the test moves the fake.
func edgeStreamPresent(client *bus.Client, c clock.Timeouts, timeout time.Duration) error {
	ctx, cancel := clock.WithShownTimeout(c, context.Background(), timeout)
	defer cancel()
	_, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nats.ErrStreamNotFound):
		return fmt.Errorf("edge mode: the server holds no %s stream, and an edge listener may not create it: a shared listener or Dispatch creates it", bus.Stream)
	}
	if last := client.Connection().LastError(); last != nil {
		return fmt.Errorf("edge mode: read the %s stream: %w (the connection's last error: %w)", bus.Stream, err, last)
	}
	return fmt.Errorf("edge mode: read the %s stream: %w", bus.Stream, err)
}
=======
// listenerStreamRead bounds a listener's read of the stream at its start (bus.StreamPresent), on
// the start's clock (natsStart.clock): the process's in main, and in a test of the start the held
// fake it moves (heldStart), so the read's deadline costs the test no wall time.
const listenerStreamRead = 10 * time.Second
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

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
