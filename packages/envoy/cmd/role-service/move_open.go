package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/natsgrant"
)

const listenersConnection = "envoy-role-move-listeners"

// openStores gives a start of a move its own connections to the servers of both sides, and what stands on them.
func openStores(logger *slog.Logger) func(context.Context, moveCall, func(error)) (moveStores, error) {
	return func(ctx context.Context, call moveCall, lost func(error)) (moveStores, error) {
		var c moveConnections
		err := c.connect(call, lost, logger)
		if err != nil {
			c.close()
			return moveStores{}, err
		}
		stores, err := c.stores(ctx, call, logger)
		if err != nil {
			c.close()
		}
		return stores, err
	}
}

// moveConnections are the sign-ins of one start. Own leads to the servers with the role service's stores, and is log where the
// stack has one set. Census is in the system account.
type moveConnections struct {
	log, own, census *nats.Conn
	listeners        *bus.Client
}

func (c *moveConnections) connect(call moveCall, lost func(error), logger *slog.Logger) error {
	var err error
	if c.log, err = server.ConnectMove(call.values, call.values.NATSURLs, lost, logger); err != nil {
		return err
	}
	c.own = c.log
	if own := call.values.NativeNATSURLs; len(own) > 0 {
		if c.own, err = server.ConnectMove(call.values, own, lost, logger); err != nil {
			return err
		}
	}
	if c.census, err = server.ConnectMoveCensus(call.values, lost, logger); err != nil {
		return err
	}
	c.listeners, err = bus.Connect(call.values.NATSURLs, bus.WithName(listenersConnection), bus.WithEnvironment(call.environment), bus.WithLogger(logger),
		bus.WithCredential(server.MoveCredential(call.values), nil), bus.WithInboxPrefix(natsgrant.RoleMoveInbox),
		bus.WithConnectionChanges(func(isUp bool, err error) {
			if !isUp {
				lost(fmt.Errorf("%s: %w", listenersConnection, cmp.Or(err, nats.ErrConnectionClosed)))
			}
		}))
	return err
}

func (c *moveConnections) close() {
	if c.listeners != nil {
		c.listeners.Close()
	}
	for _, conn := range []*nats.Conn{c.census, c.own, c.log} {
		if conn != nil {
			conn.Close()
		}
	}
}

func (c *moveConnections) stores(ctx context.Context, call moveCall, logger *slog.Logger) (moveStores, error) {
	public, err := rolestore.PublicOn(ctx, c.log, logger)
	if err != nil {
		return moveStores{}, err
	}
	options := rolemove.SideOptions{Group: contracts.CutoffRest, Public: public, Dispatch: call.dispatch, Now: time.Now}
	if call.group == bus.RoleGroupSmall {
		options.Group = contracts.CutoffSmall
	}
	notes, err := serviceside.NewNotes(ctx, c.own)
	if err != nil {
		return moveStores{}, err
	}
	service, err := serviceside.New(ctx, c.own, c.log, options)
	if err != nil {
		return moveStores{}, err
	}
	listener, err := listenerside.New(ctx, c.listeners, options)
	if err != nil {
		return moveStores{}, err
	}
	return moveStores{
		notes: notes, listener: listener, service: service, close: c.close,
		ask: func(ctx context.Context) movecheck.Found {
			return movecheck.Read(ctx, movecheck.Stack{Log: call.log, Own: call.own, Stores: c.log, System: c.census})
		},
	}, nil
}
