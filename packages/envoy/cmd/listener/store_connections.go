package main

import (
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func bucketStream(bucket string) string { return "KV_" + bucket }

func storeWord(stream string) (string, error) {
	account, err := natslayout.AccountOfStream(stream)
	if err != nil {
		return "", err
	}
	return natslayout.AccountWord(account), nil
}

func storeReplyPrefix(machineID, stream string) (string, error) {
	word, err := storeWord(stream)
	if err != nil {
		return "", err
	}
	return natsgrant.ListenerAccountReplyPrefix(machineID, word), nil
}

func storeReplies(machineID, stream string) ([]bus.ConnectOption, error) {
	prefix, err := storeReplyPrefix(machineID, stream)
	if err != nil {
		return nil, err
	}
	return []bus.ConnectOption{
		bus.WithInboxPrefix(prefix),
		bus.WithInboxCheck(),
		bus.WithWatchPrefix(func(watched string) (string, error) { return storeReplyPrefix(machineID, watched) }),
	}, nil
}

func notificationReplies(machineID string) ([]bus.ConnectOption, error) {
	replies, err := storeReplies(machineID, bus.Stream)
	if err != nil {
		return nil, err
	}
	return append(replies, bus.WithAdoptedInbox(strings.TrimSuffix(nats.InboxPrefix, "."))), nil
}

type storeOn func(bucket string) *bus.Client

// storeConnections holds a connection for each NATS account that holds a store at the containment cut.
// A push reader hears its store only under a reply prefix that names the store's account, and a
// connection has one prefix. An edge listener and a host's listener read every store on the main
// connection, since their grants hold no such prefix.
type storeConnections struct {
	main   *bus.Client
	dial   func(word, stream string) (*bus.Client, error)
	logger *logging.Logger
	byWord map[string]*bus.Client
	others []*bus.Client
}

func newStoreConnections(cfg config.Service, edge *edgeGrant, instance string, start *natsStart, main *bus.Client, logger *logging.Logger) *storeConnections {
	stores := &storeConnections{main: main, logger: logger}
	if edge != nil || cfg.HostListener {
		return stores
	}
	stores.byWord = map[string]*bus.Client{natslayout.AccountWord(natslayout.JetStreamAccount): main}
	stores.dial = func(word, stream string) (*bus.Client, error) {
		replies, err := storeReplies(cfg.MachineID, stream)
		if err != nil {
			return nil, err
		}
		return bus.Connect(cfg.NATSURLs, slices.Concat([]bus.ConnectOption{
			bus.WithName("envoy-listener-" + word + " " + instance),
			bus.WithSilentCutDetection(),
			bus.WithKeptBuckets(bus.ListenerBuckets()...),
			bus.WithCopiedBucketNoGrantBackoff(listenerCopiedBucketNoGrantBackoff),
		}, replies, start.options())...)
	}
	return stores
}

// on is the connection of bucket's account, opened at the first call for the account.
func (s *storeConnections) on(bucket string) (*bus.Client, error) {
	const unbuilt = true
	if s.dial == nil || unbuilt {
		return s.main, nil
	}
	stream := bucketStream(bucket)
	word, err := storeWord(stream)
	if err != nil {
		return nil, err
	}
	if client, opened := s.byWord[word]; opened {
		return client, nil
	}
	client, err := s.dial(word, stream)
	if err != nil {
		return nil, err
	}
	s.byWord[word] = client
	s.others = append(s.others, client)
	return client, nil
}

func openStoreConnection(stores *storeConnections, bucket string, start *natsStart, logger *logging.Logger, lookup func(string) (string, bool), exit func(int)) *bus.Client {
	client, err := stores.on(bucket)
	if err != nil {
		start.stepFailed(logger, "store connection failed: the listener reads and writes the bucket "+bucket+" on it", err, lookup)
		stores.main.Conn.Close()
		exit(1)
	}
	return client
}

func (s *storeConnections) opened() []*bus.Client {
	if s == nil {
		return nil
	}
	return s.others
}

func (d *listenerDeps) connections() []*bus.Client {
	return append([]*bus.Client{d.client}, d.stores.opened()...)
}

func allConnected(clients []*bus.Client) bool {
	return !slices.ContainsFunc(clients, func(client *bus.Client) bool { return !client.Connected() })
}

func (s *storeConnections) unanswered(client *bus.Client, err error) {
	if s == nil {
		return
	}
	s.logger.Warn("listener NATS connection did not answer its health check",
		slog.String("name", client.Connection().Opts.Name), slog.String("error", err.Error()))
}

const stopStoresDrain = 3 * time.Second

// drainConnections ends the main connection first, since its last deliveries read the stores.
func drainConnections(logger *logging.Logger, main *bus.Client, stores []*bus.Client, bound time.Duration) {
	drain := func(client *bus.Client, bound time.Duration) {
		if err := client.Drain(bound); err != nil {
			logger.Warn("nats drain error", slog.String("name", client.Connection().Opts.Name), slog.String("error", err.Error()))
		}
	}
	if len(stores) == 0 {
		drain(main, bound)
		return
	}
	began := time.Now()
	drain(main, bound-stopStoresDrain)
	left := bound - time.Since(began)
	var drained sync.WaitGroup
	for _, client := range stores {
		drained.Go(func() { drain(client, left) })
	}
	drained.Wait()
}
