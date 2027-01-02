package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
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

func holdRoutes(cfg config.Config, login *natslogin.Database, services []config.NATSService, tokens natscallout.PlatformTokens, apiCallers []identity.CallerVerifier, floor *signedrecord.Floor) api.NATSHold {
	hold := api.NATSHold{
		Store: natshold.Store{Pool: login.Pool, Schema: login.Schema}, Keys: cfg.NATS.HoldSigningKeys, RowFloor: floor,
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

func pathsInTokens(paths natslogin.Paths) oauth.PathSettings {
	return oauth.PathSettings{
		Tell:        paths.Tell,
		Stored:      paths.Standing(paths.Store.Stored),
		Serves:      paths.Standing(paths.Store.Serves),
		Hub:         config.NATSAuthReader(),
		ListDiffers: paths.ListDiffers,
		Install:     paths.Install,
	}
}

func pathRoutes(cfg config.Config, paths natslogin.Paths, tokens natscallout.PlatformTokens) api.SessionPaths {
	routes := api.SessionPaths{Store: paths.Store, Rules: paths.Rules, EndsOldPath: paths.EndsOldPath, Movers: cfg.NATS.SessionMovers()}
	if len(tokens.Verifiers) > 0 {
		routes.Token = tokens.Verify
	}
	return routes
}

func thisStart() string {
	host, err := os.Hostname()
	if err != nil {
		return "a start of cipherd"
	}
	return "the start of cipherd on " + host
}

func loginErrorOfTheAPI(err error) error {
	if errors.Is(err, natscallout.ErrLoginRefused) {
		return api.ErrLoginRefused
	}
	return err
}
