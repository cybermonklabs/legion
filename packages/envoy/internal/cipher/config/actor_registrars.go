package config

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func loadActorRegistrars(raw string, cfg Config) (map[string]exchange.ActorRegistrar, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, nil
	}
	registrars := make(map[string]exchange.ActorRegistrar, len(fields))
	owners := make(map[string]bool, len(fields))
	for _, entry := range fields {
		registrar, rest, ok := strings.Cut(entry, "=")
		owner, project, okOwner := strings.Cut(rest, "=")
		if !ok || !okOwner || oauthwire.ValidProjects([]string{project}) != nil {
			return nil, errors.New("BROKER_ACTOR_REGISTRARS requires registrar=owner=PROJECT entries")
		}
		if owner != "legion-"+strings.ToLower(project) {
			return nil, errors.New("BROKER_ACTOR_REGISTRARS owner does not match its Legion project")
		}
		if _, exists := registrars[registrar]; exists {
			return nil, errors.New("BROKER_ACTOR_REGISTRARS registrar is registered twice")
		}
		if cfg.ActorPilot != nil && cfg.ActorPilot.Registrar == registrar {
			return nil, errors.New("BROKER_ACTOR_REGISTRARS must not name the pilot registrar")
		}
		if _, exists := cfg.ServiceLogins[registrar]; !exists {
			return nil, errors.New("BROKER_ACTOR_REGISTRARS registrar is not a configured service login")
		}
		if owners[owner] {
			return nil, errors.New("BROKER_ACTOR_REGISTRARS owner has more than one registrar")
		}
		owners[owner] = true
		registrars[registrar] = exchange.ActorRegistrar{Owner: owner, Project: project}
	}
	return registrars, nil
}
