package google

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const actorPilotSetting = "BROKER_ACTOR_PILOT"

func loadConfigWithPilot(getenv func(string) string, bindings func() (ServiceBindings, error)) (Config, error) {
	c, err := loadConfig(getenv, bindings)
	if err != nil {
		return Config{}, err
	}
	// The legacy settings are checked first so the pilot's audience cannot enable a fleet grant.
	raw := strings.TrimSpace(getenv(actorPilotSetting))
	if raw == "" {
		return c, nil
	}
	const setting = actorPilotSetting
	fields := strings.Split(raw, "=")
	if len(fields) != 9 || len(strings.Fields(raw)) != 1 {
		return Config{}, fmt.Errorf("%s requires one account=subject=actor-uid=registrar=owner=project=person=session=audience entry", setting)
	}
	for _, value := range fields {
		if value == "" || strings.ContainsRune(value, '\x00') {
			return Config{}, fmt.Errorf("%s requires a value for every field", setting)
		}
	}
	pilot := &exchange.ActorPilot{Account: fields[0], Subject: fields[1], ActorUID: fields[2], Registrar: fields[3],
		Owner: fields[4], Project: fields[5], Person: fields[6], Session: fields[7]}
	if err := AccountRefusal(setting, pilot.Account, pilot.Account); err != nil {
		return Config{}, err
	}
	for _, value := range []string{pilot.Subject, pilot.ActorUID, pilot.Owner, pilot.Session} {
		if !exchange.ValidSession(value) {
			return Config{}, fmt.Errorf("%s requires valid subject, actor UID, owner and session identifiers", setting)
		}
	}
	if !native.ValidContextOwner(pilot.Owner) {
		return Config{}, fmt.Errorf("%s requires an owner of 1 to %d lower-case letters, digits and -, since the hub refuses each login of an actor on the path native under another one", setting, native.ContextOwnerMaxBytes)
	}
	if err := exchange.CheckGrant(setting, pilot.Person, pilot.Project, exchange.JobProjects{}, exchange.FixedSessions(pilot.Session), false); err != nil {
		return Config{}, err
	}
	if _, listed := c.ServicesByAccount[pilot.Account]; listed {
		return Config{}, fmt.Errorf("%s requires a dedicated account not listed in BROKER_VM_SERVICES", setting)
	}
	if c.Audience != "" && c.Audience != fields[8] {
		return Config{}, fmt.Errorf("%s audience must match BROKER_GOOGLE_OIDC_AUDIENCE when both are set", setting)
	}
	c.actorPilotAudience = fields[8]
	c.ActorPilot = pilot
	c.Machines = append(c.Machines, GoogleEntry{Account: pilot.Account, Service: "actor-pilot",
		Project: pilot.Project, Person: pilot.Person, Session: pilot.Session})
	return c, nil
}

func (c Config) exchangeAudience() string {
	if c.ActorPilot != nil {
		return c.actorPilotAudience
	}
	return c.Audience
}
