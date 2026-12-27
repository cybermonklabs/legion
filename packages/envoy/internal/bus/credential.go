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
// and NATS_SERVICE_GOOGLE_AUDIENCE; natscred.FromEnvironment), so a process connects as the one
// identity it was handed and never falls back to another. Every other setting the environment names
// still applies as it does without it: the refusal of a server that is not this machine's
// (refuseRemoteNATS) and the SOCKS5 proxy (socks5Proxy). A client made with WithoutReconnect runs no
// keeper.
func WithCredential(option nats.Option, keeper natscred.Keeper) DialOption {
	return func(o *connectOpts) { o.credential, o.keeper = allOf(option), keeper }
}

func (o connectOpts) presentedCredential(environment func(string) (string, bool)) (nats.Option, error) {
	option, keeper := o.credential, o.keeper
	if option == nil {
		var err error
		if option, keeper, err = natscred.FromEnvironment(environment); err != nil {
			return nil, err
		}
	}
	if keeper == nil || o.withoutReconnect {
		return option, nil
	}
	return allOf(option, keepAlongside(keeper)), nil
}

var HoldsSeed = natscred.HoldsSeed
