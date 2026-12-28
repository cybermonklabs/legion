package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"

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
	if !cfg.NATS.HoldRead {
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
	return fmt.Errorf("BROKER_NATS_HOLD_READ is true, and there is no %s: the auth service would refuse every client but the operator until it read a hold row the operator signed, which no one could write; list the operator and its keys, or set BROKER_NATS_HOLD_READ=false",
		strings.Join(missing, " and no "))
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

func holdRoutes(cfg config.Config, st *store.Store, schema string, services []config.NATSService, tokens natscallout.PlatformTokens, apiCallers []identity.CallerVerifier, floor *signedrecord.Floor) api.NATSHold {
	hold := api.NATSHold{
		Store: natshold.Store{Pool: st.Pool, Schema: schema}, Keys: cfg.NATS.HoldSigningKeys, RowFloor: floor,
		Readers: cfg.NATSHoldReaders, HoldRead: cfg.NATS.HoldRead,
	}
	if len(cfg.NATSHoldReaders) > 0 {
		hold.ReaderToken = natscallout.PlatformTokens{Verifiers: apiCallers}.Verify
	}
	if operator, listed := operatorEntry(services); listed && len(tokens.Verifiers) > 0 {
		hold.OperatorToken, hold.OperatorAccount, hold.OperatorIssuers = tokens.Verify, operator.Account, operator.Issuers
	}
	return hold
}

func openHoldPool(st *store.Store, size int) (*pgxpool.Pool, error) {
	cfg := st.Pool.Config().Copy()
	cfg.MaxConns = int32(size)
	cfg.MinConns, cfg.MinIdleConns = 0, 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("open the hold read's connection pool: %w", err)
	}
	return pool, nil
}

func holdReader(pool *pgxpool.Pool, schema string) func(ctx context.Context) (natshold.Reading, bool, error) {
	return func(ctx context.Context) (natshold.Reading, bool, error) {
		return natshold.Read(ctx, pool, schema)
	}
}

// hubAdmits is loginReady for a process that has yet to make its policy generation current: it also fails
// while the hub refuses a process that an earlier silence of the hub had let pass.
func hubAdmits(callout *atomic.Pointer[natscallout.Service]) func() error {
	ready := loginReady(callout)
	return func() error {
		if err := ready(); err != nil {
			return err
		}
		if callout.Load().LoginState().Refused {
			return api.ErrLoginRefused
		}
		return nil
	}
}

func loginReady(callout *atomic.Pointer[natscallout.Service]) func() error {
	return func() error {
		service := callout.Load()
		if service == nil {
			return natscallout.ErrLoginPending
		}
		err := service.LoginReady()
		if errors.Is(err, natscallout.ErrLoginRefused) {
			return api.ErrLoginRefused
		}
		return err
	}
}
