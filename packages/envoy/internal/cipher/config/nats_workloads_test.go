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
	hub := func() map[string]string {
		e := workloads(validEnv())
		e["BROKER_NATS_URLS"] = "nats://hub-a:4222"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		e["BROKER_NATS_SERVICES"] = "listener/dev-stack/*=system:serviceaccount:example-ns:example-listener"
		e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "dev-stack edge-a"
		return e
	}
	const login = "postgres://login@db.internal.example:5432/login"
	e := hub()
	e[NATSLoginDatabaseVariable] = login
	cfg, err := Load(env(e))
	require.NoError(t, err)
	require.True(t, cfg.NATS.Workloads.Enabled())
	require.Len(t, cfg.NATS.Workloads.Accounts, 1)
	noHub := workloads(validEnv())
	noHub[NATSLoginDatabaseVariable] = login
	for name, e := range map[string]map[string]string{"no hub": noHub, "no login database": hub()} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(e))
			require.ErrorContains(t, err, NATSWorkloadIssuersVariable)
		})
	}
}
