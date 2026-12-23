package config

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
)

func loadActorPilot(raw string, cfg Config) (*exchange.ActorPilot, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	fields := strings.Split(raw, "=")
	if len(fields) != 5 || len(strings.Fields(raw)) != 1 || !exchange.ValidSession(fields[1]) || !exchange.ValidSession(fields[2]) || !exchange.ValidSession(fields[4]) {
		return nil, fmt.Errorf("BROKER_ACTOR_PILOT requires one account=subject=actor-uid=registrar=owner entry")
	}
	pilot := &exchange.ActorPilot{Account: fields[0], Subject: fields[1], ActorUID: fields[2], Registrar: fields[3], Owner: fields[4]}
	if _, listed := cfg.ServiceLogins[pilot.Registrar]; !listed {
		return nil, fmt.Errorf("BROKER_ACTOR_PILOT requires a registrar listed in BROKER_SERVICE_LOGINS")
	}
	machines, ok := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
	if !ok || machines.Audience == "" {
		return nil, fmt.Errorf("BROKER_ACTOR_PILOT requires BROKER_GOOGLE_OIDC_AUDIENCE")
	}
	for _, entry := range machines.Machines {
		if entry.Account == pilot.Account && entry.Session != "" && entry.Person != "" && entry.Project != "" && !entry.Job.Listed() && entry.CloudProject == "" {
			pilot.Session, pilot.Person, pilot.Project = entry.Session, entry.Person, entry.Project
			return pilot, nil
		}
	}
	return nil, fmt.Errorf("BROKER_ACTOR_PILOT requires a dedicated BROKER_VM_EXCHANGE_ACCOUNTS entry with one project, person and fixed session")
}
