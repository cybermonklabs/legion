package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheNATSWorkloadSettingsNeedTheHubAndTheLoginsDatabase(t *testing.T) {
	isolatePostgresDefaults(t)
	user, account, curve, _ := natsSeeds(t)
	workloads := func(e map[string]string) map[string]string {
		e[NATSWorkloadIssuersVariable] = "actors=https://actors.example=https://envoy-nats.example=/actor.example/space=/actor.example/uid"
		e[NATSWorkloadAccountsVariable] = "oidc:actors:team-a=person:ada=system:serviceaccount:watch:watch"
		return e
	}
	const listener = "listener/dev-stack/*=system:serviceaccount:example-ns:example-listener"
	hub := func(cut bool) map[string]string {
		e := workloads(validEnv())
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		e["BROKER_NATS_SERVICES"] = listener
		e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "dev-stack edge-a"
		e["BROKER_K8S_OIDC_ISSUER"], e["BROKER_K8S_OIDC_AUDIENCE"] = "https://issuer.example", "broker"
		e["BROKER_NATS_K8S_AUDIENCE"] = "envoy-nats"
		if cut {
			// The broker's connection cut, which alone finishes the cut of a moved session's
			// connections: the hub's server names beside a connection-cut entry.
			e["BROKER_NATS_SERVICES"] = listener + " connection-cut/-/*=system:serviceaccount:example-ns:example-broker"
			e[NATSServerNamesVariable], e["NATS_SERVICE_TOKEN_FILE"] = "hub-a", "/var/run/secrets/tokens/nats"
		}
		return e
	}
	const login = "postgres://login@db.internal.example:5432/login"
	e := hub(true)
	e[NATSLoginDatabaseVariable] = login
	cfg, err := Load(env(e))
	require.NoError(t, err)
	require.True(t, cfg.NATS.Workloads.Enabled())
	require.Len(t, cfg.NATS.Workloads.Accounts, 1)
	noHub := workloads(validEnv())
	noHub[NATSLoginDatabaseVariable] = login
	noCut := hub(false)
	noCut[NATSLoginDatabaseVariable] = login
	for _, row := range []struct {
		name    string
		env     map[string]string
		missing string
	}{
		{"no hub", noHub, "BROKER_NATS_URLS"},
		{"no login database", hub(true), NATSLoginDatabaseVariable},
		{"no connection cut", noCut, NATSServerNamesVariable},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := Load(env(row.env))
			require.ErrorContains(t, err, NATSWorkloadIssuersVariable)
			require.ErrorContains(t, err, row.missing)
		})
	}
}
