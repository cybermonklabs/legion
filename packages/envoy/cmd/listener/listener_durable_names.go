// The listener's own durable in the fresh consumer naming mode: a fourth family of the selection
// record. Its logical name is the durable's, bus.ListenerDurable(machine id); each creation gets the
// physical name <durable>~<random> (consumernames.FreshName); and its record is kept in the session
// consumers' selection bucket under consumernames.DurableKey(durable), a key no session's is. In the
// fixed mode, the default, the durable is named as before and nothing here runs.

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

// durableNamesTimeout bounds the selection steps of a durable call whose caller gives no deadline:
// the start's check and bind, as the JetStream handle's own wait bounds each of today's reads.
const durableNamesTimeout = 10 * time.Second

// durableNamesClock is the clock the steps on the listener's durable's record read
// (consumernames.Config.Now), the age of the record's last write among them, which durableRead
// renews past consumernames.RecordRenewAge: the real clock. Only a test moves it, to read a record
// as older than it is.
var durableNamesClock = time.Now

// durableServer is the listener's durables on the stream as consumernames.Server, through the
// client's JetStream handle, so a read the grant refuses is bus.ErrPublishDenied as today's is.
type durableServer struct{ client *bus.Client }

func (s durableServer) Info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := s.client.JS().ConsumerInfo(bus.Stream, name, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil, fmt.Errorf("%w: %w", consumernames.ErrNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	return protocolInfo(info), nil
}

func (s durableServer) Delete(ctx context.Context, name string) error {
	err := s.client.JS().DeleteConsumer(bus.Stream, name, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil
	}
	return err
}

// protocolInfo is the part of info the protocol reads (consumernames.Names): the name, the start
// policy and sequence, the metadata and the ack floor.
func protocolInfo(info *nats.ConsumerInfo) *jetstream.ConsumerInfo {
	out := &jetstream.ConsumerInfo{Name: info.Name, Created: info.Created, NumAckPending: info.NumAckPending}
	out.Config.Durable = info.Config.Durable
	// nats.DeliverPolicy and jetstream.DeliverPolicy number the policies alike.
	out.Config.DeliverPolicy = jetstream.DeliverPolicy(info.Config.DeliverPolicy)
	out.Config.OptStartSeq = info.Config.OptStartSeq
	out.Config.Metadata = info.Config.Metadata
	out.AckFloor.Stream = info.AckFloor.Stream
	return out
}

// durableNames is the protocol over the listener's durable named durable, on client. Its naming,
// metadata and key rule are the family table's for a durable's key (consumernames.DurableNaming),
// the ones an operator's reader judges the key, the record and the consumer by
// (consumernames.CheckFamily, consumernames.OwnsFamily): Prefix(DurableKey(durable)) is durable.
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
			if err != nil {
				return "", err
			}
			return info.Config.Metadata[bus.StreamIDMetadataKey], nil
		},
		CheckKey: naming.CheckKey,
		// Every call on the durable's names runs within durableNamesTimeout (boundedContext), its
		// creates among them: the bound a create's candidate is kept named for once retired.
		CreateBound: durableNamesTimeout,
		Metadata:    naming.Metadata,
		Now:         func() time.Time { return durableNamesClock() },
		Owner:       fmt.Sprintf("%s/%s/%d", durable, host, os.Getpid()),
		// The candidate as the server answers it, against the whole configuration the durable's
		// create gives (durableCreateConfig, bus.Client.ConsumerAdoptable): one that differs in a
		// setting no update changes, a push consumer delivering to a reply inbox under this
		// client's own inbox prefix (an edge listener's machine prefix), explicit acks, instant
		// replay and no idle heartbeat among them, is refused. Its start Names checks, and
		// every setting an update changes is corrected in place before the bind
		// (ensureFreshDurable). A refusal is the listener's refusal of the durable
		// (errListenerDurableRefused), since no retry gets past a candidate only an operator can
		// repair.
		Adopt: func(ctx context.Context, _ string, adopted *jetstream.ConsumerInfo) error {
			create, err := jetstreamConfig(durableCreateConfig(client, adopted.Name, durable, nil))
			if err != nil {
				return err
			}
			err = client.ConsumerAdoptable(ctx, adopted.Name, create)
			if errors.Is(err, consumernames.ErrUnexpectedConsumer) {
				return fmt.Errorf("%w: %w", errListenerDurableRefused, err)
			}
			return err
		},
		// The durable's first create keeps deliver policy new whatever the cutover boundary, as
		// the fixed mode's create does (ensureFixedDurable, ensureFreshDurable): a boundary would
		// turn it into a create by start sequence at B, which hands the new durable every message
		// stored since the cutover. A saved start and replay_from still win.
		NativeFirstCreate: true,
		// A durable the server removed (an outside delete, its 7-day inactivity removal, a hub
		// move) is created again at deliver policy new too, as the fixed mode creates it again,
		// rather than at the start its record proves, which would hand the new durable every
		// message stored since, each a wake report or a role message this listener would decide
		// again. Its record saves the sequence after the stream's last at the reservation, as a
		// first create's.
		NativeMissingCurrent: true,
	})
}

// durableMetadata is the metadata every fresh-mode consumer of the listener's durable named durable
// carries, which its create writes (durableCreateConfig): the family table's for its key
// (consumernames.DurableNaming), the one the owner check requires, so a key added to one is in the
// other.
func durableMetadata(durable string) map[string]string {
	return consumernames.DurableNaming().Metadata(consumernames.DurableKey(durable))
}

// durableCreateConfig is the whole configuration the fresh mode creates consumer name of the
// listener's durable named durable with, on client's connection and subjects, but its start:
// listenerDurableConfig's, carrying the durable's metadata. The create sends it with its start
// (ensureFreshDurable), the adoption check compares a candidate with it, and the correction writes
// it (jetstreamConfig, bus.CorrectedConfig).
func durableCreateConfig(client *bus.Client, name, durable string, subjects []string) nats.ConsumerConfig {
	config := listenerDurableConfig(client, name, subjects)
	config.Metadata = durableMetadata(durable)
	return config
}

// jetstreamConfig is config as nats.go's jetstream package types it, which the adoption check and
// the correction read (bus.Client.ConsumerAdoptable, bus.CorrectedConfig): both types are the
// server's JSON of a consumer's configuration, so config's JSON decodes as it, every setting
// config holds kept.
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

// boundedContext is ctx with durableNamesTimeout when it carries no deadline.
func boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, durableNamesTimeout)
}

// durableInfo reads the listener's durable named durable: in the fixed mode the consumer of that
// name, in the fresh mode the current its record names, read through Step 0 (an operation left
// open is settled first) and never created here. A durable there is none of, a record that selects
// none included, is nats.ErrConsumerNotFound, so every reader of today's sees what it saw for a
// missing durable; a refused or missing selection state is its own error. Every reader of the
// durable reads it here: the start's check (listenerDurable), the monitor's probe (durableProbe),
// the bound wait (awaitDurableBound) and /healthz (durableRead). In the fresh mode each read also
// renews the durable's record when it is due (durableRead).
func durableInfo(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, error) {
	info, _, err := durableRead(ctx, client, durable)
	return info, err
}

// durableRead is durableInfo, and in the fresh mode the renewal of the durable's record, which it
// answers as renewal: a record the bucket last wrote more than consumernames.RecordRenewAge ago is
// written again as it is, over the revision this read took (consumernames.Names.Renew), so the
// record of a listener that reads its durable, as its monitor does every 30 seconds, never reaches
// its consumernames.RecordTTL. A renewal that fails changes nothing of the read, which answers as
// it would have: /healthz reports it (listenerHealth), and the next read tries it again, with half
// the TTL still left.
func durableRead(ctx context.Context, client *bus.Client, durable string) (info *nats.ConsumerInfo, renewal, err error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if client.ConsumerNames() == consumernames.ModeFresh {
		names := durableNames(client, durable)
		key := consumernames.DurableKey(durable)
		sel, err := names.Resolve(ctx, key)
		if err != nil {
			return nil, nil, err
		}
		if _, err := names.Renew(ctx, sel); err != nil {
			renewal = fmt.Errorf("renew the selection record of %s: %w", durable, err)
		}
		if sel.Record.Current == "" {
			return nil, renewal, fmt.Errorf("%w: the selection of %s names no current", nats.ErrConsumerNotFound, durable)
		}
		owned, err := ownedDurable(ctx, client, names, key, sel.Record.Current)
		if err != nil {
			return nil, renewal, err
		}
		info, err = natsInfo(owned)
		return info, renewal, err
	}
	info, err = client.JS().ConsumerInfo(bus.Stream, durable, nats.Context(ctx))
	return info, nil, err
}

// ownedDurable reads the listener's durable consumer name, which key's record names, as the server
// answers it (bus.Client.ConsumerInfo: every setting nats.go's jetstream package reads, the pause
// among them), and answers it only when the consumer's own metadata names the durable
// (Names.Owns): a read of the durable that a reader then acts on, to report, correct or bind it, is
// never another owner's consumer. Both of the durable's readers through its record use it
// (durableInfo, ensureFreshDurable); Names reads the protocol's part of it itself (protocolInfo).
// A consumer the server does not hold is nats.ErrConsumerNotFound, as today's read answers it.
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

// natsInfo is info as nats.go's nats package types it, which the durable's readers read: both
// types are the server's JSON of a consumer's info, so info's JSON decodes as it.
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

// ensureFreshDurable is startListenerSubscription's create in the fresh mode: the durable's current
// through its record, brought in place to the whole configuration the durable's create gives, or a
// fresh <durable>~<random> at the record's start, and for a durable with no record at deliver policy
// new, as the fixed mode's create (ensureFixedDurable): a create happens only for a machine with no
// durable or one whose durable was deleted, so every message stored before it is one this listener
// never held, and a durable that delivered them would decide each again (a wake report of a session
// with no record among them). Its record saves the sequence after the stream's last at the
// reservation as its start, the one a recovery creates it at by start sequence, no later than the
// one deliver policy new gives it. A current the server no longer holds (an outside delete, the
// 7-day inactivity removal) is created again the same way, at deliver policy new with that start
// saved, as the fixed mode creates it again (consumernames.Config.NativeMissingCurrent). A current
// Names adopted rather than this call created (Step 0, a create whose outcome was unknown) is
// corrected in place like any other before it is bound (bus.CorrectedConfig): so one adopted with
// headers only, or updated so since, delivers only as the listener creates it. It answers the
// physical name to bind.
func ensureFreshDurable(ctx context.Context, client *bus.Client, durable string, subjects []string) (string, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	names := durableNames(client, durable)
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
			info, err := client.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
			var api *nats.APIError
			switch {
			case err == nil:
				createdHere = name
				return protocolInfo(info), nil
			case errors.As(err, &api) && api.ErrorCode == nats.ErrorCode(jetstream.JSErrCodeMaximumConsumersLimit):
				return nil, fmt.Errorf("%w: %w", consumernames.ErrConsumerLimit, err)
			case errors.As(err, &api):
				// The server's answer, not a create whose outcome is unknown.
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
		return "", err
	}
	current := sel.Record.Current
	if created && current == createdHere {
		return current, nil
	}
	info, err := ownedDurable(ctx, client, names, key, current)
	if err != nil {
		return "", err
	}
	create, err := jetstreamConfig(durableCreateConfig(client, current, durable, subjects))
	if err != nil {
		return "", err
	}
	if corrected, changed := bus.CorrectedConfig(info.Config, create); changed {
		if err := client.UpdateConsumer(ctx, corrected); err != nil {
			return "", err
		}
	}
	return current, nil
}
