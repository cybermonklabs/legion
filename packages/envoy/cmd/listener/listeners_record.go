package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	listenersRecordEvery = 15 * time.Second
	listenersRecordAgain = 5 * time.Second
)

type listenersRecordOutcome uint8

const (
	_ listenersRecordOutcome = iota
	listenersRecordWritten
	listenersRecordFailed
	listenersRecordRefused
)

type listenersRecord struct {
	client  *bus.Client
	clock   clock.Clock
	logger  *logging.Logger
	outcome listenersRecordOutcome
	refused rolePassLifetime
}

func servesNoSession(cfg config.Service) string {
	switch {
	case cfg.NoSessionConsumerGrant:
		return bus.NoSessionConsumerGrantEnvVar + " says that this is the listener beside Dispatch"
	case cfg.HostListener:
		return bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost + " says that this is a host's listener"
	}
	return ""
}

func startListenersRecord(ctx context.Context, cfg config.Service, client *bus.Client, clk clock.Clock, logger *logging.Logger) <-chan struct{} {
	done := make(chan struct{})
	if why := servesNoSession(cfg); why != "" {
		logger.Info("listeners' record not written: " + why +
			", which serves no session, and its record would hide a stop of the listeners that do")
		close(done)
		return done
	}
	record := &listenersRecord{client: client, clock: clk, logger: logger}
	go func() {
		defer close(done)
		record.keep(ctx)
	}()
	return done
}

func (r *listenersRecord) keep(ctx context.Context) {
	for {
		rest := listenersRecordEvery
		if r.refused.conn == nil || !r.refused.current(r.client) {
			outcome, err := r.write(ctx)
			if ctx.Err() != nil {
				return
			}
			r.note(outcome, err)
			if outcome == listenersRecordFailed {
				rest = listenersRecordAgain
			}
		}
		if r.clock.Sleep(ctx, rest) != nil {
			return
		}
	}
}

func (r *listenersRecord) write(ctx context.Context) (listenersRecordOutcome, error) {
	conn := r.client.Connection()
	login := rolePassLifetime{conn: conn, reconnects: conn.Stats().Reconnects}
	ctx, cancel := clock.WithShownTimeout(r.clock, ctx, bus.RequestTimeout)
	defer cancel()
	err := writeListenersRecord(ctx, conn)
	switch {
	case err == nil:
		return listenersRecordWritten, nil
	case errors.Is(err, nats.ErrPermissionViolation):
		r.refused = login
		return listenersRecordRefused, err
	}
	return listenersRecordFailed, err
}

func writeListenersRecord(ctx context.Context, conn *nats.Conn) error {
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	last, err := presence.ReadServiceRecord(ctx, js, native.ListenersKey)
	if err != nil {
		return err
	}
	_, err = presence.WriteServiceRecord(ctx, conn, native.ListenersKey, last)
	// The record is another listener's then, written since the read, and says the same.
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return nil
	}
	return err
}

func (r *listenersRecord) note(outcome listenersRecordOutcome, err error) {
	if outcome == r.outcome {
		return
	}
	r.outcome = outcome
	attrs := []slog.Attr{slog.String("bucket", "KV_"+native.PresenceBucket), slog.String("key", native.ListenersKey)}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	switch outcome {
	case listenersRecordWritten:
		r.logger.Info("listeners' record written: while this listener reaches the store, the record says that the listeners of this stack run", attrs...)
	case listenersRecordFailed:
		r.logger.Warn("listeners' record not written: this listener tries again until it is; once no listener has written it for 90 seconds, it shows a break",
			append(attrs, slog.Duration("pause", listenersRecordAgain))...)
	case listenersRecordRefused:
		r.logger.Warn("listeners' record refused: this listener does not write that the listeners of this stack run, and serves everything else as before; "+
			"upgrade what gives this listener's NATS user its grant, the secrets broker's NATS auth service or the hub's own configuration: "+
			"this listener writes the record within 15 minutes of that, when it signs in to NATS again, or at once after a restart", attrs...)
	}
}
