package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
)

const durableNamesTimeout = 10 * time.Second

type durableServer struct {
	conns *durableConns
}

func (s *durableServer) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	conn, done, err := s.conn(ctx, name)
	if err != nil {
		return nil, err
	}
	defer done()
	info, err := conn.JS().ConsumerInfo(bus.Stream, name, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil, fmt.Errorf("%w: %w", consumernames.ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return protocolInfo(info), nil
}

func (s *durableServer) Delete(ctx context.Context, name string) (bool, error) {
	conn, done, err := s.deleteConn(ctx, name)
	if err != nil {
		return false, err
	}
	defer done()
	err = conn.JS().DeleteConsumer(bus.Stream, name, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return false, nil
	}
	return err == nil, err
}

// conn is the connection for name's info, and what to call once the call is done: the intake
// connection the listener holds for name, else deleteConn's.
func (s *durableServer) conn(ctx context.Context, name string) (*bus.Client, func(), error) {
	if held := s.conns.held(name); held != nil {
		return held, func() {}, nil
	}
	return s.deleteConn(ctx, name)
}

// deleteConn is the connection for name's info and delete, and what to call once the call is done:
// the listener's own client for the durable's fixed name, left open, else a cleanup connection of
// name's generation (durableConns.cleanup), closed when done.
func (s *durableServer) deleteConn(ctx context.Context, name string) (*bus.Client, func(), error) {
	if name == s.conns.durable {
		return s.conns.client, func() {}, nil
	}
	conn, err := s.conns.cleanup(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	return conn, conn.Close, nil
}

// protocolInfo is the part of info the protocol reads (consumernames.Names): the name, the start
// policy and sequence, the metadata and the ack floor.
func protocolInfo(info *nats.ConsumerInfo) *jetstream.ConsumerInfo {
	out := &jetstream.ConsumerInfo{Name: info.Name, Created: info.Created, NumAckPending: info.NumAckPending}
	out.Config.Durable = info.Config.Durable
	out.Config.DeliverPolicy = jetstream.DeliverPolicy(info.Config.DeliverPolicy)
	out.Config.OptStartSeq = info.Config.OptStartSeq
	out.Config.Metadata = info.Config.Metadata
	out.AckFloor.Stream = info.AckFloor.Stream
	return out
}

func durableNames(client *bus.Client, durable string) (*consumernames.Names, *durableServer) {
	host, _ := os.Hostname()
	conns := connsOf(client, durable)
	server := &durableServer{conns: conns}
	naming := consumernames.DurableNaming()
	return consumernames.New(consumernames.Config{
		Store:  client.SelectionStore(),
		Server: server,
		Prefix: naming.Prefix,
		Fixed:  naming.Fixed,
		Floor:  func(info *jetstream.ConsumerInfo) uint64 { return info.AckFloor.Stream },
		StreamID: func(ctx context.Context) (string, error) {
			info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
			if err != nil {
				return "", err
			}
			return info.Config.Metadata[bus.StreamIDMetadataKey], nil
		},
		CheckKey:    naming.CheckKey,
		CreateBound: durableNamesTimeout,
		Metadata:    naming.Metadata,
		Owner:       fmt.Sprintf("%s/%s/%d", durable, host, os.Getpid()),
		Reserved: conns.reserved,
		Adopt: func(ctx context.Context, _ string, _ consumernames.Op, adopted *jetstream.ConsumerInfo) error {
			conn, err := conns.intake(ctx, adopted.Name)
			if err != nil {
				return err
			}
			create, err := jetstreamConfig(durableCreateConfig(client, adopted.Name, durable, nil))
			if err != nil {
				return err
			}
			err = conn.ConsumerAdoptable(ctx, adopted.Name, create)
			if errors.Is(err, consumernames.ErrUnexpectedConsumer) {
				return fmt.Errorf("%w: %w", errListenerDurableRefused, err)
			}
			return err
		},
		NativeFirstCreate:    true,
		NativeMissingCurrent: true,
	}), server
}

func durableMetadata(durable string) map[string]string {
	return consumernames.DurableNaming().Metadata(consumernames.DurableKey(durable))
}

func durableCreateConfig(client *bus.Client, name, durable string, subjects []string) nats.ConsumerConfig {
	config := listenerDurableConfig(client, name, subjects)
	config.Metadata = durableMetadata(durable)
	return config
}

func jetstreamConfig(config nats.ConsumerConfig) (jetstream.ConsumerConfig, error) {
	var out jetstream.ConsumerConfig
	data, err := json.Marshal(config)
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		return jetstream.ConsumerConfig{}, fmt.Errorf("listener durable %s's configuration as the jetstream package types it: %w", config.Durable, err)
	}
	return out, nil
}

func boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, durableNamesTimeout)
}

func durableInfo(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if client.ConsumerNames() == consumernames.ModeFresh {
		info, err := freshDurableInfo(ctx, client, durable)
		if err != nil {
			return nil, err
		}
		return natsInfo(info)
	}
	return client.JS().ConsumerInfo(bus.Stream, durable, nats.Context(ctx))
}

func durableInfoWithTime(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, time.Time, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if client.ConsumerNames() == consumernames.ModeFresh {
		info, err := freshDurableInfo(ctx, client, durable)
		if err != nil {
			return nil, time.Time{}, err
		}
		read, err := natsInfo(info)
		if err != nil {
			return nil, time.Time{}, err
		}
		return read, info.TimeStamp, nil
	}
	return client.ConsumerInfoWithTime(bus.Stream, durable, nats.Context(ctx))
}

func freshDurableInfo(ctx context.Context, client *bus.Client, durable string) (*jetstream.ConsumerInfo, error) {
	names, server := durableNames(client, durable)
	key := consumernames.DurableKey(durable)
	sel, err := names.Resolve(ctx, key)
	if err != nil {
		return nil, err
	}
	if sel.Record.Current == "" {
		return nil, fmt.Errorf("%w: the selection of %s names no current", nats.ErrConsumerNotFound, durable)
	}
	return ownedDurable(ctx, names, server, key, sel.Record.Current)
}

func ownedDurable(ctx context.Context, names *consumernames.Names, server *durableServer, key, name string) (*jetstream.ConsumerInfo, error) {
	conn, done, err := server.conn(ctx, name)
	if err != nil {
		return nil, err
	}
	defer done()
	info, err := conn.ConsumerInfo(ctx, name)
	var refused *jetstream.APIError
	if errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
		return nil, fmt.Errorf("%w: %w", nats.ErrConsumerNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	if err := names.Owns(key, info); err != nil {
		return nil, err
	}
	return info, nil
}

func natsInfo(info *jetstream.ConsumerInfo) (*nats.ConsumerInfo, error) {
	var out nats.ConsumerInfo
	data, err := json.Marshal(info)
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("listener durable %s's info as the nats package types it: %w", info.Name, err)
	}
	return &out, nil
}

func ensureFreshDurable(ctx context.Context, client *bus.Client, durable string, subjects []string, acquisition *bindAcquisition) (string, *bus.Client, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	names, server := durableNames(client, durable)
	conns := server.conns
	key := consumernames.DurableKey(durable)
	var createdHere string
	sel, created, err := names.Ensure(ctx, key, consumernames.CreateRequest{
		Create: func(ctx context.Context, name string, start consumernames.Start) (*jetstream.ConsumerInfo, error) {
			config := durableCreateConfig(client, name, durable, subjects)
			switch start.Native {
			case consumernames.NativeAll:
				config.DeliverPolicy = nats.DeliverAllPolicy
			case consumernames.NativeNew:
				config.DeliverPolicy = nats.DeliverNewPolicy
			default:
				config.DeliverPolicy, config.OptStartSeq = nats.DeliverByStartSequencePolicy, start.Seq
			}
			conn := conns.held(name)
			if conn == nil {
				return nil, fmt.Errorf("consumer names: no connection is reserved for %s", name)
			}
			info, err := conn.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
			var api *nats.APIError
			switch {
			case err == nil:
				createdHere = name
				return protocolInfo(info), nil
			case errors.As(err, &api) && api.ErrorCode == nats.ErrorCode(jetstream.JSErrCodeMaximumConsumersLimit):
				return nil, fmt.Errorf("%w: %w", consumernames.ErrConsumerLimit, err)
			case errors.As(err, &api):
				return nil, &jetstream.APIError{Code: api.Code, ErrorCode: jetstream.ErrorCode(api.ErrorCode), Description: api.Description}
			}
			return nil, err
		},
		First: func(ctx context.Context) (consumernames.Start, error) {
			info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
			if err != nil {
				return consumernames.Start{}, err
			}
			return consumernames.Start{Seq: info.State.LastSeq + 1, Native: consumernames.NativeNew}, nil
		},
	})
	if err != nil {
		return "", nil, err
	}
	current := sel.Record.Current
	conn, err := conns.intake(ctx, current)
	if err != nil {
		return "", nil, err
	}
	if created && current == createdHere {
		if acquisition != nil {
			at, err := client.StreamInfoTime(bus.Stream, nats.Context(ctx))
			if err != nil {
				return "", nil, err
			}
			acquisition.readMissing(at)
		}
		return current, conn, nil
	}
	info, err := ownedDurable(ctx, names, server, key, current)
	if err != nil {
		return "", nil, err
	}
	if acquisition != nil {
		read, err := natsInfo(info)
		if err != nil {
			return "", nil, err
		}
		acquisition.read(read, info.TimeStamp, conn.SubSubject())
	}
	create, err := jetstreamConfig(durableCreateConfig(client, current, durable, subjects))
	if err != nil {
		return "", nil, err
	}
	if corrected, changed := bus.CorrectedConfig(info.Config, create); changed {
		if err := conn.UpdateConsumer(ctx, corrected); err != nil {
			return "", nil, err
		}
	}
	return current, conn, nil
}
