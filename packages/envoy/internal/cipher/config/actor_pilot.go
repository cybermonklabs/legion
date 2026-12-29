package config

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
)

func loadActorPilot(raw string, cfg Config) (*exchange.ActorPilot, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	machines, ok := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
	if !ok || machines.ActorPilot == nil {
		return nil, fmt.Errorf("BROKER_ACTOR_PILOT requires the Google identity provider")
	}
	pilot := machines.ActorPilot
	if _, listed := cfg.ServiceLogins[pilot.Registrar]; !listed {
		return nil, fmt.Errorf("BROKER_ACTOR_PILOT requires a registrar listed in BROKER_SERVICE_LOGINS")
	}
	return pilot, nil
}
