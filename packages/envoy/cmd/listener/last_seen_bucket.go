package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

var lastSeenMaxAge = lastSeenAge(session.DefaultLastSeenWindow)

func lastSeenAge(lastSeenWindow time.Duration) time.Duration {
	return max(lastSeenWindow, session.DefaultLastSeenWindow) + store.InterestReapAllowance(store.InterestReapGrace)
}

const lastSeenOpenBound = listenerStateOpenSends * listenerStateRequestWait

func openLastSeen(ctx context.Context, conn *nats.Conn, replicas int, age time.Duration) (bus.KeyValue, error) {
	ctx, cancel := context.WithTimeout(ctx, lastSeenOpenBound)
	defer cancel()
	js, err := conn.JetStream(nats.MaxWait(listenerStateRequestWait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.LastSeenBucket, err)
	}
	kv, err := ensureAgedBucket(ctx, conn, js, bus.LastSeenBucket, replicas, age)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("open %s KV bucket: %w", bus.LastSeenBucket, err)
	}
	return kv, nil
}

const (
	lastSeenRefusedLine      = "last-seen bucket refused by the NATS grant; keeping last-seen in process and retrying"
	lastSeenAccountStateLine = "last-seen bucket refused by the NATS account's limits or the server's state; keeping last-seen in process and retrying"
	lastSeenOpenFailedLine   = "last-seen bucket open failed; retrying"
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
		backoff := newStartBackoff()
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
			kv, err := openLastSeen(ctx, conn, replicas, lastSeenAge(sessions.LastSeenWindow()))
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
