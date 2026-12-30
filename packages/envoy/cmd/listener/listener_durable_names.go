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
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const durableNamesTimeout = 10 * time.Second

type durableServer struct{ client *bus.Client }

func (s durableServer) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := s.client.JS().ConsumerInfo(bus.Stream, name, nats.Context(ctx))
	eventline.APIError("durableServer.Info", "CONSUMER.INFO", err)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil, fmt.Errorf("%w: %w", consumernames.ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return protocolInfo(info), nil
}

func (s durableServer) Delete(ctx context.Context, name string) (bool, error) {
	err := s.client.JS().DeleteConsumer(bus.Stream, name, nats.Context(ctx))
	eventline.APIError("durableServer.Delete", "CONSUMER.DELETE", err)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return false, nil
	}
	return err == nil, err
}

func protocolInfo(info *nats.ConsumerInfo) *jetstream.ConsumerInfo {
	out := &jetstream.ConsumerInfo{Name: info.Name, Created: info.Created, NumAckPending: info.NumAckPending}
	out.Config.Durable = info.Config.Durable
	out.Config.DeliverPolicy = jetstream.DeliverPolicy(info.Config.DeliverPolicy)
	out.Config.OptStartSeq = info.Config.OptStartSeq
	out.Config.Metadata = info.Config.Metadata
	out.AckFloor.Stream = info.AckFloor.Stream
	return out
}

func durableNames(client *bus.Client, durable string) *consumernames.Names {
	host, _ := os.Hostname()
	naming := consumernames.DurableNaming()
	return consumernames.New(consumernames.Config{
		Store:  client.SelectionStore(),
		Server: durableServer{client},
		Prefix: naming.Prefix,
		Fixed:  naming.Fixed,
		Floor:  func(info *jetstream.ConsumerInfo) uint64 { return info.AckFloor.Stream },
		StreamID: func(ctx context.Context) (string, error) {
			info, err := client.JS().StreamInfo(bus.Stream, nats.Context(ctx))
			eventline.APIError("durableNames", "STREAM.INFO", err)
			if err != nil {
				return "", err
			}
			return info.Config.Metadata[bus.StreamIDMetadataKey], nil
		},
		CheckKey:    naming.CheckKey,
		CreateBound: durableNamesTimeout,
		Metadata:    naming.Metadata,
		Owner:       fmt.Sprintf("%s/%s/%d", durable, host, os.Getpid()),
		Adopt: func(ctx context.Context, _ string, adopted *jetstream.ConsumerInfo) error {
			create, err := jetstreamConfig(durableCreateConfig(client, adopted.Name, durable))
			if err != nil {
				return err
			}
			err = client.ConsumerAdoptable(ctx, adopted.Name, create)
			if errors.Is(err, consumernames.ErrUnexpectedConsumer) {
				return fmt.Errorf("%w: %w", errListenerDurableRefused, err)
			}
			return err
		},
		NativeFirstCreate:    true,
		NativeMissingCurrent: true,
	})
}

func durableMetadata(durable string) map[string]string {
	return consumernames.DurableNaming().Metadata(consumernames.DurableKey(durable))
}

func durableCreateConfig(client *bus.Client, name, durable string) nats.ConsumerConfig {
	config := listenerDurableConfig(client, name)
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
	info, err := client.JS().ConsumerInfo(bus.Stream, durable, nats.Context(ctx))
	eventline.APIError("durableInfo", "CONSUMER.INFO", err)
	return info, err
}

func durableInfoCounted(ctx context.Context, client *bus.Client, durable string) (info *nats.ConsumerInfo, counting bool, err error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if client.ConsumerNames() == consumernames.ModeFresh {
		watched, counted := bus.WatchCounting(ctx)
		info, err := durableInfo(watched, client, durable)
		return info, counted.Load(), err
	}
	return client.ConsumerInfoCounted(bus.Stream, durable, nats.Context(ctx))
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
	names := durableNames(client, durable)
	key := consumernames.DurableKey(durable)
	sel, err := names.Resolve(ctx, key)
	if err != nil {
		return nil, err
	}
	if sel.Record.Current == "" {
		return nil, fmt.Errorf("%w: the selection of %s names no current", nats.ErrConsumerNotFound, durable)
	}
	return ownedDurable(ctx, client, names, key, sel.Record.Current)
}

func ownedDurable(ctx context.Context, client *bus.Client, names *consumernames.Names, key, name string) (*jetstream.ConsumerInfo, error) {
	info, err := client.ConsumerInfo(ctx, name)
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

func ensureFreshDurable(ctx context.Context, client *bus.Client, durable string, acquisition *bindAcquisition, own string) (string, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	names := durableNames(client, durable)
	key := consumernames.DurableKey(durable)
	var createdHere string
	sel, created, err := names.Ensure(ctx, key, consumernames.CreateRequest{
		Create: func(ctx context.Context, name string, start consumernames.Start) (*jetstream.ConsumerInfo, error) {
			config := durableCreateConfig(client, name, durable)
			switch start.Native {
			case consumernames.NativeAll:
				config.DeliverPolicy = nats.DeliverAllPolicy
			case consumernames.NativeNew:
				config.DeliverPolicy = nats.DeliverNewPolicy
			default:
				config.DeliverPolicy, config.OptStartSeq = nats.DeliverByStartSequencePolicy, start.Seq
			}
			info, err := client.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
			eventline.APIError("ensureFreshDurable", "CONSUMER.CREATE", err)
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
			eventline.APIError("ensureFreshDurable", "STREAM.INFO", err)
			if err != nil {
				return consumernames.Start{}, err
			}
			return consumernames.Start{Seq: info.State.LastSeq + 1, Native: consumernames.NativeNew}, nil
		},
	})
	if err != nil {
		return "", err
	}
	current := sel.Record.Current
	if created && current == createdHere {
		if acquisition != nil {
			at, err := client.StreamInfoTime(bus.Stream, nats.Context(ctx))
			if err != nil {
				return "", err
			}
			acquisition.readMissing(at)
		}
		return current, nil
	}
	info, err := ownedDurable(ctx, client, names, key, current)
	if err != nil {
		return "", err
	}
	if acquisition != nil {
		read, err := natsInfo(info)
		if err != nil {
			return "", err
		}
		acquisition.read(read, info.TimeStamp, own)
	}
	return current, nil
}

func correctFreshCurrent(ctx context.Context, client *bus.Client, durable string, current jetstream.ConsumerConfig) (bool, error) {
	create, err := jetstreamConfig(durableCreateConfig(client, current.Durable, durable))
	if err != nil {
		return false, err
	}
	corrected, changed := bus.CorrectedConfig(current, create)
	if !changed {
		return false, nil
	}
	if err := client.UpdateConsumer(ctx, corrected); err != nil {
		return false, err
	}
	return true, nil
}

func correctFreshDurable(ctx context.Context, client *bus.Client, durable string, info *nats.ConsumerInfo) (*nats.ConsumerInfo, error) {
	current, err := jetstreamConfig(info.Config)
	if err != nil {
		return nil, err
	}
	changed, err := correctFreshCurrent(ctx, client, durable, current)
	if err != nil {
		return nil, err
	}
	if !changed {
		return info, nil
	}
	read, err := client.JS().ConsumerInfo(bus.Stream, info.Name, nats.Context(ctx))
	eventline.APIError("correctFreshDurable", "CONSUMER.INFO", err)
	return read, err
}
