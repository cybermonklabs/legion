package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/nats-io/nats.go"
)

var lastSeenMaxAge = lastSeenAge(session.DefaultLastSeenWindow)

func lastSeenAge(lastSeenWindow time.Duration) time.Duration {
	return max(lastSeenWindow, session.DefaultLastSeenWindow) + store.InterestReapAllowance(store.InterestReapGrace)
}

const lastSeenOpenBound = listenerStateOpenSends * listenerStateRequestWait

func openLastSeen(ctx context.Context, conn *nats.Conn, age time.Duration, logger *logging.Logger) (bus.KeyValue, error) {
	ctx, cancel := context.WithTimeout(ctx, lastSeenOpenBound)
	defer cancel()
	js, err := conn.JetStream(nats.MaxWait(listenerStateRequestWait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.LastSeenBucket, err)
	}
	kv, err := bus.OpenKeyValueWaiting(ctx, conn, js, bus.LastSeenBucket, listenerStateRequestWait)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.LastSeenBucket, err)
	}
	status, err := kv.Status()
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("read %s KV bucket's max age: %w", bus.LastSeenBucket, err)
	}
	if kept := status.TTL(); kept != 0 && kept < age {
		logger.Warn(lastSeenShortAgeLine, slog.String("bucket", bus.LastSeenBucket),
			slog.String("max_age", kept.String()), slog.String("needed", age.String()))
	}
	return kv, nil
}

const (
	lastSeenRefusedLine      = "last-seen bucket refused by the NATS grant; keeping last-seen in process and retrying"
	lastSeenAccountStateLine = "last-seen bucket refused by the NATS account's limits or the server's state; keeping last-seen in process and retrying"
	lastSeenOpenFailedLine   = "last-seen bucket open failed; retrying"
	lastSeenShortAgeLine     = "last-seen bucket keeps a record for less than the listener needs, and the listener leaves its age as its maker set it: a lapsed session's last_seen can end before its last-seen window does"
	lastSeenOpenedLine       = "last-seen bucket opened: recording each session's last-seen time in it"
	lastSeenNotOpenedLine    = "last-seen bucket not opened: an edge listener's grant holds no last-seen bucket; keeping last-seen in process"
)

func startLastSeenBucket(ctx context.Context, client *bus.Client, replicas int, sessions *session.SessionRegistry, logger *logging.Logger) <-chan struct{} {
	firstTry := make(chan struct{})
	tried := sync.OnceFunc(func() { close(firstTry) })
	reconnected := make(chan struct{}, 1)
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		select {
		case reconnected <- struct{}{}:
		default:
		}
		return nil
	})
	go func() {
		defer tried()
		step := lastSeenStep(replicas, logger)
		backoff := newStartBackoff(clock.Real())
		var on *nats.Conn
		var wait time.Duration
		for clock.Real().Sleep(ctx, wait) == nil {
			conn := client.Connection()
			if on != nil && conn == on {
				select {
				case <-ctx.Done():
					return
				case <-reconnected:
				}
				wait = 0
				continue
			}
			kv, err := openLastSeen(ctx, conn, lastSeenAge(sessions.LastSeenWindow()), logger)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				sessions.SetLastSeenBucket(kv)
				client.KeepBucket(bus.LastSeenBucket)
				logger.Info(lastSeenOpenedLine, slog.String("bucket", bus.LastSeenBucket))
				on, wait = conn, 0
				tried()
				continue
			}
			if on != nil {
				sessions.SetLastSeenBucket(bus.KeyValue{})
				on = nil
			}
			wait = step.logFailure(backoff, err)
			tried()
		}
	}()
	return firstTry
}

func lastSeenStep(replicas int, logger *logging.Logger) startStep {
	bucket := slog.String("bucket", bus.LastSeenBucket)
	return startStep{
		logger:       logger,
		what:         []slog.Attr{bucket},
		clusterState: bus.ClusterStateAnswer,
		copies:       replicasSetting(replicas),
		grantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{bucket, slog.String("grant", listenerGrant)}
		},
		grantLine:    lastSeenRefusedLine,
		unreachable:  startLine{msg: lastSeenOpenFailedLine, attrs: []slog.Attr{bucket}},
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  lastSeenAccountStateLine,
	}
}
