package bus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

const (
	nkeySeedFileVariable        = natscred.NkeySeedFileEnvVar
	NkeySeedEnvVar              = natscred.NkeySeedEnvVar
	ServiceTokenFileEnvVar      = natscred.ServiceTokenFileEnvVar
	ServiceGoogleAudienceEnvVar = natscred.ServiceGoogleAudienceEnvVar
)

func credential(lookup func(string) (string, bool)) (nats.Option, error) {
	option, keeper, err := natscred.FromEnvironment(lookup)
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	set := func(name string) bool { _, ok := lookup(name); return ok }
	return (set(nkeySeedFileVariable) || set(NkeySeedEnvVar)) && !set(ServiceTokenFileEnvVar) && !set(ServiceGoogleAudienceEnvVar)
}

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

// WithCredential has a client connect as option, a credential the caller holds, such as the one
// natscred.Session returns for a broker session, in place of the one the environment names, with
// keeper running beside each connection the client makes until it closes (keepAlongside); a nil
// keeper runs none, and a nil option presents no credential. With it the client reads none of the
// credential variables, set or not (NATS_NKEY_SEED_FILE, NATS_NKEY_SEED, NATS_SERVICE_TOKEN_FILE
// and NATS_SERVICE_GOOGLE_AUDIENCE; credential), so a process connects as the one identity it was
// handed and never falls back to another. Every other setting the environment names still applies
// as it does without it: the refusal of a server that is not this machine's (refuseRemoteNATS)
// and the SOCKS5 proxy (socks5Proxy).
func WithCredential(option nats.Option, keeper natscred.Keeper) DialOption {
	credential := allOf(option)
	if keeper != nil {
		credential = allOf(option, keepAlongside(keeper))
	}
	return func(o *connectOpts) {
		o.credential = credential
		o.attemptCredential = allOf(option)
		o.credentialKeeper = keeper
	}
}

func (o *connectOpts) credentialParts(environment func(string) (string, bool)) (nats.Option, natscred.Keeper, error) {
	if o.credential != nil {
		return o.attemptCredential, o.credentialKeeper, nil
	}
	type setting struct {
		value string
		set   bool
	}
	settings := make(map[string]setting)
	option, keeper, err := natscred.FromEnvironment(func(name string) (string, bool) {
		value, set := environment(name)
		settings[name] = setting{value, set}
		return value, set
	})
	o.newAttemptCredential = func() (nats.Option, natscred.Keeper, error) {
		return natscred.FromEnvironment(func(name string) (string, bool) {
			value := settings[name]
			return value.value, value.set
		})
	}
	return option, keeper, err
}

func (o connectOpts) connectCredential(environment func(string) (string, bool)) (nats.Option, error) {
	if o.credential != nil {
		return o.credential, nil
	}
	return credential(environment)
}

var HoldsSeed = natscred.HoldsSeed
