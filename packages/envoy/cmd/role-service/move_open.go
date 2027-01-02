package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/listenerside"
	"github.com/sjawhar/envoy/internal/rolemove/serviceside"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	moveConnection = "envoy-role-move"
	logURLsSetting = "NATS_URLS"
	notConnected   = "%w (the servers of %s, with the token of " + natscred.ServiceTokenFileEnvVar + ")"
	openAgain      = 10 * time.Second
)

type moveConnections struct {
	log            *bus.Client
	census, native *nats.Conn
}

func openMove(logger *slog.Logger) func(context.Context, moveCall, func(error)) (moveStores, error) {
	return func(ctx context.Context, call moveCall, lost func(error)) (moveStores, error) {
		var c moveConnections
		stores, err := c.open(ctx, call, lost, logger)
		if err != nil {
			c.close()
		}
		return stores, err
	}
}

func (c *moveConnections) open(ctx context.Context, call moveCall, lost func(error), logger *slog.Logger) (stores moveStores, err error) {
	if c.census, err = server.ConnectMoveCensus(ctx, call.values, lost, logger); err != nil {
		return stores, fmt.Errorf(notConnected, err, logURLsSetting)
	}
	if len(call.own) > 0 {
		if c.native, err = server.ConnectMove(ctx, call.values, lost, logger); err != nil {
			return stores, fmt.Errorf(notConnected, err, ownURLsSetting)
		}
	}
	if c.log, err = bus.Connect(call.values.NATSURLs, bus.WithName(moveConnection), bus.WithEnvironment(call.environment), bus.WithLogger(logger),
		bus.WithCredential(server.MoveCredential(call.values), nil), bus.WithInboxPrefix(natsgrant.RoleMoveInbox), bus.WithSilentCutPingInterval(time.Second),
		bus.WithConnectionChanges(func(isUp bool, err error) {
			if !isUp {
				lost(fmt.Errorf("%s: %w", moveConnection, cmp.Or(err, nats.ErrConnectionClosed)))
			}
		})); err != nil {
		return stores, fmt.Errorf(moveConnection+": "+notConnected, err, logURLsSetting)
	}
	log := c.log.Connection()
	native := cmp.Or(c.native, log)
	options := rolemove.SideOptions{Group: contracts.CutoffRest, Dispatch: call.dispatch, Now: time.Now}
	options.Private = openedLate(func(ctx context.Context) (privateList, error) { return rolestore.PrivateOn(ctx, log, logger) }, logger)
	if call.group == bus.RoleGroupSmall {
		options.Group = contracts.CutoffSmall
	}
	if stores.notes, err = serviceside.NewNotes(ctx, log); err != nil {
		return stores, err
	}
	if stores.service, err = serviceside.New(ctx, native, log, options); err != nil {
		return stores, err
	}
	if stores.listener, err = listenerside.New(ctx, c.log, options); err != nil {
		return stores, err
	}
	stores.close = c.close
	stores.ask = func(ctx context.Context) movecheck.Found {
		return movecheck.Read(ctx, movecheck.Stack{Log: call.log, Own: call.own, Stores: log, System: c.census})
	}
	return stores, nil
}

type privateList = func(context.Context) ([]string, error)

func openedLate(open func(context.Context) (privateList, error), logger *slog.Logger) privateList {
	var mu sync.Mutex
	var list privateList
	var failed error
	var next time.Time
	warn := func(err error) {
		if err != nil {
			logger.Warn("nobody can say which projects are public", "error", err)
		}
	}
	return func(ctx context.Context) ([]string, error) {
		mu.Lock()
		if list == nil && !time.Now().Before(next) {
			list, failed = open(ctx)
			next = time.Now().Add(openAgain)
			warn(failed)
		}
		read, err := list, failed
		mu.Unlock()
		if read == nil {
			return nil, err
		}
		private, err := read(ctx)
		warn(err)
		return private, err
	}
}

func (c *moveConnections) close() {
	if c.log != nil {
		c.log.Close()
	}
	for _, conn := range []*nats.Conn{c.census, c.native} {
		if conn != nil {
			conn.Close()
		}
	}
}
