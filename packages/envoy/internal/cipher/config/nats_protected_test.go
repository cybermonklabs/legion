package config

import (
	"slices"
	"strings"
	"testing"
)

func TestNATSProtectedInventoryIsOptionalButCompleteWhenSet(t *testing.T) {
	user, account, curve, seeds := natsSeeds(t)
	full := func() map[string]string {
		e := validEnv()
		e["BROKER_NATS_URLS"] = "nats://hub.example:4222"
		e["BROKER_NATS_SEED_FILE"], e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = user, account, curve
		return e
	}
	e := full()
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NATS.Protected != nil {
		t.Fatal("an absent inventory was invented")
	}
	e["BROKER_NATS_LEGION_PROJECTS"] = "INFRA, AB2"
	e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "listener-a listener-b"
	cfg, err = Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NATS.Protected == nil || !slices.Equal(cfg.NATS.Protected.Projects(), []string{"INFRA", "AB2"}) || !slices.Equal(cfg.NATS.Protected.ListenerMachineIDs(), []string{"listener-a", "listener-b"}) {
		t.Fatal("the configured inventory was not preserved")
	}
	for _, row := range []struct{ key, value string }{
		{"BROKER_NATS_LEGION_PROJECTS", ""},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", ""},
		{"BROKER_NATS_LEGION_PROJECTS", "infra"},
		{"BROKER_NATS_LISTENER_MACHINE_IDS", "listener-*"},
		{"BROKER_NATS_LEGION_PROJECTS", "INFRA " + seeds[0]},
	} {
		t.Run(row.key+row.value[:min(3, len(row.value))], func(t *testing.T) {
			bad := full()
			bad["BROKER_NATS_LEGION_PROJECTS"], bad["BROKER_NATS_LISTENER_MACHINE_IDS"] = "INFRA", "listener-a"
			bad[row.key] = row.value
			_, err := Load(env(bad))
			if err == nil || !strings.Contains(err.Error(), row.key) {
				t.Fatalf("want %s refusal, got %v", row.key, err)
			}
			for _, seed := range seeds {
				if strings.Contains(err.Error(), seed) {
					t.Fatal("refusal discloses a seed")
				}
			}
		})
	}
}
