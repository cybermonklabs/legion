package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

func operatorEntry(services []config.NATSService) (config.NATSService, bool) {
	for _, entry := range services {
		if entry.Kind == config.NATSOperator {
			return entry, true
		}
	}
	return config.NATSService{}, false
}

func refuseHoldReadWithoutOperator(cfg config.Config) error {
	var on []string
	if cfg.NATS.HoldRead {
		on = append(on, "BROKER_NATS_HOLD_READ")
	}
	if cfg.NATS.NativeHoldRead {
		on = append(on, config.NativeNATSHoldReadVariable)
	}
	if len(on) == 0 {
		return nil
	}
	var missing []string
	if _, listed := operatorEntry(cfg.NATS.Services); !listed {
		missing = append(missing, "operator entry in BROKER_NATS_SERVICES")
	}
	if len(cfg.NATS.HoldSigningKeys) == 0 {
		missing = append(missing, "key in BROKER_NATS_HOLD_SIGNING_KEYS")
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%s is true, and there is no %s: the auth service would refuse every client but the operator until it read a hold row the operator signed, which no one could write; list the operator and its keys, or set %s=false",
		on[0], strings.Join(missing, " and no "), strings.Join(on, "=false and "))
}

func migratedSchema(ctx context.Context, st *store.Store) (string, error) {
	var schema string
	if err := st.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		return "", fmt.Errorf("read the schema the broker's tables are in: %w", err)
	}
	if schema == "" {
		return "", fmt.Errorf("the database's search path names no schema the broker's tables are in")
	}
	return schema, nil
}

func holdRoutes(cfg config.Config, login *loginDatabase, services []config.NATSService, tokens natscallout.PlatformTokens, apiCallers []identity.CallerVerifier, floor, nativeFloor *signedrecord.Floor) api.NATSHold {
	hold := api.NATSHold{
		Store: natshold.Store{Pool: login.Pool, Schema: login.Schema}, Keys: cfg.NATS.HoldSigningKeys, RowFloor: floor,
		Readers: cfg.NATSHoldReaders, HoldRead: cfg.NATS.HoldRead,
	}
	hold.Native.HoldRead, hold.Native.RowFloor = cfg.NATS.NativeHoldRead, nativeFloor
	if len(cfg.NATSHoldReaders) > 0 {
		hold.ReaderToken = natscallout.PlatformTokens{Verifiers: apiCallers}.Verify
	}
	if operator, listed := operatorEntry(services); listed && len(tokens.Verifiers) > 0 {
		hold.OperatorToken, hold.OperatorAccount, hold.OperatorIssuers = tokens.Verify, operator.Account, operator.Issuers
	}
	return hold
}

// holdPoolSize has one connection more where the stops of both sets are read: a read on one set that hangs
// then leaves one for the other, at any setting.
func holdPoolSize(nats config.NATSCallout) int {
	if nats.HoldRead && nats.NativeHoldRead {
		return nats.HoldPoolSize + 1
	}
	return nats.HoldPoolSize
}

func preparesAHoldRead(nats config.NATSCallout, schema string) func(context.Context, *pgx.Conn) error {
	if nats.HoldRead {
		return natshold.Store{Schema: schema}.PrepareRead
	}
	return func(context.Context, *pgx.Conn) error { return nil }
}

// holdView is the auth service's view of the stop whose record store keeps. floor is the one that the routes of
// that stop have. The logins of one set alone share a read, since each set has a stop of its own.
func holdView(store natshold.Store, nats config.NATSCallout, floor *signedrecord.Floor, metrics *natscallout.Metrics) *natscallout.HoldView {
	return natscallout.NewHoldView(store.ReadTogether(nats.HoldPoolSize), nats.HoldSigningKeys, floor, metrics).On(store.Set)
}
