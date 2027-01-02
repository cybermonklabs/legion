package config

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

// NATSLogin is what a program that decides the sign-ins at the NATS hub outside the broker reads of the broker's
// settings.
type NATSLogin struct {
	NATS     NATSCallout
	Identity boot.Settings
}

// LoadNATSLogin reads the settings of the login of the NATS hub, each by the code that Load reads it with. It refuses an
// environment without a hub or without a database of the login's own, one that holds writers, since a program
// outside the broker does not know whom the broker holds, and one that leaves the hub to another program.
func LoadNATSLogin(getenv func(string) string) (NATSLogin, error) {
	if strings.TrimSpace(getenv(natsLoginURLSetting)) != "" {
		return NATSLogin{}, fmt.Errorf("%s is set, and it is a setting of the broker, by which it asks this program: unset it here", natsLoginURLSetting)
	}
	identities, err := boot.Load(getenv)
	if err != nil {
		return NATSLogin{}, err
	}
	nats, err := loadNATSCallout(getenv, identities)
	if err != nil {
		return NATSLogin{}, err
	}
	if !nats.Enabled() {
		return NATSLogin{}, errors.New("BROKER_NATS_URLS is not set, and it has to name the servers of the NATS hub")
	}
	if nats.StreamsOperatorMade, err = natsSwitch(getenv, natsStreamsOperatorMadeSetting); err != nil {
		return NATSLogin{}, err
	}
	held, err := natsSwitch(getenv, natsHoldReadSetting)
	if err != nil {
		return NATSLogin{}, err
	}
	if held {
		return NATSLogin{}, fmt.Errorf("%s is true, and this program does not know whom the broker holds: it would let in writers that the broker keeps out", natsHoldReadSetting)
	}
	database, err := LoadNATSLoginDatabase(getenv)
	if err != nil {
		return NATSLogin{}, err
	}
	nats.LoginDatabaseURL, nats.LoginDatabaseIAM = database.LoginDatabaseURL, database.LoginDatabaseIAM
	if err := natsPathPoolSize(&nats).read(getenv); err != nil {
		return NATSLogin{}, err
	}
	for _, service := range nats.platformServices() {
		if err := identities.Serves(service.Kind, identity.UseNATS, identity.Site{Setting: NATSServicesVariable, Entry: service.Name}); err != nil {
			return NATSLogin{}, err
		}
	}
	return NATSLogin{NATS: nats, Identity: identities.WithShared(identity.Shared{NATSServices: nats.platformServices()})}, nil
}
