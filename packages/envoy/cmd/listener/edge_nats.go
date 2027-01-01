package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolerules"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func connectListenerBus(cfg config.Service, edge *edgeGrant, instance string, start *natsStart) (*bus.Client, error) {
	name := bus.WithName(listenerConnectionName(instance, os.LookupEnv))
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
	return bus.Connect(cfg.NATSURLs, slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithSilentCutDetection(), bus.WithKeptSearchesInTurn(), name, bus.WithConsumerNames(cfg.ConsumerNames), bus.WithSourceCheck(cfg.SourceCheck), readStream}, publishAckWaitOptions(), start.options())...)
}

// listenerConnectionName tells whoever reads the hub's list of connections which rules about roles this
// listener keeps, and whether it reads who serves a role. The program that moves a group reads it there.
func listenerConnectionName(instance string, environment func(string) (string, bool)) string {
	keys := "no"
	if readsRoleKeys(environment) {
		keys = "yes"
	}
	return fmt.Sprintf("envoy-listener %s role-rules=%d role-keys=%s", instance, rolerules.RoleRules, keys)
}

func connectRelaySockets(cfg config.Service, edge *edgeGrant, start *natsStart) (*bus.Client, error) {
	return bus.Connect(cfg.NATSURLs, slices.Concat(edge.connectOptions(), []bus.ConnectOption{bus.WithName("envoy-relay-sockets"), bus.WithSilentCutDetection()}, start.options())...)
}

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

func (r streamReader) present(client *bus.Client, c clock.Timeouts, timeout time.Duration) error {
	ctx, cancel := clock.WithShownTimeout(c, context.Background(), timeout)
	defer cancel()
	conn := client.Connection()
	reconnected := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(reconnected)
	_, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
	eventline.APIError("streamReader.present", "STREAM.INFO", err)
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

type edgeGrant struct {
	inboxPrefix string
	publish     []string
	withheld    *metrics.Counter
}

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

func (g *edgeGrant) connectOptions() []bus.ConnectOption {
	if g == nil {
		return nil
	}
	return []bus.ConnectOption{bus.WithInboxPrefix(g.inboxPrefix), bus.WithStreamMessageReads()}
}

func (g *edgeGrant) publishesException(item contracts.Envelope) bool {
	if g == nil {
		return true
	}
	lane := bus.ExceptionTopicPrefix + item.Topic
	return slices.ContainsFunc(g.publish, func(entry string) bool { return bus.SubjectContains(entry, lane) })
}

func (g *edgeGrant) withhold(logger *logging.Logger, item contracts.Envelope, reason string) {
	g.withheld.Inc([2]string{"topic_prefix", metrics.TopicPrefix(item.Topic)}, [2]string{"reason", reason})
	logger.Info("edge listener withheld a delivery exception its grant does not publish",
		slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("reason", reason))
}
