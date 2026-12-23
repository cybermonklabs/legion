package bus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

// Credential settings keep their bus spellings; natscred owns the environment rules.
const (
	nkeySeedFileVariable        = natscred.NkeySeedFileEnvVar
	NkeySeedEnvVar              = natscred.NkeySeedEnvVar
	ServiceTokenFileEnvVar      = natscred.ServiceTokenFileEnvVar
	ServiceGoogleAudienceEnvVar = natscred.ServiceGoogleAudienceEnvVar
)

// presented is the option that presents a credential as natscred answers it (option, keeper and
// err, from natscred.Credential.Option or natscred.FromEnvironment), with a service's keeper beside
// each connection (keepAlongside): natscred itself never starts a keeper or connects.
func presented(option nats.Option, keeper natscred.Keeper, err error) (nats.Option, error) {
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

// ConnectsAsStaticUser reports whether a process whose environment lookup reads connects to NATS as
// an nkey user with no service token (natscred.Credential.StaticUser).
func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	return natscred.EnvironmentCredential(lookup).StaticUser()
}

// keepAlongside runs keeper beside the connection the options it applies to make, from that
// connection's first connect until it closes: the service's keeper reconnects it with a later
// token before the user its current one was admitted as expires, and ends when the connection
// closes, by any path (natscred.Keeper), the discard of a replacement that clears the
// connection's ClosedCB among them (ensureConnWithContext). The ConnectedCB the options already
// hold runs as before.
func keepAlongside(keeper natscred.Keeper) nats.Option {
	return func(o *nats.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(nc *nats.Conn) {
			go keeper.Keep(context.Background(), nc)
			if connected != nil {
				connected(nc)
			}
		}
		return nil
	}
}

// HoldsSeed is natscred.HoldsSeed under the bus's name, which infra/ and internal/cipher/config read.
var HoldsSeed = natscred.HoldsSeed
